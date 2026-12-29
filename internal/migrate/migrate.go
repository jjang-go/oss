// Package migrate는 로컬 서버 중계를 최소화하는 전략 기반 Object Storage 마이그레이션 엔진을 제공한다.
// 전략 선택 우선순위는 동일 CSP 서버사이드 복사(ServerSideCopy) → 원격 URL 직접 Pull(URLPull)
// → 매니지드 오케스트레이션(ManagedTransfer, 목적지 Pull 우선·출발지 Push 차선)
// → 디스크 무사용 파이프 및 대용량 병렬 Range 멀티파트 스트리밍(StreamingWorker) 순이다.
package migrate

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/jjang-go/oss/pkg/ossfs"
)

const (
	// DefaultManagedMinObjects는 auto 모드에서 배치 매니지드 프로바이더를 자동 선택하는 최소 객체 수다.
	DefaultManagedMinObjects = 32
	// DefaultManagedMinBytes는 auto 모드에서 배치 매니지드 프로바이더를 자동 선택하는 최소 총 용량(64 MiB)이다.
	DefaultManagedMinBytes int64 = 64 * 1024 * 1024
	// DefaultPresignTTL은 URLPull 전략에서 발급하는 사전 서명 URL의 기본 유효 기간이다.
	DefaultPresignTTL = 30 * time.Minute
)

// Endpoint는 마이그레이션 소스 또는 타겟 스토리지 정보와 연결된 Store를 담는다.
type Endpoint struct {
	Name        string
	Driver      string
	Bucket      string
	Region      string
	EndpointURL string
	Store       ossfs.Store
}

// Options는 마이그레이션 계획/실행 시 사용하는 공통 옵션이다.
type Options struct {
	// StrategyName은 "auto", "server-side", "url-pull", "managed", "stream" 중 하나다.
	StrategyName            string
	MetadataMode            ossfs.MetadataMode
	PartSize                int64
	Concurrency             int
	PartConcurrency         int
	PresignTTL              time.Duration
	Filter                  FilterOptions
	ManagedMinObjects       int
	ManagedMinBytes         int64
	DisableManagedThreshold bool
	DryRun                  bool
	Force                   bool
	Logger                  *zap.Logger
	OnEvent                 func(Event)
}

func (o *Options) normalize() {
	if o.StrategyName == "" {
		o.StrategyName = "auto"
	}
	if o.MetadataMode == "" {
		o.MetadataMode = ossfs.MetadataModeBestEffort
	}
	if o.PartSize <= 0 {
		o.PartSize = ossfs.DefaultPartSize
	}
	if o.Concurrency <= 0 {
		o.Concurrency = 4
	}
	if o.PartConcurrency <= 0 {
		o.PartConcurrency = DefaultPartConcurrency
	}
	if o.PresignTTL <= 0 {
		o.PresignTTL = DefaultPresignTTL
	}
	if o.ManagedMinObjects <= 0 {
		o.ManagedMinObjects = DefaultManagedMinObjects
	}
	if o.ManagedMinBytes <= 0 {
		o.ManagedMinBytes = DefaultManagedMinBytes
	}
}

// Event는 마이그레이션 중 개별 객체의 처리 결과를 기록한다.
type Event struct {
	Action   string `json:"action"` // migrate, skip, error
	SrcKey   string `json:"srcKey"`
	DstKey   string `json:"dstKey"`
	Size     int64  `json:"size"`
	Strategy string `json:"strategy"`
	Reason   string `json:"reason,omitempty"`
	DryRun   bool   `json:"dryRun,omitempty"`
	Err      error  `json:"-"`
}

// MigrationPlan은 실행 전 사전 계산된 마이그레이션 계획이다.
type MigrationPlan struct {
	Strategy           string  `json:"strategy"`
	RelaysThroughLocal bool    `json:"relaysThroughLocal"`
	FallbackReason     string  `json:"fallbackReason,omitempty"`
	ToTransfer         int     `json:"toTransfer"`
	ToSkip             int     `json:"toSkip"`
	BytesToTransfer    int64   `json:"bytesToTransfer"`
	BytesSaved         int64   `json:"bytesSaved"`
	Items              []Event `json:"items,omitempty"`
}

// MigrationReport는 마이그레이션 실행 결과 요약이다.
type MigrationReport struct {
	Strategy           string  `json:"strategy"`
	RelaysThroughLocal bool    `json:"relaysThroughLocal"`
	FallbackReason     string  `json:"fallbackReason,omitempty"`
	Migrated           int     `json:"migrated"`
	Skipped            int     `json:"skipped"`
	Failed             int     `json:"failed"`
	BytesTransferred   int64   `json:"bytesTransferred"`
	BytesSaved         int64   `json:"bytesSaved"`
	Events             []Event `json:"events,omitempty"`
}

// Strategy는 객체 하나를 소스에서 타겟으로 이전하는 교체 가능 전략 인터페이스다.
type Strategy interface {
	Name() string
	CanHandle(src, dst Endpoint) bool
	// RelaysThroughLocal이 false면 데이터가 현재 프로세스를 거치지 않는 무중계 전송이다.
	RelaysThroughLocal() bool
	MigrateObject(ctx context.Context, src, dst Endpoint, obj ossfs.ObjectInfo, dstKey string, opts Options) error
}

// ServerSideCopyStrategy는 동일 CSP/엔드포인트 간 CopyObject로 로컬 중계 없이 복사한다.
type ServerSideCopyStrategy struct{}

func (ServerSideCopyStrategy) Name() string             { return "server-side" }
func (ServerSideCopyStrategy) RelaysThroughLocal() bool { return false }

func (ServerSideCopyStrategy) CanHandle(src, dst Endpoint) bool {
	if src.Driver == "" || src.Driver != dst.Driver {
		return false
	}
	if strings.TrimRight(src.EndpointURL, "/") != strings.TrimRight(dst.EndpointURL, "/") {
		return false
	}
	_, ok := ossfs.AsServerSideCopier(dst.Store)
	return ok
}

func (ServerSideCopyStrategy) MigrateObject(ctx context.Context, src, dst Endpoint, obj ossfs.ObjectInfo, dstKey string, opts Options) error {
	copier, ok := ossfs.AsServerSideCopier(dst.Store)
	if !ok {
		return fmt.Errorf("%w: destination store does not support ServerSideCopier", ossfs.ErrNotSupported)
	}
	mode := opts.MetadataMode
	if mode == "" {
		mode = ossfs.MetadataModeBestEffort
	}
	if mode == ossfs.MetadataModeSkip {
		_, err := copier.Copy(ctx, obj.Key, dstKey, ossfs.CopyOptions{
			SourceBucket:    src.Bucket,
			ContentType:     obj.ContentType,
			ReplaceMetadata: true,
		})
		return err
	}
	_, err := copier.Copy(ctx, obj.Key, dstKey, ossfs.CopyOptions{
		SourceBucket: src.Bucket,
		ContentType:  obj.ContentType,
	})
	return err
}

// ManagedTransferStrategy는 등록된 CSP 매니지드 어댑터(목적지 Pull 우선, 출발지 Push 차선)에 이전을 위임한다.
type ManagedTransferStrategy struct{}

func (ManagedTransferStrategy) Name() string             { return "managed" }
func (ManagedTransferStrategy) RelaysThroughLocal() bool { return false }

func (ManagedTransferStrategy) CanHandle(src, dst Endpoint) bool {
	if _, ok := FindManagedBatchProvider(src, dst); ok {
		return true
	}
	_, ok := FindManagedProvider(src, dst)
	return ok
}

func (ManagedTransferStrategy) MigrateObject(ctx context.Context, src, dst Endpoint, obj ossfs.ObjectInfo, dstKey string, opts Options) error {
	provider, ok := FindManagedProvider(src, dst)
	if !ok {
		return fmt.Errorf("%w: no per-object managed transfer provider registered for %s -> %s", ossfs.ErrNotSupported, src.Driver, dst.Driver)
	}
	return provider.TransferObject(ctx, src, dst, obj, dstKey, opts)
}

// Engine은 전략 선택, 사전 계획(Plan), 배치/병렬 이어받기 실행(Run)을 담당한다.
type Engine struct{}

// NewEngine은 기본 마이그레이션 엔진을 생성한다.
func NewEngine() *Engine {
	return &Engine{}
}

// SelectStrategy는 요청된 전략 이름에 따라 실행 전략을 고른다.
// "auto"일 때는 ServerSideCopy → URLPull → ManagedTransfer(Pull 우선) → StreamingWorker 순으로 무중계를 우선한다.
func (e *Engine) SelectStrategy(src, dst Endpoint, name string) (Strategy, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "auto":
		candidates := []Strategy{
			ServerSideCopyStrategy{},
			URLPullStrategy{},
			ManagedTransferStrategy{},
			StreamingWorkerStrategy{},
		}
		for _, s := range candidates {
			if s.CanHandle(src, dst) {
				return s, nil
			}
		}
		return StreamingWorkerStrategy{}, nil
	case "server-side":
		s := ServerSideCopyStrategy{}
		if !s.CanHandle(src, dst) {
			return nil, fmt.Errorf("%w: server-side copy is unavailable for %s -> %s", ossfs.ErrNotSupported, src.Name, dst.Name)
		}
		return s, nil
	case "url-pull":
		s := URLPullStrategy{}
		if !s.CanHandle(src, dst) {
			return nil, fmt.Errorf("%w: url-pull is unavailable for %s -> %s", ossfs.ErrNotSupported, src.Name, dst.Name)
		}
		return s, nil
	case "managed":
		s := ManagedTransferStrategy{}
		if !s.CanHandle(src, dst) {
			return nil, fmt.Errorf("%w: managed transfer provider is unavailable for %s -> %s", ossfs.ErrNotSupported, src.Name, dst.Name)
		}
		return s, nil
	case "stream":
		return StreamingWorkerStrategy{}, nil
	default:
		return nil, fmt.Errorf("migrate: unknown strategy %q (valid: auto, server-side, url-pull, managed, stream)", name)
	}
}

type planData struct {
	plan           MigrationPlan
	strat          Strategy
	batchProvider  ManagedBatchProvider
	srcPrefixClean string
	dstPrefixClean string
	srcObjects     map[string]ossfs.ObjectInfo
	toTransfer     []TransferItem
}

// Plan은 실제 데이터 이동 없이 선택 전략, 예상 전송 건수/바이트, 건너뛸 건수/절감 바이트를 계산한다.
func (e *Engine) Plan(ctx context.Context, src, dst Endpoint, srcPrefix, dstPrefix string, opts Options) (MigrationPlan, error) {
	pd, err := e.buildPlan(ctx, src, dst, srcPrefix, dstPrefix, opts)
	if err != nil {
		return MigrationPlan{}, err
	}
	return pd.plan, nil
}

func (e *Engine) buildPlan(ctx context.Context, src, dst Endpoint, srcPrefix, dstPrefix string, opts Options) (*planData, error) {
	opts.normalize()
	stratName := strings.ToLower(strings.TrimSpace(opts.StrategyName))
	isAuto := stratName == "" || stratName == "auto"

	strat, err := e.SelectStrategy(src, dst, opts.StrategyName)
	if err != nil {
		return nil, err
	}

	cf, err := opts.Filter.Compile()
	if err != nil {
		return nil, err
	}

	candidates, srcClean, dstClean, dstMap, err := collectCandidates(ctx, src, dst, srcPrefix, dstPrefix, opts.Filter, cf)
	if err != nil {
		return nil, err
	}

	plan := MigrationPlan{
		Strategy:           strat.Name(),
		RelaysThroughLocal: strat.RelaysThroughLocal(),
		Items:              make([]Event, 0, len(candidates)),
	}
	srcObjects := make(map[string]ossfs.ObjectInfo, len(candidates))
	toTransfer := make([]TransferItem, 0, len(candidates))

	for _, cand := range candidates {
		srcObj := cand.Src
		dstKey := cand.DstKey
		srcObjects[srcObj.Key] = srcObj

		if !opts.Force {
			if existing, ok := dstMap[dstKey]; ok {
				same, reason := objectsMatch(srcObj, existing)
				if !same && reason == ossfs.ReasonMetadataInconclusive && srcObj.Size == existing.Size {
					// List 응답에 사용자 메타데이터(oss-sha256)가 없는 백엔드를 위해 지연 Stat으로 한 번 더 확인한다.
					if sFull, sErr := src.Store.Stat(ctx, srcObj.Key); sErr == nil {
						srcObj = sFull
						srcObjects[srcObj.Key] = srcObj
					}
					if dFull, dErr := dst.Store.Stat(ctx, dstKey); dErr == nil {
						existing = dFull
					}
					same, reason = objectsMatch(srcObj, existing)
				}
				if same {
					plan.Items = append(plan.Items, Event{
						Action:   "skip",
						SrcKey:   srcObj.Key,
						DstKey:   dstKey,
						Size:     srcObj.Size,
						Strategy: strat.Name(),
						Reason:   reason,
						DryRun:   true,
					})
					plan.ToSkip++
					plan.BytesSaved += srcObj.Size
					continue
				}
			}
		}

		reason := ossfs.ReasonRemoteMissing
		if opts.Force {
			reason = ossfs.ReasonForceTransfer
		} else if _, ok := dstMap[dstKey]; ok {
			reason = ossfs.ReasonETagMismatch
		}
		plan.Items = append(plan.Items, Event{
			Action:   "migrate",
			SrcKey:   srcObj.Key,
			DstKey:   dstKey,
			Size:     srcObj.Size,
			Strategy: strat.Name(),
			Reason:   reason,
			DryRun:   true,
		})
		plan.ToTransfer++
		plan.BytesToTransfer += srcObj.Size
		toTransfer = append(toTransfer, TransferItem{Src: srcObj, DstKey: dstKey})
	}

	var batchProvider ManagedBatchProvider
	if strat.Name() == "managed" {
		if bp, ok := FindManagedBatchProvider(src, dst); ok {
			batchProvider = bp
			_, filterOK := checkBatchFilterSupport(bp.Capabilities(), opts.Filter, plan.ToSkip > 0)
			if !filterOK {
				if isAuto {
					strat = pickFallbackStrategy(src, dst)
					batchProvider = nil
					plan.FallbackReason = ossfs.ReasonManagedFilterUnsupported
				} else {
					return nil, fmt.Errorf("%w: managed provider %q does not support the requested partial filter", ossfs.ErrNotSupported, bp.Name())
				}
			} else if isAuto && !opts.DisableManagedThreshold &&
				plan.ToTransfer > 0 &&
				plan.ToTransfer < opts.ManagedMinObjects &&
				plan.BytesToTransfer < opts.ManagedMinBytes {
				strat = pickFallbackStrategy(src, dst)
				batchProvider = nil
				plan.FallbackReason = ossfs.ReasonBelowManagedThreshold
			}
		}
	}

	plan.Strategy = strat.Name()
	plan.RelaysThroughLocal = strat.RelaysThroughLocal()
	for i := range plan.Items {
		plan.Items[i].Strategy = strat.Name()
	}

	return &planData{
		plan:           plan,
		strat:          strat,
		batchProvider:  batchProvider,
		srcPrefixClean: srcClean,
		dstPrefixClean: dstClean,
		srcObjects:     srcObjects,
		toTransfer:     toTransfer,
	}, nil
}

func pickFallbackStrategy(src, dst Endpoint) Strategy {
	urlStrat := URLPullStrategy{}
	if urlStrat.CanHandle(src, dst) {
		return urlStrat
	}
	return StreamingWorkerStrategy{}
}

// Run은 마이그레이션 계획에 따라 배치 프로바이더 또는 병렬 워커로 객체를 이전한다.
// 중단 후 재실행하면 이미 일치하는 객체는 건너뛴다.
func (e *Engine) Run(ctx context.Context, src, dst Endpoint, srcPrefix, dstPrefix string, opts Options) (MigrationReport, error) {
	opts.normalize()
	pd, err := e.buildPlan(ctx, src, dst, srcPrefix, dstPrefix, opts)
	if err != nil {
		return MigrationReport{}, err
	}
	plan := pd.plan

	if opts.Logger != nil {
		fields := []zap.Field{
			zap.String("strategy", plan.Strategy),
			zap.Bool("relays_through_local", plan.RelaysThroughLocal),
			zap.String("src", src.Name),
			zap.String("dst", dst.Name),
			zap.Bool("dry_run", opts.DryRun),
		}
		if plan.FallbackReason != "" {
			fields = append(fields, zap.String("fallback_reason", plan.FallbackReason))
		}
		opts.Logger.Info("migration started", fields...)
	}

	report := MigrationReport{
		Strategy:           plan.Strategy,
		RelaysThroughLocal: plan.RelaysThroughLocal,
		FallbackReason:     plan.FallbackReason,
		Events:             make([]Event, 0, len(plan.Items)),
	}

	toRun := make([]Event, 0, plan.ToTransfer)
	for _, item := range plan.Items {
		if item.Action == "skip" {
			item.DryRun = opts.DryRun
			report.Events = append(report.Events, item)
			report.Skipped++
			report.BytesSaved += item.Size
			if opts.OnEvent != nil {
				opts.OnEvent(item)
			}
			continue
		}
		if opts.DryRun {
			report.Events = append(report.Events, item)
			report.Migrated++
			report.BytesTransferred += item.Size
			if opts.OnEvent != nil {
				opts.OnEvent(item)
			}
			continue
		}
		toRun = append(toRun, item)
	}

	if opts.DryRun || len(toRun) == 0 {
		return report, nil
	}

	// 배치형 매니지드 프로바이더 경로
	if pd.batchProvider != nil {
		return e.runBatch(ctx, src, dst, pd, toRun, report, opts)
	}

	// 객체 단위 병렬 워커 경로 (server-side, url-pull, 레거시 managed, stream)
	workers := opts.Concurrency
	if workers > len(toRun) {
		workers = len(toRun)
	}
	jobs := make(chan Event, len(toRun))
	for _, item := range toRun {
		jobs <- item
	}
	close(jobs)

	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		firstErr error
	)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range jobs {
				ev := item
				ev.DryRun = false
				if ctx.Err() != nil {
					ev.Action = "error"
					ev.Err = ctx.Err()
				} else {
					obj := pd.srcObjects[item.SrcKey]
					if mErr := pd.strat.MigrateObject(ctx, src, dst, obj, item.DstKey, opts); mErr != nil {
						ev.Action = "error"
						ev.Err = mErr
					} else {
						ev.Action = "migrate"
					}
				}

				mu.Lock()
				report.Events = append(report.Events, ev)
				if ev.Action == "error" {
					report.Failed++
					if firstErr == nil {
						firstErr = ev.Err
					}
				} else {
					report.Migrated++
					report.BytesTransferred += ev.Size
				}
				if opts.OnEvent != nil {
					opts.OnEvent(ev)
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	logMigrationFinished(opts.Logger, report)
	return report, firstErr
}

func (e *Engine) runBatch(
	ctx context.Context,
	src, dst Endpoint,
	pd *planData,
	toRun []Event,
	report MigrationReport,
	opts Options,
) (MigrationReport, error) {
	caps := pd.batchProvider.Capabilities()
	needsManifest, _ := checkBatchFilterSupport(caps, opts.Filter, report.Skipped > 0)

	manifestLoc := caps.ManifestLocation
	if manifestLoc == "" {
		manifestLoc = "dst"
	}

	req := ManagedBatchRequest{
		Src:              src,
		Dst:              dst,
		SrcPrefix:        pd.srcPrefixClean,
		DstPrefix:        pd.dstPrefixClean,
		Items:            pd.toTransfer,
		Filter:           opts.Filter,
		ManifestLocation: manifestLoc,
	}

	if needsManifest {
		manifestStore := dst.Store
		if manifestLoc == "src" {
			manifestStore = src.Store
		}
		key, cleanup, err := uploadTempManifest(ctx, manifestStore, pd.srcPrefixClean, pd.toTransfer)
		if err != nil {
			for _, item := range toRun {
				ev := item
				ev.DryRun = false
				ev.Action = "error"
				ev.Err = err
				report.Events = append(report.Events, ev)
				report.Failed++
				if opts.OnEvent != nil {
					opts.OnEvent(ev)
				}
			}
			return report, err
		}
		// 작업이 성공·실패·취소로 끝나더라도 임시 CSV 매니페스트는 반드시 삭제한다.
		defer cleanup()
		req.ManifestKey = key
	}

	batchErr := pd.batchProvider.RunBatch(ctx, req, opts)
	for _, item := range toRun {
		ev := item
		ev.DryRun = false
		if batchErr != nil {
			ev.Action = "error"
			ev.Err = batchErr
			report.Failed++
		} else {
			ev.Action = "migrate"
			report.Migrated++
			report.BytesTransferred += ev.Size
		}
		report.Events = append(report.Events, ev)
		if opts.OnEvent != nil {
			opts.OnEvent(ev)
		}
	}

	logMigrationFinished(opts.Logger, report)
	return report, batchErr
}

func logMigrationFinished(logger *zap.Logger, report MigrationReport) {
	if logger == nil {
		return
	}
	logger.Info("migration finished",
		zap.String("strategy", report.Strategy),
		zap.Int("migrated", report.Migrated),
		zap.Int("skipped", report.Skipped),
		zap.Int("failed", report.Failed),
		zap.Int64("bytes_transferred", report.BytesTransferred),
		zap.Int64("bytes_saved", report.BytesSaved),
	)
}

func collectCandidates(
	ctx context.Context,
	src, dst Endpoint,
	srcPrefix, dstPrefix string,
	filter FilterOptions,
	cf *ossfs.CompiledFilter,
) ([]TransferItem, string, string, map[string]ossfs.ObjectInfo, error) {
	// 1. 명시적 키 목록이 지정된 경우 버킷 전체 순회를 피하고 Stat으로만 조회한다.
	if filter.HasKeys() {
		srcClean, err := normalizeDirPrefix(srcPrefix)
		if err != nil {
			return nil, "", "", nil, err
		}
		dstClean, err := normalizeDirPrefix(dstPrefix)
		if err != nil {
			return nil, "", "", nil, err
		}
		keys, err := normalizeKeys(filter.Keys, srcClean)
		if err != nil {
			return nil, "", "", nil, err
		}
		items := make([]TransferItem, 0, len(keys))
		dstMap := make(map[string]ossfs.ObjectInfo, len(keys))
		for _, srcKey := range keys {
			rel := strings.TrimPrefix(srcKey, srcClean)
			if !cf.Matches(rel) {
				continue
			}
			obj, sErr := src.Store.Stat(ctx, srcKey)
			if sErr != nil {
				return nil, "", "", nil, sErr
			}
			dstKey := dstClean + rel
			items = append(items, TransferItem{Src: obj, DstKey: dstKey})
			if dObj, dErr := dst.Store.Stat(ctx, dstKey); dErr == nil {
				dstMap[dstKey] = dObj
			} else if !errors.Is(dErr, ossfs.ErrNotFound) {
				return nil, "", "", nil, dErr
			}
		}
		return items, srcClean, dstClean, dstMap, nil
	}

	// 2. srcPrefix가 '/'로 끝나지 않고 실제 단일 객체로 존재하면 단일 파일 이전으로 처리한다.
	if srcPrefix != "" && srcPrefix != "/" && !strings.HasSuffix(srcPrefix, "/") {
		cleanKey, err := ossfs.CleanKey(srcPrefix)
		if err != nil {
			return nil, "", "", nil, err
		}
		obj, sErr := src.Store.Stat(ctx, cleanKey)
		if sErr == nil && !obj.IsDir {
			base := path.Base(cleanKey)
			dstKey, dErr := resolveSingleDstKey(dstPrefix, base)
			if dErr != nil {
				return nil, "", "", nil, dErr
			}
			dstMap := make(map[string]ossfs.ObjectInfo, 1)
			matchTarget := base
			if filter.HasPrefixes() {
				matchTarget = cleanKey
			}
			if !cf.Matches(matchTarget) {
				return nil, "", "", dstMap, nil
			}
			if dObj, statErr := dst.Store.Stat(ctx, dstKey); statErr == nil {
				dstMap[dstKey] = dObj
			} else if !errors.Is(statErr, ossfs.ErrNotFound) {
				return nil, "", "", nil, statErr
			}
			return []TransferItem{{Src: obj, DstKey: dstKey}}, "", "", dstMap, nil
		}
		if sErr != nil && !errors.Is(sErr, ossfs.ErrNotFound) {
			return nil, "", "", nil, sErr
		}
	}

	// 3. 디렉터리 프리픽스 전체 조회 + Glob 필터링
	srcClean, err := normalizeDirPrefix(srcPrefix)
	if err != nil {
		return nil, "", "", nil, err
	}
	dstClean, err := normalizeDirPrefix(dstPrefix)
	if err != nil {
		return nil, "", "", nil, err
	}
	srcMap, err := listByPrefixes(ctx, src.Store, cf.QueryPrefixes(srcClean))
	if err != nil {
		return nil, "", "", nil, err
	}
	dstMap, err := listByPrefixes(ctx, dst.Store, cf.QueryPrefixes(dstClean))
	if err != nil {
		return nil, "", "", nil, err
	}

	srcKeys := make([]string, 0, len(srcMap))
	for k := range srcMap {
		srcKeys = append(srcKeys, k)
	}
	sort.Strings(srcKeys)

	items := make([]TransferItem, 0, len(srcKeys))
	for _, srcKey := range srcKeys {
		rel := strings.TrimPrefix(srcKey, srcClean)
		if !cf.Matches(rel) {
			continue
		}
		items = append(items, TransferItem{
			Src:    srcMap[srcKey],
			DstKey: dstClean + rel,
		})
	}
	return items, srcClean, dstClean, dstMap, nil
}

func resolveSingleDstKey(dstPrefix, srcBase string) (string, error) {
	if dstPrefix == "" || dstPrefix == "/" {
		return srcBase, nil
	}
	if strings.HasSuffix(dstPrefix, "/") {
		dstDir, err := normalizeDirPrefix(dstPrefix)
		if err != nil {
			return "", err
		}
		return dstDir + srcBase, nil
	}
	return ossfs.CleanKey(dstPrefix)
}

func normalizeKeys(rawKeys []string, srcClean string) ([]string, error) {
	seen := make(map[string]struct{}, len(rawKeys))
	out := make([]string, 0, len(rawKeys))
	for _, raw := range rawKeys {
		clean, err := ossfs.CleanKey(raw)
		if err != nil {
			return nil, err
		}
		if srcClean != "" && !strings.HasPrefix(clean, srcClean) {
			clean = srcClean + clean
		}
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	sort.Strings(out)
	return out, nil
}

func objectsMatch(src, dst ossfs.ObjectInfo) (bool, string) {
	if src.Size != dst.Size {
		return false, ossfs.ReasonSizeMismatch
	}
	srcSHA := objSHA256(src)
	dstSHA := objSHA256(dst)
	if srcSHA != "" && dstSHA != "" {
		if strings.EqualFold(srcSHA, dstSHA) {
			return true, ossfs.ReasonSHA256Match
		}
		return false, ossfs.ReasonSHA256Mismatch
	}
	if src.Checksums.MD5 != "" && dst.Checksums.MD5 != "" {
		if strings.EqualFold(src.Checksums.MD5, dst.Checksums.MD5) {
			return true, ossfs.ReasonETagMatch
		}
		return false, ossfs.ReasonETagMismatch
	}
	srcETag := ossfs.CleanETag(src.ETag)
	dstETag := ossfs.CleanETag(dst.ETag)
	if srcETag != "" && dstETag != "" && srcETag == dstETag {
		return true, ossfs.ReasonETagMatch
	}
	return false, ossfs.ReasonMetadataInconclusive
}

func objSHA256(obj ossfs.ObjectInfo) string {
	if obj.Checksums.SHA256 != "" {
		return strings.ToLower(strings.TrimSpace(obj.Checksums.SHA256))
	}
	for k, v := range obj.Metadata {
		if strings.EqualFold(k, ossfs.MetaKeySHA256) && v != "" {
			return strings.ToLower(strings.TrimSpace(v))
		}
	}
	return ""
}

func normalizeDirPrefix(prefix string) (string, error) {
	clean, err := ossfs.CleanPrefix(prefix)
	if err != nil {
		return "", err
	}
	if clean != "" && !strings.HasSuffix(clean, "/") {
		clean += "/"
	}
	return clean, nil
}

func listByPrefixes(ctx context.Context, store ossfs.Store, prefixes []string) (map[string]ossfs.ObjectInfo, error) {
	out := make(map[string]ossfs.ObjectInfo)
	for _, p := range prefixes {
		part, err := listAll(ctx, store, p)
		if err != nil {
			return nil, err
		}
		for k, obj := range part {
			out[k] = obj
		}
	}
	return out, nil
}

func listAll(ctx context.Context, store ossfs.Store, prefix string) (map[string]ossfs.ObjectInfo, error) {
	out := make(map[string]ossfs.ObjectInfo)
	cursor := ""
	for {
		page, err := store.List(ctx, ossfs.ListOptions{
			Prefix:    prefix,
			Recursive: true,
			Cursor:    cursor,
		})
		if err != nil {
			return nil, err
		}
		for _, obj := range page.Objects {
			if !obj.IsDir {
				out[obj.Key] = obj
			}
		}
		if !page.IsTruncated || page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	return out, nil
}

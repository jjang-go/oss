// Package migrate는 로컬 서버 중계를 최소화하는 전략 기반 Object Storage 마이그레이션 엔진을 제공한다.
// 전략 선택 우선순위는 동일 CSP 서버사이드 복사(ServerSideCopy) → 매니지드 Pull 오케스트레이션(ManagedTransfer)
// → 디스크 무사용 메모리 파이프 스트리밍(StreamingWorker) 순이다.
package migrate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"

	"go.uber.org/zap"

	"github.com/jjang-go/oss/pkg/ossfs"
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
	// StrategyName은 "auto", "server-side", "managed", "stream" 중 하나다.
	StrategyName string
	PartSize     int64
	Concurrency  int
	DryRun       bool
	Force        bool
	Logger       *zap.Logger
	OnEvent      func(Event)
}

func (o *Options) normalize() {
	if o.StrategyName == "" {
		o.StrategyName = "auto"
	}
	if o.PartSize <= 0 {
		o.PartSize = ossfs.DefaultPartSize
	}
	if o.Concurrency <= 0 {
		o.Concurrency = 4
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
	Strategy           string `json:"strategy"`
	RelaysThroughLocal bool   `json:"relaysThroughLocal"`
	ToTransfer         int    `json:"toTransfer"`
	ToSkip             int    `json:"toSkip"`
	BytesToTransfer    int64  `json:"bytesToTransfer"`
	BytesSaved         int64  `json:"bytesSaved"`
	Items              []Event `json:"items,omitempty"`
}

// MigrationReport는 마이그레이션 실행 결과 요약이다.
type MigrationReport struct {
	Strategy           string  `json:"strategy"`
	RelaysThroughLocal bool    `json:"relaysThroughLocal"`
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

// ManagedTransferProvider는 AWS DataSync, GCP STS, R2 Super Slurper, Azure Put Block From URL 같은
// CSP 네이티브 무중계 Pull 전송 어댑터를 연결하기 위한 확장 인터페이스다.
type ManagedTransferProvider interface {
	Name() string
	CanHandle(src, dst Endpoint) bool
	TransferObject(ctx context.Context, src, dst Endpoint, obj ossfs.ObjectInfo, dstKey string, opts Options) error
}

var (
	managedMu        sync.RWMutex
	managedProviders = make([]ManagedTransferProvider, 0)
)

// RegisterManagedProvider는 매니지드 Pull 어댑터를 레지스트리에 등록한다.
func RegisterManagedProvider(p ManagedTransferProvider) {
	if p == nil {
		return
	}
	managedMu.Lock()
	defer managedMu.Unlock()
	managedProviders = append(managedProviders, p)
}

// ResetManagedProviders는 테스트 격리를 위해 등록된 매니지드 어댑터 목록을 비운다.
func ResetManagedProviders() {
	managedMu.Lock()
	defer managedMu.Unlock()
	managedProviders = nil
}

// FindManagedProvider는 소스와 타겟 조합을 처리할 수 있는 매니지드 Pull 어댑터를 찾는다.
func FindManagedProvider(src, dst Endpoint) (ManagedTransferProvider, bool) {
	managedMu.RLock()
	defer managedMu.RUnlock()
	for _, p := range managedProviders {
		if p.CanHandle(src, dst) {
			return p, true
		}
	}
	return nil, false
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

func (ServerSideCopyStrategy) MigrateObject(ctx context.Context, src, dst Endpoint, obj ossfs.ObjectInfo, dstKey string, _ Options) error {
	copier, ok := ossfs.AsServerSideCopier(dst.Store)
	if !ok {
		return fmt.Errorf("%w: destination store does not support ServerSideCopier", ossfs.ErrNotSupported)
	}
	_, err := copier.Copy(ctx, obj.Key, dstKey, ossfs.CopyOptions{
		SourceBucket: src.Bucket,
		ContentType:  obj.ContentType,
	})
	return err
}

// ManagedTransferStrategy는 등록된 CSP 매니지드 Pull 어댑터에 이전을 위임한다.
type ManagedTransferStrategy struct{}

func (ManagedTransferStrategy) Name() string             { return "managed" }
func (ManagedTransferStrategy) RelaysThroughLocal() bool { return false }

func (ManagedTransferStrategy) CanHandle(src, dst Endpoint) bool {
	_, ok := FindManagedProvider(src, dst)
	return ok
}

func (ManagedTransferStrategy) MigrateObject(ctx context.Context, src, dst Endpoint, obj ossfs.ObjectInfo, dstKey string, opts Options) error {
	provider, ok := FindManagedProvider(src, dst)
	if !ok {
		return fmt.Errorf("%w: no managed transfer provider registered for %s -> %s", ossfs.ErrNotSupported, src.Driver, dst.Driver)
	}
	return provider.TransferObject(ctx, src, dst, obj, dstKey, opts)
}

// StreamingWorkerStrategy는 디스크를 거치지 않고 io.Pipe 메모리 파이프로 소스와 타겟을 직결 스트리밍한다.
type StreamingWorkerStrategy struct{}

func (StreamingWorkerStrategy) Name() string             { return "stream" }
func (StreamingWorkerStrategy) RelaysThroughLocal() bool { return true }
func (StreamingWorkerStrategy) CanHandle(_, _ Endpoint) bool {
	return true
}

func (StreamingWorkerStrategy) MigrateObject(ctx context.Context, src, dst Endpoint, obj ossfs.ObjectInfo, dstKey string, opts Options) error {
	rc, getInfo, err := src.Store.Get(ctx, obj.Key, ossfs.GetOptions{RangeEnd: -1})
	if err != nil {
		return err
	}

	pr, pw := io.Pipe()
	copyErrCh := make(chan error, 1)
	go func() {
		_, cErr := io.Copy(pw, rc)
		_ = rc.Close()
		_ = pw.CloseWithError(cErr)
		copyErrCh <- cErr
	}()

	putOpts := ossfs.PutOptions{
		ContentType:    getInfo.ContentType,
		ContentLength:  getInfo.Size,
		ChecksumSHA256: getInfo.Checksums.SHA256,
		Metadata:       getInfo.Metadata,
		PartSize:       opts.PartSize,
	}
	if putOpts.ContentType == "" {
		putOpts.ContentType = obj.ContentType
	}
	if putOpts.ContentLength == 0 {
		putOpts.ContentLength = obj.Size
	}

	_, putErr := dst.Store.Put(ctx, dstKey, pr, putOpts)
	// Put이 먼저 실패하거나 조기 종료하면 파이프 읽기를 닫아 copy goroutine이 멈추지 않게 한다.
	_ = pr.CloseWithError(putErr)
	copyErr := <-copyErrCh
	if putErr != nil {
		return putErr
	}
	return copyErr
}

// Engine은 전략 선택, 사전 계획(Plan), 병렬 이어받기 실행(Run)을 담당한다.
type Engine struct{}

// NewEngine은 기본 마이그레이션 엔진을 생성한다.
func NewEngine() *Engine {
	return &Engine{}
}

// SelectStrategy는 요청된 전략 이름에 따라 실행 전략을 고른다.
// "auto"일 때는 ServerSideCopy → ManagedTransfer → StreamingWorker 순으로 무중계를 우선한다.
func (e *Engine) SelectStrategy(src, dst Endpoint, name string) (Strategy, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "auto":
		candidates := []Strategy{
			ServerSideCopyStrategy{},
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
	case "managed":
		s := ManagedTransferStrategy{}
		if !s.CanHandle(src, dst) {
			return nil, fmt.Errorf("%w: managed transfer provider is unavailable for %s -> %s", ossfs.ErrNotSupported, src.Name, dst.Name)
		}
		return s, nil
	case "stream":
		return StreamingWorkerStrategy{}, nil
	default:
		return nil, fmt.Errorf("migrate: unknown strategy %q (valid: auto, server-side, managed, stream)", name)
	}
}

// Plan은 실제 데이터 이동 없이 선택 전략, 예상 전송 건수/바이트, 건너뛸 건수/절감 바이트를 계산한다.
func (e *Engine) Plan(ctx context.Context, src, dst Endpoint, srcPrefix, dstPrefix string, opts Options) (MigrationPlan, error) {
	opts.normalize()
	strat, err := e.SelectStrategy(src, dst, opts.StrategyName)
	if err != nil {
		return MigrationPlan{}, err
	}

	srcClean, err := normalizeDirPrefix(srcPrefix)
	if err != nil {
		return MigrationPlan{}, err
	}
	dstClean, err := normalizeDirPrefix(dstPrefix)
	if err != nil {
		return MigrationPlan{}, err
	}

	srcMap, err := listAll(ctx, src.Store, srcClean)
	if err != nil {
		return MigrationPlan{}, err
	}
	dstMap, err := listAll(ctx, dst.Store, dstClean)
	if err != nil {
		return MigrationPlan{}, err
	}

	srcKeys := make([]string, 0, len(srcMap))
	for k := range srcMap {
		srcKeys = append(srcKeys, k)
	}
	sort.Strings(srcKeys)

	plan := MigrationPlan{
		Strategy:           strat.Name(),
		RelaysThroughLocal: strat.RelaysThroughLocal(),
		Items:              make([]Event, 0, len(srcKeys)),
	}

	for _, srcKey := range srcKeys {
		obj := srcMap[srcKey]
		rel := strings.TrimPrefix(srcKey, srcClean)
		dstKey := dstClean + rel

		if !opts.Force {
			if existing, ok := dstMap[dstKey]; ok {
				if same, reason := objectsMatch(obj, existing); same {
					ev := Event{
						Action:   "skip",
						SrcKey:   srcKey,
						DstKey:   dstKey,
						Size:     obj.Size,
						Strategy: strat.Name(),
						Reason:   reason,
						DryRun:   true,
					}
					plan.Items = append(plan.Items, ev)
					plan.ToSkip++
					plan.BytesSaved += obj.Size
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
		ev := Event{
			Action:   "migrate",
			SrcKey:   srcKey,
			DstKey:   dstKey,
			Size:     obj.Size,
			Strategy: strat.Name(),
			Reason:   reason,
			DryRun:   true,
		}
		plan.Items = append(plan.Items, ev)
		plan.ToTransfer++
		plan.BytesToTransfer += obj.Size
	}

	return plan, nil
}

// Run은 마이그레이션 계획에 따라 병렬 워커로 객체를 이전한다.
// 중단 후 재실행하면 이미 일치하는 객체는 건너뛴다.
func (e *Engine) Run(ctx context.Context, src, dst Endpoint, srcPrefix, dstPrefix string, opts Options) (MigrationReport, error) {
	opts.normalize()
	strat, err := e.SelectStrategy(src, dst, opts.StrategyName)
	if err != nil {
		return MigrationReport{}, err
	}

	if opts.Logger != nil {
		opts.Logger.Info("migration started",
			zap.String("strategy", strat.Name()),
			zap.Bool("relays_through_local", strat.RelaysThroughLocal()),
			zap.String("src", src.Name),
			zap.String("dst", dst.Name),
			zap.Bool("dry_run", opts.DryRun),
		)
	}

	plan, err := e.Plan(ctx, src, dst, srcPrefix, dstPrefix, opts)
	if err != nil {
		return MigrationReport{}, err
	}

	report := MigrationReport{
		Strategy:           plan.Strategy,
		RelaysThroughLocal: plan.RelaysThroughLocal,
		Events:             make([]Event, 0, len(plan.Items)),
	}

	srcClean, _ := normalizeDirPrefix(srcPrefix)
	srcMap, err := listAll(ctx, src.Store, srcClean)
	if err != nil {
		return report, err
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
					obj := srcMap[item.SrcKey]
					if mErr := strat.MigrateObject(ctx, src, dst, obj, item.DstKey, opts); mErr != nil {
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

	if opts.Logger != nil {
		opts.Logger.Info("migration finished",
			zap.String("strategy", report.Strategy),
			zap.Int("migrated", report.Migrated),
			zap.Int("skipped", report.Skipped),
			zap.Int("failed", report.Failed),
			zap.Int64("bytes_transferred", report.BytesTransferred),
			zap.Int64("bytes_saved", report.BytesSaved),
		)
	}

	if firstErr != nil && !errors.Is(firstErr, context.Canceled) {
		return report, firstErr
	}
	return report, firstErr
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

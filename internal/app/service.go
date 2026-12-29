// Package app은 Echo v5 HTTP 서버와 Wails 데스크톱 앱이 공통으로 사용하는 애플리케이션 서비스 계층이다.
// echo나 wails에 의존하지 않으며, 모든 실시간 작업 이벤트는 내부 이벤트 허브로 브로드캐스트한다.
package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/jjang-go/oss/internal/config"
	"github.com/jjang-go/oss/internal/logging"
	"github.com/jjang-go/oss/internal/migrate"
	"github.com/jjang-go/oss/internal/secret"
	"github.com/jjang-go/oss/pkg/ossfs"
)

// StoreOpener는 프로파일 설정으로부터 ossfs.Store를 여는 함수다.
type StoreOpener func(ctx context.Context, prof config.ProfileConfig) (ossfs.Store, error)

// ServiceOptions는 공용 Service 생성 시 주입할 의존성이다.
type ServiceOptions struct {
	ConfigPath   string
	ConfigLoader func(path string) (*config.AppConfig, error)
	SecretStore  secret.Store
	StoreOpener  StoreOpener
	Logger       *zap.Logger
}

// ProfileSummary는 API/UI로 안전하게 노출할 프로파일 요약 정보다. 비밀키 원문은 절대 포함하지 않는다.
type ProfileSummary struct {
	Name         string `json:"name"`
	Driver       string `json:"driver"`
	Bucket       string `json:"bucket"`
	Region       string `json:"region,omitempty"`
	Endpoint     string `json:"endpoint,omitempty"`
	AuthMode     string `json:"authMode,omitempty"`
	AWSProfile   string `json:"awsProfile,omitempty"`
	SecretRef    string `json:"secretRef,omitempty"`
	SecretKeyEnv string `json:"secretKeyEnv,omitempty"`
	IsDefault    bool   `json:"isDefault"`
}

// MigrateRequest는 비동기 마이그레이션 작업 시작 요청이다.
type MigrateRequest struct {
	SrcProfile      string   `json:"srcProfile"`
	SrcPrefix       string   `json:"srcPrefix"`
	DstProfile      string   `json:"dstProfile"`
	DstPrefix       string   `json:"dstPrefix"`
	Strategy        string   `json:"strategy"`
	MetadataMode    string   `json:"metadataMode,omitempty"`
	DryRun          bool     `json:"dryRun"`
	Force           bool     `json:"force"`
	Concurrency     int      `json:"concurrency"`
	PartConcurrency int      `json:"partConcurrency"`
	PartSizeMB      int64    `json:"partSizeMB"`
	Include         []string `json:"include,omitempty"`
	Exclude         []string `json:"exclude,omitempty"`
	IncludePrefixes []string `json:"includePrefixes,omitempty"`
	ExcludePrefixes []string `json:"excludePrefixes,omitempty"`
	IncludeSuffixes []string `json:"includeSuffixes,omitempty"`
	ExcludeSuffixes []string `json:"excludeSuffixes,omitempty"`
	Keys            []string `json:"keys,omitempty"`
}

// JobInfo는 비동기 전송/마이그레이션 작업의 현재 상태를 나타낸다.
type JobInfo struct {
	ID                 string     `json:"id"`
	Type               string     `json:"type"`
	Status             string     `json:"status"` // running, completed, failed
	Strategy           string     `json:"strategy,omitempty"`
	RelaysThroughLocal bool       `json:"relaysThroughLocal"`
	Migrated           int        `json:"migrated"`
	Skipped            int        `json:"skipped"`
	Failed             int        `json:"failed"`
	BytesTransferred   int64      `json:"bytesTransferred"`
	BytesSaved         int64      `json:"bytesSaved"`
	Error              string     `json:"error,omitempty"`
	StartedAt          time.Time  `json:"startedAt"`
	FinishedAt         *time.Time `json:"finishedAt,omitempty"`
}

// JobEvent는 SSE 또는 Wails 이벤트 버스로 전달되는 실시간 작업 이벤트다.
type JobEvent struct {
	Type  string         `json:"type"` // job_started, job_progress, job_completed, job_failed
	Job   JobInfo        `json:"job"`
	Event *migrate.Event `json:"event,omitempty"`
}

// Service는 프로파일·객체·마이그레이션·이벤트 구독 기능을 제공한다.
type Service struct {
	opts        ServiceOptions
	mu          sync.RWMutex
	jobs        map[string]JobInfo
	jobOrder    []string
	subscribers map[chan JobEvent]struct{}
	subMu       sync.RWMutex
}

// NewService는 기본값이 채워진 공용 Service를 생성한다.
func NewService(opts ServiceOptions) *Service {
	if opts.ConfigLoader == nil {
		opts.ConfigLoader = config.Load
	}
	if opts.SecretStore == nil {
		opts.SecretStore = secret.OSKeyring{}
	}
	if opts.Logger == nil {
		opts.Logger = zap.NewNop()
	}
	if opts.StoreOpener == nil {
		logger := opts.Logger
		opts.StoreOpener = func(ctx context.Context, prof config.ProfileConfig) (ossfs.Store, error) {
			base, err := ossfs.Open(ctx, prof.ToDriverConfig())
			if err != nil {
				return nil, err
			}
			return ossfs.Chain(
				base,
				ossfs.WithLogging(logging.NewOSSFSAdapter(logger)),
				ossfs.WithRetry(ossfs.RetryConfig{}),
			), nil
		}
	}
	return &Service{
		opts:        opts,
		jobs:        make(map[string]JobInfo),
		subscribers: make(map[chan JobEvent]struct{}),
	}
}

func (s *Service) openProfile(ctx context.Context, name string) (ossfs.Store, config.ProfileConfig, error) {
	cfg, err := s.opts.ConfigLoader(s.opts.ConfigPath)
	if err != nil {
		return nil, config.ProfileConfig{}, err
	}
	resolvedName, prof, err := cfg.ResolveProfile(name)
	if err != nil {
		return nil, config.ProfileConfig{}, err
	}
	resolved, err := prof.ResolveSecrets(s.opts.SecretStore)
	if err != nil {
		return nil, config.ProfileConfig{}, err
	}
	store, err := s.opts.StoreOpener(ctx, resolved)
	if err != nil {
		return nil, config.ProfileConfig{}, fmt.Errorf("app: failed to open profile %q: %w", resolvedName, err)
	}
	return store, resolved, nil
}

// ListProfiles는 비밀값이 제외된 프로파일 요약 목록을 이름순으로 반환한다.
func (s *Service) ListProfiles() ([]ProfileSummary, error) {
	cfg, err := s.opts.ConfigLoader(s.opts.ConfigPath)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(cfg.Profiles))
	for name := range cfg.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]ProfileSummary, 0, len(names))
	for _, n := range names {
		p := cfg.Profiles[n]
		out = append(out, ProfileSummary{
			Name:         n,
			Driver:       p.Driver,
			Bucket:       p.Bucket,
			Region:       p.Region,
			Endpoint:     p.Endpoint,
			AuthMode:     p.AuthMode,
			AWSProfile:   p.AWSProfile,
			SecretRef:    p.SecretRef,
			SecretKeyEnv: p.SecretKeyEnv,
			IsDefault:    n == cfg.DefaultProfile,
		})
	}
	return out, nil
}

// ListObjects는 지정 프로파일의 객체 및 가상 디렉터리 목록을 반환한다.
func (s *Service) ListObjects(ctx context.Context, profile, prefix string, recursive bool, limit int) (ossfs.ListPage, error) {
	store, _, err := s.openProfile(ctx, profile)
	if err != nil {
		return ossfs.ListPage{}, err
	}
	defer store.Close()
	return store.List(ctx, ossfs.ListOptions{
		Prefix:    prefix,
		Recursive: recursive,
		MaxKeys:   limit,
	})
}

// StatObject는 단일 객체 메타데이터와 체크섬 정보를 반환한다.
func (s *Service) StatObject(ctx context.Context, profile, key string) (ossfs.ObjectInfo, error) {
	store, _, err := s.openProfile(ctx, profile)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	defer store.Close()
	return store.Stat(ctx, key)
}

// GetObject는 객체 본문 스트림을 연다. 호출자는 반환된 ReadCloser를 반드시 닫아야 한다.
func (s *Service) GetObject(ctx context.Context, profile, key string) (io.ReadCloser, ossfs.ObjectInfo, error) {
	store, _, err := s.openProfile(ctx, profile)
	if err != nil {
		return nil, ossfs.ObjectInfo{}, err
	}
	rc, info, err := store.Get(ctx, key, ossfs.GetOptions{RangeEnd: -1})
	if err != nil {
		_ = store.Close()
		return nil, ossfs.ObjectInfo{}, err
	}
	return &closingStoreReader{ReadCloser: rc, store: store}, info, nil
}

type closingStoreReader struct {
	io.ReadCloser
	store ossfs.Store
}

func (r *closingStoreReader) Close() error {
	err1 := r.ReadCloser.Close()
	err2 := r.store.Close()
	if err1 != nil {
		return err1
	}
	return err2
}

// PutObject는 스트림 데이터를 원격 키로 업로드한다.
func (s *Service) PutObject(ctx context.Context, profile, key string, r io.Reader, opts ossfs.PutOptions) (ossfs.ObjectInfo, error) {
	store, _, err := s.openProfile(ctx, profile)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	defer store.Close()
	return store.Put(ctx, key, r, opts)
}

// DeleteObject는 지정한 키의 객체를 삭제한다.
func (s *Service) DeleteObject(ctx context.Context, profile, key string) error {
	store, _, err := s.openProfile(ctx, profile)
	if err != nil {
		return err
	}
	defer store.Close()
	return store.Delete(ctx, key)
}

// BatchDeleteError는 일괄 삭제 중 개별 키에서 발생한 오류다.
type BatchDeleteError struct {
	Key   string `json:"key"`
	Error string `json:"error"`
}

// BatchDeleteResult는 일괄 삭제 처리 요약이다.
type BatchDeleteResult struct {
	Deleted int                `json:"deleted"`
	Failed  int                `json:"failed"`
	Errors  []BatchDeleteError `json:"errors,omitempty"`
}

// DeleteObjects는 여러 객체를 일괄 삭제한다. BatchDeleter 지원 시 우선 사용하고 미지원 시 순차 삭제한다.
func (s *Service) DeleteObjects(ctx context.Context, profile string, keys []string) (BatchDeleteResult, error) {
	if len(keys) == 0 {
		return BatchDeleteResult{}, nil
	}
	store, _, err := s.openProfile(ctx, profile)
	if err != nil {
		return BatchDeleteResult{}, err
	}
	defer store.Close()

	var res BatchDeleteResult
	if bd, ok := ossfs.AsBatchDeleter(store); ok {
		errs, err := bd.DeleteBatch(ctx, keys)
		if err != nil {
			return BatchDeleteResult{}, err
		}
		res.Failed = len(errs)
		res.Deleted = len(keys) - len(errs)
		if res.Deleted < 0 {
			res.Deleted = 0
		}
		for _, de := range errs {
			res.Errors = append(res.Errors, BatchDeleteError{
				Key:   de.Key,
				Error: de.Err.Error(),
			})
		}
		return res, nil
	}

	for _, key := range keys {
		if err := store.Delete(ctx, key); err != nil {
			res.Failed++
			res.Errors = append(res.Errors, BatchDeleteError{
				Key:   key,
				Error: err.Error(),
			})
			continue
		}
		res.Deleted++
	}
	return res, nil
}

// CopyObject는 동일 프로파일 내에서 서버사이드 복사를 수행한다.
func (s *Service) CopyObject(ctx context.Context, profile, srcKey, dstKey string) (ossfs.ObjectInfo, error) {
	store, _, err := s.openProfile(ctx, profile)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	defer store.Close()
	copier, ok := ossfs.AsServerSideCopier(store)
	if !ok {
		return ossfs.ObjectInfo{}, fmt.Errorf("%w: ServerSideCopier", ossfs.ErrNotSupported)
	}
	return copier.Copy(ctx, srcKey, dstKey, ossfs.CopyOptions{})
}

// UpdateObjectMetadata는 본문 재업로드 없이 객체의 시스템·사용자 메타데이터를 갱신한다.
func (s *Service) UpdateObjectMetadata(ctx context.Context, profile, key string, opts ossfs.MetadataUpdateOptions) (ossfs.ObjectInfo, error) {
	store, _, err := s.openProfile(ctx, profile)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	defer store.Close()
	updater, ok := ossfs.AsMetadataUpdater(store)
	if !ok {
		return ossfs.ObjectInfo{}, fmt.Errorf("%w: MetadataUpdater", ossfs.ErrNotSupported)
	}
	return updater.UpdateMetadata(ctx, key, opts)
}

// MultipartCleanResult는 미완료 멀티파트 업로드 일괄 정리 결과다.
type MultipartCleanResult struct {
	Aborted int      `json:"aborted"`
	Failed  int      `json:"failed"`
	Keys    []string `json:"keys,omitempty"`
}

// ListMultipartUploads는 지정 프리픽스 아래 미완료 멀티파트 업로드 세션 목록을 반환한다.
func (s *Service) ListMultipartUploads(ctx context.Context, profile, prefix string) ([]ossfs.MultipartUploadInfo, error) {
	store, _, err := s.openProfile(ctx, profile)
	if err != nil {
		return nil, err
	}
	defer store.Close()
	lister, ok := ossfs.AsMultipartLister(store)
	if !ok {
		return nil, fmt.Errorf("%w: MultipartLister", ossfs.ErrNotSupported)
	}
	return lister.ListMultipartUploads(ctx, prefix)
}

// AbortMultipartUpload는 지정한 미완료 멀티파트 업로드 세션을 중단하고 임시 파트를 정리한다.
func (s *Service) AbortMultipartUpload(ctx context.Context, profile, key, uploadID string) error {
	store, _, err := s.openProfile(ctx, profile)
	if err != nil {
		return err
	}
	defer store.Close()
	uploader, ok := ossfs.AsMultipartUploader(store)
	if !ok {
		return fmt.Errorf("%w: MultipartUploader", ossfs.ErrNotSupported)
	}
	return uploader.AbortMultipart(ctx, key, uploadID)
}

// CleanMultipartUploads는 olderThan 기준을 초과한 미완료 멀티파트 업로드 세션을 일괄 중단한다.
// olderThan이 0 이하이면 조회된 모든 미완료 세션을 정리한다.
func (s *Service) CleanMultipartUploads(ctx context.Context, profile, prefix string, olderThan time.Duration) (MultipartCleanResult, error) {
	store, _, err := s.openProfile(ctx, profile)
	if err != nil {
		return MultipartCleanResult{}, err
	}
	defer store.Close()
	lister, ok := ossfs.AsMultipartLister(store)
	if !ok {
		return MultipartCleanResult{}, fmt.Errorf("%w: MultipartLister", ossfs.ErrNotSupported)
	}
	uploader, ok := ossfs.AsMultipartUploader(store)
	if !ok {
		return MultipartCleanResult{}, fmt.Errorf("%w: MultipartUploader", ossfs.ErrNotSupported)
	}
	uploads, err := lister.ListMultipartUploads(ctx, prefix)
	if err != nil {
		return MultipartCleanResult{}, err
	}
	var res MultipartCleanResult
	now := time.Now()
	for _, u := range uploads {
		if olderThan > 0 && !u.Initiated.IsZero() && now.Sub(u.Initiated) < olderThan {
			continue
		}
		if err := uploader.AbortMultipart(ctx, u.Key, u.UploadID); err != nil {
			res.Failed++
			continue
		}
		res.Aborted++
		res.Keys = append(res.Keys, u.Key)
	}
	return res, nil
}

// StartMigration은 마이그레이션 작업을 비동기로 시작하고 즉시 JobInfo를 반환한다.
func (s *Service) StartMigration(ctx context.Context, req MigrateRequest) (JobInfo, error) {
	srcStore, srcProf, err := s.openProfile(ctx, req.SrcProfile)
	if err != nil {
		return JobInfo{}, err
	}
	dstStore, dstProf, err := s.openProfile(ctx, req.DstProfile)
	if err != nil {
		_ = srcStore.Close()
		return JobInfo{}, err
	}

	srcEP := migrate.Endpoint{
		Name:        req.SrcProfile,
		Driver:      srcProf.Driver,
		Bucket:      srcProf.Bucket,
		Region:      srcProf.Region,
		EndpointURL: srcProf.Endpoint,
		Store:       srcStore,
	}
	dstEP := migrate.Endpoint{
		Name:        req.DstProfile,
		Driver:      dstProf.Driver,
		Bucket:      dstProf.Bucket,
		Region:      dstProf.Region,
		EndpointURL: dstProf.Endpoint,
		Store:       dstStore,
	}

	eng := migrate.NewEngine()
	strat, err := eng.SelectStrategy(srcEP, dstEP, req.Strategy)
	if err != nil {
		_ = srcStore.Close()
		_ = dstStore.Close()
		return JobInfo{}, err
	}

	metaMode, err := ossfs.ParseMetadataMode(req.MetadataMode)
	if err != nil {
		_ = srcStore.Close()
		_ = dstStore.Close()
		return JobInfo{}, err
	}

	id := newJobID()
	job := JobInfo{
		ID:                 id,
		Type:               "migrate",
		Status:             "running",
		Strategy:           strat.Name(),
		RelaysThroughLocal: strat.RelaysThroughLocal(),
		StartedAt:          time.Now().UTC(),
	}

	s.mu.Lock()
	s.jobs[id] = job
	s.jobOrder = append([]string{id}, s.jobOrder...)
	s.mu.Unlock()
	s.publish(JobEvent{Type: "job_started", Job: job})

	// HTTP 요청 종료와 분리된 백그라운드 컨텍스트로 마이그레이션을 끝까지 실행한다.
	runCtx := context.WithoutCancel(ctx)
	go func() {
		defer srcStore.Close()
		defer dstStore.Close()

		mOpts := migrate.Options{
			StrategyName:    req.Strategy,
			MetadataMode:    metaMode,
			PartSize:        req.PartSizeMB * 1024 * 1024,
			Concurrency:     req.Concurrency,
			PartConcurrency: req.PartConcurrency,
			Filter: migrate.FilterOptions{
				Include:         req.Include,
				Exclude:         req.Exclude,
				IncludePrefixes: req.IncludePrefixes,
				ExcludePrefixes: req.ExcludePrefixes,
				IncludeSuffixes: req.IncludeSuffixes,
				ExcludeSuffixes: req.ExcludeSuffixes,
				Keys:            req.Keys,
			},
			DryRun: req.DryRun,
			Force:  req.Force,
			Logger: s.opts.Logger,
			OnEvent: func(ev migrate.Event) {
				s.mu.Lock()
				cur := s.jobs[id]
				switch ev.Action {
				case "migrate":
					cur.Migrated++
					cur.BytesTransferred += ev.Size
				case "skip":
					cur.Skipped++
					cur.BytesSaved += ev.Size
				case "error":
					cur.Failed++
				}
				s.jobs[id] = cur
				s.mu.Unlock()
				evCopy := ev
				s.publish(JobEvent{Type: "job_progress", Job: cur, Event: &evCopy})
			},
		}

		rep, runErr := eng.Run(runCtx, srcEP, dstEP, req.SrcPrefix, req.DstPrefix, mOpts)
		now := time.Now().UTC()

		s.mu.Lock()
		final := s.jobs[id]
		final.Strategy = rep.Strategy
		final.RelaysThroughLocal = rep.RelaysThroughLocal
		final.Migrated = rep.Migrated
		final.Skipped = rep.Skipped
		final.Failed = rep.Failed
		final.BytesTransferred = rep.BytesTransferred
		final.BytesSaved = rep.BytesSaved
		final.FinishedAt = &now
		evType := "job_completed"
		if runErr != nil {
			final.Status = "failed"
			final.Error = runErr.Error()
			evType = "job_failed"
		} else {
			final.Status = "completed"
		}
		s.jobs[id] = final
		s.mu.Unlock()

		s.publish(JobEvent{Type: evType, Job: final})
	}()

	return job, nil
}

// ListJobs는 최근 작업부터 정렬된 JobInfo 목록을 반환한다.
func (s *Service) ListJobs() []JobInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]JobInfo, 0, len(s.jobOrder))
	for _, id := range s.jobOrder {
		out = append(out, s.jobs[id])
	}
	return out
}

// SubscribeEvents는 실시간 JobEvent 채널과 구독 해제 함수를 반환한다.
func (s *Service) SubscribeEvents() (<-chan JobEvent, func()) {
	ch := make(chan JobEvent, 64)
	s.subMu.Lock()
	s.subscribers[ch] = struct{}{}
	s.subMu.Unlock()

	cancel := func() {
		s.subMu.Lock()
		if _, ok := s.subscribers[ch]; ok {
			delete(s.subscribers, ch)
			close(ch)
		}
		s.subMu.Unlock()
	}
	return ch, cancel
}

func (s *Service) publish(ev JobEvent) {
	s.subMu.RLock()
	defer s.subMu.RUnlock()
	for ch := range s.subscribers {
		select {
		case ch <- ev:
		default:
			// 느린 구독자가 전체 작업을 막지 않도록 버퍼 초과 시 해당 이벤트를 건너뛴다.
		}
	}
}

func newJobID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "job-" + hex.EncodeToString(b[:])
}

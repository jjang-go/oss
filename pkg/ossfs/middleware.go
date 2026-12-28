package ossfs

import (
	"context"
	"errors"
	"io"
	"math"
	"time"
)

// Middleware는 기존 Store를 감싸 로깅·재시도·진행률 추적 같은 횡단 관심사를 덧붙이는 데코레이터다.
type Middleware func(Store) Store

// Chain은 base Store에 미들웨어를 순서대로 적용한다.
// 먼저 넘긴 미들웨어가 가장 바깥쪽에서 먼저 실행된다.
func Chain(base Store, mws ...Middleware) Store {
	wrapped := base
	for i := len(mws) - 1; i >= 0; i-- {
		if mws[i] != nil {
			wrapped = mws[i](wrapped)
		}
	}
	return wrapped
}

// WithLogging은 각 Store 호출의 키, 소요 시간, 오류를 Logger 인터페이스로 기록하는 미들웨어를 반환한다.
func WithLogging(logger Logger) Middleware {
	if logger == nil {
		logger = NopLogger{}
	}
	return func(next Store) Store {
		return &loggingStore{next: next, logger: logger}
	}
}

type loggingStore struct {
	next   Store
	logger Logger
}

func (s *loggingStore) Unwrap() Store { return s.next }

func (s *loggingStore) Stat(ctx context.Context, key string) (ObjectInfo, error) {
	start := time.Now()
	info, err := s.next.Stat(ctx, key)
	s.log("stat", key, time.Since(start), err)
	return info, err
}

func (s *loggingStore) List(ctx context.Context, opts ListOptions) (ListPage, error) {
	start := time.Now()
	page, err := s.next.List(ctx, opts)
	s.log("list", opts.Prefix, time.Since(start), err)
	return page, err
}

func (s *loggingStore) Get(ctx context.Context, key string, opts GetOptions) (io.ReadCloser, ObjectInfo, error) {
	start := time.Now()
	rc, info, err := s.next.Get(ctx, key, opts)
	s.log("get", key, time.Since(start), err)
	return rc, info, err
}

func (s *loggingStore) Put(ctx context.Context, key string, r io.Reader, opts PutOptions) (ObjectInfo, error) {
	start := time.Now()
	info, err := s.next.Put(ctx, key, r, opts)
	s.log("put", key, time.Since(start), err)
	return info, err
}

func (s *loggingStore) Delete(ctx context.Context, key string) error {
	start := time.Now()
	err := s.next.Delete(ctx, key)
	s.log("delete", key, time.Since(start), err)
	return err
}

func (s *loggingStore) Close() error { return s.next.Close() }

func (s *loggingStore) log(op, key string, dur time.Duration, err error) {
	if err != nil {
		s.logger.Debug("ossfs operation failed",
			String("op", op),
			String("key", key),
			Duration("duration", dur),
			Err(err),
		)
		return
	}
	s.logger.Debug("ossfs operation completed",
		String("op", op),
		String("key", key),
		Duration("duration", dur),
	)
}

// RetryConfig는 지수 백오프 재시도 정책을 정의한다.
type RetryConfig struct {
	// MaxAttempts는 최초 시도를 포함한 총 시도 횟수다. 기본값은 3이다.
	MaxAttempts int
	// BaseDelay는 첫 재시도 전 대기 시간이다. 기본값은 100ms다.
	BaseDelay time.Duration
	// MaxDelay는 재시도 대기 시간 상한이다. 기본값은 3s다.
	MaxDelay time.Duration
	// ShouldRetry는 오류의 재시도 가능 여부를 판정한다. nil이면 기본 판정기를 사용한다.
	ShouldRetry func(error) bool
}

func defaultShouldRetry(err error) bool {
	if err == nil {
		return false
	}
	// 영구 오류나 컨텍스트 취소는 재시도하지 않는다.
	if errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, ErrNotFound) ||
		errors.Is(err, ErrAlreadyExists) ||
		errors.Is(err, ErrInvalidKey) ||
		errors.Is(err, ErrChecksumMismatch) ||
		errors.Is(err, ErrNotSupported) ||
		errors.Is(err, ErrDriverNotFound) {
		return false
	}
	return true
}

// WithRetry는 일시적 오류를 지수 백오프로 재시도하는 미들웨어를 반환한다.
// Put 호출은 입력 스트림이 io.ReadSeeker를 구현해 원위치로 되감을 수 있을 때만 재시도한다.
func WithRetry(cfg RetryConfig) Middleware {
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 3
	}
	if cfg.BaseDelay <= 0 {
		cfg.BaseDelay = 100 * time.Millisecond
	}
	if cfg.MaxDelay <= 0 {
		cfg.MaxDelay = 3 * time.Second
	}
	if cfg.ShouldRetry == nil {
		cfg.ShouldRetry = defaultShouldRetry
	}
	return func(next Store) Store {
		return &retryStore{next: next, cfg: cfg}
	}
}

type retryStore struct {
	next Store
	cfg  RetryConfig
}

func (s *retryStore) Unwrap() Store { return s.next }

func (s *retryStore) backoff(attempt int) time.Duration {
	delay := float64(s.cfg.BaseDelay) * math.Pow(2, float64(attempt))
	if delay > float64(s.cfg.MaxDelay) {
		return s.cfg.MaxDelay
	}
	return time.Duration(delay)
}

func (s *retryStore) wait(ctx context.Context, attempt int) error {
	timer := time.NewTimer(s.backoff(attempt))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (s *retryStore) Stat(ctx context.Context, key string) (ObjectInfo, error) {
	var (
		info ObjectInfo
		err  error
	)
	for i := 0; i < s.cfg.MaxAttempts; i++ {
		info, err = s.next.Stat(ctx, key)
		if err == nil || !s.cfg.ShouldRetry(err) || i == s.cfg.MaxAttempts-1 {
			return info, err
		}
		if wErr := s.wait(ctx, i); wErr != nil {
			return ObjectInfo{}, wErr
		}
	}
	return info, err
}

func (s *retryStore) List(ctx context.Context, opts ListOptions) (ListPage, error) {
	var (
		page ListPage
		err  error
	)
	for i := 0; i < s.cfg.MaxAttempts; i++ {
		page, err = s.next.List(ctx, opts)
		if err == nil || !s.cfg.ShouldRetry(err) || i == s.cfg.MaxAttempts-1 {
			return page, err
		}
		if wErr := s.wait(ctx, i); wErr != nil {
			return ListPage{}, wErr
		}
	}
	return page, err
}

func (s *retryStore) Get(ctx context.Context, key string, opts GetOptions) (io.ReadCloser, ObjectInfo, error) {
	var (
		rc   io.ReadCloser
		info ObjectInfo
		err  error
	)
	for i := 0; i < s.cfg.MaxAttempts; i++ {
		rc, info, err = s.next.Get(ctx, key, opts)
		if err == nil || !s.cfg.ShouldRetry(err) || i == s.cfg.MaxAttempts-1 {
			return rc, info, err
		}
		if wErr := s.wait(ctx, i); wErr != nil {
			return nil, ObjectInfo{}, wErr
		}
	}
	return rc, info, err
}

func (s *retryStore) Put(ctx context.Context, key string, r io.Reader, opts PutOptions) (ObjectInfo, error) {
	seeker, canSeek := r.(io.ReadSeeker)
	var startOffset int64
	if canSeek {
		pos, err := seeker.Seek(0, io.SeekCurrent)
		if err != nil {
			canSeek = false
		} else {
			startOffset = pos
		}
	}

	var (
		info ObjectInfo
		err  error
	)
	for i := 0; i < s.cfg.MaxAttempts; i++ {
		if i > 0 {
			if _, seekErr := seeker.Seek(startOffset, io.SeekStart); seekErr != nil {
				return ObjectInfo{}, err
			}
		}
		info, err = s.next.Put(ctx, key, r, opts)
		if err == nil || !canSeek || !s.cfg.ShouldRetry(err) || i == s.cfg.MaxAttempts-1 {
			return info, err
		}
		if wErr := s.wait(ctx, i); wErr != nil {
			return ObjectInfo{}, wErr
		}
	}
	return info, err
}

func (s *retryStore) Delete(ctx context.Context, key string) error {
	var err error
	for i := 0; i < s.cfg.MaxAttempts; i++ {
		err = s.next.Delete(ctx, key)
		if err == nil || !s.cfg.ShouldRetry(err) || i == s.cfg.MaxAttempts-1 {
			return err
		}
		if wErr := s.wait(ctx, i); wErr != nil {
			return wErr
		}
	}
	return err
}

func (s *retryStore) Close() error { return s.next.Close() }

// ProgressEvent는 Get/Put 스트림 전송 중 누적 바이트 진행 상황을 알린다.
type ProgressEvent struct {
	Op          string
	Key         string
	Transferred int64
	Total       int64
}

// ProgressHook은 전송 진행률 이벤트를 수신하는 콜백 함수다.
type ProgressHook func(ProgressEvent)

// WithProgress는 Get/Put 바이트 전송량을 콜백으로 보고하는 미들웨어를 반환한다.
func WithProgress(hook ProgressHook) Middleware {
	return func(next Store) Store {
		if hook == nil {
			return next
		}
		return &progressStore{next: next, hook: hook}
	}
}

type progressStore struct {
	next Store
	hook ProgressHook
}

func (s *progressStore) Unwrap() Store { return s.next }

func (s *progressStore) Stat(ctx context.Context, key string) (ObjectInfo, error) {
	return s.next.Stat(ctx, key)
}

func (s *progressStore) List(ctx context.Context, opts ListOptions) (ListPage, error) {
	return s.next.List(ctx, opts)
}

func (s *progressStore) Get(ctx context.Context, key string, opts GetOptions) (io.ReadCloser, ObjectInfo, error) {
	rc, info, err := s.next.Get(ctx, key, opts)
	if err != nil {
		return nil, ObjectInfo{}, err
	}
	return &progressReader{
		rc:    rc,
		op:    "get",
		key:   key,
		total: info.Size,
		hook:  s.hook,
	}, info, nil
}

func (s *progressStore) Put(ctx context.Context, key string, r io.Reader, opts PutOptions) (ObjectInfo, error) {
	pr := &progressReader{
		r:     r,
		op:    "put",
		key:   key,
		total: opts.ContentLength,
		hook:  s.hook,
	}
	return s.next.Put(ctx, key, pr, opts)
}

func (s *progressStore) Delete(ctx context.Context, key string) error {
	return s.next.Delete(ctx, key)
}

func (s *progressStore) Close() error { return s.next.Close() }

type progressReader struct {
	r           io.Reader
	rc          io.ReadCloser
	op          string
	key         string
	transferred int64
	total       int64
	hook        ProgressHook
}

func (p *progressReader) Read(buf []byte) (int, error) {
	var (
		n   int
		err error
	)
	if p.rc != nil {
		n, err = p.rc.Read(buf)
	} else {
		n, err = p.r.Read(buf)
	}
	if n > 0 {
		p.transferred += int64(n)
		p.hook(ProgressEvent{
			Op:          p.op,
			Key:         p.key,
			Transferred: p.transferred,
			Total:       p.total,
		})
	}
	return n, err
}

func (p *progressReader) Close() error {
	if p.rc != nil {
		return p.rc.Close()
	}
	return nil
}

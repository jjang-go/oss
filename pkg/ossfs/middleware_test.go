package ossfs_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/memory"
)

type flakyStore struct {
	ossfs.Store
	failRemaining atomic.Int32
	attempts      atomic.Int32
	lastPutBody   []byte
	errToReturn   error
}

func (f *flakyStore) Unwrap() ossfs.Store { return f.Store }

type testLogger struct {
	mu   sync.Mutex
	msgs []string
}

func (l *testLogger) record(msg string) {
	l.mu.Lock()
	l.msgs = append(l.msgs, msg)
	l.mu.Unlock()
}

func (l *testLogger) Debug(msg string, _ ...ossfs.Field) { l.record(msg) }
func (l *testLogger) Info(msg string, _ ...ossfs.Field)  { l.record(msg) }
func (l *testLogger) Warn(msg string, _ ...ossfs.Field)  { l.record(msg) }
func (l *testLogger) Error(msg string, _ ...ossfs.Field) { l.record(msg) }

func (f *flakyStore) Put(ctx context.Context, key string, r io.Reader, opts ossfs.PutOptions) (ossfs.ObjectInfo, error) {
	f.attempts.Add(1)
	body, err := io.ReadAll(r)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	f.lastPutBody = body
	if f.failRemaining.Add(-1) >= 0 {
		if f.errToReturn != nil {
			return ossfs.ObjectInfo{}, f.errToReturn
		}
		return ossfs.ObjectInfo{}, errors.New("temporary network error")
	}
	return f.Store.Put(ctx, key, bytes.NewReader(body), opts)
}

func TestMiddlewareChainAndCapabilityUnwrap(t *testing.T) {
	ctx := context.Background()
	base := memory.New(0)
	logger := &testLogger{}

	var putTransferred int64
	var getTransferred int64
	wrapped := ossfs.Chain(
		base,
		ossfs.WithLogging(logger),
		ossfs.WithRetry(ossfs.RetryConfig{MaxAttempts: 2, BaseDelay: time.Millisecond}),
		ossfs.WithProgress(func(ev ossfs.ProgressEvent) {
			if ev.Op == "put" {
				putTransferred = ev.Transferred
			}
			if ev.Op == "get" {
				getTransferred = ev.Transferred
			}
		}),
	)

	// 미들웨어를 여러 겹 감싸도 AsServerSideCopier / AsBatchDeleter가 동작해야 한다.
	copier, ok := ossfs.AsServerSideCopier(wrapped)
	if !ok {
		t.Fatalf("AsServerSideCopier가 래핑 체인에서 memory.Store를 찾지 못함")
	}
	if _, ok := ossfs.AsBatchDeleter(wrapped); !ok {
		t.Fatalf("AsBatchDeleter가 래핑 체인에서 memory.Store를 찾지 못함")
	}

	payload := []byte("hello middleware")
	if _, err := wrapped.Put(ctx, "a.txt", bytes.NewReader(payload), ossfs.PutOptions{ContentLength: int64(len(payload))}); err != nil {
		t.Fatal(err)
	}
	if putTransferred != int64(len(payload)) {
		t.Fatalf("Put 진행률 불일치: got=%d want=%d", putTransferred, len(payload))
	}

	if _, err := copier.Copy(ctx, "a.txt", "b.txt", ossfs.CopyOptions{}); err != nil {
		t.Fatalf("Copy 실패: %v", err)
	}

	rc, _, err := wrapped.Get(ctx, "b.txt", ossfs.GetOptions{RangeEnd: -1})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(got) != string(payload) || getTransferred != int64(len(payload)) {
		t.Fatalf("Get 결과 또는 진행률 불일치: got=%q transferred=%d", got, getTransferred)
	}
	logger.mu.Lock()
	count := len(logger.msgs)
	first := ""
	if count > 0 {
		first = logger.msgs[0]
	}
	logger.mu.Unlock()
	if count == 0 || first != "ossfs operation completed" {
		t.Fatalf("영문 디버그 로그가 기대대로 기록되지 않음: count=%d first=%q", count, first)
	}
}

func TestWithRetryBehavior(t *testing.T) {
	ctx := context.Background()

	// 1. 일시 오류 + io.ReadSeeker → 되감기 후 성공
	flaky := &flakyStore{Store: memory.New(0)}
	flaky.failRemaining.Store(2)
	s := ossfs.WithRetry(ossfs.RetryConfig{MaxAttempts: 3, BaseDelay: time.Millisecond})(flaky)

	payload := []byte("retry payload")
	if _, err := s.Put(ctx, "r.txt", bytes.NewReader(payload), ossfs.PutOptions{}); err != nil {
		t.Fatalf("재시도 후 성공해야 함: %v", err)
	}
	if flaky.attempts.Load() != 3 || string(flaky.lastPutBody) != string(payload) {
		t.Fatalf("재시도 횟수 또는 본문 되감기 오류: attempts=%d body=%q", flaky.attempts.Load(), flaky.lastPutBody)
	}

	// 2. 영구 오류(ErrChecksumMismatch)는 재시도하지 않음
	perm := &flakyStore{Store: memory.New(0), errToReturn: ossfs.ErrChecksumMismatch}
	perm.failRemaining.Store(5)
	ps := ossfs.WithRetry(ossfs.RetryConfig{MaxAttempts: 3, BaseDelay: time.Millisecond})(perm)
	_, err := ps.Put(ctx, "bad.txt", bytes.NewReader(payload), ossfs.PutOptions{})
	if !errors.Is(err, ossfs.ErrChecksumMismatch) {
		t.Fatalf("기대 오류=ErrChecksumMismatch, 실제=%v", err)
	}
	if perm.attempts.Load() != 1 {
		t.Fatalf("영구 오류는 1회만 시도해야 함: attempts=%d", perm.attempts.Load())
	}
}

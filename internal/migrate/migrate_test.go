package migrate_test

import (
	"bytes"
	"context"
	"io"
	"sync/atomic"
	"testing"

	"github.com/jjang-go/oss/internal/migrate"
	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/memory"
)

type countingGetStore struct {
	*memory.Store
	getCalls atomic.Int32
}

func (c *countingGetStore) Unwrap() ossfs.Store { return c.Store }

func (c *countingGetStore) Get(ctx context.Context, key string, opts ossfs.GetOptions) (io.ReadCloser, ossfs.ObjectInfo, error) {
	c.getCalls.Add(1)
	return c.Store.Get(ctx, key, opts)
}

type mockManagedProvider struct {
	called atomic.Int32
}

func (m *mockManagedProvider) Name() string { return "mock-managed" }
func (m *mockManagedProvider) CanHandle(src, dst migrate.Endpoint) bool {
	return src.Driver == "s3-compat" && dst.Driver == "gcs"
}
func (m *mockManagedProvider) TransferObject(ctx context.Context, src, dst migrate.Endpoint, obj ossfs.ObjectInfo, dstKey string, _ migrate.Options) error {
	m.called.Add(1)
	rc, _, err := src.Store.Get(ctx, obj.Key, ossfs.GetOptions{RangeEnd: -1})
	if err != nil {
		return err
	}
	defer rc.Close()
	_, err = dst.Store.Put(ctx, dstKey, rc, ossfs.PutOptions{ContentLength: obj.Size})
	return err
}

func TestAutoStrategySelectionAndNoRelayServerSideCopy(t *testing.T) {
	ctx := context.Background()
	shared := &countingGetStore{Store: memory.New(0)}
	if _, err := shared.Put(ctx, "src/a.txt", bytes.NewReader([]byte("alpha")), ossfs.PutOptions{}); err != nil {
		t.Fatal(err)
	}

	eng := migrate.NewEngine()
	src := migrate.Endpoint{Name: "s1", Driver: "s3", Bucket: "b", EndpointURL: "", Store: shared}
	dst := migrate.Endpoint{Name: "s2", Driver: "s3", Bucket: "b", EndpointURL: "", Store: shared}

	rep, err := eng.Run(ctx, src, dst, "src/", "dst/", migrate.Options{StrategyName: "auto"})
	if err != nil {
		t.Fatalf("server-side migrate failed: %v", err)
	}
	if rep.Strategy != "server-side" || rep.RelaysThroughLocal || rep.Migrated != 1 {
		t.Fatalf("unexpected report: %+v", rep)
	}
	// 서버사이드 복사는 소스 Store.Get을 한 번도 호출하지 않아야 한다.
	if shared.getCalls.Load() != 0 {
		t.Fatalf("expected 0 Get calls for server-side copy, got %d", shared.getCalls.Load())
	}

	// ManagedTransferProvider 등록 시 자동 선택 검증
	migrate.ResetManagedProviders()
	defer migrate.ResetManagedProviders()
	mp := &mockManagedProvider{}
	migrate.RegisterManagedProvider(mp)

	srcCompat := migrate.Endpoint{Name: "m", Driver: "s3-compat", EndpointURL: "http://a", Store: memory.New(0)}
	dstGCS := migrate.Endpoint{Name: "g", Driver: "gcs", EndpointURL: "https://storage.googleapis.com", Store: memory.New(0)}
	strat, err := eng.SelectStrategy(srcCompat, dstGCS, "auto")
	if err != nil || strat.Name() != "managed" || strat.RelaysThroughLocal() {
		t.Fatalf("expected managed strategy, got strat=%v err=%v", strat, err)
	}
}

func TestStreamingWorkerPipeAndResumeSkip(t *testing.T) {
	ctx := context.Background()
	srcMem := memory.New(0)
	dstMem := memory.New(0)

	payload1 := []byte("first streaming file")
	payload2 := []byte("second streaming file")
	_, _ = srcMem.Put(ctx, "data/one.txt", bytes.NewReader(payload1), ossfs.PutOptions{ContentType: "text/plain"})
	_, _ = srcMem.Put(ctx, "data/two.txt", bytes.NewReader(payload2), ossfs.PutOptions{ContentType: "text/plain"})
	total := int64(len(payload1) + len(payload2))

	src := migrate.Endpoint{Name: "src", Driver: "s3", EndpointURL: "http://src", Store: srcMem}
	dst := migrate.Endpoint{Name: "dst", Driver: "s3-compat", EndpointURL: "http://dst", Store: dstMem}
	eng := migrate.NewEngine()

	// DryRun 검증: 대상 저장소에 아무것도 기록되면 안 됨
	dryRep, err := eng.Run(ctx, src, dst, "data/", "migrated/", migrate.Options{DryRun: true})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if dryRep.Strategy != "stream" || !dryRep.RelaysThroughLocal || dryRep.Migrated != 2 {
		t.Fatalf("unexpected dry-run report: %+v", dryRep)
	}
	if _, err := dstMem.Stat(ctx, "migrated/one.txt"); err == nil {
		t.Fatalf("dry-run must not write objects to destination")
	}

	// 1차 실행: 2건 모두 스트리밍 전송
	r1, err := eng.Run(ctx, src, dst, "data/", "migrated/", migrate.Options{})
	if err != nil {
		t.Fatalf("1st run failed: %v", err)
	}
	if r1.Migrated != 2 || r1.Skipped != 0 || r1.BytesTransferred != total {
		t.Fatalf("unexpected 1st run report: %+v", r1)
	}

	// 2차 재실행(이어받기): 0바이트 전송, 전량 절감
	r2, err := eng.Run(ctx, src, dst, "data/", "migrated/", migrate.Options{})
	if err != nil {
		t.Fatalf("2nd run failed: %v", err)
	}
	if r2.Migrated != 0 || r2.Skipped != 2 || r2.BytesTransferred != 0 || r2.BytesSaved != total {
		t.Fatalf("unexpected 2nd run report: %+v", r2)
	}
}

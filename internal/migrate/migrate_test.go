package migrate_test

import (
	"bytes"
	"context"
	"io"
	"sync/atomic"
	"testing"

	"github.com/brianvoe/gofakeit/v7"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
	faker := gofakeit.New(101)
	shared := &countingGetStore{Store: memory.New(0)}
	_, err := shared.Put(ctx, "src/a.txt", bytes.NewReader([]byte(faker.Paragraph(1, 2, 8, " "))), ossfs.PutOptions{})
	require.NoError(t, err)

	eng := migrate.NewEngine()
	src := migrate.Endpoint{Name: "s1", Driver: "s3", Bucket: "b", EndpointURL: "", Store: shared}
	dst := migrate.Endpoint{Name: "s2", Driver: "s3", Bucket: "b", EndpointURL: "", Store: shared}

	rep, err := eng.Run(ctx, src, dst, "src/", "dst/", migrate.Options{StrategyName: "auto"})
	require.NoError(t, err)
	assert.Equal(t, "server-side", rep.Strategy)
	assert.False(t, rep.RelaysThroughLocal)
	assert.Equal(t, 1, rep.Migrated)
	// 서버사이드 복사는 소스 Store.Get을 한 번도 호출하지 않아야 한다.
	assert.Equal(t, int32(0), shared.getCalls.Load())

	// ManagedTransferProvider 등록 시 자동 선택 검증
	migrate.ResetManagedProviders()
	defer migrate.ResetManagedProviders()
	migrate.RegisterManagedProvider(&mockManagedProvider{})

	srcCompat := migrate.Endpoint{Name: "m", Driver: "s3-compat", EndpointURL: "http://a", Store: memory.New(0)}
	dstGCS := migrate.Endpoint{Name: "g", Driver: "gcs", EndpointURL: "https://storage.googleapis.com", Store: memory.New(0)}
	strat, err := eng.SelectStrategy(srcCompat, dstGCS, "auto")
	require.NoError(t, err)
	assert.Equal(t, "managed", strat.Name())
	assert.False(t, strat.RelaysThroughLocal())
}

func TestStreamingWorkerPipeAndResumeSkip(t *testing.T) {
	ctx := context.Background()
	faker := gofakeit.New(202)
	srcMem := memory.New(0)
	dstMem := memory.New(0)

	payload1 := []byte(faker.Paragraph(2, 2, 8, " "))
	payload2 := []byte(faker.Paragraph(2, 3, 10, " "))
	_, err := srcMem.Put(ctx, "data/one.txt", bytes.NewReader(payload1), ossfs.PutOptions{ContentType: "text/plain"})
	require.NoError(t, err)
	_, err = srcMem.Put(ctx, "data/two.txt", bytes.NewReader(payload2), ossfs.PutOptions{ContentType: "text/plain"})
	require.NoError(t, err)
	total := int64(len(payload1) + len(payload2))

	src := migrate.Endpoint{Name: "src", Driver: "s3", EndpointURL: "http://src", Store: srcMem}
	dst := migrate.Endpoint{Name: "dst", Driver: "s3-compat", EndpointURL: "http://dst", Store: dstMem}
	eng := migrate.NewEngine()

	// DryRun 검증: 대상 저장소에 아무것도 기록되면 안 됨
	dryRep, err := eng.Run(ctx, src, dst, "data/", "migrated/", migrate.Options{DryRun: true})
	require.NoError(t, err)
	assert.Equal(t, "stream", dryRep.Strategy)
	assert.True(t, dryRep.RelaysThroughLocal)
	assert.Equal(t, 2, dryRep.Migrated)
	_, err = dstMem.Stat(ctx, "migrated/one.txt")
	require.ErrorIs(t, err, ossfs.ErrNotFound)

	// 1차 실행: 2건 모두 스트리밍 전송
	r1, err := eng.Run(ctx, src, dst, "data/", "migrated/", migrate.Options{})
	require.NoError(t, err)
	assert.Equal(t, 2, r1.Migrated)
	assert.Equal(t, 0, r1.Skipped)
	assert.Equal(t, total, r1.BytesTransferred)

	// 2차 재실행(이어받기): 0바이트 전송, 전량 절감
	r2, err := eng.Run(ctx, src, dst, "data/", "migrated/", migrate.Options{})
	require.NoError(t, err)
	assert.Equal(t, 0, r2.Migrated)
	assert.Equal(t, 2, r2.Skipped)
	assert.Equal(t, int64(0), r2.BytesTransferred)
	assert.Equal(t, total, r2.BytesSaved)
}

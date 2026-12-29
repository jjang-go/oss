package migrate_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

type mockBatchProvider struct {
	name       string
	caps       migrate.ManagedCapabilities
	canHandle  func(src, dst migrate.Endpoint) bool
	runErr     error
	called     atomic.Int32
	lastReq    migrate.ManagedBatchRequest
	manifestOK atomic.Bool
	manifest   string
}

func (m *mockBatchProvider) Name() string                           { return m.name }
func (m *mockBatchProvider) Capabilities() migrate.ManagedCapabilities { return m.caps }
func (m *mockBatchProvider) CanHandle(src, dst migrate.Endpoint) bool {
	if m.canHandle != nil {
		return m.canHandle(src, dst)
	}
	return true
}
func (m *mockBatchProvider) RunBatch(ctx context.Context, req migrate.ManagedBatchRequest, _ migrate.Options) error {
	m.called.Add(1)
	m.lastReq = req
	if req.ManifestKey != "" {
		store := req.Dst.Store
		if req.ManifestLocation == "src" {
			store = req.Src.Store
		}
		rc, _, err := store.Get(ctx, req.ManifestKey, ossfs.GetOptions{RangeEnd: -1})
		if err == nil {
			b, _ := io.ReadAll(rc)
			_ = rc.Close()
			m.manifest = string(b)
			m.manifestOK.Store(true)
		}
	}
	return m.runErr
}

type mockPresignStore struct {
	*memory.Store
	getCalls atomic.Int32
}

func (m *mockPresignStore) Unwrap() ossfs.Store { return m.Store }
func (m *mockPresignStore) Get(ctx context.Context, key string, opts ossfs.GetOptions) (io.ReadCloser, ossfs.ObjectInfo, error) {
	m.getCalls.Add(1)
	return m.Store.Get(ctx, key, opts)
}
func (m *mockPresignStore) PresignGet(_ context.Context, key string, _ time.Duration) (string, error) {
	return "https://signed.example/" + key + "?sig=secret-token", nil
}
func (m *mockPresignStore) PresignPut(_ context.Context, key string, _ time.Duration) (string, error) {
	return "https://signed.example/put/" + key, nil
}

type mockURLCopierStore struct {
	*memory.Store
	mu       sync.Mutex
	seenURLs []string
}

func (m *mockURLCopierStore) Unwrap() ossfs.Store { return m.Store }
func (m *mockURLCopierStore) CopyFromURL(_ context.Context, srcURL, dstKey string, opts ossfs.URLCopyOptions) (ossfs.ObjectInfo, error) {
	m.mu.Lock()
	m.seenURLs = append(m.seenURLs, srcURL)
	m.mu.Unlock()
	return m.Store.Put(context.Background(), dstKey, strings.NewReader("copied-by-server"), ossfs.PutOptions{
		ContentType: opts.ContentType,
		Metadata:    opts.Metadata,
	})
}

type countingListStore struct {
	*memory.Store
	mu           sync.Mutex
	listCalls    atomic.Int32
	listPrefixes []string
}

func (c *countingListStore) Unwrap() ossfs.Store { return c.Store }
func (c *countingListStore) List(ctx context.Context, opts ossfs.ListOptions) (ossfs.ListPage, error) {
	c.listCalls.Add(1)
	c.mu.Lock()
	c.listPrefixes = append(c.listPrefixes, opts.Prefix)
	c.mu.Unlock()
	return c.Store.List(ctx, opts)
}

type concurrentRangeStore struct {
	*memory.Store
	inFlight    atomic.Int32
	maxInFlight atomic.Int32
	mutateAt    int32
	rangeCalls  atomic.Int32
	newETag     string
}

func (c *concurrentRangeStore) Unwrap() ossfs.Store { return c.Store }
func (c *concurrentRangeStore) Get(ctx context.Context, key string, opts ossfs.GetOptions) (io.ReadCloser, ossfs.ObjectInfo, error) {
	cur := c.inFlight.Add(1)
	for {
		prev := c.maxInFlight.Load()
		if cur <= prev || c.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer c.inFlight.Add(-1)

	call := c.rangeCalls.Add(1)
	time.Sleep(15 * time.Millisecond)
	rc, info, err := c.Store.Get(ctx, key, opts)
	if c.mutateAt > 0 && call == c.mutateAt {
		info.ETag = c.newETag
	}
	return rc, info, err
}

type failingPartStore struct {
	*memory.Store
	failPart int
}

func (f *failingPartStore) Unwrap() ossfs.Store { return f.Store }
func (f *failingPartStore) UploadPart(ctx context.Context, key, uploadID string, partNumber int, r io.Reader, size int64, md5Hex string) (ossfs.CompletedPart, error) {
	if partNumber == f.failPart {
		return ossfs.CompletedPart{}, errors.New("injected part upload failure")
	}
	return f.Store.UploadPart(ctx, key, uploadID, partNumber, r, size, md5Hex)
}

func TestDirectionPullPriorityOverPush(t *testing.T) {
	migrate.ResetManagedProviders()
	defer migrate.ResetManagedProviders()

	pushProvider := &mockBatchProvider{
		name: "aws-push",
		caps: migrate.ManagedCapabilities{Direction: migrate.DirectionPush, SupportsPrefix: true},
	}
	pullProvider := &mockBatchProvider{
		name: "gcp-pull",
		caps: migrate.ManagedCapabilities{Direction: migrate.DirectionPull, SupportsPrefix: true},
	}

	// Push를 먼저 등록해도 Pull이 항상 우선 선택되어야 한다.
	migrate.RegisterManagedBatchProvider(pushProvider)
	migrate.RegisterManagedBatchProvider(pullProvider)

	src := migrate.Endpoint{Name: "s3", Driver: "s3", Bucket: "b1", Store: memory.New(0)}
	dst := migrate.Endpoint{Name: "gcs", Driver: "gcs", Bucket: "b2", Store: memory.New(0)}

	got, ok := migrate.FindManagedBatchProvider(src, dst)
	require.True(t, ok)
	assert.Equal(t, "gcp-pull", got.Name())

	// Pull이 없으면 Push가 차선책으로 선택된다.
	migrate.ResetManagedProviders()
	migrate.RegisterManagedBatchProvider(pushProvider)
	got, ok = migrate.FindManagedBatchProvider(src, dst)
	require.True(t, ok)
	assert.Equal(t, "aws-push", got.Name())
}

func TestURLPullStrategyZeroLocalGet(t *testing.T) {
	ctx := context.Background()
	migrate.ResetManagedProviders()
	defer migrate.ResetManagedProviders()

	// URLPull이 가능하면 배치 매니지드 프로바이더보다 우선 선택되어야 한다.
	bp := &mockBatchProvider{
		name: "should-not-run",
		caps: migrate.ManagedCapabilities{Direction: migrate.DirectionPull, SupportsPrefix: true},
	}
	migrate.RegisterManagedBatchProvider(bp)

	src := &mockPresignStore{Store: memory.New(0)}
	dst := &mockURLCopierStore{Store: memory.New(0)}
	_, err := src.Put(ctx, "assets/logo.png", strings.NewReader("png-bytes"), ossfs.PutOptions{ContentType: "image/png"})
	require.NoError(t, err)

	eng := migrate.NewEngine()
	rep, err := eng.Run(ctx,
		migrate.Endpoint{Name: "s3", Driver: "s3", Store: src},
		migrate.Endpoint{Name: "az", Driver: "azblob", Store: dst},
		"assets/", "imported/", migrate.Options{StrategyName: "auto"},
	)
	require.NoError(t, err)
	assert.Equal(t, "url-pull", rep.Strategy)
	assert.False(t, rep.RelaysThroughLocal)
	assert.Equal(t, 1, rep.Migrated)
	assert.Equal(t, int32(0), src.getCalls.Load())
	assert.Equal(t, int32(0), bp.called.Load())
	require.Len(t, dst.seenURLs, 1)
	assert.Contains(t, dst.seenURLs[0], "assets/logo.png")
}

func TestManagedThresholdAutoFallbackAndExplicitOverride(t *testing.T) {
	ctx := context.Background()
	migrate.ResetManagedProviders()
	defer migrate.ResetManagedProviders()

	bp := &mockBatchProvider{
		name: "batch-pull",
		caps: migrate.ManagedCapabilities{Direction: migrate.DirectionPull, SupportsPrefix: true},
	}
	migrate.RegisterManagedBatchProvider(bp)

	srcMem := memory.New(0)
	dstMem := memory.New(0)
	_, err := srcMem.Put(ctx, "p/one.txt", strings.NewReader("small"), ossfs.PutOptions{})
	require.NoError(t, err)

	src := migrate.Endpoint{Name: "s3", Driver: "s3", Store: srcMem}
	dst := migrate.Endpoint{Name: "gcs", Driver: "gcs", Store: dstMem}
	eng := migrate.NewEngine()

	// 임계치 미달 auto 모드 → stream 폴백 + below_managed_threshold 사유 기록
	rep, err := eng.Run(ctx, src, dst, "p/", "p/", migrate.Options{StrategyName: "auto"})
	require.NoError(t, err)
	assert.Equal(t, "stream", rep.Strategy)
	assert.Equal(t, ossfs.ReasonBelowManagedThreshold, rep.FallbackReason)
	assert.Equal(t, int32(0), bp.called.Load())

	// 임계치 미만이어도 --strategy managed 명시 시 배치 프로바이더 실행
	dstMem2 := memory.New(0)
	dst2 := migrate.Endpoint{Name: "gcs", Driver: "gcs", Store: dstMem2}
	rep2, err := eng.Run(ctx, src, dst2, "p/", "p/", migrate.Options{StrategyName: "managed"})
	require.NoError(t, err)
	assert.Equal(t, "managed", rep2.Strategy)
	assert.Empty(t, rep2.FallbackReason)
	assert.Equal(t, int32(1), bp.called.Load())

	// 임계치 이상(ManagedMinObjects=1) auto 모드 → 배치 프로바이더 실행
	rep3, err := eng.Run(ctx, src, dst2, "p/", "p/", migrate.Options{StrategyName: "auto", ManagedMinObjects: 1})
	require.NoError(t, err)
	assert.Equal(t, "managed", rep3.Strategy)
	assert.Equal(t, int32(2), bp.called.Load())
}

func TestPartialMigrationSingleKeyGlobAndExplicitKeys(t *testing.T) {
	ctx := context.Background()
	srcMem := &countingListStore{Store: memory.New(0)}
	dstMem := memory.New(0)
	for _, k := range []string{"d/a.json", "d/sub/b.json", "d/sub/c.tmp", "d/note.md"} {
		_, err := srcMem.Put(ctx, k, strings.NewReader("content-"+k), ossfs.PutOptions{})
		require.NoError(t, err)
	}

	src := migrate.Endpoint{Name: "s", Driver: "s3", EndpointURL: "http://src", Store: srcMem}
	dst := migrate.Endpoint{Name: "d", Driver: "s3-compat", EndpointURL: "http://dst", Store: dstMem}
	eng := migrate.NewEngine()

	// 1. 단일 객체 키 이전 (명시적 목적지 파일명 & 디렉터리 프리픽스)
	rep, err := eng.Run(ctx, src, dst, "d/note.md", "single/renamed.md", migrate.Options{})
	require.NoError(t, err)
	assert.Equal(t, 1, rep.Migrated)
	_, err = dstMem.Stat(ctx, "single/renamed.md")
	require.NoError(t, err)

	// 2. Include/Exclude 중첩 Glob 필터링
	rep, err = eng.Run(ctx, src, dst, "d/", "glob/", migrate.Options{
		Filter: migrate.FilterOptions{
			Include: []string{"**/*.json", "*.tmp"},
			Exclude: []string{"*.tmp"},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, 2, rep.Migrated)
	_, err = dstMem.Stat(ctx, "glob/a.json")
	require.NoError(t, err)
	_, err = dstMem.Stat(ctx, "glob/sub/b.json")
	require.NoError(t, err)
	_, err = dstMem.Stat(ctx, "glob/sub/c.tmp")
	require.ErrorIs(t, err, ossfs.ErrNotFound)

	// 잘못된 Glob 패턴은 Plan에서 즉시 오류 반환
	_, err = eng.Plan(ctx, src, dst, "d/", "glob/", migrate.Options{
		Filter: migrate.FilterOptions{Include: []string{"[unclosed"}},
	})
	require.Error(t, err)

	// 3. 명시적 Keys 지정 시 전체 버킷 List 호출 0회
	beforeLists := srcMem.listCalls.Load()
	keys, err := migrate.ParseKeysReader(strings.NewReader("# comment\n\nd/a.json\nd/a.json\nd/note.md\n"))
	require.NoError(t, err)
	rep, err = eng.Run(ctx, src, dst, "", "keys/", migrate.Options{
		Filter: migrate.FilterOptions{Keys: keys},
	})
	require.NoError(t, err)
	assert.Equal(t, 2, rep.Migrated)
	assert.Equal(t, beforeLists, srcMem.listCalls.Load())
	_, err = dstMem.Stat(ctx, "keys/d/a.json")
	require.NoError(t, err)
	_, err = dstMem.Stat(context.Background(), "keys/d/note.md")
	require.NoError(t, err)

	// 4. IncludePrefixes + IncludeSuffixes + ExcludeSuffixes + 서버사이드 List(Prefix) 최적화 검증
	prefixSrc := &countingListStore{Store: memory.New(0)}
	prefixDst := memory.New(0)
	for _, k := range []string{"logs/2026/a.json", "logs/2026/b.tmp.json", "logs/2025/old.json"} {
		_, err = prefixSrc.Put(ctx, k, strings.NewReader("v-"+k), ossfs.PutOptions{})
		require.NoError(t, err)
	}
	rep, err = eng.Run(ctx,
		migrate.Endpoint{Name: "ps", Driver: "s3", EndpointURL: "http://src", Store: prefixSrc},
		migrate.Endpoint{Name: "pd", Driver: "s3-compat", EndpointURL: "http://dst", Store: prefixDst},
		"logs/", "out/",
		migrate.Options{
			Filter: migrate.FilterOptions{
				IncludePrefixes: []string{"2026/", "2026/sub/"},
				IncludeSuffixes: []string{".json"},
				ExcludeSuffixes: []string{".tmp.json"},
			},
		},
	)
	require.NoError(t, err)
	assert.Equal(t, 1, rep.Migrated)
	assert.Equal(t, []string{"logs/2026/"}, prefixSrc.listPrefixes)
	_, err = prefixDst.Stat(ctx, "out/2026/a.json")
	require.NoError(t, err)
	_, err = prefixDst.Stat(ctx, "out/2026/b.tmp.json")
	require.ErrorIs(t, err, ossfs.ErrNotFound)
	_, err = prefixDst.Stat(ctx, "out/2025/old.json")
	require.ErrorIs(t, err, ossfs.ErrNotFound)
}

func TestBatchManifestLifecycleAndFilterFallback(t *testing.T) {
	ctx := context.Background()
	migrate.ResetManagedProviders()
	defer migrate.ResetManagedProviders()

	srcMem := memory.New(0)
	dstMem := memory.New(0)
	for _, k := range []string{"data/one.json", "data/two.json", "data/skip.tmp"} {
		_, err := srcMem.Put(ctx, k, strings.NewReader("body-"+k), ossfs.PutOptions{})
		require.NoError(t, err)
	}
	src := migrate.Endpoint{Name: "s3", Driver: "s3", Store: srcMem}
	dst := migrate.Endpoint{Name: "gcs", Driver: "gcs", Store: dstMem}
	eng := migrate.NewEngine()

	// 성공 시 매니페스트 업로드 후 자동 삭제 검증
	bp := &mockBatchProvider{
		name: "sts-manifest",
		caps: migrate.ManagedCapabilities{
			Direction:        migrate.DirectionPull,
			SupportsPrefix:   true,
			SupportsManifest: true,
			ManifestLocation: "dst",
		},
	}
	migrate.RegisterManagedBatchProvider(bp)

	rep, err := eng.Run(ctx, src, dst, "data/", "data/", migrate.Options{
		StrategyName:            "auto",
		DisableManagedThreshold: true,
		Filter:                  migrate.FilterOptions{Keys: []string{"one.json", "two.json"}},
	})
	require.NoError(t, err)
	assert.Equal(t, "managed", rep.Strategy)
	assert.True(t, bp.manifestOK.Load())
	assert.Contains(t, bp.manifest, "one.json")
	assert.Contains(t, bp.manifest, "two.json")
	page, err := dstMem.List(ctx, ossfs.ListOptions{Prefix: ".oss-tmp/manifests/", Recursive: true})
	require.NoError(t, err)
	assert.Empty(t, page.Objects)

	// 실패 시에도 임시 매니페스트가 반드시 삭제돼야 한다.
	bp.runErr = errors.New("remote batch failed")
	_, err = eng.Run(ctx, src, dst, "data/", "data/", migrate.Options{
		StrategyName:            "managed",
		DisableManagedThreshold: true,
		Filter:                  migrate.FilterOptions{Keys: []string{"one.json"}},
	})
	require.Error(t, err)
	page, err = dstMem.List(ctx, ossfs.ListOptions{Prefix: ".oss-tmp/manifests/", Recursive: true})
	require.NoError(t, err)
	assert.Empty(t, page.Objects)

	// 매니페스트 미지원 프로바이더: auto → 폴백, managed 명시 → ErrNotSupported
	migrate.ResetManagedProviders()
	noManifest := &mockBatchProvider{
		name: "prefix-only",
		caps: migrate.ManagedCapabilities{
			Direction:      migrate.DirectionPull,
			SupportsPrefix: true,
		},
	}
	migrate.RegisterManagedBatchProvider(noManifest)

	rep, err = eng.Run(ctx, src, dst, "data/", "data/", migrate.Options{
		StrategyName:            "auto",
		DisableManagedThreshold: true,
		Filter:                  migrate.FilterOptions{Include: []string{"*.json"}},
	})
	require.NoError(t, err)
	assert.Equal(t, "stream", rep.Strategy)
	assert.Equal(t, ossfs.ReasonManagedFilterUnsupported, rep.FallbackReason)

	_, err = eng.Run(ctx, src, dst, "data/", "data/", migrate.Options{
		StrategyName:            "managed",
		DisableManagedThreshold: true,
		Filter:                  migrate.FilterOptions{Include: []string{"*.json"}},
	})
	require.ErrorIs(t, err, ossfs.ErrNotSupported)
}

func TestParallelRangeMultipartStreamingAndAbort(t *testing.T) {
	ctx := context.Background()
	payload := bytes.Repeat([]byte("0123456789abcdef"), 1024) // 16 KiB
	wantSHA := sha256.Sum256(payload)
	wantSHAHex := hex.EncodeToString(wantSHA[:])

	srcBase := memory.New(4096)
	_, err := srcBase.Put(ctx, "big.bin", bytes.NewReader(payload), ossfs.PutOptions{
		ContentType:    "application/octet-stream",
		ChecksumSHA256: wantSHAHex,
	})
	require.NoError(t, err)

	// 1. 정상 병렬 Range 멀티파트 전송 (PartSize 4 KiB, PartConcurrency 4 → 4개 파트 병렬 처리)
	src := &concurrentRangeStore{Store: srcBase}
	dst := memory.New(4096)
	eng := migrate.NewEngine()
	rep, err := eng.Run(ctx,
		migrate.Endpoint{Name: "s", Driver: "memory-a", Store: src},
		migrate.Endpoint{Name: "d", Driver: "memory-b", Store: dst},
		"big.bin", "out.bin",
		migrate.Options{StrategyName: "stream", PartSize: 4096, PartConcurrency: 4},
	)
	require.NoError(t, err)
	assert.Equal(t, 1, rep.Migrated)
	assert.Greater(t, src.maxInFlight.Load(), int32(1))
	assert.Equal(t, 0, dst.ActiveMultipartCount())

	info, err := dst.Stat(ctx, "out.bin")
	require.NoError(t, err)
	assert.Equal(t, wantSHAHex, info.Checksums.SHA256)
	assert.Equal(t, 4, info.MultipartPartCount)

	// 2. 파트 업로드 실패 시 AbortMultipart 회수 검증
	failDst := &failingPartStore{Store: memory.New(4096), failPart: 2}
	_, err = eng.Run(ctx,
		migrate.Endpoint{Name: "s", Driver: "memory-a", Store: srcBase},
		migrate.Endpoint{Name: "d", Driver: "memory-b", Store: failDst},
		"big.bin", "fail.bin",
		migrate.Options{StrategyName: "stream", PartSize: 4096, PartConcurrency: 2},
	)
	require.Error(t, err)
	assert.Equal(t, 0, failDst.ActiveMultipartCount())

	// 3. 전송 중 원본 ETag 변경 시 ErrChecksumMismatch 및 AbortMultipart 회수 검증
	mutSrc := &concurrentRangeStore{Store: srcBase, mutateAt: 2, newETag: fmt.Sprintf("%032x", 999)}
	mutDst := memory.New(4096)
	_, err = eng.Run(ctx,
		migrate.Endpoint{Name: "s", Driver: "memory-a", Store: mutSrc},
		migrate.Endpoint{Name: "d", Driver: "memory-b", Store: mutDst},
		"big.bin", "mut.bin",
		migrate.Options{StrategyName: "stream", PartSize: 4096, PartConcurrency: 2},
	)
	require.ErrorIs(t, err, ossfs.ErrChecksumMismatch)
	assert.Equal(t, 0, mutDst.ActiveMultipartCount())
}

func TestMigrateMetadataModesAndPreservation(t *testing.T) {
	ctx := context.Background()
	src := memory.New(0)
	exp := time.Date(2027, 5, 1, 0, 0, 0, 0, time.UTC)
	_, err := src.Put(ctx, "meta/doc.txt", bytes.NewReader([]byte("metadata-payload")), ossfs.PutOptions{
		System: ossfs.SystemMetadata{
			ContentType:        "text/plain",
			CacheControl:       "max-age=120",
			ContentDisposition: "inline",
			ContentEncoding:    "identity",
			ContentLanguage:    "ko",
			Expires:            &exp,
		},
		Metadata: map[string]string{
			"app-env": "prod",
			"note":    "한국어-메타",
		},
	})
	require.NoError(t, err)

	eng := migrate.NewEngine()

	// 1. best-effort: Azure 대상(Expires 미지원)으로 옮길 때 Expires만 제거하고 나머지는 보존한다.
	dstBest := memory.New(0)
	_, err = eng.Run(ctx,
		migrate.Endpoint{Name: "s", Driver: "s3", Store: src},
		migrate.Endpoint{Name: "d", Driver: "azblob", Store: dstBest},
		"meta/", "dst/",
		migrate.Options{StrategyName: "stream", MetadataMode: ossfs.MetadataModeBestEffort},
	)
	require.NoError(t, err)
	gotBest, err := dstBest.Stat(ctx, "dst/doc.txt")
	require.NoError(t, err)
	assert.Equal(t, "text/plain", gotBest.ContentType)
	assert.Equal(t, "max-age=120", gotBest.CacheControl)
	assert.Equal(t, "inline", gotBest.ContentDisposition)
	assert.Equal(t, "identity", gotBest.ContentEncoding)
	assert.Equal(t, "ko", gotBest.ContentLanguage)
	assert.Nil(t, gotBest.Expires)
	assert.Equal(t, "prod", gotBest.Metadata["app-env"])
	assert.Equal(t, "한국어-메타", gotBest.Metadata["note"])

	// 2. strict: Azure 대상에 Expires가 있으면 ErrMetadataInvalid로 차단한다.
	dstStrict := memory.New(0)
	_, err = eng.Run(ctx,
		migrate.Endpoint{Name: "s", Driver: "s3", Store: src},
		migrate.Endpoint{Name: "d", Driver: "azblob", Store: dstStrict},
		"meta/", "dst/",
		migrate.Options{StrategyName: "stream", MetadataMode: ossfs.MetadataModeStrict},
	)
	require.ErrorIs(t, err, ossfs.ErrMetadataInvalid)

	// 3. skip: ContentType만 유지하고 나머지 시스템·사용자 메타데이터는 복사하지 않는다.
	dstSkip := memory.New(0)
	_, err = eng.Run(ctx,
		migrate.Endpoint{Name: "s", Driver: "s3", Store: src},
		migrate.Endpoint{Name: "d", Driver: "s3", Store: dstSkip},
		"meta/", "dst/",
		migrate.Options{StrategyName: "stream", MetadataMode: ossfs.MetadataModeSkip},
	)
	require.NoError(t, err)
	gotSkip, err := dstSkip.Stat(ctx, "dst/doc.txt")
	require.NoError(t, err)
	assert.Equal(t, "text/plain", gotSkip.ContentType)
	assert.Empty(t, gotSkip.CacheControl)
	assert.Empty(t, gotSkip.Metadata)
}

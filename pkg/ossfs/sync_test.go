package ossfs_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/memory"
	"github.com/jjang-go/oss/test/testutil"
)

func TestSyncUploadDownloadIncrementalAndDelete(t *testing.T) {
	ctx := context.Background()
	store := memory.New(0)
	syncer := ossfs.NewSyncer(store)

	// gofakeit 기반 현실 데이터셋 생성 (JSON, CSV, Markdown, Binary)
	srcDir := t.TempDir()
	files := testutil.GenerateDataset(t, srcDir, 42, testutil.DatasetOptions{
		JSONCount:   2,
		CSVCount:    1,
		TextCount:   2,
		BinaryCount: 1,
	})
	totalSize := testutil.TotalBytes(files)

	// 1차 업로드: 전체 전송
	r1, err := syncer.UploadDir(ctx, srcDir, "backup", ossfs.SyncOptions{})
	require.NoError(t, err)
	assert.Equal(t, len(files), r1.Uploaded)
	assert.Equal(t, 0, r1.Skipped)
	assert.Equal(t, totalSize, r1.BytesTransferred)

	// 2차 업로드: 내용 동일 → 전송 바이트 0, 전량 절감
	r2, err := syncer.UploadDir(ctx, srcDir, "backup", ossfs.SyncOptions{})
	require.NoError(t, err)
	assert.Equal(t, 0, r2.Uploaded)
	assert.Equal(t, len(files), r2.Skipped)
	assert.Equal(t, int64(0), r2.BytesTransferred)
	assert.Equal(t, totalSize, r2.BytesSaved)

	// 파일 1개만 수정 후 업로드: 변경된 1건만 전송
	modified := []byte("modified json content")
	require.NoError(t, os.WriteFile(files[0].FullPath, modified, 0o644))
	r3, err := syncer.UploadDir(ctx, srcDir, "backup", ossfs.SyncOptions{})
	require.NoError(t, err)
	assert.Equal(t, 1, r3.Uploaded)
	assert.Equal(t, len(files)-1, r3.Skipped)
	assert.Equal(t, int64(len(modified)), r3.BytesTransferred)

	// DryRun + DeleteExtra 검증: 로컬에 없는 원격 객체 보존
	_, err = store.Put(ctx, "backup/stale.txt", bytes.NewReader([]byte("old")), ossfs.PutOptions{})
	require.NoError(t, err)
	dryRep, err := syncer.UploadDir(ctx, srcDir, "backup", ossfs.SyncOptions{DryRun: true, DeleteExtra: true})
	require.NoError(t, err)
	assert.Equal(t, 1, dryRep.Deleted)
	_, err = store.Stat(ctx, "backup/stale.txt")
	require.NoError(t, err, "DryRun must not delete stale.txt")

	// 실제 DeleteExtra 실행
	delRep, err := syncer.UploadDir(ctx, srcDir, "backup", ossfs.SyncOptions{DeleteExtra: true})
	require.NoError(t, err)
	assert.Equal(t, 1, delRep.Deleted)
	_, err = store.Stat(ctx, "backup/stale.txt")
	require.ErrorIs(t, err, ossfs.ErrNotFound)

	// 다운로드 1차 & 2차 증분 확인
	dstDir := t.TempDir()
	d1, err := syncer.DownloadDir(ctx, "backup", dstDir, ossfs.SyncOptions{})
	require.NoError(t, err)
	assert.Equal(t, len(files), d1.Downloaded)
	assert.Equal(t, 0, d1.Skipped)

	d2, err := syncer.DownloadDir(ctx, "backup", dstDir, ossfs.SyncOptions{})
	require.NoError(t, err)
	assert.Equal(t, 0, d2.Downloaded)
	assert.Equal(t, len(files), d2.Skipped)
	assert.Equal(t, int64(0), d2.BytesTransferred)
}

func TestSyncMultipartAndKMSMetadataSkip(t *testing.T) {
	ctx := context.Background()
	const partSize = 6 * 1024
	store := memory.New(partSize)
	syncer := ossfs.NewSyncer(store)

	dir := t.TempDir()
	// 1. 멀티파트 ETag 일치 스킵
	multiData := bytes.Repeat([]byte("M"), 16*1024)
	multiPath := filepath.Join(dir, "multi.bin")
	require.NoError(t, os.WriteFile(multiPath, multiData, 0o644))
	ev1, err := syncer.UploadFile(ctx, multiPath, "multi.bin", ossfs.SyncOptions{PartSize: partSize})
	require.NoError(t, err)
	assert.Equal(t, "upload", ev1.Action)
	ev2, err := syncer.UploadFile(ctx, multiPath, "multi.bin", ossfs.SyncOptions{PartSize: partSize})
	require.NoError(t, err)
	assert.Equal(t, "skip", ev2.Action)

	// 2. SSE-KMS 시뮬레이션(ETag가 MD5가 아님 + oss-sha256 메타데이터 보유)
	kmsData := []byte("kms encrypted content")
	kmsPath := filepath.Join(dir, "kms.txt")
	require.NoError(t, os.WriteFile(kmsPath, kmsData, 0o644))
	sum := sha256.Sum256(kmsData)
	require.NoError(t, store.SetRawObject("kms.txt", kmsData, ossfs.ObjectInfo{
		ETag:    "not-an-md5-kms-etag-value",
		ModTime: time.Now().Add(-24 * time.Hour),
		Metadata: map[string]string{
			ossfs.MetaKeySHA256: hex.EncodeToString(sum[:]),
		},
	}))
	kmsEv, err := syncer.UploadFile(ctx, kmsPath, "kms.txt", ossfs.SyncOptions{Strategy: ossfs.AutoStrategy{}})
	require.NoError(t, err)
	assert.Equal(t, "skip", kmsEv.Action)
	assert.Equal(t, ossfs.ReasonSHA256Match, kmsEv.Reason)
}

func TestSyncDownloadCorruptionPreservesLocalFile(t *testing.T) {
	ctx := context.Background()
	store := memory.New(0)
	syncer := ossfs.NewSyncer(store)

	_, err := store.Put(ctx, "file.txt", bytes.NewReader([]byte("healthy remote data")), ossfs.PutOptions{})
	require.NoError(t, err)
	require.NoError(t, store.CorruptData("file.txt", []byte("corrupted bytes!!")))

	dir := t.TempDir()
	localPath := filepath.Join(dir, "file.txt")
	originalLocal := []byte("preserve existing local file")
	require.NoError(t, os.WriteFile(localPath, originalLocal, 0o644))

	_, err = syncer.DownloadFile(ctx, "file.txt", localPath, ossfs.SyncOptions{Force: true})
	require.ErrorIs(t, err, ossfs.ErrChecksumMismatch)

	got, readErr := os.ReadFile(localPath)
	require.NoError(t, readErr)
	assert.Equal(t, originalLocal, got)
}

type spyListStore struct {
	*memory.Store
	mu           sync.Mutex
	listPrefixes []string
}

func (s *spyListStore) Unwrap() ossfs.Store { return s.Store }

func (s *spyListStore) List(ctx context.Context, opts ossfs.ListOptions) (ossfs.ListPage, error) {
	s.mu.Lock()
	s.listPrefixes = append(s.listPrefixes, opts.Prefix)
	s.mu.Unlock()
	return s.Store.List(ctx, opts)
}

func (s *spyListStore) resetPrefixes() {
	s.mu.Lock()
	s.listPrefixes = nil
	s.mu.Unlock()
}

func (s *spyListStore) prefixes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make([]string, len(s.listPrefixes))
	copy(cp, s.listPrefixes)
	return cp
}

func TestSyncUnifiedFilterPrefixOptimizationAndDeleteGuard(t *testing.T) {
	ctx := context.Background()
	store := &spyListStore{Store: memory.New(0)}
	syncer := ossfs.NewSyncer(store)

	srcDir := t.TempDir()
	writeFile := func(rel, body string) {
		full := filepath.Join(srcDir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(body), 0o644))
	}
	writeFile("2026/01/a.json", "a")
	writeFile("2026/02/b.json", "b")
	writeFile("2026/02/b.tmp.json", "skip-tmp-suffix")
	writeFile("2026/tmp/c.json", "skip-exclude-prefix")
	writeFile("2025/old.json", "skip-outside-prefix")

	// 원격에 범위 밖 파일과 범위 안 잉여 파일을 미리 둔다.
	_, err := store.Put(ctx, "root/2025/keep-remote.json", bytes.NewReader([]byte("keep")), ossfs.PutOptions{})
	require.NoError(t, err)
	_, err = store.Put(ctx, "root/2026/01/stale.json", bytes.NewReader([]byte("stale")), ossfs.PutOptions{})
	require.NoError(t, err)

	filter := ossfs.Filter{
		IncludePrefixes: []string{"2026/", "2026/01/"},
		ExcludePrefixes: []string{"2026/tmp/"},
		IncludeSuffixes: []string{".json"},
		ExcludeSuffixes: []string{".tmp.json"},
	}

	rep, err := syncer.UploadDir(ctx, srcDir, "root/", ossfs.SyncOptions{
		Filter:      filter,
		DeleteExtra: true,
	})
	require.NoError(t, err)
	assert.Equal(t, 2, rep.Uploaded)
	assert.Equal(t, 1, rep.Deleted)
	// 루트("root/") 전체 List 대신 축약된 "root/2026/"만 호출해야 한다.
	assert.Equal(t, []string{"root/2026/"}, store.prefixes())

	// 범위 안 잉여 객체는 삭제되고 범위 밖 객체는 보존돼야 한다.
	_, err = store.Stat(ctx, "root/2026/01/stale.json")
	require.ErrorIs(t, err, ossfs.ErrNotFound)
	_, err = store.Stat(ctx, "root/2025/keep-remote.json")
	require.NoError(t, err)
	_, err = store.Stat(ctx, "root/2026/02/b.tmp.json")
	require.ErrorIs(t, err, ossfs.ErrNotFound)
	_, err = store.Stat(ctx, "root/2026/tmp/c.json")
	require.ErrorIs(t, err, ossfs.ErrNotFound)

	// 다운로드 + DeleteExtra 범위 가드 및 서버사이드 List(Prefix) 최적화 검증
	dstDir := t.TempDir()
	outsideLocal := filepath.Join(dstDir, "2025", "keep-local.json")
	staleLocal := filepath.Join(dstDir, "2026", "01", "stale-local.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(outsideLocal), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Dir(staleLocal), 0o755))
	require.NoError(t, os.WriteFile(outsideLocal, []byte("keep-local"), 0o644))
	require.NoError(t, os.WriteFile(staleLocal, []byte("stale-local"), 0o644))

	store.resetPrefixes()
	dRep, err := syncer.DownloadDir(ctx, "root/", dstDir, ossfs.SyncOptions{
		Filter:      filter,
		DeleteExtra: true,
	})
	require.NoError(t, err)
	assert.Equal(t, 2, dRep.Downloaded)
	assert.Equal(t, 1, dRep.Deleted)
	assert.Equal(t, []string{"root/2026/"}, store.prefixes())
	_, err = os.Stat(outsideLocal)
	require.NoError(t, err)
	_, err = os.Stat(staleLocal)
	require.ErrorIs(t, err, os.ErrNotExist)

	// Keys 명시 시 전체 List 호출이 0회여야 한다.
	store.resetPrefixes()
	kRep, err := syncer.UploadDir(ctx, srcDir, "bykey/", ossfs.SyncOptions{
		Filter:      ossfs.Filter{Keys: []string{"2026/01/a.json"}},
		DeleteExtra: true,
	})
	require.NoError(t, err)
	assert.Equal(t, 1, kRep.Uploaded)
	assert.Empty(t, store.prefixes())

	store.resetPrefixes()
	kDown, err := syncer.DownloadDir(ctx, "bykey/", t.TempDir(), ossfs.SyncOptions{
		Filter: ossfs.Filter{Keys: []string{"2026/01/a.json"}},
	})
	require.NoError(t, err)
	assert.Equal(t, 1, kDown.Downloaded)
	assert.Empty(t, store.prefixes())
}

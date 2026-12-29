package ossfs_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/memory"
)

type interruptingReader struct {
	r     io.Reader
	limit int64
	read  int64
}

func (ir *interruptingReader) Read(p []byte) (int, error) {
	if ir.read >= ir.limit {
		return 0, errors.New("simulated network drop")
	}
	remain := ir.limit - ir.read
	if int64(len(p)) > remain {
		p = p[:remain]
	}
	n, err := ir.r.Read(p)
	ir.read += int64(n)
	return n, err
}

type flakyDownloadStore struct {
	*memory.Store
	dropOnce        atomic.Bool
	dropAt          int64
	totalReadOffset []int64
	mu              sync.Mutex
}

func (f *flakyDownloadStore) Unwrap() ossfs.Store { return f.Store }

func (f *flakyDownloadStore) Get(ctx context.Context, key string, opts ossfs.GetOptions) (io.ReadCloser, ossfs.ObjectInfo, error) {
	f.mu.Lock()
	f.totalReadOffset = append(f.totalReadOffset, opts.RangeStart)
	f.mu.Unlock()
	rc, info, err := f.Store.Get(ctx, key, opts)
	if err != nil {
		return nil, info, err
	}
	if f.dropOnce.CompareAndSwap(true, false) {
		return struct {
			io.Reader
			io.Closer
		}{
			Reader: &interruptingReader{r: rc, limit: f.dropAt},
			Closer: rc,
		}, info, nil
	}
	return rc, info, nil
}

type flakyUploadStore struct {
	*memory.Store
	failPart     int
	failOnce     atomic.Bool
	mu           sync.Mutex
	uploadedList []int
}

func (f *flakyUploadStore) Unwrap() ossfs.Store { return f.Store }

func (f *flakyUploadStore) UploadPart(ctx context.Context, key, uploadID string, partNumber int, r io.Reader, size int64, md5Hex string) (ossfs.CompletedPart, error) {
	f.mu.Lock()
	f.uploadedList = append(f.uploadedList, partNumber)
	f.mu.Unlock()
	if partNumber == f.failPart && f.failOnce.CompareAndSwap(true, false) {
		return ossfs.CompletedPart{}, errors.New("simulated part upload failure")
	}
	return f.Store.UploadPart(ctx, key, uploadID, partNumber, r, size, md5Hex)
}

func TestDownloadResumeAndETagChange(t *testing.T) {
	ctx := context.Background()
	mem := memory.New(0)
	payload := bytes.Repeat([]byte("0123456789abcdef"), 1024) // 16 KiB
	shaSum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(shaSum[:])

	_, err := mem.Put(ctx, "big.bin", bytes.NewReader(payload), ossfs.PutOptions{
		ChecksumSHA256: wantSHA,
	})
	if err != nil {
		t.Fatal(err)
	}

	flaky := &flakyDownloadStore{Store: mem, dropAt: int64(len(payload) / 2)}
	flaky.dropOnce.Store(true)

	dir := t.TempDir()
	dst := filepath.Join(dir, "big.bin")
	syncer := ossfs.NewSyncer(flaky)

	// 1차 시도: 절반에서 중단되고 .oss.part 및 메타 파일이 유지돼야 한다.
	if _, err := syncer.DownloadFile(ctx, "big.bin", dst, ossfs.SyncOptions{Resume: true}); err == nil {
		t.Fatal("expected simulated download drop error")
	}
	if _, err := os.Stat(dst + ".oss.part"); err != nil {
		t.Fatalf("expected .oss.part to remain after drop: %v", err)
	}

	// 2차 시도: 절반 오프셋부터 이어받아 최종 파일 해시가 일치해야 한다.
	ev, err := syncer.DownloadFile(ctx, "big.bin", dst, ossfs.SyncOptions{Resume: true})
	if err != nil {
		t.Fatalf("resume download failed: %v", err)
	}
	if ev.Reason != ossfs.ReasonResumed || ev.ResumedBytes != int64(len(payload)/2) {
		t.Fatalf("unexpected resume event: %+v", ev)
	}
	if flaky.totalReadOffset[1] != int64(len(payload)/2) {
		t.Fatalf("expected second Get RangeStart=%d, got %d", len(payload)/2, flaky.totalReadOffset[1])
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("downloaded file mismatch: err=%v len=%d", err, len(got))
	}
	if _, err := os.Stat(dst + ".oss.part"); !os.IsNotExist(err) {
		t.Fatal("expected .oss.part removed after completion")
	}

	// 원격 ETag가 달라지면 기존 임시 파일을 폐기하고 0부터 다시 받아야 한다.
	existingContent := []byte("keep-safe-on-corruption")
	if err := os.WriteFile(dst, existingContent, 0o644); err != nil {
		t.Fatal(err)
	}
	flaky.dropOnce.Store(true)
	if _, err := syncer.DownloadFile(ctx, "big.bin", dst, ossfs.SyncOptions{Resume: true, Force: true}); err == nil {
		t.Fatal("expected drop")
	}
	newPayload := bytes.Repeat([]byte("fedcba9876543210"), 1024)
	if _, err := mem.Put(ctx, "big.bin", bytes.NewReader(newPayload), ossfs.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	flaky.mu.Lock()
	flaky.totalReadOffset = nil
	flaky.mu.Unlock()

	ev, err = syncer.DownloadFile(ctx, "big.bin", dst, ossfs.SyncOptions{Resume: true, Force: true})
	if err != nil {
		t.Fatalf("redownload after ETag change failed: %v", err)
	}
	if ev.ResumedBytes != 0 || flaky.totalReadOffset[0] != 0 {
		t.Fatalf("expected full redownload after ETag change, ev=%+v offsets=%v", ev, flaky.totalReadOffset)
	}
	got, _ = os.ReadFile(dst)
	if !bytes.Equal(got, newPayload) {
		t.Fatal("expected new payload after ETag change")
	}
}

func TestDownloadResumeCorruptionPreservesExistingFile(t *testing.T) {
	ctx := context.Background()
	mem := memory.New(0)
	payload := bytes.Repeat([]byte("A"), 4096)
	_, err := mem.Put(ctx, "doc.bin", bytes.NewReader(payload), ossfs.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// 본문을 변조해 완료 시점 해시 검증 실패를 유발한다.
	if err := mem.CorruptData("doc.bin", bytes.Repeat([]byte("B"), 4096)); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	dst := filepath.Join(dir, "doc.bin")
	orig := []byte("healthy-existing-file")
	if err := os.WriteFile(dst, orig, 0o644); err != nil {
		t.Fatal(err)
	}

	syncer := ossfs.NewSyncer(mem)
	_, err = syncer.DownloadFile(ctx, "doc.bin", dst, ossfs.SyncOptions{Resume: true, Force: true})
	if !errors.Is(err, ossfs.ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch, got %v", err)
	}
	got, _ := os.ReadFile(dst)
	if !bytes.Equal(got, orig) {
		t.Fatalf("existing healthy file was overwritten: %q", string(got))
	}
	if _, err := os.Stat(dst + ".oss.part"); !os.IsNotExist(err) {
		t.Fatal("expected corrupted .oss.part removed")
	}
}

func TestUploadResumeSkipsUploadedParts(t *testing.T) {
	ctx := context.Background()
	mem := memory.New(1024)
	flaky := &flakyUploadStore{Store: mem, failPart: 3}
	flaky.failOnce.Store(true)

	dir := t.TempDir()
	cpDir := filepath.Join(dir, "cp")
	src := filepath.Join(dir, "4parts.bin")
	payload := bytes.Repeat([]byte("Z"), 4*1024) // 4 parts of 1024B
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	syncer := ossfs.NewSyncer(flaky)
	opts := ossfs.SyncOptions{
		PartSize:      1024,
		Resume:        true,
		CheckpointDir: cpDir,
	}

	// 1차 시도: 3번 파트에서 실패하고 세션은 회수되지 않아야 한다.
	if _, err := syncer.UploadFile(ctx, src, "4parts.bin", opts); err == nil {
		t.Fatal("expected simulated part 3 failure")
	}
	if mem.ActiveMultipartCount() != 1 {
		t.Fatalf("expected 1 active session preserved in resume mode, got %d", mem.ActiveMultipartCount())
	}

	flaky.mu.Lock()
	flaky.uploadedList = nil
	flaky.mu.Unlock()

	// 2차 시도: 1·2번 파트는 재전송되지 않고 3·4번 파트만 올라가야 한다.
	ev, err := syncer.UploadFile(ctx, src, "4parts.bin", opts)
	if err != nil {
		t.Fatalf("resume upload failed: %v", err)
	}
	if ev.Reason != ossfs.ReasonResumed || ev.ResumedBytes != 2048 {
		t.Fatalf("unexpected resume upload event: %+v", ev)
	}
	flaky.mu.Lock()
	gotParts := append([]int(nil), flaky.uploadedList...)
	flaky.mu.Unlock()
	if len(gotParts) != 2 || gotParts[0] != 3 || gotParts[1] != 4 {
		t.Fatalf("expected only parts [3 4] uploaded on resume, got %v", gotParts)
	}
	if mem.ActiveMultipartCount() != 0 {
		t.Fatalf("expected 0 active sessions after completion, got %d", mem.ActiveMultipartCount())
	}

	rc, _, err := mem.Get(ctx, "4parts.bin", ossfs.GetOptions{RangeEnd: -1})
	if err != nil {
		t.Fatal(err)
	}
	gotData, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(gotData, payload) {
		t.Fatal("uploaded payload mismatch after resume")
	}
}

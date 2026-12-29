package ossfs_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/memory"
)

func TestChunkIndexRoundTripAndLimit(t *testing.T) {
	data := bytes.Repeat([]byte("chunk-data-0123456789"), 256) // 5376 bytes
	fullSHA, _, chunks, err := ossfs.ComputeReadSeekerChunks(bytes.NewReader(data), int64(len(data)), 1024)
	if err != nil {
		t.Fatal(err)
	}
	wantSum := sha256.Sum256(data)
	if fullSHA != hex.EncodeToString(wantSum[:]) || len(chunks) != 6 {
		t.Fatalf("unexpected chunks: sha=%s count=%d", fullSHA, len(chunks))
	}

	enc := ossfs.EncodeChunkIndex(1024, chunks)
	if enc == "" {
		t.Fatal("expected non-empty encoded chunk index")
	}
	ps, dec, ok := ossfs.DecodeChunkIndex(enc)
	if !ok || ps != 1024 || len(dec) != len(chunks) {
		t.Fatalf("DecodeChunkIndex failed: ok=%v ps=%d len=%d", ok, ps, len(dec))
	}
	for i := range chunks {
		if dec[i].Size != chunks[i].Size || dec[i].SHA256 != chunks[i].SHA256 || dec[i].Offset != chunks[i].Offset {
			t.Fatalf("chunk %d mismatch: got=%+v want=%+v", i, dec[i], chunks[i])
		}
	}

	// 한도(MaxChunkIndexBytes) 초과 시 빈 문자열 반환
	tooMany := make([]ossfs.ChunkHash, 100)
	for i := range tooMany {
		tooMany[i] = ossfs.ChunkHash{Size: 5242880, SHA256: "0123456789abcdef"}
	}
	if got := ossfs.EncodeChunkIndex(5242880, tooMany); got != "" {
		t.Fatalf("expected empty string when index exceeds limit, got len=%d", len(got))
	}
}

func TestComputePrefixAndFullSHA256(t *testing.T) {
	prefix := []byte("hello-prefix-")
	tail := []byte("appended-tail-data")
	full := append(append([]byte(nil), prefix...), tail...)

	pSHA, fSHA, err := ossfs.ComputePrefixAndFullSHA256(bytes.NewReader(full), int64(len(prefix)), int64(len(full)))
	if err != nil {
		t.Fatal(err)
	}
	wantP := sha256.Sum256(prefix)
	wantF := sha256.Sum256(full)
	if pSHA != hex.EncodeToString(wantP[:]) || fSHA != hex.EncodeToString(wantF[:]) {
		t.Fatalf("hash mismatch: prefix=%s full=%s", pSHA, fSHA)
	}
}

func TestSyncerDeltaUploadWithMemoryStore(t *testing.T) {
	ctx := context.Background()
	store := memory.New(1024)
	dir := t.TempDir()
	src := filepath.Join(dir, "delta.bin")

	orig := bytes.Repeat([]byte("A"), 4*1024)
	if err := os.WriteFile(src, orig, 0o644); err != nil {
		t.Fatal(err)
	}

	syncer := ossfs.NewSyncer(store)
	ev1, err := syncer.UploadFile(ctx, src, "delta.bin", ossfs.SyncOptions{PartSize: 1024, Delta: true})
	if err != nil {
		t.Fatal(err)
	}
	if ev1.ReusedBytes != 0 {
		t.Fatalf("first upload should not reuse bytes, got %+v", ev1)
	}

	// 마지막 1 KiB 블록만 수정 후 재업로드
	mod := append([]byte(nil), orig...)
	copy(mod[3*1024:], bytes.Repeat([]byte("B"), 1024))
	if err := os.WriteFile(src, mod, 0o644); err != nil {
		t.Fatal(err)
	}

	ev2, err := syncer.UploadFile(ctx, src, "delta.bin", ossfs.SyncOptions{PartSize: 1024, Delta: true})
	if err != nil {
		t.Fatal(err)
	}
	if ev2.Reason != ossfs.ReasonDelta || ev2.ReusedBytes != 3*1024 {
		t.Fatalf("expected delta reuse of 3072 bytes, got %+v", ev2)
	}

	var rep ossfs.SyncReport
	rep.BytesTransferred = 0
	// UploadDir 리포트 집계 확인
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	mod2 := append([]byte(nil), mod...)
	copy(mod2[1024:2048], bytes.Repeat([]byte("C"), 1024))
	if err := os.WriteFile(src, mod2, 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err = syncer.UploadDir(ctx, dir, "", ossfs.SyncOptions{PartSize: 1024, Delta: true})
	if err != nil {
		t.Fatal(err)
	}
	if rep.BytesReused != 3*1024 || rep.BytesTransferred != 1024 {
		t.Fatalf("unexpected report: reused=%d transferred=%d saved=%d", rep.BytesReused, rep.BytesTransferred, rep.BytesSaved)
	}
}

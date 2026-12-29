package mount_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jjang-go/oss/internal/mount"
	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/memory"
)

type countingStore struct {
	*memory.Store
	getCalls atomic.Int32
}

func (c *countingStore) Unwrap() ossfs.Store { return c.Store }

func (c *countingStore) Get(ctx context.Context, key string, opts ossfs.GetOptions) (io.ReadCloser, ossfs.ObjectInfo, error) {
	c.getCalls.Add(1)
	return c.Store.Get(ctx, key, opts)
}

func TestVFSReadCacheWriteBufferConflictAndFlush(t *testing.T) {
	ctx := context.Background()
	mem := &countingStore{Store: memory.New(0)}
	vfs, err := mount.NewVFS(mem, mount.Options{CacheMode: "writes"})
	if err != nil {
		t.Fatal(err)
	}
	defer vfs.Close(ctx)

	// 1. 쓰기 버퍼링 → 닫기 시 원격 업로드 + MD5/SHA-256 검증
	payload := []byte("buffered mount content")
	w, err := vfs.OpenWrite(ctx, "docs/note.txt", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("staged write close failed: %v", err)
	}

	info, err := mem.Stat(ctx, "docs/note.txt")
	if err != nil {
		t.Fatal(err)
	}
	wantMD5 := md5.Sum(payload)
	wantSHA := sha256.Sum256(payload)
	if info.Checksums.MD5 != hex.EncodeToString(wantMD5[:]) || info.Checksums.SHA256 != hex.EncodeToString(wantSHA[:]) {
		t.Fatalf("checksum mismatch: %+v", info.Checksums)
	}

	// 2. 읽기 캐시 히트 검증 (두 번째 읽기는 원격 Get 호출 없음)
	r1, _, err := vfs.OpenRead(ctx, "docs/note.txt")
	if err != nil {
		t.Fatal(err)
	}
	b1, _ := io.ReadAll(r1)
	_ = r1.Close()
	if string(b1) != string(payload) {
		t.Fatalf("read mismatch: %q", string(b1))
	}
	r2, _, err := vfs.OpenRead(ctx, "docs/note.txt")
	if err != nil {
		t.Fatal(err)
	}
	_ = r2.Close()
	if mem.getCalls.Load() != 1 || vfs.Stats().CacheHits != 1 {
		t.Fatalf("expected 1 remote Get and 1 cache hit: gets=%d stats=%+v", mem.getCalls.Load(), vfs.Stats())
	}

	// 3. 동시 수정 충돌 감지 (원격 ETag 변경 후 닫기 시 ErrConflict)
	cw, err := vfs.OpenWrite(ctx, "docs/note.txt", true)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = cw.Write([]byte("stale writer"))
	// 외부에서 원격 객체 수정
	if _, err := mem.Put(ctx, "docs/note.txt", bytes.NewReader([]byte("remote winner")), ossfs.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := cw.Close(); !errors.Is(err, mount.ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}
	// 원격 내용 보존 확인
	rc, _, _ := mem.Get(ctx, "docs/note.txt", ossfs.GetOptions{RangeEnd: -1})
	winner, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(winner) != "remote winner" {
		t.Fatalf("remote object was overwritten on conflict: %q", string(winner))
	}

	// 4. 안전 언마운트(FlushAll) 검증
	unflushed, err := vfs.OpenWrite(ctx, "docs/pending.txt", true)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = unflushed.Write([]byte("saved on unmount"))
	if vfs.Stats().DirtyCount != 1 {
		t.Fatalf("expected 1 dirty file")
	}
	if errs := vfs.FlushAll(ctx); len(errs) != 0 {
		t.Fatalf("FlushAll failed: %+v", errs)
	}
	if vfs.Stats().DirtyCount != 0 {
		t.Fatalf("expected 0 dirty files after FlushAll")
	}
	if _, err := mem.Stat(ctx, "docs/pending.txt"); err != nil {
		t.Fatalf("pending.txt was not flushed: %v", err)
	}
}

func TestVFSReadOnlyMode(t *testing.T) {
	ctx := context.Background()
	vfs, err := mount.NewVFS(memory.New(0), mount.Options{CacheMode: "read-only"})
	if err != nil {
		t.Fatal(err)
	}
	defer vfs.Close(ctx)

	if _, err := vfs.OpenWrite(ctx, "a.txt", true); !errors.Is(err, mount.ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly on OpenWrite, got %v", err)
	}
	if err := vfs.Mkdir(ctx, "dir"); !errors.Is(err, mount.ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly on Mkdir, got %v", err)
	}
	if err := vfs.Remove(ctx, "a.txt"); !errors.Is(err, mount.ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly on Remove, got %v", err)
	}
}

func TestWebDAVEndToEnd(t *testing.T) {
	ctx := context.Background()
	mem := memory.New(0)
	vfs, err := mount.NewVFS(mem, mount.Options{CacheMode: "writes"})
	if err != nil {
		t.Fatal(err)
	}
	defer vfs.Close(ctx)

	ts := httptest.NewServer(mount.NewWebDAVHandler(vfs))
	defer ts.Close()

	// MKCOL
	req, _ := http.NewRequest("MKCOL", ts.URL+"/folder", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != http.StatusCreated {
		t.Fatalf("MKCOL failed: res=%v err=%v", res, err)
	}
	_ = res.Body.Close()

	// PUT
	req, _ = http.NewRequest(http.MethodPut, ts.URL+"/folder/hello.txt", strings.NewReader("webdav ok"))
	res, err = http.DefaultClient.Do(req)
	if err != nil || (res.StatusCode != http.StatusCreated && res.StatusCode != http.StatusNoContent) {
		t.Fatalf("PUT failed: res=%v err=%v", res, err)
	}
	_ = res.Body.Close()

	// GET
	res, err = http.Get(ts.URL + "/folder/hello.txt")
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("GET failed: res=%v err=%v", res, err)
	}
	got, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if string(got) != "webdav ok" {
		t.Fatalf("GET body mismatch: %q", string(got))
	}

	// PROPFIND
	req, _ = http.NewRequest("PROPFIND", ts.URL+"/folder/", nil)
	req.Header.Set("Depth", "1")
	res, err = http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != http.StatusMultiStatus {
		t.Fatalf("PROPFIND failed: res=%v err=%v", res, err)
	}
	pfBody, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if !strings.Contains(string(pfBody), "hello.txt") {
		t.Fatalf("PROPFIND response missing hello.txt: %s", pfBody)
	}

	// MOVE
	req, _ = http.NewRequest("MOVE", ts.URL+"/folder/hello.txt", nil)
	req.Header.Set("Destination", ts.URL+"/folder/moved.txt")
	res, err = http.DefaultClient.Do(req)
	if err != nil || (res.StatusCode != http.StatusCreated && res.StatusCode != http.StatusNoContent) {
		t.Fatalf("MOVE failed: res=%v err=%v", res, err)
	}
	_ = res.Body.Close()

	// DELETE
	req, _ = http.NewRequest(http.MethodDelete, ts.URL+"/folder/moved.txt", nil)
	res, err = http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE failed: res=%v err=%v", res, err)
	}
	_ = res.Body.Close()
}

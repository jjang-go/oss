package mount_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/brianvoe/gofakeit/v7"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
	faker := gofakeit.New(303)
	mem := &countingStore{Store: memory.New(0)}
	vfs, err := mount.NewVFS(mem, mount.Options{CacheMode: "writes"})
	require.NoError(t, err)
	defer vfs.Close(ctx)

	// 1. 쓰기 버퍼링 → 닫기 시 원격 업로드 + MD5/SHA-256 검증
	payload := []byte(faker.Paragraph(2, 3, 10, " "))
	w, err := vfs.OpenWrite(ctx, "docs/note.txt", true)
	require.NoError(t, err)
	_, err = w.Write(payload)
	require.NoError(t, err)
	require.NoError(t, w.Close())

	info, err := mem.Stat(ctx, "docs/note.txt")
	require.NoError(t, err)
	wantMD5 := md5.Sum(payload)
	wantSHA := sha256.Sum256(payload)
	assert.Equal(t, hex.EncodeToString(wantMD5[:]), info.Checksums.MD5)
	assert.Equal(t, hex.EncodeToString(wantSHA[:]), info.Checksums.SHA256)

	// 2. 읽기 캐시 히트 검증 (두 번째 읽기는 원격 Get 호출 없음)
	r1, _, err := vfs.OpenRead(ctx, "docs/note.txt")
	require.NoError(t, err)
	b1, err := io.ReadAll(r1)
	require.NoError(t, err)
	require.NoError(t, r1.Close())
	assert.Equal(t, payload, b1)

	r2, _, err := vfs.OpenRead(ctx, "docs/note.txt")
	require.NoError(t, err)
	require.NoError(t, r2.Close())
	assert.Equal(t, int32(1), mem.getCalls.Load())
	assert.Equal(t, int64(1), vfs.Stats().CacheHits)

	// 3. 동시 수정 충돌 감지 (원격 ETag 변경 후 닫기 시 ErrConflict)
	cw, err := vfs.OpenWrite(ctx, "docs/note.txt", true)
	require.NoError(t, err)
	_, err = cw.Write([]byte("stale writer"))
	require.NoError(t, err)
	_, err = mem.Put(ctx, "docs/note.txt", bytes.NewReader([]byte("remote winner")), ossfs.PutOptions{})
	require.NoError(t, err)
	require.ErrorIs(t, cw.Close(), mount.ErrConflict)

	rc, _, err := mem.Get(ctx, "docs/note.txt", ossfs.GetOptions{RangeEnd: -1})
	require.NoError(t, err)
	winner, _ := io.ReadAll(rc)
	_ = rc.Close()
	assert.Equal(t, "remote winner", string(winner))

	// 4. 안전 언마운트(FlushAll) 검증
	unflushed, err := vfs.OpenWrite(ctx, "docs/pending.txt", true)
	require.NoError(t, err)
	_, err = unflushed.Write([]byte("saved on unmount"))
	require.NoError(t, err)
	assert.Equal(t, 1, vfs.Stats().DirtyCount)
	assert.Empty(t, vfs.FlushAll(ctx))
	assert.Equal(t, 0, vfs.Stats().DirtyCount)
	_, err = mem.Stat(ctx, "docs/pending.txt")
	require.NoError(t, err)
}

func TestVFSReadOnlyMode(t *testing.T) {
	ctx := context.Background()
	vfs, err := mount.NewVFS(memory.New(0), mount.Options{CacheMode: "read-only"})
	require.NoError(t, err)
	defer vfs.Close(ctx)

	_, err = vfs.OpenWrite(ctx, "a.txt", true)
	assert.ErrorIs(t, err, mount.ErrReadOnly)
	assert.ErrorIs(t, vfs.Mkdir(ctx, "dir"), mount.ErrReadOnly)
	assert.ErrorIs(t, vfs.Remove(ctx, "a.txt"), mount.ErrReadOnly)
}

func TestWebDAVEndToEnd(t *testing.T) {
	ctx := context.Background()
	faker := gofakeit.New(404)
	body := faker.Sentence(12)

	vfs, err := mount.NewVFS(memory.New(0), mount.Options{CacheMode: "writes"})
	require.NoError(t, err)
	defer vfs.Close(ctx)

	ts := httptest.NewServer(mount.NewWebDAVHandler(vfs))
	defer ts.Close()

	// MKCOL
	req, _ := http.NewRequest("MKCOL", ts.URL+"/folder", nil)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	assert.Equal(t, http.StatusCreated, res.StatusCode)
	_ = res.Body.Close()

	// PUT
	req, _ = http.NewRequest(http.MethodPut, ts.URL+"/folder/hello.txt", strings.NewReader(body))
	res, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	assert.Contains(t, []int{http.StatusCreated, http.StatusNoContent}, res.StatusCode)
	_ = res.Body.Close()

	// GET
	res, err = http.Get(ts.URL + "/folder/hello.txt")
	require.NoError(t, err)
	got, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.Equal(t, body, string(got))

	// PROPFIND
	req, _ = http.NewRequest("PROPFIND", ts.URL+"/folder/", nil)
	req.Header.Set("Depth", "1")
	res, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	pfBody, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	assert.Equal(t, http.StatusMultiStatus, res.StatusCode)
	assert.Contains(t, string(pfBody), "hello.txt")

	// MOVE
	req, _ = http.NewRequest("MOVE", ts.URL+"/folder/hello.txt", nil)
	req.Header.Set("Destination", ts.URL+"/folder/moved.txt")
	res, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	assert.Contains(t, []int{http.StatusCreated, http.StatusNoContent}, res.StatusCode)
	_ = res.Body.Close()

	// DELETE
	req, _ = http.NewRequest(http.MethodDelete, ts.URL+"/folder/moved.txt", nil)
	res, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, res.StatusCode)
	_ = res.Body.Close()
}

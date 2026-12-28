package memory_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/memory"
)

func TestMemoryStoreCRUDAndCapabilities(t *testing.T) {
	ctx := context.Background()
	store := memory.New(0)

	// ContentMD5 불일치 거부 검증
	_, err := store.Put(ctx, "bad.txt", bytes.NewReader([]byte("abc")), ossfs.PutOptions{
		ContentMD5: "00000000000000000000000000000000",
	})
	if !errors.Is(err, ossfs.ErrChecksumMismatch) {
		t.Fatalf("ContentMD5 불일치는 ErrChecksumMismatch여야 함: %v", err)
	}

	// Put / Stat / Get Range
	if _, err := store.Put(ctx, "dir/a.txt", bytes.NewReader([]byte("0123456789")), ossfs.PutOptions{ContentType: "text/plain"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(ctx, "dir/b.txt", bytes.NewReader([]byte("bbb")), ossfs.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(ctx, "dir/sub/c.txt", bytes.NewReader([]byte("ccc")), ossfs.PutOptions{}); err != nil {
		t.Fatal(err)
	}

	rc, info, err := store.Get(ctx, "dir/a.txt", ossfs.GetOptions{RangeStart: 2, RangeEnd: 5})
	if err != nil {
		t.Fatal(err)
	}
	part, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(part) != "2345" || info.Size != 4 {
		t.Fatalf("Range Get 불일치: part=%q size=%d", string(part), info.Size)
	}

	// 페이지네이션 & Delimiter
	p1, err := store.List(ctx, ossfs.ListOptions{Prefix: "dir/", MaxKeys: 2})
	if err != nil {
		t.Fatal(err)
	}
	if !p1.IsTruncated || p1.NextCursor == "" || len(p1.Objects)+len(p1.Prefixes) != 2 {
		t.Fatalf("List 1페이지 오류: %+v", p1)
	}
	p2, err := store.List(ctx, ossfs.ListOptions{Prefix: "dir/", MaxKeys: 2, Cursor: p1.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if p2.IsTruncated || len(p2.Objects)+len(p2.Prefixes) != 1 {
		t.Fatalf("List 2페이지 오류: %+v", p2)
	}

	// Copy & DeleteBatch
	if _, err := store.Copy(ctx, "dir/a.txt", "copy/a.txt", ossfs.CopyOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Stat(ctx, "copy/a.txt"); err != nil {
		t.Fatal(err)
	}
	delErrs, err := store.DeleteBatch(ctx, []string{"dir/b.txt", "copy/a.txt"})
	if err != nil || len(delErrs) != 0 {
		t.Fatalf("DeleteBatch 실패: delErrs=%v err=%v", delErrs, err)
	}
	if _, err := store.Stat(ctx, "dir/b.txt"); !errors.Is(err, ossfs.ErrNotFound) {
		t.Fatalf("삭제 후 ErrNotFound 기대, 실제=%v", err)
	}
}

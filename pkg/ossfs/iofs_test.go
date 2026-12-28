package ossfs_test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"testing"

	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/memory"
)

func TestAsIOFS(t *testing.T) {
	ctx := context.Background()
	store := memory.New(0)
	_, err := store.Put(ctx, "app/hello.txt", bytes.NewReader([]byte("안녕하세요")), ossfs.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Put(ctx, "app/sub/data.json", bytes.NewReader([]byte(`{"ok":true}`)), ossfs.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}

	fsys := ossfs.AsIOFS(ctx, store, "app")

	// 파일 읽기 검증
	b, err := fs.ReadFile(fsys, "hello.txt")
	if err != nil {
		t.Fatalf("ReadFile 오류: %v", err)
	}
	if string(b) != "안녕하세요" {
		t.Fatalf("내용 불일치: %q", string(b))
	}

	// 루트 디렉터리 조회 검증
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		t.Fatalf("ReadDir(.) 오류: %v", err)
	}
	if len(entries) != 2 || entries[0].Name() != "hello.txt" || !entries[1].IsDir() || entries[1].Name() != "sub" {
		t.Fatalf("ReadDir(.) 결과 불일치: %+v", entries)
	}

	// 디렉터리 Stat 및 하위 파일 Stat 검증
	fi, err := fs.Stat(fsys, "sub")
	if err != nil || !fi.IsDir() {
		t.Fatalf("Stat(sub) 오류 또는 디렉터리 아님: fi=%v err=%v", fi, err)
	}
	fileInfo, err := fs.Stat(fsys, "sub/data.json")
	if err != nil || fileInfo.IsDir() || fileInfo.Size() != int64(len(`{"ok":true}`)) {
		t.Fatalf("Stat(sub/data.json) 결과 오류: fi=%v err=%v", fileInfo, err)
	}

	// 존재하지 않는 파일은 fs.ErrNotExist로 매핑되어야 한다.
	_, err = fs.ReadFile(fsys, "missing.txt")
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("기대 오류=fs.ErrNotExist, 실제=%v", err)
	}

	// 잘못된 경로는 fs.ErrInvalid로 매핑되어야 한다.
	_, err = fsys.Open("../escape")
	if !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("기대 오류=fs.ErrInvalid, 실제=%v", err)
	}
}

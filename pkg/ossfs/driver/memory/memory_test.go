package memory_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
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

func TestMemoryMultipartUploader(t *testing.T) {
	ctx := context.Background()
	store := memory.New(1024)
	mp, ok := ossfs.AsMultipartUploader(store)
	if !ok {
		t.Fatalf("memory.Store must implement MultipartUploader")
	}

	p1 := []byte("hello-")
	p2 := []byte("multipart-")
	p3 := []byte("world!")
	all := append(append(append([]byte(nil), p1...), p2...), p3...)
	wantSHA := sha256.Sum256(all)
	wantSHAHex := hex.EncodeToString(wantSHA[:])

	uid, err := mp.CreateMultipart(ctx, "mp/doc.txt", ossfs.MultipartInitOptions{
		ContentType:    "text/plain",
		ChecksumSHA256: wantSHAHex,
	})
	if err != nil {
		t.Fatal(err)
	}
	if store.ActiveMultipartCount() != 1 {
		t.Fatalf("expected 1 active upload, got %d", store.ActiveMultipartCount())
	}

	// MD5 불일치 파트 거부 검증
	if _, err := mp.UploadPart(ctx, "mp/doc.txt", uid, 1, bytes.NewReader(p1), int64(len(p1)), "00000000000000000000000000000000"); !errors.Is(err, ossfs.ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch, got %v", err)
	}

	md5Hex := func(b []byte) string {
		s := md5.Sum(b)
		return hex.EncodeToString(s[:])
	}

	// 역순(2, 3, 1) 업로드 후 병합 순서 검증
	cp2, err := mp.UploadPart(ctx, "mp/doc.txt", uid, 2, bytes.NewReader(p2), int64(len(p2)), md5Hex(p2))
	if err != nil {
		t.Fatal(err)
	}
	cp3, err := mp.UploadPart(ctx, "mp/doc.txt", uid, 3, bytes.NewReader(p3), int64(len(p3)), md5Hex(p3))
	if err != nil {
		t.Fatal(err)
	}
	cp1, err := mp.UploadPart(ctx, "mp/doc.txt", uid, 1, bytes.NewReader(p1), int64(len(p1)), md5Hex(p1))
	if err != nil {
		t.Fatal(err)
	}

	info, err := mp.CompleteMultipart(ctx, "mp/doc.txt", uid, []ossfs.CompletedPart{cp2, cp3, cp1}, ossfs.MultipartInitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if store.ActiveMultipartCount() != 0 || info.MultipartPartCount != 3 || info.Checksums.SHA256 != wantSHAHex {
		t.Fatalf("unexpected complete state: active=%d info=%+v", store.ActiveMultipartCount(), info)
	}

	rc, _, err := store.Get(ctx, "mp/doc.txt", ossfs.GetOptions{RangeEnd: -1})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, all) {
		t.Fatalf("merged content mismatch: got=%q want=%q", string(got), string(all))
	}

	// AbortMultipart 회수 검증
	uid2, err := mp.CreateMultipart(ctx, "mp/cancel.txt", ossfs.MultipartInitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := mp.AbortMultipart(ctx, "mp/cancel.txt", uid2); err != nil {
		t.Fatal(err)
	}
	if store.ActiveMultipartCount() != 0 {
		t.Fatalf("expected 0 active uploads after abort, got %d", store.ActiveMultipartCount())
	}
}

func TestMemoryMetadataUpdater(t *testing.T) {
	ctx := context.Background()
	store := memory.New(0)
	payload := []byte("meta-test-body")
	shaSum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(shaSum[:])

	info, err := store.Put(ctx, "meta.txt", bytes.NewReader(payload), ossfs.PutOptions{
		System: ossfs.SystemMetadata{
			ContentType:        "text/plain",
			CacheControl:       "max-age=60",
			ContentDisposition: "inline",
			ContentEncoding:    "identity",
			ContentLanguage:    "en",
		},
		ChecksumSHA256: wantSHA,
		Metadata: map[string]string{
			"app-env": "dev",
			"old-key": "drop-me",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, leaked := info.Metadata[ossfs.MetaKeySHA256]; leaked {
		t.Fatalf("internal oss-sha256 leaked into user metadata: %#v", info.Metadata)
	}
	if info.Checksums.SHA256 != wantSHA {
		t.Fatalf("checksum mismatch: %q != %q", info.Checksums.SHA256, wantSHA)
	}

	updater, ok := ossfs.AsMetadataUpdater(store)
	if !ok {
		t.Fatal("memory.Store must implement MetadataUpdater")
	}
	updated, err := updater.UpdateMetadata(ctx, "meta.txt", ossfs.MetadataUpdateOptions{
		System:     ossfs.SystemMetadata{CacheControl: "public, max-age=3600"},
		Metadata:   map[string]string{"app-env": "prod", "owner": "core"},
		DeleteKeys: []string{"old-key"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.ContentType != "text/plain" || updated.CacheControl != "public, max-age=3600" {
		t.Fatalf("unexpected system metadata: %+v", updated.SystemMetadata())
	}
	if updated.Metadata["app-env"] != "prod" || updated.Metadata["owner"] != "core" || updated.Metadata["old-key"] != "" {
		t.Fatalf("unexpected user metadata: %#v", updated.Metadata)
	}
	if updated.Checksums.SHA256 != wantSHA || updated.Size != int64(len(payload)) {
		t.Fatalf("checksum or size lost after UpdateMetadata: %+v", updated)
	}
}

func TestMemoryMultipartLister(t *testing.T) {
	ctx := context.Background()
	store := memory.New(1024)
	lister, ok := ossfs.AsMultipartLister(store)
	if !ok {
		t.Fatal("memory.Store must implement MultipartLister")
	}
	uid, err := store.CreateMultipart(ctx, "uploads/a.bin", ossfs.MultipartInitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UploadPart(ctx, "uploads/a.bin", uid, 2, bytes.NewReader([]byte("bb")), 2, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UploadPart(ctx, "uploads/a.bin", uid, 1, bytes.NewReader([]byte("a")), 1, ""); err != nil {
		t.Fatal(err)
	}

	parts, err := lister.ListParts(ctx, "uploads/a.bin", uid)
	if err != nil || len(parts) != 2 || parts[0].PartNumber != 1 || parts[1].PartNumber != 2 || parts[1].Size != 2 {
		t.Fatalf("unexpected ListParts: parts=%+v err=%v", parts, err)
	}
	uploads, err := lister.ListMultipartUploads(ctx, "uploads/")
	if err != nil || len(uploads) != 1 || uploads[0].UploadID != uid {
		t.Fatalf("unexpected ListMultipartUploads: uploads=%+v err=%v", uploads, err)
	}
	none, err := lister.ListMultipartUploads(ctx, "other/")
	if err != nil || len(none) != 0 {
		t.Fatalf("expected 0 uploads for other/, got %+v err=%v", none, err)
	}
	if _, err := lister.ListParts(ctx, "uploads/a.bin", "missing-id"); !errors.Is(err, ossfs.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing uploadID, got %v", err)
	}
}

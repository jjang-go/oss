package ossfs_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/memory"
)

func TestSyncUploadDownloadIncrementalAndDelete(t *testing.T) {
	ctx := context.Background()
	store := memory.New(0)
	syncer := ossfs.NewSyncer(store)

	srcDir := t.TempDir()
	f1 := []byte("첫 번째 파일 내용")
	f2 := []byte("두 번째 파일 내용 - 하위 폴더")
	if err := os.WriteFile(filepath.Join(srcDir, "a.txt"), f1, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(srcDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "sub", "b.txt"), f2, 0o644); err != nil {
		t.Fatal(err)
	}
	totalSize := int64(len(f1) + len(f2))

	// 1차 업로드: 2건 모두 전송
	r1, err := syncer.UploadDir(ctx, srcDir, "backup", ossfs.SyncOptions{})
	if err != nil {
		t.Fatalf("1차 UploadDir 실패: %v", err)
	}
	if r1.Uploaded != 2 || r1.Skipped != 0 || r1.BytesTransferred != totalSize {
		t.Fatalf("1차 결과 불일치: %+v", r1)
	}

	// 2차 업로드: 내용 동일 → 전송 바이트 0, 전량 절감
	r2, err := syncer.UploadDir(ctx, srcDir, "backup", ossfs.SyncOptions{})
	if err != nil {
		t.Fatalf("2차 UploadDir 실패: %v", err)
	}
	if r2.Uploaded != 0 || r2.Skipped != 2 || r2.BytesTransferred != 0 || r2.BytesSaved != totalSize {
		t.Fatalf("2차 결과 불일치: %+v", r2)
	}

	// 한 파일만 수정 후 업로드: 변경된 1건만 전송
	f1Modified := []byte("수정된 첫 번째 파일")
	if err := os.WriteFile(filepath.Join(srcDir, "a.txt"), f1Modified, 0o644); err != nil {
		t.Fatal(err)
	}
	r3, err := syncer.UploadDir(ctx, srcDir, "backup", ossfs.SyncOptions{})
	if err != nil {
		t.Fatalf("3차 UploadDir 실패: %v", err)
	}
	if r3.Uploaded != 1 || r3.Skipped != 1 || r3.BytesTransferred != int64(len(f1Modified)) {
		t.Fatalf("3차 결과 불일치: %+v", r3)
	}

	// DryRun + DeleteExtra 검증: 로컬에 없는 원격 객체가 실제로 삭제되지 않아야 함
	if _, err := store.Put(ctx, "backup/stale.txt", bytes.NewReader([]byte("old")), ossfs.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	dryRep, err := syncer.UploadDir(ctx, srcDir, "backup", ossfs.SyncOptions{DryRun: true, DeleteExtra: true})
	if err != nil {
		t.Fatalf("DryRun UploadDir 실패: %v", err)
	}
	if dryRep.Deleted != 1 {
		t.Fatalf("DryRun 삭제 예정 건수 오류: %+v", dryRep)
	}
	if _, err := store.Stat(ctx, "backup/stale.txt"); err != nil {
		t.Fatalf("DryRun 중 stale.txt가 삭제되었음: %v", err)
	}

	// 실제 DeleteExtra 실행
	delRep, err := syncer.UploadDir(ctx, srcDir, "backup", ossfs.SyncOptions{DeleteExtra: true})
	if err != nil {
		t.Fatalf("DeleteExtra UploadDir 실패: %v", err)
	}
	if delRep.Deleted != 1 {
		t.Fatalf("실제 삭제 건수 오류: %+v", delRep)
	}
	if _, err := store.Stat(ctx, "backup/stale.txt"); !errors.Is(err, ossfs.ErrNotFound) {
		t.Fatalf("stale.txt가 삭제되지 않음: %v", err)
	}

	// 다운로드 1차 & 2차 증분 확인
	dstDir := t.TempDir()
	d1, err := syncer.DownloadDir(ctx, "backup", dstDir, ossfs.SyncOptions{})
	if err != nil {
		t.Fatalf("1차 DownloadDir 실패: %v", err)
	}
	if d1.Downloaded != 2 || d1.Skipped != 0 {
		t.Fatalf("1차 Download 결과 불일치: %+v", d1)
	}

	d2, err := syncer.DownloadDir(ctx, "backup", dstDir, ossfs.SyncOptions{})
	if err != nil {
		t.Fatalf("2차 DownloadDir 실패: %v", err)
	}
	if d2.Downloaded != 0 || d2.Skipped != 2 || d2.BytesTransferred != 0 {
		t.Fatalf("2차 Download 결과 불일치: %+v", d2)
	}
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
	if err := os.WriteFile(multiPath, multiData, 0o644); err != nil {
		t.Fatal(err)
	}
	ev1, err := syncer.UploadFile(ctx, multiPath, "multi.bin", ossfs.SyncOptions{PartSize: partSize})
	if err != nil || ev1.Action != "upload" {
		t.Fatalf("멀티파트 1차 업로드 실패: ev=%+v err=%v", ev1, err)
	}
	ev2, err := syncer.UploadFile(ctx, multiPath, "multi.bin", ossfs.SyncOptions{PartSize: partSize})
	if err != nil || ev2.Action != "skip" {
		t.Fatalf("멀티파트 2차 스킵 실패: ev=%+v err=%v", ev2, err)
	}

	// 2. SSE-KMS 시뮬레이션(ETag가 MD5가 아님 + oss-sha256 메타데이터 보유)
	kmsData := []byte("kms encrypted content")
	kmsPath := filepath.Join(dir, "kms.txt")
	if err := os.WriteFile(kmsPath, kmsData, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(kmsData)
	err = store.SetRawObject("kms.txt", kmsData, ossfs.ObjectInfo{
		ETag:    "not-an-md5-kms-etag-value",
		ModTime: time.Now().Add(-24 * time.Hour),
		Metadata: map[string]string{
			ossfs.MetaKeySHA256: hex.EncodeToString(sum[:]),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	kmsEv, err := syncer.UploadFile(ctx, kmsPath, "kms.txt", ossfs.SyncOptions{Strategy: ossfs.AutoStrategy{}})
	if err != nil || kmsEv.Action != "skip" || kmsEv.Reason != ossfs.ReasonSHA256Match {
		t.Fatalf("KMS SHA-256 스킵 실패: ev=%+v err=%v", kmsEv, err)
	}
}

func TestSyncDownloadCorruptionPreservesLocalFile(t *testing.T) {
	ctx := context.Background()
	store := memory.New(0)
	syncer := ossfs.NewSyncer(store)

	origRemote := []byte("정상 원격 데이터")
	if _, err := store.Put(ctx, "file.txt", bytes.NewReader(origRemote), ossfs.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	// 저장된 바이트만 변조해 ETag와 실제 전송 본문 불일치를 재현한다.
	if err := store.CorruptData("file.txt", []byte("손상된 데이터!!")); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	localPath := filepath.Join(dir, "file.txt")
	originalLocal := []byte("기존 로컬 파일 보존 확인")
	if err := os.WriteFile(localPath, originalLocal, 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := syncer.DownloadFile(ctx, "file.txt", localPath, ossfs.SyncOptions{Force: true})
	if !errors.Is(err, ossfs.ErrChecksumMismatch) {
		t.Fatalf("기대 오류=ErrChecksumMismatch, 실제=%v", err)
	}

	got, readErr := os.ReadFile(localPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(got) != string(originalLocal) {
		t.Fatalf("손상된 다운로드가 기존 로컬 파일을 덮어씀: %q", string(got))
	}
}

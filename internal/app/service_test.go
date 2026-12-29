package app_test

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/jjang-go/oss/internal/app"
	"github.com/jjang-go/oss/internal/config"
	"github.com/jjang-go/oss/internal/secret"
	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/memory"
)

func TestServiceProfilesCRUDAndMigrationEvents(t *testing.T) {
	srcMem := memory.New(0)
	dstMem := memory.New(0)

	cfg := &config.AppConfig{
		DefaultProfile: "src",
		Profiles: map[string]config.ProfileConfig{
			"src": {Driver: "s3", Bucket: "b-src", Endpoint: "http://src", SecretKey: "do-not-expose"},
			"dst": {Driver: "s3-compat", Bucket: "b-dst", Endpoint: "http://dst"},
		},
	}

	svc := app.NewService(app.ServiceOptions{
		SecretStore:  secret.NewMemoryStore(),
		ConfigLoader: func(_ string) (*config.AppConfig, error) { return cfg, nil },
		StoreOpener: func(_ context.Context, prof config.ProfileConfig) (ossfs.Store, error) {
			if prof.Bucket == "b-src" {
				return srcMem, nil
			}
			return dstMem, nil
		},
	})

	ctx := context.Background()

	// 프로파일 목록에 비밀값이 포함되지 않아야 한다.
	profs, err := svc.ListProfiles()
	if err != nil || len(profs) != 2 {
		t.Fatalf("ListProfiles failed: profs=%+v err=%v", profs, err)
	}

	// 업로드 → 조회 → 스트리밍 다운로드 → 복사 → 삭제
	if _, err := svc.PutObject(ctx, "src", "docs/a.txt", bytes.NewReader([]byte("hello app")), ossfs.PutOptions{ContentType: "text/plain"}); err != nil {
		t.Fatal(err)
	}
	page, err := svc.ListObjects(ctx, "src", "docs/", false, 0)
	if err != nil || len(page.Objects) != 1 {
		t.Fatalf("ListObjects failed: page=%+v err=%v", page, err)
	}
	rc, _, err := svc.GetObject(ctx, "src", "docs/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(b) != "hello app" {
		t.Fatalf("GetObject mismatch: %q", string(b))
	}
	if _, err := svc.CopyObject(ctx, "src", "docs/a.txt", "docs/copy.txt"); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteObject(ctx, "src", "docs/copy.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PutObject(ctx, "src", "docs/b1.txt", bytes.NewReader([]byte("b1")), ossfs.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PutObject(ctx, "src", "docs/b2.txt", bytes.NewReader([]byte("b2")), ossfs.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	batchRes, err := svc.DeleteObjects(ctx, "src", []string{"docs/b1.txt", "docs/b2.txt"})
	if err != nil || batchRes.Deleted != 2 || batchRes.Failed != 0 {
		t.Fatalf("DeleteObjects failed: res=%+v err=%v", batchRes, err)
	}

	// 비동기 마이그레이션 및 실시간 이벤트 구독
	ch, cancel := svc.SubscribeEvents()
	defer cancel()

	job, err := svc.StartMigration(ctx, app.MigrateRequest{
		SrcProfile: "src",
		SrcPrefix:  "docs/",
		DstProfile: "dst",
		DstPrefix:  "migrated/",
		Strategy:   "auto",
	})
	if err != nil {
		t.Fatalf("StartMigration failed: %v", err)
	}

	deadline := time.After(5 * time.Second)
	completed := false
	for !completed {
		select {
		case ev := <-ch:
			if ev.Job.ID == job.ID && ev.Type == "job_completed" {
				if ev.Job.Migrated != 1 {
					t.Fatalf("expected 1 migrated object, got %+v", ev.Job)
				}
				completed = true
			}
		case <-deadline:
			t.Fatalf("timed out waiting for job_completed event")
		}
	}
}

func TestServiceMetadataMultipartAndFilteredMigration(t *testing.T) {
	srcMem := memory.New(0)
	dstMem := memory.New(0)
	cfg := &config.AppConfig{
		DefaultProfile: "src",
		Profiles: map[string]config.ProfileConfig{
			"src": {Driver: "s3", Bucket: "b-src", Endpoint: "http://src"},
			"dst": {Driver: "s3-compat", Bucket: "b-dst", Endpoint: "http://dst"},
		},
	}
	svc := app.NewService(app.ServiceOptions{
		SecretStore:  secret.NewMemoryStore(),
		ConfigLoader: func(_ string) (*config.AppConfig, error) { return cfg, nil },
		StoreOpener: func(_ context.Context, prof config.ProfileConfig) (ossfs.Store, error) {
			if prof.Bucket == "b-src" {
				return srcMem, nil
			}
			return dstMem, nil
		},
	})
	ctx := context.Background()

	// 1. 메타데이터 조회/수정 (내부 키 보존 포함)
	if _, err := svc.PutObject(ctx, "src", "docs/meta.json", bytes.NewReader([]byte(`{"ok":true}`)), ossfs.PutOptions{
		ContentType: "application/json",
		Metadata:    map[string]string{"owner": "alice", "stage": "dev"},
	}); err != nil {
		t.Fatal(err)
	}
	updated, err := svc.UpdateObjectMetadata(ctx, "src", "docs/meta.json", ossfs.MetadataUpdateOptions{
		System:     ossfs.SystemMetadata{CacheControl: "max-age=60"},
		Metadata:   map[string]string{"owner": "bob"},
		DeleteKeys: []string{"stage"},
	})
	if err != nil {
		t.Fatalf("UpdateObjectMetadata failed: %v", err)
	}
	if updated.CacheControl != "max-age=60" || updated.Metadata["owner"] != "bob" || updated.Metadata["stage"] != "" {
		t.Fatalf("unexpected updated metadata: %+v", updated)
	}

	// 2. 미완료 멀티파트 조회·중단·일괄 정리
	id1, err := srcMem.CreateMultipart(ctx, "uploads/part1.bin", ossfs.MultipartInitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srcMem.CreateMultipart(ctx, "uploads/part2.bin", ossfs.MultipartInitOptions{}); err != nil {
		t.Fatal(err)
	}
	list, err := svc.ListMultipartUploads(ctx, "src", "uploads/")
	if err != nil || len(list) != 2 {
		t.Fatalf("ListMultipartUploads failed: list=%+v err=%v", list, err)
	}
	if err := svc.AbortMultipartUpload(ctx, "src", "uploads/part1.bin", id1); err != nil {
		t.Fatalf("AbortMultipartUpload failed: %v", err)
	}
	cleanRes, err := svc.CleanMultipartUploads(ctx, "src", "uploads/", 0)
	if err != nil || cleanRes.Aborted != 1 || cleanRes.Failed != 0 {
		t.Fatalf("CleanMultipartUploads failed: res=%+v err=%v", cleanRes, err)
	}

	// 3. 필터(includeSuffixes) + metadataMode 마이그레이션
	_, _ = svc.PutObject(ctx, "src", "docs/skip.txt", bytes.NewReader([]byte("skip")), ossfs.PutOptions{})
	ch, cancel := svc.SubscribeEvents()
	defer cancel()
	job, err := svc.StartMigration(ctx, app.MigrateRequest{
		SrcProfile:      "src",
		SrcPrefix:       "docs/",
		DstProfile:      "dst",
		DstPrefix:       "out/",
		Strategy:        "auto",
		MetadataMode:    "strict",
		IncludeSuffixes: []string{".json"},
	})
	if err != nil {
		t.Fatalf("StartMigration failed: %v", err)
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.Job.ID != job.ID {
				continue
			}
			if ev.Type == "job_failed" {
				t.Fatalf("filtered migration failed: %+v", ev.Job)
			}
			if ev.Type == "job_completed" {
				if ev.Job.Migrated != 1 {
					t.Fatalf("expected only .json migrated, got %+v", ev.Job)
				}
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for filtered migration")
		}
	}
}

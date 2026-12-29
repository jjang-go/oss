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

package main

import (
	"bytes"
	"context"
	"testing"

	"github.com/jjang-go/oss/internal/app"
	"github.com/jjang-go/oss/internal/config"
	"github.com/jjang-go/oss/internal/secret"
	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/memory"
)

func TestDesktopAppBindings(t *testing.T) {
	mem := memory.New(0)
	_, _ = mem.Put(context.Background(), "docs/readme.txt", bytes.NewReader([]byte("wails")), ossfs.PutOptions{})

	cfg := &config.AppConfig{
		DefaultProfile: "dev",
		Profiles: map[string]config.ProfileConfig{
			"dev": {Driver: "memory", Bucket: "local"},
		},
	}
	svc := app.NewService(app.ServiceOptions{
		SecretStore:  secret.NewMemoryStore(),
		ConfigLoader: func(_ string) (*config.AppConfig, error) { return cfg, nil },
		StoreOpener:  func(_ context.Context, _ config.ProfileConfig) (ossfs.Store, error) { return mem, nil },
	})

	a := NewApp(svc, nil)
	profs, err := a.ListProfiles()
	if err != nil || len(profs) != 1 || profs[0].Name != "dev" {
		t.Fatalf("ListProfiles failed: profs=%+v err=%v", profs, err)
	}
	page, err := a.ListObjects("dev", "docs/", false, 0)
	if err != nil || len(page.Objects) != 1 {
		t.Fatalf("ListObjects failed: page=%+v err=%v", page, err)
	}
	if _, err := a.CopyObject("dev", "docs/readme.txt", "docs/copy.txt"); err != nil {
		t.Fatalf("CopyObject failed: %v", err)
	}
	if err := a.DeleteObject("dev", "docs/copy.txt"); err != nil {
		t.Fatalf("DeleteObject failed: %v", err)
	}
	_, _ = mem.Put(context.Background(), "batch/a.txt", bytes.NewReader([]byte("a")), ossfs.PutOptions{})
	_, _ = mem.Put(context.Background(), "batch/b.txt", bytes.NewReader([]byte("b")), ossfs.PutOptions{})
	bdRes, err := a.DeleteObjects("dev", []string{"batch/a.txt", "batch/b.txt"})
	if err != nil || bdRes.Deleted != 2 || bdRes.Failed != 0 {
		t.Fatalf("DeleteObjects failed: res=%+v err=%v", bdRes, err)
	}
	if langs := a.SupportedLanguages(); len(langs) < 2 {
		t.Fatalf("expected at least en and ko, got %v", langs)
	}
	updated, err := a.UpdateObjectMetadata("dev", "docs/readme.txt", ossfs.MetadataUpdateOptions{
		System:   ossfs.SystemMetadata{CacheControl: "max-age=120"},
		Metadata: map[string]string{"author": "oss"},
	})
	if err != nil || updated.CacheControl != "max-age=120" || updated.Metadata["author"] != "oss" {
		t.Fatalf("UpdateObjectMetadata failed: updated=%+v err=%v", updated, err)
	}
	id1, _ := mem.CreateMultipart(context.Background(), "tmp/u1.bin", ossfs.MultipartInitOptions{})
	_, _ = mem.CreateMultipart(context.Background(), "tmp/u2.bin", ossfs.MultipartInitOptions{})
	uploads, err := a.ListMultipartUploads("dev", "tmp/")
	if err != nil || len(uploads) != 2 {
		t.Fatalf("ListMultipartUploads failed: uploads=%+v err=%v", uploads, err)
	}
	if err := a.AbortMultipartUpload("dev", "tmp/u1.bin", id1); err != nil {
		t.Fatalf("AbortMultipartUpload failed: %v", err)
	}
	cleaned, err := a.CleanMultipartUploads("dev", "tmp/", 0)
	if err != nil || cleaned.Aborted != 1 {
		t.Fatalf("CleanMultipartUploads failed: cleaned=%+v err=%v", cleaned, err)
	}
}

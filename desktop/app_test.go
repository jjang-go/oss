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
	if langs := a.SupportedLanguages(); len(langs) < 2 {
		t.Fatalf("expected at least en and ko, got %v", langs)
	}
}

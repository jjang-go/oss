package cmd_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jjang-go/oss/cmd/oss/cmd"
	"github.com/jjang-go/oss/internal/config"
	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/memory"
)

func TestCLIProfileLsStatCpSyncRm(t *testing.T) {
	mem := memory.New(0)
	appCfg := &config.AppConfig{
		DefaultProfile: "dev",
		Profiles: map[string]config.ProfileConfig{
			"dev": {
				Driver:       "memory",
				Bucket:       "local-mem",
				AccessKey:    "ak-public",
				SecretKey:    "very-secret-key",
				SessionToken: "very-secret-token",
			},
		},
	}

	run := func(args ...string) (string, error) {
		var buf bytes.Buffer
		root := cmd.NewRootCmd(&cmd.Options{
			ConfigLoader: func(_ string) (*config.AppConfig, error) {
				return appCfg, nil
			},
			StoreOpener: func(_ context.Context, _ config.ProfileConfig) (ossfs.Store, error) {
				return mem, nil
			},
		})
		root.SetOut(&buf)
		root.SetErr(&buf)
		root.SetArgs(args)
		err := root.Execute()
		return buf.String(), err
	}

	// 1. profile list & show (비밀키 마스킹 필수)
	out, err := run("profile", "list")
	if err != nil || !strings.Contains(out, "* dev") {
		t.Fatalf("profile list 실패: out=%q err=%v", out, err)
	}
	out, err = run("profile", "show")
	if err != nil {
		t.Fatalf("profile show 실패: %v", err)
	}
	if strings.Contains(out, "very-secret-key") || strings.Contains(out, "very-secret-token") {
		t.Fatalf("profile show에 비밀키 원문이 노출됨: %q", out)
	}
	if !strings.Contains(out, "***") {
		t.Fatalf("profile show에 마스킹 표시가 없음: %q", out)
	}

	// 2. cp 업로드 & stat & ls
	srcDir := t.TempDir()
	samplePath := filepath.Join(srcDir, "hello.txt")
	if err := os.WriteFile(samplePath, []byte("hello cli"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = run("cp", samplePath, "remote:docs/hello.txt")
	if err != nil || !strings.Contains(out, "[upload]") {
		t.Fatalf("cp 업로드 실패: out=%q err=%v", out, err)
	}
	out, err = run("cp", samplePath, "remote:docs/hello.txt")
	if err != nil || !strings.Contains(out, "[skip]") {
		t.Fatalf("cp 재실행 스킵 실패: out=%q err=%v", out, err)
	}

	out, err = run("stat", "docs/hello.txt")
	if err != nil || !strings.Contains(out, "docs/hello.txt") {
		t.Fatalf("stat 실패: out=%q err=%v", out, err)
	}
	out, err = run("ls", "docs/")
	if err != nil || !strings.Contains(out, "docs/hello.txt") {
		t.Fatalf("ls 실패: out=%q err=%v", out, err)
	}

	// 3. sync 1차 업로드 & 2차 스킵
	out, err = run("sync", srcDir, "remote:sync-target")
	if err != nil || !strings.Contains(out, "업로드: 1건") {
		t.Fatalf("sync 1차 실패: out=%q err=%v", out, err)
	}
	out, err = run("sync", srcDir, "remote:sync-target")
	if err != nil || !strings.Contains(out, "건너뜀: 1건") {
		t.Fatalf("sync 2차 스킵 실패: out=%q err=%v", out, err)
	}

	// 4. rm --prefix
	out, err = run("rm", "--prefix", "docs/")
	if err != nil || !strings.Contains(out, "삭제 완료: 1건") {
		t.Fatalf("rm --prefix 실패: out=%q err=%v", out, err)
	}
}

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
	"github.com/jjang-go/oss/internal/secret"
	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/memory"
)

func TestCLIProfileLsStatCpSyncRmAndI18n(t *testing.T) {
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

	// 1. profile list & show (기본 영어 출력 + 비밀키 마스킹 필수)
	out, err := run("profile", "list")
	if err != nil || !strings.Contains(out, "* dev") {
		t.Fatalf("profile list failed: out=%q err=%v", out, err)
	}
	out, err = run("profile", "show")
	if err != nil {
		t.Fatalf("profile show failed: %v", err)
	}
	if strings.Contains(out, "very-secret-key") || strings.Contains(out, "very-secret-token") {
		t.Fatalf("secret leaked in profile show: %q", out)
	}
	if !strings.Contains(out, "Profile: dev") || !strings.Contains(out, "***") {
		t.Fatalf("expected English profile output with masking: %q", out)
	}

	// --lang ko 한국어 출력 확인
	outKo, err := run("--lang", "ko", "profile", "show")
	if err != nil || !strings.Contains(outKo, "프로파일: dev") {
		t.Fatalf("expected Korean profile output: out=%q err=%v", outKo, err)
	}

	// 2. cp 업로드 & stat & ls
	srcDir := t.TempDir()
	samplePath := filepath.Join(srcDir, "hello.txt")
	if err := os.WriteFile(samplePath, []byte("hello cli"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = run("cp", samplePath, "remote:docs/hello.txt")
	if err != nil || !strings.Contains(out, "[upload]") {
		t.Fatalf("cp upload failed: out=%q err=%v", out, err)
	}
	out, err = run("cp", samplePath, "remote:docs/hello.txt")
	if err != nil || !strings.Contains(out, "[skip]") {
		t.Fatalf("cp skip failed: out=%q err=%v", out, err)
	}

	out, err = run("stat", "docs/hello.txt")
	if err != nil || !strings.Contains(out, "Key: docs/hello.txt") {
		t.Fatalf("stat failed: out=%q err=%v", out, err)
	}
	out, err = run("ls", "docs/")
	if err != nil || !strings.Contains(out, "docs/hello.txt") {
		t.Fatalf("ls failed: out=%q err=%v", out, err)
	}

	// 3. sync 기본 영어 & --lang ko 요약 확인
	out, err = run("sync", srcDir, "remote:sync-target")
	if err != nil || !strings.Contains(out, "Uploaded: 1 file") {
		t.Fatalf("sync 1st failed: out=%q err=%v", out, err)
	}
	out, err = run("--lang", "ko", "sync", srcDir, "remote:sync-target")
	if err != nil || !strings.Contains(out, "건너뜀: 1건") {
		t.Fatalf("sync 2nd ko skip failed: out=%q err=%v", out, err)
	}

	// 4. --json 출력은 로케일과 무관하게 영문 코드 유지
	outJSON, err := run("--lang", "ko", "--json", "sync", srcDir, "remote:sync-target")
	if err != nil || !strings.Contains(outJSON, `"reason": "sha256_match"`) {
		t.Fatalf("expected fixed English code in JSON output: out=%q err=%v", outJSON, err)
	}

	// 5. rm --prefix
	out, err = run("rm", "--prefix", "docs/")
	if err != nil || !strings.Contains(out, "Deleted 1 object(s)") {
		t.Fatalf("rm --prefix failed: out=%q err=%v", out, err)
	}
}

func TestCLIMigrateBetweenProfiles(t *testing.T) {
	srcMem := memory.New(0)
	dstMem := memory.New(0)
	_, _ = srcMem.Put(context.Background(), "src/file.txt", bytes.NewReader([]byte("migrate me")), ossfs.PutOptions{})

	appCfg := &config.AppConfig{
		DefaultProfile: "src",
		Profiles: map[string]config.ProfileConfig{
			"src": {Driver: "s3", Bucket: "b-src", Endpoint: "http://src"},
			"dst": {Driver: "s3-compat", Bucket: "b-dst", Endpoint: "http://dst"},
		},
	}

	run := func(args ...string) (string, error) {
		var buf bytes.Buffer
		root := cmd.NewRootCmd(&cmd.Options{
			ConfigLoader: func(_ string) (*config.AppConfig, error) { return appCfg, nil },
			StoreOpener: func(_ context.Context, prof config.ProfileConfig) (ossfs.Store, error) {
				if prof.Bucket == "b-src" {
					return srcMem, nil
				}
				return dstMem, nil
			},
		})
		root.SetOut(&buf)
		root.SetErr(&buf)
		root.SetArgs(args)
		err := root.Execute()
		return buf.String(), err
	}

	// Dry-run
	out, err := run("migrate", "src:src/", "dst:dst/", "--dry-run")
	if err != nil || !strings.Contains(out, "strategy: stream") || !strings.Contains(out, "local relay: yes") {
		t.Fatalf("migrate dry-run failed: out=%q err=%v", out, err)
	}
	// 실제 마이그레이션 (1차 전송, 2차 스킵)
	out, err = run("migrate", "src:src/", "dst:dst/")
	if err != nil || !strings.Contains(out, "Migrated: 1 object") {
		t.Fatalf("migrate 1st failed: out=%q err=%v", out, err)
	}
	out, err = run("--lang", "ko", "migrate", "src:src/", "dst:dst/")
	if err != nil || !strings.Contains(out, "건너뜀: 1건") {
		t.Fatalf("migrate 2nd ko skip failed: out=%q err=%v", out, err)
	}
}

func TestCLIAuthKeyringLifecycle(t *testing.T) {
	secStore := secret.NewMemoryStore()
	appCfg := &config.AppConfig{
		DefaultProfile: "r2",
		Profiles: map[string]config.ProfileConfig{
			"r2": {
				Driver:    "s3-compat",
				Bucket:    "my-r2",
				AuthMode:  "keyring",
				AccessKey: "ak-r2",
				SecretRef: "keyring://oss/r2",
			},
		},
	}

	run := func(stdin string, args ...string) (string, error) {
		var buf bytes.Buffer
		root := cmd.NewRootCmd(&cmd.Options{
			SecretStore:  secStore,
			ConfigLoader: func(_ string) (*config.AppConfig, error) { return appCfg, nil },
		})
		root.SetIn(strings.NewReader(stdin))
		root.SetOut(&buf)
		root.SetErr(&buf)
		root.SetArgs(args)
		err := root.Execute()
		return buf.String(), err
	}

	// 키체인에 값 저장 전 check는 실패해야 한다.
	if _, err := run("", "auth", "check", "r2"); err == nil {
		t.Fatalf("expected error before secret is stored")
	}

	// stdin으로 비밀값 저장 (출력에 원문 노출 금지)
	out, err := run("super-r2-secret\n", "auth", "set-secret", "r2")
	if err != nil || strings.Contains(out, "super-r2-secret") || !strings.Contains(out, "keyring://oss/r2") {
		t.Fatalf("auth set-secret failed: out=%q err=%v", out, err)
	}

	// check 성공 (한국어 출력 확인)
	out, err = run("", "--lang", "ko", "auth", "check", "r2")
	if err != nil || strings.Contains(out, "super-r2-secret") || !strings.Contains(out, "인증 설정 확인 완료") {
		t.Fatalf("auth check ko failed: out=%q err=%v", out, err)
	}

	// 삭제 후 다시 check 실패
	out, err = run("", "auth", "delete-secret", "r2")
	if err != nil || !strings.Contains(out, "Deleted secret") {
		t.Fatalf("auth delete-secret failed: out=%q err=%v", out, err)
	}
	if _, err := run("", "auth", "check", "r2"); err == nil {
		t.Fatalf("expected error after secret deletion")
	}
}

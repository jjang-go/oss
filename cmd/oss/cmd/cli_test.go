package cmd_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
			ConfigLoader: func(_ string) (*config.AppConfig, error) { return appCfg, nil },
			StoreOpener:  func(_ context.Context, _ config.ProfileConfig) (ossfs.Store, error) { return mem, nil },
		})
		root.SetOut(&buf)
		root.SetErr(&buf)
		root.SetArgs(args)
		err := root.Execute()
		return buf.String(), err
	}

	out, err := run("profile", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "* dev")

	out, err = run("profile", "show")
	require.NoError(t, err)
	assert.NotContains(t, out, "very-secret-key")
	assert.NotContains(t, out, "very-secret-token")
	assert.Contains(t, out, "Profile: dev")
	assert.Contains(t, out, "***")

	outKo, err := run("--lang", "ko", "profile", "show")
	require.NoError(t, err)
	assert.Contains(t, outKo, "프로파일: dev")

	srcDir := t.TempDir()
	samplePath := filepath.Join(srcDir, "hello.txt")
	require.NoError(t, os.WriteFile(samplePath, []byte("hello cli"), 0o644))

	out, err = run("cp", samplePath, "remote:docs/hello.txt")
	require.NoError(t, err)
	assert.Contains(t, out, "[upload]")

	out, err = run("cp", samplePath, "remote:docs/hello.txt")
	require.NoError(t, err)
	assert.Contains(t, out, "[skip]")

	out, err = run("stat", "docs/hello.txt")
	require.NoError(t, err)
	assert.Contains(t, out, "Key: docs/hello.txt")

	out, err = run("ls", "docs/")
	require.NoError(t, err)
	assert.Contains(t, out, "docs/hello.txt")

	out, err = run("sync", srcDir, "remote:sync-target")
	require.NoError(t, err)
	assert.Contains(t, out, "Uploaded: 1 file")

	out, err = run("--lang", "ko", "sync", srcDir, "remote:sync-target")
	require.NoError(t, err)
	assert.Contains(t, out, "건너뜀: 1건")

	outJSON, err := run("--lang", "ko", "--json", "sync", srcDir, "remote:sync-target")
	require.NoError(t, err)
	assert.Contains(t, outJSON, `"reason": "sha256_match"`)

	out, err = run("rm", "--prefix", "docs/")
	require.NoError(t, err)
	assert.Contains(t, out, "Deleted 1 object(s)")
}

func TestCLIMigrateBetweenProfiles(t *testing.T) {
	srcMem := memory.New(0)
	dstMem := memory.New(0)
	_, err := srcMem.Put(context.Background(), "src/file.txt", bytes.NewReader([]byte("migrate me")), ossfs.PutOptions{})
	require.NoError(t, err)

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

	out, err := run("migrate", "src:src/", "dst:dst/", "--dry-run")
	require.NoError(t, err)
	assert.Contains(t, out, "strategy: stream")
	assert.Contains(t, out, "local relay: yes")

	out, err = run("migrate", "src:src/", "dst:dst/")
	require.NoError(t, err)
	assert.Contains(t, out, "Migrated: 1 object")

	out, err = run("--lang", "ko", "migrate", "src:src/", "dst:dst/")
	require.NoError(t, err)
	assert.Contains(t, out, "건너뜀: 1건")

	// 부분 마이그레이션 플래그(--include, --exclude, --key, --keys-file, --part-concurrency) 검증
	_, err = srcMem.Put(context.Background(), "batch/keep.json", bytes.NewReader([]byte(`{"ok":true}`)), ossfs.PutOptions{})
	require.NoError(t, err)
	_, err = srcMem.Put(context.Background(), "batch/skip.tmp", bytes.NewReader([]byte("tmp")), ossfs.PutOptions{})
	require.NoError(t, err)
	_, err = srcMem.Put(context.Background(), "batch/from-file.txt", bytes.NewReader([]byte("file-key")), ossfs.PutOptions{})
	require.NoError(t, err)

	out, err = run("migrate", "src:batch/", "dst:filtered/", "--include", "*.json", "--exclude", "*.tmp", "--part-concurrency", "2")
	require.NoError(t, err)
	assert.Contains(t, out, "Migrated: 1 object")
	_, err = dstMem.Stat(context.Background(), "filtered/keep.json")
	require.NoError(t, err)
	_, err = dstMem.Stat(context.Background(), "filtered/skip.tmp")
	require.ErrorIs(t, err, ossfs.ErrNotFound)

	keysFile := filepath.Join(t.TempDir(), "keys.txt")
	require.NoError(t, os.WriteFile(keysFile, []byte("# comment\nbatch/from-file.txt\n"), 0o600))
	out, err = run("migrate", "src:", "dst:bykey/", "--key", "batch/keep.json", "--keys-file", keysFile)
	require.NoError(t, err)
	assert.Contains(t, out, "Migrated: 2 objects")
	_, err = dstMem.Stat(context.Background(), "bykey/batch/keep.json")
	require.NoError(t, err)
	_, err = dstMem.Stat(context.Background(), "bykey/batch/from-file.txt")
	require.NoError(t, err)

	// prefix/suffix 필터 플래그 검증 (migrate & sync)
	for _, k := range []string{"ps/2026/good.parquet", "ps/2026/bad.tmp.parquet", "ps/2025/old.parquet"} {
		_, err = srcMem.Put(context.Background(), k, bytes.NewReader([]byte("v-"+k)), ossfs.PutOptions{})
		require.NoError(t, err)
	}
	out, err = run("migrate", "src:ps/", "dst:ps-out/", "--include-prefix", "2026/", "--include-suffix", ".parquet", "--exclude-suffix", ".tmp.parquet")
	require.NoError(t, err)
	assert.Contains(t, out, "Migrated: 1 object")
	_, err = dstMem.Stat(context.Background(), "ps-out/2026/good.parquet")
	require.NoError(t, err)
	_, err = dstMem.Stat(context.Background(), "ps-out/2026/bad.tmp.parquet")
	require.ErrorIs(t, err, ossfs.ErrNotFound)
	_, err = dstMem.Stat(context.Background(), "ps-out/2025/old.parquet")
	require.ErrorIs(t, err, ossfs.ErrNotFound)
}

func TestCLISyncUnifiedFilterFlags(t *testing.T) {
	mem := memory.New(0)
	appCfg := &config.AppConfig{
		DefaultProfile: "dev",
		Profiles: map[string]config.ProfileConfig{
			"dev": {Driver: "memory", Bucket: "b"},
		},
	}
	run := func(args ...string) (string, error) {
		var buf bytes.Buffer
		root := cmd.NewRootCmd(&cmd.Options{
			ConfigLoader: func(_ string) (*config.AppConfig, error) { return appCfg, nil },
			StoreOpener:  func(_ context.Context, _ config.ProfileConfig) (ossfs.Store, error) { return mem, nil },
		})
		root.SetOut(&buf)
		root.SetErr(&buf)
		root.SetArgs(args)
		err := root.Execute()
		return buf.String(), err
	}

	srcDir := t.TempDir()
	for _, rel := range []string{"2026/keep.json", "2026/skip.tmp.json", "2025/ignore.json"} {
		full := filepath.Join(srcDir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(rel), 0o644))
	}

	out, err := run("sync", srcDir, "remote:filtered/", "--include-prefix", "2026/", "--include-suffix", ".json", "--exclude-suffix", ".tmp.json")
	require.NoError(t, err)
	assert.Contains(t, out, "Uploaded: 1 file")
	_, err = mem.Stat(context.Background(), "filtered/2026/keep.json")
	require.NoError(t, err)
	_, err = mem.Stat(context.Background(), "filtered/2026/skip.tmp.json")
	require.ErrorIs(t, err, ossfs.ErrNotFound)
	_, err = mem.Stat(context.Background(), "filtered/2025/ignore.json")
	require.ErrorIs(t, err, ossfs.ErrNotFound)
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

	_, err := run("", "auth", "check", "r2")
	require.Error(t, err)

	out, err := run("super-r2-secret\n", "auth", "set-secret", "r2")
	require.NoError(t, err)
	assert.NotContains(t, out, "super-r2-secret")
	assert.Contains(t, out, "keyring://oss/r2")

	out, err = run("", "--lang", "ko", "auth", "check", "r2")
	require.NoError(t, err)
	assert.NotContains(t, out, "super-r2-secret")
	assert.Contains(t, out, "인증 설정 확인 완료")

	out, err = run("", "auth", "delete-secret", "r2")
	require.NoError(t, err)
	assert.Contains(t, out, "Deleted secret")

	_, err = run("", "auth", "check", "r2")
	require.Error(t, err)
}

func TestMetaGetSetAndStatCLI(t *testing.T) {
	ctx := context.Background()
	mem := memory.New(0)
	_, err := mem.Put(ctx, "report.json", bytes.NewReader([]byte(`{"ok":true}`)), ossfs.PutOptions{
		System: ossfs.SystemMetadata{
			ContentType:  "application/json",
			CacheControl: "max-age=60",
		},
		Metadata: map[string]string{
			"app-env": "dev",
			"legacy":  "remove-me",
		},
	})
	require.NoError(t, err)

	appCfg := &config.AppConfig{
		DefaultProfile: "mem",
		Profiles: map[string]config.ProfileConfig{
			"mem": {Driver: "memory", Bucket: "b"},
		},
	}

	run := func(args ...string) (string, error) {
		var buf bytes.Buffer
		root := cmd.NewRootCmd(&cmd.Options{
			ConfigLoader: func(_ string) (*config.AppConfig, error) { return appCfg, nil },
			StoreOpener:  func(_ context.Context, _ config.ProfileConfig) (ossfs.Store, error) { return mem, nil },
		})
		root.SetOut(&buf)
		root.SetErr(&buf)
		root.SetArgs(args)
		err := root.Execute()
		return buf.String(), err
	}

	out, err := run("meta", "get", "report.json")
	require.NoError(t, err)
	assert.Contains(t, out, "[System Metadata]")
	assert.Contains(t, out, "[User Metadata]")
	assert.Contains(t, out, "app-env: dev")
	assert.NotContains(t, out, "oss-sha256")

	// 내부 예약 키 직접 수정은 차단해야 한다.
	_, err = run("meta", "set", "report.json", "--meta", "oss-sha256=bad")
	require.ErrorIs(t, err, ossfs.ErrMetadataInvalid)

	out, err = run("--lang", "ko", "meta", "set", "report.json",
		"--cache-control", "public, max-age=300",
		"--meta", "app-env=prod",
		"--meta", "note=한국어",
		"--unset", "legacy",
	)
	require.NoError(t, err)
	assert.Contains(t, out, "메타데이터 갱신 완료")
	assert.Contains(t, out, "app-env: prod")
	assert.Contains(t, out, "note: 한국어")
	assert.NotContains(t, out, "legacy:")

	// stat에서도 시스템/사용자 메타데이터가 보여야 한다.
	statOut, err := run("stat", "report.json")
	require.NoError(t, err)
	assert.Contains(t, statOut, "Cache-Control: public, max-age=300")
	assert.Contains(t, statOut, "app-env: prod")

	// JSON 출력 확인
	jsonOut, err := run("--json", "meta", "get", "report.json")
	require.NoError(t, err)
	assert.Contains(t, jsonOut, `"cacheControl": "public, max-age=300"`)
	assert.Contains(t, jsonOut, `"app-env": "prod"`)

	// replace로 사용자 메타데이터 전체 교체
	_, err = run("meta", "set", "report.json", "--replace", "--meta", "only=one")
	require.NoError(t, err)
	after, err := mem.Stat(ctx, "report.json")
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"only": "one"}, after.Metadata)
	assert.Equal(t, "application/json", after.ContentType)
}

func TestMultipartListAndCleanCLI(t *testing.T) {
	ctx := context.Background()
	mem := memory.New(1024)
	uid, err := mem.CreateMultipart(ctx, "pending/video.bin", ossfs.MultipartInitOptions{})
	require.NoError(t, err)
	_, err = mem.UploadPart(ctx, "pending/video.bin", uid, 1, bytes.NewReader([]byte("chunk1")), 6, "")
	require.NoError(t, err)

	appCfg := &config.AppConfig{
		DefaultProfile: "mem",
		Profiles: map[string]config.ProfileConfig{
			"mem": {Driver: "memory", Bucket: "b"},
		},
	}

	run := func(args ...string) (string, error) {
		var buf bytes.Buffer
		root := cmd.NewRootCmd(&cmd.Options{
			ConfigLoader: func(_ string) (*config.AppConfig, error) { return appCfg, nil },
			StoreOpener:  func(_ context.Context, _ config.ProfileConfig) (ossfs.Store, error) { return mem, nil },
		})
		root.SetOut(&buf)
		root.SetErr(&buf)
		root.SetArgs(args)
		err := root.Execute()
		return buf.String(), err
	}

	listOut, err := run("multipart", "list", "--prefix", "pending/")
	require.NoError(t, err)
	assert.Contains(t, listOut, "pending/video.bin")
	assert.Contains(t, listOut, uid)

	dryOut, err := run("--lang", "ko", "multipart", "clean", "--prefix", "pending/", "--dry-run")
	require.NoError(t, err)
	assert.Contains(t, dryOut, "미완료 업로드 1건 정리 완료")
	assert.Equal(t, 1, mem.ActiveMultipartCount())

	cleanJSON, err := run("--json", "multipart", "clean", "--prefix", "pending/")
	require.NoError(t, err)
	assert.Contains(t, cleanJSON, `"aborted": 1`)
	assert.Equal(t, 0, mem.ActiveMultipartCount())

	emptyOut, err := run("multipart", "list")
	require.NoError(t, err)
	assert.Contains(t, emptyOut, "No incomplete multipart uploads.")
}

func TestDeltaCLI(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "delta.bin")
	orig := bytes.Repeat([]byte("A"), 4*1024*1024)
	require.NoError(t, os.WriteFile(src, orig, 0o644))

	mem := memory.New(1024 * 1024)
	appCfg := &config.AppConfig{
		DefaultProfile: "mem",
		Profiles: map[string]config.ProfileConfig{
			"mem": {Driver: "memory", Bucket: "b", PartSizeMB: 1},
		},
	}

	run := func(args ...string) (string, error) {
		var buf bytes.Buffer
		root := cmd.NewRootCmd(&cmd.Options{
			ConfigLoader: func(_ string) (*config.AppConfig, error) { return appCfg, nil },
			StoreOpener:  func(_ context.Context, _ config.ProfileConfig) (ossfs.Store, error) { return mem, nil },
		})
		root.SetOut(&buf)
		root.SetErr(&buf)
		root.SetArgs(args)
		err := root.Execute()
		return buf.String(), err
	}

	_, err := run("cp", src, "remote:delta.bin", "--delta", "--part-size", "1")
	require.NoError(t, err)

	// 1 MiB만 수정 후 재업로드하면 3 MiB가 재사용돼야 한다.
	mod := append([]byte(nil), orig...)
	copy(mod[3*1024*1024:], bytes.Repeat([]byte("B"), 1024*1024))
	require.NoError(t, os.WriteFile(src, mod, 0o644))

	outJSON, err := run("--json", "cp", src, "remote:delta.bin", "--delta", "--part-size", "1")
	require.NoError(t, err)
	assert.Contains(t, outJSON, `"reason": "delta"`)
	assert.Contains(t, outJSON, `"reusedBytes": 3145728`)

	// 다시 1 MiB 수정 후 sync --delta 한국어 출력 확인
	mod2 := append([]byte(nil), mod...)
	copy(mod2[1024*1024:2*1024*1024], bytes.Repeat([]byte("C"), 1024*1024))
	require.NoError(t, os.WriteFile(src, mod2, 0o644))

	syncOut, err := run("--lang", "ko", "sync", dir, "remote:", "--delta", "--part-size", "1")
	require.NoError(t, err)
	assert.Contains(t, syncOut, "서버 재사용(델타): 3.0 MiB")

	// --chunking cdc로 앞부분 137바이트 삽입 후 재사용 동작 확인
	cdcPath := filepath.Join(dir, "cdc.bin")
	cdcData := make([]byte, 8*1024*1024)
	var x uint64 = 12345
	for i := 0; i < len(cdcData); i += 8 {
		x += 0x9e3779b97f4a7c15
		z := (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
		z = (z ^ (z >> 27)) * 0x94d049bb133111eb
		z = z ^ (z >> 31)
		cdcData[i] = byte(z)
		cdcData[i+1] = byte(z >> 8)
		cdcData[i+2] = byte(z >> 16)
		cdcData[i+3] = byte(z >> 24)
		cdcData[i+4] = byte(z >> 32)
		cdcData[i+5] = byte(z >> 40)
		cdcData[i+6] = byte(z >> 48)
		cdcData[i+7] = byte(z >> 56)
	}
	require.NoError(t, os.WriteFile(cdcPath, cdcData, 0o644))
	_, err = run("cp", cdcPath, "remote:cdc.bin", "--chunking", "cdc")
	require.NoError(t, err)

	cdcMod := append(bytes.Repeat([]byte{0x77}, 137), cdcData...)
	require.NoError(t, os.WriteFile(cdcPath, cdcMod, 0o644))
	cdcOut, err := run("--json", "cp", cdcPath, "remote:cdc.bin", "--chunking", "cdc")
	require.NoError(t, err)
	assert.Contains(t, cdcOut, `"reason": "delta"`)
}

func TestAuthCheckNativeAllAndStrict(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("AWS_WEB_IDENTITY_TOKEN_FILE", "")
	t.Setenv("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "")
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "")
	t.Setenv("AWS_CONFIG_FILE", "")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AZURE_CLIENT_ID", "")
	t.Setenv("AZURE_TENANT_ID", "")
	t.Setenv("AZURE_FEDERATED_TOKEN_FILE", "")
	t.Setenv("IDENTITY_ENDPOINT", "")
	t.Setenv("AZURE_CONFIG_DIR", filepath.Join(tmp, "az"))
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("GCE_METADATA_HOST", "")
	t.Setenv("CLOUDSDK_CONFIG", filepath.Join(tmp, "gcloud"))

	secStore := secret.NewMemoryStore()
	require.NoError(t, secStore.Set("oss", "r2", "r2-secret"))

	appCfg := &config.AppConfig{
		DefaultProfile: "aws",
		Profiles: map[string]config.ProfileConfig{
			"aws": {Driver: "s3", Bucket: "b1", AWSProfile: "corp"},
			"az":  {Driver: "azblob", Bucket: "b2"},
			"r2":  {Driver: "s3-compat", Bucket: "b3", SecretRef: "keyring://oss/r2"},
		},
	}

	run := func(args ...string) (string, error) {
		var buf bytes.Buffer
		root := cmd.NewRootCmd(&cmd.Options{
			SecretStore:  secStore,
			ConfigLoader: func(_ string) (*config.AppConfig, error) { return appCfg, nil },
		})
		root.SetOut(&buf)
		root.SetErr(&buf)
		root.SetArgs(args)
		err := root.Execute()
		return buf.String(), err
	}

	// 미준비 상태: 로그인 명령 힌트 출력, 기본은 exit 0
	out, err := run("auth", "check", "--all")
	require.NoError(t, err)
	assert.Contains(t, out, "aws sso login --profile corp")
	assert.Contains(t, out, "az login")
	assert.Contains(t, out, "Auth OK (profile: r2, mode: keyring)")

	// --strict: 네이티브 미준비 시 오류 반환
	_, err = run("auth", "check", "aws", "--strict")
	require.Error(t, err)

	// AWS config 파일 생성 후 준비 상태 확인
	awsCfgPath := filepath.Join(tmp, "aws-config")
	require.NoError(t, os.WriteFile(awsCfgPath, []byte("[profile corp]\n"), 0o600))
	t.Setenv("AWS_CONFIG_FILE", awsCfgPath)

	okOut, err := run("--lang", "ko", "auth", "check", "aws", "--strict")
	require.NoError(t, err)
	assert.Contains(t, okOut, "인증 설정 확인 완료")
	assert.Contains(t, okOut, "file:AWS_CONFIG_FILE")

	jsonOut, err := run("--json", "auth", "check", "aws")
	require.NoError(t, err)
	assert.Contains(t, jsonOut, `"nativeReady": true`)
}

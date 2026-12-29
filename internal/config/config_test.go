package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jjang-go/oss/internal/config"
	"github.com/jjang-go/oss/internal/secret"
)

func TestLoadProfileEnvOverrideAndMasking(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "oss.yaml")
	yamlContent := `default_profile: minio
profiles:
  minio:
    driver: s3-compat
    bucket: test-bucket
    endpoint: http://localhost:9000
    access_key: ak-demo
    secret_key: super-secret-value
    session_token: session-secret-token
    use_path_style: true
    part_size_mb: 16
`
	if err := os.WriteFile(cfgPath, []byte(yamlContent), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load 실패: %v", err)
	}

	name, prof, err := cfg.ResolveProfile("")
	if err != nil {
		t.Fatalf("ResolveProfile 실패: %v", err)
	}
	if name != "minio" || prof.Driver != "s3-compat" || prof.Bucket != "test-bucket" {
		t.Fatalf("프로파일 내용 불일치: name=%s prof=%+v", name, prof)
	}

	// 마스킹 확인
	masked := prof.Masked()
	if masked.SecretKey != "***" || masked.SessionToken != "***" {
		t.Fatalf("민감 필드가 마스킹되지 않음: %+v", masked)
	}
	if prof.SecretKey != "super-secret-value" {
		t.Fatalf("Masked()가 원본을 변경함")
	}

	// DriverConfig 변환 확인
	dCfg := prof.ToDriverConfig()
	if dCfg.PartSize != 16*1024*1024 || !dCfg.UsePathStyle {
		t.Fatalf("ToDriverConfig 오류: %+v", dCfg)
	}

	// 환경 변수 오버라이드 확인
	t.Setenv("OSS_DRIVER", "s3")
	t.Setenv("OSS_BUCKET", "env-bucket")
	envCfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("환경 변수 오버라이드 로드 실패: %v", err)
	}
	_, envProf, err := envCfg.ResolveProfile("")
	if err != nil || envProf.Driver != "s3" || envProf.Bucket != "env-bucket" {
		t.Fatalf("환경 변수 오버라이드 결과 불일치: prof=%+v err=%v", envProf, err)
	}
}

func TestResolveSecretsNativeEnvAndKeyring(t *testing.T) {
	// 1. native + aws_profile
	native := config.ProfileConfig{
		Driver:     "s3",
		Bucket:     "prod",
		AuthMode:   "native",
		AWSProfile: "corp-sso",
	}
	dCfg := native.ToDriverConfig()
	if dCfg.Auth.Mode != "native" || dCfg.Auth.Profile != "corp-sso" {
		t.Fatalf("unexpected AuthConfig: %+v", dCfg.Auth)
	}

	// 2. *_env 및 secret_ref(keyring://)
	t.Setenv("TEST_R2_AK", "r2-ak-value")
	t.Setenv("TEST_R2_SK", "r2-sk-value")
	mem := secret.NewMemoryStore()
	if err := mem.Set("oss", "r2-kr", "r2-keyring-secret"); err != nil {
		t.Fatal(err)
	}

	envProf := config.ProfileConfig{
		Driver:       "s3-compat",
		Bucket:       "r2-bucket",
		AuthMode:     "env",
		AccessKeyEnv: "TEST_R2_AK",
		SecretKeyEnv: "TEST_R2_SK",
	}
	resolvedEnv, err := envProf.ResolveSecrets(mem)
	if err != nil || resolvedEnv.AccessKey != "r2-ak-value" || resolvedEnv.SecretKey != "r2-sk-value" {
		t.Fatalf("env resolve failed: prof=%+v err=%v", resolvedEnv, err)
	}
	if envProf.SecretKey != "" {
		t.Fatalf("ResolveSecrets must not mutate original profile")
	}

	krProf := config.ProfileConfig{
		Driver:    "s3-compat",
		Bucket:    "r2-bucket",
		AuthMode:  "keyring",
		AccessKey: "ak-kr",
		SecretRef: "keyring://oss/r2-kr",
	}
	resolvedKr, err := krProf.ResolveSecrets(mem)
	if err != nil || resolvedKr.SecretKey != "r2-keyring-secret" {
		t.Fatalf("keyring resolve failed: prof=%+v err=%v", resolvedKr, err)
	}
}

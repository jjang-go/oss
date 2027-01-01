package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jjang-go/oss/internal/config"
	"github.com/jjang-go/oss/internal/secret"
)

func TestLoadRejectsPlaintextSecretsByDefault(t *testing.T) {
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

	// 기본 Load는 YAML 평문 secret_key/session_token을 거부해야 한다.
	t.Setenv("OSS_ALLOW_PLAINTEXT_SECRETS", "")
	if _, err := config.Load(cfgPath); !errors.Is(err, config.ErrPlaintextSecretInConfig) {
		t.Fatalf("expected ErrPlaintextSecretInConfig, got %v", err)
	}

	// 명시적 옵션을 주면 로드 가능하며 Masked()가 원문을 가려야 한다.
	cfg, err := config.LoadWithOptions(cfgPath, config.LoadOptions{AllowPlaintextSecrets: true})
	if err != nil {
		t.Fatalf("LoadWithOptions failed: %v", err)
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

	// 환경 변수로 허용한 경우에도 동작해야 한다.
	t.Setenv("OSS_ALLOW_PLAINTEXT_SECRETS", "1")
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

func TestCleanConfigNativeDefaultsAndEnvOverride(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "oss.yaml")
	yamlContent := `default_profile: aws-prod
profiles:
  aws-prod:
    driver: s3
    bucket: prod-bucket
    region: ap-northeast-2
  az-prod:
    driver: azblob
    bucket: my-container
    access_key: mystorageaccount
  gcs-prod:
    driver: gcs
    bucket: my-gcs-bucket
  r2-prod:
    driver: s3-compat
    bucket: r2-bucket
    secret_ref: keyring://oss/r2-prod
`
	if err := os.WriteFile(cfgPath, []byte(yamlContent), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("OSS_ALLOW_PLAINTEXT_SECRETS", "")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("clean config should load without plaintext opt-in: %v", err)
	}
	for name, wantMode := range map[string]string{
		"aws-prod": "native",
		"az-prod":  "native",
		"gcs-prod": "native",
		"r2-prod":  "keyring",
	} {
		if got := cfg.Profiles[name].AuthMode; got != wantMode {
			t.Fatalf("profile %s AuthMode = %q, want %q", name, got, wantMode)
		}
		if got := cfg.Profiles[name].ToDriverConfig().Auth.Mode; got != wantMode {
			t.Fatalf("profile %s DriverConfig Auth.Mode = %q, want %q", name, got, wantMode)
		}
	}
}

func TestProfileValidationAndProbeNativeAuth(t *testing.T) {
	badCases := []config.ProfileConfig{
		{Driver: "s3", AuthMode: "weird"},
		{Driver: "s3-compat", AuthMode: "keyring"},
		{Driver: "s3-compat", SecretRef: "http://invalid"},
		{Driver: "s3-compat", AuthMode: "env"},
	}
	for _, p := range badCases {
		if err := p.Validate(); err == nil {
			t.Fatalf("expected validation error for %+v", p)
		}
	}

	// 격리된 임시 디렉터리로 CSP 네이티브 인증 프로브 검증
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

	awsMissing := config.ProbeNativeAuth("aws-prod", config.ProfileConfig{Driver: "s3", AWSProfile: "corp-sso"})
	if awsMissing.Ready || !strings.Contains(awsMissing.LoginHint, "aws sso login --profile corp-sso") {
		t.Fatalf("unexpected aws missing status: %+v", awsMissing)
	}
	awsCfg := filepath.Join(tmp, "aws-config")
	if err := os.WriteFile(awsCfg, []byte("[profile corp-sso]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", awsCfg)
	if st := config.ProbeNativeAuth("aws-prod", config.ProfileConfig{Driver: "s3", AWSProfile: "corp-sso"}); !st.Ready {
		t.Fatalf("expected aws ready when AWS_CONFIG_FILE exists: %+v", st)
	}

	azMissing := config.ProbeNativeAuth("az-prod", config.ProfileConfig{Driver: "azblob"})
	if azMissing.Ready || !strings.Contains(azMissing.LoginHint, "az login") {
		t.Fatalf("unexpected azure missing status: %+v", azMissing)
	}
	if err := os.MkdirAll(filepath.Join(tmp, "az"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "az", "azureProfile.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st := config.ProbeNativeAuth("az-prod", config.ProfileConfig{Driver: "azblob"}); !st.Ready {
		t.Fatalf("expected azure ready when azureProfile.json exists: %+v", st)
	}

	gcsMissing := config.ProbeNativeAuth("gcs-prod", config.ProfileConfig{Driver: "gcs"})
	if gcsMissing.Ready || !strings.Contains(gcsMissing.LoginHint, "gcloud auth application-default login") {
		t.Fatalf("unexpected gcs missing status: %+v", gcsMissing)
	}
	if err := os.MkdirAll(filepath.Join(tmp, "gcloud"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "gcloud", "application_default_credentials.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st := config.ProbeNativeAuth("gcs-prod", config.ProfileConfig{Driver: "gcs"}); !st.Ready {
		t.Fatalf("expected gcs ready when ADC json exists: %+v", st)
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

func TestOCINativeDefaultAndProbe(t *testing.T) {
	prof := config.ProfileConfig{
		Driver:        "oci",
		Bucket:        "my-oci-bucket",
		Region:        "ap-seoul-1",
		Namespace:     "demo-ns",
		ConfigProfile: "PROD",
	}
	if mode := prof.EffectiveAuthMode(); mode != "native" {
		t.Fatalf("expected native default for oci, got %q", mode)
	}
	dCfg := prof.ToDriverConfig()
	if dCfg.Extra["namespace"] != "demo-ns" || dCfg.Extra["configProfile"] != "PROD" || dCfg.Auth.Profile != "PROD" {
		t.Fatalf("unexpected oci DriverConfig: %+v", dCfg)
	}

	tmpFile := filepath.Join(t.TempDir(), "oci-config")
	if err := os.WriteFile(tmpFile, []byte("[DEFAULT]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OCI_CONFIG_FILE", tmpFile)
	st := config.ProbeNativeAuth("oci-prod", prof)
	if !st.Ready || st.Source != "file:OCI_CONFIG_FILE" || st.LoginHint != "oci session authenticate" {
		t.Fatalf("unexpected ProbeNativeAuth result for oci: %+v", st)
	}
}

func TestIBMCOSNativeDefaultAndProbe(t *testing.T) {
	prof := config.ProfileConfig{
		Driver:            "ibmcos",
		Bucket:            "my-ibm-bucket",
		Region:            "us-south",
		ServiceInstanceID: "crn:v1:bluemix:public:cloud-object-storage:global:a/test::",
	}
	if mode := prof.EffectiveAuthMode(); mode != "native" {
		t.Fatalf("expected native default for ibmcos, got %q", mode)
	}
	dCfg := prof.ToDriverConfig()
	if dCfg.Extra["serviceInstanceId"] != prof.ServiceInstanceID {
		t.Fatalf("unexpected ibmcos DriverConfig: %+v", dCfg)
	}

	t.Setenv("IBMCLOUD_API_KEY", "test-api-key")
	st := config.ProbeNativeAuth("ibm-prod", prof)
	if !st.Ready || st.Source != "env:IBMCLOUD_API_KEY" || st.LoginHint != "ibmcloud login" {
		t.Fatalf("unexpected ProbeNativeAuth result for ibmcos: %+v", st)
	}
}

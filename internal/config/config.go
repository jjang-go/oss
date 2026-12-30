// Package config는 Viper를 사용해 YAML 설정 파일과 OSS_* 환경 변수에서 스토리지 프로파일을 읽는다.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/viper"

	"github.com/jjang-go/oss/internal/secret"
	"github.com/jjang-go/oss/pkg/ossfs"
)

const maskedValue = "***"

// ErrPlaintextSecretInConfig는 설정 파일(YAML)에 평문 secret_key 또는 session_token이 포함됐을 때 반환한다.
var ErrPlaintextSecretInConfig = errors.New("config: plaintext secret_key or session_token is forbidden in config file")

// LoadOptions는 설정 파일 로딩 보안 정책 옵션이다.
type LoadOptions struct {
	// AllowPlaintextSecrets가 true일 때만 YAML 파일의 평문 secret_key/session_token을 허용한다.
	AllowPlaintextSecrets bool
}

// ProfileConfig는 단일 Object Storage 연결 프로파일 설정이다.
type ProfileConfig struct {
	Driver                 string `mapstructure:"driver" json:"driver"`
	Bucket                 string `mapstructure:"bucket" json:"bucket"`
	Region                 string `mapstructure:"region" json:"region,omitempty"`
	Endpoint               string `mapstructure:"endpoint" json:"endpoint,omitempty"`
	AuthMode               string `mapstructure:"auth_mode" json:"authMode,omitempty"`
	AWSProfile             string `mapstructure:"aws_profile" json:"awsProfile,omitempty"`
	GCPProject             string `mapstructure:"gcp_project" json:"gcpProject,omitempty"`
	Namespace              string `mapstructure:"namespace" json:"namespace,omitempty"`
	ConfigProfile          string `mapstructure:"config_profile" json:"configProfile,omitempty"`
	ServiceInstanceID      string `mapstructure:"service_instance_id" json:"serviceInstanceId,omitempty"`
	CredentialsFile        string `mapstructure:"credentials_file" json:"credentialsFile,omitempty"`
	AccessKey              string `mapstructure:"access_key" json:"accessKey,omitempty"`
	SecretKey              string `mapstructure:"secret_key" json:"secretKey,omitempty"`
	SessionToken           string `mapstructure:"session_token" json:"sessionToken,omitempty"`
	AccessKeyEnv           string `mapstructure:"access_key_env" json:"accessKeyEnv,omitempty"`
	SecretKeyEnv           string `mapstructure:"secret_key_env" json:"secretKeyEnv,omitempty"`
	SessionTokenEnv        string `mapstructure:"session_token_env" json:"sessionTokenEnv,omitempty"`
	SecretRef              string `mapstructure:"secret_ref" json:"secretRef,omitempty"`
	UsePathStyle           *bool  `mapstructure:"use_path_style" json:"usePathStyle,omitempty"`
	DisableDefaultChecksum *bool  `mapstructure:"disable_default_checksum" json:"disableDefaultChecksum,omitempty"`
	PartSizeMB             int64  `mapstructure:"part_size_mb" json:"partSizeMB,omitempty"`
	Concurrency            int    `mapstructure:"concurrency" json:"concurrency,omitempty"`
}

// AppConfig는 전체 프로파일 목록, 기본 프로파일 이름, 기본 표시 언어를 담는다.
type AppConfig struct {
	Language       string                   `mapstructure:"language" json:"language,omitempty"`
	DefaultProfile string                   `mapstructure:"default_profile" json:"defaultProfile"`
	Profiles       map[string]ProfileConfig `mapstructure:"profiles" json:"profiles"`
}

// Masked는 SecretKey와 SessionToken을 마스킹한 복사본을 반환한다.
// CLI 출력이나 로그에는 반드시 Masked() 결과를 사용해야 한다.
func (p ProfileConfig) Masked() ProfileConfig {
	cp := p
	if cp.SecretKey != "" {
		cp.SecretKey = maskedValue
	}
	if cp.SessionToken != "" {
		cp.SessionToken = maskedValue
	}
	return cp
}

// ResolveSecrets는 *_env 환경 변수와 secret_ref(keyring:// 또는 env://) 참조를 해석한 새 복사본을 반환한다.
// 원본 ProfileConfig는 변경하지 않으므로 출력 시에는 항상 원본 Masked()를 사용할 수 있다.
func (p ProfileConfig) ResolveSecrets(store secret.Store) (ProfileConfig, error) {
	cp := p
	if cp.AccessKeyEnv != "" && cp.AccessKey == "" {
		v, ok := os.LookupEnv(cp.AccessKeyEnv)
		if !ok || v == "" {
			return ProfileConfig{}, fmt.Errorf("config: environment variable %q is not set", cp.AccessKeyEnv)
		}
		cp.AccessKey = v
	}
	if cp.SecretKeyEnv != "" && cp.SecretKey == "" {
		v, ok := os.LookupEnv(cp.SecretKeyEnv)
		if !ok || v == "" {
			return ProfileConfig{}, fmt.Errorf("config: environment variable %q is not set", cp.SecretKeyEnv)
		}
		cp.SecretKey = v
	}
	if cp.SessionTokenEnv != "" && cp.SessionToken == "" {
		v, ok := os.LookupEnv(cp.SessionTokenEnv)
		if !ok || v == "" {
			return ProfileConfig{}, fmt.Errorf("config: environment variable %q is not set", cp.SessionTokenEnv)
		}
		cp.SessionToken = v
	}
	if cp.SecretRef != "" && cp.SecretKey == "" {
		v, err := secret.ResolveRef(cp.SecretRef, store)
		if err != nil {
			return ProfileConfig{}, fmt.Errorf("config: failed to resolve secret_ref: %w", err)
		}
		cp.SecretKey = v
	}
	return cp, nil
}

// EffectiveAuthMode는 명시값·참조·드라이버 특성을 반영해 실제 사용할 인증 모드를 결정한다.
// AWS(s3), Azure(azblob), GCP(gcs)는 별도 비밀 참조가 없으면 항상 native를 기본값으로 사용한다.
func (p ProfileConfig) EffectiveAuthMode() string {
	if mode := strings.ToLower(strings.TrimSpace(p.AuthMode)); mode != "" {
		return mode
	}
	if strings.TrimSpace(p.SecretRef) != "" {
		return "keyring"
	}
	if strings.TrimSpace(p.SecretKeyEnv) != "" || strings.TrimSpace(p.AccessKeyEnv) != "" || strings.TrimSpace(p.SessionTokenEnv) != "" {
		return "env"
	}
	switch strings.ToLower(strings.TrimSpace(p.Driver)) {
	case "s3", "azblob", "gcs", "oci", "ibmcos":
		return "native"
	}
	if p.SecretKey != "" || p.AccessKey != "" {
		return "static"
	}
	return "native"
}

// Validate는 프로파일 인증 모드와 참조 스킴의 일관성을 검증한다.
func (p ProfileConfig) Validate() error {
	mode := p.EffectiveAuthMode()
	switch mode {
	case "native", "keyring", "env", "static":
	default:
		return fmt.Errorf("config: unsupported auth_mode %q (valid: native, keyring, env, static)", mode)
	}
	if ref := strings.TrimSpace(p.SecretRef); ref != "" {
		if !strings.HasPrefix(ref, "keyring://") && !strings.HasPrefix(ref, "env://") {
			return fmt.Errorf("config: invalid secret_ref scheme %q (expected keyring:// or env://)", ref)
		}
	}
	if mode == "keyring" && strings.TrimSpace(p.SecretRef) == "" {
		return errors.New("config: auth_mode \"keyring\" requires secret_ref (e.g. keyring://oss/<profile>)")
	}
	if mode == "env" && strings.TrimSpace(p.SecretKeyEnv) == "" && strings.TrimSpace(p.AccessKeyEnv) == "" && strings.TrimSpace(p.SessionTokenEnv) == "" {
		return errors.New("config: auth_mode \"env\" requires at least one *_env reference")
	}
	return nil
}

// ToDriverConfig는 ProfileConfig를 ossfs.DriverConfig로 변환한다.
func (p ProfileConfig) ToDriverConfig() ossfs.DriverConfig {
	cfg := ossfs.DriverConfig{
		Driver:   p.Driver,
		Bucket:   p.Bucket,
		Region:   p.Region,
		Endpoint: p.Endpoint,
		Auth: ossfs.AuthConfig{
			Mode:         p.EffectiveAuthMode(),
			Profile:      p.AWSProfile,
			AccessKey:    p.AccessKey,
			SecretKey:    p.SecretKey,
			SessionToken: p.SessionToken,
		},
		AccessKey:    p.AccessKey,
		SecretKey:    p.SecretKey,
		SessionToken: p.SessionToken,
		Extra:        map[string]any{},
	}
	if p.PartSizeMB > 0 {
		cfg.PartSize = p.PartSizeMB * 1024 * 1024
	}
	if p.UsePathStyle != nil {
		cfg.UsePathStyle = *p.UsePathStyle
		cfg.Extra["usePathStyle"] = *p.UsePathStyle
	}
	if p.DisableDefaultChecksum != nil {
		cfg.DisableDefaultChecksum = *p.DisableDefaultChecksum
		cfg.Extra["disableDefaultChecksum"] = *p.DisableDefaultChecksum
	}
	if p.GCPProject != "" {
		cfg.Extra["gcpProject"] = p.GCPProject
	}
	if p.Namespace != "" {
		cfg.Extra["namespace"] = p.Namespace
	}
	if p.ConfigProfile != "" {
		cfg.Extra["configProfile"] = p.ConfigProfile
		if cfg.Auth.Profile == "" {
			cfg.Auth.Profile = p.ConfigProfile
		}
	}
	if p.ServiceInstanceID != "" {
		cfg.Extra["serviceInstanceId"] = p.ServiceInstanceID
	}
	if p.CredentialsFile != "" {
		cfg.Extra["credentialsFile"] = p.CredentialsFile
	}
	return cfg
}

// ResolveProfile은 이름으로 프로파일을 찾는다. 이름이 비어 있으면 DefaultProfile을 사용한다.
func (c *AppConfig) ResolveProfile(name string) (string, ProfileConfig, error) {
	if c == nil || len(c.Profiles) == 0 {
		return "", ProfileConfig{}, errors.New("config: no profiles configured")
	}
	target := strings.TrimSpace(name)
	if target == "" {
		target = strings.TrimSpace(c.DefaultProfile)
	}
	if target == "" {
		return "", ProfileConfig{}, errors.New("config: default profile is not set (use --profile)")
	}
	prof, ok := c.Profiles[target]
	if !ok {
		return "", ProfileConfig{}, fmt.Errorf("config: profile not found: %q", target)
	}
	return target, prof, nil
}

// Load는 기본 보안 정책(YAML 평문 비밀 차단)으로 설정 파일을 로드한다.
// 테스트나 레거시 환경에서만 OSS_ALLOW_PLAINTEXT_SECRETS=1(또는 true)로 우회할 수 있다.
func Load(configPath string) (*AppConfig, error) {
	allowEnv := strings.ToLower(strings.TrimSpace(os.Getenv("OSS_ALLOW_PLAINTEXT_SECRETS")))
	allow := allowEnv == "1" || allowEnv == "true"
	return LoadWithOptions(configPath, LoadOptions{AllowPlaintextSecrets: allow})
}

// LoadWithOptions는 지정 경로 → OSS_CONFIG 환경 변수 → ./oss.yaml → ~/.config/oss/config.yaml 순으로 설정 파일을 찾고,
// 평문 비밀 검사·기본 인증 모드 정규화·OSS_* 환경 변수 오버라이드를 병합해 AppConfig를 반환한다.
func LoadWithOptions(configPath string, opts LoadOptions) (*AppConfig, error) {
	v := viper.New()
	v.SetEnvPrefix("OSS")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))
	v.AutomaticEnv()

	resolvedPath := strings.TrimSpace(configPath)
	if resolvedPath == "" {
		resolvedPath = strings.TrimSpace(os.Getenv("OSS_CONFIG"))
	}

	if resolvedPath != "" {
		v.SetConfigFile(resolvedPath)
	} else {
		v.SetConfigName("oss")
		v.SetConfigType("yaml")
		v.AddConfigPath(".")
		if home, err := os.UserHomeDir(); err == nil {
			v.AddConfigPath(filepath.Join(home, ".config", "oss"))
		}
		// ~/.config/oss/config.yaml 기본 파일명도 직접 확인한다.
		if _, err := os.Stat("oss.yaml"); err != nil {
			if home, hErr := os.UserHomeDir(); hErr == nil {
				candidate := filepath.Join(home, ".config", "oss", "config.yaml")
				if _, sErr := os.Stat(candidate); sErr == nil {
					v.SetConfigFile(candidate)
				}
			}
		}
	}

	if err := v.ReadInConfig(); err != nil {
		var notFound viper.ConfigFileNotFoundError
		// 명시 경로가 아닌 경우 설정 파일이 없어도 환경 변수만으로 동작할 수 있게 허용한다.
		if resolvedPath != "" || !errors.As(err, &notFound) {
			return nil, fmt.Errorf("config: failed to read config file: %w", err)
		}
	}

	var cfg AppConfig
	if err := v.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("config: failed to parse config: %w", err)
	}
	if cfg.Profiles == nil {
		cfg.Profiles = make(map[string]ProfileConfig)
	}

	// 환경 변수 오버라이드 병합 전에 YAML 파일에 평문 비밀값이 들어왔는지 먼저 차단한다.
	for name, prof := range cfg.Profiles {
		if !opts.AllowPlaintextSecrets && (prof.SecretKey != "" || prof.SessionToken != "") {
			return nil, fmt.Errorf("%w: profile %q (use auth_mode: native, secret_ref: keyring://..., or secret_key_env)", ErrPlaintextSecretInConfig, name)
		}
		prof.AuthMode = prof.EffectiveAuthMode()
		if err := prof.Validate(); err != nil {
			return nil, fmt.Errorf("profile %q: %w", name, err)
		}
		cfg.Profiles[name] = prof
	}

	// 환경 변수 OSS_DEFAULT_PROFILE로 기본 프로파일을 덮어쓸 수 있다.
	if envDefault := strings.TrimSpace(os.Getenv("OSS_DEFAULT_PROFILE")); envDefault != "" {
		cfg.DefaultProfile = envDefault
	}
	// 환경 변수만으로 단일 default 프로파일을 빠르게 구성하는 경우를 지원한다.
	if envDriver := strings.TrimSpace(os.Getenv("OSS_DRIVER")); envDriver != "" {
		name := cfg.DefaultProfile
		if name == "" {
			name = "default"
			cfg.DefaultProfile = name
		}
		prof := cfg.Profiles[name]
		prof.Driver = envDriver
		if b := strings.TrimSpace(os.Getenv("OSS_BUCKET")); b != "" {
			prof.Bucket = b
		}
		if r := strings.TrimSpace(os.Getenv("OSS_REGION")); r != "" {
			prof.Region = r
		}
		if ep := strings.TrimSpace(os.Getenv("OSS_ENDPOINT")); ep != "" {
			prof.Endpoint = ep
		}
		if ak := strings.TrimSpace(os.Getenv("OSS_ACCESS_KEY")); ak != "" {
			prof.AccessKey = ak
		}
		if sk := strings.TrimSpace(os.Getenv("OSS_SECRET_KEY")); sk != "" {
			prof.SecretKey = sk
		}
		if st := strings.TrimSpace(os.Getenv("OSS_SESSION_TOKEN")); st != "" {
			prof.SessionToken = st
		}
		if strings.TrimSpace(prof.AuthMode) == "" || (os.Getenv("OSS_SECRET_KEY") != "" && prof.SecretRef == "" && prof.SecretKeyEnv == "") {
			prof.AuthMode = prof.EffectiveAuthMode()
		}
		if err := prof.Validate(); err != nil {
			return nil, fmt.Errorf("profile %q: %w", name, err)
		}
		cfg.Profiles[name] = prof
	}

	return &cfg, nil
}

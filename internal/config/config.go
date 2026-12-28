// Package config는 Viper를 사용해 YAML 설정 파일과 OSS_* 환경 변수에서 스토리지 프로파일을 읽는다.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/viper"

	"github.com/jjang-go/oss/pkg/ossfs"
)

const maskedValue = "***"

// ProfileConfig는 단일 Object Storage 연결 프로파일 설정이다.
type ProfileConfig struct {
	Driver                 string `mapstructure:"driver" json:"driver"`
	Bucket                 string `mapstructure:"bucket" json:"bucket"`
	Region                 string `mapstructure:"region" json:"region,omitempty"`
	Endpoint               string `mapstructure:"endpoint" json:"endpoint,omitempty"`
	AccessKey              string `mapstructure:"access_key" json:"accessKey,omitempty"`
	SecretKey              string `mapstructure:"secret_key" json:"secretKey,omitempty"`
	SessionToken           string `mapstructure:"session_token" json:"sessionToken,omitempty"`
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

// ToDriverConfig는 ProfileConfig를 ossfs.DriverConfig로 변환한다.
func (p ProfileConfig) ToDriverConfig() ossfs.DriverConfig {
	cfg := ossfs.DriverConfig{
		Driver:       p.Driver,
		Bucket:       p.Bucket,
		Region:       p.Region,
		Endpoint:     p.Endpoint,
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

// Load는 지정 경로 → OSS_CONFIG 환경 변수 → ./oss.yaml → ~/.config/oss/config.yaml 순으로 설정 파일을 찾고,
// OSS_* 환경 변수 오버라이드를 병합해 AppConfig를 반환한다.
func Load(configPath string) (*AppConfig, error) {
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
		cfg.Profiles[name] = prof
	}

	return &cfg, nil
}

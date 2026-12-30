// Package oci는 Oracle Cloud Infrastructure(OCI) Object Storage용 ossfs 드라이버다.
package oci

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/oracle/oci-go-sdk/v65/common"
	"github.com/oracle/oci-go-sdk/v65/common/auth"
	"github.com/oracle/oci-go-sdk/v65/objectstorage"

	"github.com/jjang-go/oss/pkg/ossfs"
)

func init() {
	ossfs.Register("oci", func(ctx context.Context, cfg ossfs.DriverConfig) (ossfs.Store, error) {
		opts := Options{
			Bucket:          cfg.Bucket,
			Region:          cfg.Region,
			Endpoint:        cfg.Endpoint,
			Auth:            cfg.Auth,
			PartSize:        cfg.PartSize,
			Namespace:       stringExtra(cfg.Extra, "namespace"),
			CredentialsFile: stringExtra(cfg.Extra, "credentialsFile"),
			ConfigProfile:   stringExtra(cfg.Extra, "configProfile"),
		}
		if opts.ConfigProfile == "" {
			opts.ConfigProfile = cfg.Auth.Profile
		}
		if opts.Auth.SecretKey == "" {
			opts.Auth.SecretKey = cfg.SecretKey
		}
		if opts.Auth.SessionToken == "" {
			opts.Auth.SessionToken = cfg.SessionToken
		}
		if opts.Auth.Extra == nil {
			opts.Auth.Extra = cfg.Extra
		}
		return New(ctx, opts)
	})
}

// Options는 OCI Object Storage 드라이버 초기화 옵션이다.
type Options struct {
	Bucket          string
	Namespace       string
	Region          string
	Endpoint        string
	Auth            ossfs.AuthConfig
	CredentialsFile string
	ConfigProfile   string
	PartSize        int64
	ConfigProvider  common.ConfigurationProvider
	HTTPClient      common.HTTPRequestDispatcher
	PollInterval    time.Duration
}

// New는 인증 체인을 해석해 OCI ObjectStorageClient를 생성하고 Store를 반환한다.
func New(ctx context.Context, opts Options) (*Store, error) {
	if strings.TrimSpace(opts.Bucket) == "" {
		return nil, fmt.Errorf("oci: bucket name is required")
	}

	cp := opts.ConfigProvider
	if cp == nil {
		var err error
		cp, err = resolveConfigProvider(opts)
		if err != nil {
			return nil, err
		}
	}

	client, err := objectstorage.NewObjectStorageClientWithConfigurationProvider(cp)
	if err != nil {
		return nil, fmt.Errorf("oci: failed to create object storage client: %w", err)
	}
	if strings.TrimSpace(opts.Region) != "" {
		client.SetRegion(strings.TrimSpace(opts.Region))
	}
	if strings.TrimSpace(opts.Endpoint) != "" {
		client.Host = strings.TrimRight(strings.TrimSpace(opts.Endpoint), "/")
	}
	if opts.HTTPClient != nil {
		client.HTTPClient = opts.HTTPClient
	}

	return NewWithClient(ctx, client, opts)
}

// NewWithClient는 이미 구성된 ObjectStorageClient로 Store를 생성한다.
// Namespace가 비어 있으면 GetNamespace로 자동 조회한다.
func NewWithClient(ctx context.Context, client objectstorage.ObjectStorageClient, opts Options) (*Store, error) {
	if strings.TrimSpace(opts.Bucket) == "" {
		return nil, fmt.Errorf("oci: bucket name is required")
	}

	ns := strings.TrimSpace(opts.Namespace)
	if ns == "" {
		resp, err := client.GetNamespace(ctx, objectstorage.GetNamespaceRequest{})
		if err != nil {
			return nil, fmt.Errorf("oci: failed to discover namespace: %w", err)
		}
		if resp.Value == nil || strings.TrimSpace(*resp.Value) == "" {
			return nil, fmt.Errorf("oci: empty namespace returned by service")
		}
		ns = strings.TrimSpace(*resp.Value)
	}

	region := strings.TrimSpace(opts.Region)
	if region == "" && client.ConfigurationProvider() != nil {
		if r, err := (*client.ConfigurationProvider()).Region(); err == nil {
			region = strings.TrimSpace(r)
		}
	}

	partSize := opts.PartSize
	if partSize <= 0 {
		partSize = ossfs.DefaultPartSize
	}
	pollInterval := opts.PollInterval
	if pollInterval <= 0 {
		pollInterval = 250 * time.Millisecond
	}

	return &Store{
		client:       client,
		namespace:    ns,
		bucket:       strings.TrimSpace(opts.Bucket),
		region:       region,
		partSize:     partSize,
		pollInterval: pollInterval,
	}, nil
}

func resolveConfigProvider(opts Options) (common.ConfigurationProvider, error) {
	mode := strings.ToLower(strings.TrimSpace(opts.Auth.Mode))
	if mode == "" {
		mode = "native"
	}

	switch mode {
	case "native":
		profile := strings.TrimSpace(opts.ConfigProfile)
		if profile == "" {
			profile = "DEFAULT"
		}
		if path := strings.TrimSpace(opts.CredentialsFile); path != "" {
			return common.CustomProfileConfigProvider(path, profile), nil
		}
		if cfgEnv := strings.TrimSpace(os.Getenv("OCI_CONFIG_FILE")); cfgEnv != "" && fileExists(cfgEnv) {
			return common.CustomProfileConfigProvider(cfgEnv, profile), nil
		}
		if home, err := os.UserHomeDir(); err == nil {
			defaultPath := filepath.Join(home, ".oci", "config")
			if fileExists(defaultPath) {
				return common.CustomProfileConfigProvider(defaultPath, profile), nil
			}
		}
		if strings.TrimSpace(os.Getenv("OCI_RESOURCE_PRINCIPAL_VERSION")) != "" {
			rp, err := auth.ResourcePrincipalConfigurationProvider()
			if err != nil {
				return nil, fmt.Errorf("oci: failed to initialize resource principal auth: %w", err)
			}
			return rp, nil
		}
		ip, err := auth.InstancePrincipalConfigurationProvider()
		if err != nil {
			return nil, fmt.Errorf("oci: failed to resolve native credentials (no ~/.oci/config, resource principal, or instance principal): %w", err)
		}
		return ip, nil

	case "static", "env", "keyring":
		tenancy := stringExtra(opts.Auth.Extra, "tenancy")
		user := stringExtra(opts.Auth.Extra, "user")
		fingerprint := stringExtra(opts.Auth.Extra, "fingerprint")
		region := strings.TrimSpace(opts.Region)
		privateKey := opts.Auth.SecretKey
		var passphrase *string
		if opts.Auth.SessionToken != "" {
			pw := opts.Auth.SessionToken
			passphrase = &pw
		}
		if tenancy == "" || user == "" || fingerprint == "" || privateKey == "" {
			return nil, fmt.Errorf("oci: auth_mode %q requires tenancy, user, fingerprint, and private key", mode)
		}
		return common.NewRawConfigurationProvider(tenancy, user, region, fingerprint, privateKey, passphrase), nil

	default:
		return nil, fmt.Errorf("oci: unsupported auth_mode %q", mode)
	}
}

func stringExtra(extra map[string]any, key string) string {
	if extra == nil {
		return ""
	}
	v, ok := extra[key]
	if !ok || v == nil {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func fileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

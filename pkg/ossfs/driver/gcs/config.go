// Package gcs는 Google Cloud Go SDK(cloud.google.com/go/storage)를 사용해
// Google Cloud Storage 및 fake-gcs-server 에뮬레이터를 ossfs.Store 인터페이스로 연결하는 드라이버다.
package gcs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"

	"cloud.google.com/go/storage"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/option"

	"github.com/jjang-go/oss/pkg/ossfs"
)

func init() {
	ossfs.Register("gcs", func(ctx context.Context, cfg ossfs.DriverConfig) (ossfs.Store, error) {
		return New(ctx, cfg)
	})
}

// Options는 직접 생성자(NewWithClient)에 전달할 세부 옵션이다.
type Options struct {
	Bucket         string
	ProjectID      string
	PartSize       int64
	GoogleAccessID string
	PrivateKey     []byte
	OwnClient      bool
}

// New는 DriverConfig를 바탕으로 GCS 클라이언트를 구성하고 Store를 생성한다.
// ADC(native), 서비스 계정/사용자 인증 JSON 원문(keyring/env/static), 자격 증명 파일(credentials_file)을 지원한다.
func New(ctx context.Context, cfg ossfs.DriverConfig) (*Store, error) {
	if strings.TrimSpace(cfg.Bucket) == "" {
		return nil, fmt.Errorf("gcs: bucket name is required")
	}

	authMode := strings.ToLower(strings.TrimSpace(cfg.Auth.Mode))
	secretKey := strings.TrimSpace(cfg.Auth.SecretKey)
	if secretKey == "" {
		secretKey = strings.TrimSpace(cfg.SecretKey)
	}
	credsFile := extraString(cfg.Extra, "credentialsFile")
	projectID := extraString(cfg.Extra, "gcpProject")
	withoutAuth := extraBool(cfg.Extra, "withoutAuth")

	clientOpts := make([]option.ClientOption, 0, 4)
	// XML 읽기 기본값은 커스텀 엔드포인트(fake-gcs-server 등)에서 경로 불일치가 발생하므로 JSON 읽기로 통일한다.
	clientOpts = append(clientOpts, storage.WithJSONReads())
	if ep := normalizeEndpoint(cfg.Endpoint); ep != "" {
		clientOpts = append(clientOpts, option.WithEndpoint(ep))
	}

	var (
		googleAccessID string
		privateKey     []byte
	)

	isLocalHTTP := strings.HasPrefix(strings.ToLower(strings.TrimSpace(cfg.Endpoint)), "http://")

	switch authMode {
	case "static", "env", "keyring":
		if strings.HasPrefix(secretKey, "{") {
			credType := detectCredentialsType([]byte(secretKey))
			clientOpts = append(clientOpts, option.WithAuthCredentialsJSON(credType, []byte(secretKey)))
			if credType == option.ServiceAccount {
				googleAccessID, privateKey = extractServiceAccountSigner([]byte(secretKey))
			}
		} else if credsFile != "" {
			raw, rErr := os.ReadFile(credsFile)
			if rErr != nil {
				return nil, fmt.Errorf("gcs: failed to read credentials file: %w", rErr)
			}
			credType := detectCredentialsType(raw)
			clientOpts = append(clientOpts, option.WithAuthCredentialsFile(credType, credsFile))
			if credType == option.ServiceAccount {
				googleAccessID, privateKey = extractServiceAccountSigner(raw)
			}
		} else {
			return nil, fmt.Errorf("gcs: auth mode %q requires service account JSON (secret_key/secret_ref) or credentials_file", authMode)
		}
	case "", "native", "default":
		if strings.HasPrefix(secretKey, "{") {
			credType := detectCredentialsType([]byte(secretKey))
			clientOpts = append(clientOpts, option.WithAuthCredentialsJSON(credType, []byte(secretKey)))
			if credType == option.ServiceAccount {
				googleAccessID, privateKey = extractServiceAccountSigner([]byte(secretKey))
			}
		} else if credsFile != "" {
			raw, rErr := os.ReadFile(credsFile)
			if rErr != nil {
				return nil, fmt.Errorf("gcs: failed to read credentials file: %w", rErr)
			}
			credType := detectCredentialsType(raw)
			clientOpts = append(clientOpts, option.WithAuthCredentialsFile(credType, credsFile))
			if credType == option.ServiceAccount {
				googleAccessID, privateKey = extractServiceAccountSigner(raw)
			}
		} else if withoutAuth || isLocalHTTP {
			clientOpts = append(clientOpts, option.WithoutAuthentication())
		}
	default:
		return nil, fmt.Errorf("gcs: unsupported auth mode %q (valid: native, env, keyring, static)", authMode)
	}

	client, err := storage.NewClient(ctx, clientOpts...)
	if err != nil {
		return nil, fmt.Errorf("gcs: failed to create storage client: %w", err)
	}

	return NewWithClient(client, Options{
		Bucket:         cfg.Bucket,
		ProjectID:      projectID,
		PartSize:       cfg.PartSize,
		GoogleAccessID: googleAccessID,
		PrivateKey:     privateKey,
		OwnClient:      true,
	})
}

// NewWithClient는 이미 구성된 *storage.Client로 Store를 생성한다.
func NewWithClient(client *storage.Client, opts Options) (*Store, error) {
	if client == nil {
		return nil, fmt.Errorf("gcs: storage client cannot be nil")
	}
	if strings.TrimSpace(opts.Bucket) == "" {
		return nil, fmt.Errorf("gcs: bucket name is required")
	}
	partSize := opts.PartSize
	if partSize <= 0 {
		partSize = ossfs.DefaultPartSize
	}
	return &Store{
		client:         client,
		bucket:         client.Bucket(opts.Bucket),
		bucketName:     opts.Bucket,
		projectID:      opts.ProjectID,
		partSize:       partSize,
		googleAccessID: opts.GoogleAccessID,
		privateKey:     opts.PrivateKey,
		ownClient:      opts.OwnClient,
		uploads:        make(map[string]*pendingUpload),
	}, nil
}

// normalizeEndpoint는 공식 Go storage.NewClient의 JSON API 경로 규약(/storage/v1/)에 맞춰 엔드포인트를 정규화한다.
func normalizeEndpoint(raw string) string {
	ep := strings.TrimSpace(raw)
	if ep == "" {
		return ""
	}
	u, err := url.Parse(ep)
	if err != nil {
		return strings.TrimRight(ep, "/") + "/storage/v1/"
	}
	p := strings.TrimRight(u.Path, "/")
	if p == "" {
		u.Path = "/storage/v1/"
	} else if !strings.HasSuffix(p, "/storage/v1") {
		u.Path = p + "/storage/v1/"
	} else {
		u.Path = p + "/"
	}
	return u.String()
}

func detectCredentialsType(raw []byte) option.CredentialsType {
	var meta struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &meta); err == nil {
		switch meta.Type {
		case "authorized_user":
			return option.AuthorizedUser
		case "external_account":
			return option.ExternalAccount
		case "impersonated_service_account":
			return option.ImpersonatedServiceAccount
		}
	}
	return option.ServiceAccount
}

func extractServiceAccountSigner(raw []byte) (string, []byte) {
	cfg, err := google.JWTConfigFromJSON(raw, storage.ScopeReadWrite)
	if err != nil || cfg.Email == "" || len(cfg.PrivateKey) == 0 {
		return "", nil
	}
	return cfg.Email, cfg.PrivateKey
}

func extraString(extra map[string]any, key string) string {
	if extra == nil {
		return ""
	}
	if s, ok := extra[key].(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func extraBool(extra map[string]any, key string) bool {
	if extra == nil {
		return false
	}
	b, ok := extra[key].(bool)
	return ok && b
}

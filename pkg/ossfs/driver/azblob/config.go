// Package azblob는 Azure SDK for Go(sdk/storage/azblob, sdk/azidentity)를 사용해
// Microsoft Azure Blob Storage 및 Azurite 에뮬레이터를 ossfs.Store 인터페이스로 연결하는 드라이버다.
package azblob

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/service"

	"github.com/jjang-go/oss/pkg/ossfs"
)

const (
	// DefaultURLCopyThreshold는 단일 UploadBlobFromURL 대신 StageBlockFromURL 병렬 복사로 전환하는 기본 기준(256 MiB)이다.
	DefaultURLCopyThreshold int64 = 256 * 1024 * 1024
)

func init() {
	ossfs.Register("azblob", func(ctx context.Context, cfg ossfs.DriverConfig) (ossfs.Store, error) {
		return New(ctx, cfg)
	})
}

// Options는 직접 생성자(NewWithServiceClient)에 전달할 세부 옵션이다.
type Options struct {
	Container        string
	AccountName      string
	PartSize         int64
	URLCopyThreshold int64
	SharedKey        *azblob.SharedKeyCredential
	TokenCred        azcore.TokenCredential
	SASToken         string
}

// New는 DriverConfig를 바탕으로 Azure Blob 서비스 클라이언트를 구성하고 Store를 생성한다.
// Connection String, SAS 토큰, SharedKey(static/env/keyring), DefaultAzureCredential(native)을 지원한다.
func New(_ context.Context, cfg ossfs.DriverConfig) (*Store, error) {
	if strings.TrimSpace(cfg.Bucket) == "" {
		return nil, fmt.Errorf("azblob: container name (bucket) is required")
	}

	authMode := strings.ToLower(strings.TrimSpace(cfg.Auth.Mode))
	accessKey := firstNonEmpty(cfg.Auth.AccessKey, cfg.AccessKey)
	secretKey := firstNonEmpty(cfg.Auth.SecretKey, cfg.SecretKey)
	sessionToken := firstNonEmpty(cfg.Auth.SessionToken, cfg.SessionToken)

	// 1. Connection String 감지 (SecretKey에 AccountName= 또는 BlobEndpoint= 포함)
	if isConnectionString(secretKey) {
		svcClient, err := service.NewClientFromConnectionString(secretKey, nil)
		if err != nil {
			return nil, fmt.Errorf("azblob: invalid connection string: %w", err)
		}
		kv := parseConnectionString(secretKey)
		var sharedKey *azblob.SharedKeyCredential
		if accName, accKey := kv["accountname"], kv["accountkey"]; accName != "" && accKey != "" {
			if cred, cErr := azblob.NewSharedKeyCredential(accName, accKey); cErr == nil {
				sharedKey = cred
			}
		}
		return NewWithServiceClient(svcClient, Options{
			Container:        cfg.Bucket,
			AccountName:      kv["accountname"],
			PartSize:         cfg.PartSize,
			URLCopyThreshold: DefaultURLCopyThreshold,
			SharedKey:        sharedKey,
		})
	}

	serviceURL, err := resolveServiceURL(cfg.Endpoint, accessKey)
	if err != nil {
		return nil, err
	}

	// 2. SAS 토큰 감지 (SessionToken 또는 SecretKey가 sv=/?sv= 형식)
	sasToken := ""
	if isSASToken(sessionToken) {
		sasToken = strings.TrimPrefix(strings.TrimSpace(sessionToken), "?")
	} else if isSASToken(secretKey) {
		sasToken = strings.TrimPrefix(strings.TrimSpace(secretKey), "?")
	}
	if sasToken != "" {
		fullURL, uErr := appendQuery(serviceURL, sasToken)
		if uErr != nil {
			return nil, fmt.Errorf("azblob: invalid service url with sas: %w", uErr)
		}
		svcClient, cErr := service.NewClientWithNoCredential(fullURL, nil)
		if cErr != nil {
			return nil, fmt.Errorf("azblob: failed to create sas client: %w", cErr)
		}
		return NewWithServiceClient(svcClient, Options{
			Container:        cfg.Bucket,
			AccountName:      accessKey,
			PartSize:         cfg.PartSize,
			URLCopyThreshold: DefaultURLCopyThreshold,
			SASToken:         sasToken,
		})
	}

	// 3. 인증 모드별 분기 (SharedKey vs DefaultAzureCredential)
	switch authMode {
	case "static", "env", "keyring":
		if accessKey == "" || secretKey == "" {
			return nil, fmt.Errorf("azblob: auth mode %q requires non-empty account name (access_key) and account key (secret_key)", authMode)
		}
		cred, cErr := azblob.NewSharedKeyCredential(accessKey, secretKey)
		if cErr != nil {
			return nil, fmt.Errorf("azblob: failed to create shared key credential: %w", cErr)
		}
		svcClient, sErr := service.NewClientWithSharedKeyCredential(serviceURL, cred, nil)
		if sErr != nil {
			return nil, fmt.Errorf("azblob: failed to create service client: %w", sErr)
		}
		return NewWithServiceClient(svcClient, Options{
			Container:        cfg.Bucket,
			AccountName:      accessKey,
			PartSize:         cfg.PartSize,
			URLCopyThreshold: DefaultURLCopyThreshold,
			SharedKey:        cred,
		})
	case "", "native", "default":
		if authMode == "" && accessKey != "" && secretKey != "" {
			cred, cErr := azblob.NewSharedKeyCredential(accessKey, secretKey)
			if cErr != nil {
				return nil, fmt.Errorf("azblob: failed to create shared key credential: %w", cErr)
			}
			svcClient, sErr := service.NewClientWithSharedKeyCredential(serviceURL, cred, nil)
			if sErr != nil {
				return nil, fmt.Errorf("azblob: failed to create service client: %w", sErr)
			}
			return NewWithServiceClient(svcClient, Options{
				Container:        cfg.Bucket,
				AccountName:      accessKey,
				PartSize:         cfg.PartSize,
				URLCopyThreshold: DefaultURLCopyThreshold,
				SharedKey:        cred,
			})
		}
		cred, cErr := azidentity.NewDefaultAzureCredential(nil)
		if cErr != nil {
			return nil, fmt.Errorf("azblob: failed to obtain DefaultAzureCredential: %w", cErr)
		}
		svcClient, sErr := service.NewClient(serviceURL, cred, nil)
		if sErr != nil {
			return nil, fmt.Errorf("azblob: failed to create service client: %w", sErr)
		}
		return NewWithServiceClient(svcClient, Options{
			Container:        cfg.Bucket,
			AccountName:      accessKey,
			PartSize:         cfg.PartSize,
			URLCopyThreshold: DefaultURLCopyThreshold,
			TokenCred:        cred,
		})
	default:
		return nil, fmt.Errorf("azblob: unsupported auth mode %q (valid: native, env, keyring, static)", authMode)
	}
}

// NewWithServiceClient는 이미 구성된 Azure Blob 서비스 클라이언트로 Store를 생성한다.
func NewWithServiceClient(svcClient *service.Client, opts Options) (*Store, error) {
	if svcClient == nil {
		return nil, fmt.Errorf("azblob: service client cannot be nil")
	}
	if strings.TrimSpace(opts.Container) == "" {
		return nil, fmt.Errorf("azblob: container name is required")
	}
	partSize := opts.PartSize
	if partSize <= 0 {
		partSize = ossfs.DefaultPartSize
	}
	urlCopyThreshold := opts.URLCopyThreshold
	if urlCopyThreshold <= 0 {
		urlCopyThreshold = DefaultURLCopyThreshold
	}

	rawURL := svcClient.URL()
	baseURL := strings.TrimRight(rawURL, "/")
	sasToken := strings.TrimPrefix(strings.TrimSpace(opts.SASToken), "?")
	if parsed, err := url.Parse(rawURL); err == nil {
		if sasToken == "" && parsed.RawQuery != "" {
			sasToken = parsed.RawQuery
		}
		parsed.RawQuery = ""
		parsed.Fragment = ""
		baseURL = strings.TrimRight(parsed.String(), "/")
	}

	return &Store{
		serviceClient:    svcClient,
		containerClient:  svcClient.NewContainerClient(opts.Container),
		serviceURL:       baseURL,
		container:        opts.Container,
		accountName:      opts.AccountName,
		partSize:         partSize,
		urlCopyThreshold: urlCopyThreshold,
		sharedKey:        opts.SharedKey,
		tokenCred:        opts.TokenCred,
		sasToken:         sasToken,
		uploads:          make(map[string]*pendingUpload),
	}, nil
}

func resolveServiceURL(endpoint, accountName string) (string, error) {
	ep := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if ep != "" {
		return ep, nil
	}
	acc := strings.TrimSpace(accountName)
	if acc == "" {
		return "", fmt.Errorf("azblob: endpoint or account name (access_key) is required")
	}
	return fmt.Sprintf("https://%s.blob.core.windows.net", acc), nil
}

func isConnectionString(s string) bool {
	return strings.Contains(s, "AccountName=") || strings.Contains(s, "BlobEndpoint=")
}

func isSASToken(s string) bool {
	trimmed := strings.TrimPrefix(strings.TrimSpace(s), "?")
	return strings.HasPrefix(trimmed, "sv=")
}

func parseConnectionString(connStr string) map[string]string {
	out := make(map[string]string)
	for _, part := range strings.Split(connStr, ";") {
		idx := strings.IndexByte(part, '=')
		if idx <= 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(part[:idx]))
		v := strings.TrimSpace(part[idx+1:])
		out[k] = v
	}
	return out
}

func appendQuery(baseURL, rawQuery string) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	u.RawQuery = strings.TrimPrefix(strings.TrimSpace(rawQuery), "?")
	return u.String(), nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

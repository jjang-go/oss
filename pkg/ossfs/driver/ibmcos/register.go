// Package ibmcos는 IBM Cloud Object Storage(COS)용 ossfs 드라이버다.
// 공식 github.com/IBM/ibm-cos-sdk-go-v2 기반으로 IBM IAM OAuth(API Key + Service Instance ID)와 HMAC 인증을 모두 지원한다.
package ibmcos

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/IBM/ibm-cos-sdk-go-v2/aws"
	ibmconfig "github.com/IBM/ibm-cos-sdk-go-v2/config"
	"github.com/IBM/ibm-cos-sdk-go-v2/credentials"
	"github.com/IBM/ibm-cos-sdk-go-v2/credentials/ibmiam"
	ibms3 "github.com/IBM/ibm-cos-sdk-go-v2/service/s3"

	"github.com/jjang-go/oss/pkg/ossfs"
)

const defaultIAMAuthEndpoint = "https://iam.cloud.ibm.com/identity/token"

func init() {
	ossfs.Register("ibmcos", func(ctx context.Context, cfg ossfs.DriverConfig) (ossfs.Store, error) {
		opts := Options{
			Bucket:            cfg.Bucket,
			Region:            cfg.Region,
			Endpoint:          cfg.Endpoint,
			Auth:              cfg.Auth,
			UsePathStyle:      cfg.UsePathStyle,
			PartSize:          cfg.PartSize,
			ServiceInstanceID: stringExtra(cfg.Extra, "serviceInstanceId"),
			AuthEndpoint:      stringExtra(cfg.Extra, "authEndpoint"),
		}
		if opts.Auth.AccessKey == "" {
			opts.Auth.AccessKey = cfg.AccessKey
		}
		if opts.Auth.SecretKey == "" {
			opts.Auth.SecretKey = cfg.SecretKey
		}
		if opts.Auth.SessionToken == "" {
			opts.Auth.SessionToken = cfg.SessionToken
		}
		return New(ctx, opts)
	})
}

// Options는 IBM Cloud Object Storage 드라이버 초기화 옵션이다.
type Options struct {
	Bucket            string
	Region            string
	Endpoint          string
	AuthEndpoint      string
	ServiceInstanceID string
	Auth              ossfs.AuthConfig
	UsePathStyle      bool
	PartSize          int64
	HTTPClient        aws.HTTPClient
}

// New는 IBM IAM OAuth 또는 HMAC 자격 증명을 구성해 Store를 생성한다.
func New(ctx context.Context, opts Options) (*Store, error) {
	if strings.TrimSpace(opts.Bucket) == "" {
		return nil, fmt.Errorf("ibmcos: bucket name is required")
	}

	region := strings.TrimSpace(opts.Region)
	if region == "" {
		region = "us-south"
	}
	endpoint := strings.TrimRight(strings.TrimSpace(opts.Endpoint), "/")
	if endpoint == "" {
		endpoint = fmt.Sprintf("https://s3.%s.cloud-object-storage.appdomain.cloud", region)
	}
	authEndpoint := strings.TrimSpace(opts.AuthEndpoint)
	if authEndpoint == "" {
		authEndpoint = defaultIAMAuthEndpoint
	}
	serviceInstanceID := strings.TrimSpace(opts.ServiceInstanceID)
	if serviceInstanceID == "" {
		serviceInstanceID = strings.TrimSpace(os.Getenv("IBM_COS_SERVICE_INSTANCE_ID"))
	}

	mode := strings.ToLower(strings.TrimSpace(opts.Auth.Mode))
	if mode == "" {
		mode = "native"
	}

	var (
		credsProvider aws.CredentialsProvider
		hasHMAC       bool
	)

	switch mode {
	case "native":
		if apiKey := firstEnv("IBMCLOUD_API_KEY", "IC_API_KEY", "IBM_API_KEY", "IBM_COS_API_KEY"); apiKey != "" {
			credsProvider = ibmiam.NewStaticCredentials(authEndpoint, apiKey, serviceInstanceID)
		} else if opts.Auth.AccessKey != "" && opts.Auth.SecretKey != "" {
			credsProvider = credentials.NewStaticCredentialsProvider(opts.Auth.AccessKey, opts.Auth.SecretKey, opts.Auth.SessionToken)
			hasHMAC = true
		} else {
			return nil, fmt.Errorf("ibmcos: native credentials not found (set IBMCLOUD_API_KEY or configure HMAC keys)")
		}
	case "env", "keyring", "static":
		if opts.Auth.AccessKey == "" && opts.Auth.SecretKey != "" {
			credsProvider = ibmiam.NewStaticCredentials(authEndpoint, opts.Auth.SecretKey, serviceInstanceID)
		} else if opts.Auth.AccessKey != "" && opts.Auth.SecretKey != "" {
			credsProvider = credentials.NewStaticCredentialsProvider(opts.Auth.AccessKey, opts.Auth.SecretKey, opts.Auth.SessionToken)
			hasHMAC = true
		} else {
			return nil, fmt.Errorf("ibmcos: auth_mode %q requires IBM IAM API key (secret_key) or HMAC key pair", mode)
		}
	default:
		return nil, fmt.Errorf("ibmcos: unsupported auth_mode %q", mode)
	}

	loadOpts := []func(*ibmconfig.LoadOptions) error{
		ibmconfig.WithRegion(region),
		ibmconfig.WithCredentialsProvider(credsProvider),
	}
	if opts.HTTPClient != nil {
		loadOpts = append(loadOpts, ibmconfig.WithHTTPClient(opts.HTTPClient))
	}

	awsCfg, err := ibmconfig.LoadDefaultConfig(ctx, loadOpts...)
	if err != nil {
		return nil, fmt.Errorf("ibmcos: failed to load config: %w", err)
	}

	client := ibms3.NewFromConfig(awsCfg, func(o *ibms3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = opts.UsePathStyle
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	})

	return NewWithClient(client, opts.Bucket, opts.PartSize, hasHMAC), nil
}

// NewWithClient는 이미 구성된 IBM COS S3 클라이언트로 Store를 생성한다.
func NewWithClient(client *ibms3.Client, bucket string, partSize int64, hasHMAC bool) *Store {
	if partSize <= 0 {
		partSize = ossfs.DefaultPartSize
	}
	var presign *ibms3.PresignClient
	if hasHMAC {
		presign = ibms3.NewPresignClient(client)
	}
	return &Store{
		client:   client,
		presign:  presign,
		bucket:   strings.TrimSpace(bucket),
		partSize: partSize,
		hasHMAC:  hasHMAC,
	}
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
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

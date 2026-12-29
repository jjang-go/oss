// Package s3는 AWS SDK for Go v2를 사용해 AWS S3와 S3 호환 스토리지(MinIO, Cloudflare R2, Garage, RustFS 등)를
// ossfs.Store 인터페이스로 연결하는 드라이버다.
package s3

import (
	"context"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/jjang-go/oss/pkg/ossfs"
)

func init() {
	// 표준 AWS S3 드라이버와 S3 호환 스토리지 드라이버를 모두 등록한다.
	ossfs.Register("s3", func(ctx context.Context, cfg ossfs.DriverConfig) (ossfs.Store, error) {
		return New(ctx, cfg, false)
	})
	ossfs.Register("s3-compat", func(ctx context.Context, cfg ossfs.DriverConfig) (ossfs.Store, error) {
		return New(ctx, cfg, true)
	})
}

// Options는 직접 생성자(NewWithClient)에 넘길 세부 옵션이다.
type Options struct {
	Bucket                 string
	PartSize               int64
	DisableDefaultChecksum bool
}

// New는 DriverConfig를 바탕으로 AWS SDK v2 S3 클라이언트를 구성하고 Store를 생성한다.
// isCompat이 true면 경로 스타일 주소 지정과 필수 시 체크섬 계산(501 NotImplemented 방지)을 기본으로 켠다.
func New(ctx context.Context, cfg ossfs.DriverConfig, isCompat bool) (*Store, error) {
	if cfg.Bucket == "" {
		return nil, fmt.Errorf("s3: bucket name is required")
	}

	region := cfg.Region
	if region == "" && isCompat {
		region = "us-east-1"
	}

	authMode := strings.ToLower(strings.TrimSpace(cfg.Auth.Mode))
	accessKey := cfg.Auth.AccessKey
	if accessKey == "" {
		accessKey = cfg.AccessKey
	}
	secretKey := cfg.Auth.SecretKey
	if secretKey == "" {
		secretKey = cfg.SecretKey
	}
	sessionToken := cfg.Auth.SessionToken
	if sessionToken == "" {
		sessionToken = cfg.SessionToken
	}

	loadOpts := make([]func(*awsconfig.LoadOptions) error, 0, 3)
	if region != "" {
		loadOpts = append(loadOpts, awsconfig.WithRegion(region))
	}
	if cfg.Auth.Profile != "" {
		loadOpts = append(loadOpts, awsconfig.WithSharedConfigProfile(cfg.Auth.Profile))
	}

	switch authMode {
	case "", "native", "default":
		// native/default 모드에서는 정적 키가 함께 넘어온 경우(하위 호환)에만 정적 프로바이더를 쓴다.
		if authMode == "" && (accessKey != "" || secretKey != "") {
			loadOpts = append(loadOpts, awsconfig.WithCredentialsProvider(
				credentials.NewStaticCredentialsProvider(accessKey, secretKey, sessionToken),
			))
		}
	case "static", "env", "keyring":
		if accessKey == "" || secretKey == "" {
			return nil, fmt.Errorf("s3: auth mode %q requires non-empty access key and secret key", authMode)
		}
		loadOpts = append(loadOpts, awsconfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(accessKey, secretKey, sessionToken),
		))
	default:
		return nil, fmt.Errorf("s3: unsupported auth mode %q (valid: native, env, keyring, static)", authMode)
	}

	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, loadOpts...)
	if err != nil {
		return nil, fmt.Errorf("s3: failed to load AWS config: %w", err)
	}

	usePathStyle := cfg.UsePathStyle
	disableChecksum := cfg.DisableDefaultChecksum
	if isCompat {
		// Extra["usePathStyle"]로 명시적 false를 주지 않는 한 S3 호환 기본값은 경로 스타일(true)로 둔다.
		if v, ok := cfg.Extra["usePathStyle"].(bool); ok {
			usePathStyle = v
		} else {
			usePathStyle = true
		}
		// MinIO·R2·Ceph 등 일부 S3 호환 스토리지는 aws-sdk-go-v2의 자동 CRC32 헤더를 거부하므로 비활성화한다.
		if v, ok := cfg.Extra["disableDefaultChecksum"].(bool); ok {
			disableChecksum = v
		} else {
			disableChecksum = true
		}
	}

	client := awss3.NewFromConfig(awsCfg, func(o *awss3.Options) {
		if cfg.Endpoint != "" {
			o.BaseEndpoint = aws.String(cfg.Endpoint)
		}
		o.UsePathStyle = usePathStyle
		if disableChecksum {
			o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
			o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
		}
	})

	return NewWithClient(client, Options{
		Bucket:                 cfg.Bucket,
		PartSize:               cfg.PartSize,
		DisableDefaultChecksum: disableChecksum,
	}), nil
}

// NewWithClient는 이미 구성된 AWS SDK v2 S3 클라이언트로 Store를 생성한다.
func NewWithClient(client *awss3.Client, opts Options) *Store {
	partSize := opts.PartSize
	if partSize <= 0 {
		partSize = ossfs.DefaultPartSize
	}
	if partSize < ossfs.MinPartSize {
		partSize = ossfs.MinPartSize
	}
	return &Store{
		client:                 client,
		presignClient:          awss3.NewPresignClient(client),
		bucket:                 opts.Bucket,
		partSize:               partSize,
		disableDefaultChecksum: opts.DisableDefaultChecksum,
	}
}

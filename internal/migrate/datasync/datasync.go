// Package datasync는 AWS DataSync를 internal/migrate.ManagedBatchProvider(Pull/Push 양방향)로 연결하는 어댑터다.
// 목적지 S3인 경우 DirectionPull을, 출발지 S3인 경우 DirectionPush를 제공하며 라우터가 항상 Pull을 우선 선택한다.
package datasync

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/jjang-go/oss/internal/migrate"
)

// LocationSpec는 AWS DataSync 출발지 또는 목적지 로케이션 생성 요청 명세다.
type LocationSpec struct {
	Driver      string
	Bucket      string
	Prefix      string
	Region      string
	EndpointURL string
}

// TaskSpec는 AWS DataSync 태스크 생성 요청 명세다.
type TaskSpec struct {
	SourceLocationARN string
	DestLocationARN   string
	IncludeGlobs      []string
	ExcludeGlobs      []string
	ManifestLocation  string
	ManifestKey       string
	Description       string
}

// Client는 AWS DataSync API 호출을 추상화하는 인터페이스다.
// 실제 AWS SDK v2 DataSync 클라이언트 또는 테스트용 모의 구현을 주입할 수 있다.
type Client interface {
	CreateLocation(ctx context.Context, spec LocationSpec) (locationARN string, err error)
	CreateTask(ctx context.Context, spec TaskSpec) (taskARN string, err error)
	StartTaskExecution(ctx context.Context, taskARN string) (executionARN string, err error)
	WaitTaskExecution(ctx context.Context, executionARN string) error
}

// ClientFactory는 요청 시점에 DataSync Client를 생성하는 팩토리 함수다.
type ClientFactory func(ctx context.Context) (Client, error)

// Config는 AWS DataSync 배치 어댑터 설정이다.
type Config struct {
	// Region은 DataSync 태스크를 실행할 AWS 리전이다.
	Region string
	// RoleARN은 S3 로케이션 접근에 사용할 IAM 역할 ARN이다.
	RoleARN string
	// ClientFactory는 AWS DataSync 클라이언트를 생성한다.
	// 테스트에서는 모의 클라이언트를 주입하며, 운영 모드(nil)에서는 로컬 루프백 엔드포인트를 차단한다.
	ClientFactory ClientFactory
}

// Provider는 migrate.ManagedBatchProvider를 구현하는 AWS DataSync 어댑터다.
type Provider struct {
	cfg       Config
	direction migrate.TransferDirection
}

// NewPullProvider는 S3를 목적지로 하는 DataSync Pull(1순위) 프로바이더를 생성한다.
func NewPullProvider(cfg Config) *Provider {
	return &Provider{cfg: cfg, direction: migrate.DirectionPull}
}

// NewPushProvider는 S3를 출발지로 하는 DataSync Push(2순위) 프로바이더를 생성한다.
func NewPushProvider(cfg Config) *Provider {
	return &Provider{cfg: cfg, direction: migrate.DirectionPush}
}

// RegisterAll은 Pull과 Push 프로바이더를 모두 migrate 레지스트리에 등록한다.
func RegisterAll(cfg Config) {
	migrate.RegisterManagedBatchProvider(NewPullProvider(cfg))
	migrate.RegisterManagedBatchProvider(NewPushProvider(cfg))
}

// Name은 방향별 고유 프로바이더 이름을 반환한다.
func (p *Provider) Name() string {
	if p.direction == migrate.DirectionPush {
		return "aws-datasync-push"
	}
	return "aws-datasync-pull"
}

// Capabilities는 AWS DataSync의 방향과 부분 이전 능력을 반환한다.
func (p *Provider) Capabilities() migrate.ManagedCapabilities {
	loc := "dst"
	if p.direction == migrate.DirectionPush {
		loc = "src"
	}
	return migrate.ManagedCapabilities{
		Direction:        p.direction,
		SupportsPrefix:   true,
		SupportsGlob:     true,
		SupportsManifest: true,
		ManifestLocation: loc,
	}
}

// CanHandle은 방향(Pull/Push)과 지원 CSP 조합에 따라 처리 가능 여부를 반환한다.
func (p *Provider) CanHandle(src, dst migrate.Endpoint) bool {
	if p.direction == migrate.DirectionPull {
		if dst.Driver != "s3" {
			return false
		}
		switch src.Driver {
		case "s3", "s3-compat", "azblob", "gcs":
		default:
			return false
		}
	} else {
		if src.Driver != "s3" {
			return false
		}
		switch dst.Driver {
		case "s3-compat", "azblob", "gcs":
		default:
			return false
		}
	}

	if p.cfg.ClientFactory == nil && (isLocalEndpoint(src.EndpointURL) || isLocalEndpoint(dst.EndpointURL)) {
		return false
	}
	if strings.TrimSpace(p.cfg.Region) == "" && strings.TrimSpace(src.Region) == "" && strings.TrimSpace(dst.Region) == "" {
		return false
	}
	return true
}

// RunBatch는 출발지/목적지 로케이션과 태스크를 생성하고 실행 완료까지 대기한다.
func (p *Provider) RunBatch(ctx context.Context, req migrate.ManagedBatchRequest, _ migrate.Options) error {
	if p.cfg.ClientFactory == nil {
		return fmt.Errorf("datasync: client factory is not configured")
	}
	client, err := p.cfg.ClientFactory(ctx)
	if err != nil {
		return fmt.Errorf("datasync: failed to create client: %w", err)
	}

	srcARN, err := client.CreateLocation(ctx, LocationSpec{
		Driver:      req.Src.Driver,
		Bucket:      req.Src.Bucket,
		Prefix:      req.SrcPrefix,
		Region:      req.Src.Region,
		EndpointURL: req.Src.EndpointURL,
	})
	if err != nil {
		return fmt.Errorf("datasync: failed to create source location: %w", err)
	}

	dstARN, err := client.CreateLocation(ctx, LocationSpec{
		Driver:      req.Dst.Driver,
		Bucket:      req.Dst.Bucket,
		Prefix:      req.DstPrefix,
		Region:      req.Dst.Region,
		EndpointURL: req.Dst.EndpointURL,
	})
	if err != nil {
		return fmt.Errorf("datasync: failed to create destination location: %w", err)
	}

	taskARN, err := client.CreateTask(ctx, TaskSpec{
		SourceLocationARN: srcARN,
		DestLocationARN:   dstARN,
		IncludeGlobs:      req.Filter.Include,
		ExcludeGlobs:      req.Filter.Exclude,
		ManifestLocation:  req.ManifestLocation,
		ManifestKey:       req.ManifestKey,
		Description:       fmt.Sprintf("oss migrate %s -> %s", req.Src.Name, req.Dst.Name),
	})
	if err != nil {
		return fmt.Errorf("datasync: failed to create task: %w", err)
	}

	execARN, err := client.StartTaskExecution(ctx, taskARN)
	if err != nil {
		return fmt.Errorf("datasync: failed to start task execution %q: %w", taskARN, err)
	}

	if err := client.WaitTaskExecution(ctx, execARN); err != nil {
		return fmt.Errorf("datasync: task execution %q failed: %w", execARN, err)
	}
	return nil
}

func isLocalEndpoint(endpointURL string) bool {
	ep := strings.TrimSpace(endpointURL)
	if ep == "" {
		return false
	}
	u, err := url.Parse(ep)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

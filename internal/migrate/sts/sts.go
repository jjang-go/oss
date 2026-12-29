// Package sts는 Google Cloud Storage Transfer Service(STS)를
// internal/migrate.ManagedBatchProvider(목적지 GCS Pull 전용)로 연결하는 어댑터다.
package sts

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"

	storagetransfer "cloud.google.com/go/storagetransfer/apiv1"
	"cloud.google.com/go/storagetransfer/apiv1/storagetransferpb"
	"google.golang.org/api/option"

	"github.com/jjang-go/oss/internal/migrate"
)

// ClientFactory는 테스트에서 모의 STS gRPC 엔드포인트용 클라이언트를 주입하기 위한 팩토리 함수다.
type ClientFactory func(ctx context.Context) (*storagetransfer.Client, error)

// Config는 STS 배치 Pull 어댑터 설정이다.
type Config struct {
	// ProjectID는 STS 작업이 생성될 GCP 프로젝트 ID다. 비어 있으면 OSS_GCP_PROJECT/GOOGLE_CLOUD_PROJECT/GCLOUD_PROJECT를 확인한다.
	ProjectID string
	// AzureStorageAccount는 Azure Blob 소스 이전 시 사용할 기본 스토리지 계정 이름이다.
	AzureStorageAccount string
	// ClientOptions는 운영 모드에서 storagetransfer.NewClient에 전달할 추가 옵션이다.
	ClientOptions []option.ClientOption
	// ClientFactory가 지정되면 테스트/커스텀 클라이언트를 생성하며 로컬 루프백 제한을 우회한다.
	ClientFactory ClientFactory
}

// Provider는 migrate.ManagedBatchProvider를 구현하는 GCP STS Pull 전용 어댑터다.
type Provider struct {
	cfg Config
}

// NewProvider는 GCP Storage Transfer Service Pull 배치 프로바이더를 생성한다.
func NewProvider(cfg Config) *Provider {
	return &Provider{cfg: cfg}
}

func (p *Provider) Name() string { return "gcp-sts" }

func (p *Provider) Capabilities() migrate.ManagedCapabilities {
	return migrate.ManagedCapabilities{
		Direction:      migrate.DirectionPull,
		SupportsPrefix: true,
		// STS 매니페스트 CSV는 와일드카드를 허용하지 않으므로 Glob/Keys 요청은 엔진이 정확한 CSV로 변환해 전달한다.
		SupportsGlob:     false,
		SupportsManifest: true,
		ManifestLocation: "dst",
	}
}

func (p *Provider) projectID() string {
	if id := strings.TrimSpace(p.cfg.ProjectID); id != "" {
		return id
	}
	for _, env := range []string{"OSS_GCP_PROJECT", "GOOGLE_CLOUD_PROJECT", "GCLOUD_PROJECT"} {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			return v
		}
	}
	return ""
}

// CanHandle은 목적지가 GCS이고 출발지가 지원 CSP(s3, s3-compat, azblob, gcs)일 때만 true를 반환한다.
// GCS를 출발지로 하는 Push(Export)는 STS가 지원하지 않으므로 항상 false를 반환한다.
func (p *Provider) CanHandle(src, dst migrate.Endpoint) bool {
	if dst.Driver != "gcs" {
		return false
	}
	switch src.Driver {
	case "s3", "s3-compat", "azblob", "gcs":
	default:
		return false
	}
	if p.projectID() == "" {
		return false
	}
	// 실제 운영 모드에서는 로컬 에뮬레이터(fake-gcs-server, MinIO, Azurite)가 실 STS API로 전달되지 않도록 차단한다.
	if p.cfg.ClientFactory == nil && (isLocalEndpoint(src.EndpointURL) || isLocalEndpoint(dst.EndpointURL)) {
		return false
	}
	return true
}

// RunBatch는 STS TransferJob을 생성·실행하고 LRO 완료까지 대기한다.
func (p *Provider) RunBatch(ctx context.Context, req migrate.ManagedBatchRequest, _ migrate.Options) error {
	projectID := p.projectID()
	if projectID == "" {
		return fmt.Errorf("sts: GCP project ID is required")
	}

	var (
		client *storagetransfer.Client
		err    error
	)
	if p.cfg.ClientFactory != nil {
		client, err = p.cfg.ClientFactory(ctx)
	} else {
		client, err = storagetransfer.NewClient(ctx, p.cfg.ClientOptions...)
	}
	if err != nil {
		return fmt.Errorf("sts: failed to create Storage Transfer client: %w", err)
	}
	defer client.Close()

	spec, err := p.buildTransferSpec(req)
	if err != nil {
		return err
	}

	job, err := client.CreateTransferJob(ctx, &storagetransferpb.CreateTransferJobRequest{
		TransferJob: &storagetransferpb.TransferJob{
			ProjectId:    projectID,
			Description:  fmt.Sprintf("oss migrate %s -> %s", req.Src.Name, req.Dst.Name),
			Status:       storagetransferpb.TransferJob_ENABLED,
			TransferSpec: spec,
		},
	})
	if err != nil {
		return fmt.Errorf("sts: failed to create transfer job: %w", err)
	}

	op, err := client.RunTransferJob(ctx, &storagetransferpb.RunTransferJobRequest{
		JobName:   job.GetName(),
		ProjectId: projectID,
	})
	if err != nil {
		return fmt.Errorf("sts: failed to run transfer job %q: %w", job.GetName(), err)
	}

	if err := op.Wait(ctx); err != nil {
		return fmt.Errorf("sts: transfer job %q failed: %w", job.GetName(), err)
	}
	return nil
}

func (p *Provider) buildTransferSpec(req migrate.ManagedBatchRequest) (*storagetransferpb.TransferSpec, error) {
	spec := &storagetransferpb.TransferSpec{
		DataSink: &storagetransferpb.TransferSpec_GcsDataSink{
			GcsDataSink: &storagetransferpb.GcsData{
				BucketName: req.Dst.Bucket,
				Path:       normalizeSTSPath(req.DstPrefix),
			},
		},
	}

	srcPath := normalizeSTSPath(req.SrcPrefix)
	switch req.Src.Driver {
	case "s3":
		spec.DataSource = &storagetransferpb.TransferSpec_AwsS3DataSource{
			AwsS3DataSource: &storagetransferpb.AwsS3Data{
				BucketName: req.Src.Bucket,
				Path:       srcPath,
			},
		}
	case "s3-compat":
		spec.DataSource = &storagetransferpb.TransferSpec_AwsS3CompatibleDataSource{
			AwsS3CompatibleDataSource: &storagetransferpb.AwsS3CompatibleData{
				BucketName: req.Src.Bucket,
				Path:       srcPath,
				Endpoint:   strings.TrimRight(req.Src.EndpointURL, "/"),
				Region:     req.Src.Region,
			},
		}
	case "azblob":
		account := strings.TrimSpace(p.cfg.AzureStorageAccount)
		if account == "" {
			account = extractAzureAccount(req.Src.EndpointURL)
		}
		spec.DataSource = &storagetransferpb.TransferSpec_AzureBlobStorageDataSource{
			AzureBlobStorageDataSource: &storagetransferpb.AzureBlobStorageData{
				StorageAccount: account,
				Container:      req.Src.Bucket,
				Path:           srcPath,
			},
		}
	case "gcs":
		spec.DataSource = &storagetransferpb.TransferSpec_GcsDataSource{
			GcsDataSource: &storagetransferpb.GcsData{
				BucketName: req.Src.Bucket,
				Path:       srcPath,
			},
		}
	default:
		return nil, fmt.Errorf("sts: unsupported source driver %q", req.Src.Driver)
	}

	if req.ManifestKey != "" {
		spec.TransferManifest = &storagetransferpb.TransferManifest{
			Location: fmt.Sprintf("gs://%s/%s", req.Dst.Bucket, strings.TrimPrefix(req.ManifestKey, "/")),
		}
	}
	return spec, nil
}

func normalizeSTSPath(p string) string {
	trimmed := strings.Trim(strings.TrimSpace(p), "/")
	if trimmed == "" {
		return ""
	}
	return trimmed + "/"
}

func extractAzureAccount(endpointURL string) string {
	u, err := url.Parse(strings.TrimSpace(endpointURL))
	if err != nil {
		return ""
	}
	host := u.Hostname()
	if idx := strings.Index(host, ".blob."); idx > 0 {
		return host[:idx]
	}
	return ""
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

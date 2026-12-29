// Package r2slurper는 Cloudflare R2 Super Slurper를 internal/migrate.ManagedBatchProvider(목적지 R2 Pull 전용)로 연결하는 어댑터다.
package r2slurper

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jjang-go/oss/internal/migrate"
)

const defaultAPIBaseURL = "https://api.cloudflare.com/client/v4"

// Config는 Cloudflare R2 Super Slurper 어댑터 설정이다.
type Config struct {
	// AccountID는 Cloudflare 계정 ID다.
	AccountID string
	// APIToken은 R2 Migration 권한이 부여된 Cloudflare API 토큰이다.
	APIToken string
	// TargetProfile이 지정되면 엔드포인트 호스트가 커스텀 도메인이어도 해당 프로파일을 R2로 인식한다.
	TargetProfile string
	// APIBaseURL은 테스트에서 httptest 서버 주소로 덮어쓸 수 있다.
	APIBaseURL string
	// HTTPClient가 비어 있으면 기본 타임아웃 클라이언트를 사용한다.
	HTTPClient *http.Client
	// PollInterval은 작업 상태 조회 주기다. 기본값은 2초다.
	PollInterval time.Duration
}

// Provider는 migrate.ManagedBatchProvider를 구현하는 Cloudflare R2 Super Slurper Pull 전용 어댑터다.
type Provider struct {
	cfg Config
}

// NewProvider는 Cloudflare R2 Super Slurper Pull 배치 프로바이더를 생성한다.
func NewProvider(cfg Config) *Provider {
	return &Provider{cfg: cfg}
}

func (p *Provider) Name() string { return "cloudflare-r2-slurper" }

func (p *Provider) Capabilities() migrate.ManagedCapabilities {
	return migrate.ManagedCapabilities{
		Direction:        migrate.DirectionPull,
		SupportsPrefix:   true,
		SupportsGlob:     false,
		SupportsManifest: false,
		ManifestLocation: "dst",
	}
}

// CanHandle은 목적지가 Cloudflare R2이고 출발지가 s3, s3-compat, gcs일 때 true를 반환한다.
func (p *Provider) CanHandle(src, dst migrate.Endpoint) bool {
	if strings.TrimSpace(p.cfg.AccountID) == "" || strings.TrimSpace(p.cfg.APIToken) == "" {
		return false
	}
	if dst.Driver != "s3-compat" {
		return false
	}
	isR2Target := isR2Endpoint(dst.EndpointURL) || (p.cfg.TargetProfile != "" && dst.Name == p.cfg.TargetProfile)
	if !isR2Target {
		return false
	}
	switch src.Driver {
	case "s3", "s3-compat", "gcs":
	default:
		return false
	}
	if p.cfg.APIBaseURL == "" && (isLocalEndpoint(src.EndpointURL) || isLocalEndpoint(dst.EndpointURL)) {
		return false
	}
	return true
}

type createJobPayload struct {
	Source struct {
		Vendor   string `json:"vendor"`
		Bucket   string `json:"bucket"`
		Prefix   string `json:"prefix,omitempty"`
		Region   string `json:"region,omitempty"`
		Endpoint string `json:"endpoint,omitempty"`
	} `json:"source"`
	Destination struct {
		Bucket string `json:"bucket"`
		Prefix string `json:"prefix,omitempty"`
	} `json:"destination"`
}

type jobEnvelope struct {
	Success bool `json:"success"`
	Errors  []struct {
		Message string `json:"message"`
	} `json:"errors"`
	Result struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Error  string `json:"error,omitempty"`
	} `json:"result"`
}

// RunBatch는 R2 Migration(Super Slurper) 작업을 생성하고 완료 상태까지 폴링한다.
func (p *Provider) RunBatch(ctx context.Context, req migrate.ManagedBatchRequest, _ migrate.Options) error {
	baseURL := strings.TrimRight(strings.TrimSpace(p.cfg.APIBaseURL), "/")
	if baseURL == "" {
		baseURL = defaultAPIBaseURL
	}
	client := p.cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	pollInterval := p.cfg.PollInterval
	if pollInterval <= 0 {
		pollInterval = 2 * time.Second
	}

	var payload createJobPayload
	payload.Source.Vendor = mapVendor(req.Src.Driver)
	payload.Source.Bucket = req.Src.Bucket
	payload.Source.Prefix = req.SrcPrefix
	payload.Source.Region = req.Src.Region
	payload.Source.Endpoint = req.Src.EndpointURL
	payload.Destination.Bucket = req.Dst.Bucket
	payload.Destination.Prefix = req.DstPrefix

	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("r2slurper: failed to encode job payload: %w", err)
	}

	jobsURL := fmt.Sprintf("%s/accounts/%s/r2/migration/jobs", baseURL, url.PathEscape(p.cfg.AccountID))
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, jobsURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Authorization", "Bearer "+p.cfg.APIToken)
	httpReq.Header.Set("Content-Type", "application/json")

	env, err := doJSON(client, httpReq)
	if err != nil {
		return fmt.Errorf("r2slurper: create job failed: %w", err)
	}
	if env.Result.ID == "" {
		return fmt.Errorf("r2slurper: create job response missing job id")
	}

	jobURL := fmt.Sprintf("%s/%s", jobsURL, url.PathEscape(env.Result.ID))
	for {
		status := strings.ToLower(env.Result.Status)
		switch status {
		case "completed", "success", "succeeded":
			return nil
		case "failed", "error", "aborted", "cancelled":
			msg := env.Result.Error
			if msg == "" {
				msg = status
			}
			return fmt.Errorf("r2slurper: migration job %q failed: %s", env.Result.ID, msg)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}

		pollReq, err := http.NewRequestWithContext(ctx, http.MethodGet, jobURL, nil)
		if err != nil {
			return err
		}
		pollReq.Header.Set("Authorization", "Bearer "+p.cfg.APIToken)
		env, err = doJSON(client, pollReq)
		if err != nil {
			return fmt.Errorf("r2slurper: poll job %q failed: %w", env.Result.ID, err)
		}
	}
}

func doJSON(client *http.Client, req *http.Request) (jobEnvelope, error) {
	res, err := client.Do(req)
	if err != nil {
		return jobEnvelope{}, err
	}
	defer res.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return jobEnvelope{}, err
	}
	var env jobEnvelope
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &env); err != nil {
			return jobEnvelope{}, fmt.Errorf("status %d: invalid JSON response", res.StatusCode)
		}
	}
	if res.StatusCode >= 400 || (!env.Success && len(env.Errors) > 0) {
		msg := http.StatusText(res.StatusCode)
		if len(env.Errors) > 0 && env.Errors[0].Message != "" {
			msg = env.Errors[0].Message
		}
		return jobEnvelope{}, fmt.Errorf("status %d: %s", res.StatusCode, msg)
	}
	return env, nil
}

func mapVendor(driver string) string {
	switch driver {
	case "s3":
		return "s3"
	case "gcs":
		return "gcs"
	default:
		return "s3_compatible"
	}
}

func isR2Endpoint(endpointURL string) bool {
	u, err := url.Parse(strings.TrimSpace(endpointURL))
	if err != nil {
		return false
	}
	return strings.HasSuffix(strings.ToLower(u.Hostname()), ".r2.cloudflarestorage.com")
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

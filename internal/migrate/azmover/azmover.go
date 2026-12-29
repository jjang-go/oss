// Package azmover는 Azure Storage Mover를 internal/migrate.ManagedBatchProvider(목적지 Azure Blob Pull 전용)로 연결하는 어댑터다.
package azmover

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

const defaultAPIBaseURL = "https://management.azure.com"
const defaultAPIVersion = "2024-07-01"

// TokenProvider는 Azure Resource Manager 호출에 사용할 Bearer 액세스 토큰을 반환한다.
type TokenProvider func(ctx context.Context) (string, error)

// Config는 Azure Storage Mover 배치 Pull 어댑터 설정이다.
type Config struct {
	SubscriptionID   string
	ResourceGroup    string
	StorageMoverName string
	ProjectName      string
	SourceEndpoint   string
	TargetEndpoint   string
	// TokenProvider는 ARM Bearer 토큰을 공급한다.
	TokenProvider TokenProvider
	// APIBaseURL은 테스트에서 httptest 서버 주소로 덮어쓸 수 있다.
	APIBaseURL string
	// HTTPClient가 비어 있으면 기본 타임아웃 클라이언트를 사용한다.
	HTTPClient *http.Client
	// PollInterval은 jobRun 상태 폴링 주기다. 기본값은 2초다.
	PollInterval time.Duration
}

// Provider는 migrate.ManagedBatchProvider를 구현하는 Azure Storage Mover Pull 전용 어댑터다.
type Provider struct {
	cfg Config
}

// NewProvider는 Azure Storage Mover Pull 배치 프로바이더를 생성한다.
func NewProvider(cfg Config) *Provider {
	return &Provider{cfg: cfg}
}

func (p *Provider) Name() string { return "azure-storage-mover" }

func (p *Provider) Capabilities() migrate.ManagedCapabilities {
	return migrate.ManagedCapabilities{
		Direction:        migrate.DirectionPull,
		SupportsPrefix:   true,
		SupportsGlob:     false,
		SupportsManifest: true,
		ManifestLocation: "dst",
	}
}

// CanHandle은 목적지가 Azure Blob이고 출발지가 지원 CSP(s3, s3-compat, gcs, azblob)일 때 true를 반환한다.
func (p *Provider) CanHandle(src, dst migrate.Endpoint) bool {
	if dst.Driver != "azblob" {
		return false
	}
	switch src.Driver {
	case "s3", "s3-compat", "gcs", "azblob":
	default:
		return false
	}
	if strings.TrimSpace(p.cfg.SubscriptionID) == "" ||
		strings.TrimSpace(p.cfg.ResourceGroup) == "" ||
		strings.TrimSpace(p.cfg.StorageMoverName) == "" ||
		strings.TrimSpace(p.cfg.ProjectName) == "" {
		return false
	}
	if p.cfg.APIBaseURL == "" && (isLocalEndpoint(src.EndpointURL) || isLocalEndpoint(dst.EndpointURL)) {
		return false
	}
	return true
}

// RunBatch는 Storage Mover JobDefinition 생성 → startJob → jobRuns 완료 폴링 순서로 실행한다.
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

	token := ""
	if p.cfg.TokenProvider != nil {
		var err error
		token, err = p.cfg.TokenProvider(ctx)
		if err != nil {
			return fmt.Errorf("azmover: failed to obtain ARM token: %w", err)
		}
	}

	jobName := fmt.Sprintf("oss-%d", time.Now().UTC().UnixNano())
	jobBase := fmt.Sprintf(
		"%s/subscriptions/%s/resourceGroups/%s/providers/Microsoft.StorageMover/storageMovers/%s/projects/%s/jobDefinitions/%s",
		baseURL,
		url.PathEscape(p.cfg.SubscriptionID),
		url.PathEscape(p.cfg.ResourceGroup),
		url.PathEscape(p.cfg.StorageMoverName),
		url.PathEscape(p.cfg.ProjectName),
		url.PathEscape(jobName),
	)

	defBody := map[string]any{
		"properties": map[string]any{
			"description":     fmt.Sprintf("oss migrate %s -> %s", req.Src.Name, req.Dst.Name),
			"copyMode":        "Additive",
			"sourceName":      p.cfg.SourceEndpoint,
			"sourceSubpath":   req.SrcPrefix,
			"targetName":      p.cfg.TargetEndpoint,
			"targetSubpath":   req.DstPrefix,
			"manifestKey":     req.ManifestKey,
			"manifestStorage": req.ManifestLocation,
		},
	}
	if _, err := doJSON(ctx, client, http.MethodPut, jobBase+"?api-version="+defaultAPIVersion, token, defBody); err != nil {
		return fmt.Errorf("azmover: failed to create job definition: %w", err)
	}

	startRes, err := doJSON(ctx, client, http.MethodPost, jobBase+"/startJob?api-version="+defaultAPIVersion, token, map[string]any{})
	if err != nil {
		return fmt.Errorf("azmover: failed to start job %q: %w", jobName, err)
	}
	runID, _ := startRes["jobRunResourceId"].(string)
	runName := extractLastSegment(runID)
	if runName == "" {
		runName = "latest"
	}

	runURL := fmt.Sprintf("%s/jobRuns/%s?api-version=%s", jobBase, url.PathEscape(runName), defaultAPIVersion)
	for {
		statusRes, err := doJSON(ctx, client, http.MethodGet, runURL, token, nil)
		if err != nil {
			return fmt.Errorf("azmover: failed to poll job run %q: %w", runName, err)
		}
		props, _ := statusRes["properties"].(map[string]any)
		status, _ := props["status"].(string)
		switch strings.ToLower(status) {
		case "succeeded":
			return nil
		case "failed", "canceled", "cancelled":
			return fmt.Errorf("azmover: job run %q ended with status %s", runName, status)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

func doJSON(ctx context.Context, client *http.Client, method, rawURL, token string, payload any) (map[string]any, error) {
	var bodyReader io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, bodyReader)
	if err != nil {
		return nil, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= 400 {
		return nil, fmt.Errorf("status %d: %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	out := make(map[string]any)
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func extractLastSegment(p string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(p), "/")
	if idx := strings.LastIndex(trimmed, "/"); idx >= 0 {
		return trimmed[idx+1:]
	}
	return trimmed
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

package azmover_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jjang-go/oss/internal/migrate"
	"github.com/jjang-go/oss/internal/migrate/azmover"
)

func TestAzMoverCanHandleAndRunBatch(t *testing.T) {
	var created atomic.Bool
	var started atomic.Bool
	var polls atomic.Int32
	var failMode atomic.Bool
	var gotManifest string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer arm-token", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/jobDefinitions/"):
			var body struct {
				Properties struct {
					ManifestKey string `json:"manifestKey"`
				} `json:"properties"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotManifest = body.Properties.ManifestKey
			created.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "job-def"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/startJob"):
			started.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jobRunResourceId": "/subscriptions/sub/jobRuns/run-1",
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobRuns/run-1"):
			n := polls.Add(1)
			st := "Running"
			if failMode.Load() {
				st = "Failed"
			} else if n >= 2 {
				st = "Succeeded"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"properties": map[string]any{"status": st},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	provider := azmover.NewProvider(azmover.Config{
		SubscriptionID:   "sub-1",
		ResourceGroup:    "rg-1",
		StorageMoverName: "sm-1",
		ProjectName:      "proj-1",
		SourceEndpoint:   "ep-src",
		TargetEndpoint:   "ep-dst",
		TokenProvider:    func(context.Context) (string, error) { return "arm-token", nil },
		APIBaseURL:       srv.URL,
		HTTPClient:       srv.Client(),
		PollInterval:     5 * time.Millisecond,
	})

	s3EP := migrate.Endpoint{Name: "aws", Driver: "s3", Bucket: "src-b"}
	azEP := migrate.Endpoint{Name: "az", Driver: "azblob", Bucket: "dst-c"}

	assert.Equal(t, migrate.DirectionPull, provider.Capabilities().Direction)
	assert.True(t, provider.CanHandle(s3EP, azEP))
	assert.False(t, provider.CanHandle(azEP, s3EP))

	req := migrate.ManagedBatchRequest{
		Src:              s3EP,
		Dst:              azEP,
		SrcPrefix:        "data/",
		DstPrefix:        "in/",
		ManifestKey:      ".oss-tmp/manifests/mig-az.csv",
		ManifestLocation: "dst",
	}

	require.NoError(t, provider.RunBatch(context.Background(), req, migrate.Options{}))
	assert.True(t, created.Load())
	assert.True(t, started.Load())
	assert.Equal(t, ".oss-tmp/manifests/mig-az.csv", gotManifest)

	failMode.Store(true)
	err := provider.RunBatch(context.Background(), req, migrate.Options{})
	require.ErrorContains(t, err, "Failed")
}

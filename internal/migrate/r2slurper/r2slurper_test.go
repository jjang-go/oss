package r2slurper_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jjang-go/oss/internal/migrate"
	"github.com/jjang-go/oss/internal/migrate/r2slurper"
)

func TestR2SlurperCanHandleAndRunBatch(t *testing.T) {
	var polls atomic.Int32
	var gotAuth string
	var failMode atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/accounts/acct-1/r2/migration/jobs":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"result":  map[string]any{"id": "job-99", "status": "running"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/accounts/acct-1/r2/migration/jobs/job-99":
			n := polls.Add(1)
			status := "running"
			errMsg := ""
			if failMode.Load() {
				status = "failed"
				errMsg = "source access denied"
			} else if n >= 2 {
				status = "completed"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"result":  map[string]any{"id": "job-99", "status": status, "error": errMsg},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	provider := r2slurper.NewProvider(r2slurper.Config{
		AccountID:    "acct-1",
		APIToken:     "cf-test-token",
		APIBaseURL:   srv.URL,
		HTTPClient:   srv.Client(),
		PollInterval: 5 * time.Millisecond,
	})

	s3EP := migrate.Endpoint{Name: "aws", Driver: "s3", Bucket: "src-b", Region: "us-east-1"}
	r2EP := migrate.Endpoint{Name: "r2", Driver: "s3-compat", Bucket: "dst-b", EndpointURL: "https://acct-1.r2.cloudflarestorage.com"}
	minioEP := migrate.Endpoint{Name: "minio", Driver: "s3-compat", Bucket: "m-b", EndpointURL: "https://minio.example.com"}

	assert.Equal(t, migrate.DirectionPull, provider.Capabilities().Direction)
	assert.True(t, provider.CanHandle(s3EP, r2EP))
	assert.False(t, provider.CanHandle(s3EP, minioEP))
	assert.False(t, provider.CanHandle(r2EP, s3EP))

	req := migrate.ManagedBatchRequest{
		Src:       s3EP,
		Dst:       r2EP,
		SrcPrefix: "media/",
		DstPrefix: "copy/",
	}

	require.NoError(t, provider.RunBatch(context.Background(), req, migrate.Options{}))
	assert.Equal(t, "Bearer cf-test-token", gotAuth)
	assert.GreaterOrEqual(t, polls.Load(), int32(2))

	failMode.Store(true)
	err := provider.RunBatch(context.Background(), req, migrate.Options{})
	require.ErrorContains(t, err, "source access denied")
}

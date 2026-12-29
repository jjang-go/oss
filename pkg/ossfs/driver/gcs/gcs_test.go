package gcs

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jjang-go/oss/pkg/ossfs"
)

func generateTestServiceAccountJSON(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	payload := map[string]string{
		"type":         "service_account",
		"project_id":   "test-project",
		"client_email": "oss-test@test-project.iam.gserviceaccount.com",
		"private_key":  string(pemBytes),
		"token_uri":    "https://oauth2.googleapis.com/token",
	}
	b, err := json.Marshal(payload)
	require.NoError(t, err)
	return string(b)
}

func TestGCSEndpointNormalization(t *testing.T) {
	assert.Equal(t, "", normalizeEndpoint(""))
	assert.Equal(t, "http://127.0.0.1:19300/storage/v1/", normalizeEndpoint("http://127.0.0.1:19300"))
	assert.Equal(t, "http://127.0.0.1:19300/storage/v1/", normalizeEndpoint("http://127.0.0.1:19300/"))
	assert.Equal(t, "http://127.0.0.1:19300/storage/v1/", normalizeEndpoint("http://127.0.0.1:19300/storage/v1"))
	assert.Equal(t, "http://127.0.0.1:19300/storage/v1/", normalizeEndpoint("http://127.0.0.1:19300/storage/v1/"))
}

func TestGCSAuthModesAndV4SignedURL(t *testing.T) {
	ctx := context.Background()

	// 빈 버킷 거부
	_, err := ossfs.Open(ctx, ossfs.DriverConfig{
		Driver:   "gcs",
		Endpoint: "http://127.0.0.1:19300",
	})
	require.Error(t, err)

	// static / env / keyring 모드 자격 증명 누락 거부
	for _, mode := range []string{"static", "env", "keyring"} {
		_, err = ossfs.Open(ctx, ossfs.DriverConfig{
			Driver: "gcs",
			Bucket: "my-gcs-bucket",
			Auth:   ossfs.AuthConfig{Mode: mode},
		})
		require.Error(t, err, "mode %s must require credentials", mode)
	}

	// 알 수 없는 인증 모드 거부
	_, err = ossfs.Open(ctx, ossfs.DriverConfig{
		Driver: "gcs",
		Bucket: "my-gcs-bucket",
		Auth:   ossfs.AuthConfig{Mode: "invalid-mode"},
	})
	require.Error(t, err)

	// 로컬 HTTP 에뮬레이터 native 모드 (WithoutAuthentication 자동 적용)
	localStore, err := ossfs.Open(ctx, ossfs.DriverConfig{
		Driver:   "gcs",
		Bucket:   "my-gcs-bucket",
		Endpoint: "http://127.0.0.1:19300",
		Auth:     ossfs.AuthConfig{Mode: "native"},
	})
	require.NoError(t, err)
	_ = localStore.Close()

	// 런타임에 동적 생성한 서비스 계정 JSON으로 클라이언트 생성 및 오프라인 V4 Signed URL 발급 검증
	saJSON := generateTestServiceAccountJSON(t)
	saStore, err := ossfs.Open(ctx, ossfs.DriverConfig{
		Driver:   "gcs",
		Bucket:   "my-gcs-bucket",
		Endpoint: "http://127.0.0.1:19300",
		Auth: ossfs.AuthConfig{
			Mode:      "keyring",
			SecretKey: saJSON,
		},
	})
	require.NoError(t, err)
	defer saStore.Close()

	presigner, ok := ossfs.AsPresigner(saStore)
	require.True(t, ok)

	getURL, err := presigner.PresignGet(ctx, "docs/hello.txt", 15*time.Minute)
	require.NoError(t, err)
	assert.Contains(t, getURL, "X-Goog-Algorithm=GOOG4-RSA-SHA256")
	assert.Contains(t, getURL, "X-Goog-Signature=")
	assert.Contains(t, getURL, "docs/hello.txt")

	putURL, err := presigner.PresignPut(ctx, "uploads/new.bin", 15*time.Minute)
	require.NoError(t, err)
	assert.Contains(t, putURL, "X-Goog-Algorithm=GOOG4-RSA-SHA256")
	assert.Contains(t, putURL, "uploads/new.bin")
}

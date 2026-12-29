package server_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jjang-go/oss/internal/app"
	"github.com/jjang-go/oss/internal/config"
	"github.com/jjang-go/oss/internal/secret"
	"github.com/jjang-go/oss/internal/server"
	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/memory"
)

func TestServerAuthCRUDAndSSE(t *testing.T) {
	srcMem := memory.New(0)
	dstMem := memory.New(0)
	cfg := &config.AppConfig{
		DefaultProfile: "src",
		Profiles: map[string]config.ProfileConfig{
			"src": {Driver: "s3", Bucket: "b-src", Endpoint: "http://src", SecretKey: "top-secret-never-leak"},
			"dst": {Driver: "s3-compat", Bucket: "b-dst", Endpoint: "http://dst"},
		},
	}

	svc := app.NewService(app.ServiceOptions{
		SecretStore:  secret.NewMemoryStore(),
		ConfigLoader: func(_ string) (*config.AppConfig, error) { return cfg, nil },
		StoreOpener: func(_ context.Context, prof config.ProfileConfig) (ossfs.Store, error) {
			if prof.Bucket == "b-src" {
				return srcMem, nil
			}
			return dstMem, nil
		},
	})

	const token = "test-api-token"
	e := server.New(svc, server.Config{Token: token})
	ts := httptest.NewServer(e)
	defer ts.Close()

	// 1. /api/health 공개 접근
	res, err := http.Get(ts.URL + "/api/health")
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("health check failed: res=%v err=%v", res, err)
	}
	_ = res.Body.Close()

	// 2. 토큰 없는 요청 → 401
	res, err = http.Get(ts.URL + "/api/profiles")
	if err != nil || res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got res=%v err=%v", res, err)
	}
	_ = res.Body.Close()

	// 3. 토큰 있는 프로파일 조회 (비밀값 미노출 검증)
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/profiles", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err = http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("profiles failed: res=%v err=%v", res, err)
	}
	profBody, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if strings.Contains(string(profBody), "top-secret-never-leak") {
		t.Fatalf("secret leaked in /api/profiles: %s", profBody)
	}

	// 4. 멀티파트 업로드 → 목록 → 다운로드
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("key", "docs/hello.txt")
	fw, _ := mw.CreateFormFile("file", "hello.txt")
	_, _ = fw.Write([]byte("stream hello"))
	_ = mw.Close()

	upReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/profiles/src/upload", &mpBuf)
	upReq.Header.Set("Authorization", "Bearer "+token)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	res, err = http.DefaultClient.Do(upReq)
	if err != nil || res.StatusCode != http.StatusCreated {
		t.Fatalf("upload failed: res=%v err=%v", res, err)
	}
	_ = res.Body.Close()

	dlReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/profiles/src/download?key=docs/hello.txt", nil)
	dlReq.Header.Set("Authorization", "Bearer "+token)
	res, err = http.DefaultClient.Do(dlReq)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("download failed: res=%v err=%v", res, err)
	}
	dlBytes, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if string(dlBytes) != "stream hello" {
		t.Fatalf("downloaded body mismatch: %q", string(dlBytes))
	}

	// 5. SSE 구독 후 마이그레이션 시작 → job_completed 수신 확인
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/api/events?token="+token, nil)
	sseRes, err := http.DefaultClient.Do(sseReq)
	if err != nil || sseRes.StatusCode != http.StatusOK {
		t.Fatalf("sse connect failed: res=%v err=%v", sseRes, err)
	}
	defer sseRes.Body.Close()

	migPayload, _ := json.Marshal(app.MigrateRequest{
		SrcProfile: "src",
		SrcPrefix:  "docs/",
		DstProfile: "dst",
		DstPrefix:  "out/",
		Strategy:   "auto",
	})
	migReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/migrations", bytes.NewReader(migPayload))
	migReq.Header.Set("Authorization", "Bearer "+token)
	migReq.Header.Set("Content-Type", "application/json")
	migRes, err := http.DefaultClient.Do(migReq)
	if err != nil || migRes.StatusCode != http.StatusAccepted {
		t.Fatalf("migration start failed: res=%v err=%v", migRes, err)
	}
	_ = migRes.Body.Close()

	scanner := bufio.NewScanner(sseRes.Body)
	gotCompleted := false
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var ev app.JobEvent
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
			continue
		}
		if ev.Type == "job_completed" {
			gotCompleted = true
			break
		}
	}
	if !gotCompleted {
		t.Fatalf("did not receive job_completed event over SSE")
	}
}

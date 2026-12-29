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
	if cd := res.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") {
		t.Fatalf("expected attachment disposition, got %q", cd)
	}

	// inline=1 미리보기 헤더 검증
	inlineReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/profiles/src/download?key=docs/hello.txt&inline=1", nil)
	inlineReq.Header.Set("Authorization", "Bearer "+token)
	res, err = http.DefaultClient.Do(inlineReq)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("inline download failed: res=%v err=%v", res, err)
	}
	if cd := res.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "inline;") {
		t.Fatalf("expected inline disposition, got %q", cd)
	}
	_ = res.Body.Close()

	// POST /api/profiles/:profile/objects/batch-delete 검증
	_, _ = srcMem.Put(context.Background(), "batch/one.txt", bytes.NewReader([]byte("1")), ossfs.PutOptions{})
	_, _ = srcMem.Put(context.Background(), "batch/two.txt", bytes.NewReader([]byte("2")), ossfs.PutOptions{})
	bdPayload, _ := json.Marshal(map[string]any{"keys": []string{"batch/one.txt", "batch/two.txt"}})
	bdReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/profiles/src/objects/batch-delete", bytes.NewReader(bdPayload))
	bdReq.Header.Set("Authorization", "Bearer "+token)
	bdReq.Header.Set("Content-Type", "application/json")
	res, err = http.DefaultClient.Do(bdReq)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("batch-delete failed: res=%v err=%v", res, err)
	}
	var bdRes app.BatchDeleteResult
	_ = json.NewDecoder(res.Body).Decode(&bdRes)
	_ = res.Body.Close()
	if bdRes.Deleted != 2 || bdRes.Failed != 0 {
		t.Fatalf("unexpected batch-delete result: %+v", bdRes)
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

func TestServerMetadataMultipartAndFilteredMigration(t *testing.T) {
	srcMem := memory.New(0)
	dstMem := memory.New(0)
	cfg := &config.AppConfig{
		DefaultProfile: "src",
		Profiles: map[string]config.ProfileConfig{
			"src": {Driver: "s3", Bucket: "b-src", Endpoint: "http://src"},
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
	ts := httptest.NewServer(server.New(svc, server.Config{Token: token}))
	defer ts.Close()

	ctx := context.Background()
	_, _ = srcMem.Put(ctx, "data/item.json", bytes.NewReader([]byte(`{}`)), ossfs.PutOptions{
		ContentType: "application/json",
		Metadata:    map[string]string{"env": "dev", "old": "yes"},
	})
	_, _ = srcMem.Put(ctx, "data/ignore.txt", bytes.NewReader([]byte("x")), ossfs.PutOptions{})

	// PATCH /api/profiles/:profile/metadata
	metaPayload, _ := json.Marshal(map[string]any{
		"key":        "data/item.json",
		"system":     map[string]any{"cacheControl": "no-cache"},
		"metadata":   map[string]string{"env": "prod"},
		"removeKeys": []string{"old"},
	})
	req, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/profiles/src/metadata", bytes.NewReader(metaPayload))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("metadata PATCH failed: res=%v err=%v", res, err)
	}
	var updated ossfs.ObjectInfo
	_ = json.NewDecoder(res.Body).Decode(&updated)
	_ = res.Body.Close()
	if updated.CacheControl != "no-cache" || updated.Metadata["env"] != "prod" || updated.Metadata["old"] != "" {
		t.Fatalf("unexpected metadata response: %+v", updated)
	}

	// GET / DELETE / POST clean multiparts
	id1, _ := srcMem.CreateMultipart(ctx, "tmp/a.bin", ossfs.MultipartInitOptions{})
	_, _ = srcMem.CreateMultipart(ctx, "tmp/b.bin", ossfs.MultipartInitOptions{})

	listReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/profiles/src/multiparts?prefix=tmp/", nil)
	listReq.Header.Set("Authorization", "Bearer "+token)
	res, err = http.DefaultClient.Do(listReq)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("multiparts GET failed: res=%v err=%v", res, err)
	}
	var list []ossfs.MultipartUploadInfo
	_ = json.NewDecoder(res.Body).Decode(&list)
	_ = res.Body.Close()
	if len(list) != 2 {
		t.Fatalf("expected 2 multiparts, got %d", len(list))
	}

	abortReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/profiles/src/multiparts?key=tmp/a.bin&uploadId="+id1, nil)
	abortReq.Header.Set("Authorization", "Bearer "+token)
	res, err = http.DefaultClient.Do(abortReq)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("multipart DELETE failed: res=%v err=%v", res, err)
	}
	_ = res.Body.Close()

	cleanPayload, _ := json.Marshal(map[string]any{"prefix": "tmp/", "olderThanSeconds": 0})
	cleanReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/profiles/src/multiparts/clean", bytes.NewReader(cleanPayload))
	cleanReq.Header.Set("Authorization", "Bearer "+token)
	cleanReq.Header.Set("Content-Type", "application/json")
	res, err = http.DefaultClient.Do(cleanReq)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("multipart clean failed: res=%v err=%v", res, err)
	}
	var cleanRes app.MultipartCleanResult
	_ = json.NewDecoder(res.Body).Decode(&cleanRes)
	_ = res.Body.Close()
	if cleanRes.Aborted != 1 {
		t.Fatalf("expected 1 aborted upload, got %+v", cleanRes)
	}

	// POST /api/migrations with metadataMode + includeSuffixes
	migPayload, _ := json.Marshal(app.MigrateRequest{
		SrcProfile:      "src",
		SrcPrefix:       "data/",
		DstProfile:      "dst",
		DstPrefix:       "out/",
		Strategy:        "auto",
		MetadataMode:    "best-effort",
		IncludeSuffixes: []string{".json"},
	})
	migReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/migrations", bytes.NewReader(migPayload))
	migReq.Header.Set("Authorization", "Bearer "+token)
	migReq.Header.Set("Content-Type", "application/json")
	res, err = http.DefaultClient.Do(migReq)
	if err != nil || res.StatusCode != http.StatusAccepted {
		t.Fatalf("filtered migration POST failed: res=%v err=%v", res, err)
	}
	_ = res.Body.Close()
}

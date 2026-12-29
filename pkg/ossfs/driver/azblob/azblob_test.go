package azblob

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jjang-go/oss/internal/migrate"
	"github.com/jjang-go/oss/pkg/ossfs"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/s3"
)

func dummyAccountKey() string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x42}, 32))
}

func TestAzBlobAuthModesAndConfig(t *testing.T) {
	ctx := context.Background()
	key := dummyAccountKey()

	// 빈 컨테이너 거부
	_, err := ossfs.Open(ctx, ossfs.DriverConfig{
		Driver:   "azblob",
		Endpoint: "http://127.0.0.1:10000/dev",
		Auth:     ossfs.AuthConfig{Mode: "static", AccessKey: "dev", SecretKey: key},
	})
	require.Error(t, err)

	// static / keyring 모드에서 자격 증명 누락 거부
	for _, mode := range []string{"static", "keyring", "env"} {
		_, err = ossfs.Open(ctx, ossfs.DriverConfig{
			Driver:   "azblob",
			Bucket:   "mycontainer",
			Endpoint: "http://127.0.0.1:10000/dev",
			Auth:     ossfs.AuthConfig{Mode: mode},
		})
		require.Error(t, err, "mode %s must require credentials", mode)
	}

	// 알 수 없는 인증 모드 거부
	_, err = ossfs.Open(ctx, ossfs.DriverConfig{
		Driver:   "azblob",
		Bucket:   "mycontainer",
		Endpoint: "http://127.0.0.1:10000/dev",
		Auth:     ossfs.AuthConfig{Mode: "unknown-mode"},
	})
	require.Error(t, err)

	// Connection String 파싱 + SharedKey 자동 추출 검증
	connStr := fmt.Sprintf("DefaultEndpointsProtocol=http;AccountName=testacc;AccountKey=%s;BlobEndpoint=http://127.0.0.1:19999/testacc;", key)
	stConn, err := ossfs.Open(ctx, ossfs.DriverConfig{
		Driver: "azblob",
		Bucket: "mycontainer",
		Auth:   ossfs.AuthConfig{Mode: "static", SecretKey: connStr},
	})
	require.NoError(t, err)
	presigner, ok := ossfs.AsPresigner(stConn)
	require.True(t, ok)
	sasURL, err := presigner.PresignGet(ctx, "hello.txt", 10*time.Minute)
	require.NoError(t, err)
	assert.Contains(t, sasURL, "sig=")
	assert.Contains(t, sasURL, "spr=https%2Chttp")
	_ = stConn.Close()

	// SAS 토큰 클라이언트 생성 검증
	sasToken := "sv=2024-11-04&ss=b&srt=o&sp=r&se=2030-01-01T00:00:00Z&sig=fake"
	stSAS, err := ossfs.Open(ctx, ossfs.DriverConfig{
		Driver:   "azblob",
		Bucket:   "mycontainer",
		Endpoint: "https://testacc.blob.core.windows.net",
		Auth:     ossfs.AuthConfig{Mode: "static", SessionToken: sasToken},
	})
	require.NoError(t, err)
	_ = stSAS.Close()

	// native 모드(DefaultAzureCredential) 클라이언트 생성 검증
	stNative, err := ossfs.Open(ctx, ossfs.DriverConfig{
		Driver:   "azblob",
		Bucket:   "mycontainer",
		Endpoint: "https://testacc.blob.core.windows.net",
		Auth:     ossfs.AuthConfig{Mode: "native"},
	})
	require.NoError(t, err)
	_ = stNative.Close()
}

func TestAzBlobMetadataAndBlockIDEncoding(t *testing.T) {
	sha := strings.Repeat("a", 64)
	azMeta := toAzureMetadata(map[string]string{
		"Custom-Key": "val",
		"Note":       "한국어-메타",
	}, sha)
	require.NotNil(t, azMeta["oss_sha256"])
	require.NotNil(t, azMeta["ossk_custom_hkey"])
	require.NotNil(t, azMeta["note"])
	assert.Equal(t, sha, *azMeta["oss_sha256"])
	assert.Equal(t, "val", *azMeta["ossk_custom_hkey"])
	assert.True(t, strings.HasPrefix(*azMeta["note"], "oss-utf8:"))

	// Azure HTTP 헤더 정규화로 대문자가 섞여 내려와도 복원되고 oss-sha256은 사용자 맵에서 분리돼야 한다.
	vSHA := sha
	vOther := "hello"
	vCustom := "val"
	vNote := *azMeta["note"]
	gotUser, gotSHA := fromAzureMetadata(map[string]*string{
		"Oss_sha256":       &vSHA,
		"Other_key":        &vOther,
		"Ossk_custom_hkey": &vCustom,
		"Note":             &vNote,
	})
	assert.Equal(t, sha, gotSHA)
	_, leaked := gotUser[ossfs.MetaKeySHA256]
	assert.False(t, leaked)
	assert.Equal(t, "hello", gotUser["other_key"])
	assert.Equal(t, "val", gotUser["custom-key"])
	assert.Equal(t, "한국어-메타", gotUser["note"])

	// 동일 블롭 내 모든 Block ID의 디코딩 바이트 길이가 동일해야 한다.
	id1 := makeBlockID("deadbeef", 1)
	id2 := makeBlockID("deadbeef", 12345)
	b1, err := base64.StdEncoding.DecodeString(id1)
	require.NoError(t, err)
	b2, err := base64.StdEncoding.DecodeString(id2)
	require.NoError(t, err)
	assert.Equal(t, len(b1), len(b2))

	uid, partNum, ok := parseBlockID(id2)
	require.True(t, ok)
	assert.Equal(t, "deadbeef", uid)
	assert.Equal(t, 12345, partNum)
	_, _, ok = parseBlockID("not-valid-base64!")
	assert.False(t, ok)

	// 델타 Block ID는 다른 해시·길이에서도 항상 동일한 길이여야 한다.
	d1 := makeDeltaBlockID("0123456789abcdef", 1024)
	d2 := makeDeltaBlockID("fedcba9876543210", 4194304)
	db1, err := base64.StdEncoding.DecodeString(d1)
	require.NoError(t, err)
	db2, err := base64.StdEncoding.DecodeString(d2)
	require.NoError(t, err)
	assert.Equal(t, len(db1), len(db2))
}

type countingS3GetStore struct {
	ossfs.Store
	getCalls atomic.Int32
}

func (c *countingS3GetStore) Unwrap() ossfs.Store { return c.Store }
func (c *countingS3GetStore) Get(ctx context.Context, key string, opts ossfs.GetOptions) (io.ReadCloser, ossfs.ObjectInfo, error) {
	c.getCalls.Add(1)
	return c.Store.Get(ctx, key, opts)
}

// TestS3ToAzureURLPullEndToEnd는 S3 Presigned URL → Azure Put Blob/Block From URL 무중계 경로에서
// 로컬 프로세스의 S3 본문 GET 호출이 0회인지 단일·대용량 청크 양쪽 모두 검증한다.
func TestS3ToAzureURLPullEndToEnd(t *testing.T) {
	ctx := context.Background()
	smallPayload := []byte("small-object-pulled-by-azure")
	largePayload := bytes.Repeat([]byte("AZURE-PULL-CHUNK"), 64) // 1024 bytes (threshold 256 -> 4 blocks)

	objects := map[string][]byte{
		"src/small.txt": smallPayload,
		"src/large.bin": largePayload,
	}

	// 모의 S3 서버 (ListObjectsV2, HeadObject, Presigned GET 서빙)
	var s3ServerPulls atomic.Int32
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		key := strings.TrimPrefix(r.URL.Path, "/s3-bucket/")
		if r.Method == http.MethodGet && q.Get("list-type") == "2" {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Name>s3-bucket</Name>
  <IsTruncated>false</IsTruncated>
  <Contents>
    <Key>src/small.txt</Key>
    <LastModified>2026-12-29T00:00:00.000Z</LastModified>
    <ETag>"%s"</ETag>
    <Size>%d</Size>
  </Contents>
  <Contents>
    <Key>src/large.bin</Key>
    <LastModified>2026-12-29T00:00:00.000Z</LastModified>
    <ETag>"%s"</ETag>
    <Size>%d</Size>
  </Contents>
</ListBucketResult>`, md5HexBytes(smallPayload), len(smallPayload), md5HexBytes(largePayload), len(largePayload))
			return
		}
		data, ok := objects[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
			w.Header().Set("ETag", `"`+md5HexBytes(data)+`"`)
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method == http.MethodGet {
			s3ServerPulls.Add(1)
			rng := r.Header.Get("Range")
			if strings.HasPrefix(rng, "bytes=") {
				var start, end int
				_, _ = fmt.Sscanf(strings.TrimPrefix(rng, "bytes="), "%d-%d", &start, &end)
				if end >= len(data) {
					end = len(data) - 1
				}
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
				w.Header().Set("Content-Length", fmt.Sprintf("%d", end-start+1))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(data[start : end+1])
				return
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer s3Srv.Close()

	// 모의 Azure 서버 (UploadBlobFromURL, StageBlockFromURL, CommitBlockList)
	var (
		mu              sync.Mutex
		azBlobs         = make(map[string][]byte)
		stagedBlocks    = make(map[string]map[string][]byte)
		sawSingleFrom   int
		sawStagedFrom   int
		sawCommitBlocks int
	)
	azSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		trimmed := strings.TrimPrefix(r.URL.Path, "/azacc/az-container")
		if q.Get("restype") == "container" && q.Get("comp") == "list" {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><EnumerationResults><Blobs/></EnumerationResults>`)
			return
		}
		blobName := strings.TrimPrefix(trimmed, "/")
		switch {
		case r.Method == http.MethodPut && q.Get("comp") == "block":
			copySrc := r.Header.Get("x-ms-copy-source")
			srcRng := r.Header.Get("x-ms-source-range")
			blockID := q.Get("blockid")
			req, _ := http.NewRequest(http.MethodGet, copySrc, nil)
			if srcRng != "" {
				req.Header.Set("Range", srcRng)
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			b, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()

			mu.Lock()
			if stagedBlocks[blobName] == nil {
				stagedBlocks[blobName] = make(map[string][]byte)
			}
			stagedBlocks[blobName][blockID] = b
			sawStagedFrom++
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodPut && q.Get("comp") == "blocklist":
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			var merged bytes.Buffer
			parts := strings.Split(string(body), "<Latest>")
			for _, p := range parts[1:] {
				idx := strings.Index(p, "</Latest>")
				if idx < 0 {
					continue
				}
				bid := p[:idx]
				merged.Write(stagedBlocks[blobName][bid])
			}
			azBlobs[blobName] = merged.Bytes()
			sawCommitBlocks++
			mu.Unlock()
			w.Header().Set("ETag", `"0x8D0000000000001"`)
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodPut && r.Header.Get("x-ms-copy-source") != "":
			copySrc := r.Header.Get("x-ms-copy-source")
			res, err := http.Get(copySrc)
			if err != nil {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			b, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()

			mu.Lock()
			azBlobs[blobName] = b
			sawSingleFrom++
			mu.Unlock()
			w.Header().Set("ETag", `"0x8D0000000000002"`)
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodHead:
			mu.Lock()
			data, ok := azBlobs[blobName]
			mu.Unlock()
			if !ok {
				w.Header().Set("x-ms-error-code", "BlobNotFound")
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
			w.Header().Set("ETag", `"0x8D0000000000003"`)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer azSrv.Close()

	s3Base, err := ossfs.Open(ctx, ossfs.DriverConfig{
		Driver:    "s3-compat",
		Bucket:    "s3-bucket",
		Endpoint:  s3Srv.URL,
		AccessKey: "ak",
		SecretKey: "sk",
	})
	require.NoError(t, err)
	srcStore := &countingS3GetStore{Store: s3Base}

	cred, err := azblob.NewSharedKeyCredential("azacc", dummyAccountKey())
	require.NoError(t, err)
	svcClient, err := service.NewClientWithSharedKeyCredential(azSrv.URL+"/azacc", cred, nil)
	require.NoError(t, err)
	dstStore, err := NewWithServiceClient(svcClient, Options{
		Container:        "az-container",
		AccountName:      "azacc",
		PartSize:         256,
		URLCopyThreshold: 256, // large.bin(1024B)은 4블록 StageBlockFromURL로 전환
		SharedKey:        cred,
	})
	require.NoError(t, err)

	eng := migrate.NewEngine()
	rep, err := eng.Run(ctx,
		migrate.Endpoint{Name: "s3", Driver: "s3-compat", Bucket: "s3-bucket", EndpointURL: s3Srv.URL, Store: srcStore},
		migrate.Endpoint{Name: "az", Driver: "azblob", Bucket: "az-container", EndpointURL: azSrv.URL + "/azacc", Store: dstStore},
		"src/", "dst/",
		migrate.Options{StrategyName: "auto"},
	)
	require.NoError(t, err)
	assert.Equal(t, "url-pull", rep.Strategy)
	assert.False(t, rep.RelaysThroughLocal)
	assert.Equal(t, 2, rep.Migrated)
	// 로컬 프로세스는 S3 본문을 단 한 번도 GET하지 않아야 한다.
	assert.Equal(t, int32(0), srcStore.getCalls.Load())
	// Azure 서버가 직접 S3 Presigned URL로 Pull했음을 확인한다.
	assert.GreaterOrEqual(t, s3ServerPulls.Load(), int32(5))
	assert.Equal(t, 1, sawSingleFrom)
	assert.Equal(t, 4, sawStagedFrom)
	assert.Equal(t, 1, sawCommitBlocks)

	assert.Equal(t, smallPayload, azBlobs["dst/small.txt"])
	assert.Equal(t, sha256HexBytes(largePayload), sha256HexBytes(azBlobs["dst/large.bin"]))
}

func md5HexBytes(b []byte) string {
	s := md5.Sum(b)
	return hex.EncodeToString(s[:])
}

func sha256HexBytes(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

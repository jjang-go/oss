package s3_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jjang-go/oss/pkg/ossfs"
	s3driver "github.com/jjang-go/oss/pkg/ossfs/driver/s3"
)

func TestS3CompatDriverOperations(t *testing.T) {
	var (
		mu              sync.Mutex
		sawPathStyle    bool
		sawContentMD5   string
		sawSHA256Meta   string
		sawCRC32Header  bool
		sawUploadParts  int
		sawAbort        bool
		sawCopySource   string
		sawDeleteBatch  bool
		lastPutBody     []byte
		lastPutETag     string
		storedMultipart string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		if strings.HasPrefix(r.URL.Path, "/my-bucket/") || r.URL.Path == "/my-bucket" {
			sawPathStyle = true
		}
		if r.Header.Get("X-Amz-Checksum-Crc32") != "" {
			sawCRC32Header = true
		}

		key := strings.TrimPrefix(r.URL.Path, "/my-bucket/")
		q := r.URL.Query()

		switch {
		// ListObjectsV2
		case r.Method == http.MethodGet && q.Get("list-type") == "2":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Name>my-bucket</Name>
  <IsTruncated>false</IsTruncated>
  <Contents>
    <Key>hello.txt</Key>
    <LastModified>2026-12-28T00:00:00.000Z</LastModified>
    <ETag>"`+lastPutETag+`"</ETag>
    <Size>5</Size>
    <StorageClass>STANDARD</StorageClass>
  </Contents>
  <CommonPrefixes>
    <Prefix>sub/</Prefix>
  </CommonPrefixes>
</ListBucketResult>`)
			return

		// DeleteObjects (일괄 삭제)
		case r.Method == http.MethodPost && q.Has("delete"):
			sawDeleteBatch = true
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>
<DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Deleted><Key>a.txt</Key></Deleted>
  <Deleted><Key>b.txt</Key></Deleted>
</DeleteResult>`)
			return

		// CreateMultipartUpload
		case r.Method == http.MethodPost && q.Has("uploads"):
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>
<InitiateMultipartUploadResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Bucket>my-bucket</Bucket>
  <Key>`+key+`</Key>
  <UploadId>upload-123</UploadId>
</InitiateMultipartUploadResult>`)
			return

		// UploadPart
		case r.Method == http.MethodPut && q.Get("uploadId") == "upload-123" && q.Get("partNumber") != "":
			sawUploadParts++
			body, _ := io.ReadAll(r.Body)
			sum := md5.Sum(body)
			w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:])+`"`)
			w.WriteHeader(http.StatusOK)
			return

		// CompleteMultipartUpload
		case r.Method == http.MethodPost && q.Get("uploadId") == "upload-123":
			storedMultipart = "0123456789abcdef0123456789abcdef-2"
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>
<CompleteMultipartUploadResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Bucket>my-bucket</Bucket>
  <Key>`+key+`</Key>
  <ETag>"`+storedMultipart+`"</ETag>
</CompleteMultipartUploadResult>`)
			return

		// AbortMultipartUpload
		case r.Method == http.MethodDelete && q.Get("uploadId") == "upload-123":
			sawAbort = true
			w.WriteHeader(http.StatusNoContent)
			return

		// CopyObject
		case r.Method == http.MethodPut && r.Header.Get("X-Amz-Copy-Source") != "":
			sawCopySource = r.Header.Get("X-Amz-Copy-Source")
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>
<CopyObjectResult>
  <LastModified>2026-12-28T00:00:00.000Z</LastModified>
  <ETag>"`+lastPutETag+`"</ETag>
</CopyObjectResult>`)
			return

		// PutObject
		case r.Method == http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			lastPutBody = body
			sum := md5.Sum(body)
			lastPutETag = hex.EncodeToString(sum[:])
			sawContentMD5 = r.Header.Get("Content-MD5")
			sawSHA256Meta = r.Header.Get("X-Amz-Meta-" + ossfs.MetaKeySHA256)
			w.Header().Set("ETag", `"`+lastPutETag+`"`)
			w.WriteHeader(http.StatusOK)
			return

		// HeadObject
		case r.Method == http.MethodHead:
			if key == "missing.txt" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("ETag", `"`+lastPutETag+`"`)
			w.Header().Set("Content-Length", "5")
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Last-Modified", time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC).Format(http.TimeFormat))
			if sawSHA256Meta != "" {
				w.Header().Set("X-Amz-Meta-"+ossfs.MetaKeySHA256, sawSHA256Meta)
			}
			w.WriteHeader(http.StatusOK)
			return

		// GetObject
		case r.Method == http.MethodGet:
			if key == "missing.txt" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("ETag", `"`+lastPutETag+`"`)
			w.Header().Set("Content-Length", "5")
			_, _ = w.Write(lastPutBody)
			return

		// DeleteObject
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
			return
		}

		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	// 레지스트리를 통한 s3-compat 드라이버 생성
	ctx := context.Background()
	store, err := ossfs.Open(ctx, ossfs.DriverConfig{
		Driver:    "s3-compat",
		Bucket:    "my-bucket",
		Endpoint:  srv.URL,
		AccessKey: "test-access",
		SecretKey: "test-secret",
	})
	if err != nil {
		t.Fatalf("ossfs.Open(s3-compat) 실패: %v", err)
	}
	_ = s3driver.Options{} // 드라이버 init 등록 보장

	// 1. 단일 PutObject 검증 (Content-MD5, oss-sha256 메타데이터, 자동 CRC32 비활성화)
	payload := []byte("hello")
	md5Sum := md5.Sum(payload)
	wantMD5B64 := base64.StdEncoding.EncodeToString(md5Sum[:])
	shaSum := sha256.Sum256(payload)
	wantSHAHex := hex.EncodeToString(shaSum[:])

	info, err := store.Put(ctx, "hello.txt", bytes.NewReader(payload), ossfs.PutOptions{
		ContentLength:  int64(len(payload)),
		ContentMD5:     hex.EncodeToString(md5Sum[:]),
		ChecksumSHA256: wantSHAHex,
		ContentType:    "text/plain",
	})
	if err != nil {
		t.Fatalf("Put 실패: %v", err)
	}
	if !sawPathStyle {
		t.Fatalf("s3-compat 기본값은 UsePathStyle=true여야 함")
	}
	if sawCRC32Header {
		t.Fatalf("s3-compat에서는 자동 X-Amz-Checksum-Crc32 헤더가 비활성화되어야 함")
	}
	if sawContentMD5 != wantMD5B64 {
		t.Fatalf("Content-MD5 불일치: got=%q want=%q", sawContentMD5, wantMD5B64)
	}
	if sawSHA256Meta != wantSHAHex || info.Checksums.SHA256 != wantSHAHex {
		t.Fatalf("oss-sha256 메타데이터 불일치: header=%q info=%q", sawSHA256Meta, info.Checksums.SHA256)
	}

	// 2. Stat & 404 → ErrNotFound
	st, err := store.Stat(ctx, "hello.txt")
	if err != nil || st.Size != 5 || st.Checksums.SHA256 != wantSHAHex {
		t.Fatalf("Stat 결과 오류: st=%+v err=%v", st, err)
	}
	if _, err := store.Stat(ctx, "missing.txt"); !errors.Is(err, ossfs.ErrNotFound) {
		t.Fatalf("404 HeadObject는 ErrNotFound여야 함: %v", err)
	}

	// 3. List
	page, err := store.List(ctx, ossfs.ListOptions{})
	if err != nil || len(page.Objects) != 1 || len(page.Prefixes) != 1 || page.Prefixes[0] != "sub/" {
		t.Fatalf("List 결과 오류: page=%+v err=%v", page, err)
	}

	// 4. Get
	rc, _, err := store.Get(ctx, "hello.txt", ossfs.GetOptions{RangeEnd: -1})
	if err != nil {
		t.Fatalf("Get 실패: %v", err)
	}
	gotBody, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(gotBody) != "hello" {
		t.Fatalf("Get 본문 불일치: %q", string(gotBody))
	}

	// 5. Multipart Put (5MiB 초과 → 2파트)
	bigData := bytes.Repeat([]byte("A"), int(ossfs.MinPartSize)+1024)
	mpInfo, err := store.Put(ctx, "big.bin", bytes.NewReader(bigData), ossfs.PutOptions{
		PartSize: ossfs.MinPartSize,
	})
	if err != nil {
		t.Fatalf("멀티파트 Put 실패: %v", err)
	}
	if sawUploadParts != 2 || mpInfo.MultipartPartCount != 2 || sawAbort {
		t.Fatalf("멀티파트 상태 오류: parts=%d mpInfo=%+v abort=%v", sawUploadParts, mpInfo, sawAbort)
	}

	// 6. Copy / DeleteBatch / Presign / Delete
	copier, ok := ossfs.AsServerSideCopier(store)
	if !ok {
		t.Fatalf("ServerSideCopier 미지원")
	}
	if _, err := copier.Copy(ctx, "hello.txt", "copy.txt", ossfs.CopyOptions{}); err != nil {
		t.Fatalf("Copy 실패: %v", err)
	}
	if !strings.Contains(sawCopySource, "my-bucket/hello.txt") {
		t.Fatalf("CopySource 헤더 오류: %q", sawCopySource)
	}

	bd, ok := ossfs.AsBatchDeleter(store)
	if !ok {
		t.Fatalf("BatchDeleter 미지원")
	}
	if delErrs, err := bd.DeleteBatch(ctx, []string{"a.txt", "b.txt"}); err != nil || len(delErrs) != 0 || !sawDeleteBatch {
		t.Fatalf("DeleteBatch 실패: err=%v delErrs=%v saw=%v", err, delErrs, sawDeleteBatch)
	}

	presigner, ok := ossfs.AsPresigner(store)
	if !ok {
		t.Fatalf("Presigner 미지원")
	}
	u, err := presigner.PresignGet(ctx, "hello.txt", 5*time.Minute)
	if err != nil || !strings.Contains(u, "X-Amz-Signature=") {
		t.Fatalf("PresignGet 실패: url=%q err=%v", u, err)
	}

	if err := store.Delete(ctx, "hello.txt"); err != nil {
		t.Fatalf("Delete 실패: %v", err)
	}
}

func TestS3AuthModes(t *testing.T) {
	ctx := context.Background()

	// 임시 AWS config 파일로 실제 ~/.aws를 건드리지 않고 native + aws_profile을 검증한다.
	dir := t.TempDir()
	awsCfgPath := filepath.Join(dir, "config")
	awsCredsPath := filepath.Join(dir, "credentials")
	if err := os.WriteFile(awsCfgPath, []byte("[profile test-native]\nregion = ap-northeast-2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(awsCredsPath, []byte("[test-native]\naws_access_key_id = mock-ak\naws_secret_access_key = mock-sk\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", awsCfgPath)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", awsCredsPath)

	// native 모드 + aws_profile: 정적 키 없이도 공유 설정 프로파일로 클라이언트 생성이 가능해야 한다.
	nativeStore, err := ossfs.Open(ctx, ossfs.DriverConfig{
		Driver: "s3",
		Bucket: "native-bucket",
		Region: "ap-northeast-2",
		Auth: ossfs.AuthConfig{
			Mode:    "native",
			Profile: "test-native",
		},
	})
	if err != nil {
		t.Fatalf("native mode should build store without static keys: %v", err)
	}
	_ = nativeStore.Close()

	// static 모드에서 키가 비어 있으면 오류를 반환해야 한다.
	if _, err := ossfs.Open(ctx, ossfs.DriverConfig{
		Driver: "s3-compat",
		Bucket: "compat-bucket",
		Auth:   ossfs.AuthConfig{Mode: "static"},
	}); err == nil {
		t.Fatalf("static mode without credentials must return error")
	}

	// 알 수 없는 auth mode는 거부해야 한다.
	if _, err := ossfs.Open(ctx, ossfs.DriverConfig{
		Driver: "s3",
		Bucket: "b",
		Auth:   ossfs.AuthConfig{Mode: "unknown-mode"},
	}); err == nil {
		t.Fatalf("unknown auth mode must return error")
	}
}

func TestS3MultipartUploaderCapability(t *testing.T) {
	var (
		mu             sync.Mutex
		sawPartOrder   []string
		sawAbortCtxOK  bool
		sawContentMD5s int
		completeBody   string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		q := r.URL.Query()
		key := strings.TrimPrefix(r.URL.Path, "/mp-bucket/")

		switch {
		case r.Method == http.MethodPost && q.Has("uploads"):
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><Bucket>mp-bucket</Bucket><Key>`+key+`</Key><UploadId>up-1</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == http.MethodPut && q.Get("uploadId") == "up-1":
			body, _ := io.ReadAll(r.Body)
			if r.Header.Get("Content-MD5") != "" {
				sawContentMD5s++
			}
			sum := md5.Sum(body)
			sawPartOrder = append(sawPartOrder, q.Get("partNumber"))
			w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:])+`"`)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && q.Get("uploadId") == "up-1":
			b, _ := io.ReadAll(r.Body)
			completeBody = string(b)
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<CompleteMultipartUploadResult><Bucket>mp-bucket</Bucket><Key>`+key+`</Key><ETag>"abc-2"</ETag></CompleteMultipartUploadResult>`)
		case r.Method == http.MethodHead:
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodDelete && q.Get("uploadId") == "up-1":
			sawAbortCtxOK = true
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	store, err := ossfs.Open(ctx, ossfs.DriverConfig{
		Driver:    "s3-compat",
		Bucket:    "mp-bucket",
		Endpoint:  srv.URL,
		AccessKey: "ak",
		SecretKey: "sk",
	})
	if err != nil {
		t.Fatal(err)
	}
	mp, ok := ossfs.AsMultipartUploader(store)
	if !ok {
		t.Fatalf("s3 store must implement MultipartUploader")
	}

	uid, err := mp.CreateMultipart(ctx, "large.bin", ossfs.MultipartInitOptions{ContentType: "application/octet-stream"})
	if err != nil {
		t.Fatal(err)
	}
	p2 := []byte("part-two-data")
	p1 := []byte("part-one-data")
	sum2 := md5.Sum(p2)
	sum1 := md5.Sum(p1)

	// 역순 업로드 후 CompleteMultipart가 파트 번호 오름차순으로 정렬하는지 확인한다.
	cp2, err := mp.UploadPart(ctx, "large.bin", uid, 2, bytes.NewReader(p2), int64(len(p2)), hex.EncodeToString(sum2[:]))
	if err != nil {
		t.Fatal(err)
	}
	cp1, err := mp.UploadPart(ctx, "large.bin", uid, 1, bytes.NewReader(p1), int64(len(p1)), hex.EncodeToString(sum1[:]))
	if err != nil {
		t.Fatal(err)
	}
	info, err := mp.CompleteMultipart(ctx, "large.bin", uid, []ossfs.CompletedPart{cp2, cp1}, ossfs.MultipartInitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if info.MultipartPartCount != 2 || info.ETag != "abc-2" || sawContentMD5s != 2 {
		t.Fatalf("unexpected complete info: %+v md5s=%d", info, sawContentMD5s)
	}
	if strings.Index(completeBody, "<PartNumber>1</PartNumber>") > strings.Index(completeBody, "<PartNumber>2</PartNumber>") {
		t.Fatalf("CompleteMultipart parts were not sorted: %s", completeBody)
	}

	// 취소된 부모 컨텍스트에서도 AbortMultipart가 서버에 전달되어야 한다.
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := mp.AbortMultipart(canceledCtx, "large.bin", uid); err != nil {
		t.Fatalf("AbortMultipart with canceled parent ctx failed: %v", err)
	}
	if !sawAbortCtxOK {
		t.Fatalf("expected AbortMultipart HTTP DELETE to reach server")
	}
}

func TestS3Metadata3TierAndUpdateMetadata(t *testing.T) {
	var (
		mu      sync.Mutex
		headers = make(http.Header)
		user    = map[string]string{}
	)
	body := []byte("hello-s3-meta")
	shaSum := sha256.Sum256(body)
	wantSHA := hex.EncodeToString(shaSum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPut:
			if r.Header.Get("X-Amz-Metadata-Directive") == "REPLACE" {
				// Replace mode resets headers and user meta to incoming request.
				headers = make(http.Header)
				user = map[string]string{}
			}
			for _, h := range []string{"Content-Type", "Cache-Control", "Content-Disposition", "Content-Encoding", "Content-Language", "Expires"} {
				if v := r.Header.Get(h); v != "" {
					headers.Set(h, v)
				}
			}
			for k, vals := range r.Header {
				if strings.HasPrefix(strings.ToLower(k), "x-amz-meta-") && len(vals) > 0 {
					user[strings.ToLower(strings.TrimPrefix(strings.ToLower(k), "x-amz-meta-"))] = vals[0]
				}
			}
			if r.Header.Get("X-Amz-Copy-Source") != "" {
				w.Header().Set("Content-Type", "application/xml")
				_, _ = io.WriteString(w, `<CopyObjectResult><LastModified>2026-12-29T00:00:00.000Z</LastModified><ETag>"abc"</ETag></CopyObjectResult>`)
				return
			}
			w.Header().Set("ETag", `"abc"`)
			w.WriteHeader(http.StatusOK)
		case http.MethodHead:
			for h := range headers {
				w.Header().Set(h, headers.Get(h))
			}
			for k, v := range user {
				w.Header().Set("X-Amz-Meta-"+k, v)
			}
			w.Header().Set("X-Amz-Server-Side-Encryption", "AES256")
			w.Header().Set("X-Amz-Version-Id", "v1")
			w.Header().Set("Content-Length", "13")
			w.Header().Set("ETag", `"abc"`)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	store, err := ossfs.Open(ctx, ossfs.DriverConfig{
		Driver:    "s3-compat",
		Bucket:    "meta-bucket",
		Endpoint:  srv.URL,
		AccessKey: "ak",
		SecretKey: "sk",
	})
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	_, err = store.Put(ctx, "doc.txt", bytes.NewReader(body), ossfs.PutOptions{
		ContentLength:  int64(len(body)),
		ChecksumSHA256: wantSHA,
		System: ossfs.SystemMetadata{
			ContentType:        "text/plain",
			CacheControl:       "max-age=60",
			ContentDisposition: "inline",
			ContentEncoding:    "identity",
			ContentLanguage:    "ko",
			Expires:            &exp,
		},
		Metadata: map[string]string{
			"app-env": "dev",
			"note":    "한국어-메타",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Stat(ctx, "doc.txt")
	if err != nil {
		t.Fatal(err)
	}
	if st.ContentType != "text/plain" || st.CacheControl != "max-age=60" || st.ContentDisposition != "inline" ||
		st.ContentEncoding != "identity" || st.ContentLanguage != "ko" || st.Expires == nil || !st.Expires.Equal(exp) {
		t.Fatalf("system metadata mismatch: %+v", st.SystemMetadata())
	}
	if st.VersionID != "v1" || st.Encryption != "AES256" || st.Checksums.SHA256 != wantSHA {
		t.Fatalf("operational metadata mismatch: %+v", st)
	}
	if _, leaked := st.Metadata[ossfs.MetaKeySHA256]; leaked {
		t.Fatalf("oss-sha256 leaked into Metadata: %#v", st.Metadata)
	}
	if st.Metadata["app-env"] != "dev" || st.Metadata["note"] != "한국어-메타" {
		t.Fatalf("user metadata mismatch: %#v", st.Metadata)
	}

	updater, ok := ossfs.AsMetadataUpdater(store)
	if !ok {
		t.Fatal("s3 store must implement MetadataUpdater")
	}
	updated, err := updater.UpdateMetadata(ctx, "doc.txt", ossfs.MetadataUpdateOptions{
		System:     ossfs.SystemMetadata{CacheControl: "public, max-age=300"},
		Metadata:   map[string]string{"owner": "infra"},
		DeleteKeys: []string{"app-env"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.CacheControl != "public, max-age=300" || updated.ContentType != "text/plain" ||
		updated.Metadata["owner"] != "infra" || updated.Metadata["app-env"] != "" ||
		updated.Metadata["note"] != "한국어-메타" || updated.Checksums.SHA256 != wantSHA {
		t.Fatalf("UpdateMetadata result mismatch: %+v", updated)
	}
}

func TestS3MultipartListerAndNoSuchUpload(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		w.Header().Set("Content-Type", "application/xml")
		switch {
		case r.Method == http.MethodGet && q.Has("uploads"):
			_, _ = io.WriteString(w, `<ListMultipartUploadsResult>
  <Bucket>b</Bucket>
  <IsTruncated>false</IsTruncated>
  <Upload>
    <Key>dir/big.bin</Key>
    <UploadId>up-100</UploadId>
    <Initiated>2026-12-29T00:00:00.000Z</Initiated>
  </Upload>
</ListMultipartUploadsResult>`)
		case r.Method == http.MethodGet && q.Get("uploadId") == "up-100":
			_, _ = io.WriteString(w, `<ListPartsResult>
  <Bucket>b</Bucket>
  <Key>dir/big.bin</Key>
  <UploadId>up-100</UploadId>
  <IsTruncated>false</IsTruncated>
  <Part>
    <PartNumber>1</PartNumber>
    <ETag>"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"</ETag>
    <Size>5242880</Size>
  </Part>
  <Part>
    <PartNumber>2</PartNumber>
    <ETag>"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"</ETag>
    <Size>1024</Size>
  </Part>
</ListPartsResult>`)
		case r.Method == http.MethodGet && q.Get("uploadId") == "expired":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `<Error><Code>NoSuchUpload</Code><Message>not found</Message></Error>`)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	store, err := ossfs.Open(ctx, ossfs.DriverConfig{
		Driver:    "s3-compat",
		Bucket:    "b",
		Endpoint:  srv.URL,
		AccessKey: "ak",
		SecretKey: "sk",
	})
	if err != nil {
		t.Fatal(err)
	}
	lister, ok := ossfs.AsMultipartLister(store)
	if !ok {
		t.Fatal("s3 store must implement MultipartLister")
	}

	uploads, err := lister.ListMultipartUploads(ctx, "dir/")
	if err != nil || len(uploads) != 1 || uploads[0].UploadID != "up-100" || uploads[0].Key != "dir/big.bin" {
		t.Fatalf("unexpected ListMultipartUploads: %+v err=%v", uploads, err)
	}
	parts, err := lister.ListParts(ctx, "dir/big.bin", "up-100")
	if err != nil || len(parts) != 2 || parts[0].Size != 5242880 || parts[1].PartNumber != 2 {
		t.Fatalf("unexpected ListParts: %+v err=%v", parts, err)
	}
	if _, err := lister.ListParts(ctx, "dir/big.bin", "expired"); !errors.Is(err, ossfs.ErrNotFound) {
		t.Fatalf("expected NoSuchUpload mapped to ErrNotFound, got %v", err)
	}
}

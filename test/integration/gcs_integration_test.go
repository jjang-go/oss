//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/service"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/suite"
	"google.golang.org/api/option"

	"github.com/jjang-go/oss/internal/migrate"
	"github.com/jjang-go/oss/internal/mount"
	"github.com/jjang-go/oss/pkg/ossfs"
	azdriver "github.com/jjang-go/oss/pkg/ossfs/driver/azblob"
	gcsdriver "github.com/jjang-go/oss/pkg/ossfs/driver/gcs"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/s3"
	"github.com/jjang-go/oss/test/testutil"
)

type GCSIntegrationSuite struct {
	suite.Suite
	ctx          context.Context
	runID        string
	endpoint     string
	bucket       string
	gcsStore     *gcsdriver.Store
	minioStore   ossfs.Store
	azStore      *azdriver.Store
	minioCfg     targetCfg
	azEndpoint   string
	azContainer  string
}

func TestGCSIntegrationSuite(t *testing.T) {
	suite.Run(t, new(GCSIntegrationSuite))
}

func (s *GCSIntegrationSuite) SetupSuite() {
	s.ctx = context.Background()
	s.runID = fmt.Sprintf("gcsrun-%d", time.Now().UnixNano())
	s.endpoint = envOr("OSS_INT_GCS_ENDPOINT", "http://127.0.0.1:19300")
	s.bucket = envOr("OSS_INT_GCS_BUCKET", "oss-test-gcs")
	projectID := envOr("OSS_INT_GCS_PROJECT", "oss-local-test")

	s.ensureGCSBucket(s.endpoint, projectID, s.bucket)

	store, err := ossfs.Open(s.ctx, ossfs.DriverConfig{
		Driver:   "gcs",
		Bucket:   s.bucket,
		Endpoint: s.endpoint,
		Auth:     ossfs.AuthConfig{Mode: "native"},
		PartSize: ossfs.MinPartSize,
		Extra:    map[string]any{"gcpProject": projectID, "withoutAuth": true},
	})
	s.Require().NoError(err)
	s.gcsStore = store.(*gcsdriver.Store)

	// 실행 순서 의존성 없이 이기종 통합 테스트를 수행하도록 MinIO·Azurite 버킷/컨테이너도 함께 준비한다.
	s.minioCfg = targetCfg{
		name:      "minio",
		driver:    envOr("OSS_INT_SRC_DRIVER", "s3-compat"),
		endpoint:  envOr("OSS_INT_SRC_ENDPOINT", "http://127.0.0.1:19000"),
		region:    envOr("OSS_INT_SRC_REGION", "us-east-1"),
		bucket:    envOr("OSS_INT_SRC_BUCKET", "oss-test-minio"),
		accessKey: envOr("OSS_INT_SRC_ACCESS_KEY", "minioadmin"),
		secretKey: envOr("OSS_INT_SRC_SECRET_KEY", "minioadmin123"),
	}
	s.ensureMinIOBucket(s.minioCfg)
	s.minioStore, err = ossfs.Open(s.ctx, ossfs.DriverConfig{
		Driver:   s.minioCfg.driver,
		Bucket:   s.minioCfg.bucket,
		Region:   s.minioCfg.region,
		Endpoint: s.minioCfg.endpoint,
		Auth: ossfs.AuthConfig{
			Mode:      "static",
			AccessKey: s.minioCfg.accessKey,
			SecretKey: s.minioCfg.secretKey,
		},
		PartSize: ossfs.MinPartSize,
	})
	s.Require().NoError(err)

	s.azEndpoint = envOr("OSS_INT_AZ_ENDPOINT", "http://127.0.0.1:19200/devstoreaccount1")
	azAccount := envOr("OSS_INT_AZ_ACCOUNT_NAME", "devstoreaccount1")
	azKey := envOr("OSS_INT_AZ_ACCOUNT_KEY", defaultAzuriteAccountKey)
	s.azContainer = envOr("OSS_INT_AZ_CONTAINER", "oss-test-az-src")

	cred, err := azblob.NewSharedKeyCredential(azAccount, azKey)
	s.Require().NoError(err)
	svc, err := service.NewClientWithSharedKeyCredential(s.azEndpoint, cred, nil)
	s.Require().NoError(err)
	s.ensureAzContainer(svc, s.azContainer)

	s.azStore, err = azdriver.NewWithServiceClient(svc, azdriver.Options{
		Container:   s.azContainer,
		AccountName: azAccount,
		PartSize:    ossfs.MinPartSize,
		SharedKey:   cred,
	})
	s.Require().NoError(err)
}

func (s *GCSIntegrationSuite) TearDownSuite() {
	for _, store := range []ossfs.Store{s.gcsStore, s.minioStore, s.azStore} {
		if store == nil {
			continue
		}
		page, err := store.List(s.ctx, ossfs.ListOptions{Prefix: s.runID + "/", Recursive: true})
		if err == nil {
			keys := make([]string, 0, len(page.Objects))
			for _, obj := range page.Objects {
				keys = append(keys, obj.Key)
			}
			if bd, ok := ossfs.AsBatchDeleter(store); ok && len(keys) > 0 {
				_, _ = bd.DeleteBatch(s.ctx, keys)
			} else {
				for _, k := range keys {
					_ = store.Delete(s.ctx, k)
				}
			}
		}
		_ = store.Close()
	}
}

func (s *GCSIntegrationSuite) ensureGCSBucket(endpoint, projectID, bucketName string) {
	ep := strings.TrimRight(endpoint, "/") + "/storage/v1/"
	client, err := storage.NewClient(s.ctx, option.WithEndpoint(ep), option.WithoutAuthentication())
	s.Require().NoError(err)
	defer client.Close()

	deadline := time.Now().Add(45 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		err = client.Bucket(bucketName).Create(s.ctx, projectID, nil)
		if err == nil || strings.Contains(err.Error(), "already") || strings.Contains(err.Error(), "409") {
			return
		}
		lastErr = err
		time.Sleep(1 * time.Second)
	}
	s.Require().NoError(lastErr, "failed to create fake-gcs bucket %s", bucketName)
}

func (s *GCSIntegrationSuite) ensureMinIOBucket(cfg targetCfg) {
	awsCfg, err := awsconfig.LoadDefaultConfig(s.ctx,
		awsconfig.WithRegion(cfg.region),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(cfg.accessKey, cfg.secretKey, "")),
	)
	s.Require().NoError(err)
	client := awss3.NewFromConfig(awsCfg, func(o *awss3.Options) {
		if cfg.endpoint != "" {
			o.BaseEndpoint = aws.String(cfg.endpoint)
		}
		o.UsePathStyle = true
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	})
	deadline := time.Now().Add(45 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		_, err = client.CreateBucket(s.ctx, &awss3.CreateBucketInput{Bucket: aws.String(cfg.bucket)})
		if err == nil || strings.Contains(err.Error(), "BucketAlreadyOwnedByYou") || strings.Contains(err.Error(), "BucketAlreadyExists") {
			return
		}
		lastErr = err
		time.Sleep(1 * time.Second)
	}
	s.Require().NoError(lastErr)
}

func (s *GCSIntegrationSuite) ensureAzContainer(svc *service.Client, name string) {
	cc := svc.NewContainerClient(name)
	deadline := time.Now().Add(45 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		_, err := cc.Create(s.ctx, nil)
		if err == nil || bloberror.HasCode(err, bloberror.ContainerAlreadyExists) {
			return
		}
		lastErr = err
		time.Sleep(1 * time.Second)
	}
	s.Require().NoError(lastErr)
}

func (s *GCSIntegrationSuite) verifyDirChecksums(files []testutil.GeneratedFile, dir string) {
	for _, f := range files {
		p := filepath.Join(dir, filepath.FromSlash(f.RelPath))
		data, err := os.ReadFile(p)
		s.Require().NoError(err)
		sum := sha256.Sum256(data)
		s.Equal(f.SHA256, hex.EncodeToString(sum[:]), "sha256 mismatch for %s", f.RelPath)
	}
}

func (s *GCSIntegrationSuite) TestGCSUploadDownloadIncrementalSkipAndWebDAV() {
	srcDir := s.T().TempDir()
	files := testutil.GenerateDataset(s.T(), srcDir, 8001, testutil.DatasetOptions{
		JSONCount:     2,
		CSVCount:      1,
		TextCount:     1,
		BinaryCount:   1,
		LargeFileSize: ossfs.MinPartSize + 1024*1024, // 6 MiB
	})
	totalBytes := testutil.TotalBytes(files)
	prefix := s.runID + "/gcs-sync"
	syncer := ossfs.NewSyncer(s.gcsStore)
	opts := ossfs.SyncOptions{PartSize: ossfs.MinPartSize, Concurrency: 4}

	r1, err := syncer.UploadDir(s.ctx, srcDir, prefix, opts)
	s.Require().NoError(err)
	s.Equal(len(files), r1.Uploaded)
	s.Equal(totalBytes, r1.BytesTransferred)

	// 2차 업로드: 전송 0바이트, 전량 스킵
	r2, err := syncer.UploadDir(s.ctx, srcDir, prefix, opts)
	s.Require().NoError(err)
	s.Equal(0, r2.Uploaded)
	s.Equal(len(files), r2.Skipped)
	s.Equal(int64(0), r2.BytesTransferred)

	dstDir := s.T().TempDir()
	d1, err := syncer.DownloadDir(s.ctx, prefix, dstDir, opts)
	s.Require().NoError(err)
	s.Equal(len(files), d1.Downloaded)
	s.verifyDirChecksums(files, dstDir)

	// WebDAV 마운트 스모크 검증
	vfs, err := mount.NewVFS(s.gcsStore, mount.Options{Prefix: s.runID + "/gcs-webdav/", CacheMode: "writes"})
	s.Require().NoError(err)
	defer vfs.Close(s.ctx)

	ts := httptest.NewServer(mount.NewWebDAVHandler(vfs))
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/gcs.txt", strings.NewReader("hello gcs webdav"))
	res, err := http.DefaultClient.Do(req)
	s.Require().NoError(err)
	s.Contains([]int{http.StatusCreated, http.StatusNoContent}, res.StatusCode)
	_ = res.Body.Close()

	res, err = http.Get(ts.URL + "/gcs.txt")
	s.Require().NoError(err)
	got, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	s.Equal("hello gcs webdav", string(got))

	req, _ = http.NewRequest("PROPFIND", ts.URL+"/", nil)
	req.Header.Set("Depth", "1")
	res, err = http.DefaultClient.Do(req)
	s.Require().NoError(err)
	pfBody, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	s.Equal(http.StatusMultiStatus, res.StatusCode)
	s.Contains(string(pfBody), "gcs.txt")

	req, _ = http.NewRequest(http.MethodDelete, ts.URL+"/gcs.txt", nil)
	res, err = http.DefaultClient.Do(req)
	s.Require().NoError(err)
	s.Equal(http.StatusNoContent, res.StatusCode)
	_ = res.Body.Close()
}

type countingGCSGetStore struct {
	*gcsdriver.Store
	getCalls atomic.Int32
}

func (c *countingGCSGetStore) Unwrap() ossfs.Store { return c.Store }
func (c *countingGCSGetStore) Get(ctx context.Context, key string, opts ossfs.GetOptions) (io.ReadCloser, ossfs.ObjectInfo, error) {
	c.getCalls.Add(1)
	return c.Store.Get(ctx, key, opts)
}

func (s *GCSIntegrationSuite) TestGCSServerSideCopyAndParallelCompositeMultipart() {
	// 1. 서버사이드 복사 (로컬 Get 0회)
	srcPrefix := s.runID + "/ssc-src/"
	dstPrefix := s.runID + "/ssc-dst/"
	_, err := s.gcsStore.Put(s.ctx, srcPrefix+"item.txt", strings.NewReader("gcs server-side copy"), ossfs.PutOptions{ContentType: "text/plain"})
	s.Require().NoError(err)

	counted := &countingGCSGetStore{Store: s.gcsStore}
	ep := migrate.Endpoint{Name: "gcs", Driver: "gcs", Bucket: s.bucket, EndpointURL: s.endpoint, Store: counted}
	rep, err := migrate.NewEngine().Run(s.ctx, ep, ep, srcPrefix, dstPrefix, migrate.Options{StrategyName: "auto"})
	s.Require().NoError(err)
	s.Equal("server-side", rep.Strategy)
	s.False(rep.RelaysThroughLocal)
	s.Equal(int32(0), counted.getCalls.Load())

	rc, _, err := s.gcsStore.Get(s.ctx, dstPrefix+"item.txt", ossfs.GetOptions{RangeEnd: -1})
	s.Require().NoError(err)
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	s.Equal("gcs server-side copy", string(got))

	// 2. Compose 기반 MultipartUploader (역순 업로드 + 임시 컴포넌트 정리 + AbortMultipart 정리)
	mp, ok := ossfs.AsMultipartUploader(s.gcsStore)
	s.Require().True(ok)
	p1 := []byte("part-one-")
	p2 := []byte("part-two-")
	p3 := []byte("part-three")
	full := append(append(append([]byte(nil), p1...), p2...), p3...)
	wantSHA := sha256.Sum256(full)

	targetKey := s.runID + "/mp/composed.txt"
	uid, err := mp.CreateMultipart(s.ctx, targetKey, ossfs.MultipartInitOptions{
		ContentType:    "text/plain",
		ChecksumSHA256: hex.EncodeToString(wantSHA[:]),
	})
	s.Require().NoError(err)

	cp2, err := mp.UploadPart(s.ctx, targetKey, uid, 2, bytes.NewReader(p2), int64(len(p2)), "")
	s.Require().NoError(err)
	cp3, err := mp.UploadPart(s.ctx, targetKey, uid, 3, bytes.NewReader(p3), int64(len(p3)), "")
	s.Require().NoError(err)
	cp1, err := mp.UploadPart(s.ctx, targetKey, uid, 1, bytes.NewReader(p1), int64(len(p1)), "")
	s.Require().NoError(err)

	info, err := mp.CompleteMultipart(s.ctx, targetKey, uid, []ossfs.CompletedPart{cp2, cp3, cp1}, ossfs.MultipartInitOptions{})
	s.Require().NoError(err)
	s.Equal(3, info.MultipartPartCount)

	rc, _, err = s.gcsStore.Get(s.ctx, targetKey, ossfs.GetOptions{RangeEnd: -1})
	s.Require().NoError(err)
	gotComp, _ := io.ReadAll(rc)
	_ = rc.Close()
	s.Equal(full, gotComp)

	leftover, err := s.gcsStore.List(s.ctx, ossfs.ListOptions{Prefix: ".oss-tmp/multipart/" + uid + "/", Recursive: true})
	s.Require().NoError(err)
	s.Empty(leftover.Objects)

	// AbortMultipart 잔여 컴포넌트 삭제 검증
	abortKey := s.runID + "/mp/aborted.txt"
	uid2, err := mp.CreateMultipart(s.ctx, abortKey, ossfs.MultipartInitOptions{})
	s.Require().NoError(err)
	_, err = mp.UploadPart(s.ctx, abortKey, uid2, 1, bytes.NewReader(p1), int64(len(p1)), "")
	s.Require().NoError(err)
	s.Require().NoError(mp.AbortMultipart(s.ctx, abortKey, uid2))

	leftover2, err := s.gcsStore.List(s.ctx, ossfs.ListOptions{Prefix: ".oss-tmp/multipart/" + uid2 + "/", Recursive: true})
	s.Require().NoError(err)
	s.Empty(leftover2.Objects)
}

func (s *GCSIntegrationSuite) TestMigrateMinIOAndAzuriteToGCSAndReverse() {
	srcDir := s.T().TempDir()
	files := testutil.GenerateDataset(s.T(), srcDir, 9009, testutil.DatasetOptions{
		JSONCount:     1,
		CSVCount:      1,
		BinaryCount:   1,
		LargeFileSize: 16 * 1024 * 1024, // 16 MiB (4파트 병렬 Range → GCS Compose / Azurite StageBlock)
	})
	totalBytes := testutil.TotalBytes(files)

	minioPrefix := s.runID + "/x-minio/"
	gcsFromMinIO := s.runID + "/x-gcs-from-minio/"
	azPrefix := s.runID + "/x-az/"
	gcsFromAz := s.runID + "/x-gcs-from-az/"
	backMinIO := s.runID + "/x-back-minio/"

	_, err := ossfs.NewSyncer(s.minioStore).UploadDir(s.ctx, srcDir, minioPrefix, ossfs.SyncOptions{PartSize: ossfs.MinPartSize, Concurrency: 4})
	s.Require().NoError(err)

	eng := migrate.NewEngine()
	mOpts := migrate.Options{
		StrategyName:    "auto",
		PartSize:        ossfs.MinPartSize,
		Concurrency:     4,
		PartConcurrency: 4,
	}
	minioEP := migrate.Endpoint{Name: "minio", Driver: s.minioCfg.driver, Bucket: s.minioCfg.bucket, EndpointURL: s.minioCfg.endpoint, Store: s.minioStore}
	gcsEP := migrate.Endpoint{Name: "gcs", Driver: "gcs", Bucket: s.bucket, EndpointURL: s.endpoint, Store: s.gcsStore}
	azEP := migrate.Endpoint{Name: "az", Driver: "azblob", Bucket: s.azContainer, EndpointURL: s.azEndpoint, Store: s.azStore}

	// MinIO -> GCS
	r1, err := eng.Run(s.ctx, minioEP, gcsEP, minioPrefix, gcsFromMinIO, mOpts)
	s.Require().NoError(err)
	s.Equal(len(files), r1.Migrated)
	s.Equal(totalBytes, r1.BytesTransferred)

	// 재실행 0바이트 스킵
	rSkip, err := eng.Run(s.ctx, minioEP, gcsEP, minioPrefix, gcsFromMinIO, mOpts)
	s.Require().NoError(err)
	s.Equal(0, rSkip.Migrated)
	s.Equal(len(files), rSkip.Skipped)
	s.Equal(int64(0), rSkip.BytesTransferred)

	// GCS -> Azurite
	r2, err := eng.Run(s.ctx, gcsEP, azEP, gcsFromMinIO, azPrefix, mOpts)
	s.Require().NoError(err)
	s.Equal(len(files), r2.Migrated)

	// Azurite -> GCS -> MinIO
	r3, err := eng.Run(s.ctx, azEP, gcsEP, azPrefix, gcsFromAz, mOpts)
	s.Require().NoError(err)
	s.Equal(len(files), r3.Migrated)

	r4, err := eng.Run(s.ctx, gcsEP, minioEP, gcsFromAz, backMinIO, mOpts)
	s.Require().NoError(err)
	s.Equal(len(files), r4.Migrated)

	verifyDir := s.T().TempDir()
	_, err = ossfs.NewSyncer(s.minioStore).DownloadDir(s.ctx, backMinIO, verifyDir, ossfs.SyncOptions{PartSize: ossfs.MinPartSize})
	s.Require().NoError(err)
	s.verifyDirChecksums(files, verifyDir)
}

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

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/service"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/suite"

	"github.com/jjang-go/oss/internal/migrate"
	"github.com/jjang-go/oss/internal/mount"
	"github.com/jjang-go/oss/pkg/ossfs"
	azdriver "github.com/jjang-go/oss/pkg/ossfs/driver/azblob"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/s3"
	"github.com/jjang-go/oss/test/testutil"
)

// Microsoft가 Azurite 로컬 에뮬레이터용으로 공개 문서화한 개발 계정 기본 키다.
const defaultAzuriteAccountKey = "Eby8vdM02xNOcqFlqUwJPLlmEtlCDXJ1OUzFT50uSRZ6IFsuFq2UVErCz4I6tq/K1SZFPTOtr/KBHBeksoGMGw==" // gitleaks:allow

type AzBlobIntegrationSuite struct {
	suite.Suite
	ctx          context.Context
	runID        string
	endpoint     string
	accountName  string
	accountKey   string
	srcContainer string
	dstContainer string
	srcStore     *azdriver.Store
	dstStore     *azdriver.Store
	minioStore   ossfs.Store
	minioCfg     targetCfg
}

func TestAzBlobIntegrationSuite(t *testing.T) {
	suite.Run(t, new(AzBlobIntegrationSuite))
}

func (s *AzBlobIntegrationSuite) SetupSuite() {
	s.ctx = context.Background()
	s.runID = fmt.Sprintf("azrun-%d", time.Now().UnixNano())
	s.endpoint = envOr("OSS_INT_AZ_ENDPOINT", "http://127.0.0.1:19200/devstoreaccount1")
	s.accountName = envOr("OSS_INT_AZ_ACCOUNT_NAME", "devstoreaccount1")
	s.accountKey = envOr("OSS_INT_AZ_ACCOUNT_KEY", defaultAzuriteAccountKey)
	s.srcContainer = envOr("OSS_INT_AZ_CONTAINER", "oss-test-az-src")
	s.dstContainer = envOr("OSS_INT_AZ_DST_CONTAINER", "oss-test-az-dst")

	cred, err := azblob.NewSharedKeyCredential(s.accountName, s.accountKey)
	s.Require().NoError(err)
	svcClient, err := service.NewClientWithSharedKeyCredential(s.endpoint, cred, nil)
	s.Require().NoError(err)

	s.ensureContainer(svcClient, s.srcContainer)
	s.ensureContainer(svcClient, s.dstContainer)

	s.srcStore, err = azdriver.NewWithServiceClient(svcClient, azdriver.Options{
		Container:        s.srcContainer,
		AccountName:      s.accountName,
		PartSize:         ossfs.MinPartSize,
		URLCopyThreshold: ossfs.MinPartSize, // 5 MiB 초과 파일은 StageBlockFromURL 경로 강제 검증
		SharedKey:        cred,
	})
	s.Require().NoError(err)

	s.dstStore, err = azdriver.NewWithServiceClient(svcClient, azdriver.Options{
		Container:        s.dstContainer,
		AccountName:      s.accountName,
		PartSize:         ossfs.MinPartSize,
		URLCopyThreshold: ossfs.MinPartSize,
		SharedKey:        cred,
	})
	s.Require().NoError(err)

	// 이기종 MinIO ↔ Azurite 테스트용 MinIO 연결
	s.minioCfg = targetCfg{
		name:      "minio",
		driver:    envOr("OSS_INT_SRC_DRIVER", "s3-compat"),
		endpoint:  envOr("OSS_INT_SRC_ENDPOINT", "http://127.0.0.1:19000"),
		region:    envOr("OSS_INT_SRC_REGION", "us-east-1"),
		bucket:    envOr("OSS_INT_SRC_BUCKET", "oss-test-minio"),
		accessKey: envOr("OSS_INT_SRC_ACCESS_KEY", "minioadmin"),
		secretKey: envOr("OSS_INT_SRC_SECRET_KEY", "minioadmin123"),
	}
	// TestAzBlobIntegrationSuite가 TestS3IntegrationSuite보다 먼저 실행될 수 있으므로 버킷 생성을 보장한다.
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
}

func (s *AzBlobIntegrationSuite) TearDownSuite() {
	for _, store := range []ossfs.Store{s.srcStore, s.dstStore, s.minioStore} {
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

func (s *AzBlobIntegrationSuite) ensureContainer(svc *service.Client, name string) {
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
	s.Require().NoError(lastErr, "failed to prepare azurite container %s", name)
}

func (s *AzBlobIntegrationSuite) ensureMinIOBucket(cfg targetCfg) {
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
	s.Require().NoError(lastErr, "failed to prepare bucket %s on %s", cfg.bucket, cfg.endpoint)
}

func (s *AzBlobIntegrationSuite) verifyDirChecksums(files []testutil.GeneratedFile, dir string) {
	for _, f := range files {
		p := filepath.Join(dir, filepath.FromSlash(f.RelPath))
		data, err := os.ReadFile(p)
		s.Require().NoError(err)
		sum := sha256.Sum256(data)
		s.Equal(f.SHA256, hex.EncodeToString(sum[:]), "sha256 mismatch for %s", f.RelPath)
	}
}

func (s *AzBlobIntegrationSuite) TestAzuriteUploadDownloadSkipAndWebDAV() {
	srcDir := s.T().TempDir()
	files := testutil.GenerateDataset(s.T(), srcDir, 6001, testutil.DatasetOptions{
		JSONCount:     2,
		CSVCount:      1,
		TextCount:     1,
		BinaryCount:   1,
		LargeFileSize: ossfs.MinPartSize + 1024*1024, // 6 MiB Block 멀티파트 업로드
	})
	totalBytes := testutil.TotalBytes(files)
	prefix := s.runID + "/az-sync"
	syncer := ossfs.NewSyncer(s.srcStore)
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

	// 다운로드 및 SHA-256 검증
	dstDir := s.T().TempDir()
	d1, err := syncer.DownloadDir(s.ctx, prefix, dstDir, opts)
	s.Require().NoError(err)
	s.Equal(len(files), d1.Downloaded)
	s.verifyDirChecksums(files, dstDir)

	// WebDAV 마운트 스모크 검증
	vfs, err := mount.NewVFS(s.srcStore, mount.Options{Prefix: s.runID + "/az-webdav/", CacheMode: "writes"})
	s.Require().NoError(err)
	defer vfs.Close(s.ctx)

	ts := httptest.NewServer(mount.NewWebDAVHandler(vfs))
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/az.txt", strings.NewReader("hello azurite webdav"))
	res, err := http.DefaultClient.Do(req)
	s.Require().NoError(err)
	s.Contains([]int{http.StatusCreated, http.StatusNoContent}, res.StatusCode)
	_ = res.Body.Close()

	res, err = http.Get(ts.URL + "/az.txt")
	s.Require().NoError(err)
	got, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	s.Equal("hello azurite webdav", string(got))

	req, _ = http.NewRequest("PROPFIND", ts.URL+"/", nil)
	req.Header.Set("Depth", "1")
	res, err = http.DefaultClient.Do(req)
	s.Require().NoError(err)
	pfBody, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	s.Equal(http.StatusMultiStatus, res.StatusCode)
	s.Contains(string(pfBody), "az.txt")

	req, _ = http.NewRequest(http.MethodDelete, ts.URL+"/az.txt", nil)
	res, err = http.DefaultClient.Do(req)
	s.Require().NoError(err)
	s.Equal(http.StatusNoContent, res.StatusCode)
	_ = res.Body.Close()
}

type countingAzGetStore struct {
	*azdriver.Store
	getCalls atomic.Int32
}

func (c *countingAzGetStore) Unwrap() ossfs.Store { return c.Store }
func (c *countingAzGetStore) Get(ctx context.Context, key string, opts ossfs.GetOptions) (io.ReadCloser, ossfs.ObjectInfo, error) {
	c.getCalls.Add(1)
	return c.Store.Get(ctx, key, opts)
}

func (s *AzBlobIntegrationSuite) TestAzuriteURLPullSingleAndChunked() {
	srcPrefix := s.runID + "/pull-src/"
	dstPrefix := s.runID + "/pull-dst/"

	smallData := []byte("single UploadBlobFromURL on azurite")
	largeData := bytes.Repeat([]byte("CHUNKED-URL-COPY"), (6*1024*1024)/16) // 6 MiB (> 5 MiB threshold -> StageBlockFromURL)
	smallSHA := sha256.Sum256(smallData)
	largeSHA := sha256.Sum256(largeData)

	_, err := s.srcStore.Put(s.ctx, srcPrefix+"small.txt", bytes.NewReader(smallData), ossfs.PutOptions{
		ContentType:    "text/plain",
		ChecksumSHA256: hex.EncodeToString(smallSHA[:]),
	})
	s.Require().NoError(err)
	_, err = s.srcStore.Put(s.ctx, srcPrefix+"large.bin", bytes.NewReader(largeData), ossfs.PutOptions{
		ContentType:    "application/octet-stream",
		ChecksumSHA256: hex.EncodeToString(largeSHA[:]),
	})
	s.Require().NoError(err)

	countedSrc := &countingAzGetStore{Store: s.srcStore}
	eng := migrate.NewEngine()
	// 동일 계정·엔드포인트는 auto 모드에서 server-side가 선택되며(내부적으로 CopyFromURL 호출),
	// 여기서는 URLPullStrategy(Presigner + URLCopier) 경로를 직접 검증한다.
	rep, err := eng.Run(s.ctx,
		migrate.Endpoint{Name: "az-src", Driver: "azblob", Bucket: s.srcContainer, EndpointURL: s.endpoint, Store: countedSrc},
		migrate.Endpoint{Name: "az-dst", Driver: "azblob", Bucket: s.dstContainer, EndpointURL: s.endpoint, Store: s.dstStore},
		srcPrefix, dstPrefix,
		migrate.Options{StrategyName: "url-pull"},
	)
	s.Require().NoError(err)
	s.Equal("url-pull", rep.Strategy)
	s.False(rep.RelaysThroughLocal)
	s.Equal(2, rep.Migrated)
	// 로컬 프로세스의 Get 호출은 0회여야 한다.
	s.Equal(int32(0), countedSrc.getCalls.Load())

	// 복사된 결과 무결성 검증
	rc1, _, err := s.dstStore.Get(s.ctx, dstPrefix+"small.txt", ossfs.GetOptions{RangeEnd: -1})
	s.Require().NoError(err)
	gotSmall, _ := io.ReadAll(rc1)
	_ = rc1.Close()
	s.Equal(smallData, gotSmall)

	rc2, _, err := s.dstStore.Get(s.ctx, dstPrefix+"large.bin", ossfs.GetOptions{RangeEnd: -1})
	s.Require().NoError(err)
	gotLarge, _ := io.ReadAll(rc2)
	_ = rc2.Close()
	gotLargeSHA := sha256.Sum256(gotLarge)
	s.Equal(hex.EncodeToString(largeSHA[:]), hex.EncodeToString(gotLargeSHA[:]))
}

func (s *AzBlobIntegrationSuite) TestMigrateMinIOToAzuriteAndReverse() {
	srcDir := s.T().TempDir()
	files := testutil.GenerateDataset(s.T(), srcDir, 7007, testutil.DatasetOptions{
		JSONCount:     2,
		CSVCount:      1,
		BinaryCount:   1,
		LargeFileSize: 16 * 1024 * 1024, // 16 MiB (4파트 병렬 Range → Azure StageBlock)
	})
	totalBytes := testutil.TotalBytes(files)

	minioPrefix := s.runID + "/m2a-minio/"
	azPrefix := s.runID + "/m2a-az/"
	backPrefix := s.runID + "/m2a-back/"

	_, err := ossfs.NewSyncer(s.minioStore).UploadDir(s.ctx, srcDir, minioPrefix, ossfs.SyncOptions{PartSize: ossfs.MinPartSize, Concurrency: 4})
	s.Require().NoError(err)

	eng := migrate.NewEngine()
	minioEP := migrate.Endpoint{Name: "minio", Driver: s.minioCfg.driver, Bucket: s.minioCfg.bucket, EndpointURL: s.minioCfg.endpoint, Store: s.minioStore}
	azEP := migrate.Endpoint{Name: "az", Driver: "azblob", Bucket: s.srcContainer, EndpointURL: s.endpoint, Store: s.srcStore}

	// Azurite 에뮬레이터는 외부 컨테이너(MinIO) URL Pull을 제한하므로 stream 병렬 Range 전략으로 양방향 검증한다.
	r1, err := eng.Run(s.ctx, minioEP, azEP, minioPrefix, azPrefix, migrate.Options{
		StrategyName:    "stream",
		PartSize:        ossfs.MinPartSize,
		Concurrency:     4,
		PartConcurrency: 4,
	})
	s.Require().NoError(err)
	s.Equal(len(files), r1.Migrated)
	s.Equal(totalBytes, r1.BytesTransferred)

	// 재실행 시 0바이트 스킵 검증
	r2, err := eng.Run(s.ctx, minioEP, azEP, minioPrefix, azPrefix, migrate.Options{
		StrategyName:    "stream",
		PartSize:        ossfs.MinPartSize,
		Concurrency:     4,
		PartConcurrency: 4,
	})
	s.Require().NoError(err)
	s.Equal(0, r2.Migrated)
	s.Equal(len(files), r2.Skipped)
	s.Equal(int64(0), r2.BytesTransferred)

	// Azurite -> MinIO 역방향 (auto 모드가 stream 자동 선택)
	rev, err := eng.Run(s.ctx, azEP, minioEP, azPrefix, backPrefix, migrate.Options{
		StrategyName:    "auto",
		PartSize:        ossfs.MinPartSize,
		Concurrency:     4,
		PartConcurrency: 4,
	})
	s.Require().NoError(err)
	s.Equal("stream", rev.Strategy)
	s.Equal(len(files), rev.Migrated)

	verifyDir := s.T().TempDir()
	_, err = ossfs.NewSyncer(s.minioStore).DownloadDir(s.ctx, backPrefix, verifyDir, ossfs.SyncOptions{PartSize: ossfs.MinPartSize})
	s.Require().NoError(err)
	s.verifyDirChecksums(files, verifyDir)
}

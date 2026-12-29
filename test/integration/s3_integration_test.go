//go:build integration

// Package integration은 실제 MinIO, RustFS(또는 환경 변수로 주입한 CSP 버킷)를 대상으로
// 업로드·다운로드·증분 스킵·상호 마이그레이션·서버사이드 복사·WebDAV 마운트를 검증한다.
package integration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/stretchr/testify/suite"

	"github.com/jjang-go/oss/internal/migrate"
	"github.com/jjang-go/oss/internal/mount"
	"github.com/jjang-go/oss/pkg/ossfs"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/s3"
	"github.com/jjang-go/oss/test/testutil"
)

type targetCfg struct {
	name      string
	driver    string
	endpoint  string
	region    string
	bucket    string
	accessKey string
	secretKey string
}

type S3IntegrationSuite struct {
	suite.Suite
	ctx      context.Context
	runID    string
	minioCfg targetCfg
	rustCfg  targetCfg
	minio    ossfs.Store
	rustfs   ossfs.Store
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func TestS3IntegrationSuite(t *testing.T) {
	suite.Run(t, new(S3IntegrationSuite))
}

func (s *S3IntegrationSuite) SetupSuite() {
	s.ctx = context.Background()
	s.runID = fmt.Sprintf("run-%d", time.Now().UnixNano())

	// 환경 변수로 실제 CSP 엔드포인트·자격 증명을 넘기면 같은 스위트를 그대로 재실행할 수 있다.
	s.minioCfg = targetCfg{
		name:      "minio",
		driver:    envOr("OSS_INT_SRC_DRIVER", "s3-compat"),
		endpoint:  envOr("OSS_INT_SRC_ENDPOINT", "http://127.0.0.1:19000"),
		region:    envOr("OSS_INT_SRC_REGION", "us-east-1"),
		bucket:    envOr("OSS_INT_SRC_BUCKET", "oss-test-minio"),
		accessKey: envOr("OSS_INT_SRC_ACCESS_KEY", "minioadmin"),
		secretKey: envOr("OSS_INT_SRC_SECRET_KEY", "minioadmin123"),
	}
	s.rustCfg = targetCfg{
		name:      "rustfs",
		driver:    envOr("OSS_INT_DST_DRIVER", "s3-compat"),
		endpoint:  envOr("OSS_INT_DST_ENDPOINT", "http://127.0.0.1:19100"),
		region:    envOr("OSS_INT_DST_REGION", "us-east-1"),
		bucket:    envOr("OSS_INT_DST_BUCKET", "oss-test-rustfs"),
		accessKey: envOr("OSS_INT_DST_ACCESS_KEY", "rustfsadmin"),
		secretKey: envOr("OSS_INT_DST_SECRET_KEY", "rustfsadmin123"),
	}

	s.ensureBucket(s.minioCfg)
	s.ensureBucket(s.rustCfg)

	var err error
	s.minio, err = s.openStore(s.minioCfg)
	s.Require().NoError(err)
	s.rustfs, err = s.openStore(s.rustCfg)
	s.Require().NoError(err)
}

func (s *S3IntegrationSuite) TearDownSuite() {
	for _, store := range []ossfs.Store{s.minio, s.rustfs} {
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

func (s *S3IntegrationSuite) openStore(cfg targetCfg) (ossfs.Store, error) {
	return ossfs.Open(s.ctx, ossfs.DriverConfig{
		Driver:   cfg.driver,
		Bucket:   cfg.bucket,
		Region:   cfg.region,
		Endpoint: cfg.endpoint,
		Auth: ossfs.AuthConfig{
			Mode:      "static",
			AccessKey: cfg.accessKey,
			SecretKey: cfg.secretKey,
		},
		PartSize: ossfs.MinPartSize,
	})
}

func (s *S3IntegrationSuite) ensureBucket(cfg targetCfg) {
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
		_, err = client.CreateBucket(s.ctx, &awss3.CreateBucketInput{
			Bucket: aws.String(cfg.bucket),
		})
		if err == nil {
			return
		}
		var owned *types.BucketAlreadyOwnedByYou
		var exists *types.BucketAlreadyExists
		if errors.As(err, &owned) || errors.As(err, &exists) ||
			strings.Contains(err.Error(), "BucketAlreadyOwnedByYou") ||
			strings.Contains(err.Error(), "BucketAlreadyExists") {
			return
		}
		lastErr = err
		time.Sleep(1 * time.Second)
	}
	s.Require().NoError(lastErr, "failed to prepare bucket %s on %s", cfg.bucket, cfg.endpoint)
}

func (s *S3IntegrationSuite) verifyDirChecksums(files []testutil.GeneratedFile, dir string) {
	for _, f := range files {
		p := filepath.Join(dir, filepath.FromSlash(f.RelPath))
		data, err := os.ReadFile(p)
		s.Require().NoError(err, "missing downloaded file %s", f.RelPath)
		sum := sha256.Sum256(data)
		s.Equal(f.SHA256, hex.EncodeToString(sum[:]), "sha256 mismatch for %s", f.RelPath)
	}
}

func (s *S3IntegrationSuite) runUploadDownloadCycle(name string, store ossfs.Store, seed uint64) {
	srcDir := s.T().TempDir()
	files := testutil.GenerateDataset(s.T(), srcDir, seed, testutil.DatasetOptions{
		JSONCount:     2,
		CSVCount:      2,
		TextCount:     2,
		BinaryCount:   2,
		LargeFileSize: ossfs.MinPartSize + 1024*1024, // 6 MiB: 실제 멀티파트 업로드 검증
	})
	totalBytes := testutil.TotalBytes(files)
	prefix := fmt.Sprintf("%s/%s", s.runID, name)
	syncer := ossfs.NewSyncer(store)
	opts := ossfs.SyncOptions{PartSize: ossfs.MinPartSize, Concurrency: 4}

	// 1차 업로드
	r1, err := syncer.UploadDir(s.ctx, srcDir, prefix, opts)
	s.Require().NoError(err)
	s.Equal(len(files), r1.Uploaded)
	s.Equal(0, r1.Skipped)
	s.Equal(totalBytes, r1.BytesTransferred)

	// 2차 업로드: 전송 0바이트, 전량 스킵 확인
	r2, err := syncer.UploadDir(s.ctx, srcDir, prefix, opts)
	s.Require().NoError(err)
	s.Equal(0, r2.Uploaded)
	s.Equal(len(files), r2.Skipped)
	s.Equal(int64(0), r2.BytesTransferred)
	s.Equal(totalBytes, r2.BytesSaved)

	// 다운로드 및 SHA-256 검증
	dstDir := s.T().TempDir()
	d1, err := syncer.DownloadDir(s.ctx, prefix, dstDir, opts)
	s.Require().NoError(err)
	s.Equal(len(files), d1.Downloaded)
	s.verifyDirChecksums(files, dstDir)

	// 2차 다운로드: 전송 0바이트 확인
	d2, err := syncer.DownloadDir(s.ctx, prefix, dstDir, opts)
	s.Require().NoError(err)
	s.Equal(0, d2.Downloaded)
	s.Equal(len(files), d2.Skipped)
	s.Equal(int64(0), d2.BytesTransferred)
}

func (s *S3IntegrationSuite) TestMinIOUploadDownloadAndIncrementalSkip() {
	s.runUploadDownloadCycle("minio-sync", s.minio, 1001)
}

func (s *S3IntegrationSuite) TestRustFSUploadDownloadAndIncrementalSkip() {
	s.runUploadDownloadCycle("rustfs-sync", s.rustfs, 2002)
}

func (s *S3IntegrationSuite) TestMigrateMinIOToRustFSAndReverse() {
	srcDir := s.T().TempDir()
	files := testutil.GenerateDataset(s.T(), srcDir, 3003, testutil.DatasetOptions{
		JSONCount:     2,
		CSVCount:      1,
		TextCount:     2,
		BinaryCount:   1,
		LargeFileSize: ossfs.MinPartSize + 512*1024, // 5.5 MiB 멀티파트 객체 포함
	})
	totalBytes := testutil.TotalBytes(files)

	minioPrefix := s.runID + "/mig-src/"
	rustPrefix := s.runID + "/mig-rust/"
	backPrefix := s.runID + "/mig-back/"

	// 1. MinIO에 시드 데이터 업로드
	_, err := ossfs.NewSyncer(s.minio).UploadDir(s.ctx, srcDir, minioPrefix, ossfs.SyncOptions{PartSize: ossfs.MinPartSize})
	s.Require().NoError(err)

	eng := migrate.NewEngine()
	minioEP := migrate.Endpoint{
		Name: "minio", Driver: s.minioCfg.driver, Bucket: s.minioCfg.bucket, EndpointURL: s.minioCfg.endpoint, Store: s.minio,
	}
	rustEP := migrate.Endpoint{
		Name: "rustfs", Driver: s.rustCfg.driver, Bucket: s.rustCfg.bucket, EndpointURL: s.rustCfg.endpoint, Store: s.rustfs,
	}

	// 2. MinIO -> RustFS 마이그레이션
	rep1, err := eng.Run(s.ctx, minioEP, rustEP, minioPrefix, rustPrefix, migrate.Options{PartSize: ossfs.MinPartSize, Concurrency: 4})
	s.Require().NoError(err)
	s.Equal("stream", rep1.Strategy)
	s.Equal(len(files), rep1.Migrated)
	s.Equal(totalBytes, rep1.BytesTransferred)

	// 3. 동일 조건 재실행 → 이어받기(전량 스킵)
	rep2, err := eng.Run(s.ctx, minioEP, rustEP, minioPrefix, rustPrefix, migrate.Options{PartSize: ossfs.MinPartSize, Concurrency: 4})
	s.Require().NoError(err)
	s.Equal(0, rep2.Migrated)
	s.Equal(len(files), rep2.Skipped)
	s.Equal(int64(0), rep2.BytesTransferred)
	s.Equal(totalBytes, rep2.BytesSaved)

	// 4. RustFS -> MinIO 역방향 마이그레이션 및 최종 SHA-256 일치 검증
	revRep, err := eng.Run(s.ctx, rustEP, minioEP, rustPrefix, backPrefix, migrate.Options{PartSize: ossfs.MinPartSize, Concurrency: 4})
	s.Require().NoError(err)
	s.Equal(len(files), revRep.Migrated)

	verifyDir := s.T().TempDir()
	_, err = ossfs.NewSyncer(s.minio).DownloadDir(s.ctx, backPrefix, verifyDir, ossfs.SyncOptions{PartSize: ossfs.MinPartSize})
	s.Require().NoError(err)
	s.verifyDirChecksums(files, verifyDir)
}

func (s *S3IntegrationSuite) TestMinIOServerSideCopy() {
	srcPrefix := s.runID + "/ssc-src/"
	dstPrefix := s.runID + "/ssc-dst/"
	srcKey := srcPrefix + "payload.txt"
	content := "server side copy on real minio"

	_, err := s.minio.Put(s.ctx, srcKey, strings.NewReader(content), ossfs.PutOptions{ContentType: "text/plain"})
	s.Require().NoError(err)

	eng := migrate.NewEngine()
	ep := migrate.Endpoint{
		Name: "minio", Driver: s.minioCfg.driver, Bucket: s.minioCfg.bucket, EndpointURL: s.minioCfg.endpoint, Store: s.minio,
	}
	rep, err := eng.Run(s.ctx, ep, ep, srcPrefix, dstPrefix, migrate.Options{StrategyName: "auto"})
	s.Require().NoError(err)
	s.Equal("server-side", rep.Strategy)
	s.False(rep.RelaysThroughLocal)
	s.Equal(1, rep.Migrated)

	rc, _, err := s.minio.Get(s.ctx, dstPrefix+"payload.txt", ossfs.GetOptions{RangeEnd: -1})
	s.Require().NoError(err)
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	s.Equal(content, string(got))
}

func (s *S3IntegrationSuite) TestWebDAVMountAgainstMinIO() {
	vfs, err := mount.NewVFS(s.minio, mount.Options{
		Prefix:    s.runID + "/webdav/",
		CacheMode: "writes",
	})
	s.Require().NoError(err)
	defer vfs.Close(s.ctx)

	ts := httptest.NewServer(mount.NewWebDAVHandler(vfs))
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/mounted.txt", strings.NewReader("hello webdav minio"))
	res, err := http.DefaultClient.Do(req)
	s.Require().NoError(err)
	s.Contains([]int{http.StatusCreated, http.StatusNoContent}, res.StatusCode)
	_ = res.Body.Close()

	res, err = http.Get(ts.URL + "/mounted.txt")
	s.Require().NoError(err)
	got, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	s.Equal(http.StatusOK, res.StatusCode)
	s.Equal("hello webdav minio", string(got))

	req, _ = http.NewRequest("PROPFIND", ts.URL+"/", nil)
	req.Header.Set("Depth", "1")
	res, err = http.DefaultClient.Do(req)
	s.Require().NoError(err)
	pfBody, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	s.Equal(http.StatusMultiStatus, res.StatusCode)
	s.Contains(string(pfBody), "mounted.txt")

	req, _ = http.NewRequest(http.MethodDelete, ts.URL+"/mounted.txt", nil)
	res, err = http.DefaultClient.Do(req)
	s.Require().NoError(err)
	s.Equal(http.StatusNoContent, res.StatusCode)
	_ = res.Body.Close()
}

func (s *S3IntegrationSuite) TestParallelMultipartAndPartialMigrationMinIOToRustFS() {
	srcDir := s.T().TempDir()
	files := testutil.GenerateDataset(s.T(), srcDir, 5005, testutil.DatasetOptions{
		JSONCount:     2,
		CSVCount:      2,
		TextCount:     1,
		BinaryCount:   1,
		LargeFileSize: 16 * 1024 * 1024, // 16 MiB (5 MiB 파트 기준 4파트 병렬 Range 스트리밍 검증)
	})
	tmpPath := filepath.Join(srcDir, "scratch", "ignore.tmp")
	s.Require().NoError(os.MkdirAll(filepath.Dir(tmpPath), 0o755))
	s.Require().NoError(os.WriteFile(tmpPath, []byte("temporary"), 0o644))

	minioPrefix := s.runID + "/pm-src/"
	rustPrefix := s.runID + "/pm-dst/"

	_, err := ossfs.NewSyncer(s.minio).UploadDir(s.ctx, srcDir, minioPrefix, ossfs.SyncOptions{PartSize: ossfs.MinPartSize, Concurrency: 4})
	s.Require().NoError(err)

	eng := migrate.NewEngine()
	minioEP := migrate.Endpoint{
		Name: "minio", Driver: s.minioCfg.driver, Bucket: s.minioCfg.bucket, EndpointURL: s.minioCfg.endpoint, Store: s.minio,
	}
	rustEP := migrate.Endpoint{
		Name: "rustfs", Driver: s.rustCfg.driver, Bucket: s.rustCfg.bucket, EndpointURL: s.rustCfg.endpoint, Store: s.rustfs,
	}

	opts := migrate.Options{
		StrategyName:    "auto",
		PartSize:        ossfs.MinPartSize,
		Concurrency:     4,
		PartConcurrency: 4,
		Filter: migrate.FilterOptions{
			Include: []string{"*.bin", "*.json"},
			Exclude: []string{"*.tmp"},
		},
	}

	// 기대 대상: JSON 2건 + 소형 bin 1건 + 대용량 16 MiB bin 1건 = 4건
	var wantCount int
	var wantBytes int64
	var largeFile testutil.GeneratedFile
	for _, f := range files {
		if strings.HasSuffix(f.RelPath, ".bin") || strings.HasSuffix(f.RelPath, ".json") {
			wantCount++
			wantBytes += f.Size
		}
		if f.RelPath == "large/multipart-sample.bin" {
			largeFile = f
		}
	}

	rep1, err := eng.Run(s.ctx, minioEP, rustEP, minioPrefix, rustPrefix, opts)
	s.Require().NoError(err)
	s.Equal("stream", rep1.Strategy)
	s.Equal(wantCount, rep1.Migrated)
	s.Equal(wantBytes, rep1.BytesTransferred)

	// 제외된 파일(.tmp, .csv)이 RustFS에 없어야 한다.
	_, err = s.rustfs.Stat(s.ctx, rustPrefix+"scratch/ignore.tmp")
	s.Require().ErrorIs(err, ossfs.ErrNotFound)
	_, err = s.rustfs.Stat(s.ctx, rustPrefix+"data/csv/catalog-01.csv")
	s.Require().ErrorIs(err, ossfs.ErrNotFound)

	// 병렬 Range 멀티파트 전송된 16 MiB 객체 SHA-256 무결성 확인
	rc, _, err := s.rustfs.Get(s.ctx, rustPrefix+largeFile.RelPath, ossfs.GetOptions{RangeEnd: -1})
	s.Require().NoError(err)
	gotLarge, err := io.ReadAll(rc)
	_ = rc.Close()
	s.Require().NoError(err)
	sum := sha256.Sum256(gotLarge)
	s.Equal(largeFile.SHA256, hex.EncodeToString(sum[:]))

	// 동일 조건 재실행 → 0바이트 전송, 전량 스킵 확인
	rep2, err := eng.Run(s.ctx, minioEP, rustEP, minioPrefix, rustPrefix, opts)
	s.Require().NoError(err)
	s.Equal(0, rep2.Migrated)
	s.Equal(wantCount, rep2.Skipped)
	s.Equal(int64(0), rep2.BytesTransferred)
	s.Equal(wantBytes, rep2.BytesSaved)
}

//go:build integration

package integration

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	"cloud.google.com/go/storage"
	"google.golang.org/api/option"

	"github.com/jjang-go/oss/internal/migrate"
	"github.com/jjang-go/oss/pkg/ossfs"
	azdriver "github.com/jjang-go/oss/pkg/ossfs/driver/azblob"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/gcs"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/s3"
)

type FilterIntegrationSuite struct {
	suite.Suite
	ctx    context.Context
	runID  string
	minio  ossfs.Store
	rustfs ossfs.Store
	azblob ossfs.Store
	gcs    ossfs.Store
}

func TestFilterIntegrationSuite(t *testing.T) {
	suite.Run(t, new(FilterIntegrationSuite))
}

func (s *FilterIntegrationSuite) SetupSuite() {
	s.ctx = context.Background()
	s.runID = fmt.Sprintf("fltrun-%d", time.Now().UnixNano())

	minioCfg := targetCfg{
		name: "minio", driver: "s3-compat",
		endpoint: envOr("OSS_INT_SRC_ENDPOINT", "http://127.0.0.1:19000"), region: "us-east-1",
		bucket: envOr("OSS_INT_SRC_BUCKET", "oss-test-minio"),
		accessKey: envOr("OSS_INT_SRC_ACCESS_KEY", "minioadmin"), secretKey: envOr("OSS_INT_SRC_SECRET_KEY", "minioadmin123"),
	}
	rustCfg := targetCfg{
		name: "rustfs", driver: "s3-compat",
		endpoint: envOr("OSS_INT_DST_ENDPOINT", "http://127.0.0.1:19100"), region: "us-east-1",
		bucket: envOr("OSS_INT_DST_BUCKET", "oss-test-rustfs"),
		accessKey: envOr("OSS_INT_DST_ACCESS_KEY", "rustfsadmin"), secretKey: envOr("OSS_INT_DST_SECRET_KEY", "rustfsadmin123"),
	}
	s.ensureS3Bucket(minioCfg)
	s.ensureS3Bucket(rustCfg)

	var err error
	s.minio, err = ossfs.Open(s.ctx, ossfs.DriverConfig{
		Driver: minioCfg.driver, Bucket: minioCfg.bucket, Region: minioCfg.region, Endpoint: minioCfg.endpoint,
		Auth: ossfs.AuthConfig{Mode: "static", AccessKey: minioCfg.accessKey, SecretKey: minioCfg.secretKey},
	})
	s.Require().NoError(err)
	s.rustfs, err = ossfs.Open(s.ctx, ossfs.DriverConfig{
		Driver: rustCfg.driver, Bucket: rustCfg.bucket, Region: rustCfg.region, Endpoint: rustCfg.endpoint,
		Auth: ossfs.AuthConfig{Mode: "static", AccessKey: rustCfg.accessKey, SecretKey: rustCfg.secretKey},
	})
	s.Require().NoError(err)

	azEndpoint := envOr("OSS_INT_AZ_ENDPOINT", "http://127.0.0.1:19200/devstoreaccount1")
	azAccount := envOr("OSS_INT_AZ_ACCOUNT_NAME", "devstoreaccount1")
	azKey := envOr("OSS_INT_AZ_ACCOUNT_KEY", defaultAzuriteAccountKey)
	azContainer := envOr("OSS_INT_AZ_CONTAINER", "oss-test-az-src")
	cred, err := azblob.NewSharedKeyCredential(azAccount, azKey)
	s.Require().NoError(err)
	svc, err := service.NewClientWithSharedKeyCredential(azEndpoint, cred, nil)
	s.Require().NoError(err)
	s.ensureAzContainer(svc, azContainer)
	s.azblob, err = azdriver.NewWithServiceClient(svc, azdriver.Options{
		Container: azContainer, AccountName: azAccount, PartSize: ossfs.MinPartSize, SharedKey: cred,
	})
	s.Require().NoError(err)

	gcsEndpoint := envOr("OSS_INT_GCS_ENDPOINT", "http://127.0.0.1:19300")
	gcsBucket := envOr("OSS_INT_GCS_BUCKET", "oss-test-gcs")
	gcsProject := envOr("OSS_INT_GCS_PROJECT", "oss-local-test")
	s.ensureGCSBucket(gcsEndpoint, gcsProject, gcsBucket)
	s.gcs, err = ossfs.Open(s.ctx, ossfs.DriverConfig{
		Driver: "gcs", Bucket: gcsBucket, Endpoint: gcsEndpoint,
		Auth: ossfs.AuthConfig{Mode: "native"}, Extra: map[string]any{"gcpProject": gcsProject, "withoutAuth": true},
	})
	s.Require().NoError(err)
}

func (s *FilterIntegrationSuite) TearDownSuite() {
	for _, store := range []ossfs.Store{s.minio, s.rustfs, s.azblob, s.gcs} {
		if store == nil {
			continue
		}
		page, err := store.List(s.ctx, ossfs.ListOptions{Prefix: s.runID + "/", Recursive: true})
		if err == nil {
			for _, obj := range page.Objects {
				_ = store.Delete(s.ctx, obj.Key)
			}
		}
		_ = store.Close()
	}
}

func (s *FilterIntegrationSuite) ensureS3Bucket(cfg targetCfg) {
	awsCfg, err := awsconfig.LoadDefaultConfig(s.ctx,
		awsconfig.WithRegion(cfg.region),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(cfg.accessKey, cfg.secretKey, "")),
	)
	s.Require().NoError(err)
	client := awss3.NewFromConfig(awsCfg, func(o *awss3.Options) {
		o.BaseEndpoint = aws.String(cfg.endpoint)
		o.UsePathStyle = true
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	})
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		_, err = client.CreateBucket(s.ctx, &awss3.CreateBucketInput{Bucket: aws.String(cfg.bucket)})
		if err == nil || strings.Contains(err.Error(), "BucketAlreadyOwnedByYou") || strings.Contains(err.Error(), "BucketAlreadyExists") {
			return
		}
		time.Sleep(1 * time.Second)
	}
	s.Require().NoError(err)
}

func (s *FilterIntegrationSuite) ensureAzContainer(svc *service.Client, name string) {
	cc := svc.NewContainerClient(name)
	deadline := time.Now().Add(45 * time.Second)
	var err error
	for time.Now().Before(deadline) {
		_, err = cc.Create(s.ctx, nil)
		if err == nil || bloberror.HasCode(err, bloberror.ContainerAlreadyExists) {
			return
		}
		time.Sleep(1 * time.Second)
	}
	s.Require().NoError(err)
}

func (s *FilterIntegrationSuite) ensureGCSBucket(endpoint, projectID, bucketName string) {
	ep := strings.TrimRight(endpoint, "/") + "/storage/v1/"
	client, err := storage.NewClient(s.ctx, option.WithEndpoint(ep), option.WithoutAuthentication())
	s.Require().NoError(err)
	defer client.Close()
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		err = client.Bucket(bucketName).Create(s.ctx, projectID, nil)
		if err == nil || strings.Contains(err.Error(), "already") || strings.Contains(err.Error(), "409") {
			return
		}
		time.Sleep(1 * time.Second)
	}
	s.Require().NoError(err)
}

func (s *FilterIntegrationSuite) TestUnifiedFilterAcrossAllBackends() {
	srcDir := s.T().TempDir()
	writeOne := func(rel, body string) {
		full := filepath.Join(srcDir, filepath.FromSlash(rel))
		s.Require().NoError(os.MkdirAll(filepath.Dir(full), 0o755))
		s.Require().NoError(os.WriteFile(full, []byte(body), 0o644))
	}
	writeOne("2026/01/ok.json", `{"ok":1}`)
	writeOne("2026/02/ok.json", `{"ok":2}`)
	writeOne("2026/02/skip.tmp.json", `{"skip":"suffix"}`)
	writeOne("2026/tmp/skip.json", `{"skip":"prefix"}`)
	writeOne("2025/old.json", `{"skip":"old"}`)

	filter := ossfs.Filter{
		IncludePrefixes: []string{"2026/"},
		ExcludePrefixes: []string{"2026/tmp/"},
		IncludeSuffixes: []string{".json"},
		ExcludeSuffixes: []string{".tmp.json"},
	}

	backends := []struct {
		name  string
		store ossfs.Store
	}{
		{"minio", s.minio},
		{"rustfs", s.rustfs},
		{"azurite", s.azblob},
		{"fake-gcs", s.gcs},
	}

	for _, be := range backends {
		prefix := fmt.Sprintf("%s/sync-%s/", s.runID, be.name)
		syncer := ossfs.NewSyncer(be.store)

		// 1차 업로드: 조건 일치 2건만 전송
		r1, err := syncer.UploadDir(s.ctx, srcDir, prefix, ossfs.SyncOptions{Filter: filter})
		s.Require().NoError(err, be.name)
		s.Equal(2, r1.Uploaded, be.name)

		// 제외 항목은 원격에 존재하지 않아야 한다.
		_, err = be.store.Stat(s.ctx, prefix+"2026/02/skip.tmp.json")
		s.Require().ErrorIs(err, ossfs.ErrNotFound, be.name)
		_, err = be.store.Stat(s.ctx, prefix+"2026/tmp/skip.json")
		s.Require().ErrorIs(err, ossfs.ErrNotFound, be.name)
		_, err = be.store.Stat(s.ctx, prefix+"2025/old.json")
		s.Require().ErrorIs(err, ossfs.ErrNotFound, be.name)

		// 2차 업로드: 0바이트 전송, 전량 스킵
		r2, err := syncer.UploadDir(s.ctx, srcDir, prefix, ossfs.SyncOptions{Filter: filter})
		s.Require().NoError(err, be.name)
		s.Equal(0, r2.Uploaded, be.name)
		s.Equal(2, r2.Skipped, be.name)
		s.Equal(int64(0), r2.BytesTransferred, be.name)

		// 다운로드 검증
		dstDir := s.T().TempDir()
		d1, err := syncer.DownloadDir(s.ctx, prefix, dstDir, ossfs.SyncOptions{Filter: filter})
		s.Require().NoError(err, be.name)
		s.Equal(2, d1.Downloaded, be.name)
	}

	// 크로스 CSP 부분 마이그레이션 (MinIO -> Azurite -> fake-gcs)
	eng := migrate.NewEngine()
	minioPrefix := s.runID + "/sync-minio/"
	azMigPrefix := s.runID + "/mig-az/"
	gcsMigPrefix := s.runID + "/mig-gcs/"

	m1, err := eng.Run(s.ctx,
		migrate.Endpoint{Name: "minio", Driver: "s3-compat", Bucket: envOr("OSS_INT_SRC_BUCKET", "oss-test-minio"), EndpointURL: envOr("OSS_INT_SRC_ENDPOINT", "http://127.0.0.1:19000"), Store: s.minio},
		migrate.Endpoint{Name: "az", Driver: "azblob", Bucket: envOr("OSS_INT_AZ_CONTAINER", "oss-test-az-src"), EndpointURL: envOr("OSS_INT_AZ_ENDPOINT", "http://127.0.0.1:19200/devstoreaccount1"), Store: s.azblob},
		minioPrefix, azMigPrefix, migrate.Options{StrategyName: "stream", Filter: filter},
	)
	s.Require().NoError(err)
	s.Equal(2, m1.Migrated)

	m2, err := eng.Run(s.ctx,
		migrate.Endpoint{Name: "az", Driver: "azblob", Bucket: envOr("OSS_INT_AZ_CONTAINER", "oss-test-az-src"), EndpointURL: envOr("OSS_INT_AZ_ENDPOINT", "http://127.0.0.1:19200/devstoreaccount1"), Store: s.azblob},
		migrate.Endpoint{Name: "gcs", Driver: "gcs", Bucket: envOr("OSS_INT_GCS_BUCKET", "oss-test-gcs"), EndpointURL: envOr("OSS_INT_GCS_ENDPOINT", "http://127.0.0.1:19300"), Store: s.gcs},
		azMigPrefix, gcsMigPrefix, migrate.Options{StrategyName: "auto", Filter: filter},
	)
	s.Require().NoError(err)
	s.Equal(2, m2.Migrated)

	// 재실행 시 0바이트 스킵
	m2Skip, err := eng.Run(s.ctx,
		migrate.Endpoint{Name: "az", Driver: "azblob", Bucket: envOr("OSS_INT_AZ_CONTAINER", "oss-test-az-src"), EndpointURL: envOr("OSS_INT_AZ_ENDPOINT", "http://127.0.0.1:19200/devstoreaccount1"), Store: s.azblob},
		migrate.Endpoint{Name: "gcs", Driver: "gcs", Bucket: envOr("OSS_INT_GCS_BUCKET", "oss-test-gcs"), EndpointURL: envOr("OSS_INT_GCS_ENDPOINT", "http://127.0.0.1:19300"), Store: s.gcs},
		azMigPrefix, gcsMigPrefix, migrate.Options{StrategyName: "auto", Filter: filter},
	)
	s.Require().NoError(err)
	s.Equal(0, m2Skip.Migrated)
	s.Equal(2, m2Skip.Skipped)
	s.Equal(int64(0), m2Skip.BytesTransferred)
}

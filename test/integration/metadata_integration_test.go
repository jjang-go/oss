//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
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
	"github.com/jjang-go/oss/pkg/ossfs"
	azdriver "github.com/jjang-go/oss/pkg/ossfs/driver/azblob"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/gcs"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/s3"
)

type MetadataIntegrationSuite struct {
	suite.Suite
	ctx    context.Context
	runID  string
	minio  ossfs.Store
	rustfs ossfs.Store
	azblob ossfs.Store
	gcs    ossfs.Store
}

func TestMetadataIntegrationSuite(t *testing.T) {
	suite.Run(t, new(MetadataIntegrationSuite))
}

func (s *MetadataIntegrationSuite) SetupSuite() {
	s.ctx = context.Background()
	s.runID = fmt.Sprintf("metarun-%d", time.Now().UnixNano())

	minioCfg := targetCfg{
		name: "minio", driver: "s3-compat",
		endpoint: envOr("OSS_INT_SRC_ENDPOINT", "http://127.0.0.1:19000"), region: "us-east-1",
		bucket:    envOr("OSS_INT_SRC_BUCKET", "oss-test-minio"),
		accessKey: envOr("OSS_INT_SRC_ACCESS_KEY", "minioadmin"), secretKey: envOr("OSS_INT_SRC_SECRET_KEY", "minioadmin123"),
	}
	rustCfg := targetCfg{
		name: "rustfs", driver: "s3-compat",
		endpoint: envOr("OSS_INT_DST_ENDPOINT", "http://127.0.0.1:19100"), region: "us-east-1",
		bucket:    envOr("OSS_INT_DST_BUCKET", "oss-test-rustfs"),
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

func (s *MetadataIntegrationSuite) TearDownSuite() {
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

func (s *MetadataIntegrationSuite) ensureS3Bucket(cfg targetCfg) {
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
		_, err = client.HeadBucket(s.ctx, &awss3.HeadBucketInput{Bucket: aws.String(cfg.bucket)})
		if err == nil {
			return
		}
		_, cErr := client.CreateBucket(s.ctx, &awss3.CreateBucketInput{Bucket: aws.String(cfg.bucket)})
		if cErr == nil || strings.Contains(cErr.Error(), "BucketAlreadyOwnedByYou") || strings.Contains(cErr.Error(), "BucketAlreadyExists") {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	s.Require().NoError(err, "failed to prepare S3 bucket %s", cfg.name)
}

func (s *MetadataIntegrationSuite) ensureAzContainer(svc *service.Client, name string) {
	deadline := time.Now().Add(45 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		cc := svc.NewContainerClient(name)
		_, lastErr = cc.Create(s.ctx, nil)
		if lastErr == nil || bloberror.HasCode(lastErr, bloberror.ContainerAlreadyExists) {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	s.Require().NoError(lastErr, "failed to prepare azblob container %s", name)
}

func (s *MetadataIntegrationSuite) ensureGCSBucket(endpoint, project, bucket string) {
	norm := strings.TrimRight(endpoint, "/") + "/storage/v1/"
	deadline := time.Now().Add(45 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		client, err := storage.NewClient(s.ctx, option.WithEndpoint(norm), option.WithoutAuthentication(), storage.WithJSONReads())
		if err != nil {
			lastErr = err
			time.Sleep(500 * time.Millisecond)
			continue
		}
		b := client.Bucket(bucket)
		if _, err := b.Attrs(s.ctx); err == nil {
			_ = client.Close()
			return
		}
		lastErr = b.Create(s.ctx, project, nil)
		_ = client.Close()
		if lastErr == nil || strings.Contains(lastErr.Error(), "already") {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	s.Require().NoError(lastErr, "failed to prepare gcs bucket %s", bucket)
}

func (s *MetadataIntegrationSuite) TestMetadata3TierAndUpdaterAcrossAllBackends() {
	payload := []byte("metadata-integration-body-across-4-backends")
	shaSum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(shaSum[:])
	md5Sum := md5.Sum(payload)
	wantMD5 := hex.EncodeToString(md5Sum[:])

	backends := []struct {
		name  string
		store ossfs.Store
		isS3  bool
	}{
		{name: "minio", store: s.minio, isS3: true},
		{name: "rustfs", store: s.rustfs, isS3: true},
		{name: "azblob", store: s.azblob},
		{name: "gcs", store: s.gcs},
	}

	exp := time.Date(2027, 6, 1, 12, 0, 0, 0, time.UTC)
	for _, b := range backends {
		s.Run(b.name, func() {
			key := fmt.Sprintf("%s/%s/doc.txt", s.runID, b.name)
			sys := ossfs.SystemMetadata{
				ContentType:        "text/plain",
				CacheControl:       "max-age=60",
				ContentDisposition: "inline",
				ContentEncoding:    "identity",
				ContentLanguage:    "ko",
			}
			if b.isS3 {
				sys.Expires = &exp
			}
			_, err := b.store.Put(s.ctx, key, bytes.NewReader(payload), ossfs.PutOptions{
				ContentLength:  int64(len(payload)),
				ContentMD5:     wantMD5,
				ChecksumSHA256: wantSHA,
				System:         sys,
				Metadata: map[string]string{
					"app-env":  "dev",
					"build.id": "2026-01",
					"2026-tag": "alpha",
					"note":     "한국어-메타",
					"old-key":  "remove-me",
				},
			})
			s.Require().NoError(err)

			st, err := b.store.Stat(s.ctx, key)
			s.Require().NoError(err)
			s.Equal("text/plain", st.ContentType)
			s.Equal("max-age=60", st.CacheControl)
			s.Equal("inline", st.ContentDisposition)
			s.Equal("identity", st.ContentEncoding)
			s.Equal("ko", st.ContentLanguage)
			s.Equal(wantSHA, st.Checksums.SHA256)
			s.NotContains(st.Metadata, ossfs.MetaKeySHA256)
			s.Equal("dev", st.Metadata["app-env"])
			s.Equal("2026-01", st.Metadata["build.id"])
			s.Equal("alpha", st.Metadata["2026-tag"])
			s.Equal("한국어-메타", st.Metadata["note"])

			updater, ok := ossfs.AsMetadataUpdater(b.store)
			s.Require().True(ok, "%s must implement MetadataUpdater", b.name)
			updated, err := updater.UpdateMetadata(s.ctx, key, ossfs.MetadataUpdateOptions{
				System:     ossfs.SystemMetadata{CacheControl: "public, max-age=300"},
				Metadata:   map[string]string{"app-env": "prod", "owner": "oss"},
				DeleteKeys: []string{"old-key"},
			})
			s.Require().NoError(err)
			s.Equal("text/plain", updated.ContentType)
			s.Equal("public, max-age=300", updated.CacheControl)
			s.Equal("prod", updated.Metadata["app-env"])
			s.Equal("oss", updated.Metadata["owner"])
			s.Equal("2026-01", updated.Metadata["build.id"])
			s.Equal("alpha", updated.Metadata["2026-tag"])
			s.Equal("한국어-메타", updated.Metadata["note"])
			s.NotContains(updated.Metadata, "old-key")
			s.NotContains(updated.Metadata, ossfs.MetaKeySHA256)
			s.Equal(wantSHA, updated.Checksums.SHA256)
			if b.name == "azblob" {
				s.Equal(wantMD5, updated.Checksums.MD5, "Azure ContentMD5 must survive SetHTTPHeaders")
			}

			// ReplaceMetadata로 전체 사용자 메타데이터 교체 후 본문과 SHA-256 보존 검증
			replaced, err := updater.UpdateMetadata(s.ctx, key, ossfs.MetadataUpdateOptions{
				Metadata:        map[string]string{"only": "one"},
				ReplaceMetadata: true,
			})
			s.Require().NoError(err)
			s.Equal(map[string]string{"only": "one"}, replaced.Metadata)
			s.Equal(wantSHA, replaced.Checksums.SHA256)

			rc, _, err := b.store.Get(s.ctx, key, ossfs.GetOptions{RangeEnd: -1})
			s.Require().NoError(err)
			gotBody, err := io.ReadAll(rc)
			_ = rc.Close()
			s.Require().NoError(err)
			s.Equal(payload, gotBody)
		})
	}
}

func (s *MetadataIntegrationSuite) TestCrossCSPMetadataRoundTripAndModes() {
	payload := []byte("cross-csp-metadata-relay-payload")
	shaSum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(shaSum[:])
	exp := time.Date(2027, 7, 1, 0, 0, 0, 0, time.UTC)

	srcKey := s.runID + "/relay/item.json"
	azKey := s.runID + "/relay/item.json"
	gcsKey := s.runID + "/relay/item.json"
	dstKey := s.runID + "/relay/item.json"

	_, err := s.minio.Put(s.ctx, srcKey, bytes.NewReader(payload), ossfs.PutOptions{
		ContentLength:  int64(len(payload)),
		ChecksumSHA256: wantSHA,
		System: ossfs.SystemMetadata{
			ContentType:        "application/json",
			CacheControl:       "public, max-age=180",
			ContentDisposition: "attachment; filename=\"item.json\"",
			ContentEncoding:    "identity",
			ContentLanguage:    "ko-KR",
			Expires:            &exp,
		},
		Metadata: map[string]string{
			"app-env":  "prod",
			"build.id": "rel-42",
			"2026-tag": "canary",
			"note":     "한국어-메타",
		},
	})
	s.Require().NoError(err)

	eng := migrate.NewEngine()
	minioEP := migrate.Endpoint{Name: "minio", Driver: "s3-compat", Store: s.minio}
	azEP := migrate.Endpoint{Name: "azblob", Driver: "azblob", Store: s.azblob}
	gcsEP := migrate.Endpoint{Name: "gcs", Driver: "gcs", Store: s.gcs}
	rustEP := migrate.Endpoint{Name: "rustfs", Driver: "s3-compat", Store: s.rustfs}

	// strict: MinIO(Expires 포함) → Azurite(Expires 미지원) 차단
	_, err = eng.Run(s.ctx, minioEP, azEP, srcKey, s.runID+"/strict-fail.json", migrate.Options{
		StrategyName: "stream",
		MetadataMode: ossfs.MetadataModeStrict,
	})
	s.Require().ErrorIs(err, ossfs.ErrMetadataInvalid)

	// best-effort: MinIO → Azurite → fake-gcs → RustFS 릴레이 라운드트립
	_, err = eng.Run(s.ctx, minioEP, azEP, srcKey, azKey, migrate.Options{
		StrategyName: "stream",
		MetadataMode: ossfs.MetadataModeBestEffort,
	})
	s.Require().NoError(err)

	_, err = eng.Run(s.ctx, azEP, gcsEP, azKey, gcsKey, migrate.Options{
		StrategyName: "stream",
		MetadataMode: ossfs.MetadataModeBestEffort,
	})
	s.Require().NoError(err)

	_, err = eng.Run(s.ctx, gcsEP, rustEP, gcsKey, dstKey, migrate.Options{
		StrategyName: "stream",
		MetadataMode: ossfs.MetadataModeBestEffort,
	})
	s.Require().NoError(err)

	finalInfo, err := s.rustfs.Stat(s.ctx, dstKey)
	s.Require().NoError(err)
	s.Equal("application/json", finalInfo.ContentType)
	s.Equal("public, max-age=180", finalInfo.CacheControl)
	s.Equal(`attachment; filename="item.json"`, finalInfo.ContentDisposition)
	s.Equal("identity", finalInfo.ContentEncoding)
	s.Equal("ko-KR", finalInfo.ContentLanguage)
	s.Equal(wantSHA, finalInfo.Checksums.SHA256)
	s.NotContains(finalInfo.Metadata, ossfs.MetaKeySHA256)
	s.Equal("prod", finalInfo.Metadata["app-env"])
	s.Equal("rel-42", finalInfo.Metadata["build.id"])
	s.Equal("canary", finalInfo.Metadata["2026-tag"])
	s.Equal("한국어-메타", finalInfo.Metadata["note"])

	// skip: ContentType만 유지하고 나머지 메타데이터는 복사하지 않음
	skipKey := s.runID + "/relay/skip.json"
	_, err = eng.Run(s.ctx, minioEP, rustEP, srcKey, skipKey, migrate.Options{
		StrategyName: "stream",
		MetadataMode: ossfs.MetadataModeSkip,
	})
	s.Require().NoError(err)
	skipInfo, err := s.rustfs.Stat(s.ctx, skipKey)
	s.Require().NoError(err)
	s.Equal("application/json", skipInfo.ContentType)
	s.Empty(skipInfo.CacheControl)
	s.Empty(skipInfo.Metadata)
	s.Equal(wantSHA, skipInfo.Checksums.SHA256)
}

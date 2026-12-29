//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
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

	"github.com/jjang-go/oss/pkg/ossfs"
	azdriver "github.com/jjang-go/oss/pkg/ossfs/driver/azblob"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/gcs"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/s3"
)

type DeltaIntegrationSuite struct {
	suite.Suite
	ctx    context.Context
	runID  string
	minio  ossfs.Store
	rustfs ossfs.Store
	azblob ossfs.Store
	gcs    ossfs.Store
}

func TestDeltaIntegrationSuite(t *testing.T) {
	suite.Run(t, new(DeltaIntegrationSuite))
}

func (s *DeltaIntegrationSuite) SetupSuite() {
	s.ctx = context.Background()
	s.runID = fmt.Sprintf("delrun-%d", time.Now().UnixNano())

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
		Container: azContainer, AccountName: azAccount, PartSize: 4 * 1024 * 1024, SharedKey: cred,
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

func (s *DeltaIntegrationSuite) TearDownSuite() {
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

func (s *DeltaIntegrationSuite) ensureS3Bucket(cfg targetCfg) {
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
	s.Require().NoError(err)
}

func (s *DeltaIntegrationSuite) ensureAzContainer(svc *service.Client, name string) {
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
	s.Require().NoError(lastErr)
}

func (s *DeltaIntegrationSuite) ensureGCSBucket(endpoint, project, bucket string) {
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
	s.Require().NoError(lastErr)
}

func makeDistinctBlocks(blockSize int, count int, tag byte) []byte {
	out := make([]byte, blockSize*count)
	for i := 0; i < count; i++ {
		fill := byte('A' + i)
		if i == 0 && tag != 0 {
			fill = tag
		}
		start := i * blockSize
		for j := 0; j < blockSize; j++ {
			out[start+j] = fill
		}
	}
	return out
}

func sha256Of(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (s *DeltaIntegrationSuite) TestAzureBlockDeltaUpload() {
	const blockSize = 4 * 1024 * 1024
	const total = 4 * blockSize // 16 MiB
	key := s.runID + "/az-delta.bin"

	du, ok := ossfs.AsDeltaUploader(s.azblob)
	s.Require().True(ok)

	orig := makeDistinctBlocks(blockSize, 4, 0)
	res1, err := du.PutDelta(s.ctx, key, bytes.NewReader(orig), total, ossfs.DeltaUploadOptions{PartSize: blockSize})
	s.Require().NoError(err)
	s.False(res1.UsedDelta)
	s.Equal(int64(total), res1.BytesTransferred)

	// 중간 1개 블록(index 2, 4 MiB)만 수정
	mod := append([]byte(nil), orig...)
	copy(mod[2*blockSize:3*blockSize], bytes.Repeat([]byte("X"), blockSize))
	res2, err := du.PutDelta(s.ctx, key, bytes.NewReader(mod), total, ossfs.DeltaUploadOptions{PartSize: blockSize})
	s.Require().NoError(err)
	s.True(res2.UsedDelta)
	s.Equal(int64(blockSize), res2.BytesTransferred)
	s.Equal(int64(3*blockSize), res2.BytesReused)
	s.Equal(sha256Of(mod), res2.Object.Checksums.SHA256)
}

func (s *DeltaIntegrationSuite) TestS3UploadPartCopyDeltaUpload() {
	const partSize = 5 * 1024 * 1024
	const total = 4 * partSize // 20 MiB

	for _, tc := range []struct {
		name  string
		store ossfs.Store
	}{
		{name: "minio", store: s.minio},
		{name: "rustfs", store: s.rustfs},
	} {
		s.Run(tc.name, func() {
			key := fmt.Sprintf("%s/%s-delta.bin", s.runID, tc.name)
			du, ok := ossfs.AsDeltaUploader(tc.store)
			s.Require().True(ok)

			// 1차 업로드: 인덱스 없음 -> 폴백으로 전체 업로드하며 oss-internal-chunks 기록
			orig := makeDistinctBlocks(partSize, 4, 0)
			res1, err := du.PutDelta(s.ctx, key, bytes.NewReader(orig), total, ossfs.DeltaUploadOptions{PartSize: partSize})
			s.Require().NoError(err)
			s.False(res1.UsedDelta)
			s.Equal(int64(total), res1.BytesTransferred)
			s.NotContains(res1.Object.Metadata, ossfs.MetaKeyChunkIndex)

			// 2차 업로드: 마지막 5 MiB만 수정 -> 15 MiB UploadPartCopy 재사용
			mod := append([]byte(nil), orig...)
			copy(mod[3*partSize:], bytes.Repeat([]byte("Z"), partSize))
			res2, err := du.PutDelta(s.ctx, key, bytes.NewReader(mod), total, ossfs.DeltaUploadOptions{PartSize: partSize})
			s.Require().NoError(err)
			s.True(res2.UsedDelta)
			s.Equal(int64(partSize), res2.BytesTransferred)
			s.Equal(int64(3*partSize), res2.BytesReused)
			s.Equal(sha256Of(mod), res2.Object.Checksums.SHA256)
			s.NotContains(res2.Object.Metadata, ossfs.MetaKeyChunkIndex)
		})
	}
}

func (s *DeltaIntegrationSuite) TestGCSAppendComposeDeltaAndFallback() {
	const baseSize = 4 * 1024 * 1024
	const tailSize = 2 * 1024 * 1024
	key := s.runID + "/gcs-delta.bin"

	du, ok := ossfs.AsDeltaUploader(s.gcs)
	s.Require().True(ok)

	orig := bytes.Repeat([]byte("G"), baseSize)
	origSHA := sha256Of(orig)
	_, err := s.gcs.Put(s.ctx, key, bytes.NewReader(orig), ossfs.PutOptions{
		ContentLength:  int64(len(orig)),
		ChecksumSHA256: origSHA,
	})
	s.Require().NoError(err)

	// 끝부분에 2 MiB 추가 -> 꼬리 2 MiB만 전송하고 Compose로 병합
	appended := append(append([]byte(nil), orig...), bytes.Repeat([]byte("T"), tailSize)...)
	res, err := du.PutDelta(s.ctx, key, bytes.NewReader(appended), int64(len(appended)), ossfs.DeltaUploadOptions{})
	s.Require().NoError(err)
	s.True(res.UsedDelta)
	s.Equal(int64(tailSize), res.BytesTransferred)
	s.Equal(int64(baseSize), res.BytesReused)
	s.Equal(sha256Of(appended), res.Object.Checksums.SHA256)

	// 임시 델타 객체가 남아 있지 않아야 한다.
	tmpPage, err := s.gcs.List(s.ctx, ossfs.ListOptions{Prefix: ".oss-tmp/delta/", Recursive: true})
	s.Require().NoError(err)
	s.Empty(tmpPage.Objects)

	// 중간 구간을 수정하면 안전하게 일반 전체 업로드로 폴백해야 한다.
	midMod := append([]byte(nil), appended...)
	midMod[100] = 'M'
	midMod = append(midMod, bytes.Repeat([]byte("E"), 1024)...)
	resFallback, err := du.PutDelta(s.ctx, key, bytes.NewReader(midMod), int64(len(midMod)), ossfs.DeltaUploadOptions{})
	s.Require().NoError(err)
	s.False(resFallback.UsedDelta)
	s.Equal(int64(len(midMod)), resFallback.BytesTransferred)
	s.Equal(int64(0), resFallback.BytesReused)
	s.Equal(sha256Of(midMod), resFallback.Object.Checksums.SHA256)
}

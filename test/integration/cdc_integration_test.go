//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/binary"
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

type CDCIntegrationSuite struct {
	suite.Suite
	ctx    context.Context
	runID  string
	minio  ossfs.Store
	rustfs ossfs.Store
	azblob ossfs.Store
	gcs    ossfs.Store
}

func TestCDCIntegrationSuite(t *testing.T) {
	suite.Run(t, new(CDCIntegrationSuite))
}

func (s *CDCIntegrationSuite) SetupSuite() {
	s.ctx = context.Background()
	s.runID = fmt.Sprintf("cdcrun-%d", time.Now().UnixNano())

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

func (s *CDCIntegrationSuite) TearDownSuite() {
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

func (s *CDCIntegrationSuite) ensureS3Bucket(cfg targetCfg) {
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

func (s *CDCIntegrationSuite) ensureAzContainer(svc *service.Client, name string) {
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

func (s *CDCIntegrationSuite) ensureGCSBucket(endpoint, project, bucket string) {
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

func makePseudoRandomBytes(seed uint64, size int) []byte {
	out := make([]byte, size)
	x := seed
	for i := 0; i < size; i += 8 {
		x += 0x9e3779b97f4a7c15
		z := (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
		z = (z ^ (z >> 27)) * 0x94d049bb133111eb
		z = z ^ (z >> 31)
		var b [8]byte
		binary.LittleEndian.PutUint64(b[:], z)
		copy(out[i:], b[:])
	}
	return out
}

func (s *CDCIntegrationSuite) TestAzureCDCPrependAndDelete() {
	const size = 16 * 1024 * 1024
	const minReuse = 10 * 1024 * 1024
	cfg := ossfs.CDCConfig{MinSize: 512 * 1024, AvgSize: 1024 * 1024, MaxSize: 2 * 1024 * 1024}
	key := s.runID + "/az-cdc.bin"

	du, ok := ossfs.AsDeltaUploader(s.azblob)
	s.Require().True(ok)

	orig := makePseudoRandomBytes(2026, size)
	res1, err := du.PutDelta(s.ctx, key, bytes.NewReader(orig), int64(len(orig)), ossfs.DeltaUploadOptions{
		Chunking: ossfs.ChunkingCDC,
		CDC:      cfg,
	})
	s.Require().NoError(err)
	s.False(res1.UsedDelta)

	// 앞부분 137바이트 삽입
	ins := append(bytes.Repeat([]byte{0xAB}, 137), orig...)
	res2, err := du.PutDelta(s.ctx, key, bytes.NewReader(ins), int64(len(ins)), ossfs.DeltaUploadOptions{
		Chunking: ossfs.ChunkingCDC,
		CDC:      cfg,
	})
	s.Require().NoError(err)
	s.True(res2.UsedDelta)
	s.GreaterOrEqual(res2.BytesReused, int64(minReuse))
	s.Equal(sha256Of(ins), res2.Object.Checksums.SHA256)

	// 앞부분 4096바이트 삭제
	del := ins[4096:]
	res3, err := du.PutDelta(s.ctx, key, bytes.NewReader(del), int64(len(del)), ossfs.DeltaUploadOptions{
		Chunking: ossfs.ChunkingCDC,
		CDC:      cfg,
	})
	s.Require().NoError(err)
	s.True(res3.UsedDelta)
	s.GreaterOrEqual(res3.BytesReused, int64(minReuse))
	s.Equal(sha256Of(del), res3.Object.Checksums.SHA256)
}

func (s *CDCIntegrationSuite) TestS3CDCShiftedUploadPartCopy() {
	const size = 28 * 1024 * 1024
	const minReuse = 10 * 1024 * 1024
	cfg := ossfs.CDCConfig{MinSize: ossfs.MinPartSize, AvgSize: 6 * 1024 * 1024, MaxSize: 8 * 1024 * 1024}

	for _, tc := range []struct {
		name  string
		store ossfs.Store
	}{
		{name: "minio", store: s.minio},
		{name: "rustfs", store: s.rustfs},
	} {
		s.Run(tc.name, func() {
			key := fmt.Sprintf("%s/%s-cdc.bin", s.runID, tc.name)
			du, ok := ossfs.AsDeltaUploader(tc.store)
			s.Require().True(ok)

			orig := makePseudoRandomBytes(9001, size)
			res1, err := du.PutDelta(s.ctx, key, bytes.NewReader(orig), int64(len(orig)), ossfs.DeltaUploadOptions{
				Chunking: ossfs.ChunkingCDC,
				CDC:      cfg,
			})
			s.Require().NoError(err)
			s.False(res1.UsedDelta)

			// 앞부분 256바이트 삽입 후 오프셋이 밀린 5 MiB+ 파트 서버 내부 복사 검증
			ins := append(bytes.Repeat([]byte{0xCD}, 256), orig...)
			res2, err := du.PutDelta(s.ctx, key, bytes.NewReader(ins), int64(len(ins)), ossfs.DeltaUploadOptions{
				Chunking: ossfs.ChunkingCDC,
				CDC:      cfg,
			})
			s.Require().NoError(err)
			s.True(res2.UsedDelta)
			s.GreaterOrEqual(res2.BytesReused, int64(minReuse))
			s.Equal(sha256Of(ins), res2.Object.Checksums.SHA256)
		})
	}
}

func (s *CDCIntegrationSuite) TestGCSCDCAppendAndPrependFallback() {
	const baseSize = 4 * 1024 * 1024
	const tailSize = 2 * 1024 * 1024
	key := s.runID + "/gcs-cdc.bin"

	du, ok := ossfs.AsDeltaUploader(s.gcs)
	s.Require().True(ok)

	orig := makePseudoRandomBytes(31415, baseSize)
	_, err := s.gcs.Put(s.ctx, key, bytes.NewReader(orig), ossfs.PutOptions{
		ContentLength:  int64(len(orig)),
		ChecksumSHA256: sha256Of(orig),
	})
	s.Require().NoError(err)

	// 끝부분 2 MiB Append -> Compose 재사용
	appended := append(append([]byte(nil), orig...), makePseudoRandomBytes(27182, tailSize)...)
	res1, err := du.PutDelta(s.ctx, key, bytes.NewReader(appended), int64(len(appended)), ossfs.DeltaUploadOptions{
		Chunking: ossfs.ChunkingCDC,
	})
	s.Require().NoError(err)
	s.True(res1.UsedDelta)
	s.Equal(int64(tailSize), res1.BytesTransferred)
	s.Equal(int64(baseSize), res1.BytesReused)
	s.Equal(sha256Of(appended), res1.Object.Checksums.SHA256)

	// 앞부분 137바이트 삽입 -> GCS 제약상 안전하게 전체 업로드 폴백
	ins := append(bytes.Repeat([]byte{0x11}, 137), appended...)
	res2, err := du.PutDelta(s.ctx, key, bytes.NewReader(ins), int64(len(ins)), ossfs.DeltaUploadOptions{
		Chunking: ossfs.ChunkingCDC,
	})
	s.Require().NoError(err)
	s.False(res2.UsedDelta)
	s.Equal(int64(len(ins)), res2.BytesTransferred)
	s.Equal(sha256Of(ins), res2.Object.Checksums.SHA256)
}

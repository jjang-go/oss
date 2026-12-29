//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

	"github.com/jjang-go/oss/pkg/ossfs"
	azdriver "github.com/jjang-go/oss/pkg/ossfs/driver/azblob"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/gcs"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/s3"
)

type ResumeIntegrationSuite struct {
	suite.Suite
	ctx    context.Context
	runID  string
	minio  ossfs.Store
	rustfs ossfs.Store
	azblob ossfs.Store
	gcs    ossfs.Store
}

func TestResumeIntegrationSuite(t *testing.T) {
	suite.Run(t, new(ResumeIntegrationSuite))
}

func (s *ResumeIntegrationSuite) SetupSuite() {
	s.ctx = context.Background()
	s.runID = fmt.Sprintf("resrun-%d", time.Now().UnixNano())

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

func (s *ResumeIntegrationSuite) TearDownSuite() {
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
		if lister, ok := ossfs.AsMultipartLister(store); ok {
			if uploader, ok := ossfs.AsMultipartUploader(store); ok {
				if uploads, err := lister.ListMultipartUploads(s.ctx, s.runID+"/"); err == nil {
					for _, u := range uploads {
						_ = uploader.AbortMultipart(s.ctx, u.Key, u.UploadID)
					}
				}
			}
		}
		_ = store.Close()
	}
}

func (s *ResumeIntegrationSuite) ensureS3Bucket(cfg targetCfg) {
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

func (s *ResumeIntegrationSuite) ensureAzContainer(svc *service.Client, name string) {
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

func (s *ResumeIntegrationSuite) ensureGCSBucket(endpoint, project, bucket string) {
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

type intDropReader struct {
	r     io.Reader
	limit int64
	read  int64
}

func (d *intDropReader) Read(p []byte) (int, error) {
	if d.read >= d.limit {
		return 0, errors.New("simulated disconnect")
	}
	if int64(len(p)) > d.limit-d.read {
		p = p[:d.limit-d.read]
	}
	n, err := d.r.Read(p)
	d.read += int64(n)
	return n, err
}

type intFlakyStore struct {
	ossfs.Store
	dropOnce atomic.Bool
	dropAt   int64
	failPart int
	failOnce atomic.Bool
	mu       sync.Mutex
	parts    []int
}

func (f *intFlakyStore) Unwrap() ossfs.Store { return f.Store }

func (f *intFlakyStore) Get(ctx context.Context, key string, opts ossfs.GetOptions) (io.ReadCloser, ossfs.ObjectInfo, error) {
	rc, info, err := f.Store.Get(ctx, key, opts)
	if err != nil {
		return nil, info, err
	}
	if f.dropOnce.CompareAndSwap(true, false) {
		return struct {
			io.Reader
			io.Closer
		}{Reader: &intDropReader{r: rc, limit: f.dropAt}, Closer: rc}, info, nil
	}
	return rc, info, nil
}

func (f *intFlakyStore) CreateMultipart(ctx context.Context, key string, opts ossfs.MultipartInitOptions) (string, error) {
	mp, _ := ossfs.AsMultipartUploader(f.Store)
	return mp.CreateMultipart(ctx, key, opts)
}

func (f *intFlakyStore) UploadPart(ctx context.Context, key, uploadID string, partNumber int, r io.Reader, size int64, md5Hex string) (ossfs.CompletedPart, error) {
	f.mu.Lock()
	f.parts = append(f.parts, partNumber)
	f.mu.Unlock()
	if partNumber == f.failPart && f.failOnce.CompareAndSwap(true, false) {
		return ossfs.CompletedPart{}, errors.New("simulated part failure")
	}
	mp, _ := ossfs.AsMultipartUploader(f.Store)
	return mp.UploadPart(ctx, key, uploadID, partNumber, r, size, md5Hex)
}

func (f *intFlakyStore) CompleteMultipart(ctx context.Context, key, uploadID string, parts []ossfs.CompletedPart, opts ossfs.MultipartInitOptions) (ossfs.ObjectInfo, error) {
	mp, _ := ossfs.AsMultipartUploader(f.Store)
	return mp.CompleteMultipart(ctx, key, uploadID, parts, opts)
}

func (f *intFlakyStore) AbortMultipart(ctx context.Context, key, uploadID string) error {
	mp, _ := ossfs.AsMultipartUploader(f.Store)
	return mp.AbortMultipart(ctx, key, uploadID)
}

func (s *ResumeIntegrationSuite) TestResumeDownloadAndUploadAndCleanup() {
	backends := []struct {
		name     string
		store    ossfs.Store
		dlSize   int
		partSize int64
	}{
		{name: "minio", store: s.minio, dlSize: 4 * 1024 * 1024, partSize: ossfs.MinPartSize},
		{name: "rustfs", store: s.rustfs, dlSize: 4 * 1024 * 1024, partSize: ossfs.MinPartSize},
		{name: "azblob", store: s.azblob, dlSize: 2 * 1024 * 1024, partSize: 512 * 1024},
		{name: "gcs", store: s.gcs, dlSize: 2 * 1024 * 1024, partSize: 512 * 1024},
	}

	tmpDir := s.T().TempDir()
	for _, b := range backends {
		s.Run(b.name, func() {
			// 1. 다운로드 50% 중단 후 이어받기 검증
			dlData := bytes.Repeat([]byte("R"+b.name), b.dlSize/len("R"+b.name)+1)[:b.dlSize]
			dlSum := sha256.Sum256(dlData)
			dlSHA := hex.EncodeToString(dlSum[:])
			dlKey := fmt.Sprintf("%s/%s/dl.bin", s.runID, b.name)
			_, err := b.store.Put(s.ctx, dlKey, bytes.NewReader(dlData), ossfs.PutOptions{
				ContentLength:  int64(len(dlData)),
				ChecksumSHA256: dlSHA,
			})
			s.Require().NoError(err)

			flakyDL := &intFlakyStore{Store: b.store, dropAt: int64(len(dlData) / 2)}
			flakyDL.dropOnce.Store(true)
			dstPath := filepath.Join(tmpDir, b.name+"-dl.bin")
			syncerDL := ossfs.NewSyncer(flakyDL)
			_, err = syncerDL.DownloadFile(s.ctx, dlKey, dstPath, ossfs.SyncOptions{Resume: true})
			s.Require().Error(err)

			ev, err := syncerDL.DownloadFile(s.ctx, dlKey, dstPath, ossfs.SyncOptions{Resume: true})
			s.Require().NoError(err)
			s.Equal(ossfs.ReasonResumed, ev.Reason)
			s.Equal(int64(len(dlData)/2), ev.ResumedBytes)
			gotDL, err := os.ReadFile(dstPath)
			s.Require().NoError(err)
			gotDLSum := sha256.Sum256(gotDL)
			s.Equal(dlSHA, hex.EncodeToString(gotDLSum[:]))

			// 2. 4파트 업로드 중 3번 파트 실패 → --resume 재개 시 1·2번 파트 미재전송 검증
			upSize := int(b.partSize) * 4
			upData := bytes.Repeat([]byte("U"+b.name), upSize/len("U"+b.name)+1)[:upSize]
			upSum := sha256.Sum256(upData)
			upSHA := hex.EncodeToString(upSum[:])
			srcPath := filepath.Join(tmpDir, b.name+"-up.bin")
			s.Require().NoError(os.WriteFile(srcPath, upData, 0o644))
			cpDir := filepath.Join(tmpDir, b.name+"-cp")
			upKey := fmt.Sprintf("%s/%s/up.bin", s.runID, b.name)

			flakyUP := &intFlakyStore{Store: b.store, failPart: 3}
			flakyUP.failOnce.Store(true)
			syncerUP := ossfs.NewSyncer(flakyUP)
			upOpts := ossfs.SyncOptions{
				PartSize:      b.partSize,
				Resume:        true,
				CheckpointDir: cpDir,
			}
			_, err = syncerUP.UploadFile(s.ctx, srcPath, upKey, upOpts)
			s.Require().Error(err)

			// 3. 미완료 세션 ListMultipartUploads 조회 확인
			lister, ok := ossfs.AsMultipartLister(b.store)
			s.Require().True(ok)
			uploads, err := lister.ListMultipartUploads(s.ctx, fmt.Sprintf("%s/%s/", s.runID, b.name))
			s.Require().NoError(err)
			s.NotEmpty(uploads, "%s should report active incomplete upload", b.name)

			flakyUP.mu.Lock()
			flakyUP.parts = nil
			flakyUP.mu.Unlock()

			evUP, err := syncerUP.UploadFile(s.ctx, srcPath, upKey, upOpts)
			s.Require().NoError(err)
			s.Equal(ossfs.ReasonResumed, evUP.Reason)
			s.Equal(b.partSize*2, evUP.ResumedBytes)
			flakyUP.mu.Lock()
			sentParts := append([]int(nil), flakyUP.parts...)
			flakyUP.mu.Unlock()
			s.Equal([]int{3, 4}, sentParts)

			st, err := b.store.Stat(s.ctx, upKey)
			s.Require().NoError(err)
			s.Equal(int64(upSize), st.Size)
			s.Equal(upSHA, st.Checksums.SHA256)

			// 4. 별도 미완료 세션 생성 후 List → Abort 정리 후 0건 검증
			abortKey := fmt.Sprintf("%s/%s/orphan.bin", s.runID, b.name)
			uploader, ok := ossfs.AsMultipartUploader(b.store)
			s.Require().True(ok)
			uid, err := uploader.CreateMultipart(s.ctx, abortKey, ossfs.MultipartInitOptions{})
			s.Require().NoError(err)
			_, err = uploader.UploadPart(s.ctx, abortKey, uid, 1, bytes.NewReader([]byte("orphan-part")), 11, "")
			s.Require().NoError(err)

			before, err := lister.ListMultipartUploads(s.ctx, fmt.Sprintf("%s/%s/orphan.bin", s.runID, b.name))
			s.Require().NoError(err)
			s.Len(before, 1)

			s.Require().NoError(uploader.AbortMultipart(s.ctx, abortKey, uid))
			after, err := lister.ListMultipartUploads(s.ctx, fmt.Sprintf("%s/%s/orphan.bin", s.runID, b.name))
			s.Require().NoError(err)
			s.Empty(after)
		})
	}
}

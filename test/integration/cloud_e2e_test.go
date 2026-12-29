//go:build cloud_e2e

// Package integration의 실 클라우드 계정 E2E 검증 스위트다.
// 환경 변수가 하나도 지정되지 않으면 테스트를 자동으로 건너뛴다.
package integration

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/jjang-go/oss/internal/migrate"
	"github.com/jjang-go/oss/pkg/ossfs"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/azblob"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/gcs"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/s3"
)

type cloudTarget struct {
	name   string
	driver string
	bucket string
	region string
	store  ossfs.Store
}

type CloudE2ESuite struct {
	suite.Suite
	ctx     context.Context
	prefix  string
	runID   string
	targets []cloudTarget
}

func TestCloudE2E(t *testing.T) {
	targets, err := openConfiguredTargets(context.Background())
	if err != nil {
		t.Fatalf("failed to open cloud E2E targets: %v", err)
	}
	if len(targets) == 0 {
		t.Skip("no cloud E2E targets configured")
	}
	suite.Run(t, &CloudE2ESuite{
		ctx:     context.Background(),
		targets: targets,
	})
}

func openConfiguredTargets(ctx context.Context) ([]cloudTarget, error) {
	var out []cloudTarget

	if bucket := strings.TrimSpace(os.Getenv("OSS_E2E_AWS_BUCKET")); bucket != "" {
		region := strings.TrimSpace(os.Getenv("OSS_E2E_AWS_REGION"))
		if region == "" {
			region = "us-east-1"
		}
		store, err := ossfs.Open(ctx, ossfs.DriverConfig{
			Driver: "s3",
			Bucket: bucket,
			Region: region,
			Auth: ossfs.AuthConfig{
				Mode:    "native",
				Profile: strings.TrimSpace(os.Getenv("OSS_E2E_AWS_PROFILE")),
			},
		})
		if err != nil {
			return nil, fmt.Errorf("aws s3: %w", err)
		}
		out = append(out, cloudTarget{name: "aws-s3", driver: "s3", bucket: bucket, region: region, store: store})
	}

	if account := strings.TrimSpace(os.Getenv("OSS_E2E_AZURE_ACCOUNT")); account != "" {
		container := strings.TrimSpace(os.Getenv("OSS_E2E_AZURE_CONTAINER"))
		if container == "" {
			return nil, fmt.Errorf("azblob: OSS_E2E_AZURE_CONTAINER is required")
		}
		store, err := ossfs.Open(ctx, ossfs.DriverConfig{
			Driver: "azblob",
			Bucket: container,
			Auth: ossfs.AuthConfig{
				Mode:      "native",
				AccessKey: account,
			},
		})
		if err != nil {
			return nil, fmt.Errorf("azblob: %w", err)
		}
		out = append(out, cloudTarget{name: "azure-blob", driver: "azblob", bucket: container, store: store})
	}

	if bucket := strings.TrimSpace(os.Getenv("OSS_E2E_GCS_BUCKET")); bucket != "" {
		store, err := ossfs.Open(ctx, ossfs.DriverConfig{
			Driver: "gcs",
			Bucket: bucket,
			Auth: ossfs.AuthConfig{
				Mode: "native",
			},
		})
		if err != nil {
			return nil, fmt.Errorf("gcs: %w", err)
		}
		out = append(out, cloudTarget{name: "gcp-gcs", driver: "gcs", bucket: bucket, store: store})
	}

	return out, nil
}

func (s *CloudE2ESuite) SetupSuite() {
	base := strings.Trim(strings.TrimSpace(os.Getenv("OSS_E2E_PREFIX")), "/")
	if base == "" {
		base = "oss-e2e"
	}
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	s.runID = fmt.Sprintf("%s-%s", time.Now().UTC().Format("20060102T150405Z"), hex.EncodeToString(rnd[:]))
	s.prefix = base + "/" + s.runID + "/"
}

func (s *CloudE2ESuite) TearDownSuite() {
	cleanCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	for _, t := range s.targets {
		// 잔여 객체 삭제
		page, err := t.store.List(cleanCtx, ossfs.ListOptions{Prefix: s.prefix, Recursive: true})
		if err == nil {
			for _, obj := range page.Objects {
				_ = t.store.Delete(cleanCtx, obj.Key)
			}
		}
		// 미완료 멀티파트 세션 중단
		if lister, ok := ossfs.AsMultipartLister(t.store); ok {
			if uploader, ok := ossfs.AsMultipartUploader(t.store); ok {
				if uploads, err := lister.ListMultipartUploads(cleanCtx, s.prefix); err == nil {
					for _, u := range uploads {
						_ = uploader.AbortMultipart(cleanCtx, u.Key, u.UploadID)
					}
				}
			}
		}
		_ = t.store.Close()
	}
}

func (s *CloudE2ESuite) TestCRUDAndChecksum() {
	payload := []byte("oss cloud e2e payload verification")
	for _, t := range s.targets {
		s.Run(t.name, func() {
			key := s.prefix + "crud/sample.txt"
			info, err := t.store.Put(s.ctx, key, bytes.NewReader(payload), ossfs.PutOptions{
				ContentType:   "text/plain",
				ContentLength: int64(len(payload)),
			})
			s.Require().NoError(err)
			s.Equal(int64(len(payload)), info.Size)

			st, err := t.store.Stat(s.ctx, key)
			s.Require().NoError(err)
			s.Equal(key, st.Key)

			rc, _, err := t.store.Get(s.ctx, key, ossfs.GetOptions{RangeEnd: -1})
			s.Require().NoError(err)
			got, err := io.ReadAll(rc)
			_ = rc.Close()
			s.Require().NoError(err)
			s.Equal(payload, got)

			s.Require().NoError(t.store.Delete(s.ctx, key))
		})
	}
}

func (s *CloudE2ESuite) TestMetadata3Tier() {
	for _, t := range s.targets {
		s.Run(t.name, func() {
			updater, ok := ossfs.AsMetadataUpdater(t.store)
			if !ok {
				s.T().Skip("MetadataUpdater not supported")
			}
			key := s.prefix + "meta/item.json"
			_, err := t.store.Put(s.ctx, key, bytes.NewReader([]byte(`{"ok":true}`)), ossfs.PutOptions{
				ContentType: "application/json",
				System:      ossfs.SystemMetadata{CacheControl: "max-age=60"},
				Metadata:    map[string]string{"owner": "e2e", "temp": "remove-me"},
			})
			s.Require().NoError(err)

			updated, err := updater.UpdateMetadata(s.ctx, key, ossfs.MetadataUpdateOptions{
				System:     ossfs.SystemMetadata{CacheControl: "max-age=300"},
				Metadata:   map[string]string{"owner": "platform"},
				DeleteKeys: []string{"temp"},
			})
			s.Require().NoError(err)
			s.Equal("max-age=300", updated.CacheControl)
			s.Equal("platform", updated.Metadata["owner"])
			s.Empty(updated.Metadata["temp"])
		})
	}
}

func (s *CloudE2ESuite) TestUnifiedFilter() {
	dir := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "keep.json"), []byte(`{"a":1}`), 0o600))
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "skip.tmp"), []byte("tmp"), 0o600))

	for _, t := range s.targets {
		s.Run(t.name, func() {
			dstPrefix := s.prefix + "filter/"
			syncer := ossfs.NewSyncer(t.store)
			rep, err := syncer.UploadDir(s.ctx, dir, dstPrefix, ossfs.SyncOptions{
				Filter: ossfs.Filter{IncludeSuffixes: []string{".json"}},
			})
			s.Require().NoError(err)
			s.Equal(1, rep.Uploaded)
			_, err = t.store.Stat(s.ctx, dstPrefix+"keep.json")
			s.Require().NoError(err)
			_, err = t.store.Stat(s.ctx, dstPrefix+"skip.tmp")
			s.ErrorIs(err, ossfs.ErrNotFound)
		})
	}
}

func (s *CloudE2ESuite) TestResumeAndMultipart() {
	payload := bytes.Repeat([]byte("R"), 64*1024)
	for _, t := range s.targets {
		s.Run(t.name, func() {
			key := s.prefix + "resume/file.bin"
			_, err := t.store.Put(s.ctx, key, bytes.NewReader(payload), ossfs.PutOptions{
				ContentLength: int64(len(payload)),
			})
			s.Require().NoError(err)

			outPath := filepath.Join(s.T().TempDir(), "file.bin")
			_, err = ossfs.NewSyncer(t.store).DownloadFile(s.ctx, key, outPath, ossfs.SyncOptions{Resume: true})
			s.Require().NoError(err)
			got, err := os.ReadFile(outPath)
			s.Require().NoError(err)
			s.Equal(payload, got)

			lister, okL := ossfs.AsMultipartLister(t.store)
			uploader, okU := ossfs.AsMultipartUploader(t.store)
			if !okL || !okU {
				return
			}
			mpKey := s.prefix + "resume/incomplete.bin"
			uid, err := uploader.CreateMultipart(s.ctx, mpKey, ossfs.MultipartInitOptions{})
			s.Require().NoError(err)
			defer func() { _ = uploader.AbortMultipart(s.ctx, mpKey, uid) }()

			uploads, err := lister.ListMultipartUploads(s.ctx, s.prefix+"resume/")
			s.Require().NoError(err)
			s.NotEmpty(uploads)
		})
	}
}

func (s *CloudE2ESuite) TestDeltaAndFastCDC() {
	data := bytes.Repeat([]byte("0123456789abcdef"), 16*1024)
	for _, t := range s.targets {
		s.Run(t.name, func() {
			delta, ok := ossfs.AsDeltaUploader(t.store)
			if !ok {
				s.T().Skip("DeltaUploader not supported")
			}
			for _, mode := range []ossfs.ChunkingMode{ossfs.ChunkingFixed, ossfs.ChunkingCDC} {
				key := fmt.Sprintf("%sdelta/%s.bin", s.prefix, mode)
				res, err := delta.PutDelta(s.ctx, key, bytes.NewReader(data), int64(len(data)), ossfs.DeltaUploadOptions{
					Chunking: mode,
				})
				s.Require().NoError(err)
				s.Equal(int64(len(data)), res.Object.Size)
			}
		})
	}
}

func (s *CloudE2ESuite) TestCrossCSPMigration() {
	if len(s.targets) < 2 {
		s.T().Skip("at least 2 cloud targets are required for cross-CSP migration")
	}
	src := s.targets[0]
	dst := s.targets[1]

	srcPrefix := s.prefix + "mig-src/"
	dstPrefix := s.prefix + "mig-dst/"
	_, err := src.store.Put(s.ctx, srcPrefix+"doc.txt", bytes.NewReader([]byte("cross-csp")), ossfs.PutOptions{
		ContentType: "text/plain",
		Metadata:    map[string]string{"source-csp": src.driver},
	})
	s.Require().NoError(err)

	eng := migrate.NewEngine()
	rep, err := eng.Run(s.ctx,
		migrate.Endpoint{Name: src.name, Driver: src.driver, Bucket: src.bucket, Region: src.region, Store: src.store},
		migrate.Endpoint{Name: dst.name, Driver: dst.driver, Bucket: dst.bucket, Region: dst.region, Store: dst.store},
		srcPrefix, dstPrefix,
		migrate.Options{MetadataMode: ossfs.MetadataModeBestEffort},
	)
	s.Require().NoError(err)
	s.Equal(1, rep.Migrated)

	st, err := dst.store.Stat(s.ctx, dstPrefix+"doc.txt")
	s.Require().NoError(err)
	s.Equal(src.driver, st.Metadata["source-csp"])
}

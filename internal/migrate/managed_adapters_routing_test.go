package migrate_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jjang-go/oss/internal/migrate"
	"github.com/jjang-go/oss/internal/migrate/azmover"
	"github.com/jjang-go/oss/internal/migrate/datasync"
	"github.com/jjang-go/oss/internal/migrate/r2slurper"
	"github.com/jjang-go/oss/internal/migrate/sts"
	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/memory"
)

type stubManifestBatchProvider struct {
	name      string
	direction migrate.TransferDirection
	srcDriver string
	dstDriver string
	fail      bool
	seenKey   string
}

func (s *stubManifestBatchProvider) Name() string { return s.name }
func (s *stubManifestBatchProvider) Capabilities() migrate.ManagedCapabilities {
	return migrate.ManagedCapabilities{
		Direction:        s.direction,
		SupportsPrefix:   true,
		SupportsManifest: true,
		ManifestLocation: "dst",
	}
}
func (s *stubManifestBatchProvider) CanHandle(src, dst migrate.Endpoint) bool {
	return src.Driver == s.srcDriver && dst.Driver == s.dstDriver
}
func (s *stubManifestBatchProvider) RunBatch(_ context.Context, req migrate.ManagedBatchRequest, _ migrate.Options) error {
	s.seenKey = req.ManifestKey
	if s.fail {
		return errors.New("simulated batch failure")
	}
	return nil
}

func TestManagedAdaptersRoutingPriority(t *testing.T) {
	migrate.ResetManagedProviders()
	defer migrate.ResetManagedProviders()

	// Push 어댑터를 먼저 등록해도 목적지 Pull 어댑터가 항상 우선 선택되어야 한다.
	datasync.RegisterAll(datasync.Config{Region: "ap-northeast-2"})
	migrate.RegisterManagedBatchProvider(sts.NewProvider(sts.Config{ProjectID: "demo-gcp"}))
	migrate.RegisterManagedBatchProvider(r2slurper.NewProvider(r2slurper.Config{
		AccountID:  "acct-1",
		APIToken:   "tok-1",
		APIBaseURL: "https://mock.cf.local",
	}))
	migrate.RegisterManagedBatchProvider(azmover.NewProvider(azmover.Config{
		SubscriptionID:   "sub-1",
		ResourceGroup:    "rg-1",
		StorageMoverName: "sm-1",
		ProjectName:      "proj-1",
		APIBaseURL:       "https://mock.az.local",
	}))

	s3EP := migrate.Endpoint{Name: "aws", Driver: "s3", Bucket: "b-s3", Region: "ap-northeast-2"}
	gcsEP := migrate.Endpoint{Name: "gcs", Driver: "gcs", Bucket: "b-gcs"}
	r2EP := migrate.Endpoint{Name: "r2", Driver: "s3-compat", Bucket: "b-r2", EndpointURL: "https://acct-1.r2.cloudflarestorage.com"}
	azEP := migrate.Endpoint{Name: "az", Driver: "azblob", Bucket: "b-az"}

	p, ok := migrate.FindManagedBatchProvider(s3EP, gcsEP)
	require.True(t, ok)
	assert.Equal(t, "gcp-sts", p.Name())

	p, ok = migrate.FindManagedBatchProvider(gcsEP, s3EP)
	require.True(t, ok)
	assert.Equal(t, "aws-datasync-pull", p.Name())

	p, ok = migrate.FindManagedBatchProvider(s3EP, r2EP)
	require.True(t, ok)
	assert.Equal(t, "cloudflare-r2-slurper", p.Name())

	p, ok = migrate.FindManagedBatchProvider(s3EP, azEP)
	require.True(t, ok)
	assert.Equal(t, "azure-storage-mover", p.Name())

	// STS가 없을 때는 출발지 DataSync Push로 자동 폴백해야 한다.
	migrate.ResetManagedProviders()
	datasync.RegisterAll(datasync.Config{Region: "ap-northeast-2"})
	p, ok = migrate.FindManagedBatchProvider(s3EP, gcsEP)
	require.True(t, ok)
	assert.Equal(t, "aws-datasync-push", p.Name())
}

func TestManagedTempManifestCleanupOnSuccessAndFailure(t *testing.T) {
	ctx := context.Background()
	srcMem := memory.New(0)
	dstMem := memory.New(0)
	_, err := srcMem.Put(ctx, "a.json", bytes.NewReader([]byte("{}")), ossfs.PutOptions{})
	require.NoError(t, err)
	_, err = srcMem.Put(ctx, "b.txt", bytes.NewReader([]byte("x")), ossfs.PutOptions{})
	require.NoError(t, err)

	srcEP := migrate.Endpoint{Name: "src", Driver: "s3", Bucket: "b-src", Store: srcMem}
	dstEP := migrate.Endpoint{Name: "dst", Driver: "azblob", Bucket: "b-dst", Store: dstMem}

	eng := migrate.NewEngine()
	for _, tc := range []struct {
		name string
		fail bool
	}{
		{name: "success", fail: false},
		{name: "failure", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			migrate.ResetManagedProviders()
			defer migrate.ResetManagedProviders()
			stub := &stubManifestBatchProvider{
				name:      "stub-pull",
				direction: migrate.DirectionPull,
				srcDriver: "s3",
				dstDriver: "azblob",
				fail:      tc.fail,
			}
			migrate.RegisterManagedBatchProvider(stub)

			_, runErr := eng.Run(ctx, srcEP, dstEP, "", "", migrate.Options{
				StrategyName: "managed",
				Filter:       migrate.FilterOptions{Keys: []string{"a.json"}},
			})
			if tc.fail {
				require.Error(t, runErr)
			} else {
				require.NoError(t, runErr)
			}
			require.NotEmpty(t, stub.seenKey)

			// 성공·실패 모두에서 임시 매니페스트 CSV가 삭제돼야 한다.
			page, err := dstMem.List(ctx, ossfs.ListOptions{Prefix: ".oss-tmp/manifests/", Recursive: true})
			require.NoError(t, err)
			assert.Empty(t, page.Objects)
		})
	}
}

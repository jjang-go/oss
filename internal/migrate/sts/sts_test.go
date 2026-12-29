package sts_test

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"

	"cloud.google.com/go/longrunning/autogen/longrunningpb"
	storagetransfer "cloud.google.com/go/storagetransfer/apiv1"
	"cloud.google.com/go/storagetransfer/apiv1/storagetransferpb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	statuspb "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/jjang-go/oss/internal/migrate"
	"github.com/jjang-go/oss/internal/migrate/sts"
	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/memory"
)

type fakeSTSServer struct {
	storagetransferpb.UnimplementedStorageTransferServiceServer
	longrunningpb.UnimplementedOperationsServer

	mu         sync.Mutex
	createdJob *storagetransferpb.TransferJob
	ranJobName string
	failLRO    bool
}

func (f *fakeSTSServer) CreateTransferJob(_ context.Context, req *storagetransferpb.CreateTransferJobRequest) (*storagetransferpb.TransferJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	job := req.GetTransferJob()
	job.Name = "transferJobs/job-123"
	f.createdJob = job
	return job, nil
}

func (f *fakeSTSServer) RunTransferJob(_ context.Context, req *storagetransferpb.RunTransferJobRequest) (*longrunningpb.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ranJobName = req.GetJobName()
	op := &longrunningpb.Operation{
		Name: "transferOperations/op-123",
		Done: true,
	}
	if f.failLRO {
		op.Result = &longrunningpb.Operation_Error{
			Error: &statuspb.Status{
				Code:    13,
				Message: "simulated STS transfer failure",
			},
		}
	} else {
		respAny, _ := anypb.New(&emptypb.Empty{})
		op.Result = &longrunningpb.Operation_Response{Response: respAny}
	}
	return op, nil
}

func startFakeSTS(t *testing.T, srv *fakeSTSServer) (string, func()) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	g := grpc.NewServer()
	storagetransferpb.RegisterStorageTransferServiceServer(g, srv)
	longrunningpb.RegisterOperationsServer(g, srv)
	go func() { _ = g.Serve(lis) }()
	return lis.Addr().String(), func() {
		g.Stop()
		_ = lis.Close()
	}
}

type mockPushProvider struct{}

func (mockPushProvider) Name() string { return "aws-push" }
func (mockPushProvider) Capabilities() migrate.ManagedCapabilities {
	return migrate.ManagedCapabilities{Direction: migrate.DirectionPush, SupportsPrefix: true}
}
func (mockPushProvider) CanHandle(_, _ migrate.Endpoint) bool                         { return true }
func (mockPushProvider) RunBatch(context.Context, migrate.ManagedBatchRequest, migrate.Options) error {
	return nil
}

func TestSTSPullPriorityPushRejectionAndManifestLifecycle(t *testing.T) {
	ctx := context.Background()
	fake := &fakeSTSServer{}
	addr, stop := startFakeSTS(t, fake)
	defer stop()

	factory := func(ctx context.Context) (*storagetransfer.Client, error) {
		conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			return nil, err
		}
		return storagetransfer.NewClient(ctx, option.WithGRPCConn(conn))
	}

	provider := sts.NewProvider(sts.Config{
		ProjectID:     "demo-project",
		ClientFactory: factory,
	})

	migrate.ResetManagedProviders()
	defer migrate.ResetManagedProviders()
	// Push 프로바이더를 먼저 등록해도 gcp-sts(Pull)가 항상 우선 선택되어야 한다.
	migrate.RegisterManagedBatchProvider(mockPushProvider{})
	migrate.RegisterManagedBatchProvider(provider)

	srcMem := memory.New(0)
	dstMem := memory.New(0)
	for _, k := range []string{"data/a.json", "data/b.json", "data/ignore.tmp"} {
		_, err := srcMem.Put(ctx, k, strings.NewReader("payload-"+k), ossfs.PutOptions{})
		require.NoError(t, err)
	}

	s3EP := migrate.Endpoint{Name: "aws", Driver: "s3", Bucket: "src-s3", Store: srcMem}
	gcsEP := migrate.Endpoint{Name: "gcp", Driver: "gcs", Bucket: "dst-gcs", Store: dstMem}

	// 1. Pull 우선 선택 검증
	chosen, ok := migrate.FindManagedBatchProvider(s3EP, gcsEP)
	require.True(t, ok)
	assert.Equal(t, "gcp-sts", chosen.Name())

	// 2. GCS -> S3 방향(Push/Export)에서는 선택되면 안 된다.
	assert.False(t, provider.CanHandle(gcsEP, s3EP))

	eng := migrate.NewEngine()

	// 3. 소량 전송 임계치 미달 auto 모드 → stream 폴백
	smallRep, err := eng.Run(ctx, s3EP, gcsEP, "data/", "dest/", migrate.Options{StrategyName: "auto"})
	require.NoError(t, err)
	assert.Equal(t, "stream", smallRep.Strategy)
	assert.Equal(t, ossfs.ReasonBelowManagedThreshold, smallRep.FallbackReason)

	// 4. Glob 부분 이전 시 임시 CSV 매니페스트 업로드 → STS 요청 전달 → 성공 후 자동 삭제 검증
	dstMem2 := memory.New(0)
	gcsEP2 := migrate.Endpoint{Name: "gcp", Driver: "gcs", Bucket: "dst-gcs", Store: dstMem2}
	rep, err := eng.Run(ctx, s3EP, gcsEP2, "data/", "dest/", migrate.Options{
		StrategyName:            "auto",
		DisableManagedThreshold: true,
		Filter: migrate.FilterOptions{
			Include: []string{"*.json"},
			Exclude: []string{"*.tmp"},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "managed", rep.Strategy)
	assert.False(t, rep.RelaysThroughLocal)
	assert.Equal(t, 2, rep.Migrated)

	require.NotNil(t, fake.createdJob)
	assert.Equal(t, "transferJobs/job-123", fake.ranJobName)
	assert.Equal(t, "src-s3", fake.createdJob.GetTransferSpec().GetAwsS3DataSource().GetBucketName())
	assert.Equal(t, "dst-gcs", fake.createdJob.GetTransferSpec().GetGcsDataSink().GetBucketName())
	assert.True(t, strings.HasPrefix(fake.createdJob.GetTransferSpec().GetTransferManifest().GetLocation(), "gs://dst-gcs/.oss-tmp/manifests/"))

	leftovers, err := dstMem2.List(ctx, ossfs.ListOptions{Prefix: ".oss-tmp/manifests/", Recursive: true})
	require.NoError(t, err)
	assert.Empty(t, leftovers.Objects)

	// 5. LRO 실패 시에도 임시 CSV 매니페스트가 반드시 삭제돼야 한다.
	fake.failLRO = true
	_, err = eng.Run(ctx, s3EP, gcsEP2, "data/", "dest/", migrate.Options{
		StrategyName:            "managed",
		DisableManagedThreshold: true,
		Filter:                  migrate.FilterOptions{Keys: []string{"a.json"}},
	})
	require.Error(t, err)
	leftovers, err = dstMem2.List(ctx, ossfs.ListOptions{Prefix: ".oss-tmp/manifests/", Recursive: true})
	require.NoError(t, err)
	assert.Empty(t, leftovers.Objects)
}

func TestSTSLoopbackProtection(t *testing.T) {
	t.Setenv("OSS_GCP_PROJECT", "real-project")
	p := sts.NewProvider(sts.Config{})
	assert.False(t, p.CanHandle(
		migrate.Endpoint{Name: "m", Driver: "s3-compat", Bucket: "b", EndpointURL: "http://127.0.0.1:19000"},
		migrate.Endpoint{Name: "g", Driver: "gcs", Bucket: "gb", EndpointURL: "https://storage.googleapis.com"},
	))
	assert.False(t, p.CanHandle(
		migrate.Endpoint{Name: "s", Driver: "s3", Bucket: "b"},
		migrate.Endpoint{Name: "g", Driver: "gcs", Bucket: "gb", EndpointURL: "http://127.0.0.1:19300"},
	))
	assert.True(t, p.CanHandle(
		migrate.Endpoint{Name: "s", Driver: "s3", Bucket: "b"},
		migrate.Endpoint{Name: "g", Driver: "gcs", Bucket: "gb"},
	))
}

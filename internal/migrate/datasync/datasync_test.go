package datasync_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jjang-go/oss/internal/migrate"
	"github.com/jjang-go/oss/internal/migrate/datasync"
	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/memory"
)

type fakeDataSyncClient struct {
	locations []datasync.LocationSpec
	tasks     []datasync.TaskSpec
	started   []string
	waited    []string
	waitErr   error
}

func (f *fakeDataSyncClient) CreateLocation(_ context.Context, spec datasync.LocationSpec) (string, error) {
	f.locations = append(f.locations, spec)
	return "arn:aws:datasync:ap-northeast-2:123456789012:location/loc-" + spec.Bucket, nil
}

func (f *fakeDataSyncClient) CreateTask(_ context.Context, spec datasync.TaskSpec) (string, error) {
	f.tasks = append(f.tasks, spec)
	return "arn:aws:datasync:ap-northeast-2:123456789012:task/task-1", nil
}

func (f *fakeDataSyncClient) StartTaskExecution(_ context.Context, taskARN string) (string, error) {
	f.started = append(f.started, taskARN)
	return taskARN + "/execution/exec-1", nil
}

func (f *fakeDataSyncClient) WaitTaskExecution(_ context.Context, execARN string) error {
	f.waited = append(f.waited, execARN)
	return f.waitErr
}

func TestDataSyncPullAndPushCanHandle(t *testing.T) {
	pull := datasync.NewPullProvider(datasync.Config{Region: "ap-northeast-2"})
	push := datasync.NewPushProvider(datasync.Config{Region: "ap-northeast-2"})

	assert.Equal(t, "aws-datasync-pull", pull.Name())
	assert.Equal(t, migrate.DirectionPull, pull.Capabilities().Direction)
	assert.Equal(t, "dst", pull.Capabilities().ManifestLocation)

	assert.Equal(t, "aws-datasync-push", push.Name())
	assert.Equal(t, migrate.DirectionPush, push.Capabilities().Direction)
	assert.Equal(t, "src", push.Capabilities().ManifestLocation)

	s3EP := migrate.Endpoint{Driver: "s3", Bucket: "aws-b", Region: "ap-northeast-2"}
	gcsEP := migrate.Endpoint{Driver: "gcs", Bucket: "gcp-b"}
	localEP := migrate.Endpoint{Driver: "s3-compat", Bucket: "local", EndpointURL: "http://127.0.0.1:9000"}

	assert.True(t, pull.CanHandle(gcsEP, s3EP))
	assert.False(t, pull.CanHandle(s3EP, gcsEP))
	assert.True(t, push.CanHandle(s3EP, gcsEP))
	assert.False(t, push.CanHandle(gcsEP, s3EP))

	// 운영 모드(ClientFactory == nil)에서는 로컬 에뮬레이터 엔드포인트를 차단한다.
	assert.False(t, pull.CanHandle(localEP, s3EP))
	assert.False(t, push.CanHandle(s3EP, localEP))
}

func TestDataSyncRunBatchSuccessAndFailure(t *testing.T) {
	ctx := context.Background()
	fake := &fakeDataSyncClient{}
	pull := datasync.NewPullProvider(datasync.Config{
		Region:        "us-east-1",
		ClientFactory: func(context.Context) (datasync.Client, error) { return fake, nil },
	})

	req := migrate.ManagedBatchRequest{
		Src:              migrate.Endpoint{Name: "src", Driver: "gcs", Bucket: "g-src"},
		Dst:              migrate.Endpoint{Name: "dst", Driver: "s3", Bucket: "s-dst", Region: "us-east-1", Store: memory.New(0)},
		SrcPrefix:        "logs/",
		DstPrefix:        "archive/",
		Filter:           migrate.FilterOptions{Include: []string{"*.parquet"}},
		ManifestLocation: "dst",
		ManifestKey:      ".oss-tmp/manifests/mig-1.csv",
	}

	require.NoError(t, pull.RunBatch(ctx, req, migrate.Options{}))
	require.Len(t, fake.locations, 2)
	require.Len(t, fake.tasks, 1)
	assert.Equal(t, []string{"*.parquet"}, fake.tasks[0].IncludeGlobs)
	assert.Equal(t, ".oss-tmp/manifests/mig-1.csv", fake.tasks[0].ManifestKey)
	assert.Equal(t, []string{"arn:aws:datasync:ap-northeast-2:123456789012:task/task-1"}, fake.started)
	assert.Len(t, fake.waited, 1)

	fake.waitErr = errors.New("execution failed")
	err := pull.RunBatch(ctx, req, migrate.Options{Logger: nil})
	require.ErrorContains(t, err, "execution failed")

	// 미사용 import 방지 확인용 컴파일 보장
	var _ ossfs.Store = req.Dst.Store
}

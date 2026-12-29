package migrate

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"sync"

	"go.uber.org/zap"

	"github.com/jjang-go/oss/pkg/ossfs"
)

const (
	// DefaultPartConcurrency는 대용량 객체 병렬 Range 멀티파트 스트리밍의 기본 파트 동시성이다.
	DefaultPartConcurrency = 4
	maxMultipartParts      = 10000
)

// StreamingWorkerStrategy는 디스크를 거치지 않는 io.Pipe 스트리밍과
// 대용량 객체 병렬 Range 멀티파트 스트리밍을 함께 제공한다.
type StreamingWorkerStrategy struct{}

func (StreamingWorkerStrategy) Name() string             { return "stream" }
func (StreamingWorkerStrategy) RelaysThroughLocal() bool { return true }
func (StreamingWorkerStrategy) CanHandle(_, _ Endpoint) bool {
	return true
}

func (StreamingWorkerStrategy) MigrateObject(ctx context.Context, src, dst Endpoint, obj ossfs.ObjectInfo, dstKey string, opts Options) error {
	partConcurrency := opts.PartConcurrency
	if partConcurrency <= 0 {
		partConcurrency = DefaultPartConcurrency
	}
	partSize := effectivePartSize(dst.Driver, opts.PartSize, obj.Size)

	if uploader, ok := ossfs.AsMultipartUploader(dst.Store); ok && obj.Size > partSize && partConcurrency > 1 {
		return migrateParallelMultipart(ctx, src, dst, uploader, obj, dstKey, partConcurrency, opts)
	}
	return migratePipeStream(ctx, src, dst, obj, dstKey, partSize, opts)
}

func effectivePartSize(dstDriver string, requested, objSize int64) int64 {
	partSize := requested
	if partSize <= 0 {
		partSize = ossfs.DefaultPartSize
	}
	if (dstDriver == "s3" || dstDriver == "s3-compat") && partSize < ossfs.MinPartSize {
		partSize = ossfs.MinPartSize
	}
	if objSize > 0 {
		minForLimit := (objSize + maxMultipartParts - 1) / maxMultipartParts
		if partSize < minForLimit {
			partSize = minForLimit
		}
	}
	return partSize
}

func migratePipeStream(ctx context.Context, src, dst Endpoint, obj ossfs.ObjectInfo, dstKey string, partSize int64, opts Options) error {
	mode := opts.MetadataMode
	if mode == "" {
		mode = ossfs.MetadataModeBestEffort
	}

	rc, getInfo, err := src.Store.Get(ctx, obj.Key, ossfs.GetOptions{RangeEnd: -1})
	if err != nil {
		return err
	}

	sys := getInfo.SystemMetadata()
	if sys.ContentType == "" {
		sys.ContentType = obj.ContentType
	}
	prep, pErr := ossfs.PrepareTransferMetadata(dst.Driver, sys, getInfo.Metadata, mode)
	if pErr != nil {
		_ = rc.Close()
		return fmt.Errorf("migrate: metadata check failed for %q -> %q: %w", obj.Key, dstKey, pErr)
	}
	if opts.Logger != nil {
		for _, w := range prep.Warnings {
			opts.Logger.Warn("metadata adjusted during transfer",
				zap.String("src_key", obj.Key),
				zap.String("dst_key", dstKey),
				zap.String("reason", w),
			)
		}
	}

	pr, pw := io.Pipe()
	copyErrCh := make(chan error, 1)
	go func() {
		_, cErr := io.Copy(pw, rc)
		_ = rc.Close()
		_ = pw.CloseWithError(cErr)
		copyErrCh <- cErr
	}()

	putOpts := ossfs.PutOptions{
		ContentType:    prep.System.ContentType,
		System:         prep.System,
		ContentLength:  getInfo.Size,
		ChecksumSHA256: objSHA256(getInfo),
		Metadata:       prep.Metadata,
		PartSize:       partSize,
	}
	if putOpts.ContentLength == 0 {
		putOpts.ContentLength = obj.Size
	}

	_, putErr := dst.Store.Put(ctx, dstKey, pr, putOpts)
	// Put이 먼저 실패하거나 조기 종료하면 파이프 읽기를 닫아 copy goroutine이 멈추지 않게 한다.
	_ = pr.CloseWithError(putErr)
	copyErr := <-copyErrCh
	if putErr != nil {
		return putErr
	}
	return copyErr
}

func migrateParallelMultipart(
	ctx context.Context,
	src, dst Endpoint,
	uploader ossfs.MultipartUploader,
	obj ossfs.ObjectInfo,
	dstKey string,
	partConcurrency int,
	opts Options,
) error {
	meta, err := src.Store.Stat(ctx, obj.Key)
	if err != nil {
		return err
	}
	partSize := effectivePartSize(dst.Driver, opts.PartSize, meta.Size)
	if meta.Size <= partSize {
		return migratePipeStream(ctx, src, dst, meta, dstKey, partSize, opts)
	}

	mode := opts.MetadataMode
	if mode == "" {
		mode = ossfs.MetadataModeBestEffort
	}
	sys := meta.SystemMetadata()
	if sys.ContentType == "" {
		sys.ContentType = obj.ContentType
	}
	prep, err := ossfs.PrepareTransferMetadata(dst.Driver, sys, meta.Metadata, mode)
	if err != nil {
		return fmt.Errorf("migrate: metadata check failed for %q -> %q: %w", obj.Key, dstKey, err)
	}
	if opts.Logger != nil {
		for _, w := range prep.Warnings {
			opts.Logger.Warn("metadata adjusted during transfer",
				zap.String("src_key", obj.Key),
				zap.String("dst_key", dstKey),
				zap.String("reason", w),
			)
		}
	}
	initOpts := ossfs.MultipartInitOptions{
		ContentType:    prep.System.ContentType,
		System:         prep.System,
		ChecksumSHA256: objSHA256(meta),
		Metadata:       prep.Metadata,
	}

	uploadID, err := uploader.CreateMultipart(ctx, dstKey, initOpts)
	if err != nil {
		return err
	}
	completed := false
	defer func() {
		if !completed {
			_ = uploader.AbortMultipart(context.WithoutCancel(ctx), dstKey, uploadID)
		}
	}()

	numParts := int((meta.Size + partSize - 1) / partSize)
	results := make([]ossfs.CompletedPart, numParts)
	jobs := make(chan int, numParts)
	for i := 0; i < numParts; i++ {
		jobs <- i
	}
	close(jobs)

	workers := partConcurrency
	if workers > numParts {
		workers = numParts
	}

	expectedETag := ossfs.CleanETag(meta.ETag)
	partCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
	)
	setErr := func(e error) {
		errMu.Lock()
		if firstErr == nil {
			firstErr = e
		}
		errMu.Unlock()
		cancel()
	}

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if partCtx.Err() != nil {
					setErr(partCtx.Err())
					return
				}
				start := int64(idx) * partSize
				end := start + partSize - 1
				if end >= meta.Size {
					end = meta.Size - 1
				}
				expectedLen := end - start + 1

				rc, getInfo, gErr := src.Store.Get(partCtx, obj.Key, ossfs.GetOptions{
					RangeStart: start,
					RangeEnd:   end,
				})
				if gErr != nil {
					setErr(gErr)
					return
				}
				if gotETag := ossfs.CleanETag(getInfo.ETag); expectedETag != "" && gotETag != "" && gotETag != expectedETag {
					_ = rc.Close()
					setErr(fmt.Errorf("%w: source object %q changed during transfer (etag %s -> %s)", ossfs.ErrChecksumMismatch, obj.Key, expectedETag, gotETag))
					return
				}

				buf, rErr := io.ReadAll(rc)
				_ = rc.Close()
				if rErr != nil {
					setErr(rErr)
					return
				}
				if int64(len(buf)) != expectedLen {
					setErr(fmt.Errorf("%w: part %d short read expected=%d actual=%d", ossfs.ErrChecksumMismatch, idx+1, expectedLen, len(buf)))
					return
				}

				sum := md5.Sum(buf)
				md5Hex := hex.EncodeToString(sum[:])
				cp, uErr := uploader.UploadPart(partCtx, dstKey, uploadID, idx+1, bytes.NewReader(buf), expectedLen, md5Hex)
				if uErr != nil {
					setErr(uErr)
					return
				}
				results[idx] = cp
			}
		}()
	}
	wg.Wait()

	if firstErr != nil {
		return firstErr
	}
	if _, err := uploader.CompleteMultipart(ctx, dstKey, uploadID, results, initOpts); err != nil {
		return err
	}
	completed = true
	return nil
}

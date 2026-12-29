package s3

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/jjang-go/oss/pkg/ossfs"
)

const (
	maxDeleteBatchSize   = 1000
	maxSingleCopySize    = int64(5) * 1024 * 1024 * 1024 // S3 CopyObject 단일 호출 한도 (5 GiB)
	defaultCopyPartBytes = int64(64) * 1024 * 1024       // UploadPartCopy 기본 파트 크기 (64 MiB)
)

// Store는 AWS S3 / S3 호환 스토리지를 ossfs.Store, ServerSideCopier, BatchDeleter, Presigner, MultipartUploader로 구현한다.
type Store struct {
	client                 *awss3.Client
	presignClient          *awss3.PresignClient
	bucket                 string
	partSize               int64
	disableDefaultChecksum bool
}

// Stat은 HeadObject로 단일 객체 메타데이터와 체크섬 정보를 조회한다.
func (s *Store) Stat(ctx context.Context, key string) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}

	out, err := s.client.HeadObject(ctx, &awss3.HeadObjectInput{
		Bucket:       aws.String(s.bucket),
		Key:          aws.String(clean),
		ChecksumMode: types.ChecksumModeEnabled,
	})
	if err != nil {
		return ossfs.ObjectInfo{}, mapS3Error(err, clean)
	}

	etag := aws.ToString(out.ETag)
	cleanedETag := ossfs.CleanETag(etag)
	_, partCount, isMulti := ossfs.ParseMultipartETag(cleanedETag)
	if !isMulti && cleanedETag != "" {
		partCount = 1
	}

	info := ossfs.ObjectInfo{
		Key:                clean,
		Size:               aws.ToInt64(out.ContentLength),
		ModTime:            aws.ToTime(out.LastModified),
		ETag:               cleanedETag,
		ContentType:        aws.ToString(out.ContentType),
		Metadata:           copyMetadata(out.Metadata),
		StorageClass:       string(out.StorageClass),
		MultipartPartCount: partCount,
		Checksums:          extractChecksums(cleanedETag, out.ChecksumSHA256, out.ChecksumCRC32C, out.Metadata),
	}
	return info, nil
}

// List는 ListObjectsV2로 객체 목록 및 가상 디렉터리 프리픽스를 조회한다.
func (s *Store) List(ctx context.Context, opts ossfs.ListOptions) (ossfs.ListPage, error) {
	prefix, err := ossfs.CleanPrefix(opts.Prefix)
	if err != nil {
		return ossfs.ListPage{}, err
	}

	in := &awss3.ListObjectsV2Input{
		Bucket: aws.String(s.bucket),
	}
	if prefix != "" {
		in.Prefix = aws.String(prefix)
	}
	if !opts.Recursive {
		delim := opts.Delimiter
		if delim == "" {
			delim = "/"
		}
		in.Delimiter = aws.String(delim)
	}
	if opts.MaxKeys > 0 {
		in.MaxKeys = aws.Int32(int32(opts.MaxKeys))
	}
	if opts.Cursor != "" {
		in.ContinuationToken = aws.String(opts.Cursor)
	}

	out, err := s.client.ListObjectsV2(ctx, in)
	if err != nil {
		return ossfs.ListPage{}, mapS3Error(err, prefix)
	}

	page := ossfs.ListPage{
		Objects:     make([]ossfs.ObjectInfo, 0, len(out.Contents)),
		Prefixes:    make([]string, 0, len(out.CommonPrefixes)),
		NextCursor:  aws.ToString(out.NextContinuationToken),
		IsTruncated: aws.ToBool(out.IsTruncated),
	}

	for _, cp := range out.CommonPrefixes {
		if p := aws.ToString(cp.Prefix); p != "" {
			page.Prefixes = append(page.Prefixes, p)
		}
	}
	for _, obj := range out.Contents {
		etag := ossfs.CleanETag(aws.ToString(obj.ETag))
		_, partCount, isMulti := ossfs.ParseMultipartETag(etag)
		if !isMulti && etag != "" {
			partCount = 1
		}
		var cs ossfs.Checksums
		if ossfs.IsSinglePartMD5ETag(etag) {
			cs.MD5 = etag
		}
		page.Objects = append(page.Objects, ossfs.ObjectInfo{
			Key:                aws.ToString(obj.Key),
			Size:               aws.ToInt64(obj.Size),
			ModTime:            aws.ToTime(obj.LastModified),
			ETag:               etag,
			Checksums:          cs,
			StorageClass:       string(obj.StorageClass),
			MultipartPartCount: partCount,
		})
	}
	return page, nil
}

// Get은 GetObject로 객체 본문 스트림을 연다. 범위 조회(Range)와 IfNoneMatch를 지원한다.
func (s *Store) Get(ctx context.Context, key string, opts ossfs.GetOptions) (io.ReadCloser, ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return nil, ossfs.ObjectInfo{}, err
	}

	in := &awss3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(clean),
	}
	if opts.RangeStart > 0 || opts.RangeEnd >= 0 {
		if opts.RangeEnd >= 0 {
			in.Range = aws.String(fmt.Sprintf("bytes=%d-%d", opts.RangeStart, opts.RangeEnd))
		} else {
			in.Range = aws.String(fmt.Sprintf("bytes=%d-", opts.RangeStart))
		}
	}
	if opts.IfNoneMatch != "" {
		in.IfNoneMatch = aws.String(fmt.Sprintf(`"%s"`, ossfs.CleanETag(opts.IfNoneMatch)))
	}

	out, err := s.client.GetObject(ctx, in)
	if err != nil {
		return nil, ossfs.ObjectInfo{}, mapS3Error(err, clean)
	}

	cleanedETag := ossfs.CleanETag(aws.ToString(out.ETag))
	_, partCount, isMulti := ossfs.ParseMultipartETag(cleanedETag)
	if !isMulti && cleanedETag != "" {
		partCount = 1
	}

	info := ossfs.ObjectInfo{
		Key:                clean,
		Size:               aws.ToInt64(out.ContentLength),
		ModTime:            aws.ToTime(out.LastModified),
		ETag:               cleanedETag,
		ContentType:        aws.ToString(out.ContentType),
		Metadata:           copyMetadata(out.Metadata),
		StorageClass:       string(out.StorageClass),
		MultipartPartCount: partCount,
		Checksums:          extractChecksums(cleanedETag, out.ChecksumSHA256, out.ChecksumCRC32C, out.Metadata),
	}
	return out.Body, info, nil
}

// Put은 데이터 크기가 partSize 이하이면 단일 PutObject(Content-MD5 포함)로,
// 초과하면 파트별 Content-MD5가 포함된 멀티파트 업로드로 전송한다.
func (s *Store) Put(ctx context.Context, key string, r io.Reader, opts ossfs.PutOptions) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}

	partSize := opts.PartSize
	if partSize <= 0 {
		partSize = s.partSize
	}
	if partSize < ossfs.MinPartSize {
		partSize = ossfs.MinPartSize
	}

	meta := copyMetadata(opts.Metadata)
	if opts.ChecksumSHA256 != "" {
		if meta == nil {
			meta = make(map[string]string)
		}
		meta[ossfs.MetaKeySHA256] = strings.ToLower(strings.TrimSpace(opts.ChecksumSHA256))
	}

	// 길이를 미리 알고 있고 partSize 이하이면 바로 단일 업로드를 수행한다.
	if opts.ContentLength > 0 && opts.ContentLength <= partSize {
		data, err := io.ReadAll(r)
		if err != nil {
			return ossfs.ObjectInfo{}, err
		}
		return s.putSingle(ctx, clean, data, meta, opts)
	}

	// 첫 파트를 최대 partSize+1 바이트 읽어 단일/멀티파트 경로를 결정한다.
	firstChunk := make([]byte, partSize+1)
	n, readErr := io.ReadFull(r, firstChunk)
	if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
		return s.putSingle(ctx, clean, firstChunk[:n], meta, opts)
	}
	if readErr != nil {
		return ossfs.ObjectInfo{}, readErr
	}

	// partSize를 초과했으므로 멀티파트 업로드를 시작한다.
	return s.putMultipart(ctx, clean, firstChunk[:partSize], firstChunk[partSize:], r, partSize, meta, opts)
}

func (s *Store) putSingle(ctx context.Context, key string, data []byte, meta map[string]string, opts ossfs.PutOptions) (ossfs.ObjectInfo, error) {
	var contentMD5B64 string
	if opts.ContentMD5 != "" {
		b64, err := ossfs.HexToBase64(opts.ContentMD5)
		if err != nil {
			return ossfs.ObjectInfo{}, err
		}
		contentMD5B64 = b64
	} else {
		sum := md5.Sum(data)
		contentMD5B64 = base64.StdEncoding.EncodeToString(sum[:])
	}

	in := &awss3.PutObjectInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(key),
		Body:          bytes.NewReader(data),
		ContentLength: aws.Int64(int64(len(data))),
		ContentMD5:    aws.String(contentMD5B64),
		Metadata:      meta,
	}
	if opts.ContentType != "" {
		in.ContentType = aws.String(opts.ContentType)
	}
	// 표준 AWS S3에서는 SDK ChecksumSHA256 헤더도 함께 전송하고, S3 호환에서는 메타데이터(oss-sha256)만 기록해 호환 오류를 피한다.
	if !s.disableDefaultChecksum && opts.ChecksumSHA256 != "" {
		if shaB64, err := ossfs.HexToBase64(opts.ChecksumSHA256); err == nil {
			in.ChecksumSHA256 = aws.String(shaB64)
		}
	}

	out, err := s.client.PutObject(ctx, in)
	if err != nil {
		return ossfs.ObjectInfo{}, mapS3Error(err, key)
	}

	etag := ossfs.CleanETag(aws.ToString(out.ETag))
	info := ossfs.ObjectInfo{
		Key:                key,
		Size:               int64(len(data)),
		ModTime:            time.Now().UTC(),
		ETag:               etag,
		ContentType:        opts.ContentType,
		Metadata:           meta,
		MultipartPartCount: 1,
		Checksums:          extractChecksums(etag, out.ChecksumSHA256, out.ChecksumCRC32C, meta),
	}
	return info, nil
}

func (s *Store) putMultipart(
	ctx context.Context,
	key string,
	firstPart []byte,
	carryOver []byte,
	rest io.Reader,
	partSize int64,
	meta map[string]string,
	opts ossfs.PutOptions,
) (ossfs.ObjectInfo, error) {
	createIn := &awss3.CreateMultipartUploadInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(key),
		Metadata: meta,
	}
	if opts.ContentType != "" {
		createIn.ContentType = aws.String(opts.ContentType)
	}

	created, err := s.client.CreateMultipartUpload(ctx, createIn)
	if err != nil {
		return ossfs.ObjectInfo{}, mapS3Error(err, key)
	}
	uploadID := aws.ToString(created.UploadId)

	// 도중 실패 시 미완료 멀티파트 잔여 데이터가 과금되지 않도록 반드시 Abort를 시도한다.
	abortUpload := func() {
		abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		_, _ = s.client.AbortMultipartUpload(abortCtx, &awss3.AbortMultipartUploadInput{
			Bucket:   aws.String(s.bucket),
			Key:      aws.String(key),
			UploadId: aws.String(uploadID),
		})
	}

	completed := make([]types.CompletedPart, 0)
	var (
		partNum   int32 = 1
		totalSize int64
	)

	uploadOne := func(buf []byte) error {
		sum := md5.Sum(buf)
		md5B64 := base64.StdEncoding.EncodeToString(sum[:])
		upOut, upErr := s.client.UploadPart(ctx, &awss3.UploadPartInput{
			Bucket:        aws.String(s.bucket),
			Key:           aws.String(key),
			UploadId:      aws.String(uploadID),
			PartNumber:    aws.Int32(partNum),
			Body:          bytes.NewReader(buf),
			ContentLength: aws.Int64(int64(len(buf))),
			ContentMD5:    aws.String(md5B64),
		})
		if upErr != nil {
			return mapS3Error(upErr, key)
		}
		completed = append(completed, types.CompletedPart{
			ETag:       upOut.ETag,
			PartNumber: aws.Int32(partNum),
		})
		totalSize += int64(len(buf))
		partNum++
		return nil
	}

	if err := uploadOne(firstPart); err != nil {
		abortUpload()
		return ossfs.ObjectInfo{}, err
	}

	combined := io.MultiReader(bytes.NewReader(carryOver), rest)
	buf := make([]byte, partSize)
	for {
		n, rErr := io.ReadFull(combined, buf)
		if n > 0 {
			if err := uploadOne(buf[:n]); err != nil {
				abortUpload()
				return ossfs.ObjectInfo{}, err
			}
		}
		if rErr == io.EOF || rErr == io.ErrUnexpectedEOF {
			break
		}
		if rErr != nil {
			abortUpload()
			return ossfs.ObjectInfo{}, rErr
		}
	}

	compOut, err := s.client.CompleteMultipartUpload(ctx, &awss3.CompleteMultipartUploadInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(key),
		UploadId: aws.String(uploadID),
		MultipartUpload: &types.CompletedMultipartUpload{
			Parts: completed,
		},
	})
	if err != nil {
		abortUpload()
		return ossfs.ObjectInfo{}, mapS3Error(err, key)
	}

	etag := ossfs.CleanETag(aws.ToString(compOut.ETag))
	info := ossfs.ObjectInfo{
		Key:                key,
		Size:               totalSize,
		ModTime:            time.Now().UTC(),
		ETag:               etag,
		ContentType:        opts.ContentType,
		Metadata:           meta,
		MultipartPartCount: len(completed),
		Checksums:          extractChecksums(etag, compOut.ChecksumSHA256, compOut.ChecksumCRC32C, meta),
	}
	return info, nil
}

// Delete는 단일 객체를 삭제한다.
func (s *Store) Delete(ctx context.Context, key string) error {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return err
	}
	_, err = s.client.DeleteObject(ctx, &awss3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(clean),
	})
	if err != nil {
		return mapS3Error(err, clean)
	}
	return nil
}

// Copy는 S3 서버 내부에서 객체를 복사한다(ServerSideCopier 구현).
// 원본 크기가 5 GiB를 초과하면 CreateMultipartUpload → UploadPartCopy → CompleteMultipartUpload 경로로 자동 전환해
// 대용량 객체도 로컬 중계 없이 복사한다.
func (s *Store) Copy(ctx context.Context, srcKey, dstKey string, opts ossfs.CopyOptions) (ossfs.ObjectInfo, error) {
	srcClean, err := ossfs.CleanKey(srcKey)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	dstClean, err := ossfs.CleanKey(dstKey)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}

	srcBucket := opts.SourceBucket
	if srcBucket == "" {
		srcBucket = s.bucket
	}
	copySource := encodeCopySource(srcBucket, srcClean)

	// 원본 크기를 확인해 5 GiB 초과 시 UploadPartCopy 멀티파트 서버사이드 복사를 수행한다.
	if head, hErr := s.client.HeadObject(ctx, &awss3.HeadObjectInput{
		Bucket: aws.String(srcBucket),
		Key:    aws.String(srcClean),
	}); hErr == nil {
		if size := aws.ToInt64(head.ContentLength); size > maxSingleCopySize {
			return s.copyMultipart(ctx, copySource, dstClean, size, opts)
		}
	}

	in := &awss3.CopyObjectInput{
		Bucket:     aws.String(s.bucket),
		Key:        aws.String(dstClean),
		CopySource: aws.String(copySource),
	}
	if opts.ReplaceMetadata {
		in.MetadataDirective = types.MetadataDirectiveReplace
		in.Metadata = copyMetadata(opts.Metadata)
		if opts.ContentType != "" {
			in.ContentType = aws.String(opts.ContentType)
		}
	}

	out, err := s.client.CopyObject(ctx, in)
	if err != nil {
		return ossfs.ObjectInfo{}, mapS3Error(err, dstClean)
	}

	var etag string
	var modTime time.Time
	if out.CopyObjectResult != nil {
		etag = ossfs.CleanETag(aws.ToString(out.CopyObjectResult.ETag))
		modTime = aws.ToTime(out.CopyObjectResult.LastModified)
	}
	return ossfs.ObjectInfo{
		Key:     dstClean,
		ModTime: modTime,
		ETag:    etag,
	}, nil
}

func (s *Store) copyMultipart(ctx context.Context, copySource, dstKey string, totalSize int64, opts ossfs.CopyOptions) (ossfs.ObjectInfo, error) {
	createIn := &awss3.CreateMultipartUploadInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(dstKey),
	}
	if opts.ReplaceMetadata {
		createIn.Metadata = copyMetadata(opts.Metadata)
		if opts.ContentType != "" {
			createIn.ContentType = aws.String(opts.ContentType)
		}
	}
	created, err := s.client.CreateMultipartUpload(ctx, createIn)
	if err != nil {
		return ossfs.ObjectInfo{}, mapS3Error(err, dstKey)
	}
	uploadID := aws.ToString(created.UploadId)

	abortUpload := func() {
		abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		_, _ = s.client.AbortMultipartUpload(abortCtx, &awss3.AbortMultipartUploadInput{
			Bucket:   aws.String(s.bucket),
			Key:      aws.String(dstKey),
			UploadId: aws.String(uploadID),
		})
	}

	partBytes := defaultCopyPartBytes
	if s.partSize > partBytes {
		partBytes = s.partSize
	}
	completed := make([]types.CompletedPart, 0, (totalSize+partBytes-1)/partBytes)
	var partNum int32 = 1
	for start := int64(0); start < totalSize; start += partBytes {
		end := start + partBytes - 1
		if end >= totalSize {
			end = totalSize - 1
		}
		upOut, upErr := s.client.UploadPartCopy(ctx, &awss3.UploadPartCopyInput{
			Bucket:          aws.String(s.bucket),
			Key:             aws.String(dstKey),
			UploadId:        aws.String(uploadID),
			CopySource:      aws.String(copySource),
			CopySourceRange: aws.String(fmt.Sprintf("bytes=%d-%d", start, end)),
			PartNumber:      aws.Int32(partNum),
		})
		if upErr != nil {
			abortUpload()
			return ossfs.ObjectInfo{}, mapS3Error(upErr, dstKey)
		}
		var etag *string
		if upOut.CopyPartResult != nil {
			etag = upOut.CopyPartResult.ETag
		}
		completed = append(completed, types.CompletedPart{
			ETag:       etag,
			PartNumber: aws.Int32(partNum),
		})
		partNum++
	}

	compOut, err := s.client.CompleteMultipartUpload(ctx, &awss3.CompleteMultipartUploadInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(dstKey),
		UploadId: aws.String(uploadID),
		MultipartUpload: &types.CompletedMultipartUpload{
			Parts: completed,
		},
	})
	if err != nil {
		abortUpload()
		return ossfs.ObjectInfo{}, mapS3Error(err, dstKey)
	}
	return ossfs.ObjectInfo{
		Key:                dstKey,
		Size:               totalSize,
		ModTime:            time.Now().UTC(),
		ETag:               ossfs.CleanETag(aws.ToString(compOut.ETag)),
		MultipartPartCount: len(completed),
	}, nil
}

// DeleteBatch는 DeleteObjects API를 최대 1000개 단위로 나눠 호출한다(BatchDeleter 구현).
func (s *Store) DeleteBatch(ctx context.Context, keys []string) ([]ossfs.DeleteError, error) {
	if len(keys) == 0 {
		return nil, nil
	}

	var delErrs []ossfs.DeleteError
	valid := make([]types.ObjectIdentifier, 0, len(keys))
	for _, k := range keys {
		clean, err := ossfs.CleanKey(k)
		if err != nil {
			delErrs = append(delErrs, ossfs.DeleteError{Key: k, Err: err})
			continue
		}
		valid = append(valid, types.ObjectIdentifier{Key: aws.String(clean)})
	}

	for start := 0; start < len(valid); start += maxDeleteBatchSize {
		end := start + maxDeleteBatchSize
		if end > len(valid) {
			end = len(valid)
		}
		out, err := s.client.DeleteObjects(ctx, &awss3.DeleteObjectsInput{
			Bucket: aws.String(s.bucket),
			Delete: &types.Delete{
				Objects: valid[start:end],
				Quiet:   aws.Bool(false),
			},
		})
		if err != nil {
			return delErrs, mapS3Error(err, "")
		}
		for _, e := range out.Errors {
			delErrs = append(delErrs, ossfs.DeleteError{
				Key: aws.ToString(e.Key),
				Err: fmt.Errorf("%s: %s", aws.ToString(e.Code), aws.ToString(e.Message)),
			})
		}
	}
	return delErrs, nil
}

// PresignGet은 지정한 TTL 동안 유효한 다운로드용 Presigned URL을 발급한다(Presigner 구현).
func (s *Store) PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return "", err
	}
	req, err := s.presignClient.PresignGetObject(ctx, &awss3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(clean),
	}, func(o *awss3.PresignOptions) {
		if ttl > 0 {
			o.Expires = ttl
		}
	})
	if err != nil {
		return "", err
	}
	return req.URL, nil
}

// PresignPut은 지정한 TTL 동안 유효한 업로드용 Presigned URL을 발급한다(Presigner 구현).
func (s *Store) PresignPut(ctx context.Context, key string, ttl time.Duration) (string, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return "", err
	}
	req, err := s.presignClient.PresignPutObject(ctx, &awss3.PutObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(clean),
	}, func(o *awss3.PresignOptions) {
		if ttl > 0 {
			o.Expires = ttl
		}
	})
	if err != nil {
		return "", err
	}
	return req.URL, nil
}

// CreateMultipart는 S3 멀티파트 업로드 세션을 생성하고 UploadId를 반환한다(MultipartUploader 구현).
func (s *Store) CreateMultipart(ctx context.Context, key string, opts ossfs.MultipartInitOptions) (string, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return "", err
	}
	meta := copyMetadata(opts.Metadata)
	if opts.ChecksumSHA256 != "" {
		if meta == nil {
			meta = make(map[string]string)
		}
		meta[ossfs.MetaKeySHA256] = strings.ToLower(strings.TrimSpace(opts.ChecksumSHA256))
	}
	in := &awss3.CreateMultipartUploadInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(clean),
		Metadata: meta,
	}
	if opts.ContentType != "" {
		in.ContentType = aws.String(opts.ContentType)
	}
	out, err := s.client.CreateMultipartUpload(ctx, in)
	if err != nil {
		return "", mapS3Error(err, clean)
	}
	return aws.ToString(out.UploadId), nil
}

// UploadPart는 단일 파트를 버퍼에 읽어 MD5 검증 및 Content-MD5 헤더와 함께 업로드한다(MultipartUploader 구현).
func (s *Store) UploadPart(ctx context.Context, key, uploadID string, partNumber int, r io.Reader, size int64, contentMD5Hex string) (ossfs.CompletedPart, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.CompletedPart{}, err
	}
	if partNumber < 1 {
		return ossfs.CompletedPart{}, fmt.Errorf("%w: part number must be >= 1", ossfs.ErrInvalidKey)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return ossfs.CompletedPart{}, err
	}
	if size > 0 && int64(len(data)) != size {
		return ossfs.CompletedPart{}, fmt.Errorf("%w: part size mismatch expected=%d actual=%d", ossfs.ErrChecksumMismatch, size, len(data))
	}

	sum := md5.Sum(data)
	actualHex := hex.EncodeToString(sum[:])
	if contentMD5Hex != "" && !strings.EqualFold(strings.TrimSpace(contentMD5Hex), actualHex) {
		return ossfs.CompletedPart{}, fmt.Errorf("%w: part md5 expected=%s actual=%s", ossfs.ErrChecksumMismatch, contentMD5Hex, actualHex)
	}
	md5B64 := base64.StdEncoding.EncodeToString(sum[:])

	out, err := s.client.UploadPart(ctx, &awss3.UploadPartInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(clean),
		UploadId:      aws.String(uploadID),
		PartNumber:    aws.Int32(int32(partNumber)),
		Body:          bytes.NewReader(data),
		ContentLength: aws.Int64(int64(len(data))),
		ContentMD5:    aws.String(md5B64),
	})
	if err != nil {
		return ossfs.CompletedPart{}, mapS3Error(err, clean)
	}
	return ossfs.CompletedPart{
		PartNumber: partNumber,
		ETag:       ossfs.CleanETag(aws.ToString(out.ETag)),
	}, nil
}

// CompleteMultipart는 업로드된 파트를 번호 오름차순으로 정렬해 멀티파트 업로드를 확정한다(MultipartUploader 구현).
func (s *Store) CompleteMultipart(ctx context.Context, key, uploadID string, parts []ossfs.CompletedPart, _ ossfs.MultipartInitOptions) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	sorted := make([]ossfs.CompletedPart, len(parts))
	copy(sorted, parts)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].PartNumber < sorted[j].PartNumber })

	completed := make([]types.CompletedPart, 0, len(sorted))
	for _, p := range sorted {
		var etag *string
		if cleanETag := ossfs.CleanETag(p.ETag); cleanETag != "" {
			etag = aws.String(`"` + cleanETag + `"`)
		}
		completed = append(completed, types.CompletedPart{
			PartNumber: aws.Int32(int32(p.PartNumber)),
			ETag:       etag,
		})
	}

	compOut, err := s.client.CompleteMultipartUpload(ctx, &awss3.CompleteMultipartUploadInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(clean),
		UploadId: aws.String(uploadID),
		MultipartUpload: &types.CompletedMultipartUpload{
			Parts: completed,
		},
	})
	if err != nil {
		return ossfs.ObjectInfo{}, mapS3Error(err, clean)
	}
	if st, sErr := s.Stat(ctx, clean); sErr == nil {
		st.MultipartPartCount = len(sorted)
		return st, nil
	}
	return ossfs.ObjectInfo{
		Key:                clean,
		ModTime:            time.Now().UTC(),
		ETag:               ossfs.CleanETag(aws.ToString(compOut.ETag)),
		MultipartPartCount: len(sorted),
	}, nil
}

// AbortMultipart는 부모 컨텍스트가 취소된 상태에서도 미완료 멀티파트 업로드를 회수한다(MultipartUploader 구현).
func (s *Store) AbortMultipart(ctx context.Context, key, uploadID string) error {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return err
	}
	abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	_, err = s.client.AbortMultipartUpload(abortCtx, &awss3.AbortMultipartUploadInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(clean),
		UploadId: aws.String(uploadID),
	})
	if err != nil {
		return mapS3Error(err, clean)
	}
	return nil
}

// Close는 AWS SDK HTTP 클라이언트가 별도 정리를 요구하지 않으므로 nil을 반환한다.
func (s *Store) Close() error { return nil }

func encodeCopySource(bucket, key string) string {
	parts := strings.Split(key, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return url.PathEscape(bucket) + "/" + strings.Join(parts, "/")
}

func extractChecksums(cleanedETag string, sha256B64, crc32cB64 *string, meta map[string]string) ossfs.Checksums {
	var cs ossfs.Checksums
	if ossfs.IsSinglePartMD5ETag(cleanedETag) {
		cs.MD5 = cleanedETag
	}
	if sha256B64 != nil && *sha256B64 != "" {
		if h, err := ossfs.Base64ToHex(*sha256B64); err == nil {
			cs.SHA256 = h
		}
	}
	if cs.SHA256 == "" {
		for k, v := range meta {
			if strings.EqualFold(k, ossfs.MetaKeySHA256) && v != "" {
				cs.SHA256 = strings.ToLower(strings.TrimSpace(v))
				break
			}
		}
	}
	if crc32cB64 != nil && *crc32cB64 != "" {
		if h, err := ossfs.Base64ToHex(*crc32cB64); err == nil {
			cs.CRC32C = h
		}
	}
	return cs
}

func mapS3Error(err error, key string) error {
	if err == nil {
		return nil
	}
	var noSuchKey *types.NoSuchKey
	if errors.As(err, &noSuchKey) {
		return fmt.Errorf("%w: %s", ossfs.ErrNotFound, key)
	}
	var notFound *types.NotFound
	if errors.As(err, &notFound) {
		return fmt.Errorf("%w: %s", ossfs.ErrNotFound, key)
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "NoSuchKey", "NotFound":
			return fmt.Errorf("%w: %s", ossfs.ErrNotFound, key)
		case "BadDigest", "InvalidDigest":
			return fmt.Errorf("%w: %s", ossfs.ErrChecksumMismatch, apiErr.ErrorMessage())
		}
	}
	// HeadObject 404가 API 오류 코드 없이 HTTP 상태 코드로만 내려오는 S3 호환 구현체도 처리한다.
	var respErr *smithyhttp.ResponseError
	if errors.As(err, &respErr) && respErr.HTTPStatusCode() == http.StatusNotFound {
		return fmt.Errorf("%w: %s", ossfs.ErrNotFound, key)
	}
	return err
}

func copyMetadata(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[strings.ToLower(k)] = v
	}
	return dst
}

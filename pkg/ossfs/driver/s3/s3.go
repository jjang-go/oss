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

	userMeta, internalSHA := fromS3WireMetadata(out.Metadata)
	info := ossfs.ObjectInfo{
		Key:                clean,
		Size:               aws.ToInt64(out.ContentLength),
		ModTime:            aws.ToTime(out.LastModified),
		ETag:               cleanedETag,
		Metadata:           userMeta,
		StorageClass:       string(out.StorageClass),
		VersionID:          aws.ToString(out.VersionId),
		Encryption:         extractS3Encryption(out.ServerSideEncryption, out.SSEKMSKeyId, out.SSECustomerAlgorithm),
		MultipartPartCount: partCount,
		Checksums:          extractChecksums(cleanedETag, out.ChecksumSHA256, out.ChecksumCRC32C, internalSHA),
	}
	info.ApplySystemMetadata(extractS3SystemMetadata(out.ContentType, out.CacheControl, out.ContentDisposition, out.ContentEncoding, out.ContentLanguage, out.Expires, out.ExpiresString))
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

	userMeta, internalSHA := fromS3WireMetadata(out.Metadata)
	info := ossfs.ObjectInfo{
		Key:                clean,
		Size:               aws.ToInt64(out.ContentLength),
		ModTime:            aws.ToTime(out.LastModified),
		ETag:               cleanedETag,
		Metadata:           userMeta,
		StorageClass:       string(out.StorageClass),
		VersionID:          aws.ToString(out.VersionId),
		Encryption:         extractS3Encryption(out.ServerSideEncryption, out.SSEKMSKeyId, out.SSECustomerAlgorithm),
		MultipartPartCount: partCount,
		Checksums:          extractChecksums(cleanedETag, out.ChecksumSHA256, out.ChecksumCRC32C, internalSHA),
	}
	info.ApplySystemMetadata(extractS3SystemMetadata(out.ContentType, out.CacheControl, out.ContentDisposition, out.ContentEncoding, out.ContentLanguage, out.Expires, out.ExpiresString))
	return out.Body, info, nil
}

// Put은 데이터 크기가 partSize 이하이면 단일 PutObject(Content-MD5 포함)로,
// 초과하면 파트별 Content-MD5가 포함된 멀티파트 업로드로 전송한다.
func (s *Store) Put(ctx context.Context, key string, r io.Reader, opts ossfs.PutOptions) (ossfs.ObjectInfo, error) {
	return s.putWithExtraInternal(ctx, key, r, opts, nil)
}

func (s *Store) putWithExtraInternal(ctx context.Context, key string, r io.Reader, opts ossfs.PutOptions, extraInternal map[string]string) (ossfs.ObjectInfo, error) {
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

	meta := toS3WireMetadata(opts.Metadata, opts.ChecksumSHA256)
	for k, v := range extraInternal {
		if v == "" {
			continue
		}
		if meta == nil {
			meta = make(map[string]string, len(extraInternal))
		}
		meta[k] = v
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

	sys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
	in := &awss3.PutObjectInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(key),
		Body:          bytes.NewReader(data),
		ContentLength: aws.Int64(int64(len(data))),
		ContentMD5:    aws.String(contentMD5B64),
		Metadata:      meta,
	}
	applyS3PutSystemHeaders(in, sys)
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
	userMeta, internalSHA := fromS3WireMetadata(meta)
	info := ossfs.ObjectInfo{
		Key:                key,
		Size:               int64(len(data)),
		ModTime:            time.Now().UTC(),
		ETag:               etag,
		Metadata:           userMeta,
		VersionID:          aws.ToString(out.VersionId),
		Encryption:         extractS3Encryption(out.ServerSideEncryption, out.SSEKMSKeyId, out.SSECustomerAlgorithm),
		MultipartPartCount: 1,
		Checksums:          extractChecksums(etag, out.ChecksumSHA256, out.ChecksumCRC32C, internalSHA),
	}
	info.ApplySystemMetadata(sys)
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
	sys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
	createIn := &awss3.CreateMultipartUploadInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(key),
		Metadata: meta,
	}
	applyS3CreateMultipartHeaders(createIn, sys)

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
	userMeta, internalSHA := fromS3WireMetadata(meta)
	info := ossfs.ObjectInfo{
		Key:                key,
		Size:               totalSize,
		ModTime:            time.Now().UTC(),
		ETag:               etag,
		Metadata:           userMeta,
		VersionID:          aws.ToString(compOut.VersionId),
		Encryption:         extractS3Encryption(compOut.ServerSideEncryption, compOut.SSEKMSKeyId, nil),
		MultipartPartCount: len(completed),
		Checksums:          extractChecksums(etag, compOut.ChecksumSHA256, compOut.ChecksumCRC32C, internalSHA),
	}
	info.ApplySystemMetadata(sys)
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
	var wireMeta map[string]string
	var sys ossfs.SystemMetadata
	if opts.ReplaceMetadata {
		sys = ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
		wireMeta = toS3WireMetadata(opts.Metadata, "")
	}
	return s.copyWithWireMeta(ctx, srcBucket, srcClean, dstClean, opts.ReplaceMetadata, sys, wireMeta)
}

func (s *Store) copyWithWireMeta(
	ctx context.Context,
	srcBucket, srcClean, dstClean string,
	replaceMeta bool,
	sys ossfs.SystemMetadata,
	wireMeta map[string]string,
) (ossfs.ObjectInfo, error) {
	copySource := encodeCopySource(srcBucket, srcClean)

	// 원본 크기를 확인해 5 GiB 초과 시 UploadPartCopy 멀티파트 서버사이드 복사를 수행한다.
	if head, hErr := s.client.HeadObject(ctx, &awss3.HeadObjectInput{
		Bucket: aws.String(srcBucket),
		Key:    aws.String(srcClean),
	}); hErr == nil {
		if size := aws.ToInt64(head.ContentLength); size > maxSingleCopySize {
			return s.copyMultipart(ctx, copySource, dstClean, size, replaceMeta, sys, wireMeta)
		}
	}

	in := &awss3.CopyObjectInput{
		Bucket:     aws.String(s.bucket),
		Key:        aws.String(dstClean),
		CopySource: aws.String(copySource),
	}
	if replaceMeta {
		in.MetadataDirective = types.MetadataDirectiveReplace
		in.Metadata = wireMeta
		applyS3CopySystemHeaders(in, sys)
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

// UpdateMetadata는 본문을 내려받지 않고 자기 자신에 대한 CopyObject(REPLACE)로 메타데이터를 갱신한다(MetadataUpdater 구현).
// 내부 oss-sha256 체크섬은 항상 보존한다.
func (s *Store) UpdateMetadata(ctx context.Context, key string, opts ossfs.MetadataUpdateOptions) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	cur, err := s.Stat(ctx, clean)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	newSys := ossfs.MergeSystemMetadata(cur.SystemMetadata(), opts.System, opts.ReplaceSystem)
	newUser := ossfs.MergeUserMetadata(cur.Metadata, opts.Metadata, opts.DeleteKeys, opts.ReplaceMetadata)
	wireMeta := toS3WireMetadata(newUser, cur.Checksums.SHA256)

	if _, err := s.copyWithWireMeta(ctx, s.bucket, clean, clean, true, newSys, wireMeta); err != nil {
		return ossfs.ObjectInfo{}, err
	}
	return s.Stat(ctx, clean)
}

func (s *Store) copyMultipart(ctx context.Context, copySource, dstKey string, totalSize int64, replaceMeta bool, sys ossfs.SystemMetadata, wireMeta map[string]string) (ossfs.ObjectInfo, error) {
	createIn := &awss3.CreateMultipartUploadInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(dstKey),
	}
	if replaceMeta {
		createIn.Metadata = wireMeta
		applyS3CreateMultipartHeaders(createIn, sys)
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
	meta := toS3WireMetadata(opts.Metadata, opts.ChecksumSHA256)
	sys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
	in := &awss3.CreateMultipartUploadInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(clean),
		Metadata: meta,
	}
	applyS3CreateMultipartHeaders(in, sys)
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

// ListParts는 지정 UploadId에 이미 업로드된 파트 목록을 페이지네이션으로 모두 조회한다(MultipartLister 구현).
func (s *Store) ListParts(ctx context.Context, key, uploadID string) ([]ossfs.UploadedPart, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return nil, err
	}
	var (
		parts  []ossfs.UploadedPart
		marker *string
	)
	for {
		out, err := s.client.ListParts(ctx, &awss3.ListPartsInput{
			Bucket:           aws.String(s.bucket),
			Key:              aws.String(clean),
			UploadId:         aws.String(uploadID),
			PartNumberMarker: marker,
		})
		if err != nil {
			return nil, mapS3Error(err, clean)
		}
		for _, p := range out.Parts {
			parts = append(parts, ossfs.UploadedPart{
				PartNumber: int(aws.ToInt32(p.PartNumber)),
				Size:       aws.ToInt64(p.Size),
				ETag:       ossfs.CleanETag(aws.ToString(p.ETag)),
			})
		}
		if !aws.ToBool(out.IsTruncated) || out.NextPartNumberMarker == nil || *out.NextPartNumberMarker == "" {
			break
		}
		marker = out.NextPartNumberMarker
	}
	sort.Slice(parts, func(i, j int) bool { return parts[i].PartNumber < parts[j].PartNumber })
	return parts, nil
}

// ListMultipartUploads는 버킷에 남아 있는 미완료 멀티파트 업로드 세션 목록을 페이지네이션으로 모두 조회한다(MultipartLister 구현).
func (s *Store) ListMultipartUploads(ctx context.Context, prefix string) ([]ossfs.MultipartUploadInfo, error) {
	cleanPrefix, err := ossfs.CleanPrefix(prefix)
	if err != nil {
		return nil, err
	}
	var (
		uploads        []ossfs.MultipartUploadInfo
		keyMarker      *string
		uploadIDMarker *string
	)
	for {
		in := &awss3.ListMultipartUploadsInput{
			Bucket:         aws.String(s.bucket),
			KeyMarker:      keyMarker,
			UploadIdMarker: uploadIDMarker,
		}
		// 일부 S3 호환 서버(MinIO 등)는 ListMultipartUploads의 부분 디렉터리 Prefix 필터에서
		// 누락이 발생하므로 표준 AWS S3에서만 서버 Prefix를 전달하고 클라이언트에서 항상 필터링한다.
		if cleanPrefix != "" && !s.disableDefaultChecksum {
			in.Prefix = aws.String(cleanPrefix)
		}
		out, err := s.client.ListMultipartUploads(ctx, in)
		if err != nil {
			return nil, mapS3Error(err, cleanPrefix)
		}
		for _, u := range out.Uploads {
			k := aws.ToString(u.Key)
			if cleanPrefix != "" && !strings.HasPrefix(k, cleanPrefix) {
				continue
			}
			uploads = append(uploads, ossfs.MultipartUploadInfo{
				Key:       k,
				UploadID:  aws.ToString(u.UploadId),
				Initiated: aws.ToTime(u.Initiated),
			})
		}
		if !aws.ToBool(out.IsTruncated) || (out.NextKeyMarker == nil && out.NextUploadIdMarker == nil) {
			break
		}
		if aws.ToString(out.NextKeyMarker) == "" && aws.ToString(out.NextUploadIdMarker) == "" {
			break
		}
		keyMarker = out.NextKeyMarker
		uploadIDMarker = out.NextUploadIdMarker
	}
	return uploads, nil
}

// Close는 AWS SDK HTTP 클라이언트가 별도 정리를 요구하지 않으므로 nil을 반환한다.
func (s *Store) Close() error { return nil }

// PutDelta는 S3 UploadPartCopy를 사용해 5 MiB 이상 일치 파트를 서버 내부에서 재사용하고
// 바뀐 파트만 업로드한다(DeltaUploader 구현). 조건 미충족 시 청크 인덱스를 기록하며 일반 업로드로 폴백한다.
func (s *Store) PutDelta(ctx context.Context, key string, r io.ReadSeeker, size int64, opts ossfs.DeltaUploadOptions) (ossfs.DeltaUploadResult, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.DeltaUploadResult{}, err
	}
	partSize := opts.PartSize
	if partSize <= 0 {
		partSize = s.partSize
	}
	if partSize < ossfs.MinPartSize {
		partSize = ossfs.MinPartSize
	}

	var (
		fullSHA     string
		fullMD5     string
		localChunks []ossfs.ChunkHash
		localIdx    ossfs.ChunkIndex
	)
	if opts.Chunking == ossfs.ChunkingCDC {
		cdcCfg := opts.CDC.Normalize(ossfs.MinPartSize)
		fullSHA, fullMD5, localChunks, err = ossfs.ComputeCDCChunks(r, size, cdcCfg)
		localIdx = ossfs.ChunkIndex{Mode: ossfs.ChunkingCDC, CDC: cdcCfg, Chunks: localChunks}
	} else {
		fullSHA, fullMD5, localChunks, err = ossfs.ComputeReadSeekerChunks(r, size, partSize)
		localIdx = ossfs.ChunkIndex{Mode: ossfs.ChunkingFixed, PartSize: partSize, Chunks: localChunks}
	}
	if err != nil {
		return ossfs.DeltaUploadResult{}, err
	}
	newIndex := ossfs.EncodeChunkIndexV2(localIdx)
	var extraInternal map[string]string
	if newIndex != "" {
		extraInternal = map[string]string{ossfs.MetaKeyChunkIndex: newIndex}
	}

	// 원격 청크 해시 인덱스를 HeadObject로 조회한다.
	var (
		remoteIdx      ossfs.ChunkIndex
		hasRemoteIndex bool
	)
	if head, hErr := s.client.HeadObject(ctx, &awss3.HeadObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(clean),
	}); hErr == nil {
		if rawIdx, ok := head.Metadata[ossfs.MetaKeyChunkIndex]; ok {
			remoteIdx, hasRemoteIndex = ossfs.DecodeChunkIndexV2(rawIdx)
		}
	}

	type chunkKey struct {
		size int64
		sha  string
	}
	canDelta := hasRemoteIndex && remoteIdx.SameConfig(localIdx) && len(localChunks) > 1
	reuseSrc := make([]*ossfs.ChunkHash, len(localChunks))
	var reuseCount int
	if canDelta {
		// 오프셋이 밀려도(앞부분 삽입·삭제) 내용 해시와 크기가 같은 원격 파트를 원래 바이트 범위에서 복사한다.
		remoteByHash := make(map[chunkKey]ossfs.ChunkHash, len(remoteIdx.Chunks))
		for _, rc := range remoteIdx.Chunks {
			k := chunkKey{size: rc.Size, sha: rc.SHA256}
			if _, exists := remoteByHash[k]; !exists {
				remoteByHash[k] = rc
			}
		}
		for i, lc := range localChunks {
			if i < len(localChunks)-1 && lc.Size < ossfs.MinPartSize {
				canDelta = false
				break
			}
			if rc, ok := remoteByHash[chunkKey{size: lc.Size, sha: lc.SHA256}]; ok {
				rcCopy := rc
				reuseSrc[i] = &rcCopy
				reuseCount++
			}
		}
	}

	if !canDelta || reuseCount == 0 {
		if _, err := r.Seek(0, io.SeekStart); err != nil {
			return ossfs.DeltaUploadResult{}, err
		}
		putOpts := ossfs.PutOptions{
			ContentType:    opts.ContentType,
			System:         opts.System,
			ContentLength:  size,
			ChecksumSHA256: fullSHA,
			Metadata:       opts.Metadata,
			PartSize:       partSize,
		}
		if len(localChunks) == 1 {
			putOpts.ContentMD5 = fullMD5
		}
		info, err := s.putWithExtraInternal(ctx, clean, r, putOpts, extraInternal)
		if err != nil {
			return ossfs.DeltaUploadResult{}, err
		}
		return ossfs.DeltaUploadResult{
			Object:           info,
			BytesTransferred: size,
			BytesReused:      0,
			UsedDelta:        false,
		}, nil
	}

	// UploadPartCopy + UploadPart 혼합 멀티파트 델타 업로드
	sys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
	wireMeta := toS3WireMetadata(opts.Metadata, fullSHA)
	if newIndex != "" {
		if wireMeta == nil {
			wireMeta = make(map[string]string, 1)
		}
		wireMeta[ossfs.MetaKeyChunkIndex] = newIndex
	}
	createIn := &awss3.CreateMultipartUploadInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(clean),
		Metadata: wireMeta,
	}
	applyS3CreateMultipartHeaders(createIn, sys)
	created, err := s.client.CreateMultipartUpload(ctx, createIn)
	if err != nil {
		return ossfs.DeltaUploadResult{}, mapS3Error(err, clean)
	}
	uploadID := aws.ToString(created.UploadId)
	completedOK := false
	defer func() {
		if !completedOK {
			abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			_, _ = s.client.AbortMultipartUpload(abortCtx, &awss3.AbortMultipartUploadInput{
				Bucket:   aws.String(s.bucket),
				Key:      aws.String(clean),
				UploadId: aws.String(uploadID),
			})
		}
	}()

	copySource := encodeCopySource(s.bucket, clean)
	completed := make([]types.CompletedPart, len(localChunks))
	var (
		reused      int64
		transferred int64
	)

	for i, lc := range localChunks {
		partNum := int32(i + 1)
		if rc := reuseSrc[i]; rc != nil {
			end := rc.Offset + rc.Size - 1
			upOut, upErr := s.client.UploadPartCopy(ctx, &awss3.UploadPartCopyInput{
				Bucket:          aws.String(s.bucket),
				Key:             aws.String(clean),
				UploadId:        aws.String(uploadID),
				CopySource:      aws.String(copySource),
				CopySourceRange: aws.String(fmt.Sprintf("bytes=%d-%d", rc.Offset, end)),
				PartNumber:      aws.Int32(partNum),
			})
			if upErr != nil {
				return ossfs.DeltaUploadResult{}, mapS3Error(upErr, clean)
			}
			var etag *string
			if upOut.CopyPartResult != nil {
				etag = upOut.CopyPartResult.ETag
			}
			completed[i] = types.CompletedPart{PartNumber: aws.Int32(partNum), ETag: etag}
			reused += lc.Size
			continue
		}

		if _, err := r.Seek(lc.Offset, io.SeekStart); err != nil {
			return ossfs.DeltaUploadResult{}, err
		}
		buf := make([]byte, lc.Size)
		if _, err := io.ReadFull(r, buf); err != nil {
			return ossfs.DeltaUploadResult{}, err
		}
		sum := md5.Sum(buf)
		md5B64 := base64.StdEncoding.EncodeToString(sum[:])
		upOut, upErr := s.client.UploadPart(ctx, &awss3.UploadPartInput{
			Bucket:        aws.String(s.bucket),
			Key:           aws.String(clean),
			UploadId:      aws.String(uploadID),
			PartNumber:    aws.Int32(partNum),
			Body:          bytes.NewReader(buf),
			ContentLength: aws.Int64(lc.Size),
			ContentMD5:    aws.String(md5B64),
		})
		if upErr != nil {
			return ossfs.DeltaUploadResult{}, mapS3Error(upErr, clean)
		}
		completed[i] = types.CompletedPart{PartNumber: aws.Int32(partNum), ETag: upOut.ETag}
		transferred += lc.Size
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
		return ossfs.DeltaUploadResult{}, mapS3Error(err, clean)
	}
	completedOK = true

	var info ossfs.ObjectInfo
	if st, sErr := s.Stat(ctx, clean); sErr == nil {
		st.MultipartPartCount = len(completed)
		info = st
	} else {
		info = ossfs.ObjectInfo{
			Key:                clean,
			Size:               size,
			ModTime:            time.Now().UTC(),
			ETag:               ossfs.CleanETag(aws.ToString(compOut.ETag)),
			MultipartPartCount: len(completed),
		}
		info.Checksums.SHA256 = fullSHA
	}
	return ossfs.DeltaUploadResult{
		Object:           info,
		BytesTransferred: transferred,
		BytesReused:      reused,
		UsedDelta:        true,
	}, nil
}

func encodeCopySource(bucket, key string) string {
	parts := strings.Split(key, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return url.PathEscape(bucket) + "/" + strings.Join(parts, "/")
}

func extractChecksums(cleanedETag string, sha256B64, crc32cB64 *string, internalSHA string) ossfs.Checksums {
	var cs ossfs.Checksums
	if ossfs.IsSinglePartMD5ETag(cleanedETag) {
		cs.MD5 = cleanedETag
	}
	if sha256B64 != nil && *sha256B64 != "" {
		if h, err := ossfs.Base64ToHex(*sha256B64); err == nil {
			cs.SHA256 = h
		}
	}
	if cs.SHA256 == "" && internalSHA != "" {
		cs.SHA256 = strings.ToLower(strings.TrimSpace(internalSHA))
	}
	if crc32cB64 != nil && *crc32cB64 != "" {
		if h, err := ossfs.Base64ToHex(*crc32cB64); err == nil {
			cs.CRC32C = h
		}
	}
	return cs
}

func applyS3PutSystemHeaders(in *awss3.PutObjectInput, sys ossfs.SystemMetadata) {
	if sys.ContentType != "" {
		in.ContentType = aws.String(sys.ContentType)
	}
	if sys.CacheControl != "" {
		in.CacheControl = aws.String(sys.CacheControl)
	}
	if sys.ContentDisposition != "" {
		in.ContentDisposition = aws.String(sys.ContentDisposition)
	}
	if sys.ContentEncoding != "" {
		in.ContentEncoding = aws.String(sys.ContentEncoding)
	}
	if sys.ContentLanguage != "" {
		in.ContentLanguage = aws.String(sys.ContentLanguage)
	}
	if sys.Expires != nil {
		t := sys.Expires.UTC()
		in.Expires = &t
	}
}

func applyS3CreateMultipartHeaders(in *awss3.CreateMultipartUploadInput, sys ossfs.SystemMetadata) {
	if sys.ContentType != "" {
		in.ContentType = aws.String(sys.ContentType)
	}
	if sys.CacheControl != "" {
		in.CacheControl = aws.String(sys.CacheControl)
	}
	if sys.ContentDisposition != "" {
		in.ContentDisposition = aws.String(sys.ContentDisposition)
	}
	if sys.ContentEncoding != "" {
		in.ContentEncoding = aws.String(sys.ContentEncoding)
	}
	if sys.ContentLanguage != "" {
		in.ContentLanguage = aws.String(sys.ContentLanguage)
	}
	if sys.Expires != nil {
		t := sys.Expires.UTC()
		in.Expires = &t
	}
}

func applyS3CopySystemHeaders(in *awss3.CopyObjectInput, sys ossfs.SystemMetadata) {
	if sys.ContentType != "" {
		in.ContentType = aws.String(sys.ContentType)
	}
	if sys.CacheControl != "" {
		in.CacheControl = aws.String(sys.CacheControl)
	}
	if sys.ContentDisposition != "" {
		in.ContentDisposition = aws.String(sys.ContentDisposition)
	}
	if sys.ContentEncoding != "" {
		in.ContentEncoding = aws.String(sys.ContentEncoding)
	}
	if sys.ContentLanguage != "" {
		in.ContentLanguage = aws.String(sys.ContentLanguage)
	}
	if sys.Expires != nil {
		t := sys.Expires.UTC()
		in.Expires = &t
	}
}

func extractS3SystemMetadata(contentType, cacheControl, contentDisposition, contentEncoding, contentLanguage *string, expires *time.Time, expiresStr *string) ossfs.SystemMetadata {
	sm := ossfs.SystemMetadata{
		ContentType:        aws.ToString(contentType),
		CacheControl:       aws.ToString(cacheControl),
		ContentDisposition: aws.ToString(contentDisposition),
		ContentEncoding:    aws.ToString(contentEncoding),
		ContentLanguage:    aws.ToString(contentLanguage),
	}
	if expires != nil && !expires.IsZero() {
		t := expires.UTC()
		sm.Expires = &t
	} else if expiresStr != nil && strings.TrimSpace(*expiresStr) != "" {
		if t, ok := parseHTTPExpires(*expiresStr); ok {
			sm.Expires = &t
		}
	}
	return sm
}

func parseHTTPExpires(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if t, err := http.ParseTime(s); err == nil {
		return t.UTC(), true
	}
	for _, layout := range []string{time.RFC1123, time.RFC1123Z, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func extractS3Encryption(sse types.ServerSideEncryption, kmsKeyID, customerAlgo *string) string {
	if algo := aws.ToString(customerAlgo); algo != "" {
		return "SSE-C:" + algo
	}
	if sse == "" {
		return ""
	}
	if kms := aws.ToString(kmsKeyID); kms != "" {
		return string(sse) + ":" + kms
	}
	return string(sse)
}

func toS3WireMetadata(userMeta map[string]string, sha256Hex string) map[string]string {
	filtered := ossfs.FilterUserMetadata(userMeta)
	if len(filtered) == 0 && sha256Hex == "" {
		return nil
	}
	dst := make(map[string]string, len(filtered)+1)
	for k, v := range filtered {
		dst[k] = ossfs.EncodeMetadataValue(v)
	}
	if sha256Hex != "" {
		dst[ossfs.MetaKeySHA256] = strings.ToLower(strings.TrimSpace(sha256Hex))
	}
	return dst
}

func fromS3WireMetadata(raw map[string]string) (map[string]string, string) {
	if len(raw) == 0 {
		return nil, ""
	}
	decoded := make(map[string]string, len(raw))
	for k, v := range raw {
		decoded[strings.ToLower(strings.TrimSpace(k))] = ossfs.DecodeMetadataValue(v)
	}
	user, internal := ossfs.SplitMetadata(decoded)
	var sha string
	if internal != nil {
		sha = internal[ossfs.MetaKeySHA256]
	}
	return user, sha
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
		case "NoSuchKey", "NotFound", "NoSuchUpload":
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

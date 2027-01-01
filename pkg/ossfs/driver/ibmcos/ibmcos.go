package ibmcos

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/IBM/ibm-cos-sdk-go-v2/aws"
	awshttp "github.com/IBM/ibm-cos-sdk-go-v2/aws/transport/http"
	ibms3 "github.com/IBM/ibm-cos-sdk-go-v2/service/s3"
	"github.com/IBM/ibm-cos-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/jjang-go/oss/pkg/ossfs"
)

const maxDeleteBatch = 1000

// Store는 IBM Cloud Object Storage를 ossfs.Store 및 선택 인터페이스
// (ServerSideCopier, BatchDeleter, MultipartUploader, MultipartLister, MetadataUpdater, Presigner)로 구현한다.
type Store struct {
	client   *ibms3.Client
	presign  *ibms3.PresignClient
	bucket   string
	partSize int64
	hasHMAC  bool
}

// Stat은 HeadObject로 3계층 메타데이터와 체크섬을 조회한다.
func (s *Store) Stat(ctx context.Context, key string) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	out, err := s.client.HeadObject(ctx, &ibms3.HeadObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(clean),
	})
	if err != nil {
		return ossfs.ObjectInfo{}, mapIBMOSError(err, clean)
	}
	return headToInfo(clean, out), nil
}

// List는 ListObjectsV2로 한 페이지의 객체와 가상 디렉터리 프리픽스를 조회한다.
func (s *Store) List(ctx context.Context, opts ossfs.ListOptions) (ossfs.ListPage, error) {
	prefix, err := ossfs.CleanPrefix(opts.Prefix)
	if err != nil {
		return ossfs.ListPage{}, err
	}
	in := &ibms3.ListObjectsV2Input{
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
		return ossfs.ListPage{}, mapIBMOSError(err, prefix)
	}

	page := ossfs.ListPage{
		Objects:     make([]ossfs.ObjectInfo, 0, len(out.Contents)),
		Prefixes:    make([]string, 0, len(out.CommonPrefixes)),
		IsTruncated: aws.ToBool(out.IsTruncated),
		NextCursor:  aws.ToString(out.NextContinuationToken),
	}
	for _, cp := range out.CommonPrefixes {
		if cp.Prefix != nil {
			page.Prefixes = append(page.Prefixes, *cp.Prefix)
		}
	}
	for _, obj := range out.Contents {
		info := ossfs.ObjectInfo{
			Key:          aws.ToString(obj.Key),
			Size:         aws.ToInt64(obj.Size),
			ETag:         trimETag(aws.ToString(obj.ETag)),
			StorageClass: string(obj.StorageClass),
		}
		if obj.LastModified != nil {
			info.ModTime = *obj.LastModified
		}
		if info.ETag != "" && !strings.Contains(info.ETag, "-") {
			info.Checksums.MD5 = strings.ToLower(info.ETag)
		}
		page.Objects = append(page.Objects, info)
	}
	return page, nil
}

// Get은 객체 본문 스트림과 메타데이터를 반환한다.
func (s *Store) Get(ctx context.Context, key string, opts ossfs.GetOptions) (io.ReadCloser, ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return nil, ossfs.ObjectInfo{}, err
	}
	in := &ibms3.GetObjectInput{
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
		in.IfNoneMatch = aws.String(opts.IfNoneMatch)
	}
	out, err := s.client.GetObject(ctx, in)
	if err != nil {
		return nil, ossfs.ObjectInfo{}, mapIBMOSError(err, clean)
	}
	return out.Body, getToInfo(clean, out), nil
}

// Put은 단일 객체를 IBM COS에 업로드한다.
func (s *Store) Put(ctx context.Context, key string, r io.Reader, opts ossfs.PutOptions) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	sys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
	length := opts.ContentLength
	body := r
	if length <= 0 {
		if rs, ok := r.(io.ReadSeeker); ok {
			cur, err := rs.Seek(0, io.SeekCurrent)
			if err == nil {
				if end, err := rs.Seek(0, io.SeekEnd); err == nil {
					_, _ = rs.Seek(cur, io.SeekStart)
					length = end - cur
				}
			}
		} else {
			data, err := io.ReadAll(r)
			if err != nil {
				return ossfs.ObjectInfo{}, err
			}
			length = int64(len(data))
			body = bytes.NewReader(data)
		}
	}

	in := &ibms3.PutObjectInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(clean),
		Body:          body,
		ContentLength: aws.Int64(length),
		Metadata:      encodeUserMeta(opts.Metadata, opts.ChecksumSHA256),
	}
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
		in.Expires = sys.Expires
	}
	if opts.ContentMD5 != "" {
		if b64 := hexToBase64(opts.ContentMD5); b64 != "" {
			in.ContentMD5 = aws.String(b64)
		}
	}

	out, err := s.client.PutObject(ctx, in)
	if err != nil {
		return ossfs.ObjectInfo{}, mapIBMOSError(err, clean)
	}
	info := ossfs.ObjectInfo{
		Key:       clean,
		Size:      length,
		ETag:      trimETag(aws.ToString(out.ETag)),
		VersionID: aws.ToString(out.VersionId),
		Metadata:  ossfs.FilterUserMetadata(opts.Metadata),
		Checksums: ossfs.Checksums{MD5: opts.ContentMD5, SHA256: opts.ChecksumSHA256},
	}
	info.ApplySystemMetadata(sys)
	return info, nil
}

// Delete는 단일 객체를 삭제한다. 이미 없는 객체(404)는 성공으로 간주한다.
func (s *Store) Delete(ctx context.Context, key string) error {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return err
	}
	_, err = s.client.DeleteObject(ctx, &ibms3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(clean),
	})
	if err != nil {
		mapped := mapIBMOSError(err, clean)
		if errors.Is(mapped, ossfs.ErrNotFound) {
			return nil
		}
		return mapped
	}
	return nil
}

// DeleteBatch는 최대 1000개 단위로 DeleteObjects 배치 삭제를 수행한다(BatchDeleter 구현).
func (s *Store) DeleteBatch(ctx context.Context, keys []string) ([]ossfs.DeleteError, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	var errs []ossfs.DeleteError
	for start := 0; start < len(keys); start += maxDeleteBatch {
		end := start + maxDeleteBatch
		if end > len(keys) {
			end = len(keys)
		}
		objs := make([]types.ObjectIdentifier, 0, end-start)
		for _, k := range keys[start:end] {
			clean, err := ossfs.CleanKey(k)
			if err != nil {
				errs = append(errs, ossfs.DeleteError{Key: k, Err: err})
				continue
			}
			objs = append(objs, types.ObjectIdentifier{Key: aws.String(clean)})
		}
		if len(objs) == 0 {
			continue
		}
		out, err := s.client.DeleteObjects(ctx, &ibms3.DeleteObjectsInput{
			Bucket: aws.String(s.bucket),
			Delete: &types.Delete{Objects: objs, Quiet: aws.Bool(true)},
		})
		if err != nil {
			return errs, mapIBMOSError(err, s.bucket)
		}
		for _, e := range out.Errors {
			errs = append(errs, ossfs.DeleteError{
				Key: aws.ToString(e.Key),
				Err: fmt.Errorf("ibmcos: delete failed: %s", aws.ToString(e.Message)),
			})
		}
	}
	return errs, nil
}

// Copy는 IBM COS 서버 내부에서 객체를 복사한다(ServerSideCopier 구현).
func (s *Store) Copy(ctx context.Context, srcKey, dstKey string, opts ossfs.CopyOptions) (ossfs.ObjectInfo, error) {
	cleanSrc, err := ossfs.CleanKey(srcKey)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	cleanDst, err := ossfs.CleanKey(dstKey)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	srcBucket := s.bucket
	if strings.TrimSpace(opts.SourceBucket) != "" {
		srcBucket = strings.TrimSpace(opts.SourceBucket)
	}
	in := &ibms3.CopyObjectInput{
		Bucket:     aws.String(s.bucket),
		Key:        aws.String(cleanDst),
		CopySource: aws.String(srcBucket + "/" + cleanSrc),
	}
	if opts.ReplaceMetadata {
		in.MetadataDirective = types.MetadataDirectiveReplace
		in.Metadata = encodeUserMeta(opts.Metadata, "")
		sys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
		applyCopySystemHeaders(in, sys)
	}
	_, err = s.client.CopyObject(ctx, in)
	if err != nil {
		return ossfs.ObjectInfo{}, mapIBMOSError(err, cleanSrc)
	}
	return s.Stat(ctx, cleanDst)
}

// UpdateMetadata는 자기 CopyObject(REPLACE)로 메타데이터를 갱신하고 oss-sha256을 보존한다(MetadataUpdater 구현).
func (s *Store) UpdateMetadata(ctx context.Context, key string, opts ossfs.MetadataUpdateOptions) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	cur, err := s.Stat(ctx, clean)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	mergedSys := ossfs.MergeSystemMetadata(cur.SystemMetadata(), opts.System, opts.ReplaceSystem)
	mergedUser := ossfs.MergeUserMetadata(cur.Metadata, opts.Metadata, opts.DeleteKeys, opts.ReplaceMetadata)

	in := &ibms3.CopyObjectInput{
		Bucket:            aws.String(s.bucket),
		Key:               aws.String(clean),
		CopySource:        aws.String(s.bucket + "/" + clean),
		MetadataDirective: types.MetadataDirectiveReplace,
		Metadata:          encodeUserMeta(mergedUser, cur.Checksums.SHA256),
	}
	applyCopySystemHeaders(in, mergedSys)
	if _, err := s.client.CopyObject(ctx, in); err != nil {
		return ossfs.ObjectInfo{}, mapIBMOSError(err, clean)
	}
	return s.Stat(ctx, clean)
}

// CreateMultipart는 멀티파트 업로드 세션을 생성한다(MultipartUploader 구현).
func (s *Store) CreateMultipart(ctx context.Context, key string, opts ossfs.MultipartInitOptions) (string, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return "", err
	}
	sys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
	in := &ibms3.CreateMultipartUploadInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(clean),
		Metadata: encodeUserMeta(opts.Metadata, opts.ChecksumSHA256),
	}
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
	out, err := s.client.CreateMultipartUpload(ctx, in)
	if err != nil {
		return "", mapIBMOSError(err, clean)
	}
	return aws.ToString(out.UploadId), nil
}

// UploadPart는 단일 파트를 업로드한다.
func (s *Store) UploadPart(ctx context.Context, key, uploadID string, partNumber int, r io.Reader, size int64, contentMD5Hex string) (ossfs.CompletedPart, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.CompletedPart{}, err
	}
	in := &ibms3.UploadPartInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(clean),
		UploadId:      aws.String(uploadID),
		PartNumber:    aws.Int32(int32(partNumber)),
		Body:          r,
		ContentLength: aws.Int64(size),
	}
	if contentMD5Hex != "" {
		if b64 := hexToBase64(contentMD5Hex); b64 != "" {
			in.ContentMD5 = aws.String(b64)
		}
	}
	out, err := s.client.UploadPart(ctx, in)
	if err != nil {
		return ossfs.CompletedPart{}, mapIBMOSError(err, clean)
	}
	return ossfs.CompletedPart{
		PartNumber: partNumber,
		ETag:       trimETag(aws.ToString(out.ETag)),
	}, nil
}

// CompleteMultipart는 업로드된 파트를 병합해 객체를 완성한다.
func (s *Store) CompleteMultipart(ctx context.Context, key, uploadID string, parts []ossfs.CompletedPart, opts ossfs.MultipartInitOptions) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	cParts := make([]types.CompletedPart, 0, len(parts))
	for _, p := range parts {
		cParts = append(cParts, types.CompletedPart{
			PartNumber: aws.Int32(int32(p.PartNumber)),
			ETag:       aws.String(p.ETag),
		})
	}
	out, err := s.client.CompleteMultipartUpload(ctx, &ibms3.CompleteMultipartUploadInput{
		Bucket:          aws.String(s.bucket),
		Key:             aws.String(clean),
		UploadId:        aws.String(uploadID),
		MultipartUpload: &types.CompletedMultipartUpload{Parts: cParts},
	})
	if err != nil {
		return ossfs.ObjectInfo{}, mapIBMOSError(err, clean)
	}
	sys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
	info := ossfs.ObjectInfo{
		Key:                clean,
		ETag:               trimETag(aws.ToString(out.ETag)),
		VersionID:          aws.ToString(out.VersionId),
		Metadata:           ossfs.FilterUserMetadata(opts.Metadata),
		MultipartPartCount: len(parts),
	}
	info.ApplySystemMetadata(sys)
	return info, nil
}

// AbortMultipart는 미완료 멀티파트 업로드 세션을 중단한다.
func (s *Store) AbortMultipart(ctx context.Context, key, uploadID string) error {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return err
	}
	_, err = s.client.AbortMultipartUpload(ctx, &ibms3.AbortMultipartUploadInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(clean),
		UploadId: aws.String(uploadID),
	})
	return mapIBMOSError(err, clean)
}

// ListParts는 진행 중인 멀티파트 업로드의 완료 파트 목록을 반환한다(MultipartLister 구현).
func (s *Store) ListParts(ctx context.Context, key, uploadID string) ([]ossfs.UploadedPart, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return nil, err
	}
	var (
		out    []ossfs.UploadedPart
		marker *string
	)
	for {
		resp, err := s.client.ListParts(ctx, &ibms3.ListPartsInput{
			Bucket:           aws.String(s.bucket),
			Key:              aws.String(clean),
			UploadId:         aws.String(uploadID),
			PartNumberMarker: marker,
		})
		if err != nil {
			return nil, mapIBMOSError(err, clean)
		}
		for _, p := range resp.Parts {
			out = append(out, ossfs.UploadedPart{
				PartNumber: int(aws.ToInt32(p.PartNumber)),
				Size:       aws.ToInt64(p.Size),
				ETag:       trimETag(aws.ToString(p.ETag)),
			})
		}
		if !aws.ToBool(resp.IsTruncated) || resp.NextPartNumberMarker == nil {
			break
		}
		marker = resp.NextPartNumberMarker
	}
	return out, nil
}

// ListMultipartUploads는 미완료 멀티파트 세션을 조회하고 클라이언트 측에서 prefix 필터를 적용한다.
func (s *Store) ListMultipartUploads(ctx context.Context, prefix string) ([]ossfs.MultipartUploadInfo, error) {
	cleanPrefix, err := ossfs.CleanPrefix(prefix)
	if err != nil {
		return nil, err
	}
	var (
		out       []ossfs.MultipartUploadInfo
		keyMarker *string
		idMarker  *string
	)
	for {
		resp, err := s.client.ListMultipartUploads(ctx, &ibms3.ListMultipartUploadsInput{
			Bucket:         aws.String(s.bucket),
			KeyMarker:      keyMarker,
			UploadIdMarker: idMarker,
		})
		if err != nil {
			return nil, mapIBMOSError(err, cleanPrefix)
		}
		for _, u := range resp.Uploads {
			objKey := aws.ToString(u.Key)
			if cleanPrefix != "" && !strings.HasPrefix(objKey, cleanPrefix) {
				continue
			}
			info := ossfs.MultipartUploadInfo{
				Key:      objKey,
				UploadID: aws.ToString(u.UploadId),
			}
			if u.Initiated != nil {
				info.Initiated = *u.Initiated
			}
			out = append(out, info)
		}
		if !aws.ToBool(resp.IsTruncated) {
			break
		}
		keyMarker = resp.NextKeyMarker
		idMarker = resp.NextUploadIdMarker
	}
	return out, nil
}

// PresignGet은 HMAC 자격 증명이 있을 때 GET 사전 서명 URL을 발급한다(Presigner 구현).
func (s *Store) PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error) {
	if !s.hasHMAC || s.presign == nil {
		return "", fmt.Errorf("%w: IBM COS presign requires HMAC credentials", ossfs.ErrNotSupported)
	}
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return "", err
	}
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	res, err := s.presign.PresignGetObject(ctx, &ibms3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(clean),
	}, ibms3.WithPresignExpires(ttl))
	if err != nil {
		return "", err
	}
	return res.URL, nil
}

// PresignPut은 HMAC 자격 증명이 있을 때 PUT 사전 서명 URL을 발급한다(Presigner 구현).
func (s *Store) PresignPut(ctx context.Context, key string, ttl time.Duration) (string, error) {
	if !s.hasHMAC || s.presign == nil {
		return "", fmt.Errorf("%w: IBM COS presign requires HMAC credentials", ossfs.ErrNotSupported)
	}
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return "", err
	}
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	res, err := s.presign.PresignPutObject(ctx, &ibms3.PutObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(clean),
	}, ibms3.WithPresignExpires(ttl))
	if err != nil {
		return "", err
	}
	return res.URL, nil
}

// CanPresign은 마이그레이션 라우터가 HMAC 사전 서명 가능 여부를 사전 확인할 수 있도록 반환한다.
func (s *Store) CanPresign() bool { return s.hasHMAC && s.presign != nil }

// Close는 별도 연결 풀 정리가 필요 없으므로 nil을 반환한다.
func (s *Store) Close() error { return nil }

func applyCopySystemHeaders(in *ibms3.CopyObjectInput, sys ossfs.SystemMetadata) {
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
		in.Expires = sys.Expires
	}
}

func headToInfo(key string, out *ibms3.HeadObjectOutput) ossfs.ObjectInfo {
	userMeta, internalMeta := ossfs.SplitMetadata(decodeMetaMap(out.Metadata))
	info := ossfs.ObjectInfo{
		Key:                key,
		Size:               aws.ToInt64(out.ContentLength),
		ETag:               trimETag(aws.ToString(out.ETag)),
		ContentType:        aws.ToString(out.ContentType),
		CacheControl:       aws.ToString(out.CacheControl),
		ContentDisposition: aws.ToString(out.ContentDisposition),
		ContentEncoding:    aws.ToString(out.ContentEncoding),
		ContentLanguage:    aws.ToString(out.ContentLanguage),
		Expires:            out.Expires,
		StorageClass:       string(out.StorageClass),
		VersionID:          aws.ToString(out.VersionId),
		Encryption:         string(out.ServerSideEncryption),
		Metadata:           userMeta,
		Checksums: ossfs.Checksums{
			SHA256: internalMeta[ossfs.MetaKeySHA256],
		},
	}
	if out.LastModified != nil {
		info.ModTime = *out.LastModified
	}
	if info.ETag != "" && !strings.Contains(info.ETag, "-") {
		info.Checksums.MD5 = strings.ToLower(info.ETag)
	}
	return info
}

func getToInfo(key string, out *ibms3.GetObjectOutput) ossfs.ObjectInfo {
	userMeta, internalMeta := ossfs.SplitMetadata(decodeMetaMap(out.Metadata))
	info := ossfs.ObjectInfo{
		Key:                key,
		Size:               aws.ToInt64(out.ContentLength),
		ETag:               trimETag(aws.ToString(out.ETag)),
		ContentType:        aws.ToString(out.ContentType),
		CacheControl:       aws.ToString(out.CacheControl),
		ContentDisposition: aws.ToString(out.ContentDisposition),
		ContentEncoding:    aws.ToString(out.ContentEncoding),
		ContentLanguage:    aws.ToString(out.ContentLanguage),
		Expires:            out.Expires,
		StorageClass:       string(out.StorageClass),
		VersionID:          aws.ToString(out.VersionId),
		Encryption:         string(out.ServerSideEncryption),
		Metadata:           userMeta,
		Checksums: ossfs.Checksums{
			SHA256: internalMeta[ossfs.MetaKeySHA256],
		},
	}
	if out.LastModified != nil {
		info.ModTime = *out.LastModified
	}
	return info
}

func encodeUserMeta(user map[string]string, sha256Hex string) map[string]string {
	filtered := ossfs.FilterUserMetadata(user)
	if len(filtered) == 0 && sha256Hex == "" {
		return nil
	}
	out := make(map[string]string, len(filtered)+1)
	for k, v := range filtered {
		out[k] = ossfs.EncodeMetadataValue(v)
	}
	if sha256Hex != "" {
		out[ossfs.MetaKeySHA256] = sha256Hex
	}
	return out
}

func decodeMetaMap(raw map[string]string) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		out[strings.ToLower(strings.TrimSpace(k))] = ossfs.DecodeMetadataValue(v)
	}
	return out
}

func mapIBMOSError(err error, target string) error {
	if err == nil {
		return nil
	}
	var respErr *awshttp.ResponseError
	if errors.As(err, &respErr) && respErr.HTTPStatusCode() == http.StatusNotFound {
		return fmt.Errorf("%w: %s", ossfs.ErrNotFound, target)
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "NoSuchKey", "NotFound", "NoSuchBucket":
			return fmt.Errorf("%w: %s", ossfs.ErrNotFound, target)
		}
	}
	return err
}

func trimETag(etag string) string {
	return strings.Trim(strings.TrimSpace(etag), `"`)
}

func hexToBase64(hexStr string) string {
	raw, err := hex.DecodeString(strings.TrimSpace(hexStr))
	if err != nil {
		return ""
	}
	return base64.StdEncoding.EncodeToString(raw)
}

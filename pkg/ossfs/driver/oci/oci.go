package oci

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/oracle/oci-go-sdk/v65/common"
	"github.com/oracle/oci-go-sdk/v65/objectstorage"

	"github.com/jjang-go/oss/pkg/ossfs"
)

const deleteConcurrency = 8

// Store는 OCI Object Storage를 ossfs.Store 및 선택 인터페이스
// (ServerSideCopier, BatchDeleter, MultipartUploader, MultipartLister, MetadataUpdater, Presigner)로 구현한다.
type Store struct {
	client       objectstorage.ObjectStorageClient
	namespace    string
	bucket       string
	region       string
	partSize     int64
	pollInterval time.Duration
}

// Stat은 HeadObject로 3계층 메타데이터와 체크섬을 조회한다.
func (s *Store) Stat(ctx context.Context, key string) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	resp, err := s.client.HeadObject(ctx, objectstorage.HeadObjectRequest{
		NamespaceName: common.String(s.namespace),
		BucketName:    common.String(s.bucket),
		ObjectName:    common.String(clean),
	})
	if err != nil {
		return ossfs.ObjectInfo{}, mapOCIError(err, clean)
	}
	return headToInfo(clean, resp), nil
}

// List는 OCI ListObjects API로 한 페이지의 객체와 가상 디렉터리 프리픽스를 조회한다.
func (s *Store) List(ctx context.Context, opts ossfs.ListOptions) (ossfs.ListPage, error) {
	prefix, err := ossfs.CleanPrefix(opts.Prefix)
	if err != nil {
		return ossfs.ListPage{}, err
	}

	req := objectstorage.ListObjectsRequest{
		NamespaceName: common.String(s.namespace),
		BucketName:    common.String(s.bucket),
		Fields:        common.String("name,size,etag,md5,timeModified,storageTier"),
	}
	if prefix != "" {
		req.Prefix = common.String(prefix)
	}
	if !opts.Recursive {
		delim := opts.Delimiter
		if delim == "" {
			delim = "/"
		}
		req.Delimiter = common.String(delim)
	}
	if opts.Cursor != "" {
		req.Start = common.String(opts.Cursor)
	}
	if opts.MaxKeys > 0 {
		req.Limit = common.Int(opts.MaxKeys)
	}

	resp, err := s.client.ListObjects(ctx, req)
	if err != nil {
		return ossfs.ListPage{}, mapOCIError(err, prefix)
	}

	page := ossfs.ListPage{
		Objects:  make([]ossfs.ObjectInfo, 0, len(resp.Objects)),
		Prefixes: append([]string(nil), resp.Prefixes...),
	}
	for _, o := range resp.Objects {
		info := ossfs.ObjectInfo{
			Key:          derefStr(o.Name),
			Size:         derefInt64(o.Size),
			ETag:         trimETag(derefStr(o.Etag)),
			StorageClass: string(o.StorageTier),
		}
		if o.TimeModified != nil {
			info.ModTime = o.TimeModified.Time
		}
		if md5Hex := base64ToHex(derefStr(o.Md5)); md5Hex != "" {
			info.Checksums.MD5 = md5Hex
		}
		page.Objects = append(page.Objects, info)
	}
	if next := derefStr(resp.NextStartWith); next != "" {
		page.NextCursor = next
		page.IsTruncated = true
	}
	return page, nil
}

// Get은 객체 본문 스트림과 메타데이터를 반환한다.
func (s *Store) Get(ctx context.Context, key string, opts ossfs.GetOptions) (io.ReadCloser, ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return nil, ossfs.ObjectInfo{}, err
	}
	req := objectstorage.GetObjectRequest{
		NamespaceName: common.String(s.namespace),
		BucketName:    common.String(s.bucket),
		ObjectName:    common.String(clean),
	}
	if opts.RangeStart > 0 || opts.RangeEnd >= 0 {
		if opts.RangeEnd >= 0 {
			req.Range = common.String(fmt.Sprintf("bytes=%d-%d", opts.RangeStart, opts.RangeEnd))
		} else {
			req.Range = common.String(fmt.Sprintf("bytes=%d-", opts.RangeStart))
		}
	}
	if opts.IfNoneMatch != "" {
		req.IfNoneMatch = common.String(opts.IfNoneMatch)
	}

	resp, err := s.client.GetObject(ctx, req)
	if err != nil {
		return nil, ossfs.ObjectInfo{}, mapOCIError(err, clean)
	}
	if resp.IsNotModified {
		return io.NopCloser(bytes.NewReader(nil)), getToInfo(clean, resp), nil
	}
	return resp.Content, getToInfo(clean, resp), nil
}

// Put은 단일 객체를 OCI Object Storage에 업로드한다.
func (s *Store) Put(ctx context.Context, key string, r io.Reader, opts ossfs.PutOptions) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}

	sys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
	length := opts.ContentLength
	var body io.ReadCloser

	if rc, ok := r.(io.ReadCloser); ok && length > 0 {
		body = rc
	} else if length > 0 {
		body = io.NopCloser(r)
	} else if rs, ok := r.(io.ReadSeeker); ok {
		cur, err := rs.Seek(0, io.SeekCurrent)
		if err != nil {
			return ossfs.ObjectInfo{}, err
		}
		end, err := rs.Seek(0, io.SeekEnd)
		if err != nil {
			return ossfs.ObjectInfo{}, err
		}
		if _, err := rs.Seek(cur, io.SeekStart); err != nil {
			return ossfs.ObjectInfo{}, err
		}
		length = end - cur
		body = io.NopCloser(rs)
	} else {
		buf, err := io.ReadAll(r)
		if err != nil {
			return ossfs.ObjectInfo{}, err
		}
		length = int64(len(buf))
		body = io.NopCloser(bytes.NewReader(buf))
	}

	req := objectstorage.PutObjectRequest{
		NamespaceName: common.String(s.namespace),
		BucketName:    common.String(s.bucket),
		ObjectName:    common.String(clean),
		ContentLength: common.Int64(length),
		PutObjectBody: body,
	}
	if sys.ContentType != "" {
		req.ContentType = common.String(sys.ContentType)
	}
	if sys.CacheControl != "" {
		req.CacheControl = common.String(sys.CacheControl)
	}
	if sys.ContentDisposition != "" {
		req.ContentDisposition = common.String(sys.ContentDisposition)
	}
	if sys.ContentEncoding != "" {
		req.ContentEncoding = common.String(sys.ContentEncoding)
	}
	if sys.ContentLanguage != "" {
		req.ContentLanguage = common.String(sys.ContentLanguage)
	}
	if opts.ContentMD5 != "" {
		if b64 := hexToBase64(opts.ContentMD5); b64 != "" {
			req.ContentMD5 = common.String(b64)
		}
	}
	req.OpcMeta = encodeUserMeta(opts.Metadata, opts.ChecksumSHA256)

	resp, err := s.client.PutObject(ctx, req)
	if err != nil {
		return ossfs.ObjectInfo{}, mapOCIError(err, clean)
	}

	info := ossfs.ObjectInfo{
		Key:          clean,
		Size:         length,
		ETag:         trimETag(derefStr(resp.ETag)),
		VersionID:    derefStr(resp.VersionId),
		Metadata:     ossfs.FilterUserMetadata(opts.Metadata),
		Checksums:    ossfs.Checksums{MD5: base64ToHex(derefStr(resp.OpcContentMd5)), SHA256: opts.ChecksumSHA256},
	}
	info.ApplySystemMetadata(sys)
	if resp.LastModified != nil {
		info.ModTime = resp.LastModified.Time
	}
	return info, nil
}

// Delete는 단일 객체를 삭제한다. 이미 없는 객체(404)는 성공으로 간주한다.
func (s *Store) Delete(ctx context.Context, key string) error {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return err
	}
	_, err = s.client.DeleteObject(ctx, objectstorage.DeleteObjectRequest{
		NamespaceName: common.String(s.namespace),
		BucketName:    common.String(s.bucket),
		ObjectName:    common.String(clean),
	})
	if err != nil {
		mapped := mapOCIError(err, clean)
		if errors.Is(mapped, ossfs.ErrNotFound) {
			return nil
		}
		return mapped
	}
	return nil
}

// DeleteBatch는 여러 객체를 제한된 동시성으로 병렬 삭제한다(BatchDeleter 구현).
func (s *Store) DeleteBatch(ctx context.Context, keys []string) ([]ossfs.DeleteError, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	jobs := make(chan string, len(keys))
	for _, k := range keys {
		jobs <- k
	}
	close(jobs)

	workers := deleteConcurrency
	if len(keys) < workers {
		workers = len(keys)
	}

	var (
		mu   sync.Mutex
		errs []ossfs.DeleteError
		wg   sync.WaitGroup
	)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := range jobs {
				if err := s.Delete(ctx, k); err != nil {
					mu.Lock()
					errs = append(errs, ossfs.DeleteError{Key: k, Err: err})
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	return errs, nil
}

// Copy는 OCI 서버사이드 CopyObject를 수행하고 WorkRequest 완료까지 대기한다(ServerSideCopier 구현).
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

	details := objectstorage.CopyObjectDetails{
		SourceObjectName:      common.String(cleanSrc),
		DestinationRegion:     common.String(s.region),
		DestinationNamespace:  common.String(s.namespace),
		DestinationBucket:     common.String(s.bucket),
		DestinationObjectName: common.String(cleanDst),
	}
	if opts.ReplaceMetadata {
		meta := make(map[string]string, len(opts.Metadata))
		for k, v := range ossfs.FilterUserMetadata(opts.Metadata) {
			meta["opc-meta-"+k] = ossfs.EncodeMetadataValue(v)
		}
		details.DestinationObjectMetadata = meta
	}

	resp, err := s.client.CopyObject(ctx, objectstorage.CopyObjectRequest{
		NamespaceName:     common.String(s.namespace),
		BucketName:        common.String(srcBucket),
		CopyObjectDetails: details,
	})
	if err != nil {
		return ossfs.ObjectInfo{}, mapOCIError(err, cleanSrc)
	}

	if wrID := derefStr(resp.OpcWorkRequestId); wrID != "" {
		if err := s.waitWorkRequest(ctx, wrID); err != nil {
			return ossfs.ObjectInfo{}, err
		}
	}
	return s.Stat(ctx, cleanDst)
}

func (s *Store) waitWorkRequest(ctx context.Context, workRequestID string) error {
	for {
		resp, err := s.client.GetWorkRequest(ctx, objectstorage.GetWorkRequestRequest{
			WorkRequestId: common.String(workRequestID),
		})
		if err != nil {
			return fmt.Errorf("oci: failed to poll work request %q: %w", workRequestID, err)
		}
		switch resp.Status {
		case objectstorage.WorkRequestStatusCompleted:
			return nil
		case objectstorage.WorkRequestStatusFailed, objectstorage.WorkRequestStatusCanceled:
			return fmt.Errorf("oci: work request %q ended with status %s", workRequestID, resp.Status)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.pollInterval):
		}
	}
}

// UpdateMetadata는 자기 복사로 메타데이터를 인플레이스 교체하고 내부 예약 키(oss-sha256)를 보존한다(MetadataUpdater 구현).
func (s *Store) UpdateMetadata(ctx context.Context, key string, opts ossfs.MetadataUpdateOptions) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	cur, err := s.Stat(ctx, clean)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}

	mergedUser := ossfs.MergeUserMetadata(cur.Metadata, opts.Metadata, opts.DeleteKeys, opts.ReplaceMetadata)
	copyMeta := make(map[string]string, len(mergedUser)+1)
	for k, v := range mergedUser {
		copyMeta["opc-meta-"+k] = ossfs.EncodeMetadataValue(v)
	}
	if cur.Checksums.SHA256 != "" {
		copyMeta["opc-meta-"+ossfs.MetaKeySHA256] = cur.Checksums.SHA256
	}

	resp, err := s.client.CopyObject(ctx, objectstorage.CopyObjectRequest{
		NamespaceName: common.String(s.namespace),
		BucketName:    common.String(s.bucket),
		CopyObjectDetails: objectstorage.CopyObjectDetails{
			SourceObjectName:          common.String(clean),
			DestinationRegion:         common.String(s.region),
			DestinationNamespace:      common.String(s.namespace),
			DestinationBucket:         common.String(s.bucket),
			DestinationObjectName:     common.String(clean),
			DestinationObjectMetadata: copyMeta,
		},
	})
	if err != nil {
		return ossfs.ObjectInfo{}, mapOCIError(err, clean)
	}
	if wrID := derefStr(resp.OpcWorkRequestId); wrID != "" {
		if err := s.waitWorkRequest(ctx, wrID); err != nil {
			return ossfs.ObjectInfo{}, err
		}
	}
	return s.Stat(ctx, clean)
}

// CreateMultipart는 OCI 멀티파트 업로드 세션을 생성한다(MultipartUploader 구현).
func (s *Store) CreateMultipart(ctx context.Context, key string, opts ossfs.MultipartInitOptions) (string, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return "", err
	}
	sys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
	details := objectstorage.CreateMultipartUploadDetails{
		Object: common.String(clean),
	}
	if sys.ContentType != "" {
		details.ContentType = common.String(sys.ContentType)
	}
	if sys.CacheControl != "" {
		details.CacheControl = common.String(sys.CacheControl)
	}
	if sys.ContentDisposition != "" {
		details.ContentDisposition = common.String(sys.ContentDisposition)
	}
	if sys.ContentEncoding != "" {
		details.ContentEncoding = common.String(sys.ContentEncoding)
	}
	if sys.ContentLanguage != "" {
		details.ContentLanguage = common.String(sys.ContentLanguage)
	}
	if meta := encodeUserMeta(opts.Metadata, opts.ChecksumSHA256); len(meta) > 0 {
		opcMeta := make(map[string]string, len(meta))
		for k, v := range meta {
			opcMeta["opc-meta-"+k] = v
		}
		details.Metadata = opcMeta
	}

	resp, err := s.client.CreateMultipartUpload(ctx, objectstorage.CreateMultipartUploadRequest{
		NamespaceName:                common.String(s.namespace),
		BucketName:                   common.String(s.bucket),
		CreateMultipartUploadDetails: details,
	})
	if err != nil {
		return "", mapOCIError(err, clean)
	}
	return derefStr(resp.UploadId), nil
}

// UploadPart는 단일 파트를 업로드한다.
func (s *Store) UploadPart(ctx context.Context, key, uploadID string, partNumber int, r io.Reader, size int64, contentMD5Hex string) (ossfs.CompletedPart, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.CompletedPart{}, err
	}
	req := objectstorage.UploadPartRequest{
		NamespaceName:  common.String(s.namespace),
		BucketName:     common.String(s.bucket),
		ObjectName:     common.String(clean),
		UploadId:       common.String(uploadID),
		UploadPartNum:  common.Int(partNumber),
		ContentLength:  common.Int64(size),
		UploadPartBody: io.NopCloser(r),
	}
	if contentMD5Hex != "" {
		if b64 := hexToBase64(contentMD5Hex); b64 != "" {
			req.ContentMD5 = common.String(b64)
		}
	}

	resp, err := s.client.UploadPart(ctx, req)
	if err != nil {
		return ossfs.CompletedPart{}, mapOCIError(err, clean)
	}
	return ossfs.CompletedPart{
		PartNumber: partNumber,
		ETag:       trimETag(derefStr(resp.ETag)),
	}, nil
}

// CompleteMultipart는 업로드된 파트를 커밋해 최종 객체를 생성한다.
func (s *Store) CompleteMultipart(ctx context.Context, key, uploadID string, parts []ossfs.CompletedPart, opts ossfs.MultipartInitOptions) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	commitParts := make([]objectstorage.CommitMultipartUploadPartDetails, 0, len(parts))
	for _, p := range parts {
		commitParts = append(commitParts, objectstorage.CommitMultipartUploadPartDetails{
			PartNum: common.Int(p.PartNumber),
			Etag:    common.String(p.ETag),
		})
	}
	resp, err := s.client.CommitMultipartUpload(ctx, objectstorage.CommitMultipartUploadRequest{
		NamespaceName: common.String(s.namespace),
		BucketName:    common.String(s.bucket),
		ObjectName:    common.String(clean),
		UploadId:      common.String(uploadID),
		CommitMultipartUploadDetails: objectstorage.CommitMultipartUploadDetails{
			PartsToCommit: commitParts,
		},
	})
	if err != nil {
		return ossfs.ObjectInfo{}, mapOCIError(err, clean)
	}

	sys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
	info := ossfs.ObjectInfo{
		Key:                clean,
		ETag:               trimETag(derefStr(resp.ETag)),
		VersionID:          derefStr(resp.VersionId),
		Metadata:           ossfs.FilterUserMetadata(opts.Metadata),
		MultipartPartCount: len(parts),
	}
	info.ApplySystemMetadata(sys)
	if resp.LastModified != nil {
		info.ModTime = resp.LastModified.Time
	}
	return info, nil
}

// AbortMultipart는 미완료 멀티파트 업로드 세션을 중단한다.
func (s *Store) AbortMultipart(ctx context.Context, key, uploadID string) error {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return err
	}
	_, err = s.client.AbortMultipartUpload(ctx, objectstorage.AbortMultipartUploadRequest{
		NamespaceName: common.String(s.namespace),
		BucketName:    common.String(s.bucket),
		ObjectName:    common.String(clean),
		UploadId:      common.String(uploadID),
	})
	if err != nil {
		return mapOCIError(err, clean)
	}
	return nil
}

// ListParts는 진행 중인 멀티파트 업로드에 이미 저장된 파트 목록을 조회한다(MultipartLister 구현).
func (s *Store) ListParts(ctx context.Context, key, uploadID string) ([]ossfs.UploadedPart, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return nil, err
	}
	var (
		out  []ossfs.UploadedPart
		page *string
	)
	for {
		resp, err := s.client.ListMultipartUploadParts(ctx, objectstorage.ListMultipartUploadPartsRequest{
			NamespaceName: common.String(s.namespace),
			BucketName:    common.String(s.bucket),
			ObjectName:    common.String(clean),
			UploadId:      common.String(uploadID),
			Page:          page,
		})
		if err != nil {
			return nil, mapOCIError(err, clean)
		}
		for _, p := range resp.Items {
			out = append(out, ossfs.UploadedPart{
				PartNumber: derefInt(p.PartNumber),
				Size:       derefInt64(p.Size),
				ETag:       trimETag(derefStr(p.Etag)),
			})
		}
		if resp.OpcNextPage == nil || *resp.OpcNextPage == "" {
			break
		}
		page = resp.OpcNextPage
	}
	return out, nil
}

// ListMultipartUploads는 버킷 내 미완료 멀티파트 업로드 세션 목록을 조회하고 prefix로 필터링한다.
func (s *Store) ListMultipartUploads(ctx context.Context, prefix string) ([]ossfs.MultipartUploadInfo, error) {
	cleanPrefix, err := ossfs.CleanPrefix(prefix)
	if err != nil {
		return nil, err
	}
	var (
		out  []ossfs.MultipartUploadInfo
		page *string
	)
	for {
		resp, err := s.client.ListMultipartUploads(ctx, objectstorage.ListMultipartUploadsRequest{
			NamespaceName: common.String(s.namespace),
			BucketName:    common.String(s.bucket),
			Page:          page,
		})
		if err != nil {
			return nil, mapOCIError(err, cleanPrefix)
		}
		for _, u := range resp.Items {
			objKey := derefStr(u.Object)
			if cleanPrefix != "" && !strings.HasPrefix(objKey, cleanPrefix) {
				continue
			}
			info := ossfs.MultipartUploadInfo{
				Key:      objKey,
				UploadID: derefStr(u.UploadId),
			}
			if u.TimeCreated != nil {
				info.Initiated = u.TimeCreated.Time
			}
			out = append(out, info)
		}
		if resp.OpcNextPage == nil || *resp.OpcNextPage == "" {
			break
		}
		page = resp.OpcNextPage
	}
	return out, nil
}

// PresignGet은 읽기 전용 Pre-Authenticated Request(PAR) URL을 생성한다(Presigner 구현).
func (s *Store) PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error) {
	return s.createPAR(ctx, key, ttl, objectstorage.CreatePreauthenticatedRequestDetailsAccessTypeObjectread)
}

// PresignPut은 쓰기 전용 Pre-Authenticated Request(PAR) URL을 생성한다(Presigner 구현).
func (s *Store) PresignPut(ctx context.Context, key string, ttl time.Duration) (string, error) {
	return s.createPAR(ctx, key, ttl, objectstorage.CreatePreauthenticatedRequestDetailsAccessTypeObjectwrite)
}

func (s *Store) createPAR(ctx context.Context, key string, ttl time.Duration, accessType objectstorage.CreatePreauthenticatedRequestDetailsAccessTypeEnum) (string, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return "", err
	}
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	parName := "oss-" + hex.EncodeToString(rnd[:])
	resp, err := s.client.CreatePreauthenticatedRequest(ctx, objectstorage.CreatePreauthenticatedRequestRequest{
		NamespaceName: common.String(s.namespace),
		BucketName:    common.String(s.bucket),
		CreatePreauthenticatedRequestDetails: objectstorage.CreatePreauthenticatedRequestDetails{
			Name:        common.String(parName),
			AccessType:  accessType,
			ObjectName:  common.String(clean),
			TimeExpires: &common.SDKTime{Time: time.Now().UTC().Add(ttl)},
		},
	})
	if err != nil {
		return "", mapOCIError(err, clean)
	}
	uri := derefStr(resp.AccessUri)
	if uri == "" {
		return "", fmt.Errorf("oci: empty PAR accessUri returned for %q", clean)
	}
	if strings.HasPrefix(uri, "http://") || strings.HasPrefix(uri, "https://") {
		return uri, nil
	}
	return strings.TrimRight(s.client.Host, "/") + uri, nil
}

// Close는 별도 연결 풀 정리가 필요 없으므로 nil을 반환한다.
func (s *Store) Close() error { return nil }

func headToInfo(key string, resp objectstorage.HeadObjectResponse) ossfs.ObjectInfo {
	userMeta, internalMeta := ossfs.SplitMetadata(decodeMetaMap(resp.OpcMeta))
	info := ossfs.ObjectInfo{
		Key:                key,
		Size:               derefInt64(resp.ContentLength),
		ETag:               trimETag(derefStr(resp.ETag)),
		ContentType:        derefStr(resp.ContentType),
		CacheControl:       derefStr(resp.CacheControl),
		ContentDisposition: derefStr(resp.ContentDisposition),
		ContentEncoding:    derefStr(resp.ContentEncoding),
		ContentLanguage:    derefStr(resp.ContentLanguage),
		StorageClass:       string(resp.StorageTier),
		VersionID:          derefStr(resp.VersionId),
		Metadata:           userMeta,
		Checksums: ossfs.Checksums{
			MD5:    base64ToHex(derefStr(resp.ContentMd5)),
			SHA256: internalMeta[ossfs.MetaKeySHA256],
		},
	}
	if info.Checksums.SHA256 == "" {
		info.Checksums.SHA256 = base64ToHex(derefStr(resp.OpcContentSha256))
	}
	if resp.LastModified != nil {
		info.ModTime = resp.LastModified.Time
	}
	if resp.OpcBucketKeyEnabled != nil && *resp.OpcBucketKeyEnabled {
		info.Encryption = "OCI-Vault-BucketKey"
	}
	return info
}

func getToInfo(key string, resp objectstorage.GetObjectResponse) ossfs.ObjectInfo {
	userMeta, internalMeta := ossfs.SplitMetadata(decodeMetaMap(resp.OpcMeta))
	info := ossfs.ObjectInfo{
		Key:                key,
		Size:               derefInt64(resp.ContentLength),
		ETag:               trimETag(derefStr(resp.ETag)),
		ContentType:        derefStr(resp.ContentType),
		CacheControl:       derefStr(resp.CacheControl),
		ContentDisposition: derefStr(resp.ContentDisposition),
		ContentEncoding:    derefStr(resp.ContentEncoding),
		ContentLanguage:    derefStr(resp.ContentLanguage),
		StorageClass:       string(resp.StorageTier),
		VersionID:          derefStr(resp.VersionId),
		Metadata:           userMeta,
		Checksums: ossfs.Checksums{
			MD5:    base64ToHex(derefStr(resp.ContentMd5)),
			SHA256: internalMeta[ossfs.MetaKeySHA256],
		},
	}
	if resp.LastModified != nil {
		info.ModTime = resp.LastModified.Time
	}
	if resp.OpcBucketKeyEnabled != nil && *resp.OpcBucketKeyEnabled {
		info.Encryption = "OCI-Vault-BucketKey"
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
		norm := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(k), "opc-meta-"))
		out[norm] = ossfs.DecodeMetadataValue(v)
	}
	return out
}

func mapOCIError(err error, target string) error {
	if err == nil {
		return nil
	}
	var se common.ServiceError
	if errors.As(err, &se) {
		switch se.GetHTTPStatusCode() {
		case http.StatusNotFound:
			return fmt.Errorf("%w: %s", ossfs.ErrNotFound, target)
		case http.StatusBadRequest:
			return fmt.Errorf("oci: bad request for %q: %w", target, err)
		}
	}
	return err
}

func trimETag(etag string) string {
	return strings.Trim(strings.TrimSpace(etag), `"`)
}

func base64ToHex(b64 string) string {
	s := strings.TrimSpace(b64)
	if s == "" {
		return ""
	}
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return ""
	}
	return hex.EncodeToString(raw)
}

func hexToBase64(hexStr string) string {
	s := strings.TrimSpace(hexStr)
	if s == "" {
		return ""
	}
	raw, err := hex.DecodeString(s)
	if err != nil {
		return ""
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func derefInt64(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

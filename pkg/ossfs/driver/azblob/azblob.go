package azblob

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/streaming"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blockblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/sas"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/service"

	"github.com/jjang-go/oss/pkg/ossfs"
)

const (
	urlCopyConcurrency = 4
	deleteConcurrency  = 8
)

type pendingUpload struct {
	key  string
	opts ossfs.MultipartInitOptions
}

// Store는 Azure Blob Storage를 ossfs.Store, ServerSideCopier, BatchDeleter,
// Presigner, MultipartUploader, URLCopier로 구현한다.
type Store struct {
	serviceClient    *service.Client
	containerClient  *container.Client
	serviceURL       string
	container        string
	accountName      string
	partSize         int64
	urlCopyThreshold int64
	sharedKey        *azblob.SharedKeyCredential
	tokenCred        azcore.TokenCredential
	sasToken         string

	mu      sync.Mutex
	uploads map[string]*pendingUpload
}

// Stat은 Blob GetProperties로 단일 객체 메타데이터와 체크섬을 조회한다.
func (s *Store) Stat(ctx context.Context, key string) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	bc := s.containerClient.NewBlobClient(clean)
	props, err := bc.GetProperties(ctx, nil)
	if err != nil {
		return ossfs.ObjectInfo{}, mapAzError(err, clean)
	}

	meta, internalSHA := fromAzureMetadata(props.Metadata)
	etag := ""
	if props.ETag != nil {
		etag = ossfs.CleanETag(string(*props.ETag))
	}
	var size int64
	if props.ContentLength != nil {
		size = *props.ContentLength
	}
	var modTime time.Time
	if props.LastModified != nil {
		modTime = *props.LastModified
	}
	tier := ""
	if props.AccessTier != nil {
		tier = *props.AccessTier
	}
	versionID := ""
	if props.VersionID != nil {
		versionID = *props.VersionID
	}

	info := ossfs.ObjectInfo{
		Key:          clean,
		Size:         size,
		ModTime:      modTime,
		ETag:         etag,
		Metadata:     meta,
		StorageClass: tier,
		VersionID:    versionID,
		Encryption:   extractAzureEncryption(props.IsServerEncrypted, props.EncryptionScope, props.EncryptionKeySHA256),
		Checksums:    extractChecksums(etag, props.ContentMD5, internalSHA),
	}
	info.ApplySystemMetadata(extractAzureSystemMetadata(props.ContentType, props.CacheControl, props.ContentDisposition, props.ContentEncoding, props.ContentLanguage))
	return info, nil
}

// List는 Azure Blob 목록을 한 페이지씩 조회한다. Recursive가 true면 Flat, false면 Hierarchy(Delimiter)로 조회한다.
func (s *Store) List(ctx context.Context, opts ossfs.ListOptions) (ossfs.ListPage, error) {
	prefix, err := ossfs.CleanPrefix(opts.Prefix)
	if err != nil {
		return ossfs.ListPage{}, err
	}
	var prefixPtr *string
	if prefix != "" {
		prefixPtr = &prefix
	}
	var markerPtr *string
	if opts.Cursor != "" {
		m := opts.Cursor
		markerPtr = &m
	}
	var maxResults *int32
	if opts.MaxKeys > 0 {
		mr := int32(opts.MaxKeys)
		maxResults = &mr
	}

	if opts.Recursive {
		pager := s.containerClient.NewListBlobsFlatPager(&container.ListBlobsFlatOptions{
			Prefix:     prefixPtr,
			Marker:     markerPtr,
			MaxResults: maxResults,
			Include:    container.ListBlobsInclude{Metadata: true},
		})
		resp, pErr := pager.NextPage(ctx)
		if pErr != nil {
			return ossfs.ListPage{}, mapAzError(pErr, prefix)
		}
		page := ossfs.ListPage{
			Objects: make([]ossfs.ObjectInfo, 0, len(resp.Segment.BlobItems)),
		}
		for _, item := range resp.Segment.BlobItems {
			page.Objects = append(page.Objects, blobItemToInfo(item))
		}
		if resp.NextMarker != nil && *resp.NextMarker != "" {
			page.NextCursor = *resp.NextMarker
			page.IsTruncated = true
		}
		return page, nil
	}

	delim := opts.Delimiter
	if delim == "" {
		delim = "/"
	}
	pager := s.containerClient.NewListBlobsHierarchyPager(delim, &container.ListBlobsHierarchyOptions{
		Prefix:     prefixPtr,
		Marker:     markerPtr,
		MaxResults: maxResults,
		Include:    container.ListBlobsInclude{Metadata: true},
	})
	resp, pErr := pager.NextPage(ctx)
	if pErr != nil {
		return ossfs.ListPage{}, mapAzError(pErr, prefix)
	}
	page := ossfs.ListPage{
		Objects:  make([]ossfs.ObjectInfo, 0, len(resp.Segment.BlobItems)),
		Prefixes: make([]string, 0, len(resp.Segment.BlobPrefixes)),
	}
	for _, bp := range resp.Segment.BlobPrefixes {
		if bp != nil && bp.Name != nil && *bp.Name != "" {
			page.Prefixes = append(page.Prefixes, *bp.Name)
		}
	}
	for _, item := range resp.Segment.BlobItems {
		page.Objects = append(page.Objects, blobItemToInfo(item))
	}
	if resp.NextMarker != nil && *resp.NextMarker != "" {
		page.NextCursor = *resp.NextMarker
		page.IsTruncated = true
	}
	return page, nil
}

// Get은 Blob DownloadStream으로 객체 본문을 스트림으로 연다.
func (s *Store) Get(ctx context.Context, key string, opts ossfs.GetOptions) (io.ReadCloser, ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return nil, ossfs.ObjectInfo{}, err
	}
	dlOpts := &blob.DownloadStreamOptions{}
	if opts.RangeEnd >= 0 {
		start := opts.RangeStart
		if start < 0 {
			start = 0
		}
		dlOpts.Range = blob.HTTPRange{
			Offset: start,
			Count:  opts.RangeEnd - start + 1,
		}
	} else if opts.RangeStart > 0 {
		dlOpts.Range = blob.HTTPRange{
			Offset: opts.RangeStart,
			Count:  blob.CountToEnd,
		}
	}
	if opts.IfNoneMatch != "" {
		etag := azcore.ETag(`"` + ossfs.CleanETag(opts.IfNoneMatch) + `"`)
		dlOpts.AccessConditions = &blob.AccessConditions{
			ModifiedAccessConditions: &blob.ModifiedAccessConditions{
				IfNoneMatch: &etag,
			},
		}
	}

	bc := s.containerClient.NewBlobClient(clean)
	resp, err := bc.DownloadStream(ctx, dlOpts)
	if err != nil {
		return nil, ossfs.ObjectInfo{}, mapAzError(err, clean)
	}

	meta, internalSHA := fromAzureMetadata(resp.Metadata)
	etag := ""
	if resp.ETag != nil {
		etag = ossfs.CleanETag(string(*resp.ETag))
	}
	var size int64
	if resp.ContentLength != nil {
		size = *resp.ContentLength
	}
	var modTime time.Time
	if resp.LastModified != nil {
		modTime = *resp.LastModified
	}
	versionID := ""
	if resp.VersionID != nil {
		versionID = *resp.VersionID
	}

	info := ossfs.ObjectInfo{
		Key:        clean,
		Size:       size,
		ModTime:    modTime,
		ETag:       etag,
		Metadata:   meta,
		VersionID:  versionID,
		Encryption: extractAzureEncryption(resp.IsServerEncrypted, resp.EncryptionScope, resp.EncryptionKeySHA256),
		Checksums:  extractChecksums(etag, resp.ContentMD5, internalSHA),
	}
	info.ApplySystemMetadata(extractAzureSystemMetadata(resp.ContentType, resp.CacheControl, resp.ContentDisposition, resp.ContentEncoding, resp.ContentLanguage))
	return resp.Body, info, nil
}

// Put은 partSize 이하이면 단일 Block Blob 업로드로, 초과하면 StageBlock + CommitBlockList로 전송한다.
func (s *Store) Put(ctx context.Context, key string, r io.Reader, opts ossfs.PutOptions) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	partSize := opts.PartSize
	if partSize <= 0 {
		partSize = s.partSize
	}

	if opts.ContentLength > 0 && opts.ContentLength <= partSize {
		data, err := io.ReadAll(r)
		if err != nil {
			return ossfs.ObjectInfo{}, err
		}
		return s.putSingle(ctx, clean, data, opts)
	}

	firstChunk := make([]byte, partSize+1)
	n, readErr := io.ReadFull(r, firstChunk)
	if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
		return s.putSingle(ctx, clean, firstChunk[:n], opts)
	}
	if readErr != nil {
		return ossfs.ObjectInfo{}, readErr
	}

	return s.putMultipart(ctx, clean, firstChunk[:partSize], firstChunk[partSize:], r, partSize, opts)
}

func (s *Store) putSingle(ctx context.Context, key string, data []byte, opts ossfs.PutOptions) (ossfs.ObjectInfo, error) {
	md5Sum := md5.Sum(data)
	md5Hex := hex.EncodeToString(md5Sum[:])
	shaSum := sha256.Sum256(data)
	shaHex := hex.EncodeToString(shaSum[:])

	if opts.ContentMD5 != "" && !strings.EqualFold(strings.TrimSpace(opts.ContentMD5), md5Hex) {
		return ossfs.ObjectInfo{}, fmt.Errorf("%w: md5 expected=%s actual=%s", ossfs.ErrChecksumMismatch, opts.ContentMD5, md5Hex)
	}
	if opts.ChecksumSHA256 != "" && !strings.EqualFold(strings.TrimSpace(opts.ChecksumSHA256), shaHex) {
		return ossfs.ObjectInfo{}, fmt.Errorf("%w: sha256 expected=%s actual=%s", ossfs.ErrChecksumMismatch, opts.ChecksumSHA256, shaHex)
	}

	sys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
	azMeta := toAzureMetadata(opts.Metadata, shaHex)
	headers := buildAzureHTTPHeaders(sys, md5Sum[:])

	bb := s.containerClient.NewBlockBlobClient(key)
	resp, err := bb.Upload(ctx, streaming.NopCloser(bytes.NewReader(data)), &blockblob.UploadOptions{
		HTTPHeaders: headers,
		Metadata:    azMeta,
	})
	if err != nil {
		return ossfs.ObjectInfo{}, mapAzError(err, key)
	}

	etag := ""
	if resp.ETag != nil {
		etag = ossfs.CleanETag(string(*resp.ETag))
	}
	modTime := time.Now().UTC()
	if resp.LastModified != nil {
		modTime = *resp.LastModified
	}
	userMeta, _ := fromAzureMetadata(azMeta)
	info := ossfs.ObjectInfo{
		Key:                key,
		Size:               int64(len(data)),
		ModTime:            modTime,
		ETag:               etag,
		Metadata:           userMeta,
		MultipartPartCount: 1,
		Checksums: ossfs.Checksums{
			MD5:    md5Hex,
			SHA256: shaHex,
		},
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
	opts ossfs.PutOptions,
) (ossfs.ObjectInfo, error) {
	initOpts := ossfs.MultipartInitOptions{
		ContentType:    opts.ContentType,
		System:         opts.System,
		ChecksumSHA256: opts.ChecksumSHA256,
		Metadata:       opts.Metadata,
	}
	uploadID, err := s.CreateMultipart(ctx, key, initOpts)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	completed := false
	defer func() {
		if !completed {
			_ = s.AbortMultipart(context.WithoutCancel(ctx), key, uploadID)
		}
	}()

	parts := make([]ossfs.CompletedPart, 0)
	partNum := 1

	cp, err := s.UploadPart(ctx, key, uploadID, partNum, bytes.NewReader(firstPart), int64(len(firstPart)), "")
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	parts = append(parts, cp)
	partNum++

	combined := io.MultiReader(bytes.NewReader(carryOver), rest)
	buf := make([]byte, partSize)
	for {
		n, rErr := io.ReadFull(combined, buf)
		if n > 0 {
			cp, uErr := s.UploadPart(ctx, key, uploadID, partNum, bytes.NewReader(buf[:n]), int64(n), "")
			if uErr != nil {
				return ossfs.ObjectInfo{}, uErr
			}
			parts = append(parts, cp)
			partNum++
		}
		if rErr == io.EOF || rErr == io.ErrUnexpectedEOF {
			break
		}
		if rErr != nil {
			return ossfs.ObjectInfo{}, rErr
		}
	}

	info, err := s.CompleteMultipart(ctx, key, uploadID, parts, initOpts)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	completed = true
	return info, nil
}

// Delete는 단일 Blob을 삭제한다. 이미 존재하지 않으면(404) 다른 드라이버와 동일하게 멱등(nil)으로 처리한다.
func (s *Store) Delete(ctx context.Context, key string) error {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return err
	}
	bc := s.containerClient.NewBlobClient(clean)
	_, err = bc.Delete(ctx, nil)
	if err != nil {
		mapped := mapAzError(err, clean)
		if errors.Is(mapped, ossfs.ErrNotFound) {
			return nil
		}
		return mapped
	}
	return nil
}

// Close는 Azure SDK HTTP 클라이언트가 별도 정리를 요구하지 않으므로 nil을 반환한다.
func (s *Store) Close() error { return nil }

// PutDelta는 Azure GetBlockList(Committed)를 조회해 해시가 동일한 블록은 StageBlock을 생략하고
// 변경된 블록만 업로드한 뒤 기존·신규 블록 ID를 순서대로 커밋한다(DeltaUploader 구현).
func (s *Store) PutDelta(ctx context.Context, key string, r io.ReadSeeker, size int64, opts ossfs.DeltaUploadOptions) (ossfs.DeltaUploadResult, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.DeltaUploadResult{}, err
	}
	partSize := opts.PartSize
	if partSize <= 0 {
		partSize = 4 * 1024 * 1024
	}

	var (
		fullSHA string
		chunks  []ossfs.ChunkHash
	)
	if opts.Chunking == ossfs.ChunkingCDC {
		fullSHA, _, chunks, err = ossfs.ComputeCDCChunks(r, size, opts.CDC.Normalize(0))
	} else {
		fullSHA, _, chunks, err = ossfs.ComputeReadSeekerChunks(r, size, partSize)
	}
	if err != nil {
		return ossfs.DeltaUploadResult{}, err
	}

	bb := s.containerClient.NewBlockBlobClient(clean)
	committed := make(map[string]int64)
	if bl, blErr := bb.GetBlockList(ctx, blockblob.BlockListTypeCommitted, nil); blErr == nil {
		for _, blk := range bl.CommittedBlocks {
			if blk == nil || blk.Name == nil || blk.Size == nil {
				continue
			}
			committed[*blk.Name] = *blk.Size
		}
	} else if !errors.Is(mapAzError(blErr, clean), ossfs.ErrNotFound) {
		return ossfs.DeltaUploadResult{}, mapAzError(blErr, clean)
	}

	blockIDs := make([]string, len(chunks))
	staged := make(map[string]struct{}, len(chunks))
	var (
		reused      int64
		transferred int64
	)

	for i, c := range chunks {
		bid := makeDeltaBlockID(c.SHA256, c.Size)
		blockIDs[i] = bid

		if curSize, exists := committed[bid]; exists && curSize == c.Size {
			reused += c.Size
			continue
		}
		if _, already := staged[bid]; already {
			reused += c.Size
			continue
		}

		if _, err := r.Seek(c.Offset, io.SeekStart); err != nil {
			return ossfs.DeltaUploadResult{}, err
		}
		buf := make([]byte, c.Size)
		if _, err := io.ReadFull(r, buf); err != nil {
			return ossfs.DeltaUploadResult{}, err
		}
		sum := md5.Sum(buf)
		if _, err := bb.StageBlock(ctx, bid, streaming.NopCloser(bytes.NewReader(buf)), &blockblob.StageBlockOptions{
			TransactionalValidation: blob.TransferValidationTypeMD5(sum[:]),
		}); err != nil {
			return ossfs.DeltaUploadResult{}, mapAzError(err, clean)
		}
		staged[bid] = struct{}{}
		transferred += c.Size
	}

	sys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
	headers := buildAzureHTTPHeaders(sys, nil)
	resp, err := bb.CommitBlockList(ctx, blockIDs, &blockblob.CommitBlockListOptions{
		HTTPHeaders: headers,
		Metadata:    toAzureMetadata(opts.Metadata, fullSHA),
	})
	if err != nil {
		return ossfs.DeltaUploadResult{}, mapAzError(err, clean)
	}

	var info ossfs.ObjectInfo
	if st, sErr := s.Stat(ctx, clean); sErr == nil {
		st.MultipartPartCount = len(blockIDs)
		info = st
	} else {
		etag := ""
		if resp.ETag != nil {
			etag = ossfs.CleanETag(string(*resp.ETag))
		}
		info = ossfs.ObjectInfo{
			Key:                clean,
			Size:               size,
			ModTime:            time.Now().UTC(),
			ETag:               etag,
			MultipartPartCount: len(blockIDs),
		}
		info.ApplySystemMetadata(sys)
		info.Checksums.SHA256 = fullSHA
	}

	return ossfs.DeltaUploadResult{
		Object:           info,
		BytesTransferred: transferred,
		BytesReused:      reused,
		UsedDelta:        reused > 0,
	}, nil
}

// CreateMultipart는 Azure Block Blob 스테이징 세션을 초기화한다(MultipartUploader 구현).
func (s *Store) CreateMultipart(_ context.Context, key string, opts ossfs.MultipartInitOptions) (string, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return "", err
	}
	var b [4]byte
	_, _ = rand.Read(b[:])
	uploadID := hex.EncodeToString(b[:])

	s.mu.Lock()
	s.uploads[uploadID] = &pendingUpload{key: clean, opts: opts}
	s.mu.Unlock()
	return uploadID, nil
}

// UploadPart는 고정 길이 Block ID로 단일 블록을 Azure 스테이징 영역에 올린다(MultipartUploader 구현).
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

	blockID := makeBlockID(uploadID, partNumber)
	bb := s.containerClient.NewBlockBlobClient(clean)
	_, err = bb.StageBlock(ctx, blockID, streaming.NopCloser(bytes.NewReader(data)), &blockblob.StageBlockOptions{
		TransactionalValidation: blob.TransferValidationTypeMD5(sum[:]),
	})
	if err != nil {
		return ossfs.CompletedPart{}, mapAzError(err, clean)
	}
	return ossfs.CompletedPart{
		PartNumber: partNumber,
		ETag:       actualHex,
	}, nil
}

// CompleteMultipart는 스테이징된 Block ID 목록을 번호 오름차순으로 커밋해 Blob을 확정한다(MultipartUploader 구현).
func (s *Store) CompleteMultipart(ctx context.Context, key, uploadID string, parts []ossfs.CompletedPart, opts ossfs.MultipartInitOptions) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	if len(parts) == 0 {
		return ossfs.ObjectInfo{}, fmt.Errorf("%w: no multipart parts provided", ossfs.ErrInvalidKey)
	}

	sorted := make([]ossfs.CompletedPart, len(parts))
	copy(sorted, parts)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].PartNumber < sorted[j].PartNumber })

	blockIDs := make([]string, 0, len(sorted))
	for _, p := range sorted {
		blockIDs = append(blockIDs, makeBlockID(uploadID, p.PartNumber))
	}

	s.mu.Lock()
	sess := s.uploads[uploadID]
	s.mu.Unlock()

	sys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
	checksumSHA := opts.ChecksumSHA256
	meta := opts.Metadata
	if sess != nil {
		sessSys := ossfs.ResolveSystemMetadata(sess.opts.ContentType, sess.opts.System)
		sys = ossfs.MergeSystemMetadata(sessSys, sys, false)
		if checksumSHA == "" {
			checksumSHA = sess.opts.ChecksumSHA256
		}
		if len(meta) == 0 {
			meta = sess.opts.Metadata
		}
	}

	headers := buildAzureHTTPHeaders(sys, nil)
	bb := s.containerClient.NewBlockBlobClient(clean)
	resp, err := bb.CommitBlockList(ctx, blockIDs, &blockblob.CommitBlockListOptions{
		HTTPHeaders: headers,
		Metadata:    toAzureMetadata(meta, checksumSHA),
	})
	if err != nil {
		return ossfs.ObjectInfo{}, mapAzError(err, clean)
	}

	s.mu.Lock()
	delete(s.uploads, uploadID)
	s.mu.Unlock()

	if st, sErr := s.Stat(ctx, clean); sErr == nil {
		st.MultipartPartCount = len(sorted)
		return st, nil
	}
	etag := ""
	if resp.ETag != nil {
		etag = ossfs.CleanETag(string(*resp.ETag))
	}
	info := ossfs.ObjectInfo{
		Key:                clean,
		ModTime:            time.Now().UTC(),
		ETag:               etag,
		MultipartPartCount: len(sorted),
	}
	info.ApplySystemMetadata(sys)
	return info, nil
}

// AbortMultipart는 로컬 멀티파트 세션을 제거한다.
// 커밋된 기존 블롭이 없을 때만 빈 CommitBlockList 후 Delete로 미커밋 스테이징 블록을 즉시 회수한다(MultipartUploader 구현).
func (s *Store) AbortMultipart(ctx context.Context, key, uploadID string) error {
	s.mu.Lock()
	delete(s.uploads, uploadID)
	s.mu.Unlock()

	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return nil
	}
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	bc := s.containerClient.NewBlobClient(clean)
	if _, err := bc.GetProperties(cleanCtx, nil); err == nil {
		// 이미 커밋된 정상 블롭이 존재하면 덮어쓰거나 삭제하지 않는다.
		return nil
	} else if !errors.Is(mapAzError(err, clean), ossfs.ErrNotFound) {
		return nil
	}

	bb := s.containerClient.NewBlockBlobClient(clean)
	// 미커밋 블록만 있는 블롭은 빈 블록 목록 커밋 후 즉시 삭제해 정리한다.
	if _, err := bb.CommitBlockList(cleanCtx, []string{}, nil); err != nil {
		return nil
	}
	_, _ = bc.Delete(cleanCtx, nil)
	return nil
}

// ListParts는 Azure GetBlockList(Uncommitted)에서 지정 uploadID의 블록 목록을 반환한다(MultipartLister 구현).
func (s *Store) ListParts(ctx context.Context, key, uploadID string) ([]ossfs.UploadedPart, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return nil, err
	}
	bb := s.containerClient.NewBlockBlobClient(clean)
	resp, err := bb.GetBlockList(ctx, blockblob.BlockListTypeUncommitted, nil)
	if err != nil {
		mapped := mapAzError(err, clean)
		if errors.Is(mapped, ossfs.ErrNotFound) {
			return nil, nil
		}
		return nil, mapped
	}
	var parts []ossfs.UploadedPart
	for _, blk := range resp.UncommittedBlocks {
		if blk == nil || blk.Name == nil {
			continue
		}
		uid, partNum, ok := parseBlockID(*blk.Name)
		if !ok || uid != uploadID {
			continue
		}
		var sz int64
		if blk.Size != nil {
			sz = *blk.Size
		}
		parts = append(parts, ossfs.UploadedPart{
			PartNumber: partNum,
			Size:       sz,
		})
	}
	sort.Slice(parts, func(i, j int) bool { return parts[i].PartNumber < parts[j].PartNumber })
	return parts, nil
}

// ListMultipartUploads는 미커밋 블록이 포함된 블롭을 조회해 uploadID별 세션 목록을 반환한다(MultipartLister 구현).
func (s *Store) ListMultipartUploads(ctx context.Context, prefix string) ([]ossfs.MultipartUploadInfo, error) {
	cleanPrefix, err := ossfs.CleanPrefix(prefix)
	if err != nil {
		return nil, err
	}
	var prefixPtr *string
	if cleanPrefix != "" {
		prefixPtr = &cleanPrefix
	}
	pager := s.containerClient.NewListBlobsFlatPager(&container.ListBlobsFlatOptions{
		Prefix:  prefixPtr,
		Include: container.ListBlobsInclude{UncommittedBlobs: true},
	})

	type sessionKey struct {
		key string
		uid string
	}
	seen := make(map[sessionKey]ossfs.MultipartUploadInfo)
	for pager.More() {
		resp, err := pager.NextPage(ctx)
		if err != nil {
			return nil, mapAzError(err, cleanPrefix)
		}
		for _, item := range resp.Segment.BlobItems {
			if item == nil || item.Name == nil {
				continue
			}
			blobKey := *item.Name
			bb := s.containerClient.NewBlockBlobClient(blobKey)
			bl, bErr := bb.GetBlockList(ctx, blockblob.BlockListTypeUncommitted, nil)
			if bErr != nil || len(bl.UncommittedBlocks) == 0 {
				continue
			}
			var modTime time.Time
			if item.Properties != nil && item.Properties.LastModified != nil {
				modTime = *item.Properties.LastModified
			}
			for _, blk := range bl.UncommittedBlocks {
				if blk == nil || blk.Name == nil {
					continue
				}
				uid, _, ok := parseBlockID(*blk.Name)
				if !ok {
					continue
				}
				sk := sessionKey{key: blobKey, uid: uid}
				if _, exists := seen[sk]; !exists {
					seen[sk] = ossfs.MultipartUploadInfo{
						Key:       blobKey,
						UploadID:  uid,
						Initiated: modTime,
					}
				}
			}
		}
	}

	out := make([]ossfs.MultipartUploadInfo, 0, len(seen))
	for _, info := range seen {
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Key != out[j].Key {
			return out[i].Key < out[j].Key
		}
		return out[i].UploadID < out[j].UploadID
	})
	return out, nil
}

// CopyFromURL은 Azure 서버가 원격 URL에서 직접 데이터를 Pull하도록 요청한다(URLCopier 구현).
// opts.Size가 urlCopyThreshold를 초과하면 StageBlockFromURL + CommitBlockList 병렬 블록 복사로 전환한다.
func (s *Store) CopyFromURL(ctx context.Context, srcURL, dstKey string, opts ossfs.URLCopyOptions) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(dstKey)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	if strings.TrimSpace(srcURL) == "" {
		return ossfs.ObjectInfo{}, fmt.Errorf("%w: source url cannot be empty", ossfs.ErrInvalidKey)
	}

	sys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
	azMeta := toAzureMetadata(opts.Metadata, opts.ChecksumSHA256)
	headers := buildAzureHTTPHeaders(sys, nil)

	bb := s.containerClient.NewBlockBlobClient(clean)
	if opts.Size > 0 && opts.Size > s.urlCopyThreshold {
		return s.copyFromURLChunked(ctx, bb, srcURL, clean, opts.Size, headers, azMeta)
	}

	resp, err := bb.UploadBlobFromURL(ctx, srcURL, &blockblob.UploadBlobFromURLOptions{
		HTTPHeaders: headers,
		Metadata:    azMeta,
	})
	if err != nil {
		// 서명 토큰이 포함된 srcURL 원문을 오류 메시지에 절대 노출하지 않는다.
		return ossfs.ObjectInfo{}, mapAzError(err, clean)
	}

	if st, sErr := s.Stat(ctx, clean); sErr == nil {
		return st, nil
	}
	etag := ""
	if resp.ETag != nil {
		etag = ossfs.CleanETag(string(*resp.ETag))
	}
	userMeta, _ := fromAzureMetadata(azMeta)
	info := ossfs.ObjectInfo{
		Key:      clean,
		Size:     opts.Size,
		ModTime:  time.Now().UTC(),
		ETag:     etag,
		Metadata: userMeta,
	}
	info.ApplySystemMetadata(sys)
	return info, nil
}

func (s *Store) copyFromURLChunked(
	ctx context.Context,
	bb *blockblob.Client,
	srcURL, dstKey string,
	totalSize int64,
	headers *blob.HTTPHeaders,
	azMeta map[string]*string,
) (ossfs.ObjectInfo, error) {
	var b [4]byte
	_, _ = rand.Read(b[:])
	uploadID := hex.EncodeToString(b[:])

	chunkSize := s.partSize
	if chunkSize <= 0 {
		chunkSize = ossfs.DefaultPartSize
	}
	numParts := int((totalSize + chunkSize - 1) / chunkSize)
	blockIDs := make([]string, numParts)
	for i := 0; i < numParts; i++ {
		blockIDs[i] = makeBlockID(uploadID, i+1)
	}

	jobs := make(chan int, numParts)
	for i := 0; i < numParts; i++ {
		jobs <- i
	}
	close(jobs)

	workers := urlCopyConcurrency
	if workers > numParts {
		workers = numParts
	}

	partCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
	)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if partCtx.Err() != nil {
					return
				}
				start := int64(idx) * chunkSize
				count := chunkSize
				if start+count > totalSize {
					count = totalSize - start
				}
				_, sErr := bb.StageBlockFromURL(partCtx, blockIDs[idx], srcURL, &blockblob.StageBlockFromURLOptions{
					Range: blob.HTTPRange{
						Offset: start,
						Count:  count,
					},
				})
				if sErr != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = mapAzError(sErr, dstKey)
					}
					errMu.Unlock()
					cancel()
					return
				}
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return ossfs.ObjectInfo{}, firstErr
	}

	resp, err := bb.CommitBlockList(ctx, blockIDs, &blockblob.CommitBlockListOptions{
		HTTPHeaders: headers,
		Metadata:    azMeta,
	})
	if err != nil {
		return ossfs.ObjectInfo{}, mapAzError(err, dstKey)
	}
	if st, sErr := s.Stat(ctx, dstKey); sErr == nil {
		st.MultipartPartCount = numParts
		return st, nil
	}
	etag := ""
	if resp.ETag != nil {
		etag = ossfs.CleanETag(string(*resp.ETag))
	}
	userMeta, _ := fromAzureMetadata(azMeta)
	return ossfs.ObjectInfo{
		Key:                dstKey,
		Size:               totalSize,
		ModTime:            time.Now().UTC(),
		ETag:               etag,
		Metadata:           userMeta,
		MultipartPartCount: numParts,
	}, nil
}

// PresignGet은 읽기 전용 Blob SAS URL을 발급한다(Presigner 구현).
func (s *Store) PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error) {
	return s.presignBlob(ctx, s.container, key, sas.BlobPermissions{Read: true}, ttl)
}

// PresignPut은 생성·쓰기 전용 Blob SAS URL을 발급한다(Presigner 구현).
func (s *Store) PresignPut(ctx context.Context, key string, ttl time.Duration) (string, error) {
	return s.presignBlob(ctx, s.container, key, sas.BlobPermissions{Create: true, Write: true}, ttl)
}

func (s *Store) presignBlob(ctx context.Context, containerName, key string, perms sas.BlobPermissions, ttl time.Duration) (string, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return "", err
	}
	if ttl <= 0 {
		ttl = 30 * time.Minute
	}

	blobURL := fmt.Sprintf("%s/%s/%s", s.serviceURL, containerName, clean)
	if s.sasToken != "" {
		return appendQuery(blobURL, s.sasToken)
	}

	protocol := sas.ProtocolHTTPS
	if strings.HasPrefix(strings.ToLower(s.serviceURL), "http://") {
		protocol = sas.ProtocolHTTPSandHTTP
	}
	now := time.Now().UTC()
	sigVals := sas.BlobSignatureValues{
		Protocol:      protocol,
		StartTime:     now.Add(-1 * time.Minute),
		ExpiryTime:    now.Add(ttl),
		Permissions:   perms.String(),
		ContainerName: containerName,
		BlobName:      clean,
	}

	if s.sharedKey != nil {
		qp, qErr := sigVals.SignWithSharedKey(s.sharedKey)
		if qErr != nil {
			return "", fmt.Errorf("azblob: failed to sign blob sas: %w", qErr)
		}
		return blobURL + "?" + qp.Encode(), nil
	}
	if s.tokenCred != nil {
		startStr := now.Add(-1 * time.Minute).Format(sas.TimeFormat)
		expiryStr := now.Add(ttl).Format(sas.TimeFormat)
		udc, uErr := s.serviceClient.GetUserDelegationCredential(ctx, service.KeyInfo{
			Start:  &startStr,
			Expiry: &expiryStr,
		}, nil)
		if uErr != nil {
			return "", fmt.Errorf("azblob: failed to acquire user delegation credential: %w", uErr)
		}
		qp, qErr := sigVals.SignWithUserDelegation(udc)
		if qErr != nil {
			return "", fmt.Errorf("azblob: failed to sign user delegation sas: %w", qErr)
		}
		return blobURL + "?" + qp.Encode(), nil
	}
	return "", fmt.Errorf("%w: presign requires shared key, token credential, or sas token", ossfs.ErrNotSupported)
}

// Copy는 동일 스토리지 계정 내 객체를 서버사이드 URL 복사로 복제한다(ServerSideCopier 구현).
func (s *Store) Copy(ctx context.Context, srcKey, dstKey string, opts ossfs.CopyOptions) (ossfs.ObjectInfo, error) {
	srcClean, err := ossfs.CleanKey(srcKey)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	srcContainer := opts.SourceBucket
	if srcContainer == "" {
		srcContainer = s.container
	}

	var srcURL string
	if s.sharedKey != nil || s.tokenCred != nil || s.sasToken != "" {
		srcURL, err = s.presignBlob(ctx, srcContainer, srcClean, sas.BlobPermissions{Read: true}, 15*time.Minute)
		if err != nil {
			return ossfs.ObjectInfo{}, err
		}
	} else {
		srcURL = fmt.Sprintf("%s/%s/%s", s.serviceURL, srcContainer, srcClean)
	}

	// 메타데이터·헤더 교체 요청이 없으면 원본 헤더·메타데이터를 그대로 유지하기 위해 nil을 전달한다.
	if !opts.ReplaceMetadata && opts.ContentType == "" && opts.System.IsZero() && len(opts.Metadata) == 0 {
		return s.CopyFromURL(ctx, srcURL, dstKey, ossfs.URLCopyOptions{})
	}
	return s.CopyFromURL(ctx, srcURL, dstKey, ossfs.URLCopyOptions{
		ContentType: opts.ContentType,
		System:      opts.System,
		Metadata:    opts.Metadata,
	})
}

// UpdateMetadata는 SetHTTPHeaders와 SetMetadata로 본문 재업로드 없이 메타데이터를 갱신한다(MetadataUpdater 구현).
// Azure SetHTTPHeaders는 생략된 ContentMD5를 지우므로 기존 ContentMD5를 반드시 보존한다.
func (s *Store) UpdateMetadata(ctx context.Context, key string, opts ossfs.MetadataUpdateOptions) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	bc := s.containerClient.NewBlobClient(clean)
	props, err := bc.GetProperties(ctx, nil)
	if err != nil {
		return ossfs.ObjectInfo{}, mapAzError(err, clean)
	}

	curSys := extractAzureSystemMetadata(props.ContentType, props.CacheControl, props.ContentDisposition, props.ContentEncoding, props.ContentLanguage)
	curUser, curSHA := fromAzureMetadata(props.Metadata)

	newSys := ossfs.MergeSystemMetadata(curSys, opts.System, opts.ReplaceSystem)
	newUser := ossfs.MergeUserMetadata(curUser, opts.Metadata, opts.DeleteKeys, opts.ReplaceMetadata)

	headers := buildAzureHTTPHeaders(newSys, props.ContentMD5)
	if headers == nil {
		headers = &blob.HTTPHeaders{}
	}
	if _, err := bc.SetHTTPHeaders(ctx, *headers, nil); err != nil {
		return ossfs.ObjectInfo{}, mapAzError(err, clean)
	}

	azMeta := toAzureMetadata(newUser, curSHA)
	if azMeta == nil {
		azMeta = map[string]*string{}
	}
	if _, err := bc.SetMetadata(ctx, azMeta, nil); err != nil {
		return ossfs.ObjectInfo{}, mapAzError(err, clean)
	}
	return s.Stat(ctx, clean)
}

// DeleteBatch는 제한된 동시성으로 여러 Blob을 병렬 삭제한다(BatchDeleter 구현).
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
	if workers > len(keys) {
		workers = len(keys)
	}

	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		errs []ossfs.DeleteError
	)
	for i := 0; i < workers; i++ {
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

// makeBlockID는 Azure Block Blob 규칙(동일 블롭 내 모든 Block ID의 바이트 길이 동일)을 만족하는 고정 길이 Base64 ID를 만든다.
func makeBlockID(uploadID string, partNumber int) string {
	raw := fmt.Sprintf("%s-%06d", uploadID, partNumber)
	return base64.StdEncoding.EncodeToString([]byte(raw))
}

// makeDeltaBlockID는 청크 해시(16자리 hex)와 길이(10자리)로 고정 길이(29바이트 -> Base64 40자) Block ID를 생성한다.
func makeDeltaBlockID(sha256Hex16 string, chunkLen int64) string {
	sha := strings.ToLower(strings.TrimSpace(sha256Hex16))
	if len(sha) > 16 {
		sha = sha[:16]
	}
	raw := fmt.Sprintf("d-%016s-%010d", sha, chunkLen)
	return base64.StdEncoding.EncodeToString([]byte(raw))
}

func parseBlockID(blockID string) (uploadID string, partNumber int, ok bool) {
	raw, err := base64.StdEncoding.DecodeString(blockID)
	if err != nil {
		return "", 0, false
	}
	s := string(raw)
	idx := strings.LastIndexByte(s, '-')
	if idx <= 0 || idx+1 >= len(s) {
		return "", 0, false
	}
	num, err := strconv.Atoi(s[idx+1:])
	if err != nil || num < 1 {
		return "", 0, false
	}
	return s[:idx], num, true
}

// toAzureMetadata는 Azure C# 식별자 제약과 ASCII 제약에 맞춰 키·값을 가역 변환하고 oss_sha256을 기록한다.
func toAzureMetadata(src map[string]string, sha256Hex string) map[string]*string {
	filtered := ossfs.FilterUserMetadata(src)
	if len(filtered) == 0 && sha256Hex == "" {
		return nil
	}
	dst := make(map[string]*string, len(filtered)+1)
	for k, v := range filtered {
		wireKey := ossfs.EncodeAzureMetaKey(k)
		if wireKey == "" {
			continue
		}
		val := ossfs.EncodeMetadataValue(v)
		dst[wireKey] = &val
	}
	if sha256Hex != "" {
		val := strings.ToLower(strings.TrimSpace(sha256Hex))
		dst[ossfs.EncodeAzureMetaKey(ossfs.MetaKeySHA256)] = &val
	}
	return dst
}

// fromAzureMetadata는 Azure 메타데이터 키·값을 가역 복원하고 사용자 메타데이터와 내부 oss-sha256을 분리한다.
func fromAzureMetadata(src map[string]*string) (map[string]string, string) {
	if len(src) == 0 {
		return nil, ""
	}
	decoded := make(map[string]string, len(src))
	for k, v := range src {
		if v == nil {
			continue
		}
		key := ossfs.DecodeAzureMetaKey(k)
		if key == "" {
			continue
		}
		decoded[key] = ossfs.DecodeMetadataValue(*v)
	}
	user, internal := ossfs.SplitMetadata(decoded)
	var sha string
	if internal != nil {
		sha = strings.ToLower(strings.TrimSpace(internal[ossfs.MetaKeySHA256]))
	}
	return user, sha
}

func buildAzureHTTPHeaders(sys ossfs.SystemMetadata, contentMD5 []byte) *blob.HTTPHeaders {
	if sys.ContentType == "" && sys.CacheControl == "" && sys.ContentDisposition == "" &&
		sys.ContentEncoding == "" && sys.ContentLanguage == "" && len(contentMD5) == 0 {
		return nil
	}
	h := &blob.HTTPHeaders{}
	if len(contentMD5) > 0 {
		h.BlobContentMD5 = contentMD5
	}
	if sys.ContentType != "" {
		v := sys.ContentType
		h.BlobContentType = &v
	}
	if sys.CacheControl != "" {
		v := sys.CacheControl
		h.BlobCacheControl = &v
	}
	if sys.ContentDisposition != "" {
		v := sys.ContentDisposition
		h.BlobContentDisposition = &v
	}
	if sys.ContentEncoding != "" {
		v := sys.ContentEncoding
		h.BlobContentEncoding = &v
	}
	if sys.ContentLanguage != "" {
		v := sys.ContentLanguage
		h.BlobContentLanguage = &v
	}
	return h
}

func extractAzureSystemMetadata(contentType, cacheControl, contentDisposition, contentEncoding, contentLanguage *string) ossfs.SystemMetadata {
	var sm ossfs.SystemMetadata
	if contentType != nil {
		sm.ContentType = *contentType
	}
	if cacheControl != nil {
		sm.CacheControl = *cacheControl
	}
	if contentDisposition != nil {
		sm.ContentDisposition = *contentDisposition
	}
	if contentEncoding != nil {
		sm.ContentEncoding = *contentEncoding
	}
	if contentLanguage != nil {
		sm.ContentLanguage = *contentLanguage
	}
	return sm
}

func extractAzureEncryption(isEncrypted *bool, scope, keySHA *string) string {
	if keySHA != nil && *keySHA != "" {
		return "CPK:" + *keySHA
	}
	if scope != nil && *scope != "" {
		return "Scope:" + *scope
	}
	if isEncrypted != nil && *isEncrypted {
		return "AES256"
	}
	return ""
}

func blobItemToInfo(item *container.BlobItem) ossfs.ObjectInfo {
	if item == nil {
		return ossfs.ObjectInfo{}
	}
	key := ""
	if item.Name != nil {
		key = *item.Name
	}
	var size int64
	var modTime time.Time
	etag := ""
	tier := ""
	versionID := ""
	var contentMD5 []byte
	var sys ossfs.SystemMetadata
	var enc string
	if item.VersionID != nil {
		versionID = *item.VersionID
	}
	if item.Properties != nil {
		if item.Properties.ContentLength != nil {
			size = *item.Properties.ContentLength
		}
		if item.Properties.LastModified != nil {
			modTime = *item.Properties.LastModified
		}
		if item.Properties.ETag != nil {
			etag = ossfs.CleanETag(string(*item.Properties.ETag))
		}
		if item.Properties.AccessTier != nil {
			tier = string(*item.Properties.AccessTier)
		}
		sys = extractAzureSystemMetadata(item.Properties.ContentType, item.Properties.CacheControl, item.Properties.ContentDisposition, item.Properties.ContentEncoding, item.Properties.ContentLanguage)
		enc = extractAzureEncryption(item.Properties.ServerEncrypted, item.Properties.EncryptionScope, item.Properties.CustomerProvidedKeySHA256)
		contentMD5 = item.Properties.ContentMD5
	}
	meta, internalSHA := fromAzureMetadata(item.Metadata)
	info := ossfs.ObjectInfo{
		Key:          key,
		Size:         size,
		ModTime:      modTime,
		ETag:         etag,
		Metadata:     meta,
		StorageClass: tier,
		VersionID:    versionID,
		Encryption:   enc,
		Checksums:    extractChecksums(etag, contentMD5, internalSHA),
	}
	info.ApplySystemMetadata(sys)
	return info
}

func extractChecksums(cleanedETag string, contentMD5 []byte, internalSHA string) ossfs.Checksums {
	var cs ossfs.Checksums
	if len(contentMD5) > 0 {
		cs.MD5 = hex.EncodeToString(contentMD5)
	} else if ossfs.IsSinglePartMD5ETag(cleanedETag) {
		cs.MD5 = cleanedETag
	}
	if internalSHA != "" {
		cs.SHA256 = strings.ToLower(strings.TrimSpace(internalSHA))
	}
	return cs
}

func mapAzError(err error, key string) error {
	if err == nil {
		return nil
	}
	if bloberror.HasCode(err, bloberror.BlobNotFound, bloberror.ContainerNotFound) {
		return fmt.Errorf("%w: %s", ossfs.ErrNotFound, key)
	}
	if bloberror.HasCode(err, bloberror.MD5Mismatch, bloberror.CRC64Mismatch) {
		return fmt.Errorf("%w: %s", ossfs.ErrChecksumMismatch, key)
	}
	var respErr *azcore.ResponseError
	if errors.As(err, &respErr) {
		if respErr.StatusCode == http.StatusNotFound {
			return fmt.Errorf("%w: %s", ossfs.ErrNotFound, key)
		}
		return fmt.Errorf("azblob: %s (status %d, code %s)", key, respErr.StatusCode, respErr.ErrorCode)
	}
	return err
}

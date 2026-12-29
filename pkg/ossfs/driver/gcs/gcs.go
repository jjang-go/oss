package gcs

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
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

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"

	"github.com/jjang-go/oss/pkg/ossfs"
)

const (
	maxComposeComponents = 32
	deleteConcurrency    = 8
	uploadChunkAlign     = 256 * 1024 // GCS resumable upload 청크 정렬 단위(256 KiB)
	tempMultipartPrefix  = ".oss-tmp/multipart/"
	tempDeltaPrefix      = ".oss-tmp/delta/"
)

type pendingUpload struct {
	key        string
	opts       ossfs.MultipartInitOptions
	components map[int]string
}

// Store는 Google Cloud Storage를 ossfs.Store, ServerSideCopier, BatchDeleter,
// Presigner(V4 Signed URL), MultipartUploader(Compose 기반)로 구현한다.
type Store struct {
	client         *storage.Client
	bucket         *storage.BucketHandle
	bucketName     string
	projectID      string
	partSize       int64
	googleAccessID string
	privateKey     []byte
	ownClient      bool

	mu      sync.Mutex
	uploads map[string]*pendingUpload
}

// Stat은 객체 속성(Attrs)을 조회해 크기·ETag·MD5·CRC32C·SHA-256 메타데이터를 반환한다.
func (s *Store) Stat(ctx context.Context, key string) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	attrs, err := s.bucket.Object(clean).Attrs(ctx)
	if err != nil {
		return ossfs.ObjectInfo{}, mapGCSError(err, clean)
	}
	return attrsToInfo(attrs), nil
}

// List는 iterator.NewPager로 GCS 객체 목록과 가상 디렉터리 프리픽스를 한 페이지만 조회한다.
func (s *Store) List(ctx context.Context, opts ossfs.ListOptions) (ossfs.ListPage, error) {
	prefix, err := ossfs.CleanPrefix(opts.Prefix)
	if err != nil {
		return ossfs.ListPage{}, err
	}

	q := &storage.Query{Prefix: prefix}
	if !opts.Recursive {
		delim := opts.Delimiter
		if delim == "" {
			delim = "/"
		}
		q.Delimiter = delim
	}

	pageSize := opts.MaxKeys
	if pageSize <= 0 {
		pageSize = 1000
	}

	it := s.bucket.Objects(ctx, q)
	pager := iterator.NewPager(it, pageSize, opts.Cursor)

	var raw []*storage.ObjectAttrs
	nextToken, err := pager.NextPage(&raw)
	if err != nil {
		return ossfs.ListPage{}, mapGCSError(err, prefix)
	}

	page := ossfs.ListPage{
		Objects:     make([]ossfs.ObjectInfo, 0, len(raw)),
		Prefixes:    make([]string, 0),
		NextCursor:  nextToken,
		IsTruncated: nextToken != "",
	}
	for _, attrs := range raw {
		if attrs.Prefix != "" {
			page.Prefixes = append(page.Prefixes, attrs.Prefix)
			continue
		}
		if attrs.Name != "" {
			page.Objects = append(page.Objects, attrsToInfo(attrs))
		}
	}
	return page, nil
}

// Get은 GCS 객체 본문 스트림을 연다. RangeStart/RangeEnd 지정 시 NewRangeReader를 사용한다.
func (s *Store) Get(ctx context.Context, key string, opts ossfs.GetOptions) (io.ReadCloser, ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return nil, ossfs.ObjectInfo{}, err
	}

	oh := s.bucket.Object(clean)

	var r *storage.Reader
	if opts.RangeEnd >= 0 {
		start := opts.RangeStart
		if start < 0 {
			start = 0
		}
		length := opts.RangeEnd - start + 1
		r, err = oh.NewRangeReader(ctx, start, length)
	} else if opts.RangeStart > 0 {
		r, err = oh.NewRangeReader(ctx, opts.RangeStart, -1)
	} else {
		r, err = oh.NewReader(ctx)
	}
	if err != nil {
		return nil, ossfs.ObjectInfo{}, mapGCSError(err, clean)
	}

	info := ossfs.ObjectInfo{
		Key:         clean,
		Size:        r.Attrs.Size,
		ModTime:     r.Attrs.LastModified,
		ContentType: r.Attrs.ContentType,
	}
	if opts.RangeEnd >= 0 || opts.RangeStart > 0 {
		info.Size = r.Remain()
	}
	// Range 응답에는 전체 ETag/사용자 메타데이터가 비어 있을 수 있으므로 필요 시 메타데이터를 보강한다.
	if attrs, aErr := oh.Attrs(ctx); aErr == nil {
		full := attrsToInfo(attrs)
		if opts.RangeEnd >= 0 || opts.RangeStart > 0 {
			full.Size = r.Remain()
		}
		info = full
	}
	return r, info, nil
}

// Put은 단일 청크 객체는 버퍼 해시 검증 후 업로드하고, partSize 초과 스트림은 청크 스트리밍으로 업로드한다.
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

	return s.putStreaming(ctx, clean, io.MultiReader(bytes.NewReader(firstChunk[:n]), r), partSize, opts)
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
	meta := toGCSMetadata(opts.Metadata, shaHex)
	w := s.bucket.Object(key).NewWriter(ctx)
	applyGCSWriterSystemHeaders(w, sys)
	w.Metadata = meta
	w.MD5 = md5Sum[:]

	if _, err := w.Write(data); err != nil {
		_ = w.Close()
		return ossfs.ObjectInfo{}, mapGCSError(err, key)
	}
	if err := w.Close(); err != nil {
		return ossfs.ObjectInfo{}, mapGCSError(err, key)
	}
	if attrs := w.Attrs(); attrs != nil {
		info := attrsToInfo(attrs)
		if info.Checksums.MD5 == "" {
			info.Checksums.MD5 = md5Hex
		}
		if info.Checksums.SHA256 == "" {
			info.Checksums.SHA256 = shaHex
		}
		return info, nil
	}
	userMeta, _ := fromGCSMetadata(meta)
	info := ossfs.ObjectInfo{
		Key:       key,
		Size:      int64(len(data)),
		ModTime:   time.Now().UTC(),
		Metadata:  userMeta,
		Checksums: ossfs.Checksums{MD5: md5Hex, SHA256: shaHex},
	}
	info.ApplySystemMetadata(sys)
	return info, nil
}

func (s *Store) putStreaming(ctx context.Context, key string, r io.Reader, partSize int64, opts ossfs.PutOptions) (ossfs.ObjectInfo, error) {
	sys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
	meta := toGCSMetadata(opts.Metadata, opts.ChecksumSHA256)
	w := s.bucket.Object(key).NewWriter(ctx)
	applyGCSWriterSystemHeaders(w, sys)
	w.Metadata = meta
	w.ChunkSize = alignChunkSize(partSize)
	if opts.ContentMD5 != "" {
		if rawMD5, err := hex.DecodeString(strings.TrimSpace(opts.ContentMD5)); err == nil && len(rawMD5) == md5.Size {
			w.MD5 = rawMD5
		}
	}

	md5Hash := md5.New()
	shaHash := sha256.New()
	tee := io.TeeReader(r, io.MultiWriter(md5Hash, shaHash))
	written, err := io.Copy(w, tee)
	if err != nil {
		_ = w.Close()
		return ossfs.ObjectInfo{}, mapGCSError(err, key)
	}
	if err := w.Close(); err != nil {
		return ossfs.ObjectInfo{}, mapGCSError(err, key)
	}

	md5Hex := hex.EncodeToString(md5Hash.Sum(nil))
	shaHex := hex.EncodeToString(shaHash.Sum(nil))
	if opts.ContentMD5 != "" && !strings.EqualFold(strings.TrimSpace(opts.ContentMD5), md5Hex) {
		_ = s.Delete(context.WithoutCancel(ctx), key)
		return ossfs.ObjectInfo{}, fmt.Errorf("%w: md5 expected=%s actual=%s", ossfs.ErrChecksumMismatch, opts.ContentMD5, md5Hex)
	}
	if opts.ChecksumSHA256 != "" && !strings.EqualFold(strings.TrimSpace(opts.ChecksumSHA256), shaHex) {
		_ = s.Delete(context.WithoutCancel(ctx), key)
		return ossfs.ObjectInfo{}, fmt.Errorf("%w: sha256 expected=%s actual=%s", ossfs.ErrChecksumMismatch, opts.ChecksumSHA256, shaHex)
	}

	if attrs := w.Attrs(); attrs != nil {
		info := attrsToInfo(attrs)
		if info.Checksums.SHA256 == "" {
			info.Checksums.SHA256 = shaHex
		}
		if info.Checksums.MD5 == "" {
			info.Checksums.MD5 = md5Hex
		}
		return info, nil
	}
	userMeta, _ := fromGCSMetadata(meta)
	info := ossfs.ObjectInfo{
		Key:       key,
		Size:      written,
		ModTime:   time.Now().UTC(),
		Metadata:  userMeta,
		Checksums: ossfs.Checksums{MD5: md5Hex, SHA256: shaHex},
	}
	info.ApplySystemMetadata(sys)
	return info, nil
}

// Delete는 단일 객체를 삭제한다. 이미 없는 객체(404)는 멱등(nil) 처리한다.
func (s *Store) Delete(ctx context.Context, key string) error {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return err
	}
	err = s.bucket.Object(clean).Delete(ctx)
	if err != nil {
		mapped := mapGCSError(err, clean)
		if errors.Is(mapped, ossfs.ErrNotFound) {
			return nil
		}
		return mapped
	}
	return nil
}

// Close는 이 Store가 생성한 *storage.Client를 닫는다.
func (s *Store) Close() error {
	if s.ownClient && s.client != nil {
		return s.client.Close()
	}
	return nil
}

// PutDelta는 기존 GCS 객체 앞부분이 동일하고 끝에 데이터가 추가된 경우에만
// 꼬리 바이트를 임시 객체로 업로드한 뒤 Compose로 병합한다(DeltaUploader 구현).
// 중간 구간 수정이나 신규 객체는 일반 Put으로 안전하게 폴백한다.
func (s *Store) PutDelta(ctx context.Context, key string, r io.ReadSeeker, size int64, opts ossfs.DeltaUploadOptions) (ossfs.DeltaUploadResult, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.DeltaUploadResult{}, err
	}

	var remote *ossfs.ObjectInfo
	if opts.RemoteInfo != nil {
		remote = opts.RemoteInfo
	} else if st, sErr := s.Stat(ctx, clean); sErr == nil {
		remote = &st
	}

	if remote != nil && remote.Size > 0 && size > remote.Size && remote.Checksums.SHA256 != "" {
		prefixSHA, fullSHA, hErr := ossfs.ComputePrefixAndFullSHA256(r, remote.Size, size)
		if hErr != nil {
			return ossfs.DeltaUploadResult{}, hErr
		}
		if strings.EqualFold(prefixSHA, remote.Checksums.SHA256) {
			tailSize := size - remote.Size
			var rnd [6]byte
			_, _ = rand.Read(rnd[:])
			tailKey := fmt.Sprintf("%s%s/tail", tempDeltaPrefix, hex.EncodeToString(rnd[:]))

			if _, err := r.Seek(remote.Size, io.SeekStart); err != nil {
				return ossfs.DeltaUploadResult{}, err
			}
			tailWriter := s.bucket.Object(tailKey).NewWriter(ctx)
			md5Hash := md5.New()
			sr := io.LimitReader(r, tailSize)
			if _, err := io.Copy(tailWriter, io.TeeReader(sr, md5Hash)); err != nil {
				_ = tailWriter.Close()
				_ = s.bucket.Object(tailKey).Delete(context.WithoutCancel(ctx))
				return ossfs.DeltaUploadResult{}, mapGCSError(err, tailKey)
			}
			if err := tailWriter.Close(); err != nil {
				_ = s.bucket.Object(tailKey).Delete(context.WithoutCancel(ctx))
				return ossfs.DeltaUploadResult{}, mapGCSError(err, tailKey)
			}
			defer func() {
				cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
				defer cancel()
				_ = s.bucket.Object(tailKey).Delete(cleanCtx)
			}()

			sys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
			composer := s.bucket.Object(clean).ComposerFrom(s.bucket.Object(clean), s.bucket.Object(tailKey))
			applyGCSComposerSystemHeaders(composer, sys)
			composer.Metadata = toGCSMetadata(opts.Metadata, fullSHA)
			attrs, err := composer.Run(ctx)
			if err != nil {
				return ossfs.DeltaUploadResult{}, mapGCSError(err, clean)
			}
			info := attrsToInfo(attrs)
			if info.Checksums.SHA256 == "" {
				info.Checksums.SHA256 = fullSHA
			}
			return ossfs.DeltaUploadResult{
				Object:           info,
				BytesTransferred: tailSize,
				BytesReused:      remote.Size,
				UsedDelta:        true,
			}, nil
		}
	}

	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return ossfs.DeltaUploadResult{}, err
	}
	info, err := s.Put(ctx, clean, r, ossfs.PutOptions{
		ContentType:    opts.ContentType,
		System:         opts.System,
		ContentLength:  size,
		ChecksumSHA256: opts.ChecksumSHA256,
		Metadata:       opts.Metadata,
		PartSize:       opts.PartSize,
	})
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

// Copy는 GCS 서버 내부에서 객체를 복사한다(ServerSideCopier 구현).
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
		srcBucket = s.bucketName
	}

	srcObj := s.client.Bucket(srcBucket).Object(srcClean)
	copier := s.bucket.Object(dstClean).CopierFrom(srcObj)
	sys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
	if opts.ReplaceMetadata {
		copier.Metadata = toGCSMetadata(opts.Metadata, "")
	}
	applyGCSCopierSystemHeaders(copier, sys)

	attrs, err := copier.Run(ctx)
	if err != nil {
		return ossfs.ObjectInfo{}, mapGCSError(err, dstClean)
	}
	return attrsToInfo(attrs), nil
}

// UpdateMetadata는 ObjectHandle.Update로 본문 재업로드 없이 메타데이터를 갱신한다(MetadataUpdater 구현).
// 내부 oss-sha256 체크섬은 보존하고 모든 사용자 키가 지워진 경우 빈 맵을 보내 삭제를 반영한다.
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
	rawMeta := toGCSMetadata(newUser, cur.Checksums.SHA256)
	if rawMeta == nil {
		rawMeta = map[string]string{}
	}

	// GCS Objects.Patch는 metadata 맵을 병합(merge)하므로 제거되는 키가 있으면
	// 본문 재업로드 없이 단일 호출로 원자적 교체하는 서버사이드 자기 복사(CopierFrom)를 사용한다.
	hasRemovedKey := false
	for k := range cur.Metadata {
		if _, keep := newUser[k]; !keep {
			hasRemovedKey = true
			break
		}
	}
	if hasRemovedKey {
		copier := s.bucket.Object(clean).CopierFrom(s.bucket.Object(clean))
		applyGCSCopierSystemHeaders(copier, newSys)
		copier.Metadata = rawMeta
		attrs, err := copier.Run(ctx)
		if err != nil {
			return ossfs.ObjectInfo{}, mapGCSError(err, clean)
		}
		return attrsToInfo(attrs), nil
	}

	attrs, err := s.bucket.Object(clean).Update(ctx, storage.ObjectAttrsToUpdate{
		ContentType:        newSys.ContentType,
		CacheControl:       newSys.CacheControl,
		ContentDisposition: newSys.ContentDisposition,
		ContentEncoding:    newSys.ContentEncoding,
		ContentLanguage:    newSys.ContentLanguage,
		Metadata:           rawMeta,
	})
	if err != nil {
		return ossfs.ObjectInfo{}, mapGCSError(err, clean)
	}
	return attrsToInfo(attrs), nil
}

// CreateMultipart는 임시 컴포넌트 객체 기반 GCS Compose 멀티파트 세션을 생성한다(MultipartUploader 구현).
func (s *Store) CreateMultipart(_ context.Context, key string, opts ossfs.MultipartInitOptions) (string, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return "", err
	}
	var b [4]byte
	_, _ = rand.Read(b[:])
	uploadID := hex.EncodeToString(b[:])

	s.mu.Lock()
	s.uploads[uploadID] = &pendingUpload{
		key:        clean,
		opts:       opts,
		components: make(map[int]string),
	}
	s.mu.Unlock()
	return uploadID, nil
}

// UploadPart는 단일 파트를 임시 컴포넌트 객체(.oss-tmp/multipart/<uploadID>/part-<06d>)로 업로드한다(MultipartUploader 구현).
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

	partKey := fmt.Sprintf("%s%s/part-%06d", tempMultipartPrefix, uploadID, partNumber)
	w := s.bucket.Object(partKey).NewWriter(ctx)
	w.MD5 = sum[:]
	w.Metadata = map[string]string{
		"oss-target-key": clean,
	}
	if _, err := w.Write(data); err != nil {
		_ = w.Close()
		return ossfs.CompletedPart{}, mapGCSError(err, clean)
	}
	if err := w.Close(); err != nil {
		return ossfs.CompletedPart{}, mapGCSError(err, clean)
	}

	s.mu.Lock()
	if sess, ok := s.uploads[uploadID]; ok {
		sess.components[partNumber] = partKey
	}
	s.mu.Unlock()

	return ossfs.CompletedPart{
		PartNumber: partNumber,
		ETag:       actualHex,
	}, nil
}

// CompleteMultipart는 임시 컴포넌트 객체들을 번호 오름차순으로 Compose 병합(32개 초과 시 다단계 병합)하고
// 완료 후 임시 컴포넌트 객체들을 모두 정리한다(MultipartUploader 구현).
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

	sources := make([]string, 0, len(sorted))
	toDelete := make([]string, 0, len(sorted)+4)
	for _, p := range sorted {
		partKey := fmt.Sprintf("%s%s/part-%06d", tempMultipartPrefix, uploadID, p.PartNumber)
		sources = append(sources, partKey)
		toDelete = append(toDelete, partKey)
	}
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		for _, k := range toDelete {
			_ = s.bucket.Object(k).Delete(cleanCtx)
		}
		s.mu.Lock()
		delete(s.uploads, uploadID)
		s.mu.Unlock()
	}()

	// GCS Compose는 단일 호출당 최대 32개 소스만 허용하므로 초과 시 31개 단위로 중간 객체를 만든다.
	stageIdx := 0
	for len(sources) > maxComposeComponents {
		batch := sources[:maxComposeComponents-1]
		rest := sources[maxComposeComponents-1:]
		stageIdx++
		stageKey := fmt.Sprintf("%s%s/stage-%04d", tempMultipartPrefix, uploadID, stageIdx)
		stageHandles := make([]*storage.ObjectHandle, len(batch))
		for i, k := range batch {
			stageHandles[i] = s.bucket.Object(k)
		}
		if _, err := s.bucket.Object(stageKey).ComposerFrom(stageHandles...).Run(ctx); err != nil {
			return ossfs.ObjectInfo{}, mapGCSError(err, clean)
		}
		toDelete = append(toDelete, stageKey)
		sources = append([]string{stageKey}, rest...)
	}

	finalHandles := make([]*storage.ObjectHandle, len(sources))
	for i, k := range sources {
		finalHandles[i] = s.bucket.Object(k)
	}
	composer := s.bucket.Object(clean).ComposerFrom(finalHandles...)
	applyGCSComposerSystemHeaders(composer, sys)
	composer.Metadata = toGCSMetadata(meta, checksumSHA)

	attrs, err := composer.Run(ctx)
	if err != nil {
		return ossfs.ObjectInfo{}, mapGCSError(err, clean)
	}
	info := attrsToInfo(attrs)
	info.MultipartPartCount = len(sorted)
	return info, nil
}

// AbortMultipart는 해당 세션의 임시 컴포넌트 객체들을 삭제하고 세션을 제거한다(MultipartUploader 구현).
func (s *Store) AbortMultipart(ctx context.Context, _ string, uploadID string) error {
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()

	prefix := fmt.Sprintf("%s%s/", tempMultipartPrefix, uploadID)
	it := s.bucket.Objects(cleanCtx, &storage.Query{Prefix: prefix})
	for {
		attrs, err := it.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			break
		}
		if attrs.Name != "" {
			_ = s.bucket.Object(attrs.Name).Delete(cleanCtx)
		}
	}
	s.mu.Lock()
	delete(s.uploads, uploadID)
	s.mu.Unlock()
	return nil
}

// ListParts는 임시 파트 객체(.oss-tmp/multipart/<uploadID>/part-*)를 나열해 업로드된 파트 목록을 반환한다(MultipartLister 구현).
func (s *Store) ListParts(ctx context.Context, _ string, uploadID string) ([]ossfs.UploadedPart, error) {
	prefix := fmt.Sprintf("%s%s/part-", tempMultipartPrefix, uploadID)
	it := s.bucket.Objects(ctx, &storage.Query{Prefix: prefix})
	var parts []ossfs.UploadedPart
	for {
		attrs, err := it.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return nil, mapGCSError(err, prefix)
		}
		_, partNum, ok := parseGCSPartKey(attrs.Name)
		if !ok {
			continue
		}
		etag := ""
		if len(attrs.MD5) > 0 {
			etag = hex.EncodeToString(attrs.MD5)
		} else {
			etag = ossfs.CleanETag(attrs.Etag)
		}
		parts = append(parts, ossfs.UploadedPart{
			PartNumber: partNum,
			Size:       attrs.Size,
			ETag:       etag,
		})
	}
	sort.Slice(parts, func(i, j int) bool { return parts[i].PartNumber < parts[j].PartNumber })
	return parts, nil
}

// ListMultipartUploads는 .oss-tmp/multipart/ 아래 임시 파트를 uploadID별로 묶어 미완료 세션 목록을 반환한다(MultipartLister 구현).
func (s *Store) ListMultipartUploads(ctx context.Context, prefix string) ([]ossfs.MultipartUploadInfo, error) {
	cleanPrefix, err := ossfs.CleanPrefix(prefix)
	if err != nil {
		return nil, err
	}
	it := s.bucket.Objects(ctx, &storage.Query{Prefix: tempMultipartPrefix})
	sessions := make(map[string]ossfs.MultipartUploadInfo)
	for {
		attrs, err := it.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return nil, mapGCSError(err, tempMultipartPrefix)
		}
		uid, _, ok := parseGCSPartKey(attrs.Name)
		if !ok {
			continue
		}
		targetKey := attrs.Metadata["oss-target-key"]
		if targetKey == "" {
			targetKey = uid
		}
		ts := attrs.Created
		if ts.IsZero() {
			ts = attrs.Updated
		}
		cur, exists := sessions[uid]
		if !exists {
			sessions[uid] = ossfs.MultipartUploadInfo{
				Key:       targetKey,
				UploadID:  uid,
				Initiated: ts,
			}
			continue
		}
		if cur.Key == uid && targetKey != uid {
			cur.Key = targetKey
		}
		if !ts.IsZero() && (cur.Initiated.IsZero() || ts.Before(cur.Initiated)) {
			cur.Initiated = ts
		}
		sessions[uid] = cur
	}
	out := make([]ossfs.MultipartUploadInfo, 0, len(sessions))
	for _, info := range sessions {
		if cleanPrefix != "" && !strings.HasPrefix(info.Key, cleanPrefix) {
			continue
		}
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

func parseGCSPartKey(name string) (uploadID string, partNumber int, ok bool) {
	if !strings.HasPrefix(name, tempMultipartPrefix) {
		return "", 0, false
	}
	rest := strings.TrimPrefix(name, tempMultipartPrefix)
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 || slash+1 >= len(rest) {
		return "", 0, false
	}
	uid := rest[:slash]
	base := rest[slash+1:]
	if !strings.HasPrefix(base, "part-") {
		return "", 0, false
	}
	num, err := strconv.Atoi(strings.TrimPrefix(base, "part-"))
	if err != nil || num < 1 {
		return "", 0, false
	}
	return uid, num, true
}

// CanPresign은 오프라인 V4 서명 URL 발급에 필요한 서비스 계정 키 보유 여부를 반환한다.
func (s *Store) CanPresign() bool {
	return s.googleAccessID != "" && len(s.privateKey) > 0
}

// PresignGet은 V4 서명 다운로드 URL을 발급한다(Presigner 구현).
func (s *Store) PresignGet(_ context.Context, key string, ttl time.Duration) (string, error) {
	return s.presign(key, http.MethodGet, ttl)
}

// PresignPut은 V4 서명 업로드 URL을 발급한다(Presigner 구현).
func (s *Store) PresignPut(_ context.Context, key string, ttl time.Duration) (string, error) {
	return s.presign(key, http.MethodPut, ttl)
}

func (s *Store) presign(key, method string, ttl time.Duration) (string, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return "", err
	}
	if s.googleAccessID == "" || len(s.privateKey) == 0 {
		return "", fmt.Errorf("%w: gcs V4 signed URL requires service account email and private key", ossfs.ErrNotSupported)
	}
	if ttl <= 0 {
		ttl = 30 * time.Minute
	}
	u, err := s.bucket.SignedURL(clean, &storage.SignedURLOptions{
		Scheme:         storage.SigningSchemeV4,
		Method:         method,
		Expires:        time.Now().UTC().Add(ttl),
		GoogleAccessID: s.googleAccessID,
		PrivateKey:     s.privateKey,
	})
	if err != nil {
		return "", fmt.Errorf("gcs: failed to generate V4 signed URL: %w", err)
	}
	return u, nil
}

// DeleteBatch는 제한된 동시성으로 여러 객체를 병렬 삭제한다(BatchDeleter 구현).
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

func attrsToInfo(attrs *storage.ObjectAttrs) ossfs.ObjectInfo {
	if attrs == nil {
		return ossfs.ObjectInfo{}
	}
	meta, internalSHA := fromGCSMetadata(attrs.Metadata)
	var cs ossfs.Checksums
	if len(attrs.MD5) > 0 {
		cs.MD5 = hex.EncodeToString(attrs.MD5)
	}
	if attrs.CRC32C != 0 {
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], attrs.CRC32C)
		cs.CRC32C = hex.EncodeToString(b[:])
	}
	if internalSHA != "" {
		cs.SHA256 = strings.ToLower(strings.TrimSpace(internalSHA))
	}
	versionID := ""
	if attrs.Generation > 0 {
		versionID = strconv.FormatInt(attrs.Generation, 10)
	}
	encryption := ""
	if attrs.KMSKeyName != "" {
		encryption = "KMS:" + attrs.KMSKeyName
	} else if attrs.CustomerKeySHA256 != "" {
		encryption = "CSEK:" + attrs.CustomerKeySHA256
	}
	info := ossfs.ObjectInfo{
		Key:          attrs.Name,
		Size:         attrs.Size,
		ModTime:      attrs.Updated,
		ETag:         ossfs.CleanETag(attrs.Etag),
		Metadata:     meta,
		StorageClass: attrs.StorageClass,
		VersionID:    versionID,
		Encryption:   encryption,
		Checksums:    cs,
	}
	info.ApplySystemMetadata(ossfs.SystemMetadata{
		ContentType:        attrs.ContentType,
		CacheControl:       attrs.CacheControl,
		ContentDisposition: attrs.ContentDisposition,
		ContentEncoding:    attrs.ContentEncoding,
		ContentLanguage:    attrs.ContentLanguage,
	})
	return info
}

func applyGCSWriterSystemHeaders(w *storage.Writer, sys ossfs.SystemMetadata) {
	if sys.ContentType != "" {
		w.ContentType = sys.ContentType
	}
	if sys.CacheControl != "" {
		w.CacheControl = sys.CacheControl
	}
	if sys.ContentDisposition != "" {
		w.ContentDisposition = sys.ContentDisposition
	}
	if sys.ContentEncoding != "" {
		w.ContentEncoding = sys.ContentEncoding
	}
	if sys.ContentLanguage != "" {
		w.ContentLanguage = sys.ContentLanguage
	}
}

func applyGCSCopierSystemHeaders(c *storage.Copier, sys ossfs.SystemMetadata) {
	if sys.ContentType != "" {
		c.ContentType = sys.ContentType
	}
	if sys.CacheControl != "" {
		c.CacheControl = sys.CacheControl
	}
	if sys.ContentDisposition != "" {
		c.ContentDisposition = sys.ContentDisposition
	}
	if sys.ContentEncoding != "" {
		c.ContentEncoding = sys.ContentEncoding
	}
	if sys.ContentLanguage != "" {
		c.ContentLanguage = sys.ContentLanguage
	}
}

func applyGCSComposerSystemHeaders(c *storage.Composer, sys ossfs.SystemMetadata) {
	if sys.ContentType != "" {
		c.ContentType = sys.ContentType
	}
	if sys.CacheControl != "" {
		c.CacheControl = sys.CacheControl
	}
	if sys.ContentDisposition != "" {
		c.ContentDisposition = sys.ContentDisposition
	}
	if sys.ContentEncoding != "" {
		c.ContentEncoding = sys.ContentEncoding
	}
	if sys.ContentLanguage != "" {
		c.ContentLanguage = sys.ContentLanguage
	}
}

// toGCSMetadata는 GCS가 네이티브 UTF-8을 지원하므로 값은 원문 유지하고 내부 예약 키만 분리·기록한다.
func toGCSMetadata(src map[string]string, sha256Hex string) map[string]string {
	filtered := ossfs.FilterUserMetadata(src)
	if len(filtered) == 0 && sha256Hex == "" {
		return nil
	}
	dst := make(map[string]string, len(filtered)+1)
	for k, v := range filtered {
		dst[k] = v
	}
	if sha256Hex != "" {
		dst[ossfs.MetaKeySHA256] = strings.ToLower(strings.TrimSpace(sha256Hex))
	}
	return dst
}

func fromGCSMetadata(raw map[string]string) (map[string]string, string) {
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
		sha = strings.ToLower(strings.TrimSpace(internal[ossfs.MetaKeySHA256]))
	}
	return user, sha
}

func alignChunkSize(requested int64) int {
	if requested <= 0 {
		return int(ossfs.DefaultPartSize)
	}
	rem := requested % uploadChunkAlign
	if rem != 0 {
		requested += uploadChunkAlign - rem
	}
	return int(requested)
}

func mapGCSError(err error, key string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, storage.ErrObjectNotExist) || errors.Is(err, storage.ErrBucketNotExist) {
		return fmt.Errorf("%w: %s", ossfs.ErrNotFound, key)
	}
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) {
		if apiErr.Code == http.StatusNotFound {
			return fmt.Errorf("%w: %s", ossfs.ErrNotFound, key)
		}
		return fmt.Errorf("gcs: %s (status %d)", key, apiErr.Code)
	}
	return err
}

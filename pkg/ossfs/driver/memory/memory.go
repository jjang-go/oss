// Package memory는 테스트와 로컬 시뮬레이션을 위한 스레드 안전한 인메모리 ossfs 드라이버다.
package memory

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jjang-go/oss/pkg/ossfs"
)

func init() {
	ossfs.Register("memory", func(_ context.Context, cfg ossfs.DriverConfig) (ossfs.Store, error) {
		return New(cfg.PartSize), nil
	})
}

type storedObject struct {
	data               []byte
	modTime            time.Time
	etag               string
	system             ossfs.SystemMetadata
	checksums          ossfs.Checksums
	metadata           map[string]string
	versionID          string
	encryption         string
	multipartPartCount int
}

type pendingMultipartPart struct {
	data []byte
	etag string
}

type pendingMultipart struct {
	key       string
	opts      ossfs.MultipartInitOptions
	initiated time.Time
	parts     map[int]pendingMultipartPart
}

// Store는 메모리 안에서 ossfs.Store, ServerSideCopier, BatchDeleter, MultipartUploader를 구현한다.
type Store struct {
	mu           sync.RWMutex
	objects      map[string]*storedObject
	uploads      map[string]*pendingMultipart
	nextUploadID uint64
	partSize     int64
}

// New는 새 인메모리 Store를 생성한다. partSize가 0 이하이면 ossfs.DefaultPartSize를 사용한다.
func New(partSize int64) *Store {
	if partSize <= 0 {
		partSize = ossfs.DefaultPartSize
	}
	return &Store{
		objects:  make(map[string]*storedObject),
		uploads:  make(map[string]*pendingMultipart),
		partSize: partSize,
	}
}

// ActiveMultipartCount는 현재 완료·중단되지 않고 남아 있는 멀티파트 세션 수를 반환한다.
func (s *Store) ActiveMultipartCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.uploads)
}

// SetRawObject는 테스트에서 임의의 ETag/메타데이터(예: SSE-KMS 시뮬레이션)를 가진 객체를 직접 심을 때 사용한다.
func (s *Store) SetRawObject(key string, data []byte, info ossfs.ObjectInfo) error {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return err
	}
	cp := make([]byte, len(data))
	copy(cp, data)

	userMeta, internalMeta := ossfs.SplitMetadata(info.Metadata)
	cs := info.Checksums
	if cs.SHA256 == "" {
		if v := internalMeta[ossfs.MetaKeySHA256]; v != "" {
			cs.SHA256 = strings.ToLower(strings.TrimSpace(v))
		}
	}
	modTime := info.ModTime
	if modTime.IsZero() {
		modTime = time.Now().UTC()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[clean] = &storedObject{
		data:               cp,
		modTime:            modTime,
		etag:               ossfs.CleanETag(info.ETag),
		system:             info.SystemMetadata(),
		checksums:          cs,
		metadata:           userMeta,
		versionID:          info.VersionID,
		encryption:         info.Encryption,
		multipartPartCount: info.MultipartPartCount,
	}
	return nil
}

// CorruptData는 테스트에서 저장된 바이트만 변조해 다운로드 체크섬 검증 실패를 재현한다.
func (s *Store) CorruptData(key string, data []byte) error {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	obj, ok := s.objects[clean]
	if !ok {
		return ossfs.ErrNotFound
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	obj.data = cp
	return nil
}

func (s *Store) toInfo(key string, obj *storedObject) ossfs.ObjectInfo {
	info := ossfs.ObjectInfo{
		Key:                key,
		Size:               int64(len(obj.data)),
		ModTime:            obj.modTime,
		ETag:               obj.etag,
		Checksums:          obj.checksums,
		Metadata:           copyMap(obj.metadata),
		StorageClass:       "STANDARD",
		VersionID:          obj.versionID,
		Encryption:         obj.encryption,
		MultipartPartCount: obj.multipartPartCount,
	}
	info.ApplySystemMetadata(obj.system)
	return info
}

// Stat은 객체 메타데이터를 반환한다.
func (s *Store) Stat(_ context.Context, key string) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	obj, ok := s.objects[clean]
	if !ok {
		return ossfs.ObjectInfo{}, fmt.Errorf("%w: %s", ossfs.ErrNotFound, clean)
	}
	return s.toInfo(clean, obj), nil
}

// List는 접두어·구분자·페이지네이션 조건으로 객체와 가상 디렉터리를 조회한다.
func (s *Store) List(_ context.Context, opts ossfs.ListOptions) (ossfs.ListPage, error) {
	prefix, err := ossfs.CleanPrefix(opts.Prefix)
	if err != nil {
		return ossfs.ListPage{}, err
	}
	delimiter := opts.Delimiter
	if !opts.Recursive && delimiter == "" {
		delimiter = "/"
	}
	if opts.Recursive {
		delimiter = ""
	}

	s.mu.RLock()
	keys := make([]string, 0, len(s.objects))
	for k := range s.objects {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	type entry struct {
		isPrefix bool
		prefix   string
		info     ossfs.ObjectInfo
	}
	entries := make([]entry, 0)
	seenPrefix := make(map[string]struct{})

	for _, k := range keys {
		if delimiter != "" {
			rest := strings.TrimPrefix(k, prefix)
			if idx := strings.Index(rest, delimiter); idx >= 0 {
				cp := prefix + rest[:idx+len(delimiter)]
				if _, ok := seenPrefix[cp]; !ok {
					seenPrefix[cp] = struct{}{}
					entries = append(entries, entry{isPrefix: true, prefix: cp})
				}
				continue
			}
		}
		entries = append(entries, entry{info: s.toInfo(k, s.objects[k])})
	}
	s.mu.RUnlock()

	start := 0
	if opts.Cursor != "" {
		idx, convErr := strconv.Atoi(opts.Cursor)
		if convErr == nil && idx >= 0 {
			start = idx
		}
	}
	if start > len(entries) {
		start = len(entries)
	}

	end := len(entries)
	isTruncated := false
	nextCursor := ""
	if opts.MaxKeys > 0 && start+opts.MaxKeys < len(entries) {
		end = start + opts.MaxKeys
		isTruncated = true
		nextCursor = strconv.Itoa(end)
	}

	page := ossfs.ListPage{
		Objects:     make([]ossfs.ObjectInfo, 0),
		Prefixes:    make([]string, 0),
		NextCursor:  nextCursor,
		IsTruncated: isTruncated,
	}
	for _, e := range entries[start:end] {
		if e.isPrefix {
			page.Prefixes = append(page.Prefixes, e.prefix)
		} else {
			page.Objects = append(page.Objects, e.info)
		}
	}
	return page, nil
}

// Get은 객체 본문을 스트림으로 반환한다. 범위 조회와 IfNoneMatch를 지원한다.
func (s *Store) Get(_ context.Context, key string, opts ossfs.GetOptions) (io.ReadCloser, ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return nil, ossfs.ObjectInfo{}, err
	}
	s.mu.RLock()
	obj, ok := s.objects[clean]
	if !ok {
		s.mu.RUnlock()
		return nil, ossfs.ObjectInfo{}, fmt.Errorf("%w: %s", ossfs.ErrNotFound, clean)
	}
	info := s.toInfo(clean, obj)
	data := make([]byte, len(obj.data))
	copy(data, obj.data)
	s.mu.RUnlock()

	if opts.IfNoneMatch != "" && ossfs.CleanETag(opts.IfNoneMatch) == info.ETag {
		return io.NopCloser(bytes.NewReader(nil)), info, nil
	}

	if opts.RangeStart > 0 || opts.RangeEnd >= 0 {
		start := int(opts.RangeStart)
		if start < 0 {
			start = 0
		}
		if start > len(data) {
			start = len(data)
		}
		end := len(data)
		if opts.RangeEnd >= 0 && int(opts.RangeEnd)+1 < end {
			end = int(opts.RangeEnd) + 1
		}
		if end < start {
			end = start
		}
		data = data[start:end]
		info.Size = int64(len(data))
	}

	return io.NopCloser(bytes.NewReader(data)), info, nil
}

// Put은 객체를 메모리에 저장한다. ContentMD5나 ChecksumSHA256이 전달되면 무결성을 검증한다.
func (s *Store) Put(_ context.Context, key string, r io.Reader, opts ossfs.PutOptions) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}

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

	partSize := opts.PartSize
	if partSize <= 0 {
		partSize = s.partSize
	}
	etag, partCount, err := ossfs.ComputeMultipartETag(bytes.NewReader(data), partSize)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}

	userMeta := ossfs.FilterUserMetadata(opts.Metadata)
	sys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)

	obj := &storedObject{
		data:    data,
		modTime: time.Now().UTC(),
		etag:    etag,
		system:  sys,
		checksums: ossfs.Checksums{
			MD5:    md5Hex,
			SHA256: shaHex,
		},
		metadata:           userMeta,
		multipartPartCount: partCount,
	}

	s.mu.Lock()
	s.objects[clean] = obj
	s.mu.Unlock()

	return s.toInfo(clean, obj), nil
}

// Delete는 지정한 키를 삭제한다.
func (s *Store) Delete(_ context.Context, key string) error {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.objects, clean)
	s.mu.Unlock()
	return nil
}

// Copy는 Store 내부에서 객체를 복사한다(ServerSideCopier 구현).
func (s *Store) Copy(_ context.Context, srcKey, dstKey string, opts ossfs.CopyOptions) (ossfs.ObjectInfo, error) {
	srcClean, err := ossfs.CleanKey(srcKey)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	dstClean, err := ossfs.CleanKey(dstKey)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	src, ok := s.objects[srcClean]
	if !ok {
		return ossfs.ObjectInfo{}, fmt.Errorf("%w: %s", ossfs.ErrNotFound, srcClean)
	}

	dataCopy := make([]byte, len(src.data))
	copy(dataCopy, src.data)

	meta := copyMap(src.metadata)
	if opts.ReplaceMetadata {
		meta = ossfs.FilterUserMetadata(opts.Metadata)
	} else if len(opts.Metadata) > 0 {
		meta = ossfs.MergeUserMetadata(meta, opts.Metadata, nil, false)
	}

	sys := src.system.Clone()
	patchSys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
	if opts.ReplaceMetadata {
		sys = patchSys
	} else if !patchSys.IsZero() {
		sys = ossfs.MergeSystemMetadata(sys, patchSys, false)
	}

	dst := &storedObject{
		data:               dataCopy,
		modTime:            time.Now().UTC(),
		etag:               src.etag,
		system:             sys,
		checksums:          src.checksums,
		metadata:           meta,
		versionID:          src.versionID,
		encryption:         src.encryption,
		multipartPartCount: src.multipartPartCount,
	}
	s.objects[dstClean] = dst
	return s.toInfo(dstClean, dst), nil
}

// UpdateMetadata는 본문과 체크섬을 보존한 채 시스템·사용자 메타데이터를 갱신한다(MetadataUpdater 구현).
func (s *Store) UpdateMetadata(_ context.Context, key string, opts ossfs.MetadataUpdateOptions) (ossfs.ObjectInfo, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.ObjectInfo{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	obj, ok := s.objects[clean]
	if !ok {
		return ossfs.ObjectInfo{}, fmt.Errorf("%w: %s", ossfs.ErrNotFound, clean)
	}
	obj.system = ossfs.MergeSystemMetadata(obj.system, opts.System, opts.ReplaceSystem)
	obj.metadata = ossfs.MergeUserMetadata(obj.metadata, opts.Metadata, opts.DeleteKeys, opts.ReplaceMetadata)
	obj.modTime = time.Now().UTC()
	return s.toInfo(clean, obj), nil
}

// DeleteBatch는 여러 객체를 한 번에 삭제한다(BatchDeleter 구현).
func (s *Store) DeleteBatch(_ context.Context, keys []string) ([]ossfs.DeleteError, error) {
	var errs []ossfs.DeleteError
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range keys {
		clean, err := ossfs.CleanKey(k)
		if err != nil {
			errs = append(errs, ossfs.DeleteError{Key: k, Err: err})
			continue
		}
		delete(s.objects, clean)
	}
	return errs, nil
}

// CreateMultipart는 새 인메모리 멀티파트 업로드 세션을 생성한다.
func (s *Store) CreateMultipart(_ context.Context, key string, opts ossfs.MultipartInitOptions) (string, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextUploadID++
	id := fmt.Sprintf("mem-mp-%d", s.nextUploadID)
	s.uploads[id] = &pendingMultipart{
		key: clean,
		opts: ossfs.MultipartInitOptions{
			ContentType:    opts.ContentType,
			System:         opts.System.Clone(),
			ChecksumSHA256: opts.ChecksumSHA256,
			Metadata:       ossfs.FilterUserMetadata(opts.Metadata),
		},
		initiated: time.Now().UTC(),
		parts:     make(map[int]pendingMultipartPart),
	}
	return id, nil
}

// UploadPart는 개별 파트의 길이·MD5를 검증해 세션에 저장한다.
func (s *Store) UploadPart(_ context.Context, key, uploadID string, partNumber int, r io.Reader, size int64, contentMD5Hex string) (ossfs.CompletedPart, error) {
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
	md5Hex := hex.EncodeToString(sum[:])
	if contentMD5Hex != "" && !strings.EqualFold(strings.TrimSpace(contentMD5Hex), md5Hex) {
		return ossfs.CompletedPart{}, fmt.Errorf("%w: part md5 expected=%s actual=%s", ossfs.ErrChecksumMismatch, contentMD5Hex, md5Hex)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.uploads[uploadID]
	if !ok || sess.key != clean {
		return ossfs.CompletedPart{}, fmt.Errorf("%w: multipart upload %s", ossfs.ErrNotFound, uploadID)
	}
	sess.parts[partNumber] = pendingMultipartPart{data: data, etag: md5Hex}
	return ossfs.CompletedPart{PartNumber: partNumber, ETag: md5Hex}, nil
}

// CompleteMultipart는 파트 번호 오름차순으로 데이터를 병합하고 무결성을 검증해 객체를 확정한다.
func (s *Store) CompleteMultipart(_ context.Context, key, uploadID string, parts []ossfs.CompletedPart, opts ossfs.MultipartInitOptions) (ossfs.ObjectInfo, error) {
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
	defer s.mu.Unlock()
	sess, ok := s.uploads[uploadID]
	if !ok || sess.key != clean {
		return ossfs.ObjectInfo{}, fmt.Errorf("%w: multipart upload %s", ossfs.ErrNotFound, uploadID)
	}

	var (
		merged      bytes.Buffer
		combinedMD5 = md5.New()
	)
	for _, p := range sorted {
		stored, exists := sess.parts[p.PartNumber]
		if !exists {
			return ossfs.ObjectInfo{}, fmt.Errorf("%w: missing part %d", ossfs.ErrNotFound, p.PartNumber)
		}
		if p.ETag != "" && ossfs.CleanETag(p.ETag) != stored.etag {
			return ossfs.ObjectInfo{}, fmt.Errorf("%w: part %d etag mismatch", ossfs.ErrChecksumMismatch, p.PartNumber)
		}
		merged.Write(stored.data)
		rawETag, _ := hex.DecodeString(stored.etag)
		combinedMD5.Write(rawETag)
	}

	data := merged.Bytes()
	md5Sum := md5.Sum(data)
	md5Hex := hex.EncodeToString(md5Sum[:])
	shaSum := sha256.Sum256(data)
	shaHex := hex.EncodeToString(shaSum[:])

	expectedSHA := opts.ChecksumSHA256
	if expectedSHA == "" {
		expectedSHA = sess.opts.ChecksumSHA256
	}
	if expectedSHA != "" && !strings.EqualFold(strings.TrimSpace(expectedSHA), shaHex) {
		return ossfs.ObjectInfo{}, fmt.Errorf("%w: sha256 expected=%s actual=%s", ossfs.ErrChecksumMismatch, expectedSHA, shaHex)
	}

	var etag string
	if len(sorted) == 1 {
		etag = md5Hex
	} else {
		etag = fmt.Sprintf("%s-%d", hex.EncodeToString(combinedMD5.Sum(nil)), len(sorted))
	}

	meta := ossfs.MergeUserMetadata(sess.opts.Metadata, opts.Metadata, nil, false)
	sessSys := ossfs.ResolveSystemMetadata(sess.opts.ContentType, sess.opts.System)
	optSys := ossfs.ResolveSystemMetadata(opts.ContentType, opts.System)
	sys := ossfs.MergeSystemMetadata(sessSys, optSys, false)

	obj := &storedObject{
		data:    data,
		modTime: time.Now().UTC(),
		etag:    etag,
		system:  sys,
		checksums: ossfs.Checksums{
			MD5:    md5Hex,
			SHA256: shaHex,
		},
		metadata:           meta,
		multipartPartCount: len(sorted),
	}
	s.objects[clean] = obj
	delete(s.uploads, uploadID)
	return s.toInfo(clean, obj), nil
}

// AbortMultipart는 진행 중인 멀티파트 업로드 세션을 폐기한다.
func (s *Store) AbortMultipart(_ context.Context, key, uploadID string) error {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess, ok := s.uploads[uploadID]; ok && sess.key == clean {
		delete(s.uploads, uploadID)
	}
	return nil
}

// ListParts는 지정 세션에 업로드된 파트 목록을 번호 오름차순으로 반환한다(MultipartLister 구현).
func (s *Store) ListParts(_ context.Context, key, uploadID string) ([]ossfs.UploadedPart, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	sess, ok := s.uploads[uploadID]
	if !ok || sess.key != clean {
		return nil, fmt.Errorf("%w: multipart upload %s", ossfs.ErrNotFound, uploadID)
	}
	parts := make([]ossfs.UploadedPart, 0, len(sess.parts))
	for num, p := range sess.parts {
		parts = append(parts, ossfs.UploadedPart{
			PartNumber: num,
			Size:       int64(len(p.data)),
			ETag:       p.etag,
		})
	}
	sort.Slice(parts, func(i, j int) bool { return parts[i].PartNumber < parts[j].PartNumber })
	return parts, nil
}

// ListMultipartUploads는 prefix에 일치하는 미완료 멀티파트 세션 목록을 반환한다(MultipartLister 구현).
func (s *Store) ListMultipartUploads(_ context.Context, prefix string) ([]ossfs.MultipartUploadInfo, error) {
	cleanPrefix, err := ossfs.CleanPrefix(prefix)
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]ossfs.MultipartUploadInfo, 0)
	for id, sess := range s.uploads {
		if cleanPrefix != "" && !strings.HasPrefix(sess.key, cleanPrefix) {
			continue
		}
		out = append(out, ossfs.MultipartUploadInfo{
			Key:       sess.key,
			UploadID:  id,
			Initiated: sess.initiated,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Key != out[j].Key {
			return out[i].Key < out[j].Key
		}
		return out[i].UploadID < out[j].UploadID
	})
	return out, nil
}

// Close는 인메모리 저장소에서는 정리할 외부 리소스가 없어 nil을 반환한다.
func (s *Store) Close() error { return nil }

// PutDelta는 기존 객체와 청크 해시를 비교해 변경되지 않은 구간을 BytesReused로 집계한다(DeltaUploader 구현).
func (s *Store) PutDelta(ctx context.Context, key string, r io.ReadSeeker, size int64, opts ossfs.DeltaUploadOptions) (ossfs.DeltaUploadResult, error) {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return ossfs.DeltaUploadResult{}, err
	}
	partSize := opts.PartSize
	if partSize <= 0 {
		partSize = s.partSize
	}
	var (
		fullSHA   string
		newChunks []ossfs.ChunkHash
	)
	if opts.Chunking == ossfs.ChunkingCDC {
		fullSHA, _, newChunks, err = ossfs.ComputeCDCChunks(r, size, opts.CDC.Normalize(0))
	} else {
		fullSHA, _, newChunks, err = ossfs.ComputeReadSeekerChunks(r, size, partSize)
	}
	if err != nil {
		return ossfs.DeltaUploadResult{}, err
	}

	s.mu.RLock()
	existing, ok := s.objects[clean]
	var existingData []byte
	if ok {
		existingData = make([]byte, len(existing.data))
		copy(existingData, existing.data)
	}
	s.mu.RUnlock()

	var (
		reused      int64
		transferred int64
	)
	if len(existingData) > 0 {
		var (
			oldChunks []ossfs.ChunkHash
			cErr      error
		)
		if opts.Chunking == ossfs.ChunkingCDC {
			_, _, oldChunks, cErr = ossfs.ComputeCDCChunks(bytes.NewReader(existingData), int64(len(existingData)), opts.CDC.Normalize(0))
		} else {
			_, _, oldChunks, cErr = ossfs.ComputeReadSeekerChunks(bytes.NewReader(existingData), int64(len(existingData)), partSize)
		}
		if cErr == nil {
			type chunkKey struct {
				size int64
				sha  string
			}
			oldSet := make(map[chunkKey]struct{}, len(oldChunks))
			for _, oc := range oldChunks {
				oldSet[chunkKey{oc.Size, oc.SHA256}] = struct{}{}
			}
			for _, nc := range newChunks {
				if _, exists := oldSet[chunkKey{nc.Size, nc.SHA256}]; exists {
					reused += nc.Size
				} else {
					transferred += nc.Size
				}
			}
		} else {
			transferred = size
		}
	} else {
		transferred = size
	}

	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return ossfs.DeltaUploadResult{}, err
	}
	obj, err := s.Put(ctx, clean, r, ossfs.PutOptions{
		ContentType:    opts.ContentType,
		System:         opts.System,
		ContentLength:  size,
		ChecksumSHA256: fullSHA,
		Metadata:       opts.Metadata,
		PartSize:       partSize,
	})
	if err != nil {
		return ossfs.DeltaUploadResult{}, err
	}
	return ossfs.DeltaUploadResult{
		Object:           obj,
		BytesTransferred: transferred,
		BytesReused:      reused,
		UsedDelta:        reused > 0,
	}, nil
}

func copyMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

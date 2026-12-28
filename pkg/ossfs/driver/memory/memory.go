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
	contentType        string
	checksums          ossfs.Checksums
	metadata           map[string]string
	multipartPartCount int
}

// Store는 메모리 안에서 ossfs.Store, ServerSideCopier, BatchDeleter를 구현한다.
type Store struct {
	mu       sync.RWMutex
	objects  map[string]*storedObject
	partSize int64
}

// New는 새 인메모리 Store를 생성한다. partSize가 0 이하이면 ossfs.DefaultPartSize를 사용한다.
func New(partSize int64) *Store {
	if partSize <= 0 {
		partSize = ossfs.DefaultPartSize
	}
	return &Store{
		objects:  make(map[string]*storedObject),
		partSize: partSize,
	}
}

// SetRawObject는 테스트에서 임의의 ETag/메타데이터(예: SSE-KMS 시뮬레이션)를 가진 객체를 직접 심을 때 사용한다.
func (s *Store) SetRawObject(key string, data []byte, info ossfs.ObjectInfo) error {
	clean, err := ossfs.CleanKey(key)
	if err != nil {
		return err
	}
	cp := make([]byte, len(data))
	copy(cp, data)

	meta := copyMap(info.Metadata)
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
		contentType:        info.ContentType,
		checksums:          info.Checksums,
		metadata:           meta,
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
	return ossfs.ObjectInfo{
		Key:                key,
		Size:               int64(len(obj.data)),
		ModTime:            obj.modTime,
		ETag:               obj.etag,
		ContentType:        obj.contentType,
		Checksums:          obj.checksums,
		Metadata:           copyMap(obj.metadata),
		StorageClass:       "STANDARD",
		MultipartPartCount: obj.multipartPartCount,
	}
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

	meta := copyMap(opts.Metadata)
	if opts.ChecksumSHA256 != "" {
		if meta == nil {
			meta = make(map[string]string)
		}
		meta[ossfs.MetaKeySHA256] = strings.ToLower(strings.TrimSpace(opts.ChecksumSHA256))
	}

	obj := &storedObject{
		data:        data,
		modTime:     time.Now().UTC(),
		etag:        etag,
		contentType: opts.ContentType,
		checksums: ossfs.Checksums{
			MD5:    md5Hex,
			SHA256: shaHex,
		},
		metadata:           meta,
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
		meta = copyMap(opts.Metadata)
	} else if len(opts.Metadata) > 0 {
		if meta == nil {
			meta = make(map[string]string)
		}
		for k, v := range opts.Metadata {
			meta[k] = v
		}
	}

	ct := src.contentType
	if opts.ContentType != "" {
		ct = opts.ContentType
	}

	dst := &storedObject{
		data:               dataCopy,
		modTime:            time.Now().UTC(),
		etag:               src.etag,
		contentType:        ct,
		checksums:          src.checksums,
		metadata:           meta,
		multipartPartCount: src.multipartPartCount,
	}
	s.objects[dstClean] = dst
	return s.toInfo(dstClean, dst), nil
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

// Close는 인메모리 저장소에서는 정리할 외부 리소스가 없어 nil을 반환한다.
func (s *Store) Close() error { return nil }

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

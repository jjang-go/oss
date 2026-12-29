// Package mount는 Object Storage(pkg/ossfs)를 로컬 파일시스템처럼 탐색·읽기·쓰기하기 위한
// VFS 계층(TTL 메타 캐시, 로컬 읽기 캐시, 쓰기 스테이징 버퍼, ETag 충돌 감지)과
// 크로스플랫폼(macOS·Linux·Windows) WebDAV 브리지를 제공한다.
package mount

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/jjang-go/oss/pkg/ossfs"
)

// 마운트 계층 센티넬 오류다.
var (
	// ErrReadOnly는 read-only 캐시 모드에서 쓰기·삭제·이름 변경을 시도할 때 반환한다.
	ErrReadOnly = errors.New("mount: filesystem is read-only")
	// ErrConflict는 쓰기 시작 시점과 플러시 시점 사이에 원격 ETag가 변경된 경우 반환한다.
	ErrConflict = errors.New("mount: remote object modified concurrently")
)

const (
	defaultAttrTTL       = 30 * time.Second
	defaultMaxCacheBytes = 512 * 1024 * 1024 // 512 MiB
)

// Options는 VFS 캐시, 쓰기 버퍼, 충돌 감지 옵션이다.
type Options struct {
	Prefix string
	// CacheDir이 비어 있으면 임시 디렉터리를 자동 생성하고 Close 시 정리한다.
	CacheDir string
	// CacheMode는 "writes"(기본), "read-only", "full" 중 하나다.
	CacheMode           string
	AttrTTL             time.Duration
	MaxCacheBytes       int64
	OverwriteOnConflict bool
	Logger              *zap.Logger
}

// Stats는 VFS 캐시 및 미반영 더티 파일 통계다.
type Stats struct {
	CacheHits   int64 `json:"cacheHits"`
	CacheMisses int64 `json:"cacheMisses"`
	DirtyCount  int   `json:"dirtyCount"`
	CachedBytes int64 `json:"cachedBytes"`
}

// FlushError는 언마운트 FlushAll 중 실패한 단일 파일 오류다.
type FlushError struct {
	Key string
	Err error
}

// EntryInfo는 VFS 파일 또는 디렉터리 메타데이터다.
type EntryInfo struct {
	Name    string
	Key     string
	Size    int64
	ModTime time.Time
	ETag    string
	IsDir   bool
}

type cachedAttr struct {
	info      EntryInfo
	expiresAt time.Time
}

type cacheEntry struct {
	path    string
	size    int64
	modTime time.Time
}

// VFS는 ossfs.Store 위에 로컬 캐시, 쓰기 버퍼, ETag 충돌 감지를 얹은 가상 파일시스템이다.
type VFS struct {
	store    ossfs.Store
	opts     Options
	prefix   string
	cacheDir string
	tempDir  bool

	mu          sync.Mutex
	statCache   map[string]cachedAttr
	virtualDirs map[string]struct{}
	dirty       map[string]*StagedWriter
	readCache   map[string]cacheEntry
	cacheHits   int64
	cacheMisses int64
	cachedBytes int64
}

// NewVFS는 지정한 Store로 VFS 인스턴스를 생성한다.
func NewVFS(store ossfs.Store, opts Options) (*VFS, error) {
	if store == nil {
		return nil, errors.New("mount: store cannot be nil")
	}
	if opts.CacheMode == "" {
		opts.CacheMode = "writes"
	}
	switch opts.CacheMode {
	case "writes", "read-only", "full":
	default:
		return nil, fmt.Errorf("mount: unsupported cache mode %q (valid: writes, read-only, full)", opts.CacheMode)
	}
	if opts.AttrTTL <= 0 {
		opts.AttrTTL = defaultAttrTTL
	}
	if opts.MaxCacheBytes <= 0 {
		opts.MaxCacheBytes = defaultMaxCacheBytes
	}
	if opts.Logger == nil {
		opts.Logger = zap.NewNop()
	}

	prefix, err := ossfs.CleanPrefix(opts.Prefix)
	if err != nil {
		return nil, err
	}
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}

	cacheDir := opts.CacheDir
	tempDir := false
	if cacheDir == "" {
		dir, err := os.MkdirTemp("", "oss-mount-cache-*")
		if err != nil {
			return nil, fmt.Errorf("mount: failed to create temp cache dir: %w", err)
		}
		cacheDir = dir
		tempDir = true
	} else {
		if err := os.MkdirAll(cacheDir, 0o700); err != nil {
			return nil, fmt.Errorf("mount: failed to create cache dir: %w", err)
		}
	}

	return &VFS{
		store:       store,
		opts:        opts,
		prefix:      prefix,
		cacheDir:    cacheDir,
		tempDir:     tempDir,
		statCache:   make(map[string]cachedAttr),
		virtualDirs: make(map[string]struct{}),
		dirty:       make(map[string]*StagedWriter),
		readCache:   make(map[string]cacheEntry),
	}, nil
}

// IsReadOnly는 현재 마운트가 읽기 전용인지 반환한다.
func (v *VFS) IsReadOnly() bool {
	return v.opts.CacheMode == "read-only"
}

// Stats는 현재 캐시 히트/미스, 더티 파일 수, 캐시 사용 용량을 반환한다.
func (v *VFS) Stats() Stats {
	v.mu.Lock()
	defer v.mu.Unlock()
	return Stats{
		CacheHits:   v.cacheHits,
		CacheMisses: v.cacheMisses,
		DirtyCount:  len(v.dirty),
		CachedBytes: v.cachedBytes,
	}
}

func (v *VFS) fullKey(relPath string) (string, error) {
	cleaned := strings.Trim(strings.ReplaceAll(relPath, "\\", "/"), "/")
	if cleaned == "" || cleaned == "." {
		return "", nil
	}
	norm, err := ossfs.CleanKey(cleaned)
	if err != nil {
		return "", err
	}
	return v.prefix + norm, nil
}

func (v *VFS) relKey(full string) string {
	return strings.TrimPrefix(full, v.prefix)
}

func (v *VFS) invalidateAttr(fullKey string) {
	v.mu.Lock()
	delete(v.statCache, fullKey)
	delete(v.statCache, fullKey+"/")
	v.mu.Unlock()
}

// Stat은 지정 경로의 파일 또는 가상 디렉터리 정보를 반환한다.
func (v *VFS) Stat(ctx context.Context, relPath string) (EntryInfo, error) {
	key, err := v.fullKey(relPath)
	if err != nil {
		return EntryInfo{}, err
	}
	if key == "" {
		return EntryInfo{Name: "/", Key: "", IsDir: true, ModTime: time.Now().UTC()}, nil
	}

	now := time.Now()
	v.mu.Lock()
	if _, ok := v.virtualDirs[key]; ok {
		v.mu.Unlock()
		return EntryInfo{Name: path.Base(key), Key: key, IsDir: true, ModTime: now.UTC()}, nil
	}
	if cached, ok := v.statCache[key]; ok && now.Before(cached.expiresAt) {
		v.mu.Unlock()
		return cached.info, nil
	}
	v.mu.Unlock()

	obj, err := v.store.Stat(ctx, key)
	if err == nil {
		info := EntryInfo{
			Name:    path.Base(key),
			Key:     key,
			Size:    obj.Size,
			ModTime: obj.ModTime,
			ETag:    ossfs.CleanETag(obj.ETag),
			IsDir:   obj.IsDir,
		}
		v.mu.Lock()
		v.statCache[key] = cachedAttr{info: info, expiresAt: now.Add(v.opts.AttrTTL)}
		v.mu.Unlock()
		return info, nil
	}
	if !errors.Is(err, ossfs.ErrNotFound) {
		return EntryInfo{}, err
	}

	// 객체가 없으면 하위 프리픽스가 존재하는지 확인해 가상 디렉터리로 처리한다.
	page, listErr := v.store.List(ctx, ossfs.ListOptions{
		Prefix:  key + "/",
		MaxKeys: 1,
	})
	if listErr != nil {
		return EntryInfo{}, listErr
	}
	if len(page.Objects) > 0 || len(page.Prefixes) > 0 {
		info := EntryInfo{Name: path.Base(key), Key: key, IsDir: true, ModTime: now.UTC()}
		v.mu.Lock()
		v.statCache[key] = cachedAttr{info: info, expiresAt: now.Add(v.opts.AttrTTL)}
		v.mu.Unlock()
		return info, nil
	}
	return EntryInfo{}, fmt.Errorf("%w: %s", ossfs.ErrNotFound, relPath)
}

// ListDir은 가상 디렉터리 바로 아래의 항목 목록을 이름순으로 반환한다.
func (v *VFS) ListDir(ctx context.Context, relPath string) ([]EntryInfo, error) {
	dirKey, err := v.fullKey(relPath)
	if err != nil {
		return nil, err
	}
	dirPrefix := ""
	if dirKey != "" {
		dirPrefix = dirKey + "/"
	}

	seen := make(map[string]EntryInfo)
	cursor := ""
	for {
		page, err := v.store.List(ctx, ossfs.ListOptions{
			Prefix:    dirPrefix,
			Delimiter: "/",
			Cursor:    cursor,
		})
		if err != nil {
			return nil, err
		}
		for _, p := range page.Prefixes {
			rel := strings.TrimSuffix(strings.TrimPrefix(p, dirPrefix), "/")
			if rel == "" || strings.Contains(rel, "/") {
				continue
			}
			seen[rel] = EntryInfo{Name: rel, Key: strings.TrimSuffix(p, "/"), IsDir: true}
		}
		for _, obj := range page.Objects {
			rel := strings.TrimPrefix(obj.Key, dirPrefix)
			if rel == "" || strings.Contains(rel, "/") {
				continue
			}
			seen[rel] = EntryInfo{
				Name:    rel,
				Key:     obj.Key,
				Size:    obj.Size,
				ModTime: obj.ModTime,
				ETag:    ossfs.CleanETag(obj.ETag),
				IsDir:   obj.IsDir,
			}
		}
		if !page.IsTruncated || page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}

	v.mu.Lock()
	for vd := range v.virtualDirs {
		if dirPrefix == "" {
			if !strings.Contains(vd, "/") {
				if _, ok := seen[vd]; !ok {
					seen[vd] = EntryInfo{Name: vd, Key: vd, IsDir: true}
				}
			}
		} else if strings.HasPrefix(vd, dirPrefix) {
			rel := strings.TrimPrefix(vd, dirPrefix)
			if rel != "" && !strings.Contains(rel, "/") {
				if _, ok := seen[rel]; !ok {
					seen[rel] = EntryInfo{Name: rel, Key: vd, IsDir: true}
				}
			}
		}
	}
	v.mu.Unlock()

	out := make([]EntryInfo, 0, len(seen))
	for _, e := range seen {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// Mkdir은 가상 디렉터리를 생성한다.
func (v *VFS) Mkdir(_ context.Context, relPath string) error {
	if v.IsReadOnly() {
		return ErrReadOnly
	}
	key, err := v.fullKey(relPath)
	if err != nil {
		return err
	}
	if key == "" {
		return nil
	}
	v.mu.Lock()
	v.virtualDirs[key] = struct{}{}
	delete(v.statCache, key)
	v.mu.Unlock()
	return nil
}

// Remove는 파일 또는 가상 디렉터리 아래 객체를 삭제한다.
func (v *VFS) Remove(ctx context.Context, relPath string) error {
	if v.IsReadOnly() {
		return ErrReadOnly
	}
	key, err := v.fullKey(relPath)
	if err != nil {
		return err
	}
	if key == "" {
		return errors.New("mount: cannot remove root directory")
	}

	v.mu.Lock()
	_, isVirtual := v.virtualDirs[key]
	delete(v.virtualDirs, key)
	v.mu.Unlock()
	v.invalidateAttr(key)

	// 하위 객체가 있으면 함께 제거한다.
	cursor := ""
	subKeys := make([]string, 0)
	for {
		page, err := v.store.List(ctx, ossfs.ListOptions{
			Prefix:    key + "/",
			Recursive: true,
			Cursor:    cursor,
		})
		if err != nil {
			break
		}
		for _, obj := range page.Objects {
			subKeys = append(subKeys, obj.Key)
		}
		if !page.IsTruncated || page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	for _, sk := range subKeys {
		_ = v.store.Delete(ctx, sk)
		v.invalidateAttr(sk)
	}

	if len(subKeys) > 0 || isVirtual {
		// 가상 디렉터리 자체는 원격 객체가 없을 수 있으므로 무시한다.
		_ = v.store.Delete(ctx, key)
		return nil
	}
	return v.store.Delete(ctx, key)
}

// Rename은 객체를 이동/이름 변경한다. 드라이버가 ServerSideCopier를 지원하면 서버사이드 복사를 우선 사용한다.
func (v *VFS) Rename(ctx context.Context, oldRel, newRel string) error {
	if v.IsReadOnly() {
		return ErrReadOnly
	}
	srcKey, err := v.fullKey(oldRel)
	if err != nil {
		return err
	}
	dstKey, err := v.fullKey(newRel)
	if err != nil {
		return err
	}
	if srcKey == dstKey {
		return nil
	}

	if copier, ok := ossfs.AsServerSideCopier(v.store); ok {
		if _, err := copier.Copy(ctx, srcKey, dstKey, ossfs.CopyOptions{}); err != nil {
			return err
		}
	} else {
		rc, info, err := v.store.Get(ctx, srcKey, ossfs.GetOptions{RangeEnd: -1})
		if err != nil {
			return err
		}
		_, putErr := v.store.Put(ctx, dstKey, rc, ossfs.PutOptions{
			ContentType:   info.ContentType,
			ContentLength: info.Size,
			Metadata:      info.Metadata,
		})
		_ = rc.Close()
		if putErr != nil {
			return putErr
		}
	}

	if err := v.store.Delete(ctx, srcKey); err != nil {
		return err
	}
	v.invalidateAttr(srcKey)
	v.invalidateAttr(dstKey)
	return nil
}

func (v *VFS) cacheID(key, etag string) string {
	h := sha256.Sum256([]byte(key + "\x00" + etag))
	return hex.EncodeToString(h[:])
}

func (v *VFS) ensureCachedRead(ctx context.Context, key string) (string, EntryInfo, error) {
	info, err := v.Stat(ctx, v.relKey(key))
	if err != nil {
		return "", EntryInfo{}, err
	}
	if info.IsDir {
		return "", info, errors.New("mount: is a directory")
	}

	id := v.cacheID(key, info.ETag)
	v.mu.Lock()
	if ce, ok := v.readCache[id]; ok {
		if _, statErr := os.Stat(ce.path); statErr == nil {
			v.cacheHits++
			ce.modTime = time.Now()
			v.readCache[id] = ce
			v.mu.Unlock()
			return ce.path, info, nil
		}
		v.cachedBytes -= ce.size
		delete(v.readCache, id)
	}
	v.cacheMisses++
	v.mu.Unlock()

	rc, getInfo, err := v.store.Get(ctx, key, ossfs.GetOptions{RangeEnd: -1})
	if err != nil {
		return "", EntryInfo{}, err
	}
	defer rc.Close()

	cachePath := filepath.Join(v.cacheDir, "read-"+id)
	tmpFile, err := os.CreateTemp(v.cacheDir, ".oss-read-*")
	if err != nil {
		return "", EntryInfo{}, err
	}
	tmpPath := tmpFile.Name()
	written, copyErr := io.Copy(tmpFile, rc)
	closeErr := tmpFile.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmpPath)
		if copyErr != nil {
			return "", EntryInfo{}, copyErr
		}
		return "", EntryInfo{}, closeErr
	}
	if err := os.Rename(tmpPath, cachePath); err != nil {
		_ = os.Remove(tmpPath)
		return "", EntryInfo{}, err
	}

	if getInfo.ETag != "" {
		info.ETag = ossfs.CleanETag(getInfo.ETag)
	}
	info.Size = written

	v.mu.Lock()
	v.readCache[id] = cacheEntry{path: cachePath, size: written, modTime: time.Now()}
	v.cachedBytes += written
	v.evictCacheLocked()
	v.mu.Unlock()
	return cachePath, info, nil
}

func (v *VFS) evictCacheLocked() {
	if v.cachedBytes <= v.opts.MaxCacheBytes {
		return
	}
	type pair struct {
		id string
		ce cacheEntry
	}
	items := make([]pair, 0, len(v.readCache))
	for id, ce := range v.readCache {
		items = append(items, pair{id: id, ce: ce})
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].ce.modTime.Before(items[j].ce.modTime)
	})
	for _, it := range items {
		if v.cachedBytes <= v.opts.MaxCacheBytes {
			break
		}
		_ = os.Remove(it.ce.path)
		v.cachedBytes -= it.ce.size
		delete(v.readCache, it.id)
	}
}

// OpenRead는 로컬 캐시를 거쳐 읽기 전용 *os.File 핸들을 반환한다.
func (v *VFS) OpenRead(ctx context.Context, relPath string) (*os.File, EntryInfo, error) {
	key, err := v.fullKey(relPath)
	if err != nil {
		return nil, EntryInfo{}, err
	}
	cachePath, info, err := v.ensureCachedRead(ctx, key)
	if err != nil {
		return nil, EntryInfo{}, err
	}
	f, err := os.Open(cachePath)
	if err != nil {
		return nil, EntryInfo{}, err
	}
	return f, info, nil
}

// StagedWriter는 로컬 임시 파일에 쓰기를 버퍼링한 뒤 Flush/Close 시점에 체크섬 검증 및 충돌 확인 후 업로드한다.
type StagedWriter struct {
	vfs      *VFS
	ctx      context.Context
	key      string
	relPath  string
	baseETag string
	file     *os.File
	tmpPath  string
	mu       sync.Mutex
	flushed  bool
	closed   bool
}

// OpenWrite는 쓰기 스테이징 핸들을 연다.
// 기존 원격 객체가 있으면 현재 ETag를 기록해 두고 Flush 시점에 동시 수정 충돌을 감지한다.
func (v *VFS) OpenWrite(ctx context.Context, relPath string, truncate bool) (*StagedWriter, error) {
	if v.IsReadOnly() {
		return nil, ErrReadOnly
	}
	key, err := v.fullKey(relPath)
	if err != nil {
		return nil, err
	}
	if key == "" {
		return nil, errors.New("mount: cannot open root directory for writing")
	}

	baseETag := ""
	if existing, statErr := v.store.Stat(ctx, key); statErr == nil {
		baseETag = ossfs.CleanETag(existing.ETag)
	} else if !errors.Is(statErr, ossfs.ErrNotFound) {
		return nil, statErr
	}

	tmpFile, err := os.CreateTemp(v.cacheDir, ".oss-write-*")
	if err != nil {
		return nil, err
	}
	if !truncate && baseETag != "" {
		if rc, _, gErr := v.store.Get(ctx, key, ossfs.GetOptions{RangeEnd: -1}); gErr == nil {
			_, _ = io.Copy(tmpFile, rc)
			_ = rc.Close()
			_, _ = tmpFile.Seek(0, io.SeekStart)
		}
	}

	sw := &StagedWriter{
		vfs:      v,
		ctx:      ctx,
		key:      key,
		relPath:  relPath,
		baseETag: baseETag,
		file:     tmpFile,
		tmpPath:  tmpFile.Name(),
	}
	v.mu.Lock()
	v.dirty[key] = sw
	v.mu.Unlock()
	return sw, nil
}

func (w *StagedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.flushed = false
	return w.file.Write(p)
}

func (w *StagedWriter) Read(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.file.Read(p)
}

func (w *StagedWriter) Seek(offset int64, whence int) (int64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.file.Seek(offset, whence)
}

func (w *StagedWriter) Stat() (EntryInfo, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	fi, err := w.file.Stat()
	if err != nil {
		return EntryInfo{}, err
	}
	return EntryInfo{
		Name:    path.Base(w.key),
		Key:     w.key,
		Size:    fi.Size(),
		ModTime: fi.ModTime(),
	}, nil
}

// Flush는 버퍼링된 로컬 파일을 원격 저장소로 업로드하고 ETag 충돌 여부를 검증한다.
func (w *StagedWriter) Flush(ctx context.Context) error {
	w.mu.Lock()
	if w.flushed {
		w.mu.Unlock()
		return nil
	}
	if err := w.file.Sync(); err != nil {
		w.mu.Unlock()
		return err
	}
	tmpPath := w.tmpPath
	key := w.key
	baseETag := w.baseETag
	w.mu.Unlock()

	if baseETag != "" && !w.vfs.opts.OverwriteOnConflict {
		cur, err := w.vfs.store.Stat(ctx, key)
		if err == nil && ossfs.CleanETag(cur.ETag) != baseETag {
			w.vfs.opts.Logger.Warn("mount write conflict detected",
				zap.String("key", key),
				zap.String("base_etag", baseETag),
				zap.String("remote_etag", cur.ETag),
			)
			return fmt.Errorf("%w: key=%s base_etag=%s remote_etag=%s", ErrConflict, key, baseETag, cur.ETag)
		}
	}

	digests, err := ossfs.ComputeFileDigests(tmpPath, ossfs.DefaultPartSize)
	if err != nil {
		return err
	}

	f, err := os.Open(tmpPath)
	if err != nil {
		return err
	}
	defer f.Close()

	putOpts := ossfs.PutOptions{
		ContentLength:  digests.Size,
		ChecksumSHA256: digests.SHA256,
		Metadata: map[string]string{
			ossfs.MetaKeySHA256: digests.SHA256,
		},
	}
	if digests.PartCount == 1 {
		putOpts.ContentMD5 = digests.MD5
	}

	info, err := w.vfs.store.Put(ctx, key, f, putOpts)
	if err != nil {
		return err
	}

	w.vfs.invalidateAttr(key)
	w.vfs.mu.Lock()
	w.vfs.statCache[key] = cachedAttr{
		info: EntryInfo{
			Name:    path.Base(key),
			Key:     key,
			Size:    info.Size,
			ModTime: info.ModTime,
			ETag:    ossfs.CleanETag(info.ETag),
		},
		expiresAt: time.Now().Add(w.vfs.opts.AttrTTL),
	}
	w.vfs.mu.Unlock()

	w.mu.Lock()
	w.flushed = true
	w.baseETag = ossfs.CleanETag(info.ETag)
	w.mu.Unlock()
	return nil
}

// Close는 미반영 데이터를 원격으로 플러시한 뒤 임시 파일을 정리한다.
func (w *StagedWriter) Close() error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.mu.Unlock()

	ctx := w.ctx
	if ctx == nil || ctx.Err() != nil {
		ctx = context.Background()
	}
	flushErr := w.Flush(ctx)

	w.mu.Lock()
	w.closed = true
	_ = w.file.Close()
	_ = os.Remove(w.tmpPath)
	w.mu.Unlock()

	w.vfs.mu.Lock()
	if cur, ok := w.vfs.dirty[w.key]; ok && cur == w {
		delete(w.vfs.dirty, w.key)
	}
	w.vfs.mu.Unlock()
	return flushErr
}

// FlushAll은 언마운트 전 남아 있는 모든 더티 스테이징 파일을 원격으로 반영한다.
func (v *VFS) FlushAll(ctx context.Context) []FlushError {
	v.mu.Lock()
	pending := make([]*StagedWriter, 0, len(v.dirty))
	for _, sw := range v.dirty {
		pending = append(pending, sw)
	}
	v.mu.Unlock()

	var errs []FlushError
	for _, sw := range pending {
		if err := sw.Flush(ctx); err != nil {
			errs = append(errs, FlushError{Key: sw.key, Err: err})
			continue
		}
		v.mu.Lock()
		if cur, ok := v.dirty[sw.key]; ok && cur == sw {
			delete(v.dirty, sw.key)
		}
		v.mu.Unlock()
	}
	return errs
}

// Close는 더티 파일을 모두 플러시하고 자동 생성된 임시 캐시 디렉터리를 정리한다.
func (v *VFS) Close(ctx context.Context) error {
	flushErrs := v.FlushAll(ctx)
	if v.tempDir {
		_ = os.RemoveAll(v.cacheDir)
	}
	if len(flushErrs) > 0 {
		return fmt.Errorf("mount: failed to flush %d dirty file(s), first error (%s): %w",
			len(flushErrs), flushErrs[0].Key, flushErrs[0].Err)
	}
	return nil
}

package ossfs

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"
	"time"
)

// AsIOFS는 읽기 전용 Go 표준 io/fs.FS 어댑터를 생성한다.
// 반환된 FS는 fs.FS, fs.StatFS, fs.ReadDirFS를 모두 구현하므로
// http.FileServer, html/template, fstest 등 표준 라이브러리와 바로 연결할 수 있다.
func AsIOFS(ctx context.Context, store Store, prefix string) fs.FS {
	cleanPrefix := strings.Trim(strings.ReplaceAll(prefix, "\\", "/"), "/")
	if cleanPrefix != "" {
		cleanPrefix += "/"
	}
	return &ioFSAdapter{
		ctx:    ctx,
		store:  store,
		prefix: cleanPrefix,
	}
}

type ioFSAdapter struct {
	ctx    context.Context
	store  Store
	prefix string
}

func (a *ioFSAdapter) fullKey(name string) string {
	if name == "." {
		return strings.TrimSuffix(a.prefix, "/")
	}
	return a.prefix + name
}

func (a *ioFSAdapter) dirPrefix(name string) string {
	if name == "." {
		return a.prefix
	}
	return a.prefix + name + "/"
}

// Open은 지정한 경로의 파일 또는 가상 디렉터리를 연다.
func (a *ioFSAdapter) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	if name == "." {
		return &ioFSDir{
			adapter: a,
			name:    ".",
			prefix:  a.prefix,
		}, nil
	}

	key := a.fullKey(name)
	rc, info, err := a.store.Get(a.ctx, key, GetOptions{RangeEnd: -1})
	if err == nil {
		return &ioFSFile{
			info: objectFileInfo{
				name:    path.Base(name),
				size:    info.Size,
				modTime: info.ModTime,
				isDir:   false,
			},
			rc: rc,
		}, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}

	// 객체가 없으면 가상 디렉터리 프리픽스가 존재하는지 확인한다.
	page, listErr := a.store.List(a.ctx, ListOptions{
		Prefix:    a.dirPrefix(name),
		Delimiter: "/",
		MaxKeys:   1,
	})
	if listErr != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: listErr}
	}
	if len(page.Objects) == 0 && len(page.Prefixes) == 0 {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return &ioFSDir{
		adapter: a,
		name:    path.Base(name),
		prefix:  a.dirPrefix(name),
	}, nil
}

// Stat은 지정한 경로의 파일 또는 가상 디렉터리 정보를 반환한다.
func (a *ioFSAdapter) Stat(name string) (fs.FileInfo, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrInvalid}
	}
	if name == "." {
		return objectFileInfo{name: ".", isDir: true}, nil
	}

	key := a.fullKey(name)
	info, err := a.store.Stat(a.ctx, key)
	if err == nil {
		return objectFileInfo{
			name:    path.Base(name),
			size:    info.Size,
			modTime: info.ModTime,
			isDir:   info.IsDir,
		}, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: err}
	}

	page, listErr := a.store.List(a.ctx, ListOptions{
		Prefix:    a.dirPrefix(name),
		Delimiter: "/",
		MaxKeys:   1,
	})
	if listErr != nil {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: listErr}
	}
	if len(page.Objects) == 0 && len(page.Prefixes) == 0 {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
	}
	return objectFileInfo{name: path.Base(name), isDir: true}, nil
}

// ReadDir은 가상 디렉터리 바로 아래의 객체와 하위 디렉터리 목록을 이름순으로 반환한다.
func (a *ioFSAdapter) ReadDir(name string) ([]fs.DirEntry, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrInvalid}
	}
	entries, err := a.listDirEntries(a.dirPrefix(name))
	if err != nil {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: err}
	}
	if name != "." && len(entries) == 0 {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}
	return entries, nil
}

func (a *ioFSAdapter) listDirEntries(dirPrefix string) ([]fs.DirEntry, error) {
	seen := make(map[string]struct{})
	entries := make([]fs.DirEntry, 0)
	cursor := ""

	for {
		page, err := a.store.List(a.ctx, ListOptions{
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
			if _, ok := seen[rel]; ok {
				continue
			}
			seen[rel] = struct{}{}
			entries = append(entries, objectFileInfo{name: rel, isDir: true})
		}

		for _, obj := range page.Objects {
			rel := strings.TrimPrefix(obj.Key, dirPrefix)
			if rel == "" || strings.Contains(rel, "/") {
				continue
			}
			if _, ok := seen[rel]; ok {
				continue
			}
			seen[rel] = struct{}{}
			entries = append(entries, objectFileInfo{
				name:    rel,
				size:    obj.Size,
				modTime: obj.ModTime,
				isDir:   obj.IsDir,
			})
		}

		if !page.IsTruncated || page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name() < entries[j].Name()
	})
	return entries, nil
}

type ioFSFile struct {
	info objectFileInfo
	rc   io.ReadCloser
}

func (f *ioFSFile) Stat() (fs.FileInfo, error) { return f.info, nil }
func (f *ioFSFile) Read(p []byte) (int, error) { return f.rc.Read(p) }
func (f *ioFSFile) Close() error               { return f.rc.Close() }

type ioFSDir struct {
	adapter *ioFSAdapter
	name    string
	prefix  string
	loaded  bool
	entries []fs.DirEntry
	offset  int
}

func (d *ioFSDir) Stat() (fs.FileInfo, error) {
	return objectFileInfo{name: d.name, isDir: true}, nil
}

func (d *ioFSDir) Read(_ []byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: d.name, Err: errors.New("디렉터리는 읽을 수 없습니다")}
}

func (d *ioFSDir) Close() error { return nil }

func (d *ioFSDir) ReadDir(n int) ([]fs.DirEntry, error) {
	if !d.loaded {
		entries, err := d.adapter.listDirEntries(d.prefix)
		if err != nil {
			return nil, &fs.PathError{Op: "readdir", Path: d.name, Err: err}
		}
		d.entries = entries
		d.loaded = true
	}

	remaining := len(d.entries) - d.offset
	if n <= 0 {
		out := d.entries[d.offset:]
		d.offset = len(d.entries)
		return out, nil
	}
	if remaining == 0 {
		return nil, io.EOF
	}
	if n > remaining {
		n = remaining
	}
	out := d.entries[d.offset : d.offset+n]
	d.offset += n
	if d.offset >= len(d.entries) {
		return out, io.EOF
	}
	return out, nil
}

// objectFileInfo는 fs.FileInfo와 fs.DirEntry를 동시에 만족시키는 경량 메타데이터 구현이다.
type objectFileInfo struct {
	name    string
	size    int64
	modTime time.Time
	isDir   bool
}

func (o objectFileInfo) Name() string { return o.name }
func (o objectFileInfo) Size() int64  { return o.size }
func (o objectFileInfo) Mode() fs.FileMode {
	if o.isDir {
		return fs.ModeDir | 0o555
	}
	return 0o444
}
func (o objectFileInfo) ModTime() time.Time         { return o.modTime }
func (o objectFileInfo) IsDir() bool                { return o.isDir }
func (o objectFileInfo) Sys() any                   { return nil }
func (o objectFileInfo) Type() fs.FileMode          { return o.Mode().Type() }
func (o objectFileInfo) Info() (fs.FileInfo, error) { return o, nil }

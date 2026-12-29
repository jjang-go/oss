package mount

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"time"

	"golang.org/x/net/webdav"

	"github.com/jjang-go/oss/pkg/ossfs"
)

// NewWebDAVHandler는 VFS 위에서 macOS·Linux·Windows 기본 파일 탐색기로 연결 가능한 WebDAV 핸들러를 반환한다.
func NewWebDAVHandler(vfs *VFS) http.Handler {
	return &webdav.Handler{
		FileSystem: &webdavFS{vfs: vfs},
		LockSystem: webdav.NewMemLS(),
	}
}

// MountHint는 OS별 커널 확장 없는 WebDAV 마운트 명령 안내를 반환한다.
func MountHint(addr string) string {
	url := fmt.Sprintf("http://%s/", addr)
	return fmt.Sprintf(
		"Mount instructions:\n  macOS:   Finder Cmd+K -> %s (or: mount_webdav %s /Volumes/oss)\n  Linux:   gio mount dav://%s/ (or davfs2)\n  Windows: net use Z: %s",
		url, url, addr, url,
	)
}

type webdavFS struct {
	vfs *VFS
}

func mapVFSError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ossfs.ErrNotFound) {
		return os.ErrNotExist
	}
	if errors.Is(err, ErrReadOnly) {
		return os.ErrPermission
	}
	return err
}

func (f *webdavFS) Mkdir(ctx context.Context, name string, _ os.FileMode) error {
	return mapVFSError(f.vfs.Mkdir(ctx, name))
}

func (f *webdavFS) RemoveAll(ctx context.Context, name string) error {
	return mapVFSError(f.vfs.Remove(ctx, name))
}

func (f *webdavFS) Rename(ctx context.Context, oldName, newName string) error {
	return mapVFSError(f.vfs.Rename(ctx, oldName, newName))
}

func (f *webdavFS) Stat(ctx context.Context, name string) (os.FileInfo, error) {
	info, err := f.vfs.Stat(ctx, name)
	if err != nil {
		return nil, mapVFSError(err)
	}
	return entryFileInfo{info: info}, nil
}

func (f *webdavFS) OpenFile(ctx context.Context, name string, flag int, _ os.FileMode) (webdav.File, error) {
	writing := flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC) != 0
	if writing {
		truncate := flag&os.O_TRUNC != 0 || flag&os.O_WRONLY != 0
		sw, err := f.vfs.OpenWrite(ctx, name, truncate)
		if err != nil {
			return nil, mapVFSError(err)
		}
		return &webdavWriteFile{sw: sw}, nil
	}

	info, err := f.vfs.Stat(ctx, name)
	if err != nil {
		return nil, mapVFSError(err)
	}
	if info.IsDir {
		return &webdavDir{vfs: f.vfs, ctx: ctx, relPath: name, info: info}, nil
	}

	rf, readInfo, err := f.vfs.OpenRead(ctx, name)
	if err != nil {
		return nil, mapVFSError(err)
	}
	return &webdavReadFile{file: rf, info: readInfo}, nil
}

type webdavReadFile struct {
	file *os.File
	info EntryInfo
}

func (f *webdavReadFile) Read(p []byte) (int, error)             { return f.file.Read(p) }
func (f *webdavReadFile) Write(_ []byte) (int, error)            { return 0, os.ErrPermission }
func (f *webdavReadFile) Seek(o int64, w int) (int64, error)     { return f.file.Seek(o, w) }
func (f *webdavReadFile) Readdir(_ int) ([]os.FileInfo, error)   { return nil, errors.New("not a directory") }
func (f *webdavReadFile) Stat() (os.FileInfo, error)             { return entryFileInfo{info: f.info}, nil }
func (f *webdavReadFile) Close() error                           { return f.file.Close() }

type webdavWriteFile struct {
	sw *StagedWriter
}

func (f *webdavWriteFile) Read(p []byte) (int, error)           { return f.sw.Read(p) }
func (f *webdavWriteFile) Write(p []byte) (int, error)          { return f.sw.Write(p) }
func (f *webdavWriteFile) Seek(o int64, w int) (int64, error)   { return f.sw.Seek(o, w) }
func (f *webdavWriteFile) Readdir(_ int) ([]os.FileInfo, error) { return nil, errors.New("not a directory") }
func (f *webdavWriteFile) Close() error                         { return f.sw.Close() }
func (f *webdavWriteFile) Stat() (os.FileInfo, error) {
	info, err := f.sw.Stat()
	if err != nil {
		return nil, err
	}
	return entryFileInfo{info: info}, nil
}

type webdavDir struct {
	vfs     *VFS
	ctx     context.Context
	relPath string
	info    EntryInfo
	loaded  bool
	entries []os.FileInfo
	offset  int
}

func (d *webdavDir) Read(_ []byte) (int, error)         { return 0, errors.New("is a directory") }
func (d *webdavDir) Write(_ []byte) (int, error)        { return 0, os.ErrPermission }
func (d *webdavDir) Seek(_ int64, _ int) (int64, error) { return 0, nil }
func (d *webdavDir) Close() error                       { return nil }
func (d *webdavDir) Stat() (os.FileInfo, error)         { return entryFileInfo{info: d.info}, nil }

func (d *webdavDir) Readdir(count int) ([]os.FileInfo, error) {
	if !d.loaded {
		list, err := d.vfs.ListDir(d.ctx, d.relPath)
		if err != nil {
			return nil, mapVFSError(err)
		}
		d.entries = make([]os.FileInfo, 0, len(list))
		for _, e := range list {
			d.entries = append(d.entries, entryFileInfo{info: e})
		}
		d.loaded = true
	}

	remaining := len(d.entries) - d.offset
	if count <= 0 {
		out := d.entries[d.offset:]
		d.offset = len(d.entries)
		return out, nil
	}
	if remaining == 0 {
		return nil, io.EOF
	}
	if count > remaining {
		count = remaining
	}
	out := d.entries[d.offset : d.offset+count]
	d.offset += count
	return out, nil
}

type entryFileInfo struct {
	info EntryInfo
}

func (e entryFileInfo) Name() string { return e.info.Name }
func (e entryFileInfo) Size() int64  { return e.info.Size }
func (e entryFileInfo) Mode() fs.FileMode {
	if e.info.IsDir {
		return fs.ModeDir | 0o755
	}
	return 0o644
}
func (e entryFileInfo) ModTime() time.Time {
	if e.info.ModTime.IsZero() {
		return time.Now().UTC()
	}
	return e.info.ModTime
}
func (e entryFileInfo) IsDir() bool { return e.info.IsDir }
func (e entryFileInfo) Sys() any    { return nil }

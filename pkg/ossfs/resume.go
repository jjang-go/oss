package ossfs

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	downloadPartSuffix = ".oss.part"
	downloadMetaSuffix = ".oss.part.meta.json"
)

// DownloadCheckpoint는 다운로드 이어받기(.oss.part)의 원본 일치 검증 정보다.
type DownloadCheckpoint struct {
	Key    string `json:"key"`
	ETag   string `json:"etag"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256,omitempty"`
}

// UploadCheckpoint는 멀티파트 이어올리기 세션 추적 정보다.
type UploadCheckpoint struct {
	Key       string    `json:"key"`
	LocalPath string    `json:"localPath"`
	UploadID  string    `json:"uploadId"`
	Size      int64     `json:"size"`
	PartSize  int64     `json:"partSize"`
	SHA256    string    `json:"sha256"`
	CreatedAt time.Time `json:"createdAt"`
}

func downloadPartPath(localPath string) string {
	return localPath + downloadPartSuffix
}

func downloadMetaPath(localPath string) string {
	return localPath + downloadMetaSuffix
}

func isResumeArtifactName(name string) bool {
	return strings.HasPrefix(name, ".oss-tmp-") ||
		strings.HasSuffix(name, downloadPartSuffix) ||
		strings.HasSuffix(name, downloadMetaSuffix)
}

func loadDownloadCheckpoint(metaPath string) (DownloadCheckpoint, bool) {
	b, err := os.ReadFile(metaPath)
	if err != nil {
		return DownloadCheckpoint{}, false
	}
	var cp DownloadCheckpoint
	if err := json.Unmarshal(b, &cp); err != nil {
		return DownloadCheckpoint{}, false
	}
	return cp, true
}

func saveDownloadCheckpoint(metaPath string, cp DownloadCheckpoint) error {
	b, err := json.Marshal(cp)
	if err != nil {
		return err
	}
	tmp := metaPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, metaPath)
}

func removeDownloadArtifacts(localPath string) {
	_ = os.Remove(downloadPartPath(localPath))
	_ = os.Remove(downloadMetaPath(localPath))
}

func defaultCheckpointDir() string {
	if base, err := os.UserCacheDir(); err == nil && base != "" {
		return filepath.Join(base, "oss", "checkpoints")
	}
	return filepath.Join(os.TempDir(), "oss-checkpoints")
}

func uploadCheckpointPath(dir, remoteKey, localPath string) string {
	if dir == "" {
		dir = defaultCheckpointDir()
	}
	absPath, err := filepath.Abs(localPath)
	if err != nil {
		absPath = localPath
	}
	sum := sha256.Sum256([]byte(remoteKey + "\x00" + absPath))
	return filepath.Join(dir, fmt.Sprintf("up-%s.json", hex.EncodeToString(sum[:16])))
}

func loadUploadCheckpoint(path string) (UploadCheckpoint, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return UploadCheckpoint{}, false
	}
	var cp UploadCheckpoint
	if err := json.Unmarshal(b, &cp); err != nil {
		return UploadCheckpoint{}, false
	}
	if cp.UploadID == "" {
		return UploadCheckpoint{}, false
	}
	return cp, true
}

func saveUploadCheckpoint(path string, cp UploadCheckpoint) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(cp)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func removeUploadCheckpoint(path string) {
	_ = os.Remove(path)
}

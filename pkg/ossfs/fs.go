// Package ossfs는 여러 CSP의 Object Storage를 단일 인터페이스로 추상화하는 공용 패키지다.
// CLI, TUI, 웹, 데스크톱 프레임워크에 의존하지 않으므로 외부 프로젝트에서도 단독으로 재사용할 수 있다.
package ossfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// 공통 센티넬 오류 정의다. 각 드라이버는 백엔드 고유 오류를 이 오류들로 감싸서 반환해야 한다.
var (
	// ErrNotFound는 요청한 객체 또는 경로가 저장소에 존재하지 않을 때 반환한다.
	ErrNotFound = errors.New("ossfs: object not found")
	// ErrAlreadyExists는 이미 존재하는 객체를 덮어쓸 수 없는 조건에서 반환한다.
	ErrAlreadyExists = errors.New("ossfs: object already exists")
	// ErrInvalidKey는 빈 키, 경로 이탈(..), 허용되지 않는 제어 문자가 포함된 키에 대해 반환한다.
	ErrInvalidKey = errors.New("ossfs: invalid object key")
	// ErrChecksumMismatch는 업로드·다운로드 시 기대한 체크섬과 실제 데이터가 일치하지 않을 때 반환한다.
	ErrChecksumMismatch = errors.New("ossfs: checksum mismatch")
	// ErrNotSupported는 선택한 드라이버가 해당 기능을 지원하지 않을 때 반환한다.
	ErrNotSupported = errors.New("ossfs: operation not supported")
	// ErrDriverNotFound는 레지스트리에 등록되지 않은 드라이버 이름을 열려 할 때 반환한다.
	ErrDriverNotFound = errors.New("ossfs: driver not registered")
	// ErrMetadataInvalid는 허용되지 않는 메타데이터 키·값 또는 대상 CSP에서 지원하지 않는 시스템 헤더가 있을 때 반환한다.
	ErrMetadataInvalid = errors.New("ossfs: invalid metadata")
	// ErrMetadataTooLarge는 인코딩 후 메타데이터 합계가 대상 CSP 한도를 초과할 때 반환한다.
	ErrMetadataTooLarge = errors.New("ossfs: metadata exceeds provider limit")
)

const (
	// DefaultPartSize는 멀티파트 업로드 및 멀티파트 ETag 계산의 기본 파트 크기(8 MiB)다.
	DefaultPartSize int64 = 8 * 1024 * 1024
	// MinPartSize는 S3 규격이 허용하는 최소 멀티파트 파트 크기(5 MiB)다.
	MinPartSize int64 = 5 * 1024 * 1024
	// MetaKeySHA256은 SSE-KMS나 멀티파트 환경에서도 원본 무결성을 비교하기 위해 저장하는 내부 예약 메타데이터 키다.
	MetaKeySHA256 = "oss-sha256"
	// InternalMetaPrefix는 사용자 메타데이터와 분리해 취급하는 내부 예약 키 접두어다.
	InternalMetaPrefix = "oss-internal-"
)

// Checksums는 객체의 다양한 무결성 해시 값을 소문자 16진수 문자열로 보관한다.
type Checksums struct {
	MD5    string `json:"md5,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	CRC32C string `json:"crc32c,omitempty"`
}

// ObjectInfo는 원격 객체 또는 가상 디렉터리 프리픽스의 3계층 메타데이터를 나타낸다.
// 1계층(변경 가능한 HTTP 표준 시스템 헤더), 2계층(읽기 전용 운영 메타데이터),
// 3계층(내부 예약 키가 분리된 사용자 지정 Metadata)으로 구분된다.
type ObjectInfo struct {
	Key                string            `json:"key"`
	Size               int64             `json:"size"`
	ModTime            time.Time         `json:"modTime"`
	ETag               string            `json:"etag,omitempty"`
	ContentType        string            `json:"contentType,omitempty"`
	CacheControl       string            `json:"cacheControl,omitempty"`
	ContentDisposition string            `json:"contentDisposition,omitempty"`
	ContentEncoding    string            `json:"contentEncoding,omitempty"`
	ContentLanguage    string            `json:"contentLanguage,omitempty"`
	Expires            *time.Time        `json:"expires,omitempty"`
	IsDir              bool              `json:"isDir,omitempty"`
	Checksums          Checksums         `json:"checksums,omitempty"`
	Metadata           map[string]string `json:"metadata,omitempty"`
	StorageClass       string            `json:"storageClass,omitempty"`
	VersionID          string            `json:"versionId,omitempty"`
	Encryption         string            `json:"encryption,omitempty"`
	MultipartPartCount int               `json:"multipartPartCount,omitempty"`
}

// SystemMetadata는 ObjectInfo에서 변경 가능한 1계층 HTTP 표준 시스템 헤더만 추출한다.
func (o ObjectInfo) SystemMetadata() SystemMetadata {
	var exp *time.Time
	if o.Expires != nil {
		t := *o.Expires
		exp = &t
	}
	return SystemMetadata{
		ContentType:        o.ContentType,
		CacheControl:       o.CacheControl,
		ContentDisposition: o.ContentDisposition,
		ContentEncoding:    o.ContentEncoding,
		ContentLanguage:    o.ContentLanguage,
		Expires:            exp,
	}
}

// ApplySystemMetadata는 1계층 HTTP 표준 시스템 헤더를 ObjectInfo 필드에 반영한다.
func (o *ObjectInfo) ApplySystemMetadata(sm SystemMetadata) {
	o.ContentType = sm.ContentType
	o.CacheControl = sm.CacheControl
	o.ContentDisposition = sm.ContentDisposition
	o.ContentEncoding = sm.ContentEncoding
	o.ContentLanguage = sm.ContentLanguage
	if sm.Expires != nil {
		t := *sm.Expires
		o.Expires = &t
	} else {
		o.Expires = nil
	}
}

// ListOptions는 객체 목록 조회 시 필터링 및 페이지네이션 조건을 지정한다.
type ListOptions struct {
	// Prefix는 조회 대상 키 접두어다.
	Prefix string
	// Delimiter는 가상 디렉터리 구분자다. Recursive가 false일 때 비어 있으면 기본값 "/"를 사용한다.
	Delimiter string
	// MaxKeys는 한 페이지에서 반환할 최대 항목 수다. 0 이하이면 드라이버 기본값을 사용한다.
	MaxKeys int
	// Cursor는 이전 ListPage.NextCursor에서 받은 연속 조회 토큰이다.
	Cursor string
	// Recursive가 true면 Delimiter를 무시하고 하위 모든 객체를 평탄하게 조회한다.
	Recursive bool
}

// ListPage는 한 번의 List 호출 결과를 담는다.
type ListPage struct {
	Objects     []ObjectInfo `json:"objects"`
	Prefixes    []string     `json:"prefixes,omitempty"`
	NextCursor  string       `json:"nextCursor,omitempty"`
	IsTruncated bool         `json:"isTruncated"`
}

// GetOptions는 객체 다운로드 시 바이트 범위 및 조건부 조회 옵션을 지정한다.
type GetOptions struct {
	// RangeStart가 0 이상이면 해당 오프셋부터 읽는다.
	RangeStart int64
	// RangeEnd가 0 이상이면 해당 오프셋(포함)까지 읽는다. 음수이면 끝까지 읽는다.
	RangeEnd int64
	// IfNoneMatch가 지정되면 ETag가 일치할 경우 중복 다운로드를 피하기 위한 조건으로 전달한다.
	IfNoneMatch string
}

// PutOptions는 객체 업로드 시 메타데이터, 체크섬, 멀티파트 동작을 제어한다.
type PutOptions struct {
	ContentType   string
	System        SystemMetadata
	ContentLength int64
	// ContentMD5는 소문자 16진수 MD5 문자열이다. 드라이버가 필요 시 Base64로 변환해 전송한다.
	ContentMD5 string
	// ChecksumSHA256은 소문자 16진수 SHA-256 문자열이다. 업로드 시 메타데이터(MetaKeySHA256)에도 함께 기록된다.
	ChecksumSHA256 string
	Metadata       map[string]string
	// PartSize는 멀티파트 분할 기준 크기다. 0 이하이면 DefaultPartSize를 사용한다.
	PartSize int64
	// Concurrency는 멀티파트 병렬 업로드 수 힌트다.
	Concurrency int
}

// Store는 모든 Object Storage 드라이버가 구현해야 하는 최소 핵심 인터페이스다.
// 드라이버별 고급 기능(서버사이드 복사, 일괄 삭제, Presign URL)은 capability.go의 선택 인터페이스로 분리한다.
type Store interface {
	// Stat은 단일 객체의 메타데이터를 반환한다. 객체가 없으면 ErrNotFound를 반환한다.
	Stat(ctx context.Context, key string) (ObjectInfo, error)
	// List는 Prefix와 페이지네이션 조건에 맞는 객체 목록 및 공통 프리픽스를 반환한다.
	List(ctx context.Context, opts ListOptions) (ListPage, error)
	// Get은 객체 본문을 스트림으로 연다. 호출자는 반환된 io.ReadCloser를 반드시 닫아야 한다.
	Get(ctx context.Context, key string, opts GetOptions) (io.ReadCloser, ObjectInfo, error)
	// Put은 스트림 데이터를 지정한 키로 업로드하고 저장된 객체 메타데이터를 반환한다.
	Put(ctx context.Context, key string, r io.Reader, opts PutOptions) (ObjectInfo, error)
	// Delete는 단일 객체를 삭제한다.
	Delete(ctx context.Context, key string) error
	// Close는 드라이버가 보유한 연결이나 리소스를 정리한다.
	Close() error
}

// CleanKey는 객체 키의 앞쪽 슬래시와 중복 구분자를 정리하고 경로 이탈(..)을 차단한다.
func CleanKey(key string) (string, error) {
	if strings.ContainsRune(key, '\x00') {
		return "", fmt.Errorf("%w: null byte is not allowed", ErrInvalidKey)
	}
	normalized := strings.ReplaceAll(key, "\\", "/")
	trimmed := strings.Trim(normalized, "/")
	if trimmed == "" {
		return "", fmt.Errorf("%w: key cannot be empty", ErrInvalidKey)
	}

	parts := strings.Split(trimmed, "/")
	cleanParts := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return "", fmt.Errorf("%w: parent path traversal (..) is not allowed", ErrInvalidKey)
		}
		cleanParts = append(cleanParts, p)
	}
	if len(cleanParts) == 0 {
		return "", fmt.Errorf("%w: no valid path segments", ErrInvalidKey)
	}
	return strings.Join(cleanParts, "/"), nil
}

// CleanPrefix는 List 조회용 프리픽스를 정규화한다. 빈 문자열은 루트를 뜻하므로 그대로 허용한다.
func CleanPrefix(prefix string) (string, error) {
	if prefix == "" || prefix == "/" {
		return "", nil
	}
	hasTrailingSlash := strings.HasSuffix(prefix, "/")
	cleaned, err := CleanKey(prefix)
	if err != nil {
		return "", err
	}
	if hasTrailingSlash {
		return cleaned + "/", nil
	}
	return cleaned, nil
}

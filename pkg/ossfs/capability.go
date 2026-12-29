package ossfs

import (
	"context"
	"io"
	"time"
)

// Unwrapper는 미들웨어로 감싸진 Store에서 내부 원본 Store를 꺼내기 위한 인터페이스다.
// AsCapability가 래핑 체인을 따라 내려가 선택 기능을 찾을 수 있게 해 준다.
type Unwrapper interface {
	Unwrap() Store
}

// CopyOptions는 서버사이드 복사 동작의 세부 옵션을 정의한다.
type CopyOptions struct {
	// SourceBucket이 비어 있으면 현재 Store의 버킷 내부에서 복사한다.
	SourceBucket string
	ContentType  string
	Metadata     map[string]string
	// ReplaceMetadata가 true면 원본 메타데이터 대신 Metadata로 교체한다.
	ReplaceMetadata bool
}

// ServerSideCopier는 데이터를 로컬로 내려받지 않고 스토리지 서버 내부에서 복사하는 선택 기능이다.
type ServerSideCopier interface {
	Copy(ctx context.Context, srcKey, dstKey string, opts CopyOptions) (ObjectInfo, error)
}

// DeleteError는 일괄 삭제 중 실패한 개별 키와 오류를 담는다.
type DeleteError struct {
	Key string
	Err error
}

// BatchDeleter는 여러 객체를 한 번의 요청(또는 내부 배치)으로 삭제하는 선택 기능이다.
type BatchDeleter interface {
	DeleteBatch(ctx context.Context, keys []string) ([]DeleteError, error)
}

// Presigner는 자격 증명 없이 일정 시간 동안 접근할 수 있는 사전 서명 URL을 발급하는 선택 기능이다.
type Presigner interface {
	PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error)
	PresignPut(ctx context.Context, key string, ttl time.Duration) (string, error)
}

// CompletedPart는 멀티파트 업로드에서 완료된 개별 파트의 번호와 정규화된 ETag를 나타낸다.
type CompletedPart struct {
	PartNumber int    `json:"partNumber"`
	ETag       string `json:"etag"`
}

// MultipartInitOptions는 멀티파트 업로드 시작·완료 시 지정하는 객체 메타데이터다.
type MultipartInitOptions struct {
	ContentType    string
	ChecksumSHA256 string
	Metadata       map[string]string
}

// MultipartUploader는 파트 단위 병렬 업로드 세션을 제어하는 선택 기능이다.
type MultipartUploader interface {
	CreateMultipart(ctx context.Context, key string, opts MultipartInitOptions) (uploadID string, err error)
	UploadPart(ctx context.Context, key, uploadID string, partNumber int, r io.Reader, size int64, contentMD5Hex string) (CompletedPart, error)
	CompleteMultipart(ctx context.Context, key, uploadID string, parts []CompletedPart, opts MultipartInitOptions) (ObjectInfo, error)
	AbortMultipart(ctx context.Context, key, uploadID string) error
}

// URLCopyOptions는 원격 URL 직접 복사(예: Azure Put Blob/Block From URL) 시 지정하는 메타데이터다.
type URLCopyOptions struct {
	ContentType    string
	Size           int64
	ChecksumSHA256 string
	Metadata       map[string]string
}

// URLCopier는 스토리지 서버가 원격 URL에서 직접 데이터를 Pull하도록 요청하는 선택 기능이다.
type URLCopier interface {
	CopyFromURL(ctx context.Context, srcURL, dstKey string, opts URLCopyOptions) (ObjectInfo, error)
}

// AsCapability는 store 또는 Unwrap() 체인 내부의 Store 중 T 인터페이스를 구현한 대상을 찾는다.
// 미들웨어(로깅, 재시도, 진행률 등)를 여러 겹 씌워도 드라이버의 선택 기능을 그대로 활용할 수 있다.
func AsCapability[T any](store Store) (T, bool) {
	var zero T
	cur := store
	for cur != nil {
		if capImpl, ok := cur.(T); ok {
			return capImpl, true
		}
		uw, ok := cur.(Unwrapper)
		if !ok {
			break
		}
		next := uw.Unwrap()
		if next == cur {
			break
		}
		cur = next
	}
	return zero, false
}

// AsServerSideCopier는 store 체인에서 ServerSideCopier 구현을 찾아 반환한다.
func AsServerSideCopier(store Store) (ServerSideCopier, bool) {
	return AsCapability[ServerSideCopier](store)
}

// AsBatchDeleter는 store 체인에서 BatchDeleter 구현을 찾아 반환한다.
func AsBatchDeleter(store Store) (BatchDeleter, bool) {
	return AsCapability[BatchDeleter](store)
}

// AsPresigner는 store 체인에서 Presigner 구현을 찾아 반환한다.
func AsPresigner(store Store) (Presigner, bool) {
	return AsCapability[Presigner](store)
}

// AsMultipartUploader는 store 체인에서 MultipartUploader 구현을 찾아 반환한다.
func AsMultipartUploader(store Store) (MultipartUploader, bool) {
	return AsCapability[MultipartUploader](store)
}

// AsURLCopier는 store 체인에서 URLCopier 구현을 찾아 반환한다.
func AsURLCopier(store Store) (URLCopier, bool) {
	return AsCapability[URLCopier](store)
}

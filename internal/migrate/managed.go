package migrate

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/csv"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/jjang-go/oss/pkg/ossfs"
)

// TransferDirection은 매니지드 마이그레이션 서비스의 실행 방향을 나타낸다.
// 대부분의 CSP는 자기 쪽으로 끌어오는 Pull만 지원하므로 라우터는 DirectionPull을 항상 우선 선택한다.
type TransferDirection string

const (
	// DirectionPull은 목적지 CSP가 소스에서 데이터를 끌어오는 방향이다(1순위).
	DirectionPull TransferDirection = "pull"
	// DirectionPush는 출발지 CSP가 목적지로 데이터를 밀어내는 방향이다(2순위).
	DirectionPush TransferDirection = "push"
)

// TransferItem은 마이그레이션 대상 단일 객체와 목적지 키 매핑을 담는다.
type TransferItem struct {
	Src    ossfs.ObjectInfo
	DstKey string
}

// ManagedCapabilities는 배치형 매니지드 프로바이더가 지원하는 방향과 부분 이전 능력을 선언한다.
type ManagedCapabilities struct {
	Direction        TransferDirection
	SupportsPrefix   bool
	SupportsGlob     bool
	SupportsManifest bool
	// ManifestLocation은 임시 매니페스트 CSV를 저장할 위치("dst" 또는 "src")다. 비어 있으면 "dst"로 간주한다.
	ManifestLocation string
}

// ManagedBatchRequest는 배치형 매니지드 프로바이더에 전달되는 단일 작업 요청이다.
type ManagedBatchRequest struct {
	Src              Endpoint
	Dst              Endpoint
	SrcPrefix        string
	DstPrefix        string
	Items            []TransferItem
	Filter           FilterOptions
	ManifestKey      string
	ManifestLocation string
}

// ManagedBatchProvider는 AWS DataSync, GCP STS, Cloudflare R2 Super Slurper 같은
// 배치형 클라우드 간 무중계 전송 어댑터를 연결하기 위한 인터페이스다.
type ManagedBatchProvider interface {
	Name() string
	Capabilities() ManagedCapabilities
	CanHandle(src, dst Endpoint) bool
	RunBatch(ctx context.Context, req ManagedBatchRequest, opts Options) error
}

// DirectionalProvider는 기존 객체 단위 ManagedTransferProvider가 전송 방향(pull/push)을 선언할 때 구현한다.
type DirectionalProvider interface {
	Direction() TransferDirection
}

// ManagedTransferProvider는 객체 단위 CSP 네이티브 무중계 전송 어댑터를 연결하기 위한 확장 인터페이스다.
type ManagedTransferProvider interface {
	Name() string
	CanHandle(src, dst Endpoint) bool
	TransferObject(ctx context.Context, src, dst Endpoint, obj ossfs.ObjectInfo, dstKey string, opts Options) error
}

var (
	managedMu             sync.RWMutex
	managedProviders      = make([]ManagedTransferProvider, 0)
	managedBatchProviders = make([]ManagedBatchProvider, 0)
)

// RegisterManagedProvider는 객체 단위 매니지드 어댑터를 레지스트리에 등록한다.
func RegisterManagedProvider(p ManagedTransferProvider) {
	if p == nil {
		return
	}
	managedMu.Lock()
	defer managedMu.Unlock()
	managedProviders = append(managedProviders, p)
}

// RegisterManagedBatchProvider는 배치형 매니지드 어댑터를 레지스트리에 등록한다.
func RegisterManagedBatchProvider(p ManagedBatchProvider) {
	if p == nil {
		return
	}
	managedMu.Lock()
	defer managedMu.Unlock()
	managedBatchProviders = append(managedBatchProviders, p)
}

// ResetManagedProviders는 테스트 격리를 위해 등록된 모든 매니지드 어댑터 목록을 비운다.
func ResetManagedProviders() {
	managedMu.Lock()
	defer managedMu.Unlock()
	managedProviders = nil
	managedBatchProviders = nil
}

// FindManagedBatchProvider는 등록 순서와 무관하게 DirectionPull(목적지 Pull)을 1순위로,
// 미지정 방향을 2순위로, DirectionPush(출발지 Push)를 3순위로 반환한다.
func FindManagedBatchProvider(src, dst Endpoint) (ManagedBatchProvider, bool) {
	managedMu.RLock()
	defer managedMu.RUnlock()
	for _, wantDir := range []TransferDirection{DirectionPull, "", DirectionPush} {
		for _, p := range managedBatchProviders {
			if p.Capabilities().Direction == wantDir && p.CanHandle(src, dst) {
				return p, true
			}
		}
	}
	return nil, false
}

// FindManagedProvider는 객체 단위 매니지드 어댑터를 DirectionPull 우선 순서로 찾는다.
func FindManagedProvider(src, dst Endpoint) (ManagedTransferProvider, bool) {
	managedMu.RLock()
	defer managedMu.RUnlock()
	for _, wantDir := range []TransferDirection{DirectionPull, "", DirectionPush} {
		for _, p := range managedProviders {
			var dir TransferDirection
			if dp, ok := p.(DirectionalProvider); ok {
				dir = dp.Direction()
			}
			if dir == wantDir && p.CanHandle(src, dst) {
				return p, true
			}
		}
	}
	return nil, false
}

// checkBatchFilterSupport는 요청된 부분 이전 조건을 배치 프로바이더가 표현할 수 있는지와
// 임시 매니페스트 CSV 업로드가 필요한지를 반환한다.
func checkBatchFilterSupport(caps ManagedCapabilities, filter FilterOptions, hasSkipped bool) (needsManifest bool, ok bool) {
	if filter.HasKeys() || hasSkipped || filter.HasPrefixes() || filter.HasSuffixes() {
		if caps.SupportsManifest {
			return true, true
		}
		return false, false
	}
	if filter.HasGlobs() {
		if caps.SupportsGlob {
			return false, true
		}
		if caps.SupportsManifest {
			return true, true
		}
		return false, false
	}
	if caps.SupportsPrefix {
		return false, true
	}
	if caps.SupportsManifest {
		return true, true
	}
	return false, false
}

// uploadTempManifest는 RFC 4180 CSV 매니페스트(소스 기준 상대 키 목록)를 지정 저장소의 임시 경로에 업로드하고
// 작업 종료(성공·실패·취소) 시 반드시 호출할 정리 함수를 반환한다.
func uploadTempManifest(ctx context.Context, store ossfs.Store, srcPrefix string, items []TransferItem) (string, func(), error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	for _, item := range items {
		rel := item.Src.Key
		if srcPrefix != "" {
			rel = strings.TrimPrefix(item.Src.Key, srcPrefix)
		}
		if err := w.Write([]string{rel}); err != nil {
			return "", nil, err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return "", nil, err
	}

	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	key := ".oss-tmp/manifests/mig-" + hex.EncodeToString(rnd[:]) + ".csv"
	data := buf.Bytes()

	if _, err := store.Put(ctx, key, bytes.NewReader(data), ossfs.PutOptions{
		ContentType:   "text/csv",
		ContentLength: int64(len(data)),
	}); err != nil {
		return "", nil, fmt.Errorf("migrate: failed to upload temporary manifest: %w", err)
	}

	cleanup := func() {
		delCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		_ = store.Delete(delCtx, key)
	}
	return key, cleanup, nil
}

// URLPullStrategy는 소스가 발급한 사전 서명 URL을 목적지 스토리지가 직접 Pull하도록 요청하는 무중계 전략이다.
type URLPullStrategy struct{}

func (URLPullStrategy) Name() string             { return "url-pull" }
func (URLPullStrategy) RelaysThroughLocal() bool { return false }

func (URLPullStrategy) CanHandle(src, dst Endpoint) bool {
	presigner, ok := ossfs.AsPresigner(src.Store)
	if !ok {
		return false
	}
	if checker, ok := presigner.(interface{ CanPresign() bool }); ok && !checker.CanPresign() {
		return false
	}
	_, ok = ossfs.AsURLCopier(dst.Store)
	return ok
}

func (URLPullStrategy) MigrateObject(ctx context.Context, src, dst Endpoint, obj ossfs.ObjectInfo, dstKey string, opts Options) error {
	presigner, ok := ossfs.AsPresigner(src.Store)
	if !ok {
		return fmt.Errorf("%w: source store does not support Presigner", ossfs.ErrNotSupported)
	}
	copier, ok := ossfs.AsURLCopier(dst.Store)
	if !ok {
		return fmt.Errorf("%w: destination store does not support URLCopier", ossfs.ErrNotSupported)
	}

	mode := opts.MetadataMode
	if mode == "" {
		mode = ossfs.MetadataModeBestEffort
	}
	fullObj := obj
	if mode != ossfs.MetadataModeSkip {
		// S3 ListObjectsV2 등은 사용자 메타데이터·HTTP 시스템 헤더를 포함하지 않으므로 Stat으로 보강한다.
		if st, sErr := src.Store.Stat(ctx, obj.Key); sErr == nil {
			fullObj = st
		}
	}
	prep, err := ossfs.PrepareTransferMetadata(dst.Driver, fullObj.SystemMetadata(), fullObj.Metadata, mode)
	if err != nil {
		return fmt.Errorf("migrate: metadata check failed for %q -> %q: %w", obj.Key, dstKey, err)
	}
	if opts.Logger != nil {
		for _, w := range prep.Warnings {
			opts.Logger.Warn("metadata adjusted during transfer",
				zap.String("src_key", obj.Key),
				zap.String("dst_key", dstKey),
				zap.String("reason", w),
			)
		}
	}

	ttl := opts.PresignTTL
	if ttl <= 0 {
		ttl = DefaultPresignTTL
	}
	srcURL, err := presigner.PresignGet(ctx, obj.Key, ttl)
	if err != nil {
		return fmt.Errorf("migrate: failed to presign source object %q: %w", obj.Key, err)
	}

	// 서명 URL 원문에는 임시 자격 증명 쿼리 파라미터가 포함되므로 로그나 오류 메시지에 노출하지 않는다.
	_, err = copier.CopyFromURL(ctx, srcURL, dstKey, ossfs.URLCopyOptions{
		ContentType:    prep.System.ContentType,
		System:         prep.System,
		Size:           fullObj.Size,
		ChecksumSHA256: objSHA256(fullObj),
		Metadata:       prep.Metadata,
	})
	if err != nil {
		return fmt.Errorf("migrate: url-pull failed for %q -> %q: %w", obj.Key, dstKey, err)
	}
	return nil
}

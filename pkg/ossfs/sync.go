package ossfs

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// CompareDecision은 동기화 시 파일 전송 여부를 나타낸다.
type CompareDecision string

const (
	// DecisionTransfer는 파일을 업로드하거나 다운로드해야 함을 뜻한다.
	DecisionTransfer CompareDecision = "transfer"
	// DecisionSkip은 로컬과 원격이 동일하므로 전송을 건너뛰어야 함을 뜻한다.
	DecisionSkip CompareDecision = "skip"
)

// 동기화 판정 및 이벤트 사유 코드다.
// 프레젠테이션 계층(CLI/TUI/Web)은 이 코드를 사용자 언어로 번역해 표시하며, --json 및 API 출력은 이 코드를 그대로 사용한다.
const (
	ReasonSizeMismatch         = "size_mismatch"
	ReasonSHA256Match          = "sha256_match"
	ReasonSHA256Mismatch       = "sha256_mismatch"
	ReasonETagMatch            = "etag_match"
	ReasonETagMismatch         = "etag_mismatch"
	ReasonMultipartETagMatch   = "multipart_etag_match"
	ReasonETagUncomparable     = "etag_uncomparable"
	ReasonSizeModTimeMatch     = "size_mtime_match"
	ReasonModTimeMismatch      = "mtime_mismatch"
	ReasonLocalDigestMissing   = "local_digest_missing"
	ReasonMetadataInconclusive = "metadata_inconclusive"
	ReasonRemoteMissing        = "remote_missing"
	ReasonLocalMissing         = "local_missing"
	ReasonForceTransfer        = "force_transfer"
	ReasonRemoteExtra          = "remote_extra"
	ReasonLocalExtra               = "local_extra"
	ReasonEmptyRelativePath        = "empty_relative_path"
	ReasonBelowManagedThreshold    = "below_managed_threshold"
	ReasonManagedFilterUnsupported = "managed_filter_unsupported"
)

// CompareResult는 비교 전략의 판정 결과와 이유 문자열을 담는다.
type CompareResult struct {
	Decision CompareDecision
	Reason   string
}

// LocalFileMeta는 동기화 비교에 사용되는 로컬 파일 메타데이터다.
type LocalFileMeta struct {
	Path       string
	RelKey     string
	Size       int64
	ModTime    time.Time
	Digests    FileDigests
	HasDigests bool
}

// CompareStrategy는 로컬 파일과 원격 객체가 동일한지 판정하는 전략 인터페이스다.
type CompareStrategy interface {
	// Name은 전략 식별 이름을 반환한다.
	Name() string
	// NeedsLocalDigest가 true면 Syncer가 비교 전에 로컬 파일 해시를 미리 계산한다.
	NeedsLocalDigest() bool
	// ShouldTransfer는 로컬과 원격을 비교해 전송 또는 건너뜀 결정을 반환한다.
	ShouldTransfer(local LocalFileMeta, remote ObjectInfo) CompareResult
}

// AutoStrategy는 계층적 비교 전략이다.
// 크기 → SHA-256(체크섬/메타데이터) → 단일 파트 MD5 ETag → 멀티파트 ETag → 크기+수정 시각 순으로 비교한다.
type AutoStrategy struct{}

func (AutoStrategy) Name() string           { return "auto" }
func (AutoStrategy) NeedsLocalDigest() bool { return true }

func (AutoStrategy) ShouldTransfer(local LocalFileMeta, remote ObjectInfo) CompareResult {
	if local.Size != remote.Size {
		return CompareResult{Decision: DecisionTransfer, Reason: ReasonSizeMismatch}
	}

	if local.HasDigests {
		remoteSHA := remoteSHA256(remote)
		if remoteSHA != "" {
			if strings.EqualFold(remoteSHA, local.Digests.SHA256) {
				return CompareResult{Decision: DecisionSkip, Reason: ReasonSHA256Match}
			}
			return CompareResult{Decision: DecisionTransfer, Reason: ReasonSHA256Mismatch}
		}

		if remote.Checksums.MD5 != "" && local.Digests.MD5 != "" {
			if strings.EqualFold(remote.Checksums.MD5, local.Digests.MD5) {
				return CompareResult{Decision: DecisionSkip, Reason: ReasonETagMatch}
			}
			return CompareResult{Decision: DecisionTransfer, Reason: ReasonETagMismatch}
		}

		etag := CleanETag(remote.ETag)
		if IsSinglePartMD5ETag(etag) {
			if etag == local.Digests.MD5 {
				return CompareResult{Decision: DecisionSkip, Reason: ReasonETagMatch}
			}
			return CompareResult{Decision: DecisionTransfer, Reason: ReasonETagMismatch}
		}

		if local.Digests.MultipartETag != "" && etag == local.Digests.MultipartETag {
			return CompareResult{Decision: DecisionSkip, Reason: ReasonMultipartETagMatch}
		}
	}

	// SSE-KMS 또는 파트 크기가 다른 멀티파트 객체는 크기와 수정 시각(1초 허용 오차)으로 폴백한다.
	if !local.ModTime.IsZero() && !remote.ModTime.IsZero() && timeDiff(local.ModTime, remote.ModTime) <= time.Second {
		return CompareResult{Decision: DecisionSkip, Reason: ReasonSizeModTimeMatch}
	}
	return CompareResult{Decision: DecisionTransfer, Reason: ReasonMetadataInconclusive}
}

// ETagStrategy는 단일 파트 MD5 및 멀티파트 ETag만 엄격하게 비교하는 전략이다.
type ETagStrategy struct{}

func (ETagStrategy) Name() string           { return "etag" }
func (ETagStrategy) NeedsLocalDigest() bool { return true }

func (ETagStrategy) ShouldTransfer(local LocalFileMeta, remote ObjectInfo) CompareResult {
	if local.Size != remote.Size {
		return CompareResult{Decision: DecisionTransfer, Reason: ReasonSizeMismatch}
	}
	if !local.HasDigests {
		return CompareResult{Decision: DecisionTransfer, Reason: ReasonLocalDigestMissing}
	}

	etag := CleanETag(remote.ETag)
	if IsSinglePartMD5ETag(etag) {
		if etag == local.Digests.MD5 {
			return CompareResult{Decision: DecisionSkip, Reason: ReasonETagMatch}
		}
		return CompareResult{Decision: DecisionTransfer, Reason: ReasonETagMismatch}
	}
	if local.Digests.MultipartETag != "" && etag == local.Digests.MultipartETag {
		return CompareResult{Decision: DecisionSkip, Reason: ReasonMultipartETagMatch}
	}
	return CompareResult{Decision: DecisionTransfer, Reason: ReasonETagUncomparable}
}

// SizeModTimeStrategy는 로컬 해시를 계산하지 않고 크기와 수정 시각만으로 빠르게 비교하는 전략이다.
type SizeModTimeStrategy struct{}

func (SizeModTimeStrategy) Name() string           { return "size-mtime" }
func (SizeModTimeStrategy) NeedsLocalDigest() bool { return false }

func (SizeModTimeStrategy) ShouldTransfer(local LocalFileMeta, remote ObjectInfo) CompareResult {
	if local.Size != remote.Size {
		return CompareResult{Decision: DecisionTransfer, Reason: ReasonSizeMismatch}
	}
	if !local.ModTime.IsZero() && !remote.ModTime.IsZero() && timeDiff(local.ModTime, remote.ModTime) <= time.Second {
		return CompareResult{Decision: DecisionSkip, Reason: ReasonSizeModTimeMatch}
	}
	return CompareResult{Decision: DecisionTransfer, Reason: ReasonModTimeMismatch}
}

// ParseCompareStrategy는 문자열 이름으로 비교 전략을 생성한다.
func ParseCompareStrategy(name string) (CompareStrategy, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "auto":
		return AutoStrategy{}, nil
	case "etag":
		return ETagStrategy{}, nil
	case "size-mtime", "size_mtime":
		return SizeModTimeStrategy{}, nil
	default:
		return nil, fmt.Errorf("unknown compare strategy %q (valid: auto, etag, size-mtime)", name)
	}
}

func remoteSHA256(remote ObjectInfo) string {
	if remote.Checksums.SHA256 != "" {
		return strings.ToLower(strings.TrimSpace(remote.Checksums.SHA256))
	}
	for k, v := range remote.Metadata {
		if strings.EqualFold(k, MetaKeySHA256) && v != "" {
			return strings.ToLower(strings.TrimSpace(v))
		}
	}
	return ""
}

func timeDiff(a, b time.Time) time.Duration {
	if a.After(b) {
		return a.Sub(b)
	}
	return b.Sub(a)
}

// SyncOptions는 단일 파일 또는 디렉터리 동기화 실행 옵션이다.
type SyncOptions struct {
	// Strategy는 전송 여부를 결정할 비교 전략이다. nil이면 AutoStrategy를 사용한다.
	Strategy CompareStrategy
	// PartSize는 멀티파트 업로드 및 멀티파트 ETag 계산 파트 크기다.
	PartSize int64
	// Concurrency는 디렉터리 동기화 시 병렬 워커 수다. 기본값은 4다.
	Concurrency int
	// DryRun이 true면 실제 업로드·다운로드·삭제 없이 계획만 이벤트로 보고한다.
	DryRun bool
	// DeleteExtra가 true면 소스에 없는 대상 파일/객체를 삭제한다.
	DeleteExtra bool
	// Force가 true면 비교를 생략하고 모든 파일을 다시 전송한다.
	Force bool
	// Filter는 prefix/suffix/glob/keys 기반 부분 동기화 조건이다.
	Filter Filter
	// OnEvent는 각 파일 처리 결과를 즉시 전달받는 선택 콜백이다.
	OnEvent func(SyncEvent)
}

func (o *SyncOptions) normalize() {
	if o.Strategy == nil {
		o.Strategy = AutoStrategy{}
	}
	if o.PartSize <= 0 {
		o.PartSize = DefaultPartSize
	}
	if o.Concurrency <= 0 {
		o.Concurrency = 4
	}
}

// SyncEvent는 동기화 중 개별 파일에 대해 일어난 작업 결과를 기록한다.
type SyncEvent struct {
	// Action은 upload, download, skip, delete, error 중 하나다.
	Action string `json:"action"`
	Key    string `json:"key"`
	Size   int64  `json:"size"`
	// Reason은 Reason* 상수로 정의된 영문 사유 코드다.
	Reason string `json:"reason,omitempty"`
	// DryRun이 true면 실제 저장소 변경 없이 계획으로만 기록된 이벤트다.
	DryRun bool  `json:"dryRun,omitempty"`
	Err    error `json:"-"`
}

// SyncReport는 디렉터리 동기화 전체 결과 요약이다.
type SyncReport struct {
	Uploaded         int         `json:"uploaded"`
	Downloaded       int         `json:"downloaded"`
	Skipped          int         `json:"skipped"`
	Deleted          int         `json:"deleted"`
	Failed           int         `json:"failed"`
	BytesTransferred int64       `json:"bytesTransferred"`
	BytesSaved       int64       `json:"bytesSaved"`
	Events           []SyncEvent `json:"events,omitempty"`
}

func (r *SyncReport) record(ev SyncEvent) {
	r.Events = append(r.Events, ev)
	switch ev.Action {
	case "upload":
		r.Uploaded++
		r.BytesTransferred += ev.Size
	case "download":
		r.Downloaded++
		r.BytesTransferred += ev.Size
	case "skip":
		r.Skipped++
		r.BytesSaved += ev.Size
	case "delete":
		r.Deleted++
	case "error":
		r.Failed++
	}
}

// Syncer는 Store 위에서 체크섬/ETag 기반 최소 데이터 이동 동기화를 수행한다.
type Syncer struct {
	store Store
}

// NewSyncer는 지정한 Store로 Syncer를 생성한다.
func NewSyncer(store Store) *Syncer {
	return &Syncer{store: store}
}

// UploadFile은 단일 로컬 파일을 원격 키로 업로드하며, 이미 동일하면 건너뛴다.
func (s *Syncer) UploadFile(ctx context.Context, localPath, remoteKey string, opts SyncOptions) (SyncEvent, error) {
	opts.normalize()
	key, err := CleanKey(remoteKey)
	if err != nil {
		return SyncEvent{Action: "error", Key: remoteKey, Err: err}, err
	}

	fi, err := os.Stat(localPath)
	if err != nil {
		return SyncEvent{Action: "error", Key: key, Err: err}, err
	}
	local := LocalFileMeta{
		Path:    localPath,
		RelKey:  key,
		Size:    fi.Size(),
		ModTime: fi.ModTime(),
	}

	if opts.Strategy.NeedsLocalDigest() || !opts.DryRun {
		digests, dErr := ComputeFileDigests(localPath, opts.PartSize)
		if dErr != nil {
			return SyncEvent{Action: "error", Key: key, Size: local.Size, Err: dErr}, dErr
		}
		local.Digests = digests
		local.HasDigests = true
	}

	reason := ReasonForceTransfer
	if !opts.Force {
		remote, statErr := s.store.Stat(ctx, key)
		if statErr == nil {
			res := opts.Strategy.ShouldTransfer(local, remote)
			if res.Decision == DecisionSkip {
				return SyncEvent{Action: "skip", Key: key, Size: local.Size, Reason: res.Reason}, nil
			}
			reason = res.Reason
		} else if errors.Is(statErr, ErrNotFound) {
			reason = ReasonRemoteMissing
		} else {
			return SyncEvent{Action: "error", Key: key, Size: local.Size, Err: statErr}, statErr
		}
	}

	if opts.DryRun {
		return SyncEvent{Action: "upload", Key: key, Size: local.Size, Reason: reason, DryRun: true}, nil
	}

	f, err := os.Open(localPath)
	if err != nil {
		return SyncEvent{Action: "error", Key: key, Size: local.Size, Err: err}, err
	}
	defer f.Close()

	putOpts := PutOptions{
		ContentLength: local.Size,
		PartSize:      opts.PartSize,
		Concurrency:   opts.Concurrency,
		Metadata:      map[string]string{},
	}
	if local.HasDigests {
		if local.Digests.PartCount == 1 {
			putOpts.ContentMD5 = local.Digests.MD5
		}
		putOpts.ChecksumSHA256 = local.Digests.SHA256
		putOpts.Metadata[MetaKeySHA256] = local.Digests.SHA256
	}

	if _, err := s.store.Put(ctx, key, f, putOpts); err != nil {
		return SyncEvent{Action: "error", Key: key, Size: local.Size, Err: err}, err
	}
	return SyncEvent{Action: "upload", Key: key, Size: local.Size, Reason: reason}, nil
}

// DownloadFile은 단일 원격 객체를 로컬 경로로 내려받으며, 기존 파일이 동일하면 건너뛴다.
// 임시 파일에 먼저 저장해 체크섬을 검증한 뒤 원자적으로 교체하므로 손상된 데이터가 기존 파일을 덮어쓰지 않는다.
func (s *Syncer) DownloadFile(ctx context.Context, remoteKey, localPath string, opts SyncOptions) (SyncEvent, error) {
	opts.normalize()
	key, err := CleanKey(remoteKey)
	if err != nil {
		return SyncEvent{Action: "error", Key: remoteKey, Err: err}, err
	}

	remote, err := s.store.Stat(ctx, key)
	if err != nil {
		return SyncEvent{Action: "error", Key: key, Err: err}, err
	}

	reason := ReasonForceTransfer
	if !opts.Force {
		fi, statErr := os.Stat(localPath)
		if statErr == nil {
			local := LocalFileMeta{
				Path:    localPath,
				RelKey:  key,
				Size:    fi.Size(),
				ModTime: fi.ModTime(),
			}
			if opts.Strategy.NeedsLocalDigest() {
				digests, dErr := ComputeFileDigests(localPath, opts.PartSize)
				if dErr != nil {
					return SyncEvent{Action: "error", Key: key, Size: remote.Size, Err: dErr}, dErr
				}
				local.Digests = digests
				local.HasDigests = true
			}
			res := opts.Strategy.ShouldTransfer(local, remote)
			if res.Decision == DecisionSkip {
				return SyncEvent{Action: "skip", Key: key, Size: remote.Size, Reason: res.Reason}, nil
			}
			reason = res.Reason
		} else if errors.Is(statErr, os.ErrNotExist) {
			reason = ReasonLocalMissing
		} else {
			return SyncEvent{Action: "error", Key: key, Size: remote.Size, Err: statErr}, statErr
		}
	}

	if opts.DryRun {
		return SyncEvent{Action: "download", Key: key, Size: remote.Size, Reason: reason, DryRun: true}, nil
	}

	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		return SyncEvent{Action: "error", Key: key, Size: remote.Size, Err: err}, err
	}

	rc, getInfo, err := s.store.Get(ctx, key, GetOptions{RangeEnd: -1})
	if err != nil {
		return SyncEvent{Action: "error", Key: key, Size: remote.Size, Err: err}, err
	}
	defer rc.Close()

	// 동일 디렉터리에 임시 파일을 생성해야 같은 파일시스템에서 원자적 Rename이 가능하다.
	tmpFile, err := os.CreateTemp(filepath.Dir(localPath), ".oss-tmp-*")
	if err != nil {
		return SyncEvent{Action: "error", Key: key, Size: remote.Size, Err: err}, err
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}

	md5Hash := md5.New()
	shaHash := sha256.New()
	writer := io.MultiWriter(tmpFile, md5Hash, shaHash)
	written, err := io.Copy(writer, rc)
	if err != nil {
		cleanupTmp()
		return SyncEvent{Action: "error", Key: key, Size: remote.Size, Err: err}, err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return SyncEvent{Action: "error", Key: key, Size: remote.Size, Err: err}, err
	}

	actualMD5 := hex.EncodeToString(md5Hash.Sum(nil))
	actualSHA := hex.EncodeToString(shaHash.Sum(nil))

	// Get 응답 메타데이터에 정보가 더 풍부할 수 있으므로 우선 사용하고 없으면 Stat 정보를 쓴다.
	verifyInfo := remote
	if getInfo.ETag != "" {
		verifyInfo.ETag = getInfo.ETag
	}
	if remoteSHA256(getInfo) != "" {
		verifyInfo.Checksums.SHA256 = remoteSHA256(getInfo)
	}

	if expectedSHA := remoteSHA256(verifyInfo); expectedSHA != "" {
		if !strings.EqualFold(expectedSHA, actualSHA) {
			_ = os.Remove(tmpPath)
			mErr := fmt.Errorf("%w: key=%s expected_sha256=%s actual_sha256=%s", ErrChecksumMismatch, key, expectedSHA, actualSHA)
			return SyncEvent{Action: "error", Key: key, Size: written, Err: mErr}, mErr
		}
	} else if etag := CleanETag(verifyInfo.ETag); IsSinglePartMD5ETag(etag) {
		if etag != actualMD5 {
			_ = os.Remove(tmpPath)
			mErr := fmt.Errorf("%w: key=%s expected_etag=%s actual_md5=%s", ErrChecksumMismatch, key, etag, actualMD5)
			return SyncEvent{Action: "error", Key: key, Size: written, Err: mErr}, mErr
		}
	}

	if err := os.Rename(tmpPath, localPath); err != nil {
		_ = os.Remove(tmpPath)
		return SyncEvent{Action: "error", Key: key, Size: written, Err: err}, err
	}
	if !remote.ModTime.IsZero() {
		_ = os.Chtimes(localPath, remote.ModTime, remote.ModTime)
	}

	return SyncEvent{Action: "download", Key: key, Size: written, Reason: reason}, nil
}

// UploadDir은 로컬 디렉터리 전체(또는 Filter 조건에 맞는 일부 파일)를 원격 프리픽스로 증분 동기화한다.
func (s *Syncer) UploadDir(ctx context.Context, localDir, remotePrefix string, opts SyncOptions) (SyncReport, error) {
	opts.normalize()
	cf, err := opts.Filter.Compile()
	if err != nil {
		return SyncReport{}, err
	}
	prefix, err := CleanPrefix(remotePrefix)
	if err != nil {
		return SyncReport{}, err
	}
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}

	type uploadJob struct {
		local LocalFileMeta
		key   string
	}
	jobs := make([]uploadJob, 0)
	expectedKeys := make(map[string]struct{})
	remoteMap := make(map[string]ObjectInfo)

	if opts.Filter.HasKeys() {
		// 명시적 키 목록이 지정되면 전체 WalkDir/List 없이 지정된 파일만 Stat으로 조회한다.
		keys, kErr := normalizeSyncKeys(opts.Filter.Keys)
		if kErr != nil {
			return SyncReport{}, kErr
		}
		for _, relSlash := range keys {
			if !cf.Matches(relSlash) {
				continue
			}
			fullPath := filepath.Join(localDir, filepath.FromSlash(relSlash))
			fi, sErr := os.Stat(fullPath)
			if sErr != nil {
				return SyncReport{}, sErr
			}
			if fi.IsDir() {
				continue
			}
			key := prefix + relSlash
			expectedKeys[key] = struct{}{}
			jobs = append(jobs, uploadJob{
				local: LocalFileMeta{
					Path:    fullPath,
					RelKey:  relSlash,
					Size:    fi.Size(),
					ModTime: fi.ModTime(),
				},
				key: key,
			})
			if !opts.Force {
				if rObj, rErr := s.store.Stat(ctx, key); rErr == nil {
					remoteMap[key] = rObj
				} else if !errors.Is(rErr, ErrNotFound) {
					return SyncReport{}, rErr
				}
			}
		}
	} else {
		remoteMap, err = s.listByPrefixes(ctx, cf.QueryPrefixes(prefix))
		if err != nil {
			return SyncReport{}, err
		}

		walkErr := filepath.WalkDir(localDir, func(p string, d fs.DirEntry, wErr error) error {
			if wErr != nil {
				return wErr
			}
			rel, err := filepath.Rel(localDir, p)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			if d.IsDir() {
				if relSlash != "." && cf.ShouldSkipDir(relSlash) {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasPrefix(path.Base(relSlash), ".oss-tmp-") {
				return nil
			}
			if !cf.Matches(relSlash) {
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return err
			}
			key := prefix + relSlash
			expectedKeys[key] = struct{}{}
			jobs = append(jobs, uploadJob{
				local: LocalFileMeta{
					Path:    p,
					RelKey:  relSlash,
					Size:    fi.Size(),
					ModTime: fi.ModTime(),
				},
				key: key,
			})
			return nil
		})
		if walkErr != nil {
			return SyncReport{}, walkErr
		}
	}

	report := s.runWorkers(ctx, len(jobs), opts.Concurrency, opts.OnEvent, func(i int) SyncEvent {
		job := jobs[i]
		local := job.local
		if opts.Strategy.NeedsLocalDigest() || !opts.DryRun {
			digests, dErr := ComputeFileDigests(local.Path, opts.PartSize)
			if dErr != nil {
				return SyncEvent{Action: "error", Key: job.key, Size: local.Size, Err: dErr}
			}
			local.Digests = digests
			local.HasDigests = true
		}

		reason := ReasonRemoteMissing
		if opts.Force {
			reason = ReasonForceTransfer
		} else if remote, exists := remoteMap[job.key]; exists {
			res := opts.Strategy.ShouldTransfer(local, remote)
			if res.Decision == DecisionSkip {
				return SyncEvent{Action: "skip", Key: job.key, Size: local.Size, Reason: res.Reason}
			}
			reason = res.Reason
		}

		if opts.DryRun {
			return SyncEvent{Action: "upload", Key: job.key, Size: local.Size, Reason: reason, DryRun: true}
		}

		f, err := os.Open(local.Path)
		if err != nil {
			return SyncEvent{Action: "error", Key: job.key, Size: local.Size, Err: err}
		}
		defer f.Close()

		putOpts := PutOptions{
			ContentLength: local.Size,
			PartSize:      opts.PartSize,
			Concurrency:   1,
			Metadata:      map[string]string{},
		}
		if local.HasDigests {
			if local.Digests.PartCount == 1 {
				putOpts.ContentMD5 = local.Digests.MD5
			}
			putOpts.ChecksumSHA256 = local.Digests.SHA256
			putOpts.Metadata[MetaKeySHA256] = local.Digests.SHA256
		}
		if _, err := s.store.Put(ctx, job.key, f, putOpts); err != nil {
			return SyncEvent{Action: "error", Key: job.key, Size: local.Size, Err: err}
		}
		return SyncEvent{Action: "upload", Key: job.key, Size: local.Size, Reason: reason}
	})

	if opts.DeleteExtra && !opts.Filter.HasKeys() {
		extras := make([]string, 0)
		for k := range remoteMap {
			rel := strings.TrimPrefix(k, prefix)
			// 필터가 활성화된 경우 필터 범위 밖 원격 객체는 삭제하지 않는다.
			if opts.Filter.HasPatterns() && !cf.Matches(rel) {
				continue
			}
			if _, ok := expectedKeys[k]; !ok {
				extras = append(extras, k)
			}
		}
		sort.Strings(extras)
		if opts.DryRun {
			for _, k := range extras {
				ev := SyncEvent{Action: "delete", Key: k, Size: remoteMap[k].Size, Reason: ReasonRemoteExtra, DryRun: true}
				report.record(ev)
				if opts.OnEvent != nil {
					opts.OnEvent(ev)
				}
			}
		} else if len(extras) > 0 {
			s.deleteRemoteExtras(ctx, extras, remoteMap, &report, opts.OnEvent)
		}
	}

	return report, reportFirstError(report)
}

func (s *Syncer) deleteRemoteExtras(ctx context.Context, extras []string, remoteMap map[string]ObjectInfo, report *SyncReport, onEvent func(SyncEvent)) {
	if bd, ok := AsBatchDeleter(s.store); ok {
		delErrs, err := bd.DeleteBatch(ctx, extras)
		if err == nil {
			errMap := make(map[string]error, len(delErrs))
			for _, de := range delErrs {
				errMap[de.Key] = de.Err
			}
			for _, k := range extras {
				if kErr, failed := errMap[k]; failed {
					ev := SyncEvent{Action: "error", Key: k, Size: remoteMap[k].Size, Err: kErr}
					report.record(ev)
					if onEvent != nil {
						onEvent(ev)
					}
				} else {
					ev := SyncEvent{Action: "delete", Key: k, Size: remoteMap[k].Size, Reason: ReasonRemoteExtra}
					report.record(ev)
					if onEvent != nil {
						onEvent(ev)
					}
				}
			}
			return
		}
	}

	for _, k := range extras {
		if err := s.store.Delete(ctx, k); err != nil {
			ev := SyncEvent{Action: "error", Key: k, Size: remoteMap[k].Size, Err: err}
			report.record(ev)
			if onEvent != nil {
				onEvent(ev)
			}
		} else {
			ev := SyncEvent{Action: "delete", Key: k, Size: remoteMap[k].Size, Reason: ReasonRemoteExtra}
			report.record(ev)
			if onEvent != nil {
				onEvent(ev)
			}
		}
	}
}

// DownloadDir은 원격 프리픽스 아래 객체(또는 Filter 조건에 맞는 일부 객체)를 로컬 디렉터리로 증분 동기화한다.
func (s *Syncer) DownloadDir(ctx context.Context, remotePrefix, localDir string, opts SyncOptions) (SyncReport, error) {
	opts.normalize()
	cf, err := opts.Filter.Compile()
	if err != nil {
		return SyncReport{}, err
	}
	prefix, err := CleanPrefix(remotePrefix)
	if err != nil {
		return SyncReport{}, err
	}
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}

	keys := make([]string, 0)
	if opts.Filter.HasKeys() {
		normKeys, kErr := normalizeSyncKeys(opts.Filter.Keys)
		if kErr != nil {
			return SyncReport{}, kErr
		}
		for _, k := range normKeys {
			rel := k
			fullKey := k
			if prefix != "" {
				if strings.HasPrefix(k, prefix) {
					rel = strings.TrimPrefix(k, prefix)
				} else {
					fullKey = prefix + k
				}
			}
			if !cf.Matches(rel) {
				continue
			}
			keys = append(keys, fullKey)
		}
	} else {
		remoteMap, lErr := s.listByPrefixes(ctx, cf.QueryPrefixes(prefix))
		if lErr != nil {
			return SyncReport{}, lErr
		}
		for k := range remoteMap {
			rel := strings.TrimPrefix(k, prefix)
			if !cf.Matches(rel) {
				continue
			}
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	expectedLocal := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		rel := strings.TrimPrefix(k, prefix)
		if rel == "" {
			continue
		}
		expectedLocal[filepath.Clean(filepath.Join(localDir, filepath.FromSlash(rel)))] = struct{}{}
	}

	report := s.runWorkers(ctx, len(keys), opts.Concurrency, opts.OnEvent, func(i int) SyncEvent {
		key := keys[i]
		rel := strings.TrimPrefix(key, prefix)
		if rel == "" {
			return SyncEvent{Action: "skip", Key: key, Reason: ReasonEmptyRelativePath}
		}
		localPath := filepath.Join(localDir, filepath.FromSlash(rel))
		ev, _ := s.DownloadFile(ctx, key, localPath, opts)
		return ev
	})

	if opts.DeleteExtra && !opts.Filter.HasKeys() {
		extras := make([]string, 0)
		_ = filepath.WalkDir(localDir, func(p string, d fs.DirEntry, wErr error) error {
			if wErr != nil || d.IsDir() {
				return nil
			}
			if strings.HasPrefix(d.Name(), ".oss-tmp-") {
				return nil
			}
			rel, rErr := filepath.Rel(localDir, p)
			if rErr != nil {
				return nil
			}
			relSlash := filepath.ToSlash(rel)
			// 필터가 활성화된 경우 필터 범위 밖 로컬 파일은 삭제하지 않는다.
			if opts.Filter.HasPatterns() && !cf.Matches(relSlash) {
				return nil
			}
			cleaned := filepath.Clean(p)
			if _, ok := expectedLocal[cleaned]; !ok {
				extras = append(extras, cleaned)
			}
			return nil
		})
		sort.Strings(extras)
		for _, p := range extras {
			rel, _ := filepath.Rel(localDir, p)
			relKey := filepath.ToSlash(rel)
			if opts.DryRun {
				ev := SyncEvent{Action: "delete", Key: relKey, Reason: ReasonLocalExtra, DryRun: true}
				report.record(ev)
				if opts.OnEvent != nil {
					opts.OnEvent(ev)
				}
				continue
			}
			if err := os.Remove(p); err != nil {
				ev := SyncEvent{Action: "error", Key: relKey, Err: err}
				report.record(ev)
				if opts.OnEvent != nil {
					opts.OnEvent(ev)
				}
			} else {
				ev := SyncEvent{Action: "delete", Key: relKey, Reason: ReasonLocalExtra}
				report.record(ev)
				if opts.OnEvent != nil {
					opts.OnEvent(ev)
				}
			}
		}
	}

	return report, reportFirstError(report)
}

func (s *Syncer) listByPrefixes(ctx context.Context, prefixes []string) (map[string]ObjectInfo, error) {
	result := make(map[string]ObjectInfo)
	for _, p := range prefixes {
		part, err := s.listAll(ctx, p)
		if err != nil {
			return nil, err
		}
		for k, obj := range part {
			result[k] = obj
		}
	}
	return result, nil
}

func normalizeSyncKeys(rawKeys []string) ([]string, error) {
	seen := make(map[string]struct{}, len(rawKeys))
	out := make([]string, 0, len(rawKeys))
	for _, raw := range rawKeys {
		clean, err := CleanKey(raw)
		if err != nil {
			return nil, err
		}
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	sort.Strings(out)
	return out, nil
}

func (s *Syncer) listAll(ctx context.Context, prefix string) (map[string]ObjectInfo, error) {
	result := make(map[string]ObjectInfo)
	cursor := ""
	for {
		page, err := s.store.List(ctx, ListOptions{
			Prefix:    prefix,
			Recursive: true,
			Cursor:    cursor,
		})
		if err != nil {
			return nil, err
		}
		for _, obj := range page.Objects {
			if !obj.IsDir {
				result[obj.Key] = obj
			}
		}
		if !page.IsTruncated || page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	return result, nil
}

func (s *Syncer) runWorkers(ctx context.Context, count, concurrency int, onEvent func(SyncEvent), work func(idx int) SyncEvent) SyncReport {
	var report SyncReport
	if count == 0 {
		return report
	}
	if concurrency > count {
		concurrency = count
	}

	jobs := make(chan int, count)
	for i := 0; i < count; i++ {
		jobs <- i
	}
	close(jobs)

	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	for w := 0; w < concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if ctx.Err() != nil {
					ev := SyncEvent{Action: "error", Err: ctx.Err()}
					mu.Lock()
					report.record(ev)
					if onEvent != nil {
						onEvent(ev)
					}
					mu.Unlock()
					continue
				}
				ev := work(idx)
				mu.Lock()
				report.record(ev)
				if onEvent != nil {
					onEvent(ev)
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return report
}

func reportFirstError(report SyncReport) error {
	for _, ev := range report.Events {
		if ev.Action == "error" && ev.Err != nil {
			return ev.Err
		}
	}
	return nil
}

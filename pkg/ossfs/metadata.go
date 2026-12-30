package ossfs

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	utf8MetaPrefix        = "oss-utf8:"
	azureEncodedKeyPrefix = "ossk_"
	azureMetaKeySHA256    = "oss_sha256"
)

// SystemMetadata는 변경 가능한 1계층 HTTP 표준 시스템 헤더 묶음이다.
type SystemMetadata struct {
	ContentType        string     `json:"contentType,omitempty"`
	CacheControl       string     `json:"cacheControl,omitempty"`
	ContentDisposition string     `json:"contentDisposition,omitempty"`
	ContentEncoding    string     `json:"contentEncoding,omitempty"`
	ContentLanguage    string     `json:"contentLanguage,omitempty"`
	Expires            *time.Time `json:"expires,omitempty"`
}

// IsZero는 모든 HTTP 시스템 메타데이터 필드가 비어 있는지 반환한다.
func (s SystemMetadata) IsZero() bool {
	return s.ContentType == "" &&
		s.CacheControl == "" &&
		s.ContentDisposition == "" &&
		s.ContentEncoding == "" &&
		s.ContentLanguage == "" &&
		s.Expires == nil
}

// Clone은 Expires 포인터까지 복사한 독립 SystemMetadata 사본을 반환한다.
func (s SystemMetadata) Clone() SystemMetadata {
	cp := s
	if s.Expires != nil {
		t := *s.Expires
		cp.Expires = &t
	}
	return cp
}

// ResolveSystemMetadata는 기존 ContentType 필드와 System 구조체를 병합한다.
// sys.ContentType이 비어 있을 때만 legacy contentType 값을 채운다.
func ResolveSystemMetadata(contentType string, sys SystemMetadata) SystemMetadata {
	out := sys.Clone()
	if out.ContentType == "" && contentType != "" {
		out.ContentType = contentType
	}
	return out
}

// MetadataMode는 크로스 CSP 이전 시 메타데이터 호환성 및 한도 초과 처리 정책이다.
type MetadataMode string

const (
	// MetadataModeBestEffort는 미지원 필드·초과 항목을 안전하게 생략하고 경고를 반환하는 기본 모드다.
	MetadataModeBestEffort MetadataMode = "best-effort"
	// MetadataModeStrict는 미지원 필드·잘못된 키·용량 초과가 하나라도 있으면 즉시 오류를 반환한다.
	MetadataModeStrict MetadataMode = "strict"
	// MetadataModeSkip은 ContentType을 제외한 시스템·사용자 메타데이터를 복사하지 않는다.
	MetadataModeSkip MetadataMode = "skip"
)

// ParseMetadataMode는 문자열을 MetadataMode로 파싱한다. 빈 문자열은 best-effort를 반환한다.
func ParseMetadataMode(s string) (MetadataMode, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", string(MetadataModeBestEffort):
		return MetadataModeBestEffort, nil
	case string(MetadataModeStrict):
		return MetadataModeStrict, nil
	case string(MetadataModeSkip):
		return MetadataModeSkip, nil
	default:
		return "", fmt.Errorf("%w: unknown metadata mode %q (valid: best-effort, strict, skip)", ErrMetadataInvalid, s)
	}
}

// IsInternalMetaKey는 사용자에게 노출되지 않아야 하는 내부 예약 키 여부를 반환한다.
func IsInternalMetaKey(key string) bool {
	norm := strings.ToLower(strings.TrimSpace(key))
	return norm == MetaKeySHA256 || strings.HasPrefix(norm, InternalMetaPrefix)
}

// SplitMetadata는 원시 메타데이터 맵을 사용자 키와 내부 예약 키로 분리한다.
// 모든 키는 소문자·공백 제거로 정규화한다.
func SplitMetadata(raw map[string]string) (user map[string]string, internal map[string]string) {
	if len(raw) == 0 {
		return nil, nil
	}
	for k, v := range raw {
		norm := strings.ToLower(strings.TrimSpace(k))
		if norm == "" {
			continue
		}
		if IsInternalMetaKey(norm) {
			if internal == nil {
				internal = make(map[string]string)
			}
			internal[norm] = v
			continue
		}
		if user == nil {
			user = make(map[string]string)
		}
		user[norm] = v
	}
	return user, internal
}

// FilterUserMetadata는 내부 예약 키를 제외한 정규화된 사용자 메타데이터 사본을 반환한다.
func FilterUserMetadata(src map[string]string) map[string]string {
	user, _ := SplitMetadata(src)
	return user
}

// EncodeMetadataValue는 출력 가능 ASCII가 아니거나 접두어가 충돌하는 메타데이터 값을 가역 인코딩한다.
func EncodeMetadataValue(v string) string {
	if isPrintableASCII(v) && !strings.HasPrefix(v, utf8MetaPrefix) {
		return v
	}
	return utf8MetaPrefix + url.PathEscape(v)
}

// DecodeMetadataValue는 EncodeMetadataValue로 인코딩된 값을 원문 UTF-8 문자열로 복원한다.
func DecodeMetadataValue(v string) string {
	if !strings.HasPrefix(v, utf8MetaPrefix) {
		return v
	}
	decoded, err := url.PathUnescape(strings.TrimPrefix(v, utf8MetaPrefix))
	if err != nil {
		return v
	}
	return decoded
}

func isPrintableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// EncodeAzureMetaKey는 Azure Blob 메타데이터 키 제약(C# 식별자)에 맞춰 키를 가역 변환한다.
// 이미 안전한 소문자 식별자(ossk_ 접두어 제외)는 Portal 가독성을 위해 원문을 유지한다.
func EncodeAzureMetaKey(key string) string {
	norm := strings.ToLower(strings.TrimSpace(key))
	if norm == "" {
		return ""
	}
	if norm == MetaKeySHA256 {
		return azureMetaKeySHA256
	}
	if isSafeAzureIdentifier(norm) && !strings.HasPrefix(norm, azureEncodedKeyPrefix) {
		return norm
	}

	var b strings.Builder
	b.Grow(len(azureEncodedKeyPrefix) + len(norm) + 4)
	b.WriteString(azureEncodedKeyPrefix)
	for i := 0; i < len(norm); i++ {
		c := norm[i]
		switch {
		case (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9'):
			b.WriteByte(c)
		case c == '-':
			b.WriteString("_h")
		case c == '_':
			b.WriteString("__")
		default:
			_, _ = fmt.Fprintf(&b, "_x%02x", c)
		}
	}
	return b.String()
}

// DecodeAzureMetaKey는 EncodeAzureMetaKey로 변환된 키를 원문 키로 복원한다.
// ossk_ 접두어가 없는 기존 블롭 키는 그대로 반환하며 oss_sha256은 oss-sha256으로 복원한다.
func DecodeAzureMetaKey(key string) string {
	norm := strings.ToLower(strings.TrimSpace(key))
	if norm == azureMetaKeySHA256 {
		return MetaKeySHA256
	}
	if !strings.HasPrefix(norm, azureEncodedKeyPrefix) {
		return norm
	}

	rest := strings.TrimPrefix(norm, azureEncodedKeyPrefix)
	var b strings.Builder
	b.Grow(len(rest))
	for i := 0; i < len(rest); i++ {
		if rest[i] == '_' && i+1 < len(rest) {
			next := rest[i+1]
			switch next {
			case 'h':
				b.WriteByte('-')
				i++
				continue
			case '_':
				b.WriteByte('_')
				i++
				continue
			case 'x':
				if i+3 < len(rest) {
					hi, ok1 := fromHexDigit(rest[i+2])
					lo, ok2 := fromHexDigit(rest[i+3])
					if ok1 && ok2 {
						b.WriteByte((hi << 4) | lo)
						i += 3
						continue
					}
				}
			}
		}
		b.WriteByte(rest[i])
	}
	return b.String()
}

func isSafeAzureIdentifier(s string) bool {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func fromHexDigit(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}

// MergeSystemMetadata는 기존 시스템 메타데이터에 패치를 병합하거나 전체 교체한다.
func MergeSystemMetadata(current, patch SystemMetadata, replace bool) SystemMetadata {
	if replace {
		return patch.Clone()
	}
	out := current.Clone()
	if patch.ContentType != "" {
		out.ContentType = patch.ContentType
	}
	if patch.CacheControl != "" {
		out.CacheControl = patch.CacheControl
	}
	if patch.ContentDisposition != "" {
		out.ContentDisposition = patch.ContentDisposition
	}
	if patch.ContentEncoding != "" {
		out.ContentEncoding = patch.ContentEncoding
	}
	if patch.ContentLanguage != "" {
		out.ContentLanguage = patch.ContentLanguage
	}
	if patch.Expires != nil {
		t := *patch.Expires
		out.Expires = &t
	}
	return out
}

// MergeUserMetadata는 기존 사용자 메타데이터와 패치/삭제 키를 반영해 새 맵을 반환한다.
// 내부 예약 키는 항상 제외한다.
func MergeUserMetadata(current, patch map[string]string, deleteKeys []string, replace bool) map[string]string {
	var out map[string]string
	if !replace {
		out = FilterUserMetadata(current)
	}
	for _, k := range deleteKeys {
		norm := strings.ToLower(strings.TrimSpace(k))
		if norm == "" || IsInternalMetaKey(norm) {
			continue
		}
		delete(out, norm)
	}
	for k, v := range patch {
		norm := strings.ToLower(strings.TrimSpace(k))
		if norm == "" || IsInternalMetaKey(norm) {
			continue
		}
		if out == nil {
			out = make(map[string]string)
		}
		out[norm] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ProviderMetadataLimits는 대상 CSP의 메타데이터 저장 제약이다.
type ProviderMetadataLimits struct {
	MaxUserMetaBytes int
	SupportsExpires  bool
	EncodesAzureKeys bool
	ASCIIValuesOnly  bool
}

// LimitsForDriver는 드라이버 이름에 해당하는 메타데이터 제약 기준을 반환한다.
func LimitsForDriver(driver string) ProviderMetadataLimits {
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case "s3", "s3-compat", "ibmcos":
		return ProviderMetadataLimits{
			MaxUserMetaBytes: 2048,
			SupportsExpires:  true,
			ASCIIValuesOnly:  true,
		}
	case "azblob":
		return ProviderMetadataLimits{
			MaxUserMetaBytes: 8192,
			SupportsExpires:  false,
			EncodesAzureKeys: true,
			ASCIIValuesOnly:  true,
		}
	case "gcs":
		return ProviderMetadataLimits{
			MaxUserMetaBytes: 8192,
			SupportsExpires:  false,
			ASCIIValuesOnly:  false,
		}
	case "oci":
		return ProviderMetadataLimits{
			MaxUserMetaBytes: 4096,
			SupportsExpires:  false,
			ASCIIValuesOnly:  true,
		}
	default:
		return ProviderMetadataLimits{
			MaxUserMetaBytes: 8192,
			SupportsExpires:  true,
			ASCIIValuesOnly:  false,
		}
	}
}

// PreparedMetadata는 대상 CSP 규칙과 MetadataMode에 따라 정리된 전송용 메타데이터다.
type PreparedMetadata struct {
	System   SystemMetadata
	Metadata map[string]string
	Warnings []string
}

// PrepareTransferMetadata는 대상 드라이버 제약과 mode에 따라 시스템·사용자 메타데이터를 검증·조정한다.
func PrepareTransferMetadata(dstDriver string, sys SystemMetadata, userMeta map[string]string, mode MetadataMode) (PreparedMetadata, error) {
	if mode == "" {
		mode = MetadataModeBestEffort
	}
	if mode != MetadataModeBestEffort && mode != MetadataModeStrict && mode != MetadataModeSkip {
		return PreparedMetadata{}, fmt.Errorf("%w: unknown metadata mode %q", ErrMetadataInvalid, mode)
	}

	if mode == MetadataModeSkip {
		return PreparedMetadata{
			System: SystemMetadata{ContentType: sys.ContentType},
		}, nil
	}

	limits := LimitsForDriver(dstDriver)
	out := PreparedMetadata{
		System: sys.Clone(),
	}

	if out.System.Expires != nil && !limits.SupportsExpires {
		if mode == MetadataModeStrict {
			return PreparedMetadata{}, fmt.Errorf("%w: provider %q does not support Expires header", ErrMetadataInvalid, dstDriver)
		}
		out.System.Expires = nil
		out.Warnings = append(out.Warnings, fmt.Sprintf("dropped unsupported Expires header for provider %s", dstDriver))
	}

	filtered := FilterUserMetadata(userMeta)
	if len(filtered) == 0 {
		return out, nil
	}

	keys := make([]string, 0, len(filtered))
	for k := range filtered {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	totalBytes := 0
	for _, k := range keys {
		if hasControlChar(k) {
			if mode == MetadataModeStrict {
				return PreparedMetadata{}, fmt.Errorf("%w: metadata key %q contains control characters", ErrMetadataInvalid, k)
			}
			out.Warnings = append(out.Warnings, fmt.Sprintf("dropped invalid metadata key %q", k))
			continue
		}

		v := filtered[k]
		wireKey := k
		if limits.EncodesAzureKeys {
			wireKey = EncodeAzureMetaKey(k)
		}
		wireVal := v
		if limits.ASCIIValuesOnly {
			wireVal = EncodeMetadataValue(v)
		} else if hasControlChar(v) {
			if mode == MetadataModeStrict {
				return PreparedMetadata{}, fmt.Errorf("%w: metadata value for %q contains control characters", ErrMetadataInvalid, k)
			}
			wireVal = EncodeMetadataValue(v)
		}

		entryBytes := len(wireKey) + len(wireVal)
		if limits.MaxUserMetaBytes > 0 && totalBytes+entryBytes > limits.MaxUserMetaBytes {
			if mode == MetadataModeStrict {
				return PreparedMetadata{}, fmt.Errorf("%w: user metadata size %d exceeds %s limit of %d bytes", ErrMetadataTooLarge, totalBytes+entryBytes, dstDriver, limits.MaxUserMetaBytes)
			}
			out.Warnings = append(out.Warnings, fmt.Sprintf("dropped metadata key %q due to %s size limit (%d bytes)", k, dstDriver, limits.MaxUserMetaBytes))
			continue
		}

		totalBytes += entryBytes
		if out.Metadata == nil {
			out.Metadata = make(map[string]string)
		}
		out.Metadata[k] = v
	}

	return out, nil
}

func hasControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

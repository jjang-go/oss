package ossfs

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
)

var (
	singleMD5Regex     = regexp.MustCompile(`^[0-9a-f]{32}$`)
	multipartETagRegex = regexp.MustCompile(`^([0-9a-f]{32})-([1-9][0-9]*)$`)
)

// CleanETag는 S3 응답 ETag 양끝의 큰따옴표와 공백을 제거하고 소문자로 정규화한다.
func CleanETag(etag string) string {
	cleaned := strings.TrimSpace(etag)
	cleaned = strings.Trim(cleaned, `"`)
	return strings.ToLower(cleaned)
}

// IsSinglePartMD5ETag는 ETag가 단일 파트 32자리 16진수 MD5 형식인지 판별한다.
func IsSinglePartMD5ETag(etag string) bool {
	return singleMD5Regex.MatchString(CleanETag(etag))
}

// ParseMultipartETag는 S3 멀티파트 ETag("<hex>-<partCount>")를 파싱한다.
func ParseMultipartETag(etag string) (md5Hex string, partCount int, ok bool) {
	m := multipartETagRegex.FindStringSubmatch(CleanETag(etag))
	if m == nil {
		return "", 0, false
	}
	n, err := strconv.Atoi(m[2])
	if err != nil {
		return "", 0, false
	}
	return m[1], n, true
}

// HexToBase64는 16진수 해시 문자열을 S3 헤더(Content-MD5, ChecksumSHA256)용 Base64로 변환한다.
func HexToBase64(hexStr string) (string, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(hexStr))
	if err != nil {
		return "", fmt.Errorf("decode hex hash: %w", err)
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}

// Base64ToHex는 S3 체크섬 헤더의 Base64 문자열을 소문자 16진수 문자열로 변환한다.
func Base64ToHex(b64 string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return "", fmt.Errorf("decode base64 hash: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

// FileDigests는 로컬 파일을 한 번 순회해 계산한 무결성 해시 모음이다.
type FileDigests struct {
	Size          int64  `json:"size"`
	MD5           string `json:"md5"`
	SHA256        string `json:"sha256"`
	MultipartETag string `json:"multipartETag,omitempty"`
	PartCount     int    `json:"partCount"`
	PartSize      int64  `json:"partSize"`
}

// ComputeFileDigests는 path의 파일을 스트리밍으로 한 번만 읽어 MD5, SHA-256을 계산하고,
// 파일 크기가 partSize를 초과하면 S3 멀티파트 ETag("<md5>-<partCount>")도 함께 계산한다.
func ComputeFileDigests(path string, partSize int64) (FileDigests, error) {
	if partSize <= 0 {
		partSize = DefaultPartSize
	}
	f, err := os.Open(path)
	if err != nil {
		return FileDigests{}, err
	}
	defer f.Close()

	fullMD5 := md5.New()
	fullSHA := sha256.New()
	partMD5 := md5.New()
	combinedMD5 := md5.New()

	var (
		totalSize    int64
		partWritten  int64
		partCount    int
		partBufBytes = make([]byte, 32*1024)
	)

	for {
		n, readErr := f.Read(partBufBytes)
		if n > 0 {
			chunk := partBufBytes[:n]
			totalSize += int64(n)
			fullMD5.Write(chunk)
			fullSHA.Write(chunk)

			// 현재 청크를 partSize 경계에 맞춰 파트별 MD5 해시에 반영한다.
			offset := 0
			for offset < len(chunk) {
				remain := partSize - partWritten
				take := int64(len(chunk) - offset)
				if take > remain {
					take = remain
				}
				partMD5.Write(chunk[offset : offset+int(take)])
				partWritten += take
				offset += int(take)

				if partWritten == partSize {
					combinedMD5.Write(partMD5.Sum(nil))
					partMD5.Reset()
					partWritten = 0
					partCount++
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return FileDigests{}, readErr
		}
	}

	if partWritten > 0 {
		combinedMD5.Write(partMD5.Sum(nil))
		partCount++
	}

	digests := FileDigests{
		Size:     totalSize,
		MD5:      hex.EncodeToString(fullMD5.Sum(nil)),
		SHA256:   hex.EncodeToString(fullSHA.Sum(nil)),
		PartSize: partSize,
	}
	if partCount > 1 {
		digests.MultipartETag = fmt.Sprintf("%s-%d", hex.EncodeToString(combinedMD5.Sum(nil)), partCount)
		digests.PartCount = partCount
	} else {
		digests.PartCount = 1
	}
	return digests, nil
}

// ComputeMultipartETag는 스트림을 partSize 단위로 나눠 S3 멀티파트 ETag를 계산한다.
// 단일 파트(partSize 이하)인 경우 일반 MD5 16진수 문자열과 partCount=1을 반환한다.
func ComputeMultipartETag(r io.Reader, partSize int64) (string, int, error) {
	if partSize <= 0 {
		partSize = DefaultPartSize
	}
	partMD5 := md5.New()
	combinedMD5 := md5.New()
	buf := make([]byte, 32*1024)

	var (
		partWritten int64
		partCount   int
		firstSum    []byte
	)

	for {
		n, readErr := r.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			offset := 0
			for offset < len(chunk) {
				remain := partSize - partWritten
				take := int64(len(chunk) - offset)
				if take > remain {
					take = remain
				}
				partMD5.Write(chunk[offset : offset+int(take)])
				partWritten += take
				offset += int(take)

				if partWritten == partSize {
					sum := partMD5.Sum(nil)
					if partCount == 0 {
						firstSum = sum
					}
					combinedMD5.Write(sum)
					partMD5.Reset()
					partWritten = 0
					partCount++
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return "", 0, readErr
		}
	}

	if partWritten > 0 || partCount == 0 {
		sum := partMD5.Sum(nil)
		if partCount == 0 {
			firstSum = sum
		}
		combinedMD5.Write(sum)
		partCount++
	}

	if partCount == 1 {
		return hex.EncodeToString(firstSum), 1, nil
	}
	return fmt.Sprintf("%s-%d", hex.EncodeToString(combinedMD5.Sum(nil)), partCount), partCount, nil
}

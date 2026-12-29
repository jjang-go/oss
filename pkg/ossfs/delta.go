package ossfs

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const (
	// MetaKeyChunkIndex는 S3 UploadPartCopy 델타 업로드를 위해 저장하는 내부 청크 해시 인덱스 키다.
	// InternalMetaPrefix("oss-internal-") 접두어를 사용하므로 사용자 ObjectInfo.Metadata에는 노출되지 않는다.
	MetaKeyChunkIndex = "oss-internal-chunks"
	// MaxChunkIndexBytes는 S3 2 KB 사용자 메타데이터 한도 안에서 다른 키들과 공존하기 위한 인덱스 길이 상한이다.
	MaxChunkIndexBytes = 1500
	chunkHashHexLen    = 16
)

// ChunkHash는 고정 파트 크기 기준 단일 청크의 위치와 해시 요약이다.
type ChunkHash struct {
	Offset int64
	Size   int64
	// SHA256은 충돌 위험이 극히 낮은 앞 16자리(64비트) 소문자 16진수 접두어다.
	SHA256 string
	MD5    string
}

// EncodeChunkIndex는 partSize와 청크 해시 목록을 간결한 문자열("<partSize>;<size>:<sha16>,...")로 직렬화한다.
// 결과가 MaxChunkIndexBytes를 초과하면 메타데이터 한도 초과를 피하기 위해 빈 문자열을 반환한다.
func EncodeChunkIndex(partSize int64, chunks []ChunkHash) string {
	if partSize <= 0 || len(chunks) == 0 {
		return ""
	}
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "%d;", partSize)
	for i, c := range chunks {
		if i > 0 {
			b.WriteByte(',')
		}
		sha := c.SHA256
		if len(sha) > chunkHashHexLen {
			sha = sha[:chunkHashHexLen]
		}
		_, _ = fmt.Fprintf(&b, "%d:%s", c.Size, strings.ToLower(sha))
	}
	encoded := b.String()
	if len(encoded) > MaxChunkIndexBytes {
		return ""
	}
	return encoded
}

// DecodeChunkIndex는 EncodeChunkIndex로 생성된 문자열을 파싱해 partSize와 청크 목록을 복원한다.
func DecodeChunkIndex(raw string) (partSize int64, chunks []ChunkHash, ok bool) {
	s := strings.TrimSpace(raw)
	semi := strings.IndexByte(s, ';')
	if semi <= 0 || semi+1 >= len(s) {
		return 0, nil, false
	}
	ps, err := strconv.ParseInt(s[:semi], 10, 64)
	if err != nil || ps <= 0 {
		return 0, nil, false
	}

	items := strings.Split(s[semi+1:], ",")
	out := make([]ChunkHash, 0, len(items))
	var offset int64
	for _, it := range items {
		colon := strings.IndexByte(it, ':')
		if colon <= 0 || colon+1 >= len(it) {
			return 0, nil, false
		}
		sz, err := strconv.ParseInt(it[:colon], 10, 64)
		if err != nil || sz < 0 {
			return 0, nil, false
		}
		sha := strings.ToLower(it[colon+1:])
		if len(sha) != chunkHashHexLen {
			return 0, nil, false
		}
		out = append(out, ChunkHash{
			Offset: offset,
			Size:   sz,
			SHA256: sha,
		})
		offset += sz
	}
	return ps, out, len(out) > 0
}

// ComputeReadSeekerChunks는 r을 처음부터 한 번 순회해 전체 SHA-256·MD5와 partSize 단위 청크 해시를 계산하고
// 읽기 포인터를 다시 0으로 되돌린다.
func ComputeReadSeekerChunks(r io.ReadSeeker, size, partSize int64) (fullSHA256, fullMD5 string, chunks []ChunkHash, err error) {
	if partSize <= 0 {
		partSize = DefaultPartSize
	}
	if _, err = r.Seek(0, io.SeekStart); err != nil {
		return "", "", nil, err
	}

	totalSHA := sha256.New()
	totalMD5 := md5.New()
	chunkSHA := sha256.New()
	chunkMD5 := md5.New()
	buf := make([]byte, 32*1024)

	var (
		offset       int64
		chunkWritten int64
	)

	flushChunk := func() {
		if chunkWritten == 0 {
			return
		}
		shaHex := hex.EncodeToString(chunkSHA.Sum(nil))
		chunks = append(chunks, ChunkHash{
			Offset: offset,
			Size:   chunkWritten,
			SHA256: shaHex[:chunkHashHexLen],
			MD5:    hex.EncodeToString(chunkMD5.Sum(nil)),
		})
		offset += chunkWritten
		chunkWritten = 0
		chunkSHA.Reset()
		chunkMD5.Reset()
	}

	for {
		n, rErr := r.Read(buf)
		if n > 0 {
			data := buf[:n]
			totalSHA.Write(data)
			totalMD5.Write(data)

			pos := 0
			for pos < len(data) {
				remain := partSize - chunkWritten
				take := int64(len(data) - pos)
				if take > remain {
					take = remain
				}
				slice := data[pos : pos+int(take)]
				chunkSHA.Write(slice)
				chunkMD5.Write(slice)
				chunkWritten += take
				pos += int(take)

				if chunkWritten == partSize {
					flushChunk()
				}
			}
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			return "", "", nil, rErr
		}
	}
	flushChunk()

	if size > 0 && offset != size {
		return "", "", nil, fmt.Errorf("%w: size mismatch expected=%d actual=%d", ErrChecksumMismatch, size, offset)
	}
	if _, err = r.Seek(0, io.SeekStart); err != nil {
		return "", "", nil, err
	}
	return hex.EncodeToString(totalSHA.Sum(nil)), hex.EncodeToString(totalMD5.Sum(nil)), chunks, nil
}

// ComputePrefixAndFullSHA256는 앞 prefixLen 바이트의 SHA-256과 전체 스트림 SHA-256을 단일 순회로 계산하고
// 읽기 포인터를 다시 0으로 되돌린다.
func ComputePrefixAndFullSHA256(r io.ReadSeeker, prefixLen, totalSize int64) (prefixSHA, fullSHA string, err error) {
	if _, err = r.Seek(0, io.SeekStart); err != nil {
		return "", "", err
	}
	prefixHash := sha256.New()
	fullHash := sha256.New()
	buf := make([]byte, 32*1024)

	var seen int64
	for {
		n, rErr := r.Read(buf)
		if n > 0 {
			data := buf[:n]
			fullHash.Write(data)
			if seen < prefixLen {
				take := prefixLen - seen
				if take > int64(len(data)) {
					take = int64(len(data))
				}
				prefixHash.Write(data[:take])
			}
			seen += int64(len(data))
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			return "", "", rErr
		}
	}
	if totalSize > 0 && seen != totalSize {
		return "", "", fmt.Errorf("%w: size mismatch expected=%d actual=%d", ErrChecksumMismatch, totalSize, seen)
	}
	if _, err = r.Seek(0, io.SeekStart); err != nil {
		return "", "", err
	}
	return hex.EncodeToString(prefixHash.Sum(nil)), hex.EncodeToString(fullHash.Sum(nil)), nil
}

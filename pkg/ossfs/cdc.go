package ossfs

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"math/bits"
	"strconv"
	"strings"
)

// ChunkingMode는 델타 업로드 시 청크 경계를 나누는 방식이다.
type ChunkingMode string

const (
	// ChunkingFixed는 고정 크기 청크 분할(기본값, Phase 11 하위 호환)이다.
	ChunkingFixed ChunkingMode = "fixed"
	// ChunkingCDC는 Normalized FastCDC 기반 가변 청크 분할이다.
	ChunkingCDC ChunkingMode = "cdc"
)

const (
	defaultCDCMinSize int64 = 256 * 1024
	defaultCDCAvgSize int64 = 1 * 1024 * 1024
	defaultCDCMaxSize int64 = 4 * 1024 * 1024
	cdcWindowBytes    int64 = 64
)

var fastCDCGearTable [256]uint64

func init() {
	// 플랫폼·실행 환경과 무관하게 동일한 FastCDC 경계를 보장하는 고정 시드 Gear 테이블을 생성한다.
	for i := 0; i < 256; i++ {
		var seed [8]byte
		binary.LittleEndian.PutUint64(seed[:], uint64(i)+0x9e3779b97f4a7c15)
		sum := sha256.Sum256(seed[:])
		fastCDCGearTable[i] = binary.LittleEndian.Uint64(sum[:8])
	}
}

// ParseChunkingMode는 문자열을 ChunkingMode로 파싱한다. 빈 문자열은 fixed를 반환한다.
func ParseChunkingMode(s string) (ChunkingMode, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", string(ChunkingFixed):
		return ChunkingFixed, nil
	case string(ChunkingCDC):
		return ChunkingCDC, nil
	default:
		return "", fmt.Errorf("ossfs: unknown chunking mode %q (valid: fixed, cdc)", s)
	}
}

// CDCConfig는 Normalized FastCDC 분할의 최소·평균·최대 청크 크기 설정이다.
type CDCConfig struct {
	MinSize int64 `json:"minSize,omitempty"`
	AvgSize int64 `json:"avgSize,omitempty"`
	MaxSize int64 `json:"maxSize,omitempty"`
}

// Normalize는 minAllowed(예: S3 최소 파트 크기 5 MiB) 제약을 반영해 안전한 CDCConfig를 반환한다.
func (c CDCConfig) Normalize(minAllowed int64) CDCConfig {
	out := c
	if out.MinSize == 0 && out.AvgSize == 0 && out.MaxSize == 0 {
		if minAllowed >= MinPartSize {
			out.MinSize = minAllowed
			out.AvgSize = minAllowed + 1024*1024
			out.MaxSize = minAllowed + 3*1024*1024
		} else {
			out.MinSize = defaultCDCMinSize
			out.AvgSize = defaultCDCAvgSize
			out.MaxSize = defaultCDCMaxSize
		}
	}
	if out.MinSize < minAllowed {
		out.MinSize = minAllowed
	}
	if out.MinSize < cdcWindowBytes {
		out.MinSize = cdcWindowBytes
	}
	if out.AvgSize <= out.MinSize {
		out.AvgSize = out.MinSize + max(out.MinSize/2, 1024)
	}
	if out.MaxSize < out.AvgSize {
		out.MaxSize = out.MinSize + 2*(out.AvgSize-out.MinSize)
	}
	return out
}

func fastCDCMasks(cfg CDCConfig) (maskS, maskL uint64) {
	window := cfg.AvgSize - cfg.MinSize
	if window < 256 {
		window = 256
	}
	b := bits.Len64(uint64(window)) - 1
	if b < 8 {
		b = 8
	}
	if b > 24 {
		b = 24
	}
	sBits := b + 1
	if sBits > 30 {
		sBits = 30
	}
	lBits := b - 1
	if lBits < 6 {
		lBits = 6
	}
	// 상위 비트를 검사해야 (fp<<1)+gear[b]의 64바이트 롤링 지문만으로 경계가 재동기화된다.
	maskS = (^uint64(0)) << (64 - sBits)
	maskL = (^uint64(0)) << (64 - lBits)
	return maskS, maskL
}

// ComputeCDCChunks는 r을 단일 순회해 Normalized FastCDC 가변 청크 목록과 전체 SHA-256·MD5를 계산하고
// 읽기 포인터를 오프셋 0으로 되돌린다.
func ComputeCDCChunks(r io.ReadSeeker, size int64, cfg CDCConfig) (fullSHA256, fullMD5 string, chunks []ChunkHash, err error) {
	cfg = cfg.Normalize(0)
	maskS, maskL := fastCDCMasks(cfg)

	if _, err = r.Seek(0, io.SeekStart); err != nil {
		return "", "", nil, err
	}

	totalSHA := sha256.New()
	totalMD5 := md5.New()
	chunkSHA := sha256.New()
	chunkMD5 := md5.New()
	buf := make([]byte, 32*1024)

	var (
		chunkOffset int64
		chunkLen    int64
		fp          uint64
		hashStart   = cfg.MinSize - cdcWindowBytes
	)
	if hashStart < 0 {
		hashStart = 0
	}

	flush := func() {
		if chunkLen == 0 {
			return
		}
		shaHex := hex.EncodeToString(chunkSHA.Sum(nil))
		chunks = append(chunks, ChunkHash{
			Offset: chunkOffset,
			Size:   chunkLen,
			SHA256: shaHex[:chunkHashHexLen],
			MD5:    hex.EncodeToString(chunkMD5.Sum(nil)),
		})
		chunkOffset += chunkLen
		chunkLen = 0
		fp = 0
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
				// MinSize - 64 이전 구간은 지문 계산 없이 한꺼번에 해시에 반영해 속도를 높인다.
				if chunkLen < hashStart {
					take := hashStart - chunkLen
					if take > int64(len(data)-pos) {
						take = int64(len(data) - pos)
					}
					slice := data[pos : pos+int(take)]
					chunkSHA.Write(slice)
					chunkMD5.Write(slice)
					chunkLen += take
					pos += int(take)
					continue
				}

				// 지문 워밍업 구간([MinSize-64, MinSize))은 경계 절단 없이 fp만 갱신한다.
				if chunkLen < cfg.MinSize {
					take := cfg.MinSize - chunkLen
					if take > int64(len(data)-pos) {
						take = int64(len(data) - pos)
					}
					slice := data[pos : pos+int(take)]
					chunkSHA.Write(slice)
					chunkMD5.Write(slice)
					for _, b := range slice {
						fp = (fp << 1) + fastCDCGearTable[b]
					}
					chunkLen += take
					pos += int(take)
					continue
				}

				// 경계 탐색 구간([MinSize, MaxSize])
				segStart := pos
				cut := false
				limit := cfg.MaxSize - chunkLen
				avail := int64(len(data) - pos)
				if avail < limit {
					limit = avail
				}
				for i := int64(0); i < limit; i++ {
					b := data[pos]
					pos++
					chunkLen++
					fp = (fp << 1) + fastCDCGearTable[b]
					if chunkLen < cfg.AvgSize {
						if fp&maskS == 0 {
							cut = true
							break
						}
					} else if fp&maskL == 0 {
						cut = true
						break
					}
				}
				slice := data[segStart:pos]
				chunkSHA.Write(slice)
				chunkMD5.Write(slice)
				if cut || chunkLen >= cfg.MaxSize {
					flush()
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
	flush()

	if size > 0 && chunkOffset != size {
		return "", "", nil, fmt.Errorf("%w: size mismatch expected=%d actual=%d", ErrChecksumMismatch, size, chunkOffset)
	}
	if _, err = r.Seek(0, io.SeekStart); err != nil {
		return "", "", nil, err
	}
	return hex.EncodeToString(totalSHA.Sum(nil)), hex.EncodeToString(totalMD5.Sum(nil)), chunks, nil
}

// ChunkIndex는 고정(v1) 및 FastCDC(v2) 청크 메타데이터 인덱스를 통합 표현한다.
type ChunkIndex struct {
	Mode     ChunkingMode
	PartSize int64
	CDC      CDCConfig
	Chunks   []ChunkHash
}

// SameConfig는 두 청크 인덱스가 동일한 분할 모드·설정을 사용하는지 비교한다.
func (ci ChunkIndex) SameConfig(other ChunkIndex) bool {
	if ci.Mode != other.Mode {
		return false
	}
	if ci.Mode == ChunkingCDC {
		return ci.CDC == other.CDC
	}
	return ci.PartSize == other.PartSize
}

// EncodeChunkIndexV2는 Fixed(하위 호환 포맷) 또는 CDC 포맷으로 청크 인덱스를 직렬화한다.
// MaxChunkIndexBytes를 초과하면 빈 문자열을 반환한다.
func EncodeChunkIndexV2(idx ChunkIndex) string {
	if len(idx.Chunks) == 0 {
		return ""
	}
	if idx.Mode != ChunkingCDC {
		return EncodeChunkIndex(idx.PartSize, idx.Chunks)
	}
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "cdc:%d:%d:%d;", idx.CDC.MinSize, idx.CDC.AvgSize, idx.CDC.MaxSize)
	for i, c := range idx.Chunks {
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

// DecodeChunkIndexV2는 고정 청크(v1)와 CDC(v2) 인덱스를 모두 파싱한다.
func DecodeChunkIndexV2(raw string) (ChunkIndex, bool) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "cdc:") {
		ps, chunks, ok := DecodeChunkIndex(s)
		if !ok {
			return ChunkIndex{}, false
		}
		return ChunkIndex{
			Mode:     ChunkingFixed,
			PartSize: ps,
			Chunks:   chunks,
		}, true
	}

	semi := strings.IndexByte(s, ';')
	if semi <= 4 || semi+1 >= len(s) {
		return ChunkIndex{}, false
	}
	hdr := strings.Split(strings.TrimPrefix(s[:semi], "cdc:"), ":")
	if len(hdr) != 3 {
		return ChunkIndex{}, false
	}
	minSz, err1 := strconv.ParseInt(hdr[0], 10, 64)
	avgSz, err2 := strconv.ParseInt(hdr[1], 10, 64)
	maxSz, err3 := strconv.ParseInt(hdr[2], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || minSz <= 0 || avgSz <= minSz || maxSz < avgSz {
		return ChunkIndex{}, false
	}

	items := strings.Split(s[semi+1:], ",")
	out := make([]ChunkHash, 0, len(items))
	var offset int64
	for _, it := range items {
		colon := strings.IndexByte(it, ':')
		if colon <= 0 || colon+1 >= len(it) {
			return ChunkIndex{}, false
		}
		sz, err := strconv.ParseInt(it[:colon], 10, 64)
		if err != nil || sz < 0 {
			return ChunkIndex{}, false
		}
		sha := strings.ToLower(it[colon+1:])
		if len(sha) != chunkHashHexLen {
			return ChunkIndex{}, false
		}
		out = append(out, ChunkHash{
			Offset: offset,
			Size:   sz,
			SHA256: sha,
		})
		offset += sz
	}
	return ChunkIndex{
		Mode: ChunkingCDC,
		CDC: CDCConfig{
			MinSize: minSz,
			AvgSize: avgSz,
			MaxSize: maxSz,
		},
		Chunks: out,
	}, len(out) > 0
}

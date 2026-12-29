package ossfs_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/memory"
)

func makePseudoRandomData(seed uint64, size int) []byte {
	out := make([]byte, size)
	x := seed
	for i := 0; i < size; i += 8 {
		x += 0x9e3779b97f4a7c15
		z := x
		z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
		z = (z ^ (z >> 27)) * 0x94d049bb133111eb
		z = z ^ (z >> 31)
		var b [8]byte
		binary.LittleEndian.PutUint64(b[:], z)
		copy(out[i:], b[:])
	}
	return out
}

func reusedRatio(orig, modified []ossfs.ChunkHash) (reusedBytes, totalBytes int64) {
	type key struct {
		size int64
		sha  string
	}
	have := make(map[key]struct{}, len(orig))
	for _, c := range orig {
		have[key{c.Size, c.SHA256}] = struct{}{}
	}
	for _, c := range modified {
		totalBytes += c.Size
		if _, ok := have[key{c.Size, c.SHA256}]; ok {
			reusedBytes += c.Size
		}
	}
	return reusedBytes, totalBytes
}

func TestFastCDCBoundaryStability(t *testing.T) {
	const size = 8 * 1024 * 1024 // 8 MiB
	cfg := ossfs.CDCConfig{MinSize: 64 * 1024, AvgSize: 256 * 1024, MaxSize: 1024 * 1024}
	orig := makePseudoRandomData(42, size)

	_, _, origChunks, err := ossfs.ComputeCDCChunks(bytes.NewReader(orig), int64(len(orig)), cfg)
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range origChunks {
		if i < len(origChunks)-1 && (c.Size < cfg.MinSize || c.Size > cfg.MaxSize) {
			t.Fatalf("chunk %d size %d out of [%d, %d]", i, c.Size, cfg.MinSize, cfg.MaxSize)
		}
	}

	// 1바이트 삽입
	ins1 := append([]byte{0xAA}, orig...)
	_, _, c1, err := ossfs.ComputeCDCChunks(bytes.NewReader(ins1), int64(len(ins1)), cfg)
	if err != nil {
		t.Fatal(err)
	}
	r1, tot1 := reusedRatio(origChunks, c1)
	if float64(r1)/float64(tot1) < 0.70 {
		t.Fatalf("1-byte insert reuse too low: %d/%d (%.1f%%)", r1, tot1, 100*float64(r1)/float64(tot1))
	}

	// 137바이트 삽입
	ins137 := append(bytes.Repeat([]byte{0x5A}, 137), orig...)
	_, _, c137, err := ossfs.ComputeCDCChunks(bytes.NewReader(ins137), int64(len(ins137)), cfg)
	if err != nil {
		t.Fatal(err)
	}
	r137, tot137 := reusedRatio(origChunks, c137)
	if float64(r137)/float64(tot137) < 0.70 {
		t.Fatalf("137-byte insert reuse too low: %d/%d (%.1f%%)", r137, tot137, 100*float64(r137)/float64(tot137))
	}

	// 4096바이트 삭제
	del4k := orig[4096:]
	_, _, cDel, err := ossfs.ComputeCDCChunks(bytes.NewReader(del4k), int64(len(del4k)), cfg)
	if err != nil {
		t.Fatal(err)
	}
	rDel, totDel := reusedRatio(origChunks, cDel)
	if float64(rDel)/float64(totDel) < 0.70 {
		t.Fatalf("4KiB delete reuse too low: %d/%d (%.1f%%)", rDel, totDel, 100*float64(rDel)/float64(totDel))
	}

	// S3 최소 파트 크기(5 MiB) 제약 준수 확인
	s3Cfg := ossfs.CDCConfig{}.Normalize(ossfs.MinPartSize)
	big := makePseudoRandomData(99, 28*1024*1024)
	_, _, s3Chunks, err := ossfs.ComputeCDCChunks(bytes.NewReader(big), int64(len(big)), s3Cfg)
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range s3Chunks {
		if i < len(s3Chunks)-1 && c.Size < ossfs.MinPartSize {
			t.Fatalf("S3 CDC chunk %d size %d < MinPartSize %d", i, c.Size, ossfs.MinPartSize)
		}
	}
}

func TestChunkIndexV2RoundTrip(t *testing.T) {
	// v1 fixed 호환
	fixed := ossfs.ChunkIndex{
		Mode:     ossfs.ChunkingFixed,
		PartSize: 1024,
		Chunks:   []ossfs.ChunkHash{{Offset: 0, Size: 1024, SHA256: "0123456789abcdef"}},
	}
	encF := ossfs.EncodeChunkIndexV2(fixed)
	decF, ok := ossfs.DecodeChunkIndexV2(encF)
	if !ok || !fixed.SameConfig(decF) || len(decF.Chunks) != 1 || decF.Chunks[0].SHA256 != "0123456789abcdef" {
		t.Fatalf("fixed v2 roundtrip failed: enc=%q dec=%+v ok=%v", encF, decF, ok)
	}

	// v2 cdc
	cdc := ossfs.ChunkIndex{
		Mode: ossfs.ChunkingCDC,
		CDC:  ossfs.CDCConfig{MinSize: 5242880, AvgSize: 6291456, MaxSize: 8388608},
		Chunks: []ossfs.ChunkHash{
			{Offset: 0, Size: 5500000, SHA256: "aaaaaaaaaaaaaaaa"},
			{Offset: 5500000, Size: 6100000, SHA256: "bbbbbbbbbbbbbbbb"},
		},
	}
	encC := ossfs.EncodeChunkIndexV2(cdc)
	decC, ok := ossfs.DecodeChunkIndexV2(encC)
	if !ok || !cdc.SameConfig(decC) || len(decC.Chunks) != 2 || decC.Chunks[1].Offset != 5500000 {
		t.Fatalf("cdc v2 roundtrip failed: enc=%q dec=%+v ok=%v", encC, decC, ok)
	}
}

func TestSyncerCDCPrependInsertMemoryStore(t *testing.T) {
	ctx := context.Background()
	store := memory.New(1024 * 1024)
	dir := t.TempDir()
	src := filepath.Join(dir, "rand.bin")

	orig := makePseudoRandomData(7, 8*1024*1024)
	if err := os.WriteFile(src, orig, 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := ossfs.CDCConfig{MinSize: 64 * 1024, AvgSize: 256 * 1024, MaxSize: 1024 * 1024}
	opts := ossfs.SyncOptions{Delta: true, Chunking: ossfs.ChunkingCDC, CDC: cfg}
	syncer := ossfs.NewSyncer(store)
	if _, err := syncer.UploadFile(ctx, src, "rand.bin", opts); err != nil {
		t.Fatal(err)
	}

	shifted := append(bytes.Repeat([]byte{0xEE}, 137), orig...)
	if err := os.WriteFile(src, shifted, 0o644); err != nil {
		t.Fatal(err)
	}
	ev, err := syncer.UploadFile(ctx, src, "rand.bin", opts)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Reason != ossfs.ReasonDelta || float64(ev.ReusedBytes)/float64(ev.Size) < 0.70 {
		t.Fatalf("expected CDC reuse >= 70%% after 137B prepend, got %+v", ev)
	}
}

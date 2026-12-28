package ossfs_test

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/jjang-go/oss/pkg/ossfs"
)

func TestCleanKeyAndPrefix(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"/a/b/c.txt", "a/b/c.txt", false},
		{"a//b/./c.txt/", "a/b/c.txt", false},
		{`dir\file.txt`, "dir/file.txt", false},
		{"../secret", "", true},
		{"a/../../b", "", true},
		{"", "", true},
		{"/", "", true},
		{"a\x00b", "", true},
	}

	for _, tc := range cases {
		got, err := ossfs.CleanKey(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("CleanKey(%q) = %q, 오류를 기대함", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("CleanKey(%q) 예상치 못한 오류: %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("CleanKey(%q) = %q, 기대값=%q", tc.in, got, tc.want)
		}
	}

	if got, err := ossfs.CleanPrefix(""); err != nil || got != "" {
		t.Fatalf("CleanPrefix(\"\") = (%q, %v), 기대값=(\"\", nil)", got, err)
	}
	if got, err := ossfs.CleanPrefix("/docs/"); err != nil || got != "docs/" {
		t.Fatalf("CleanPrefix(\"/docs/\") = (%q, %v), 기대값=(\"docs/\", nil)", got, err)
	}
}

func TestETagAndBase64Helpers(t *testing.T) {
	raw := "  \"ABCDEF0123456789ABCDEF0123456789\"  "
	cleaned := ossfs.CleanETag(raw)
	if cleaned != "abcdef0123456789abcdef0123456789" {
		t.Fatalf("CleanETag = %q", cleaned)
	}
	if !ossfs.IsSinglePartMD5ETag(raw) {
		t.Fatalf("단일 파트 MD5 ETag로 인식되어야 함")
	}

	multi := `"0123456789abcdef0123456789abcdef-3"`
	if ossfs.IsSinglePartMD5ETag(multi) {
		t.Fatalf("멀티파트 ETag가 단일 파트 MD5로 오인됨")
	}
	md5Hex, count, ok := ossfs.ParseMultipartETag(multi)
	if !ok || md5Hex != "0123456789abcdef0123456789abcdef" || count != 3 {
		t.Fatalf("ParseMultipartETag = (%q, %d, %v)", md5Hex, count, ok)
	}

	b64, err := ossfs.HexToBase64(cleaned)
	if err != nil {
		t.Fatalf("HexToBase64 오류: %v", err)
	}
	back, err := ossfs.Base64ToHex(b64)
	if err != nil {
		t.Fatalf("Base64ToHex 오류: %v", err)
	}
	if back != cleaned {
		t.Fatalf("왕복 변환 불일치: got=%q want=%q", back, cleaned)
	}
}

func TestComputeFileDigestsSingleAndMultipart(t *testing.T) {
	dir := t.TempDir()
	data := bytes.Repeat([]byte("0123456789abcdef"), 1024) // 16 KiB
	p := filepath.Join(dir, "sample.bin")
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}

	wantMD5 := md5.Sum(data)
	wantSHA := sha256.Sum256(data)

	// 단일 파트(파트 크기 32 KiB)
	single, err := ossfs.ComputeFileDigests(p, 32*1024)
	if err != nil {
		t.Fatal(err)
	}
	if single.PartCount != 1 || single.MultipartETag != "" {
		t.Fatalf("단일 파트 결과 오류: %+v", single)
	}
	if single.MD5 != hex.EncodeToString(wantMD5[:]) {
		t.Fatalf("MD5 불일치: got=%s want=%x", single.MD5, wantMD5)
	}
	if single.SHA256 != hex.EncodeToString(wantSHA[:]) {
		t.Fatalf("SHA256 불일치: got=%s want=%x", single.SHA256, wantSHA)
	}

	// 멀티파트(파트 크기 6 KiB → 3개 파트: 6K + 6K + 4K)
	const partSize = 6 * 1024
	p1 := md5.Sum(data[:partSize])
	p2 := md5.Sum(data[partSize : 2*partSize])
	p3 := md5.Sum(data[2*partSize:])
	combined := append(append(p1[:], p2[:]...), p3[:]...)
	combinedSum := md5.Sum(combined)
	wantMulti := fmt.Sprintf("%x-3", combinedSum)

	multi, err := ossfs.ComputeFileDigests(p, partSize)
	if err != nil {
		t.Fatal(err)
	}
	if multi.PartCount != 3 || multi.MultipartETag != wantMulti {
		t.Fatalf("멀티파트 ETag 불일치: got=%q(parts=%d) want=%q", multi.MultipartETag, multi.PartCount, wantMulti)
	}

	streamETag, streamParts, err := ossfs.ComputeMultipartETag(bytes.NewReader(data), partSize)
	if err != nil {
		t.Fatal(err)
	}
	if streamParts != 3 || streamETag != wantMulti {
		t.Fatalf("ComputeMultipartETag 불일치: got=%q(parts=%d) want=%q", streamETag, streamParts, wantMulti)
	}
}

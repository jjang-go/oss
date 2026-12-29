// Package testutil은 brianvoe/gofakeit/v7을 이용해 단위·통합 테스트용 현실 파일 데이터셋을 생성한다.
package testutil

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/brianvoe/gofakeit/v7"
	"github.com/stretchr/testify/require"
)

// GeneratedFile은 생성된 테스트 파일의 경로, 크기, 해시, 콘텐츠 타입을 담는다.
type GeneratedFile struct {
	RelPath     string
	FullPath    string
	Size        int64
	MD5         string
	SHA256      string
	ContentType string
}

// DatasetOptions는 테스트 파일셋 구성 옵션이다.
type DatasetOptions struct {
	JSONCount     int
	CSVCount      int
	TextCount     int
	BinaryCount   int
	LargeFileSize int64 // 0보다 크면 멀티파트 업로드를 검증할 대용량 바이너리 파일 1개를 추가한다.
}

// TotalBytes는 생성된 파일 목록의 전체 바이트 합계를 반환한다.
func TotalBytes(files []GeneratedFile) int64 {
	var total int64
	for _, f := range files {
		total += f.Size
	}
	return total
}

// GenerateDataset은 seed 기반으로 재현 가능한 JSON/CSV/Markdown/Binary/대용량 멀티파트 파일들을 dir에 생성한다.
func GenerateDataset(t testing.TB, dir string, seed uint64, opts DatasetOptions) []GeneratedFile {
	t.Helper()
	if opts.JSONCount == 0 && opts.CSVCount == 0 && opts.TextCount == 0 && opts.BinaryCount == 0 && opts.LargeFileSize == 0 {
		opts = DatasetOptions{JSONCount: 2, CSVCount: 2, TextCount: 2, BinaryCount: 1}
	}

	faker := gofakeit.New(seed)
	rng := rand.New(rand.NewSource(int64(seed)))
	files := make([]GeneratedFile, 0, opts.JSONCount+opts.CSVCount+opts.TextCount+opts.BinaryCount+1)

	writeOne := func(rel string, data []byte, contentType string) {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, data, 0o644))
		m := md5.Sum(data)
		s := sha256.Sum256(data)
		files = append(files, GeneratedFile{
			RelPath:     rel,
			FullPath:    full,
			Size:        int64(len(data)),
			MD5:         hex.EncodeToString(m[:]),
			SHA256:      hex.EncodeToString(s[:]),
			ContentType: contentType,
		})
	}

	// JSON 사용자/주문 레코드
	for i := 0; i < opts.JSONCount; i++ {
		records := make([]map[string]any, 0, 5)
		for j := 0; j < 5; j++ {
			records = append(records, map[string]any{
				"id":       faker.UUID(),
				"name":     faker.Name(),
				"email":    faker.Email(),
				"company":  faker.Company(),
				"product":  faker.ProductName(),
				"price":    faker.Price(10, 500),
				"currency": faker.CurrencyShort(),
			})
		}
		b, err := json.MarshalIndent(records, "", "  ")
		require.NoError(t, err)
		writeOne(fmt.Sprintf("data/json/records-%02d.json", i+1), b, "application/json")
	}

	// CSV 상품 로그
	for i := 0; i < opts.CSVCount; i++ {
		var sb strings.Builder
		sb.WriteString("sku,product,category,price,city\n")
		for j := 0; j < 10; j++ {
			fmt.Fprintf(&sb, "%s,%q,%q,%.2f,%q\n",
				faker.LetterN(8),
				faker.ProductName(),
				faker.ProductCategory(),
				faker.Price(5, 250),
				faker.City(),
			)
		}
		writeOne(fmt.Sprintf("data/csv/catalog-%02d.csv", i+1), []byte(sb.String()), "text/csv")
	}

	// Markdown 문서
	for i := 0; i < opts.TextCount; i++ {
		content := fmt.Sprintf("# %s\n\n%s\n\n## Details\n\n%s\n",
			faker.Sentence(5),
			faker.Paragraph(2, 3, 10, " "),
			faker.Paragraph(2, 4, 8, " "),
		)
		writeOne(fmt.Sprintf("docs/2026/note-%02d.md", i+1), []byte(content), "text/markdown")
	}

	// 소형 바이너리 파일
	for i := 0; i < opts.BinaryCount; i++ {
		size := 4096 + rng.Intn(8192)
		buf := make([]byte, size)
		_, err := rng.Read(buf)
		require.NoError(t, err)
		writeOne(fmt.Sprintf("assets/blob-%02d.bin", i+1), buf, "application/octet-stream")
	}

	// 멀티파트 업로드/ETag 검증용 대용량 바이너리 파일
	if opts.LargeFileSize > 0 {
		buf := make([]byte, opts.LargeFileSize)
		_, err := rng.Read(buf)
		require.NoError(t, err)
		writeOne("large/multipart-sample.bin", buf, "application/octet-stream")
	}

	return files
}

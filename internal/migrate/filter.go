package migrate

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/jjang-go/oss/pkg/ossfs"
)

// FilterOptions는 부분 마이그레이션 대상 선택 조건을 정의한다.
type FilterOptions struct {
	// Include는 포함할 Glob 패턴 목록이다. 비어 있으면 모든 항목을 포함한다.
	Include []string
	// Exclude는 제외할 Glob 패턴 목록이다. Include보다 우선 적용된다.
	Exclude []string
	// Keys는 전체 목록 조회 없이 직접 이전할 명시적 객체 키 목록이다.
	Keys []string
}

// HasPatterns는 Include 또는 Exclude 패턴이 하나 이상 지정됐는지 반환한다.
func (f FilterOptions) HasPatterns() bool {
	return len(f.Include) > 0 || len(f.Exclude) > 0
}

// HasKeys는 명시적 키 목록이 지정됐는지 반환한다.
func (f FilterOptions) HasKeys() bool {
	return len(f.Keys) > 0
}

// HasAny는 부분 필터 조건이 하나라도 있는지 반환한다.
func (f FilterOptions) HasAny() bool {
	return f.HasPatterns() || f.HasKeys()
}

type compiledGlob struct {
	pattern   string
	re        *regexp.Regexp
	matchBase bool
}

func (g *compiledGlob) match(relKey string) bool {
	if g.re.MatchString(relKey) {
		return true
	}
	if g.matchBase && g.re.MatchString(path.Base(relKey)) {
		return true
	}
	return false
}

type compiledFilter struct {
	include []*compiledGlob
	exclude []*compiledGlob
}

func compileFilter(opts FilterOptions) (*compiledFilter, error) {
	cf := &compiledFilter{
		include: make([]*compiledGlob, 0, len(opts.Include)),
		exclude: make([]*compiledGlob, 0, len(opts.Exclude)),
	}
	for _, p := range opts.Include {
		g, err := compileGlob(p)
		if err != nil {
			return nil, fmt.Errorf("migrate: invalid include pattern %q: %w", p, err)
		}
		cf.include = append(cf.include, g)
	}
	for _, p := range opts.Exclude {
		g, err := compileGlob(p)
		if err != nil {
			return nil, fmt.Errorf("migrate: invalid exclude pattern %q: %w", p, err)
		}
		cf.exclude = append(cf.exclude, g)
	}
	return cf, nil
}

// Matches는 Exclude 우선, Include 후순위 규칙으로 상대 키가 이전 대상인지 판별한다.
func (f *compiledFilter) Matches(relKey string) bool {
	if f == nil {
		return true
	}
	norm := strings.TrimPrefix(strings.ReplaceAll(relKey, "\\", "/"), "/")
	for _, ex := range f.exclude {
		if ex.match(norm) {
			return false
		}
	}
	if len(f.include) == 0 {
		return true
	}
	for _, inc := range f.include {
		if inc.match(norm) {
			return true
		}
	}
	return false
}

// compileGlob는 **, *, ?, [...] 문법을 정규식으로 안전하게 변환한다.
// 패턴에 '/'가 없으면 파일명(path.Base) 기준 매칭도 허용해 "*.tmp" 같은 패턴이 하위 경로에도 적용되게 한다.
func compileGlob(raw string) (*compiledGlob, error) {
	p := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimPrefix(p, "/")
	if p == "" {
		return nil, fmt.Errorf("pattern cannot be empty")
	}

	var sb strings.Builder
	sb.WriteString("^")
	for i := 0; i < len(p); i++ {
		ch := p[i]
		switch ch {
		case '*':
			if i+1 < len(p) && p[i+1] == '*' {
				if i+2 < len(p) && p[i+2] == '/' {
					sb.WriteString("(?:.*/)?")
					i += 2
				} else {
					sb.WriteString(".*")
					i++
				}
			} else {
				sb.WriteString("[^/]*")
			}
		case '?':
			sb.WriteString("[^/]")
		case '[':
			end := findCharClassEnd(p, i)
			if end < 0 {
				return nil, fmt.Errorf("unclosed character class")
			}
			sb.WriteByte('[')
			j := i + 1
			if j < end && p[j] == '!' {
				sb.WriteByte('^')
				j++
			}
			for ; j < end; j++ {
				if p[j] == '/' {
					return nil, fmt.Errorf("character class cannot contain '/'")
				}
				sb.WriteByte(p[j])
			}
			sb.WriteByte(']')
			i = end
		default:
			sb.WriteString(regexp.QuoteMeta(string(ch)))
		}
	}
	sb.WriteString("$")

	re, err := regexp.Compile(sb.String())
	if err != nil {
		return nil, err
	}
	return &compiledGlob{
		pattern:   p,
		re:        re,
		matchBase: !strings.Contains(p, "/"),
	}, nil
}

func findCharClassEnd(p string, start int) int {
	j := start + 1
	if j < len(p) && (p[j] == '!' || p[j] == '^') {
		j++
	}
	if j < len(p) && p[j] == ']' {
		j++
	}
	for ; j < len(p); j++ {
		if p[j] == ']' {
			return j
		}
	}
	return -1
}

// ParseKeysReader는 줄 단위 키 목록을 읽는다. 빈 줄과 '#' 주석 줄은 무시하고 중복을 제거한다.
func ParseKeysReader(r io.Reader) ([]string, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	seen := make(map[string]struct{})
	out := make([]string, 0)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		clean, err := ossfs.CleanKey(line)
		if err != nil {
			return nil, fmt.Errorf("migrate: invalid key on line %d (%q): %w", lineNo, line, err)
		}
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// LoadKeysFile은 파일에서 명시적 객체 키 목록을 읽어온다.
func LoadKeysFile(filePath string) ([]string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ParseKeysReader(f)
}

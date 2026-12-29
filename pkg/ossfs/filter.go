package ossfs

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
)

// Filter는 sync와 migrate가 공통으로 사용하는 부분 선택 조건이다.
// 제외 조건(Exclude*)은 모든 포함 조건(Include*)보다 우선하며,
// 포함 조건은 서로 다른 차원(prefix, suffix, glob) 간 AND, 같은 차원 내 OR로 동작한다.
type Filter struct {
	IncludePrefixes []string
	ExcludePrefixes []string
	IncludeSuffixes []string
	ExcludeSuffixes []string
	// Include는 포함할 Glob 패턴 목록이다.
	Include []string
	// Exclude는 제외할 Glob 패턴 목록이다.
	Exclude []string
	// Keys는 전체 목록 조회 없이 직접 처리할 명시적 객체 키/상대 경로 목록이다.
	Keys []string
}

// HasPrefixes는 포함 또는 제외 접두어 조건이 있는지 반환한다.
func (f Filter) HasPrefixes() bool {
	return len(f.IncludePrefixes) > 0 || len(f.ExcludePrefixes) > 0
}

// HasSuffixes는 포함 또는 제외 접미어 조건이 있는지 반환한다.
func (f Filter) HasSuffixes() bool {
	return len(f.IncludeSuffixes) > 0 || len(f.ExcludeSuffixes) > 0
}

// HasGlobs는 포함 또는 제외 Glob 패턴 조건이 있는지 반환한다.
func (f Filter) HasGlobs() bool {
	return len(f.Include) > 0 || len(f.Exclude) > 0
}

// HasPatterns는 prefix, suffix, glob 패턴 중 하나라도 지정됐는지 반환한다.
func (f Filter) HasPatterns() bool {
	return f.HasPrefixes() || f.HasSuffixes() || f.HasGlobs()
}

// HasKeys는 명시적 키 목록이 지정됐는지 반환한다.
func (f Filter) HasKeys() bool {
	return len(f.Keys) > 0
}

// HasAny는 어떤 필터 조건이든 하나 이상 지정됐는지 반환한다.
func (f Filter) HasAny() bool {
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

// CompiledFilter는 사전 검증 및 정규화된 Filter 실행기다.
type CompiledFilter struct {
	includePrefixes []string
	excludePrefixes []string
	includeSuffixes []string
	excludeSuffixes []string
	includeGlobs    []*compiledGlob
	excludeGlobs    []*compiledGlob
}

// Compile은 모든 prefix/suffix/glob 조건을 검증하고 재사용 가능한 CompiledFilter를 반환한다.
func (f Filter) Compile() (*CompiledFilter, error) {
	cf := &CompiledFilter{
		includePrefixes: make([]string, 0, len(f.IncludePrefixes)),
		excludePrefixes: make([]string, 0, len(f.ExcludePrefixes)),
		includeSuffixes: make([]string, 0, len(f.IncludeSuffixes)),
		excludeSuffixes: make([]string, 0, len(f.ExcludeSuffixes)),
		includeGlobs:    make([]*compiledGlob, 0, len(f.Include)),
		excludeGlobs:    make([]*compiledGlob, 0, len(f.Exclude)),
	}

	for _, raw := range f.IncludePrefixes {
		p, err := normalizeFilterPrefix(raw)
		if err != nil {
			return nil, fmt.Errorf("ossfs: invalid include prefix %q: %w", raw, err)
		}
		cf.includePrefixes = append(cf.includePrefixes, p)
	}
	for _, raw := range f.ExcludePrefixes {
		p, err := normalizeFilterPrefix(raw)
		if err != nil {
			return nil, fmt.Errorf("ossfs: invalid exclude prefix %q: %w", raw, err)
		}
		cf.excludePrefixes = append(cf.excludePrefixes, p)
	}
	for _, raw := range f.IncludeSuffixes {
		s, err := normalizeFilterSuffix(raw)
		if err != nil {
			return nil, fmt.Errorf("ossfs: invalid include suffix %q: %w", raw, err)
		}
		cf.includeSuffixes = append(cf.includeSuffixes, s)
	}
	for _, raw := range f.ExcludeSuffixes {
		s, err := normalizeFilterSuffix(raw)
		if err != nil {
			return nil, fmt.Errorf("ossfs: invalid exclude suffix %q: %w", raw, err)
		}
		cf.excludeSuffixes = append(cf.excludeSuffixes, s)
	}
	for _, raw := range f.Include {
		g, err := compileGlob(raw)
		if err != nil {
			return nil, fmt.Errorf("ossfs: invalid include pattern %q: %w", raw, err)
		}
		cf.includeGlobs = append(cf.includeGlobs, g)
	}
	for _, raw := range f.Exclude {
		g, err := compileGlob(raw)
		if err != nil {
			return nil, fmt.Errorf("ossfs: invalid exclude pattern %q: %w", raw, err)
		}
		cf.excludeGlobs = append(cf.excludeGlobs, g)
	}
	return cf, nil
}

// Matches는 Exclude 최우선, Include 차원 간 AND·차원 내 OR 규칙으로 상대 키 일치 여부를 반환한다.
func (f *CompiledFilter) Matches(relKey string) bool {
	if f == nil {
		return true
	}
	norm := strings.TrimPrefix(strings.ReplaceAll(relKey, "\\", "/"), "/")

	for _, ep := range f.excludePrefixes {
		if strings.HasPrefix(norm, ep) {
			return false
		}
	}
	for _, es := range f.excludeSuffixes {
		if strings.HasSuffix(norm, es) {
			return false
		}
	}
	for _, eg := range f.excludeGlobs {
		if eg.match(norm) {
			return false
		}
	}

	if len(f.includePrefixes) > 0 {
		matched := false
		for _, ip := range f.includePrefixes {
			if strings.HasPrefix(norm, ip) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if len(f.includeSuffixes) > 0 {
		matched := false
		for _, is := range f.includeSuffixes {
			if strings.HasSuffix(norm, is) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if len(f.includeGlobs) > 0 {
		matched := false
		for _, ig := range f.includeGlobs {
			if ig.match(norm) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

// ShouldSkipDir는 로컬 디렉터리 탐색 시 제외 접두어에 완전히 포함되는 디렉터리를 조기 생략할지 판별한다.
func (f *CompiledFilter) ShouldSkipDir(relDir string) bool {
	if f == nil || len(f.excludePrefixes) == 0 {
		return false
	}
	trimmed := strings.Trim(strings.ReplaceAll(relDir, "\\", "/"), "/")
	if trimmed == "" || trimmed == "." {
		return false
	}
	dirSlash := trimmed + "/"
	for _, ep := range f.excludePrefixes {
		if strings.HasSuffix(ep, "/") {
			if strings.HasPrefix(dirSlash, ep) {
				return true
			}
		} else if dirSlash == ep+"/" {
			return true
		}
	}
	return false
}

// QueryPrefixes는 서버사이드 List(Prefix) 최적화를 위해 중복 하위 접두어를 축약한 조회 접두어 목록을 반환한다.
func (f *CompiledFilter) QueryPrefixes(basePrefix string) []string {
	if f == nil || len(f.includePrefixes) == 0 {
		return []string{basePrefix}
	}
	sorted := make([]string, len(f.includePrefixes))
	copy(sorted, f.includePrefixes)
	sort.Strings(sorted)

	keptRaw := make([]string, 0, len(sorted))
	kept := make([]string, 0, len(sorted))
	for _, p := range sorted {
		covered := false
		for _, prev := range keptRaw {
			if strings.HasPrefix(p, prev) {
				covered = true
				break
			}
		}
		if !covered {
			keptRaw = append(keptRaw, p)
			kept = append(kept, basePrefix+p)
		}
	}
	return kept
}

func normalizeFilterPrefix(raw string) (string, error) {
	p := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimPrefix(p, "/")
	if p == "" {
		return "", fmt.Errorf("prefix cannot be empty")
	}
	return p, nil
}

func normalizeFilterSuffix(raw string) (string, error) {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if s == "" {
		return "", fmt.Errorf("suffix cannot be empty")
	}
	return s, nil
}

// compileGlob은 **, *, ?, [...] 문법을 정규식으로 안전하게 변환한다.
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
		clean, err := CleanKey(line)
		if err != nil {
			return nil, fmt.Errorf("ossfs: invalid key on line %d (%q): %w", lineNo, line, err)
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

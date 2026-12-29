package ossfs_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jjang-go/oss/pkg/ossfs"
)

func TestFilterPrecedenceAndDimensions(t *testing.T) {
	// Include: 차원 간 AND(prefix AND suffix AND glob), 차원 내 OR
	// Exclude: 모든 Include보다 최우선
	f := ossfs.Filter{
		IncludePrefixes: []string{"logs/2026/", "metrics/2026/"},
		ExcludePrefixes: []string{"logs/2026/debug/"},
		IncludeSuffixes: []string{".json", ".parquet"},
		ExcludeSuffixes: []string{".tmp.json"},
		Include:         []string{"**/*-prod.*"},
		Exclude:         []string{"**/skip-*"},
	}
	cf, err := f.Compile()
	require.NoError(t, err)

	assert.True(t, cf.Matches("logs/2026/app-prod.json"))
	assert.True(t, cf.Matches("metrics/2026/cpu-prod.parquet"))
	assert.False(t, cf.Matches("logs/2026/debug/app-prod.json"), "exclude prefix must win")
	assert.False(t, cf.Matches("logs/2026/app-prod.tmp.json"), "exclude suffix must win")
	assert.False(t, cf.Matches("logs/2026/skip-prod.json"), "exclude glob must win")
	assert.False(t, cf.Matches("logs/2026/app-dev.json"), "glob AND condition must apply")
	assert.False(t, cf.Matches("logs/2026/app-prod.csv"), "suffix AND condition must apply")
	assert.False(t, cf.Matches("other/2026/app-prod.json"), "prefix AND condition must apply")
}

func TestFilterLiteralSpecialCharsAndQueryPrefixCollapse(t *testing.T) {
	// prefix/suffix는 Glob 메타문자([, *, ?)를 리터럴로 비교해야 한다.
	f := ossfs.Filter{
		IncludePrefixes: []string{"raw/[v1]/", "raw/[v1]/sub/", "raw/a*b/", "2025/"},
		ExcludePrefixes: []string{"temp"},
		IncludeSuffixes: []string{".tar?v=1"},
	}
	cf, err := f.Compile()
	require.NoError(t, err)

	assert.True(t, cf.Matches("raw/[v1]/data.tar?v=1"))
	assert.True(t, cf.Matches("raw/a*b/item.tar?v=1"))
	assert.False(t, cf.Matches("raw/axb/item.tar?v=1"))
	assert.False(t, cf.Matches("raw/[v1]/data.tarXv=1"))

	// ShouldSkipDir는 "temp"가 "temp_data/"를 잘못 건너뛰지 않도록 경계를 지켜야 한다.
	assert.True(t, cf.ShouldSkipDir("temp"))
	assert.False(t, cf.ShouldSkipDir("temp_data"))

	// QueryPrefixes는 중복 하위 접두어("raw/[v1]/sub/")를 상위("raw/[v1]/")로 축약한다.
	assert.Equal(t, []string{"base/2025/", "base/raw/[v1]/", "base/raw/a*b/"}, cf.QueryPrefixes("base/"))
	assert.Equal(t, []string{"base/"}, (*ossfs.CompiledFilter)(nil).QueryPrefixes("base/"))
}

func TestFilterValidationAndKeysParsing(t *testing.T) {
	for _, bad := range []ossfs.Filter{
		{IncludePrefixes: []string{"   "}},
		{ExcludePrefixes: []string{"/"}},
		{IncludeSuffixes: []string{""}},
		{ExcludeSuffixes: []string{"  "}},
		{Include: []string{"[unclosed"}},
		{Exclude: []string{""}},
	} {
		_, err := bad.Compile()
		require.Error(t, err)
	}

	keys, err := ossfs.ParseKeysReader(strings.NewReader("# header\n\na/one.txt\na/one.txt\n/b/two.json\n"))
	require.NoError(t, err)
	assert.Equal(t, []string{"a/one.txt", "b/two.json"}, keys)
}

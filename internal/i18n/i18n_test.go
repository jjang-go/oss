package i18n_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jjang-go/oss/internal/i18n"
)

// TestLocaleKeyParity는 모든 locales/*.json이 en.json과 동일한 메시지 키 집합을 갖는지 검증한다.
func TestLocaleKeyParity(t *testing.T) {
	enPath := filepath.Join("locales", "en.json")
	enKeys := readKeys(t, enPath)

	entries, err := os.ReadDir("locales")
	if err != nil {
		t.Fatalf("failed to read locales dir: %v", err)
	}
	if len(entries) < 2 {
		t.Fatalf("expected at least en.json and ko.json, got %d", len(entries))
	}

	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" || e.Name() == "en.json" {
			continue
		}
		otherKeys := readKeys(t, filepath.Join("locales", e.Name()))
		for k := range enKeys {
			if _, ok := otherKeys[k]; !ok {
				t.Errorf("%s is missing key %q defined in en.json", e.Name(), k)
			}
		}
		for k := range otherKeys {
			if _, ok := enKeys[k]; !ok {
				t.Errorf("%s has extra key %q not defined in en.json", e.Name(), k)
			}
		}
	}
}

func readKeys(t *testing.T, path string) map[string]struct{} {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	keys := make(map[string]struct{}, len(raw))
	for k := range raw {
		keys[k] = struct{}{}
	}
	return keys
}

func TestResolveLanguageAndLocalize(t *testing.T) {
	if got := i18n.ResolveLanguage("", "", ""); got != "en" && got != "ko" {
		t.Fatalf("unexpected fallback language: %q", got)
	}
	if got := i18n.ResolveLanguage("ko_KR.UTF-8", "en", "en"); got != "ko" {
		t.Fatalf("expected ko from flag, got %q", got)
	}
	if got := i18n.ResolveLanguage("fr-FR", "ko", "ko"); got != "en" {
		t.Fatalf("unsupported explicit language must fallback to en, got %q", got)
	}

	en := i18n.New("en")
	if got := en.TPlural("cli.sync.uploaded", 1, nil); !strings.Contains(got, "1 file") {
		t.Fatalf("unexpected en singular pluralization: %q", got)
	}
	if got := en.TPlural("cli.sync.uploaded", 3, nil); !strings.Contains(got, "3 files") {
		t.Fatalf("unexpected en plural: %q", got)
	}
	if got := en.Reason("sha256_match"); got != "SHA-256 match" {
		t.Fatalf("unexpected en reason: %q", got)
	}

	ko := i18n.New("ko")
	if got := ko.TPlural("cli.sync.uploaded", 2, nil); !strings.Contains(got, "2건") {
		t.Fatalf("unexpected ko message: %q", got)
	}
	if got := ko.Reason("sha256_match"); got != "SHA-256 일치" {
		t.Fatalf("unexpected ko reason: %q", got)
	}
	if got := ko.Reason("unknown_custom_code"); got != "unknown_custom_code" {
		t.Fatalf("unknown reason should fall back to code, got %q", got)
	}
}

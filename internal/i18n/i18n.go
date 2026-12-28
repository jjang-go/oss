// Package i18n은 go-i18n/v2와 내장 JSON 카탈로그(locales/*.json)를 사용해 다국어 메시지를 제공한다.
// 기본 언어는 영어(en)이며, 새 언어를 추가할 때는 코드 수정 없이 locales/<lang>.json 파일만 더하면 된다.
package i18n

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
)

//go:embed locales/*.json
var localeFS embed.FS

var (
	initOnce       sync.Once
	initErr        error
	bundle         *goi18n.Bundle
	supportedLangs []string
	supportedTags  []language.Tag
	tagMatcher     language.Matcher
)

func ensureBundle() error {
	initOnce.Do(func() {
		b := goi18n.NewBundle(language.English)
		b.RegisterUnmarshalFunc("json", json.Unmarshal)

		entries, err := fs.ReadDir(localeFS, "locales")
		if err != nil {
			initErr = fmt.Errorf("i18n: failed to read locales dir: %w", err)
			return
		}

		langSet := make([]string, 0, len(entries))
		tags := make([]language.Tag, 0, len(entries))
		for _, entry := range entries {
			if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
				continue
			}
			fullPath := "locales/" + entry.Name()
			if _, loadErr := b.LoadMessageFileFS(localeFS, fullPath); loadErr != nil {
				initErr = fmt.Errorf("i18n: failed to load %s: %w", fullPath, loadErr)
				return
			}
			langCode := strings.TrimSuffix(entry.Name(), ".json")
			langSet = append(langSet, langCode)
			if tag, parseErr := language.Parse(langCode); parseErr == nil {
				tags = append(tags, tag)
			}
		}

		// 기본 언어(en)가 매처의 첫 번째 항목이 되도록 정렬한다.
		sort.Strings(langSet)
		orderedTags := make([]language.Tag, 0, len(tags))
		orderedTags = append(orderedTags, language.English)
		for _, tag := range tags {
			if tag != language.English {
				orderedTags = append(orderedTags, tag)
			}
		}

		bundle = b
		supportedLangs = langSet
		supportedTags = orderedTags
		tagMatcher = language.NewMatcher(orderedTags)
	})
	return initErr
}

// SupportedLanguages는 내장된 언어 코드 목록(예: ["en", "ko"])을 반환한다.
func SupportedLanguages() []string {
	if err := ensureBundle(); err != nil {
		return []string{"en"}
	}
	out := make([]string, len(supportedLangs))
	copy(out, supportedLangs)
	return out
}

// ResolveLanguage는 우선순위(--lang > OSS_LANG > config.language > LC_ALL/LANG > "en")에 따라
// 지원하는 가장 가까운 언어 코드를 결정한다.
func ResolveLanguage(flagLang, envLang, cfgLang string) string {
	if err := ensureBundle(); err != nil {
		return "en"
	}
	candidates := []string{
		flagLang,
		envLang,
		cfgLang,
		os.Getenv("LC_ALL"),
		os.Getenv("LANG"),
	}
	for _, raw := range candidates {
		norm := normalizeLocale(raw)
		if norm == "" {
			continue
		}
		tag, err := language.Parse(norm)
		if err != nil {
			continue
		}
		matched, _, conf := tagMatcher.Match(tag)
		if conf >= language.Low {
			base, _ := matched.Base()
			return base.String()
		}
		// 지원하지 않는 언어는 명시적으로 요청된 경우 영어 기본값으로 폴백한다.
		return "en"
	}
	return "en"
}

func normalizeLocale(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "C" || s == "POSIX" {
		return ""
	}
	// "ko_KR.UTF-8" 같은 POSIX 로케일 형식을 BCP 47("ko-KR")로 변환한다.
	if idx := strings.IndexAny(s, ".@"); idx >= 0 {
		s = s[:idx]
	}
	s = strings.ReplaceAll(s, "_", "-")
	return s
}

// Localizer는 특정 언어 컨텍스트에서 메시지를 번역하는 래퍼다.
type Localizer struct {
	lang string
	loc  *goi18n.Localizer
}

// New는 preferred 언어 목록에 맞는 Localizer를 생성한다. 비어 있으면 영어(en)를 사용한다.
func New(preferred ...string) *Localizer {
	if err := ensureBundle(); err != nil {
		return &Localizer{lang: "en"}
	}
	lang := "en"
	for _, p := range preferred {
		norm := normalizeLocale(p)
		if norm == "" {
			continue
		}
		if tag, err := language.Parse(norm); err == nil {
			matched, _, conf := tagMatcher.Match(tag)
			if conf >= language.Low {
				base, _ := matched.Base()
				lang = base.String()
				break
			}
		}
	}
	return &Localizer{
		lang: lang,
		loc:  goi18n.NewLocalizer(bundle, lang, "en"),
	}
}

// Lang은 현재 활성화된 언어 코드(예: "en", "ko")를 반환한다.
func (l *Localizer) Lang() string {
	if l == nil || l.lang == "" {
		return "en"
	}
	return l.lang
}

// T는 메시지 ID를 번역한다. 키가 없으면 ID 자체를 반환한다.
func (l *Localizer) T(id string, data ...map[string]any) string {
	if l == nil || l.loc == nil {
		return id
	}
	cfg := &goi18n.LocalizeConfig{MessageID: id}
	if len(data) > 0 && data[0] != nil {
		cfg.TemplateData = data[0]
	}
	msg, err := l.loc.Localize(cfg)
	if err != nil {
		return id
	}
	return msg
}

// TPlural은 CLDR 복수형 규칙에 맞춰 count 기반 메시지를 번역한다.
func (l *Localizer) TPlural(id string, count int, data map[string]any) string {
	if l == nil || l.loc == nil {
		return id
	}
	td := map[string]any{"Count": count}
	for k, v := range data {
		td[k] = v
	}
	msg, err := l.loc.Localize(&goi18n.LocalizeConfig{
		MessageID:    id,
		PluralCount:  count,
		TemplateData: td,
	})
	if err != nil {
		return id
	}
	return msg
}

// Reason은 ossfs.Reason* 영문 사유 코드를 현재 언어의 표시 문구로 번역한다.
func (l *Localizer) Reason(code string) string {
	if code == "" {
		return ""
	}
	key := "reason." + code
	msg := l.T(key)
	if msg == key {
		return code
	}
	return msg
}

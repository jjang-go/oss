package tui_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/jjang-go/oss/internal/i18n"
	"github.com/jjang-go/oss/internal/tui"
	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/memory"
)

func execCmd(cmd tea.Cmd) tea.Msg {
	if cmd == nil {
		return nil
	}
	return cmd()
}

func TestTUIModelNavigationFilterDeleteAndLangToggle(t *testing.T) {
	ctx := context.Background()
	p1 := memory.New(0)
	p2 := memory.New(0)
	_, _ = p1.Put(ctx, "a.txt", bytes.NewReader([]byte("alpha")), ossfs.PutOptions{})
	_, _ = p1.Put(ctx, "docs/b.txt", bytes.NewReader([]byte("beta")), ossfs.PutOptions{})
	_, _ = p2.Put(ctx, "other.txt", bytes.NewReader([]byte("gamma")), ossfs.PutOptions{})

	m := tui.NewModel([]tui.ProfileEntry{
		{Name: "primary", Store: p1},
		{Name: "secondary", Store: p2},
	}, "", i18n.New("en"))

	// 초기 목록 로드
	msg := execCmd(m.Init())
	next, _ := m.Update(msg)
	m = next.(tui.Model)

	viewEn := m.View()
	if !strings.Contains(viewEn, "OSS Explorer") || !strings.Contains(viewEn, "docs/") {
		t.Fatalf("unexpected initial EN view:\n%s", viewEn)
	}

	// 런타임 언어 전환 (en → ko)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'L'}})
	m = next.(tui.Model)
	if m.Lang() != "ko" {
		t.Fatalf("expected lang=ko after toggle, got %q", m.Lang())
	}
	viewKo := m.View()
	if !strings.Contains(viewKo, "OSS 탐색기") {
		t.Fatalf("expected Korean title after toggle:\n%s", viewKo)
	}

	// 디렉터리 진입 (docs/ 선택 후 Enter) → 뒤로가기 (Backspace)
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(tui.Model)
	next, _ = m.Update(execCmd(cmd))
	m = next.(tui.Model)
	if !strings.Contains(m.View(), "b.txt") {
		t.Fatalf("expected b.txt inside docs/:\n%s", m.View())
	}

	// 삭제 확인 모달 → 취소(n) → 확인(y)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	m = next.(tui.Model)
	if !strings.Contains(m.View(), "docs/b.txt") {
		t.Fatalf("expected delete confirm prompt")
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	m = next.(tui.Model)
	if _, err := p1.Stat(ctx, "docs/b.txt"); err != nil {
		t.Fatalf("cancel must preserve docs/b.txt: %v", err)
	}

	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	m = next.(tui.Model)
	next, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = next.(tui.Model)
	delMsg := execCmd(cmd)
	next, cmd = m.Update(delMsg)
	m = next.(tui.Model)
	next, _ = m.Update(execCmd(cmd))
	m = next.(tui.Model)
	if _, err := p1.Stat(ctx, "docs/b.txt"); err == nil {
		t.Fatalf("expected docs/b.txt to be deleted after confirm")
	}

	// 상위 프리픽스 이동 및 프로파일 전환 (p)
	next, cmd = m.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	m = next.(tui.Model)
	next, _ = m.Update(execCmd(cmd))
	m = next.(tui.Model)

	next, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}})
	m = next.(tui.Model)
	next, _ = m.Update(execCmd(cmd))
	m = next.(tui.Model)
	if !strings.Contains(m.View(), "other.txt") || !strings.Contains(m.View(), "secondary") {
		t.Fatalf("expected secondary profile contents:\n%s", m.View())
	}

	// 필터 모드 동작
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	m = next.(tui.Model)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("nonexistent")})
	m = next.(tui.Model)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(tui.Model)
	if strings.Contains(m.View(), "other.txt") {
		t.Fatalf("expected other.txt to be filtered out")
	}

	// 종료 (q)
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if cmd == nil {
		t.Fatalf("expected tea.Quit command on q")
	}
}

func TestTUIModelInspect3TierMetadata(t *testing.T) {
	ctx := context.Background()
	p := memory.New(0)
	_, err := p.Put(ctx, "report.json", bytes.NewReader([]byte(`{"ok":true}`)), ossfs.PutOptions{
		ContentType: "application/json",
		System: ossfs.SystemMetadata{
			CacheControl:    "max-age=300",
			ContentLanguage: "ko",
		},
		Metadata: map[string]string{
			"owner": "platform",
			"tier":  "gold",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	m := tui.NewModel([]tui.ProfileEntry{{Name: "main", Store: p}}, "", i18n.New("en"))
	next, _ := m.Update(execCmd(m.Init()))
	m = next.(tui.Model)

	// 'i' 키로 인플레이스 Stat 조회 실행
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'i'}})
	m = next.(tui.Model)
	if cmd == nil {
		t.Fatalf("expected statCmd on 'i' key")
	}
	next, _ = m.Update(execCmd(cmd))
	m = next.(tui.Model)

	view := m.View()
	for _, want := range []string{"System Metadata", "max-age=300", "User Metadata", "owner=platform", "tier=gold"} {
		if !strings.Contains(view, want) {
			t.Fatalf("expected %q in TUI detail panel:\n%s", want, view)
		}
	}
}

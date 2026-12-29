// Package tui는 Bubbletea와 Lipgloss 기반 대화형 Object Storage 탐색기를 제공한다.
// 런타임 중 언어 전환(L 키)과 CJK 전각 문자 폭 정렬을 지원한다.
package tui

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/jjang-go/oss/internal/i18n"
	"github.com/jjang-go/oss/pkg/ossfs"
)

// ProfileEntry는 TUI에서 전환 가능한 프로파일과 Store 쌍이다.
type ProfileEntry struct {
	Name  string
	Store ossfs.Store
}

type listItem struct {
	isDir bool
	key   string
	name  string
	info  ossfs.ObjectInfo
}

type listLoadedMsg struct {
	prefix string
	items  []listItem
	err    error
}

type deletedMsg struct {
	key string
	err error
}

type statLoadedMsg struct {
	key  string
	info ossfs.ObjectInfo
	err  error
}

// Model은 Bubbletea tea.Model 구현체다.
type Model struct {
	profiles   []ProfileEntry
	profileIdx int
	prefix     string
	items      []listItem
	filtered   []listItem
	cursor     int
	filterMode bool
	filterText string
	confirmDel bool
	delTarget  listItem
	detailInfo *ossfs.ObjectInfo
	status     string
	activity   []string
	loc        *i18n.Localizer
	width      int
	height     int
	loading    bool
}

var (
	headerStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("39")).Padding(0, 1)
	selectedStyle = lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("24")).Foreground(lipgloss.Color("231"))
	panelStyle    = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("63")).Padding(0, 1)
	warnStyle     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("214"))
	helpStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
)

// NewModel은 TUI 탐색기 초기 모델을 생성한다.
func NewModel(profiles []ProfileEntry, startPrefix string, loc *i18n.Localizer) Model {
	if loc == nil {
		loc = i18n.New("en")
	}
	clean, _ := ossfs.CleanPrefix(startPrefix)
	if clean != "" && !strings.HasSuffix(clean, "/") {
		clean += "/"
	}
	return Model{
		profiles: profiles,
		prefix:   clean,
		loc:      loc,
		width:    100,
		height:   24,
		loading:  len(profiles) > 0,
	}
}

// Init은 첫 디렉터리 목록 조회 명령을 시작한다.
func (m Model) Init() tea.Cmd {
	if len(m.profiles) == 0 {
		return nil
	}
	return m.loadCmd()
}

// Lang은 현재 TUI 표시 언어 코드를 반환한다.
func (m Model) Lang() string {
	return m.loc.Lang()
}

func (m Model) currentProfile() (ProfileEntry, bool) {
	if len(m.profiles) == 0 || m.profileIdx < 0 || m.profileIdx >= len(m.profiles) {
		return ProfileEntry{}, false
	}
	return m.profiles[m.profileIdx], true
}

func (m Model) loadCmd() tea.Cmd {
	prof, ok := m.currentProfile()
	if !ok {
		return nil
	}
	prefix := m.prefix
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		page, err := prof.Store.List(ctx, ossfs.ListOptions{Prefix: prefix})
		if err != nil {
			return listLoadedMsg{prefix: prefix, err: err}
		}
		items := make([]listItem, 0, len(page.Prefixes)+len(page.Objects))
		for _, p := range page.Prefixes {
			rel := strings.TrimSuffix(strings.TrimPrefix(p, prefix), "/")
			items = append(items, listItem{
				isDir: true,
				key:   p,
				name:  rel + "/",
			})
		}
		for _, obj := range page.Objects {
			rel := strings.TrimPrefix(obj.Key, prefix)
			if rel == "" {
				continue
			}
			items = append(items, listItem{
				isDir: false,
				key:   obj.Key,
				name:  rel,
				info:  obj,
			})
		}
		return listLoadedMsg{prefix: prefix, items: items}
	}
}

func (m Model) deleteCmd(key string) tea.Cmd {
	prof, ok := m.currentProfile()
	if !ok {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		err := prof.Store.Delete(ctx, key)
		return deletedMsg{key: key, err: err}
	}
}

func (m Model) statCmd(key string) tea.Cmd {
	prof, ok := m.currentProfile()
	if !ok {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		info, err := prof.Store.Stat(ctx, key)
		return statLoadedMsg{key: key, info: info, err: err}
	}
}

func (m *Model) applyFilter() {
	query := strings.ToLower(strings.TrimSpace(m.filterText))
	if query == "" {
		m.filtered = append([]listItem(nil), m.items...)
	} else {
		out := make([]listItem, 0, len(m.items))
		for _, item := range m.items {
			if strings.Contains(strings.ToLower(item.name), query) || strings.Contains(strings.ToLower(item.key), query) {
				out = append(out, item)
			}
		}
		m.filtered = out
	}
	if m.cursor >= len(m.filtered) {
		m.cursor = len(m.filtered) - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
}

func (m *Model) pushActivity(entry string) {
	m.activity = append([]string{entry}, m.activity...)
	if len(m.activity) > 5 {
		m.activity = m.activity[:5]
	}
}

func (m *Model) cycleLanguage() {
	langs := i18n.SupportedLanguages()
	if len(langs) <= 1 {
		return
	}
	cur := m.loc.Lang()
	nextIdx := 0
	for i, l := range langs {
		if l == cur {
			nextIdx = (i + 1) % len(langs)
			break
		}
	}
	m.loc = i18n.New(langs[nextIdx])
	m.status = m.loc.T("tui.status.lang_changed", map[string]any{"Lang": langs[nextIdx]})
	m.pushActivity(m.status)
}

// Update는 키 입력과 비동기 메시지를 처리해 다음 상태를 반환한다.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil

	case listLoadedMsg:
		m.loading = false
		if msg.err != nil {
			m.status = msg.err.Error()
			m.pushActivity("ERR: " + msg.err.Error())
			return m, nil
		}
		m.items = msg.items
		m.applyFilter()
		m.status = m.loc.T("tui.status.loaded", map[string]any{"Count": len(m.filtered)})
		return m, nil

	case deletedMsg:
		if msg.err != nil {
			m.status = msg.err.Error()
			m.pushActivity("ERR: " + msg.err.Error())
			return m, nil
		}
		if m.detailInfo != nil && m.detailInfo.Key == msg.key {
			m.detailInfo = nil
		}
		m.status = m.loc.T("tui.status.deleted", map[string]any{"Key": msg.key})
		m.pushActivity(m.status)
		m.loading = true
		return m, m.loadCmd()

	case statLoadedMsg:
		if msg.err != nil {
			m.status = msg.err.Error()
			m.pushActivity("ERR: " + msg.err.Error())
			return m, nil
		}
		info := msg.info
		m.detailInfo = &info
		m.status = m.loc.T("tui.status.inspected", map[string]any{"Key": msg.key})
		m.pushActivity(m.status)
		return m, nil

	case tea.KeyMsg:
		// 삭제 확인 모달 처리
		if m.confirmDel {
			switch msg.String() {
			case "y", "Y":
				target := m.delTarget.key
				m.confirmDel = false
				return m, m.deleteCmd(target)
			case "n", "N", "esc":
				m.confirmDel = false
				m.status = m.loc.T("tui.status.cancelled")
				return m, nil
			}
			return m, nil
		}

		// 필터 입력 모드 처리
		if m.filterMode {
			switch msg.String() {
			case "esc", "enter":
				m.filterMode = false
				return m, nil
			case "backspace":
				if len(m.filterText) > 0 {
					runes := []rune(m.filterText)
					m.filterText = string(runes[:len(runes)-1])
					m.applyFilter()
				}
				return m, nil
			default:
				if msg.Type == tea.KeyRunes {
					m.filterText += string(msg.Runes)
					m.applyFilter()
				}
				return m, nil
			}
		}

		// 일반 탐색 모드
		switch msg.String() {
		case "q", "ctrl+c":
			return m, tea.Quit
		case "up", "k":
			if m.cursor > 0 {
				m.cursor--
			}
			return m, nil
		case "down", "j":
			if m.cursor < len(m.filtered)-1 {
				m.cursor++
			}
			return m, nil
		case "enter", "l":
			if m.cursor >= 0 && m.cursor < len(m.filtered) && m.filtered[m.cursor].isDir {
				m.prefix = m.filtered[m.cursor].key
				m.filterText = ""
				m.cursor = 0
				m.loading = true
				return m, m.loadCmd()
			}
			return m, nil
		case "backspace", "h":
			if m.prefix != "" {
				trimmed := strings.TrimSuffix(m.prefix, "/")
				if idx := strings.LastIndex(trimmed, "/"); idx >= 0 {
					m.prefix = trimmed[:idx+1]
				} else {
					m.prefix = ""
				}
				m.filterText = ""
				m.cursor = 0
				m.loading = true
				return m, m.loadCmd()
			}
			return m, nil
		case "/":
			m.filterMode = true
			return m, nil
		case "r":
			m.loading = true
			return m, m.loadCmd()
		case "p":
			if len(m.profiles) > 1 {
				m.profileIdx = (m.profileIdx + 1) % len(m.profiles)
				m.prefix = ""
				m.filterText = ""
				m.cursor = 0
				m.loading = true
				return m, m.loadCmd()
			}
			return m, nil
		case "i":
			if m.cursor >= 0 && m.cursor < len(m.filtered) && !m.filtered[m.cursor].isDir {
				return m, m.statCmd(m.filtered[m.cursor].key)
			}
			return m, nil
		case "d":
			if m.cursor >= 0 && m.cursor < len(m.filtered) && !m.filtered[m.cursor].isDir {
				m.confirmDel = true
				m.delTarget = m.filtered[m.cursor]
			}
			return m, nil
		case "L":
			m.cycleLanguage()
			return m, nil
		}
	}
	return m, nil
}

// View는 목록 패널, 상세 메타데이터 패널, 하단 도움말/상태바를 렌더링한다.
// lipgloss의 폭 계산은 CJK 전각 문자 너비를 반영해 정렬을 유지한다.
func (m Model) View() string {
	profName := "-"
	if p, ok := m.currentProfile(); ok {
		profName = p.Name
	}
	displayPrefix := "/"
	if m.prefix != "" {
		displayPrefix = "/" + m.prefix
	}

	header := headerStyle.Render(fmt.Sprintf("%s  |  %s: %s  |  %s: %s  |  lang: %s",
		m.loc.T("tui.title"),
		m.loc.T("tui.header.profile"), profName,
		m.loc.T("tui.header.prefix"), displayPrefix,
		m.loc.Lang(),
	))

	totalWidth := m.width
	if totalWidth < 60 {
		totalWidth = 80
	}
	listWidth := totalWidth/2 - 2
	detailWidth := totalWidth - listWidth - 6

	var listLines []string
	if m.filterMode || m.filterText != "" {
		listLines = append(listLines, fmt.Sprintf("%s: %s", m.loc.T("tui.filter.label"), m.filterText))
	}
	if m.loading {
		listLines = append(listLines, m.loc.T("tui.loading"))
	} else if len(m.filtered) == 0 {
		listLines = append(listLines, m.loc.T("tui.empty"))
	} else {
		for i, item := range m.filtered {
			line := item.name
			if !item.isDir {
				line = fmt.Sprintf("%s  (%s)", item.name, formatBytes(item.info.Size))
			}
			if i == m.cursor {
				line = selectedStyle.Width(listWidth - 2).Render("> " + line)
			} else {
				line = "  " + line
			}
			listLines = append(listLines, line)
		}
	}

	detailLines := []string{m.loc.T("tui.detail.title"), ""}
	if m.cursor >= 0 && m.cursor < len(m.filtered) {
		sel := m.filtered[m.cursor]
		if sel.isDir {
			detailLines = append(detailLines, fmt.Sprintf("%s: %s", m.loc.T("cli.stat.key"), sel.key))
			detailLines = append(detailLines, fmt.Sprintf("%s: DIR", m.loc.T("cli.stat.type")))
		} else {
			info := sel.info
			if m.detailInfo != nil && m.detailInfo.Key == sel.key {
				info = *m.detailInfo
			}
			detailLines = append(detailLines,
				fmt.Sprintf("%s: %s", m.loc.T("cli.stat.key"), info.Key),
				fmt.Sprintf("%s: %s (%d B)", m.loc.T("cli.stat.size"), formatBytes(info.Size), info.Size),
			)
			if !info.ModTime.IsZero() {
				detailLines = append(detailLines, fmt.Sprintf("%s: %s", m.loc.T("cli.stat.mod_time"), info.ModTime.Local().Format(time.DateTime)))
			}
			if info.ETag != "" {
				detailLines = append(detailLines, fmt.Sprintf("%s: %s", m.loc.T("cli.stat.etag"), info.ETag))
			}
			if info.Checksums.MD5 != "" {
				detailLines = append(detailLines, fmt.Sprintf("%s: %s", m.loc.T("cli.stat.md5"), info.Checksums.MD5))
			}
			if info.Checksums.SHA256 != "" {
				detailLines = append(detailLines, fmt.Sprintf("%s: %s", m.loc.T("cli.stat.sha256"), info.Checksums.SHA256))
			}
			if info.MultipartPartCount > 1 {
				detailLines = append(detailLines, fmt.Sprintf("%s: %d", m.loc.T("cli.stat.parts"), info.MultipartPartCount))
			}

			// 1계층: HTTP 표준 시스템 메타데이터
			var sysLines []string
			if info.ContentType != "" {
				sysLines = append(sysLines, fmt.Sprintf("  %s: %s", m.loc.T("cli.stat.type"), info.ContentType))
			}
			if info.CacheControl != "" {
				sysLines = append(sysLines, fmt.Sprintf("  %s: %s", m.loc.T("cli.stat.cache_control"), info.CacheControl))
			}
			if info.ContentEncoding != "" {
				sysLines = append(sysLines, fmt.Sprintf("  %s: %s", m.loc.T("cli.stat.content_encoding"), info.ContentEncoding))
			}
			if info.ContentDisposition != "" {
				sysLines = append(sysLines, fmt.Sprintf("  %s: %s", m.loc.T("cli.stat.content_disposition"), info.ContentDisposition))
			}
			if info.ContentLanguage != "" {
				sysLines = append(sysLines, fmt.Sprintf("  %s: %s", m.loc.T("cli.stat.content_language"), info.ContentLanguage))
			}
			if info.Expires != nil {
				sysLines = append(sysLines, fmt.Sprintf("  %s: %s", m.loc.T("cli.stat.expires"), info.Expires.UTC().Format(time.RFC3339)))
			}
			if len(sysLines) > 0 {
				detailLines = append(detailLines, "", "["+m.loc.T("cli.meta.section_system")+"]")
				detailLines = append(detailLines, sysLines...)
			}

			// 2계층: 읽기 전용 운영 메타데이터
			var opLines []string
			if info.StorageClass != "" {
				opLines = append(opLines, fmt.Sprintf("  %s: %s", m.loc.T("cli.stat.storage_class"), info.StorageClass))
			}
			if info.VersionID != "" {
				opLines = append(opLines, fmt.Sprintf("  %s: %s", m.loc.T("cli.stat.version_id"), info.VersionID))
			}
			if info.Encryption != "" {
				opLines = append(opLines, fmt.Sprintf("  %s: %s", m.loc.T("cli.stat.encryption"), info.Encryption))
			}
			if len(opLines) > 0 {
				detailLines = append(detailLines, "", "["+m.loc.T("cli.meta.section_operational")+"]")
				detailLines = append(detailLines, opLines...)
			}

			// 3계층: 사용자 지정 메타데이터 (내부 예약 키 제외)
			userMeta := ossfs.FilterUserMetadata(info.Metadata)
			if len(userMeta) > 0 {
				keys := make([]string, 0, len(userMeta))
				for k := range userMeta {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				detailLines = append(detailLines, "", "["+m.loc.T("cli.meta.section_user")+"]")
				for _, k := range keys {
					detailLines = append(detailLines, fmt.Sprintf("  %s=%s", k, userMeta[k]))
				}
			}
		}
	}
	if len(m.activity) > 0 {
		detailLines = append(detailLines, "", m.loc.T("tui.activity.title"))
		detailLines = append(detailLines, m.activity...)
	}

	leftPanel := panelStyle.Width(listWidth).Render(strings.Join(listLines, "\n"))
	rightPanel := panelStyle.Width(detailWidth).Render(strings.Join(detailLines, "\n"))
	body := lipgloss.JoinHorizontal(lipgloss.Top, leftPanel, rightPanel)

	var footer string
	if m.confirmDel {
		footer = warnStyle.Render(m.loc.T("tui.confirm_delete", map[string]any{"Key": m.delTarget.key}))
	} else {
		footer = helpStyle.Render(m.loc.T("tui.help"))
		if m.status != "" {
			footer = m.status + "\n" + footer
		}
	}

	return lipgloss.JoinVertical(lipgloss.Left, header, body, footer)
}

func formatBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

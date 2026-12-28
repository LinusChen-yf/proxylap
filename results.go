package main

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// results 是测完后的结果界面。
type results struct {
	r             report
	tab           int // 0 是总览，后面每个网站一个
	top           int // 从第几个节点开始显示
	width, height int
}

func (m *results) Init() tea.Cmd { return nil }

func (m *results) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch k := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = k.Width, k.Height
	case tea.KeyPressMsg:
		tabs := len(m.r.Sites) + 1
		switch s := k.String(); s {
		case "q", "esc", "ctrl+c", "enter":
			return m, tea.Quit
		case "right", "tab", "l":
			m.tab, m.top = (m.tab+1)%tabs, 0
		case "left", "shift+tab", "h":
			m.tab, m.top = (m.tab+tabs-1)%tabs, 0
		case "down", "j":
			m.top++
		case "up", "k":
			m.top--
		case "pgdown", "space":
			m.top += m.room()
		case "pgup":
			m.top -= m.room()
		default:
			if len(s) == 1 && s[0] >= '1' && int(s[0]-'1') < tabs {
				m.tab, m.top = int(s[0]-'1'), 0
			}
		}
	}
	m.top = max(0, min(m.top, len(m.r.Rows)-m.room()))
	return m, nil
}

// room 是表格能显示几行节点。
func (m *results) room() int {
	return max(3, m.height-8-len(m.r.notes(m.tab, m.width)))
}

func (m *results) View() tea.View {
	var s strings.Builder
	s.WriteString("\n ")
	for i := range len(m.r.Sites) + 1 {
		name := "总览"
		if i > 0 {
			name = m.r.Sites[i-1].Name
		}
		style := lipgloss.NewStyle().Padding(0, 2)
		if i == m.tab {
			style = style.Bold(true).Foreground(lipgloss.Color("#ffffff")).Background(lipgloss.Color("#1f6feb"))
		} else {
			style = style.Foreground(dim)
		}
		s.WriteString(style.Render(name) + " ")
	}
	s.WriteString("\n\n")
	lines := m.r.table(m.tab, m.width)
	body := lines[1:]
	end := min(len(body), m.top+m.room())
	s.WriteString(lines[0] + "\n" + strings.Join(body[min(m.top, end):end], "\n") + "\n\n")
	for _, n := range m.r.notes(m.tab, m.width) {
		s.WriteString(n + "\n")
	}
	help := "  ← → 切换   q 退出"
	if len(body) > m.room() {
		help = fmt.Sprintf("  ← → 切换   ↑ ↓ 滚动（%d–%d，共 %d 个）   q 退出", m.top+1, end, len(body))
	}
	s.WriteString(paint(dim, help))
	v := tea.NewView(s.String())
	v.AltScreen = true
	v.WindowTitle = "proxylap"
	return v
}

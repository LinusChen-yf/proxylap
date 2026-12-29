package main

import (
	"context"
	"image/color"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
)

var green, yellow, red, accent, dim, track color.Color

func pickColors(dark bool) {
	c := lipgloss.LightDark(dark)
	hex := lipgloss.Color
	green, yellow, red = c(hex("#1a7f37"), hex("#3fb950")), c(hex("#9a6700"), hex("#e3b341")), c(hex("#cf222e"), hex("#f85149"))
	accent, dim, track = c(hex("#0969da"), hex("#58a6ff")), c(hex("#6e7781"), hex("#8b949e")), c(hex("#d8dee4"), hex("#30363d"))
}

func paint(c color.Color, s string) string { return lipgloss.NewStyle().Foreground(c).Render(s) }
func bold(s string) string                 { return lipgloss.NewStyle().Bold(true).Render(s) }

// grade 按两条界线给颜色，数值越小越好。
func grade(v, good, fair float64) color.Color {
	switch {
	case v <= good:
		return green
	case v <= fair:
		return yellow
	}
	return red
}

func scoreColor(s float64) color.Color { return grade(-s, -69.5, -49.5) }

// bar 画一根精确到八分之一格的条，后面是灰色的底。
func bar(share float64, width int, c color.Color) string {
	eighths := int(max(0, min(1, share))*float64(width*8) + .5)
	s := strings.Repeat("█", eighths/8)
	if eighths%8 > 0 {
		s += string([]rune("▏▎▍▌▋▊▉")[eighths%8-1])
	}
	return lipgloss.NewStyle().Foreground(c).Background(track).Render(s + strings.Repeat(" ", width-lipgloss.Width(s)))
}

func pad(s string, width int) string {
	return s + strings.Repeat(" ", max(0, width-lipgloss.Width(s)))
}

// ask 显示一组问题，按键提示换成中文。
func ask(ctx context.Context, fields ...huh.Field) error {
	k := huh.NewDefaultKeyMap()
	help := func(b *key.Binding, keys, text string) { b.SetHelp(keys, text) }
	for _, b := range []*key.Binding{&k.Input.Submit, &k.Input.Next, &k.Confirm.Submit, &k.Confirm.Next, &k.MultiSelect.Submit, &k.MultiSelect.Next} {
		help(b, "回车", "确定")
	}
	help(&k.Input.Prev, "shift+tab", "上一项")
	help(&k.Confirm.Prev, "shift+tab", "上一项")
	help(&k.MultiSelect.Prev, "shift+tab", "上一项")
	help(&k.Confirm.Toggle, "←/→", "切换")
	help(&k.Confirm.Accept, "y", "是")
	help(&k.Confirm.Reject, "n", "否")
	help(&k.MultiSelect.Toggle, "空格", "选中或取消")
	help(&k.MultiSelect.Up, "↑", "上移")
	help(&k.MultiSelect.Down, "↓", "下移")
	help(&k.MultiSelect.Filter, "/", "搜索")
	help(&k.MultiSelect.SetFilter, "esc", "搜索完成")
	help(&k.MultiSelect.ClearFilter, "esc", "清除搜索")
	help(&k.MultiSelect.SelectAll, "ctrl+a", "全选")
	help(&k.MultiSelect.SelectNone, "ctrl+a", "全不选")
	return huh.NewForm(huh.NewGroup(fields...)).WithKeyMap(k).WithTheme(huh.ThemeFunc(huh.ThemeCharm)).RunWithContext(ctx)
}

// confirm 问一个是或否的问题，yes 是默认选中的答案。
func confirm(ctx context.Context, title, description string, yes bool) (bool, error) {
	err := ask(ctx, huh.NewConfirm().Title(title).Description(description).Affirmative("是").Negative("否").Value(&yes))
	return yes, err
}

package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

type tick struct{}
type finished struct{}

type progress struct {
	b     *bench
	stop  context.CancelFunc
	width int
	quit  bool // 按了 Ctrl+C，不看结果
	ended bool
}

func nextTick() tea.Cmd {
	return tea.Tick(200*time.Millisecond, func(time.Time) tea.Msg { return tick{} })
}

func (p *progress) Init() tea.Cmd { return nextTick() }

func (p *progress) Update(m tea.Msg) (tea.Model, tea.Cmd) {
	switch m := m.(type) {
	case tea.WindowSizeMsg:
		p.width = m.Width
	case tick:
		return p, nextTick()
	case finished:
		return p, tea.Quit
	case tea.KeyPressMsg:
		switch m.String() {
		case "ctrl+c":
			p.quit, p.ended = true, true
			p.stop()
		case "q":
			p.ended = true
			p.stop()
		}
	}
	return p, nil
}

func (p *progress) View() tea.View {
	b := p.b
	b.mu.Lock()
	defer b.mu.Unlock()
	width := max(20, min(50, p.width-30))
	var s strings.Builder
	share := 0.0
	if b.round <= 0 {
		counted, title := "", "准备中"
		if b.round == racing {
			title = "最后一步"
		}
		if b.all > 0 {
			share = float64(b.done) / float64(b.all)
			counted = fmt.Sprintf("%d/%d", b.done, b.all)
		}
		fmt.Fprintf(&s, "\n  %s  %s\n\n  %s  %s\n", bold(title), b.stage, bar(share, width, accent), counted)
	} else {
		passed, total := float64(b.passed), float64(max(1, b.total))
		share = passed / total
		left := ""
		if passed >= float64(min(b.all, 5)) {
			left = "大约还要 " + minutes(time.Since(b.began).Minutes()/passed*(total-passed)+b.tail)
		}
		fmt.Fprintf(&s, "\n  %s  第 %d/%d 轮\n\n  %s  %.0f%%  %s\n", bold("正在测试"), b.round, b.rounds, bar(share, width, accent), share*100, left)
	}
	var names []string
	for _, n := range b.nodes {
		if b.busy[n] {
			names = append(names, n.Name)
		}
	}
	line := func(t string) { fmt.Fprintf(&s, "\n  %s", paint(dim, ansi.Truncate(t, max(20, p.width-4), "…"))) }
	if p.ended {
		line("正在收尾…")
	} else {
		line("正在测 " + strings.Join(names, "、"))
		line(fmt.Sprintf("已用流量 %.0f MB", float64(b.bytes.Load())/1e6))
		line("可以照常上网，别下载大文件")
		s.WriteString("\n")
		line("q 提前结束，看已经测到的结果   Ctrl+C 退出")
	}
	v := tea.NewView(s.String() + "\n")
	v.ProgressBar = tea.NewProgressBar(tea.ProgressBarDefault, int(share*100))
	return v
}

func minutes(m float64) string {
	if m < 1 {
		return "不到 1 分钟"
	}
	return fmt.Sprintf("%.0f 分钟", m)
}

// watch 跑测试并显示进度。screen 表示输出到终端，可以画进度条。
func watch(ctx context.Context, b *bench, screen bool) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan struct{})
	if !screen {
		go func() { b.run(ctx); close(done) }()
		logRounds(b, done)
		return nil
	}
	p := &progress{b: b, stop: stop, width: 80}
	program := tea.NewProgram(p)
	go func() { b.run(ctx); close(done); program.Send(finished{}) }()
	_, err := program.Run()
	stop()
	<-done
	if p.quit {
		return context.Canceled
	}
	return err
}

// logRounds 每换一轮写一行，直到测完。
func logRounds(b *bench, done chan struct{}) {
	shown := -2 // 和哪个阶段都不一样
	for {
		select {
		case <-done:
			return
		case <-time.After(200 * time.Millisecond):
		}
		b.mu.Lock()
		round, started := b.round, b.all > 0
		b.mu.Unlock()
		if !started || round == shown {
			continue
		}
		switch shown = round; round {
		case 0:
			fmt.Println("准备中…")
		case racing:
			fmt.Println("单线程测速…")
		default:
			fmt.Printf("第 %d/%d 轮\n", round, b.rounds)
		}
	}
}

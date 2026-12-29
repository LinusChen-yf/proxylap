package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"image/color"
	"os"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
)

// row 是一个节点的成绩。
type row struct {
	Node  *node
	Score float64
	Out   int     // 第几轮后被淘汰，0 是测满了
	Sites []stats // 每个网站一个
	Speed *speed  // 没有测速时是空的
	raw   [][]load
}

type report struct {
	At      time.Time
	Rounds  int
	Sites   []site
	Rows    []row // 按综合评分排好
	Skipped []*node
	MB      float64
}

// report 汇总测到的结果。
func (b *bench) report() report {
	b.mu.Lock()
	defer b.mu.Unlock()
	r := report{At: b.at, Sites: b.sites, MB: float64(b.bytes.Load()) / 1e6}
	for _, n := range b.nodes {
		s := b.samples[n]
		if s == nil {
			if n.Skip == "" {
				n.Skip = "没有测完"
			}
			r.Skipped = append(r.Skipped, n)
			continue
		}
		for _, l := range s {
			r.Rounds = max(r.Rounds, len(l)) // 提前结束时比原定的少
		}
		x := row{Node: n, Out: b.out[n], raw: s}
		x.Sites, x.Score = overall(s)
		if v, ok := b.speeds[n]; ok {
			x.Speed = &v
			if v.OK || !v.refused() { // 测速网站不肯给的，不怪节点，只看网页
				x.Score = .7*x.Score + .3*v.score()
			}
		}
		r.Rows = append(r.Rows, x)
	}
	slices.SortStableFunc(r.Rows, func(a, b row) int { return cmp.Or(later(a, b), cmp.Compare(b.Score, a.Score)) })
	return r
}

// later 让测得多的排在前面。只测了一两轮的分数靠运气，不能和测满的混着排。
func later(a, b row) int {
	if a.Out == 0 || b.Out == 0 {
		return cmp.Compare(a.Out, b.Out)
	}
	return cmp.Compare(b.Out, a.Out)
}

// save 把结果写成 JSON，带着每一次请求的数据。
func (r report) save(file string) (err error) {
	type siteJSON struct {
		Name string `json:"name"`
		URL  string `json:"url"`
		stats
		Samples []load `json:"samples"`
	}
	type nodeJSON struct {
		Name  string     `json:"name"`
		Kind  string     `json:"kind"`
		Score float64    `json:"score"`
		Speed *speed     `json:"speed,omitempty"`
		Sites []siteJSON `json:"sites"`
	}
	nodes := []nodeJSON{}
	for _, x := range r.Rows {
		n := nodeJSON{Name: x.Node.Name, Kind: x.Node.Kind, Score: x.Score, Speed: x.Speed}
		for i, s := range x.Sites {
			n.Sites = append(n.Sites, siteJSON{r.Sites[i].Name, r.Sites[i].URL, s, x.raw[i]})
		}
		nodes = append(nodes, n)
	}
	skipped := map[string]string{}
	for _, n := range r.Skipped {
		skipped[n.Name] = n.Skip
	}
	defer func() {
		if err != nil {
			err = fmt.Errorf("结果没有存成文件：%w", err)
		}
	}()
	b, err := json.MarshalIndent(object{"at": r.At.Format(time.RFC3339), "rounds": r.Rounds, "megabytes": r.MB, "nodes": nodes, "skipped": skipped}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(file, b, 0o644)
}

// canSave 在开测之前确认结果存得进这个文件，不改动已有的内容。
func canSave(file string) error {
	_, missing := os.Lstat(file)
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return fmt.Errorf("结果存不进这个文件：%w", err)
	}
	f.Close()
	if missing != nil {
		os.Remove(file)
	}
	return nil
}

// tabs 是每个标签的名字：总览，每个网站一个，最后是测速。
func (r report) tabs() []string {
	l := []string{"总览"}
	for _, s := range r.Sites {
		l = append(l, s.Name)
	}
	if r.raced() {
		l = append(l, "单线程测速")
	}
	return l
}

func (r report) raced() bool {
	return slices.ContainsFunc(r.Rows, func(x row) bool { return x.Speed != nil })
}

// table 的第一行是表头，后面一行一个节点。tab 是 tabs 里的第几个。
func (r report) table(tab, width int) []string {
	switch {
	case tab == 0:
		return r.overview(width)
	case tab > len(r.Sites):
		return r.speedTable(width)
	}
	return r.siteTable(tab-1, width)
}

func (r report) overview(width int) []string {
	extra, raced := 2*column, r.raced() // 后面再列出延迟和请求用时，测了速的也列出速度
	if raced {
		extra += column + 2
	}
	name := min(r.nameWidth(), max(8, width-34-extra))
	size := max(10, min(40, width-name-16-extra))
	head := "      " + pad("节点", name+2) + pad("综合评分", size+7) + pad("延迟", column) + pad("请求用时", column)
	if raced {
		head += "单线程速度"
	}
	out := []string{paint(dim, strings.TrimRight(head, " "))}
	for i, x := range r.Rows {
		line := "  " + paint(dim, fmt.Sprintf("%2d  ", i+1)) + fit(x.Node.Name, name) + scoreBar(x.Score, size)
		var latency, full, sites float64
		for _, s := range x.Sites {
			if s.Failed < s.Loads {
				latency, full, sites = latency+s.Latency, full+s.Full, sites+1
			}
		}
		sites = max(1, sites)
		line += "  " + millis(latency/sites, .8, 1.5) + millis(full/sites, 1, 2)
		if raced {
			line += mbps(x.Speed)
		}
		out = append(out, strings.TrimRight(line, " "))
	}
	return out
}

func (r report) speedTable(width int) []string {
	name := min(r.nameWidth(), max(8, width-58))
	size := max(6, min(20, width-name-50))
	out := []string{paint(dim, "  "+pad("节点", name+2)+pad("评分", size+7)+pad("速度", column+2)+pad("最长停顿", column)+"下载")}
	rows := slices.DeleteFunc(slices.Clone(r.Rows), func(x row) bool { return x.Speed == nil })
	slices.SortStableFunc(rows, func(a, b row) int { return cmp.Compare(b.Speed.Mbps, a.Speed.Mbps) })
	for _, x := range rows {
		s := x.Speed
		score := scoreBar(s.score(), size)
		if s.refused() {
			score = pad("", size+5)
		}
		line := "  " + fit(x.Node.Name, name) + score + "  " + pad(mbps(s), column+2)
		if s.OK {
			line += cell(s.Stall, .2, .4, fmt.Sprintf("%.0f ms", s.Stall*1000)) + fmt.Sprintf("%.0f MB", s.MB)
		} else {
			line += paint(dim, s.Err)
		}
		out = append(out, line)
	}
	return out
}

// column 是表格里一个数字的宽度。
const column = 11

func cell(v, good, fair float64, text string) string {
	return pad(paint(grade(v, good, fair), "●")+" "+text, column)
}

// millis 把秒显示成毫秒。
func millis(v, good, fair float64) string {
	switch {
	case v == 0: // 一次都没成功
		return cell(limit, good, fair, "—")
	case v >= limit:
		return cell(v, good, fair, "超时")
	}
	return cell(v, good, fair, fmt.Sprintf("%.0f ms", v*1000))
}

func mbps(s *speed) string {
	switch {
	case s == nil || s.refused():
		return "—"
	case !s.OK:
		return cell(limit, 0, 0, "失败")
	}
	return pad(paint(scoreColor(s.score()), "●")+fmt.Sprintf(" %.1f Mbps", s.Mbps), column)
}

// siteTable 是一个网站的数据，按这个网站的评分排。
func (r report) siteTable(at, width int) []string {
	name := min(r.nameWidth(), max(8, width-66))
	size := max(6, min(20, width-name-60))
	head := "  " + pad("节点", name+2) + pad("评分", size+7)
	for _, h := range []string{"延迟", "请求用时", "最慢一次", "失败"} {
		head += pad(h, column)
	}
	out := []string{paint(dim, strings.TrimRight(head, " "))}
	rows := slices.Clone(r.Rows)
	slices.SortStableFunc(rows, func(a, b row) int {
		return cmp.Or(later(a, b), cmp.Compare(b.Sites[at].Score, a.Sites[at].Score))
	})
	for _, x := range rows {
		s := x.Sites[at]
		out = append(out, strings.TrimRight("  "+fit(x.Node.Name, name)+scoreBar(s.Score, size)+"  "+
			millis(s.Latency, .8, 1.5)+millis(s.Full, 1, 2)+millis(s.Slowest, 2, 4)+cell(float64(s.Failed), 0, 0, fmt.Sprint(s.Failed)), " "))
	}
	return out
}

func (r report) nameWidth() int {
	w := 8
	for _, x := range r.Rows {
		w = max(w, lipgloss.Width(x.Node.Name))
	}
	return w
}

// fit 把名字截短或补齐到 width，后面空两格。
func fit(name string, width int) string { return pad(ansi.Truncate(name, width, "…"), width+2) }

func scoreBar(score float64, width int) string {
	c := scoreColor(score)
	return bar(score/100, width, c) + "  " + bold(paint(c, fmt.Sprintf("%3.0f", score)))
}

// notes 是表格下面的说明，只有总览有。
func (r report) notes(tab, width int) []string {
	if tab != 0 {
		return nil
	}
	var l []string
	add := func(c color.Color, s string) {
		for line := range strings.SplitSeq(ansi.Wrap(s, max(30, width-4), "，。：、"), "\n") {
			l = append(l, "  "+paint(c, line))
		}
	}
	add(dim, fmt.Sprintf("%s · %d 轮 · 用了 %.0f MB", r.At.Format("2006-01-02 15:04"), r.Rounds, r.MB))
	if slices.ContainsFunc(r.Rows, func(x row) bool { return x.Out > 0 }) {
		add(dim, "节点多，"+cutting(len(r.Rows), r.Rounds)+"。没测满的排在后面，分数只作参考。加上 -all 可以全部测满")
	}
	for _, n := range r.Skipped {
		add(dim, "没测 "+n.Name+"："+n.Skip)
	}
	return append(l, "")
}

// show 先打开结果界面（能交互时），退出后把结果留在终端里。
func (r report) show(ctx context.Context, interactive bool) error {
	if interactive {
		if _, err := tea.NewProgram(&results{r: r, width: 100, height: 30}, tea.WithContext(ctx)).Run(); err != nil {
			return err
		}
	}
	width := 100
	if w, _, err := term.GetSize(os.Stdout.Fd()); err == nil {
		width = w
	}
	r.print(width)
	return nil
}

// print 把所有结果写到终端，之后还能往上翻。
func (r report) print(width int) {
	for i, name := range r.tabs() {
		lipgloss.Println("\n  " + bold(name) + "\n" + strings.Join(r.table(i, width), "\n") + "\n")
		if i == 0 {
			lipgloss.Println(strings.Join(r.notes(0, width), "\n"))
		}
	}
}

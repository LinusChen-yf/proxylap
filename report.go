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
	raw   [][]sample
}

type report struct {
	At      time.Time
	Rounds  int
	Browser string // 空的表示只做了请求测试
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
	if b.browser != nil {
		r.Browser = b.browser.name
	}
	for _, n := range b.nodes {
		s := b.samples[n]
		if s == nil {
			if err := b.broken[n]; err != nil {
				n.Skip = "浏览器出错：" + err.Error()
			} else if n.Skip == "" {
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

// save 把结果写成 JSON，带着每一次打开的数据。
func (r report) save(file string) (err error) {
	type siteJSON struct {
		Name string `json:"name"`
		URL  string `json:"url"`
		stats
		Samples []sample `json:"samples"`
	}
	type nodeJSON struct {
		Name  string     `json:"name"`
		Kind  string     `json:"kind"`
		Score float64    `json:"score"`
		Sites []siteJSON `json:"sites"`
	}
	nodes := []nodeJSON{}
	for _, x := range r.Rows {
		n := nodeJSON{Name: x.Node.Name, Kind: x.Node.Kind, Score: x.Score}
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
	b, err := json.MarshalIndent(object{"at": r.At.Format(time.RFC3339), "rounds": r.Rounds, "browser": r.Browser, "megabytes": r.MB, "nodes": nodes, "skipped": skipped}, "", "  ")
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

// table 的第一行是表头，后面一行一个节点。tab 是 0 时为总览，后面每个网站一个。
func (r report) table(tab, width int) []string {
	if tab == 0 {
		return r.overview(width)
	}
	return r.siteTable(tab-1, width)
}

func (r report) overview(width int) []string {
	name := min(r.nameWidth(), max(8, width-34))
	size := max(10, min(40, width-name-16))
	out := []string{paint(dim, "      "+pad("节点", name+2)+"综合评分")}
	for i, x := range r.Rows {
		out = append(out, "  "+paint(dim, fmt.Sprintf("%2d  ", i+1))+fit(x.Node.Name, name)+scoreBar(x.Score, size))
	}
	return out
}

// siteTable 是一个网站的数据，按这个网站的评分排。
func (r report) siteTable(at, width int) []string {
	name := min(r.nameWidth(), max(8, width-66))
	size := max(6, min(20, width-name-60))
	const column = 11
	head := "  " + pad("节点", name+2) + pad("评分", size+7)
	for _, h := range []string{"首次打开", "再次打开", "最慢一次", "失败"} {
		head += pad(h, column)
	}
	out := []string{paint(dim, strings.TrimRight(head, " "))}
	cell := func(v, good, fair float64, text string) string {
		return pad(paint(grade(v, good, fair), "●")+" "+text, column)
	}
	seconds := func(v, good, fair float64) string {
		switch {
		case v == 0: // 一次都没打开
			return cell(limit, good, fair, "—")
		case v >= limit:
			return cell(v, good, fair, "超过 20")
		}
		return cell(v, good, fair, fmt.Sprintf("%.2f", v))
	}
	rows := slices.Clone(r.Rows)
	slices.SortStableFunc(rows, func(a, b row) int {
		return cmp.Or(later(a, b), cmp.Compare(b.Sites[at].Score, a.Sites[at].Score))
	})
	for _, x := range rows {
		s := x.Sites[at]
		out = append(out, strings.TrimRight("  "+fit(x.Node.Name, name)+scoreBar(s.Score, size)+"  "+
			seconds(s.First, 1, 2)+seconds(s.Again, .5, 1)+seconds(s.Slowest, 4, 8)+cell(float64(s.Failed), 0, 0, fmt.Sprint(s.Failed)), " "))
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

// notes 是表格下面的说明。
func (r report) notes(tab, width int) []string {
	var l []string
	add := func(c color.Color, s string) {
		for line := range strings.SplitSeq(ansi.Wrap(s, max(30, width-4), ""), "\n") {
			l = append(l, "  "+paint(c, line))
		}
	}
	if tab == 0 {
		how := "后台用 " + r.Browser
		if r.Browser == "" {
			how = "只做请求测试，分数不能和浏览器测的比"
		}
		add(dim, fmt.Sprintf("%s · %d 轮 · %s · 用了 %.0f MB", r.At.Format("2006-01-02 15:04"), r.Rounds, how, r.MB))
		if slices.ContainsFunc(r.Rows, func(x row) bool { return x.Out > 0 }) {
			add(dim, "节点多，"+cutting(len(r.Rows))+"。没测满的排在后面，分数只作参考。加上 -all 可以全部测满")
		}
		for _, n := range r.Skipped {
			add(dim, "没测 "+n.Name+"："+n.Skip)
		}
	} else {
		add(dim, "单位是秒。首次打开、再次打开：看到内容的平均时间。最慢一次：首次打开时全部加载完最久的一次。")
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
	for i := range len(r.Sites) + 1 {
		name := "总览"
		if i > 0 {
			name = r.Sites[i-1].Name
		}
		lipgloss.Println("\n  " + bold(name) + "\n" + strings.Join(r.table(i, width), "\n") + "\n")
		if i == 0 {
			lipgloss.Println(strings.Join(r.notes(0, width), "\n"))
		}
	}
	fmt.Println("  时间单位是秒")
}

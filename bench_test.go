package main

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// socksTo 是一个 SOCKS5 服务，不管要去哪里都连到 target。
func socksTo(t *testing.T, target string) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	serve := func(c net.Conn) {
		defer c.Close()
		b := make([]byte, 512)
		io.ReadFull(c, b[:2])
		io.ReadFull(c, b[:b[1]])
		c.Write([]byte{5, 0})
		io.ReadFull(c, b[:5])
		if b[1] != 1 || b[3] != 3 { // 只管带域名的 TCP
			return
		}
		io.ReadFull(c, b[:int(b[4])+2])
		d, err := net.Dial("tcp", target)
		if err != nil {
			return
		}
		defer d.Close()
		c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
		go func() { io.Copy(d, c); d.Close() }()
		io.Copy(c, d)
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
	return l.Addr().String()
}

func website(t *testing.T, h http.HandlerFunc) string {
	s := httptest.NewUnstartedServer(h)
	s.EnableHTTP2 = true
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.StartTLS()
	t.Cleanup(s.Close)
	return s.Listener.Addr().String()
}

var trustAll = &tls.Config{InsecureSkipVerify: true}

func newNode(name, addr string) *node {
	n := &node{Name: name, server: name}
	n.addr = addr
	return n
}

// TestBench 完整测一遍：连不上的去掉，不稳定的两轮后淘汰，剩下的测满。
func TestBench(t *testing.T) {
	good := socksTo(t, website(t, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("好")) }))
	var nodes []*node
	for i := range 12 {
		nodes = append(nodes, newNode(fmt.Sprintf("好%d", i), good))
	}
	for i := range 3 { // 每次重新打开都失败
		var visits atomic.Int64
		nodes = append(nodes, newNode(fmt.Sprintf("时好时坏%d", i), socksTo(t, website(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "GET" && visits.Add(1)%2 == 0 {
				w.WriteHeader(503)
			}
		}))))
	}
	nodes = append(nodes, newNode("连不上", "127.0.0.1:1"))
	b := &bench{nodes: nodes, sites: []site{{"甲", "https://a.test/"}, {"乙", "https://b.test/"}}, rounds: 4, trust: trustAll}
	b.run(t.Context())
	r := b.report()
	if len(r.Rows) != 15 || len(r.Skipped) != 1 || r.Skipped[0].Name != "连不上" || r.Skipped[0].Skip != "连不上" {
		t.Fatalf("测了 %d 个，跳过 %d 个", len(r.Rows), len(r.Skipped))
	}
	full := 0
	for i, x := range r.Rows {
		bad := strings.HasPrefix(x.Node.Name, "时好时坏")
		if got := len(x.raw[0]); got == b.rounds && !bad {
			full++
		} else if got != trial {
			t.Errorf("%s 测了 %d 轮", x.Node.Name, got)
		}
		if bad != (i >= 12) {
			t.Errorf("%s 排在第 %d", x.Node.Name, i+1)
		}
	}
	if full != finalists || len(b.out) != 5 || r.Rounds != b.rounds || b.passed != b.total || b.total != 15*trial+finalists*2 {
		t.Errorf("测满的有 %d 个，淘汰了 %d 个，进度 %d/%d", full, len(b.out), b.passed, b.total)
	}

	file := filepath.Join(t.TempDir(), "结果.json")
	if err := r.save(file); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Nodes []struct {
			Name  string
			Sites []struct{ Samples []sample }
		}
		Skipped map[string]string
	}
	text, _ := os.ReadFile(file)
	if err := json.Unmarshal(text, &got); err != nil || len(got.Nodes) != 15 || len(got.Nodes[0].Sites[1].Samples) != 4 || got.Skipped["连不上"] == "" {
		t.Errorf("存下来的不对：%v %s", err, text)
	}
}

func TestBenchFull(t *testing.T) {
	good := socksTo(t, website(t, func(w http.ResponseWriter, _ *http.Request) {}))
	var nodes []*node
	for i := range finalists + 1 {
		nodes = append(nodes, newNode(fmt.Sprint(i), good))
	}
	b := &bench{nodes: nodes, sites: []site{{"甲", "https://a.test/"}}, rounds: 3, full: true, trust: trustAll}
	b.run(t.Context())
	for _, x := range b.report().Rows {
		if len(x.raw[0]) != 3 {
			t.Errorf("加了 -all，%s 还是只测了 %d 轮", x.Node.Name, len(x.raw[0]))
		}
	}
	// 全都连不上时马上结束
	b = &bench{nodes: []*node{newNode("坏", "127.0.0.1:1")}, sites: b.sites, rounds: 3, trust: trustAll}
	if b.run(t.Context()); len(b.report().Rows) != 0 {
		t.Error("连不上的节点有了成绩")
	}
	// 中途取消不算节点的问题
	ctx, stop := context.WithCancel(t.Context())
	stop()
	b = &bench{nodes: nodes, sites: b.sites, rounds: 3, trust: trustAll}
	if b.run(ctx); nodes[0].Skip != "" {
		t.Errorf("取消后节点被标成了 %s", nodes[0].Skip)
	}
}

func TestEstimate(t *testing.T) {
	list := func(count, servers int) (l []*node) {
		for i := range count {
			l = append(l, &node{server: fmt.Sprint(i % servers)})
		}
		return l
	}
	b := &bench{sites: defaultSites, rounds: 5, browser: &browser{}, full: true}
	one, mb := b.estimate(list(1, 1))
	if math.Abs(one-3*(4.5+5*8)/60) > .01 || mb != 36 {
		t.Errorf("一个节点要 %.2f 分钟、%.0f MB", one, mb)
	}
	if m, _ := b.estimate(list(20, 1)); math.Abs(m-20*one) > .01 {
		t.Errorf("同一台服务器的 20 个节点要 %.1f 分钟，应该是一个的 20 倍", m)
	}
	if m, _ := b.estimate(list(20, 20)); math.Abs(m-20*one/float64(workers())) > .01 {
		t.Errorf("20 台服务器要 %.1f 分钟", m)
	}
	b.full = false
	if _, mb := b.estimate(list(100, 100)); mb != (100+100+20+10*3)*3*2 {
		t.Errorf("中途淘汰时要 %.0f MB", mb)
	}
	if m, mb := b.estimate(nil); m != 0 || mb != 0 {
		t.Errorf("没有节点时要 %v 分钟、%v MB", m, mb)
	}
}

// TestScoreRounds 确认同一个节点测多少轮，平均的分数都差不多。
func TestScoreRounds(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	about := func(middle float64) load {
		t := middle * math.Exp(.35*r.NormFloat64())
		return load{OK: true, See: t, Full: 3 * t}
	}
	mean := func(rounds int) float64 {
		sum := 0.0
		for range 4000 {
			var l []sample
			for range rounds {
				l = append(l, sample{about(.8), about(.4)})
			}
			sum += summarize(l).Score
		}
		return sum / 4000
	}
	base := mean(5)
	for _, rounds := range []int{2, 3, 10, 50} {
		if s := mean(rounds); math.Abs(s-base) > 1 {
			t.Errorf("测 %d 轮平均 %.1f 分，测 5 轮平均 %.1f 分", rounds, s, base)
		}
	}
}

func TestOptions(t *testing.T) {
	o, err := parseOptions([]string{"-rounds", "2", "https://a.example/s", "-node", "香港", "-all", "-y"})
	if err != nil || o.link != "https://a.example/s" || o.rounds != 2 || o.filter != "香港" || !o.all || !o.yes {
		t.Errorf("链接后面的选项没有生效：%+v %v", o, err)
	}
	if o, err := parseOptions([]string{"version"}); err != nil || o.command != "version" || o.link != "" || o.rounds != 5 {
		t.Errorf("version 解析成了 %+v %v", o, err)
	}
	if _, err := parseOptions([]string{"https://a.example", "https://b.example"}); err == nil {
		t.Error("写了两个链接应该报错")
	}
}

func TestCanSave(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a.json")
	if err := canSave(file); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("留下了空文件")
	}
	os.WriteFile(file, []byte("旧的"), 0o644)
	if err := canSave(file); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(file); string(b) != "旧的" {
		t.Errorf("改动了已有的文件：%q", b)
	}
	if canSave(filepath.Join(dir, "没有", "a.json")) == nil || canSave(dir) == nil {
		t.Error("存不进去应该报错")
	}
}

func TestProgressView(t *testing.T) {
	pickColors(true)
	b := &bench{rounds: 5, sites: defaultSites}
	p := &progress{b: b, width: 100}
	see := func(want ...string) {
		t.Helper()
		got := ansi.Strip(p.View().Content)
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("界面里没有 %q：%s", w, got)
			}
		}
	}
	b.enter(0, "看看哪些节点连得上", 8)
	see("看看哪些节点连得上", "0/8")
	// 淘汰以后每轮的节点变少，进度还是按总次数算
	b.enter(3, "", finalists)
	b.began, b.total, b.passed = time.Now().Add(-10*time.Minute), 100, 50
	see("第 3/5 轮", "50%", "大约还要 10 分钟")
	r := report{Sites: defaultSites, Rows: slices.Repeat([]row{{Node: &node{}, Out: 1}}, 12)}
	if notes := ansi.Strip(strings.Join(r.notes(0, 200), "\n")); !strings.Contains(notes, "节点多，第 2 轮后留前 10 名。") {
		t.Errorf("没有说明只测满了前几名：%s", notes)
	}
}

// TestCut 确认节点多时每一轮留下几个，以及谁先被淘汰。
func TestCut(t *testing.T) {
	b := &bench{rounds: 5}
	for nodes, want := range map[int][]int{10: {10, 10, 10, 10, 10}, 15: {15, 15, 10, 10, 10}, 100: {100, 20, 10, 10, 10}} {
		if got := b.field(nodes); !slices.Equal(got, want) {
			t.Errorf("%d 个节点每轮测 %v 个", nodes, got)
		}
	}
	b.rounds = 2 // 本来就只测两轮，不用淘汰
	if got := b.field(100); !slices.Equal(got, []int{100, 100}) {
		t.Errorf("只测两轮时每轮测 %v 个", got)
	}

	ok := func(see float64) load { return load{OK: true, See: see, Full: 3 * see} }
	fine := sample{ok(.5), ok(.3)}
	unlucky, broken, slower := newNode("碰巧失败一次", ""), newNode("失败两次", ""), newNode("慢一点", "")
	b.out = map[*node]int{}
	b.samples = map[*node][][]sample{
		unlucky: {{{load{}, ok(.3)}}, {fine}, {fine}},
		broken:  {{{load{}, load{}}}, {fine}, {fine}},
		slower:  {{{ok(1), ok(.6)}}, {{ok(1), ok(.6)}}, {{ok(1), ok(.6)}}},
	}
	live := b.best([]*node{broken, slower, unlucky}, 2, 1)
	if live[0] != unlucky || live[1] != slower || len(b.out) != 1 || b.out[broken] != 1 {
		t.Errorf("留下了 %s 和 %s，淘汰了 %v", live[0].Name, live[1].Name, b.out)
	}
	if _, s := overall(b.samples[unlucky]); s > promise(b.samples[unlucky])-10 {
		t.Errorf("最后的评分没有算上那次失败：%.0f", s)
	}

	rows := []row{{Out: 1, Score: 99}, {Out: 2, Score: 60}, {Score: 50}, {Score: 70}, {Out: 2, Score: 80}}
	slices.SortStableFunc(rows, func(a, b row) int { return cmp.Or(later(a, b), cmp.Compare(b.Score, a.Score)) })
	var got []float64
	for _, x := range rows {
		got = append(got, x.Score)
	}
	if !slices.Equal(got, []float64{70, 50, 80, 60, 99}) {
		t.Errorf("排成了 %v", got)
	}
}

package main

import (
	"math"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestDownload(t *testing.T) {
	block := make([]byte, 100_000)
	addr := socksTo(t, website(t, func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 1 {
			t.Errorf("测速用了 %s", r.Proto)
		}
		switch r.URL.Path {
		case "/broken": // 说好 20 万字节，给一半就断开
			w.Header().Set("Content-Length", "200000")
			w.Write(block)
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		case "/429":
			w.WriteHeader(429)
		case "/stall": // 中间停 0.4 秒
			w.Write(block)
			w.(http.Flusher).Flush()
			time.Sleep(400 * time.Millisecond)
			w.Write(block)
		case "/endless":
			for r.Context().Err() == nil {
				w.Write(block[:1000])
				w.(http.Flusher).Flush()
				time.Sleep(20 * time.Millisecond)
			}
		}
	}))
	test := func(path string, n *node, most int) speed {
		b := &bench{speedURL: "https://a.test" + path, trust: trustAll}
		return b.download(t.Context(), n, most, 2*time.Second)
	}
	n := newNode("甲", addr)
	if s := test("/stall", n, speedSize); !s.OK || s.MB != .2 || s.Stall < .35 || s.Stall > 1 || s.Mbps > 1.6/.35 {
		t.Errorf("停顿的下载测成了 %+v", s)
	}
	start := time.Now()
	if s := test("/endless", n, speedSize); !s.OK || s.MB == 0 || time.Since(start) > 4*time.Second {
		t.Errorf("下不完的文件用了 %v，测成了 %+v", time.Since(start), s)
	}
	start = time.Now()
	if s := test("/endless", n, 5000); !s.OK || s.MB < .005 || s.MB > .05 || time.Since(start) > time.Second {
		t.Errorf("下够了没有停，用了 %v，测成了 %+v", time.Since(start), s)
	}
	if s := test("/broken", n, speedSize); s.OK || s.refused() {
		t.Errorf("中途断开时测成了 %+v", s)
	}
	if s := test("/429", n, speedSize); s.OK || !s.refused() {
		t.Errorf("网站拒绝时测成了 %+v", s)
	}
	if s := test("/", newNode("坏", "127.0.0.1:1"), speedSize); s.OK || s.refused() || s.score() != 0 {
		t.Errorf("连不上时测成了 %+v", s)
	}
}

// TestDirect 走一遍默认的测法，看总分怎么算、测速网站拒绝时怎么办。
func TestDirect(t *testing.T) {
	good := socksTo(t, website(t, func(w http.ResponseWriter, r *http.Request) {
		size := 50_000
		if r.URL.Path == "/speed" {
			size = 5_000_000
		}
		w.Write(make([]byte, size))
	}))
	refusing := socksTo(t, website(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/speed" {
			w.WriteHeader(403)
		}
	}))
	b := &bench{nodes: []*node{newNode("好", good), newNode("拒绝", refusing)}, sites: []site{{"甲", "https://a.test/"}, {"乙", "https://b.test/"}},
		rounds: 3, trust: trustAll, speedURL: "https://s.test/speed"}
	b.run(t.Context())
	r := b.report()
	if len(r.Rows) != 2 || strings.Join(r.tabs(), " ") != "总览 甲 乙 单线程测速" {
		t.Fatalf("有 %d 个节点，标签是 %v", len(r.Rows), r.tabs())
	}
	for _, x := range r.Rows {
		s := x.Sites[1]
		if s.Loads != 3 || s.Failed != 0 || s.Latency <= 0 || s.Full < s.Latency || x.Score < 99 {
			t.Errorf("%s 测成了 %+v，总分 %.0f", x.Node.Name, s, x.Score)
		}
	}
	if ok, refused := b.speeds[b.nodes[0]], b.speeds[b.nodes[1]]; !ok.OK || ok.MB != 5 || !refused.refused() || b.done != 2 || b.all != 2 {
		t.Errorf("测速 %d/%d 个，结果是 %+v 和 %+v", b.done, b.all, ok, refused)
	}
	if b.bytes.Load() < 6*50_000+5_000_000 {
		t.Errorf("流量只算了 %d 字节", b.bytes.Load())
	}
}

// TestNoSpeed 确认没选测速时不测，总分只看网页，也不留空的一列。
func TestNoSpeed(t *testing.T) {
	addr := socksTo(t, website(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("好")) }))
	b := &bench{nodes: []*node{newNode("甲", addr)}, sites: []site{{"乙", "https://a.test/"}}, rounds: 2, trust: trustAll}
	b.run(t.Context())
	r := b.report()
	if len(r.Rows) != 1 || r.Rows[0].Speed != nil || r.Rows[0].Score != r.Rows[0].Sites[0].Score || len(r.tabs()) != 2 {
		t.Fatalf("测成了 %+v，标签是 %v", r.Rows, r.tabs())
	}
	if head := r.overview(100)[0]; !strings.Contains(head, "请求用时") || strings.Contains(head, "单线程速度") {
		t.Errorf("总览的表头是 %q", head)
	}
}

func TestSpeedScore(t *testing.T) {
	for mbps, want := range map[float64]float64{500: 100, 200: 100, 10: 50, .5: 0, .1: 0} {
		if got := (speed{OK: true, Mbps: mbps}).score(); math.Abs(got-want) > .1 {
			t.Errorf("%v Mbps 得了 %.1f 分", mbps, got)
		}
	}
}

// TestScore 确认下载得慢、偶尔很慢和失败都会扣分，轮数多少不影响。
func TestScore(t *testing.T) {
	list := func(fulls ...float64) (l []load) {
		for _, f := range fulls {
			l = append(l, load{OK: f < limit, Latency: .5, Full: f})
		}
		return l
	}
	score := func(fulls ...float64) float64 { return summarize(list(fulls...)).Score }
	even := score(1, 1, 1, 1, 1, 1, 1, 1, 1, 1)
	if s := score(1, 1); math.Abs(s-even) > .1 {
		t.Errorf("测 2 次 %.1f 分，测 10 次 %.1f 分", s, even)
	}
	jumpy, slower, failed := score(1, 1, 1, 1, 1, 1, 1, 1, 3, 3), score(2, 2, 2, 2, 2, 2, 2, 2, 2, 2), score(1, 1, 1, 1, 1, 1, 1, 1, 1, limit)
	if jumpy > even-10 || slower > even-10 || failed > even-10 {
		t.Errorf("稳定 %.0f 分，偶尔慢 %.0f 分，一直慢 %.0f 分，失败一次 %.0f 分", even, jumpy, slower, failed)
	}
	if best, worst := score(.3, .3), score(limit, limit); best != 100 || worst != 0 {
		t.Errorf("最好 %.1f 分，全部失败 %.1f 分", best, worst)
	}
	s := summarize(list(1, 1, limit))
	if s.Failed != 1 || s.Loads != 3 || s.Full != 1 || s.Latency != .5 || s.Slowest != limit {
		t.Errorf("汇总成了 %+v", s)
	}
	// 决定留下哪些节点时，仅有的一次失败不算
	if a, b := promise([][]load{list(1, limit)}), promise([][]load{list(1, 1)}); math.Abs(a-b) > .1 {
		t.Errorf("碰巧失败一次的 %.1f 分，没失败的 %.1f 分", a, b)
	}
}

func TestPick(t *testing.T) {
	nodes := []*node{newNode("美国 1", ""), newNode("美国 2", ""), newNode("日本 A", ""), newNode("日本 B", "")}
	for want, filters := range map[string][]string{
		"美国 1,美国 2,日本 A,日本 B": nil,
		"美国 1":                {"美国 1"},
		"美国 1,日本 B":           {"日本 b", "美国 1"},
		"日本 A,日本 B":           {"日本"},
	} {
		if got := names(pick(nodes, filters...)); got != want {
			t.Errorf("%v 挑出了 %s", filters, got)
		}
	}
}

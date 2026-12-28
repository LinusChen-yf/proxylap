package main

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type site struct {
	Name string
	URL  string
}

var defaultSites = []site{
	{"Google", "https://www.google.com/"},
	{"GitHub", "https://github.com/cli/cli"},
	{"YouTube", "https://www.youtube.com/"},
}

// 默认网站会用到的域名。先列好，第一次打开就能全部加载；别的网站在准备阶段自动收集
var knownHosts = []string{"www.google.com", "www.google.com.hk", "www.google.co.jp", "www.google.com.sg", "www.google.com.tw", "www.google.co.kr", "www.google.co.uk", "www.google.de",
	"accounts.google.com", "apis.google.com", "play.google.com", "ogs.google.com", "ogs.google.com.hk", "ogads-pa.clients6.google.com", "waa-pa.clients6.google.com", "ogads-pa.googleapis.com",
	"www.gstatic.com", "ssl.gstatic.com", "fonts.gstatic.com", "encrypted-tbn0.gstatic.com", "fonts.googleapis.com", "lh3.googleusercontent.com",
	"github.com", "api.github.com", "collector.github.com", "github.githubassets.com", "opengraph.githubassets.com", "avatars.githubusercontent.com", "camo.githubusercontent.com", "user-images.githubusercontent.com", "private-user-images.githubusercontent.com", "raw.githubusercontent.com",
	"www.youtube.com", "consent.youtube.com", "accounts.youtube.com", "youtubei.googleapis.com", "i.ytimg.com", "s.ytimg.com", "yt3.ggpht.com", "yt3.googleusercontent.com",
}

func parseSite(text string) (site, error) {
	s := strings.TrimSpace(text)
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || !strings.Contains(u.Hostname(), ".") || u.Port() != "" {
		return site{}, errors.New("网址不对：" + text)
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return site{strings.TrimPrefix(u.Hostname(), "www."), u.String()}, nil
}

func (s site) host() string {
	u, _ := url.Parse(s.URL)
	return u.Hostname()
}

// workers 是同时测几个节点。
func workers() int { return max(1, min(5, runtime.NumCPU()/2)) }

// 节点多时，先全部测 trial 轮，再只让前 finalists 名测完剩下的。
const trial, finalists = 2, 10

// bench 是一次测试。
type bench struct {
	nodes   []*node
	sites   []site
	rounds  int
	full    bool        // 节点再多也全部测满
	browser *browser    // 没有就只做请求测试
	trust   *tls.Config // 测试时用，平时是空的

	bytes   atomic.Int64
	mu      sync.Mutex
	samples map[*node][][]sample // 节点 → 网站 → 每一轮
	busy    map[*node]bool
	round   int    // 0 是准备
	stage   string // 准备到哪一步了
	done    int    // 这一阶段测完的节点数
	all     int
	passed  int // 正式测试一共测完几次，一次是一个节点测一轮
	total   int
	cut     bool            // 只有前几名测满了
	at      time.Time       // 开始的时间
	began   time.Time       // 准备完，正式开始计时的时间
	broken  map[*node]error // 浏览器出过的问题
}

// cuts 说明这么多节点要不要中途只留下前几名。
func (b *bench) cuts(nodes int) bool { return !b.full && nodes > finalists && b.rounds > trial }

// work 是正式测试一共要测几次，一次是一个节点测一轮。
func (b *bench) work(nodes int) int {
	if b.cuts(nodes) {
		return nodes*trial + finalists*(b.rounds-trial)
	}
	return nodes * b.rounds
}

// estimate 是大概的分钟数和流量（MB）。
func (b *bench) estimate(nodes []*node) (minutes, megabytes float64) {
	each, size := 9.5, 2.0 // 一个节点一轮打开一个网站两次
	if b.browser == nil {
		each, size = 2, .5
	}
	servers, most := map[string]int{}, 0
	for _, n := range nodes {
		servers[n.server]++
		most = max(most, servers[n.server])
	}
	// lap 是 n 个节点测一轮的用时，以一个节点为单位。同一台服务器的节点只能一个接一个测
	lap := func(n int) float64 { return max(float64(n)/float64(workers()), float64(min(most, n))) }
	laps := lap(len(nodes)) * float64(b.rounds+1)
	if b.cuts(len(nodes)) {
		laps = lap(len(nodes))*(trial+1) + lap(finalists)*float64(b.rounds-trial)
	}
	visits := (len(nodes) + b.work(len(nodes))) * len(b.sites)
	return laps * float64(len(b.sites)) * each / 60, float64(visits) * size
}

func (b *bench) run(ctx context.Context) {
	b.mu.Lock()
	b.at = time.Now()
	b.samples, b.busy, b.broken = map[*node][][]sample{}, map[*node]bool{}, map[*node]error{}
	b.mu.Unlock()
	nodes := b.reachable(ctx, testable(b.nodes))
	slots := make(chan *slot, workers())
	for range cap(slots) {
		slots <- &slot{ports: map[string]int{}, bytes: &b.bytes}
	}
	b.discover(ctx, nodes)
	// 准备：每个节点先完整打开一遍，不计入结果。让节点处于「已经在用」的状态，顺便去掉连不上的
	alive := map[*node]bool{}
	warm := func(n *node, s *slot) {
		n.state = nil
		r := b.visit(ctx, s, n, 0)
		b.mu.Lock()
		defer b.mu.Unlock()
		for _, x := range r {
			alive[n] = alive[n] || x.First.OK || x.Again.OK
		}
	}
	b.each(ctx, slots, 0, nodes, warm)
	var again, live []*node
	for _, n := range nodes {
		if !alive[n] {
			again = append(again, n)
		}
	}
	if len(again) > 0 {
		b.each(ctx, slots, 0, again, warm)
	}
	if ctx.Err() != nil {
		return
	}
	for _, n := range nodes {
		if alive[n] {
			live = append(live, n)
		} else {
			n.Skip = "连不上，两次都没打开网页"
		}
	}
	if len(live) == 0 {
		return
	}
	b.mu.Lock()
	b.began, b.total = time.Now(), b.work(len(live))
	b.mu.Unlock()
	for round := 1; round <= b.rounds && ctx.Err() == nil; round++ {
		if round == trial+1 && b.cuts(len(live)) {
			live = b.best(live, finalists)
		}
		b.each(ctx, slots, round, live, func(n *node, s *slot) {
			r := b.visit(ctx, s, n, round)
			if r == nil || ctx.Err() != nil {
				return
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.samples[n] == nil {
				b.samples[n] = make([][]sample, len(b.sites))
			}
			for i, x := range r {
				b.samples[n][i] = append(b.samples[n][i], x)
			}
		})
	}
}

// best 留下目前评分最高的 keep 个节点。
func (b *bench) best(nodes []*node, keep int) []*node {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cut = true
	score := map[*node]float64{}
	for _, n := range nodes {
		_, score[n] = overall(b.samples[n])
	}
	nodes = slices.Clone(nodes)
	slices.SortStableFunc(nodes, func(x, y *node) int { return cmp.Compare(score[y], score[x]) })
	return nodes[:keep]
}

// enter 进入下一个阶段，进度从头算。
func (b *bench) enter(round int, stage string, all int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.round, b.stage, b.done, b.all = round, stage, 0, all
}

// reachable 先发很小的请求，把连不上的节点挑出去，标为跳过。
// 节点没有回应时，浏览器打开一遍全部网站要等一分多钟。
func (b *bench) reachable(ctx context.Context, nodes []*node) []*node {
	b.enter(0, "看看哪些节点连得上", len(nodes))
	ok := make([]bool, len(nodes))
	slots := make(chan struct{}, 10)
	var wg sync.WaitGroup
	for i, n := range nodes {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			b.mark(n, true)
			defer b.mark(n, false)
			ok[i] = b.reach(ctx, n) || b.reach(ctx, n)
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil
	}
	var live []*node
	for i, n := range nodes {
		if ok[i] {
			live = append(live, n)
		} else {
			n.Skip = "连不上"
		}
	}
	return live
}

// reach 经节点同时问所有网站，有一个回应就算连得上。
func (b *bench) reach(ctx context.Context, n *node) bool {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	t := &http.Transport{DialContext: n.dial, TLSClientConfig: b.trust.Clone(), DisableKeepAlives: true}
	got := make(chan bool, len(b.sites))
	for _, s := range b.sites {
		go func() {
			req, _ := http.NewRequestWithContext(ctx, "HEAD", "https://"+s.host()+"/", nil)
			resp, err := t.RoundTrip(req)
			if err == nil {
				resp.Body.Close()
			}
			got <- err == nil
		}()
	}
	for range b.sites {
		if <-got {
			return true
		}
	}
	return false
}

// each 打乱顺序，几个节点同时测，但同一台服务器的不同时测。
func (b *bench) each(ctx context.Context, slots chan *slot, round int, nodes []*node, job func(*node, *slot)) {
	b.enter(round, "每个节点先打开一遍", len(nodes))
	queue := append([]*node(nil), nodes...)
	rand.Shuffle(len(queue), func(i, j int) { queue[i], queue[j] = queue[j], queue[i] })
	locked := map[string]bool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for w := range cap(slots) {
		wg.Go(func() {
			if b.browser != nil {
				pause(ctx, time.Duration(w)*400*time.Millisecond) // 错开浏览器的启动
			}
			for ctx.Err() == nil {
				mu.Lock()
				if len(queue) == 0 {
					mu.Unlock()
					return
				}
				i := 0
				for i < len(queue) && locked[queue[i].server] {
					i++
				}
				if i == len(queue) {
					mu.Unlock()
					pause(ctx, 200*time.Millisecond)
					continue
				}
				n := queue[i]
				queue = append(queue[:i], queue[i+1:]...)
				locked[n.server] = true
				mu.Unlock()
				b.mark(n, true)
				s := <-slots
				job(n, s)
				slots <- s
				b.mark(n, false)
				mu.Lock()
				delete(locked, n.server)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
}

func (b *bench) mark(n *node, busy bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if busy {
		b.busy[n] = true
	} else {
		delete(b.busy, n)
		b.done++
		if b.round > 0 {
			b.passed++
		}
	}
}

// visit 测一个节点一轮：每个网站首次打开，再打开一次。每一轮换一个网站先开。
func (b *bench) visit(ctx context.Context, s *slot, n *node, round int) []sample {
	order := make([]int, len(b.sites))
	var urls []string
	for i := range order {
		order[i] = (i + round) % len(order)
		urls = append(urls, b.sites[order[i]].URL, b.sites[order[i]].URL)
	}
	out := make([]sample, len(b.sites))
	if b.browser == nil {
		for i, at := range order {
			out[at] = b.request(ctx, n, urls[2*i])
		}
		return out
	}
	loads, err := b.browser.visit(ctx, s, n, urls)
	if err != nil && ctx.Err() == nil { // 浏览器的问题不算节点失败，重来一次
		loads, err = b.browser.visit(ctx, s, n, urls)
	}
	if err != nil {
		if ctx.Err() == nil {
			b.mu.Lock()
			b.broken[n] = err
			b.mu.Unlock()
		}
		return nil
	}
	for i, at := range order {
		out[at] = sample{loads[2*i], loads[2*i+1]}
	}
	return out
}

// discover 用几个节点先打开一遍用户自己加的网站，收集它们用到的域名。
func (b *bench) discover(ctx context.Context, nodes []*node) {
	if b.browser == nil || len(b.sites) <= len(defaultSites) {
		return
	}
	var urls []string
	for _, s := range b.sites[len(defaultSites):] {
		urls = append(urls, s.URL)
	}
	b.enter(0, "看看网页会用到哪些域名", 0)
	var wg sync.WaitGroup
	for _, i := range rand.Perm(len(nodes))[:min(len(nodes), 3, workers())] {
		wg.Go(func() { b.browser.discover(ctx, nodes[i], urls) })
	}
	wg.Wait()
}

// request 不用浏览器，只下载网页本身。
func (b *bench) request(ctx context.Context, n *node, address string) sample {
	t := &http.Transport{DialContext: n.dial, ForceAttemptHTTP2: true, TLSClientConfig: b.trust.Clone()}
	defer t.CloseIdleConnections()
	get := func() load {
		ctx, cancel := context.WithTimeout(ctx, limit*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "GET", address, nil)
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64)")
		start := time.Now()
		resp, err := (&http.Client{Transport: t}).Do(req)
		if err != nil {
			return load{Err: "打不开"}
		}
		defer resp.Body.Close()
		l := load{See: time.Since(start).Seconds(), Proto: resp.Proto}
		size, err := io.Copy(io.Discard, resp.Body)
		b.bytes.Add(size)
		l.Full = time.Since(start).Seconds()
		if l.OK = err == nil && resp.StatusCode/100 == 2; !l.OK {
			l.Err = resp.Status
		}
		return l
	}
	return sample{get(), get()}
}

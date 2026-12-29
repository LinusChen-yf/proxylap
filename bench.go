package main

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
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

// workers 是同时测几个节点。一个浏览器平均用不到半个核；10 核的机器上，
// 同时开 7 个和开 5 个比，测出来的时间只长 3% 左右，而且每个节点都一样。
func workers() int { return max(1, min(8, runtime.NumCPU()*3/4)) }

// 节点多时，第 1 轮后只留前 20 名，第 2 轮后只留前 10 名，让他们测完剩下的。
var places = []int{20, 10}

// trial 轮之后不再淘汰，剩下 finalists 个节点。
var trial, finalists = len(places), places[len(places)-1]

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
	out     map[*node]int   // 没测满的节点 → 第几轮后被淘汰
	at      time.Time       // 开始的时间
	began   time.Time       // 准备完，正式开始计时的时间
	broken  map[*node]error // 浏览器出过的问题
}

// cuts 说明这么多节点要不要中途只留下前几名。
func (b *bench) cuts(nodes int) bool { return !b.full && nodes > finalists && b.rounds > trial }

// field 是每一轮各有几个节点要测。
func (b *bench) field(nodes int) []int {
	cuts := b.cuts(nodes)
	var l []int
	for round := range b.rounds {
		l = append(l, nodes)
		if cuts && round < trial {
			nodes = min(nodes, places[round])
		}
	}
	return l
}

// cutting 说明这么多节点时怎么淘汰。
func cutting(nodes int) string {
	var l []string
	for i, keep := range places {
		if nodes > keep {
			l = append(l, fmt.Sprintf("第 %d 轮后留前 %d 名", i+1, keep))
		}
	}
	return strings.Join(l, "，")
}

// work 是正式测试一共要测几次，一次是一个节点测一轮。
func (b *bench) work(nodes int) (sum int) {
	for _, n := range b.field(nodes) {
		sum += n
	}
	return sum
}

// estimate 是大概的分钟数和流量（MB）。
func (b *bench) estimate(nodes []*node) (minutes, megabytes float64) {
	warm, each, size := 4.5, 8.0, 2.0 // 准备时打开一个网站一次，正式测时打开两次
	if b.browser == nil {
		warm, each, size = 2, 2, .5
	}
	servers, most := map[string]int{}, 0
	for _, n := range nodes {
		servers[n.server]++
		most = max(most, servers[n.server])
	}
	// lap 是 n 个节点测一轮的用时，以一个节点为单位。同一台服务器的节点只能一个接一个测
	lap := func(n int) float64 { return max(float64(n)/float64(workers()), float64(min(most, n))) }
	seconds := lap(len(nodes)) * warm
	for _, n := range b.field(len(nodes)) {
		seconds += lap(n) * each
	}
	visits := (len(nodes) + b.work(len(nodes))) * len(b.sites)
	return seconds * float64(len(b.sites)) / 60, float64(visits) * size
}

func (b *bench) run(ctx context.Context) {
	b.mu.Lock()
	b.at = time.Now()
	b.samples, b.busy, b.broken, b.out = map[*node][][]sample{}, map[*node]bool{}, map[*node]error{}, map[*node]int{}
	b.mu.Unlock()
	var asking sync.WaitGroup
	if b.browser != nil {
		asking.Go(func() { b.browser.identify(ctx) }) // 浏览器有问题时，准备阶段会报出来
	}
	nodes := b.reachable(ctx, testable(b.nodes))
	asking.Wait()
	slots := make(chan *slot, workers())
	for range cap(slots) {
		slots <- &slot{ports: map[string]int{}, bytes: &b.bytes}
	}
	b.discover(ctx, nodes)
	// 准备：每个节点先完整打开一遍，不计入结果。让节点处于「已经在用」的状态，顺便去掉连不上的
	alive := map[*node]bool{}
	warm := func(n *node, _ int, s *slot) {
		n.state = nil
		r := b.visit(ctx, s, n, 0)
		b.mu.Lock()
		defer b.mu.Unlock()
		for _, x := range r {
			alive[n] = alive[n] || x.First.OK || x.Again.OK
		}
	}
	b.enter(0, "每个节点先打开一遍", len(nodes))
	b.each(ctx, slots, lineup(nodes, 0), warm)
	var again, live []*node
	for _, n := range nodes {
		if !alive[n] {
			again = append(again, n)
		}
	}
	if len(again) > 0 {
		b.enter(0, "没打开的再试一遍", len(again))
		b.each(ctx, slots, lineup(again, 0), warm)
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
	field := b.field(len(live))
	for i := 0; i < len(field) && ctx.Err() == nil; {
		if field[i] < len(live) {
			live = b.best(live, field[i], i)
		}
		b.enter(i+1, "", len(live))
		var turns []turn
		for ; i < len(field) && field[i] == len(live); i++ { // 中间没有淘汰的几轮连着测，不用每轮都等最慢的节点
			turns = append(turns, lineup(live, i+1)...)
		}
		b.each(ctx, slots, turns, func(n *node, round int, s *slot) {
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

// best 留下目前最有希望的 keep 个节点，其余的在第 round 轮后淘汰。
func (b *bench) best(nodes []*node, keep, round int) []*node {
	b.mu.Lock()
	defer b.mu.Unlock()
	score := map[*node]float64{}
	for _, n := range nodes {
		score[n] = promise(b.samples[n])
	}
	nodes = slices.Clone(nodes)
	slices.SortStableFunc(nodes, func(x, y *node) int { return cmp.Compare(score[y], score[x]) })
	for _, n := range nodes[keep:] {
		b.out[n] = round
	}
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

// turn 是一个节点测一轮。
type turn struct {
	*node
	round int
}

// lineup 是全部节点各测一轮，顺序打乱。
func lineup(nodes []*node, round int) []turn {
	var l []turn
	for _, i := range rand.Perm(len(nodes)) {
		l = append(l, turn{nodes[i], round})
	}
	return l
}

// each 几个节点同时测，但同一台服务器的不同时测。
func (b *bench) each(ctx context.Context, slots chan *slot, queue []turn, job func(*node, int, *slot)) {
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
				n, round := queue[i].node, queue[i].round
				queue = slices.Delete(queue, i, i+1)
				locked[n.server] = true
				mu.Unlock()
				b.mark(n, true)
				b.reached(round)
				s := <-slots
				job(n, round, s)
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

// reached 记下测到第几轮了。
func (b *bench) reached(round int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.round = max(b.round, round)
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
// 第 0 轮是准备，每个网站只打开一次。
func (b *bench) visit(ctx context.Context, s *slot, n *node, round int) []sample {
	order := make([]int, len(b.sites))
	var pages []page
	for i := range order {
		order[i] = (i + round) % len(order)
		pages = append(pages, page{b.sites[order[i]].URL, round > 0})
		if round > 0 {
			pages = append(pages, page{b.sites[order[i]].URL, false}) // 评分只看多久看到内容，不用等画完
		}
	}
	out := make([]sample, len(b.sites))
	if b.browser == nil {
		for _, at := range order {
			out[at] = b.request(ctx, n, b.sites[at].URL)
		}
		return out
	}
	loads, err := b.browser.visit(ctx, s, n, pages)
	if err != nil && ctx.Err() == nil { // 浏览器的问题不算节点失败，重来一次
		loads, err = b.browser.visit(ctx, s, n, pages)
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
		if round == 0 {
			out[at].First = loads[i]
		} else {
			out[at] = sample{loads[2*i], loads[2*i+1]}
		}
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

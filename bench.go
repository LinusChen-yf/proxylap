package main

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"runtime"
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

// bench 是一次测试。
type bench struct {
	nodes   []*node
	sites   []site
	rounds  int
	browser *browser // 没有就只做请求测试

	bytes   atomic.Int64
	mu      sync.Mutex
	samples map[*node][][]sample // 节点 → 网站 → 每一轮
	busy    map[*node]bool
	round   int // 0 是准备
	done    int // 这一阶段测完的节点数
	all     int
	at      time.Time       // 开始的时间
	began   time.Time       // 准备完，正式开始计时的时间
	broken  map[*node]error // 浏览器出过的问题
}

// estimate 是大概的分钟数和流量（MB）。
func (b *bench) estimate(nodes int) (minutes, megabytes float64) {
	each, size := 9.5, 2.0 // 一个节点一轮打开一个网站两次
	if b.browser == nil {
		each, size = 2, .5
	}
	visits := float64(nodes * (b.rounds + 1) * len(b.sites))
	return visits * each / float64(min(workers(), max(1, nodes))) / 60, visits * size
}

func (b *bench) run(ctx context.Context) {
	b.mu.Lock()
	b.at = time.Now()
	b.samples, b.busy, b.broken = map[*node][][]sample{}, map[*node]bool{}, map[*node]error{}
	b.mu.Unlock()
	nodes := testable(b.nodes)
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
	b.mu.Lock()
	b.began = time.Now()
	b.mu.Unlock()
	for round := 1; round <= b.rounds && ctx.Err() == nil; round++ {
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

// each 打乱顺序，几个节点同时测，但同一台服务器的不同时测。
func (b *bench) each(ctx context.Context, slots chan *slot, round int, nodes []*node, job func(*node, *slot)) {
	b.mu.Lock()
	b.round, b.done, b.all = round, 0, len(nodes)
	b.mu.Unlock()
	queue := append([]*node(nil), nodes...)
	rand.Shuffle(len(queue), func(i, j int) { queue[i], queue[j] = queue[j], queue[i] })
	locked := map[string]bool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for w := range cap(slots) {
		wg.Go(func() {
			pause(ctx, time.Duration(w)*400*time.Millisecond) // 错开浏览器的启动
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
	var urls []string
	for _, s := range b.sites[len(defaultSites):] {
		urls = append(urls, s.URL)
	}
	if len(urls) == 0 || b.browser == nil {
		return
	}
	var wg sync.WaitGroup
	for _, i := range rand.Perm(len(nodes))[:min(len(nodes), 3, workers())] {
		wg.Go(func() { b.browser.discover(ctx, nodes[i], urls) })
	}
	wg.Wait()
}

// request 不用浏览器，只下载网页本身。
func (b *bench) request(ctx context.Context, n *node, address string) sample {
	t := &http.Transport{DialContext: n.dial, ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{}}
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

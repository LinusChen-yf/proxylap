package main

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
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
	{"X", "https://x.com/"},
	{"Telegram", "https://web.telegram.org/"},
	{"Instagram", "https://www.instagram.com/"},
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

// 节点多时分两次淘汰，先留前 20 名，再留前 10 名，让他们测完剩下的。
var places = []int{20, 10}

var finalists = places[len(places)-1]

// step 是每测几轮淘汰一次。
func step(rounds int) int { return max(1, rounds/10) }

// racing 代替轮数，表示正在测速。
const racing = -1

// bench 是一次测试。
type bench struct {
	nodes    []*node
	sites    []site
	rounds   int
	full     bool        // 节点再多也全部测满
	speedURL string      // 最后下载它来测速，空的就不测
	trust    *tls.Config // 测试时用，平时是空的

	bytes   atomic.Int64
	mu      sync.Mutex
	samples map[*node][][]load // 节点 → 网站 → 每一轮
	busy    map[*node]bool
	round   int    // 0 是准备
	stage   string // 准备到哪一步了
	done    int    // 这一阶段测完的节点数
	all     int
	passed  int // 正式测试一共测完几次，一次是一个节点测一轮
	total   int
	tail    float64 // 最后测速大约要几分钟
	speeds  map[*node]speed
	out     map[*node]int // 没测满的节点 → 第几轮后被淘汰
	at      time.Time     // 开始的时间
	began   time.Time     // 准备完，正式开始计时的时间
}

// cuts 说明这么多节点要不要中途只留下前几名。
func (b *bench) cuts(nodes int) bool {
	return !b.full && nodes > finalists && b.rounds > step(b.rounds)*len(places)
}

// field 是每一轮各有几个节点要测。
func (b *bench) field(nodes int) []int {
	cuts := b.cuts(nodes)
	var l []int
	for round := range b.rounds {
		l = append(l, nodes)
		if i := (round+1)/step(b.rounds) - 1; cuts && (round+1)%step(b.rounds) == 0 && i < len(places) {
			nodes = min(nodes, places[i])
		}
	}
	return l
}

// cutting 说明这么多节点时怎么淘汰。
func cutting(nodes, rounds int) string {
	var l []string
	for i, keep := range places {
		if nodes > keep {
			l = append(l, fmt.Sprintf("第 %d 轮后留前 %d 名", (i+1)*step(rounds), keep))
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
	field := b.field(len(nodes))
	for _, n := range field { // 一轮大约 1.3 秒，一次请求 0.05 MB
		minutes += max(float64(n)/crowd, min(1, float64(n))) * 1.3 / 60
	}
	megabytes = float64(b.work(len(nodes))*len(b.sites)) * .05
	last := field[len(field)-1] // 测完全部轮数的才测速，每个实测用了 176 到 333 MB
	if b.speedURL != "" {
		megabytes += float64(last) * 225
	}
	return minutes + b.raceTime(last), megabytes
}

// raceTime 是给这么多节点测速要几分钟。
func (b *bench) raceTime(nodes int) float64 {
	if b.speedURL == "" {
		return 0
	}
	return float64(nodes) * speedTime.Minutes()
}

func (b *bench) run(ctx context.Context) {
	b.mu.Lock()
	b.at = time.Now()
	b.samples, b.busy, b.out, b.speeds = map[*node][][]load{}, map[*node]bool{}, map[*node]int{}, map[*node]speed{}
	b.mu.Unlock()
	live := b.reachable(ctx, testable(b.nodes))
	if ctx.Err() != nil || len(live) == 0 {
		return
	}
	field := b.field(len(live))
	b.mu.Lock()
	b.began, b.total, b.tail = time.Now(), b.work(len(live)), b.raceTime(field[len(field)-1])
	b.mu.Unlock()
	for i := 0; i < len(field) && ctx.Err() == nil; {
		if field[i] < len(live) {
			live = b.best(live, field[i], i)
		}
		b.enter(i+1, "", len(live))
		var turns []turn
		for ; i < len(field) && field[i] == len(live); i++ { // 中间没有淘汰的几轮连着测，不用每轮都等最慢的节点
			turns = append(turns, lineup(live, i+1)...)
		}
		b.each(ctx, turns)
	}
	if ctx.Err() == nil {
		b.race(ctx, live)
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
// 节点没有回应时，每个网站都要等满 20 秒才算失败。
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

// each 几个节点同时测，同一个节点的几轮一轮一轮来。网页很小，同时测互相不影响。
func (b *bench) each(ctx context.Context, queue []turn) {
	busy := map[*node]bool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for range crowd {
		wg.Go(func() {
			for ctx.Err() == nil {
				mu.Lock()
				if len(queue) == 0 {
					mu.Unlock()
					return
				}
				i := slices.IndexFunc(queue, func(t turn) bool { return !busy[t.node] })
				if i < 0 {
					mu.Unlock()
					pause(ctx, 50*time.Millisecond)
					continue
				}
				n, round := queue[i].node, queue[i].round
				queue = slices.Delete(queue, i, i+1)
				busy[n] = true
				mu.Unlock()
				b.mark(n, true)
				b.reached(round)
				b.visit(ctx, n)
				b.mark(n, false)
				mu.Lock()
				delete(busy, n)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
}

// pause 等一会儿，ctx 取消时马上返回。
func pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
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

// visit 测一个节点一轮：同时请求全部网站，每个一次。中途取消的一轮不算。
// 和一个一个请求比，用时几乎一样，但网站再多也不用多等。
func (b *bench) visit(ctx context.Context, n *node) {
	loads := make([]load, len(b.sites))
	var wg sync.WaitGroup
	for i, s := range b.sites {
		wg.Go(func() { loads[i] = b.request(ctx, n, s.URL) })
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.samples[n] == nil {
		b.samples[n] = make([][]load, len(loads))
	}
	for i, l := range loads {
		b.samples[n][i] = append(b.samples[n][i], l)
	}
}

package main

import (
	"context"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"sync/atomic"
	"time"
)

// 反复请求网站，选了测速的话，再用一个连接下载一个大文件。
// 丢包和抢修得好不好，延迟看不出来，请求用时和单线程速度看得出来。

// crowd 是同时请求网站的节点数。网页很小，互相不影响。
const crowd = 5

// 测速从开始连接算起，下载 speedTime 或 speedSize 字节，哪个先到就停。连接刚建立时很慢，
// 要一两秒才提到最高速，所以文件要够大，时间要够长。Cloudflare 一次最多给 99 MB，不够用。
const (
	speedURL  = "https://mensura.cdn-apple.com/api/v1/gm/large"
	speedSize = 500_000_000
	speedTime = 10 * time.Second
)

// speed 是单线程测速的结果。
type speed struct {
	OK    bool    `json:"ok"`
	Mbps  float64 `json:"mbps"`
	Stall float64 `json:"stall"` // 最长多少秒没有收到内容
	MB    float64 `json:"mb"`
	Err   string  `json:"err,omitempty"`

	status int // 网站拒绝时的状态码
}

// score 是速度的评分：200 Mbps 以上满分，0.5 以下 0 分。
func (s speed) score() float64 {
	if !s.OK {
		return 0
	}
	return 100 * max(0, min(1, math.Log(s.Mbps/.5)/math.Log(200/.5)))
}

// refused 说明是测速网站没有给文件，不是节点连不上。
func (s speed) refused() bool { return s.status != 0 }

// metered 数一个连接收到多少字节。
type metered struct {
	net.Conn
	bytes *atomic.Int64
}

func (m metered) Read(b []byte) (int, error) {
	n, err := m.Conn.Read(b)
	m.bytes.Add(int64(n))
	return n, err
}

// client 是经节点 n 的全新连接。
func (b *bench) client(n *node) *http.Transport {
	return &http.Transport{ForceAttemptHTTP2: true, TLSClientConfig: b.trust.Clone(), DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := n.dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return metered{c, &b.bytes}, nil
	}}
}

// request 用新的连接下载网页本身。
func (b *bench) request(ctx context.Context, n *node, address string) load {
	t := b.client(n)
	defer t.CloseIdleConnections()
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
	l := load{Latency: time.Since(start).Seconds(), Proto: resp.Proto}
	_, err = io.Copy(io.Discard, resp.Body)
	l.Full = time.Since(start).Seconds()
	switch l.OK = err == nil && resp.StatusCode/100 == 2; {
	case err != nil:
		l.Err = "没有下完"
	case !l.OK:
		l.Err = resp.Status
	}
	return l
}

// race 一个一个地给节点测速，免得它们互相抢本机的带宽。
func (b *bench) race(ctx context.Context, nodes []*node) {
	if b.speedURL == "" {
		return
	}
	b.enter(racing, "单线程测速", len(nodes))
	for _, n := range nodes {
		b.mark(n, true)
		s := b.download(ctx, n, speedSize, speedTime)
		b.mark(n, false)
		if ctx.Err() != nil {
			return
		}
		b.mu.Lock()
		b.speeds[n] = s
		b.mu.Unlock()
	}
}

// download 用一个连接下载，看平均速度和最长停顿。下满 most 字节或过了 longest 就停。
func (b *bench) download(ctx context.Context, n *node, most int, longest time.Duration) speed {
	t := b.client(n)
	t.ForceAttemptHTTP2 = false // Go 的 HTTP/2 最多攒 4 MB 就要等确认，离得远时会卡住速度
	defer t.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, longest)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", b.speedURL, nil)
	start := time.Now()
	resp, err := t.RoundTrip(req)
	if err != nil {
		return speed{Err: "连不上"}
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return speed{Err: fmt.Sprintf("测速网站拒绝了（%d）", resp.StatusCode), status: resp.StatusCode}
	}
	size, last, stall := 0, time.Now(), time.Duration(0)
	for buf := make([]byte, 64<<10); err == nil && size < most; {
		var k int
		k, err = resp.Body.Read(buf)
		size += k
		now := time.Now()
		stall, last = max(stall, now.Sub(last)), now
	}
	switch {
	case size == 0:
		return speed{Err: "没有收到内容"}
	case err != nil && err != io.EOF && ctx.Err() == nil:
		return speed{Err: "下载中断了"}
	}
	return speed{OK: true, Mbps: float64(size) * 8 / 1e6 / last.Sub(start).Seconds(), Stall: stall.Seconds(), MB: float64(size) / 1e6}
}

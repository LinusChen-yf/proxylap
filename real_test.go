package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 这里的测试用真的浏览器和 mihomo，网站和节点都在本机。
func needReal(t *testing.T) {
	if os.Getenv("PROXYLAP_REAL") == "" {
		t.Skip("设置 PROXYLAP_REAL=1 才运行")
	}
}

func TestRealBrowser(t *testing.T) {
	needReal(t)
	exe, name := findBrowser()
	if exe == "" {
		t.Skip("没有找到浏览器")
	}
	t.Log(name)
	var names sync.Map // 网站看到的浏览器名字
	addr := socksTo(t, website(t, func(w http.ResponseWriter, r *http.Request) {
		names.Store(r.UserAgent()+" "+r.Header.Get("Sec-Ch-Ua"), true)
		if r.URL.Path == "/bad" {
			w.WriteHeader(503)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/late" { // 加载完半秒以后才有内容
			w.Write([]byte(`<h1 hidden>你好</h1><script>onload=()=>setTimeout(()=>document.querySelector('h1').hidden=false,500)</script>`))
			return
		}
		w.Write([]byte(`<h1>你好</h1><img src="https://img.test/a.png">`))
	}))
	sites := []site{{"好", "https://a.test/"}, {"坏", "https://a.test/bad"}, {"晚", "https://a.test/late"}}
	b := &bench{sites: sites, rounds: 1, trust: trustAll, nodes: []*node{newNode("甲", addr)},
		browser: &browser{exe: exe, name: name, dir: t.TempDir(), hosts: newHosts("a.test"), extra: []string{"--ignore-certificate-errors"}}}
	s := &slot{ports: map[string]int{}, bytes: &b.bytes}
	if err := b.browser.identify(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := b.visit(t.Context(), s, b.nodes[0], 0); got == nil || !got[0].First.OK || !got[2].First.OK || got[0].Again.OK || b.nodes[0].state == nil {
		t.Fatalf("准备时测成了 %+v，浏览器出错：%v", got, b.broken)
	}
	got := b.visit(t.Context(), s, b.nodes[0], 3)
	if got == nil {
		t.Fatalf("浏览器出错：%v", b.broken)
	}
	for name := range names.Range {
		t.Log(name)
		if n := name.(string); strings.Contains(n, "Headless") || !strings.Contains(n, "Chrome/") {
			t.Errorf("网站看到的浏览器是 %s", n)
		}
	}
	if x := got[0]; !x.First.OK || !x.Again.OK || x.First.See <= 0 || x.First.Full < x.First.See || x.First.Reused || !x.Again.Reused || x.First.Proto != "h2" {
		t.Errorf("正常的网页测成了 %+v", x)
	}
	if x := got[1]; x.First.OK || x.First.Err != "状态 503" {
		t.Errorf("出错的网页测成了 %+v", x)
	}
	if x := got[2]; !x.First.OK || !x.Again.OK || x.Again.See < .4 {
		t.Errorf("加载完以后才显示内容的网页测成了 %+v", x)
	}
	if !slices.Contains(b.browser.hosts.all(), "img.test") {
		t.Error("没有收集到网页用到的域名")
	}
	if b.nodes[0].state == nil {
		t.Error("没有记住浏览器的状态")
	}
}

// TestRealNoUDP 确认浏览器认得我们写的「HTTP/3 走不通」，不会每轮都再试。
func TestRealNoUDP(t *testing.T) {
	needReal(t)
	exe, _ := findBrowser()
	if exe == "" {
		t.Skip("没有找到浏览器")
	}
	addr := website(t, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("<h1>你好</h1>")) })
	to, _ := net.ResolveUDPAddr("udp", addr)
	u, err := net.ListenUDP("udp", to) // 和网站同一个端口，只数不答
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	var tries atomic.Int64
	go func() {
		for b := make([]byte, 2048); ; tries.Add(1) {
			if _, _, err := u.ReadFromUDP(b); err != nil {
				return
			}
		}
	}()
	b := &browser{exe: exe, dir: t.TempDir(), hosts: newHosts("a.test"), extra: []string{"--ignore-certificate-errors"}}
	n := newNode("甲", "")
	visit := func() int64 {
		tries.Store(0)
		l, err := b.visit(t.Context(), &slot{ports: map[string]int{"a.test": to.Port}}, n, []page{{"https://a.test/", true}})
		if err != nil || !l[0].OK {
			t.Fatalf("没有打开：%+v %v", l, err)
		}
		return tries.Load()
	}
	visit()
	// 证书不受信任时浏览器不记 HTTP/3，替它写上
	until := strconv.FormatInt((time.Now().Unix()+11644473600+86400)*1e6, 10)
	n.state = []byte(strings.ReplaceAll(string(n.state), `"server":`, `"alternative_service":[{"advertised_alpns":["h3"],"expiration":"`+until+`","port":443,"protocol_str":"quic"}],"server":`))
	if visit() == 0 {
		t.Error("浏览器没有试 HTTP/3，这个测试失去了作用")
	}
	n.state = remember(n.state, false)
	if got := visit(); got != 0 {
		t.Errorf("已经写明走不通，浏览器还是发了 %d 个 UDP 包", got)
	}
}

func TestRealMihomo(t *testing.T) {
	needReal(t)
	if !mihomoCore.ready() {
		if err := mihomoCore.get(t.Context(), func(float64) {}); err != nil {
			t.Fatal(err)
		}
	}
	start := func(t *testing.T, s *subscription, nodes []*node) {
		ctx, stop := context.WithCancel(t.Context())
		t.Cleanup(func() { stop(); running.Wait() })
		if err := startMihomo(ctx, t.TempDir(), nic{}, s, nodes); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("中转、锚点和重名", func(t *testing.T) {
		var relayed atomic.Int64
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				relayed.Add(1)
				c.Close()
			}
		}()
		_, port, _ := net.SplitHostPort(l.Addr().String())
		s, err := parse([]byte(strings.ReplaceAll(chained, "{name: 中转, type: ss, server: r.example, port: 1, cipher: none, password: x}", "{name: 中转, type: socks5, server: 127.0.0.1, port: "+port+"}") + `
base: &base {type: ss, port: 1, cipher: none, password: x}
`))
		if err != nil {
			t.Fatal(err)
		}
		s.tidy()
		nodes := pick(s.nodes, "经") // 没有选中中转
		nodes = append(nodes, pick(s.nodes, "重名")...)
		start(t, s, nodes)
		if got := names(testable(nodes)); got != "经节点,经去重的节点,经分组,重名,重名 (2)" {
			t.Errorf("能测的是 %s", got)
		}
		for _, n := range nodes {
			if n.Name != "经节点" && n.Name != "经分组" {
				continue
			}
			before := relayed.Load()
			if c, err := n.dial(t.Context(), "tcp", "a.example:443"); err == nil {
				c.SetDeadline(time.Now().Add(3 * time.Second))
				c.Write([]byte("x"))
				c.Read(make([]byte, 1))
				c.Close()
			}
			if relayed.Load() == before {
				t.Errorf("%s 没有经过中转", n.Name)
			}
		}
	})
	t.Run("去掉配置不对的", func(t *testing.T) {
		s, err := parse([]byte(`
base: &base {type: ss, server: a.example, port: 1, password: x}
proxies:
  - {<<: *base, name: 坏, cipher: 不存在}
  - {<<: *base, name: 经过坏的, cipher: none, dialer-proxy: 坏}
  - {<<: *base, name: 好, cipher: none}
`))
		if err != nil {
			t.Fatal(err)
		}
		start(t, s, s.nodes)
		if got := names(testable(s.nodes)); got != "好" {
			t.Errorf("能测的是 %s", got)
		}
	})
	t.Run("通用链接", func(t *testing.T) {
		nodes, err := listLinks(t.Context(), t.TempDir(), []byte(links()))
		if err != nil {
			t.Fatal(err)
		}
		if names(nodes) != linkNames || servers(nodes) != linkServers {
			t.Errorf("节点是 %s，服务器是 %s", names(nodes), servers(nodes))
		}
		start(t, &subscription{links: []byte(links())}, nodes)
	})
}

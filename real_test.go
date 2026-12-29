package main

import (
	"context"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 这里的测试用真的 mihomo，网站和节点都在本机。
func needReal(t *testing.T) {
	if os.Getenv("PROXYLAP_REAL") == "" {
		t.Skip("设置 PROXYLAP_REAL=1 才运行")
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
		if names(nodes) != linkNames {
			t.Errorf("节点是 %s", names(nodes))
		}
		start(t, &subscription{links: []byte(links())}, nodes)
	})
}

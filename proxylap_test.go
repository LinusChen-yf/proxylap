package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"gopkg.in/yaml.v3"
)

func names(nodes []*node) string {
	var l []string
	for _, n := range nodes {
		l = append(l, n.Name)
	}
	return strings.Join(l, ",")
}

func TestParseClash(t *testing.T) {
	s, err := parse([]byte(`
dns:
  proxy-server-nameserver: [https://1.2.3.4/dns-query, system, "https://5.6.7.8/dns-query#组&h3=true"]
  proxy-server-nameserver-policy: {+.a.example: ["223.5.5.5#DIRECT"], b.example: 119.29.29.29, "geosite:cn": [1.1.1.1]}
proxies:
  - {name: 剩余流量：10 GB, type: ss, server: a.example, port: 1, cipher: none, password: x}
  - {name: 节点甲, type: ss, server: a.example, port: 1, cipher: none, password: x}
  - {name: 节点甲 别名, type: ss, server: a.example, port: 1, cipher: none, password: x}
  - {name: 节点甲, type: vless, server: b.example, port: 2, reality-opts: {short-id: 0123}}
`))
	if err != nil {
		t.Fatal(err)
	}
	s.tidy()
	if got := names(s.nodes); got != "节点甲,节点甲 (2)" {
		t.Fatalf("节点是 %s", got)
	}
	// 原样写回去：short-id 不能被当成数字改掉
	out, _ := yaml.Marshal(renamed(*s.nodes[1].raw, "n1", ""))
	if !strings.Contains(string(out), "short-id: 0123") || !strings.Contains(string(out), "name: n1") {
		t.Fatalf("写回的配置不对：%s", out)
	}
	dns := mihomoConfig(nic{}, s.dns)["dns"].(object)
	if got := fmt.Sprint(dns["proxy-server-nameserver"], dns["proxy-server-nameserver-policy"]); got != "[https://1.2.3.4/dns-query https://5.6.7.8/dns-query#h3=true] map[+.a.example:[223.5.5.5] b.example:[119.29.29.29]]" {
		t.Fatalf("DNS 是 %s", got)
	}
}

func TestParseLinks(t *testing.T) {
	text := "ss://YWVzLTEyOC1nY206eA@a.example:1#一\ntsubasa://p%40ss@b.example:2?obfs=tls&ip=192.0.2.0%2F24#二\ntsubasa://p@b.example:2?via=x#三\n"
	for _, body := range []string{text, base64.StdEncoding.EncodeToString([]byte(text)), base64.RawURLEncoding.EncodeToString([]byte(text))} {
		s, err := parse([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		if names(s.nodes) != "二,三" || s.nodes[0].Skip != "" || s.nodes[1].Skip == "" || s.nodes[0].tsubasa.User.Username() != "p@ss" {
			t.Fatalf("tsubasa 节点不对：%s", names(s.nodes))
		}
		if !strings.HasPrefix(string(s.links), "ss://") {
			t.Fatalf("通用链接是 %q", s.links)
		}
	}
	for _, bad := range []string{"", "<html>登录</html>", "proxies: []"} {
		if _, err := parse([]byte(bad)); err == nil {
			t.Errorf("%q 应该报错", bad)
		}
	}
}

func TestParseSite(t *testing.T) {
	for in, want := range map[string]string{"example.com": "https://example.com/", "https://www.a.com/b?c": "https://www.a.com/b?c", "http://a.com": "", "abc": "", "a.com:8443": ""} {
		s, err := parseSite(in)
		if (err == nil) != (want != "") || s.URL != want {
			t.Errorf("%s → %q %v", in, s.URL, err)
		}
	}
}

func TestDefaultSites(t *testing.T) {
	want := []site{{"Google", "https://www.google.com/"}, {"GitHub", "https://github.com/cli/cli"}, {"YouTube", "https://www.youtube.com/"}}
	for _, urls := range [][]string{nil, {"www.youtube.com", "https://www.youtube.com/"}} {
		got, err := (&options{urls: urls}).sites()
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("加测 %v 后的网站是 %v，错误 %v", urls, got, err)
		}
	}
}

func TestScore(t *testing.T) {
	good := sample{load{OK: true, See: .3, Full: 1}, load{OK: true, See: .2, Full: .5}}
	bad := sample{load{Err: "超时"}, load{OK: true, See: .2, Full: .5}}
	if s := summarize([]sample{good, good}); s.Score < 99.9 || s.Failed != 0 {
		t.Errorf("满分的节点得了 %+v", s)
	}
	// 一半首次打不开：首次平均 10.15 秒是 0 分，再次打开是满的 25 分，偏慢时 17.9 秒还有不到 1 分
	if s := summarize([]sample{good, bad}); s.Score < 25.5 || s.Score > 26 || s.Failed != 1 || s.Slowest != limit || s.First != .3 {
		t.Errorf("有失败的节点得了 %+v", s)
	}
	if s := summarize([]sample{{load{}, load{}}}); s.Score != 0 || s.Failed != 2 {
		t.Errorf("全部失败的节点得了 %+v", s)
	}
}

func TestTableFits(t *testing.T) {
	pickColors(true)
	r := report{Sites: defaultSites, Rounds: 5, Browser: "Google Chrome"}
	for _, n := range []string{"节点甲", "名字特别特别特别特别特别特别特别特别特别特别长的节点", "🏳️ 节点乙"} {
		s := summarize([]sample{{load{OK: true, See: 1, Full: 19.99}, load{Err: "超时"}}})
		r.Rows = append(r.Rows, row{Node: &node{Name: n}, Score: s.Score, Sites: slices.Repeat([]stats{s}, len(r.Sites))})
	}
	for _, width := range []int{80, 100, 200} {
		for tab := range len(r.Sites) + 1 {
			for _, l := range append(r.table(tab, width), r.notes(tab, width)...) {
				if w := lipgloss.Width(l); w > width {
					t.Errorf("终端宽 %d，第 %d 个标签有一行宽 %d：%s", width, tab, w, l)
				}
			}
		}
	}
}

// fakeSocks 是一个最小的 SOCKS5 服务，把 TCP 和 UDP 都原样送回去，前面加上目标地址。
func fakeSocks(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	serve := func(c net.Conn) {
		defer c.Close()
		b := make([]byte, 512)
		io.ReadFull(c, b[:2])
		io.ReadFull(c, b[2:2+b[1]])
		c.Write([]byte{5, 0})
		io.ReadFull(c, b[:4])
		cmd := b[1]
		switch b[3] {
		case 1:
			io.ReadFull(c, b[:6])
		case 3:
			io.ReadFull(c, b[:1])
			n := int(b[0])
			io.ReadFull(c, b[:n+2])
			b = append(b[:n:n], b[n:]...)
			if cmd == 1 {
				c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
				c.Write([]byte(string(b[:n]) + ":"))
				io.Copy(c, c)
				return
			}
		}
		u, _ := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		defer u.Close()
		c.Write(binary.BigEndian.AppendUint16([]byte{5, 0, 0, 1, 0, 0, 0, 0}, uint16(u.LocalAddr().(*net.UDPAddr).Port)))
		go func() {
			p := make([]byte, 2048)
			for {
				n, from, err := u.ReadFromUDP(p)
				if err != nil {
					return
				}
				u.WriteToUDP(p[:n], from)
			}
		}()
		io.Copy(io.Discard, c)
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

func TestSlot(t *testing.T) {
	n := &node{}
	n.addr = fakeSocks(t)
	n.dns.Store("a.example", netip.MustParseAddr("192.0.2.1"))
	s := &slot{ports: map[string]int{}, bytes: new(atomic.Int64)}
	port, err := s.port("a.example")
	if err != nil {
		t.Fatal(err)
	}
	s.use(context.Background(), n)
	tcp := func() string {
		c, err := net.Dial("tcp", local(port))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(3 * time.Second))
		c.Write([]byte("hello"))
		b := make([]byte, 15)
		got, _ := io.ReadFull(c, b)
		return string(b[:got])
	}
	udp := func(wait time.Duration) string {
		c, err := net.Dial("udp", local(port))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(wait))
		c.Write([]byte("hello"))
		b := make([]byte, 100)
		got, _ := c.Read(b)
		return string(b[:got])
	}
	if a, b := tcp(), udp(300*time.Millisecond); a != "" || b != "" {
		t.Errorf("还没开始打开网页就放行了：%q %q", a, b)
	}
	s.open.Store(true)
	if got := tcp(); got != "a.example:hello" {
		t.Errorf("TCP 收到 %q", got)
	}
	if got := udp(3 * time.Second); got != "hello" {
		t.Errorf("UDP 收到 %q", got)
	}
	s.use(context.Background(), nil)
	if got := tcp(); got != "" {
		t.Errorf("没有节点时收到 %q", got)
	}
}

func TestRemember(t *testing.T) {
	state := []byte(`{"net":{"http_server_properties":{"servers":[{"server":"https://a"}],"broken_alternative_services":[{"host":"a"}],"version":5}}}`)
	if got := string(remember(state, true)); got != `{"net":{"http_server_properties":{"servers":[{"server":"https://a"}],"version":5}}}` {
		t.Errorf("整理成了 %s", got)
	}
	state = []byte(`{"net":{"http_server_properties":{"servers":[{"server":"https://a"},{"alternative_service":[{"port":443}],"anonymization":["x",false,0],"server":"https://b"}],"version":5}}}`)
	got := string(remember(state, false))
	if strings.Count(got, `"broken_count"`) != 1 || !strings.Contains(got, `{"broken_alternative_services":[{"anonymization":["x",false,0],"broken_count":1,`) || !strings.Contains(got, `"host":"b","port":443,"protocol_str":"quic"}]`) {
		t.Errorf("UDP 不能用时整理成了 %s", got)
	}
	if got := string(remember([]byte("坏的"), false)); got != "坏的" {
		t.Errorf("看不懂的内容不该改：%s", got)
	}
}

func TestForward(t *testing.T) {
	server, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	go func() {
		b := make([]byte, 2048)
		for {
			n, from, err := server.ReadFromUDP(b)
			if err != nil {
				return
			}
			server.WriteToUDP(append([]byte("re:"), b[:n]...), from)
		}
	}()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	port, err := forward(ctx, nic{}, server.LocalAddr().(*net.UDPAddr).AddrPort())
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"one", "two"} { // 两个来源互不串
		c, _ := net.Dial("udp", local(port))
		defer c.Close()
		c.SetDeadline(time.Now().Add(3 * time.Second))
		c.Write([]byte(text))
		b := make([]byte, 100)
		if n, _ := c.Read(b); string(b[:n]) != "re:"+text {
			t.Errorf("收到 %q", b[:n])
		}
	}
}

package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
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
	want := []site{{"Google", "https://www.google.com/"}, {"GitHub", "https://github.com/cli/cli"}, {"X", "https://x.com/"}, {"Telegram", "https://web.telegram.org/"}, {"Instagram", "https://www.instagram.com/"}}
	for _, urls := range [][]string{nil, {"www.instagram.com", "https://x.com/"}} {
		got, err := (&options{urls: urls}).sites()
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("加测 %v 后的网站是 %v，错误 %v", urls, got, err)
		}
	}
}

func TestTableFits(t *testing.T) {
	pickColors(true)
	r := report{Sites: defaultSites, Rounds: 5}
	for _, n := range []string{"节点甲", "名字特别特别特别特别特别特别特别特别特别特别长的节点", "🏳️ 节点乙"} {
		s := summarize([]load{{OK: true, Latency: 19.99, Full: 19.99}, {Err: "超时"}})
		r.Rows = append(r.Rows, row{Node: &node{Name: n}, Score: s.Score, Sites: slices.Repeat([]stats{s}, len(r.Sites))})
	}
	fits := func(tabs int) {
		t.Helper()
		if got := len(r.tabs()); got != tabs {
			t.Fatalf("有 %d 个标签", got)
		}
		for _, width := range []int{80, 100, 200} {
			for tab := range r.tabs() {
				for _, l := range append(r.table(tab, width), r.notes(tab, width)...) {
					if w := lipgloss.Width(l); w > width {
						t.Errorf("终端宽 %d，第 %d 个标签有一行宽 %d：%s", width, tab, w, l)
					}
				}
			}
		}
	}
	fits(6)
	if line := ansi.Strip(r.table(1, 100)[1]); !strings.Contains(line, "19990 ms") || !strings.Contains(line, "超时") {
		t.Errorf("有一次失败的节点显示成了 %q", line)
	}
	// 选了测速时多一个标签
	r.Rows[0].Speed = &speed{OK: true, Mbps: 123.4, Stall: 1.25, MB: 500}
	r.Rows[1].Speed = &speed{Err: "连不上"}
	r.Rows[2].Speed = &speed{Err: "测速网站拒绝了（429）", status: 429}
	fits(7)
}

// TestTabBar 确认窗口再窄也看得到当前的标签，也不会超宽。
func TestTabBar(t *testing.T) {
	r := report{Sites: append(slices.Clone(defaultSites), site{"example.com", ""}, site{"example.org", ""}), Rows: []row{{Node: &node{}, Speed: &speed{}}}}
	for _, width := range []int{40, 80, 200} {
		for i, name := range r.tabs() {
			line := ansi.Strip((&results{r: r, tab: i, width: width}).bar())
			if !strings.Contains(line, name) || lipgloss.Width(line) > width {
				t.Errorf("宽 %d 时切到 %s，标签栏是 %q", width, name, line)
			}
		}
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

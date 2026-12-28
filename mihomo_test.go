package main

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func newLayout(s *subscription) *layout {
	return &layout{sub: s, names: map[*node]string{}, grouped: map[string]string{}}
}

const chained = `
proxies:
  - {name: 中转, type: ss, server: r.example, port: 1, cipher: none, password: x}
  - {name: 中转 别名, type: ss, server: r.example, port: 1, cipher: none, password: x}
  - {name: 重名, type: ss, server: a.example, port: 1, cipher: none, password: x}
  - {name: 重名, type: ss, server: b.example, port: 1, cipher: none, password: x}
  - {name: 经节点, type: ss, server: c.example, port: 1, cipher: none, password: x, dialer-proxy: 中转}
  - {name: 经去重的节点, type: ss, server: d.example, port: 1, cipher: none, password: x, dialer-proxy: 中转 别名}
  - {name: 经分组, type: ss, server: e.example, port: 1, cipher: none, password: x, dialer-proxy: 外层}
  - {name: 经筛选的分组, type: ss, server: f.example, port: 1, cipher: none, password: x, dialer-proxy: 筛选}
  - {name: 找不到, type: ss, server: g.example, port: 1, cipher: none, password: x, dialer-proxy: 没有这个}
  - {name: 绕圈甲, type: ss, server: h.example, port: 1, cipher: none, password: x, dialer-proxy: 绕圈乙}
  - {name: 绕圈乙, type: ss, server: i.example, port: 1, cipher: none, password: x, dialer-proxy: 绕圈甲}
proxy-groups:
  - {name: 外层, type: select, proxies: [内层, 经分组, DIRECT]}
  - {name: 内层, type: url-test, url: "https://a.example", interval: 300, proxies: [中转]}
  - {name: 筛选, type: select, include-all: true, proxies: [DIRECT]}
`

func TestLayout(t *testing.T) {
	s, err := parse([]byte(chained))
	if err != nil {
		t.Fatal(err)
	}
	s.tidy()
	for name, want := range map[string]string{ // 写进配置的节点和分组
		"中转":     "n0 r.example",
		"重名":     "n0 a.example",
		"重名 (2)": "n0 b.example",
		"经节点":    "n0 r.example | n1 c.example ← n0",
		"经去重的节点": "n0 r.example | n1 d.example ← n0",
		"经分组":    "n0 r.example | n1 e.example ← g1 | g0 url-test [n0] | g1 select [g0 DIRECT]",
		"经筛选的分组": "", "找不到": "", "绕圈甲": "", "绕圈乙": "",
	} {
		i := slices.IndexFunc(s.nodes, func(n *node) bool { return n.Name == name })
		if i < 0 {
			t.Fatalf("没有节点 %s，只有 %s", name, names(s.nodes))
		}
		l := newLayout(s)
		_, ok := l.add(s.nodes[i])
		var got []string
		for _, p := range l.proxies {
			var x struct {
				Name, Server string
				Via          string `yaml:"dialer-proxy"`
			}
			p.Decode(&x)
			text := x.Name + " " + x.Server
			if x.Via != "" {
				text += " ← " + x.Via
			}
			got = append(got, text)
		}
		for _, g := range l.groups {
			got = append(got, fmt.Sprint(g["name"], " ", g["type"], " ", g["proxies"]))
		}
		if text := strings.Join(got, " | "); ok != (want != "") || ok && text != want {
			t.Errorf("%s：%v %s", name, ok, text)
		}
	}
	// 一起写的时候，内部的名字不能重复
	l, seen := newLayout(s), map[string]bool{}
	for _, n := range s.nodes {
		if as, ok := l.add(n); ok && seen[as] {
			t.Errorf("%s 和别的节点都叫 %s", n.Name, as)
		} else if ok {
			seen[as] = true
		}
	}
}

func TestFlatten(t *testing.T) {
	s, err := parse([]byte(`
a: &a {type: ss, cipher: none, password: x, port: 1}
b: &b {port: 2, udp: true, opts: &o {short-id: 0123}}
proxies:
  - {<<: *a, name: 甲, server: a.example}
  - {<<: [*a, *b], name: 乙, server: b.example, password: y}
  - {name: 丙, type: ss, server: c.example, opts: *o}
`))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range s.nodes {
		out, _ := yaml.Marshal(renamed(*n.raw, "n", ""))
		got = append(got, strings.TrimSpace(string(out)))
	}
	want := []string{
		"{name: n, server: a.example, type: ss, cipher: none, password: x, port: 1}",
		"{name: n, server: b.example, password: y, type: ss, cipher: none, port: 1, udp: true, opts: {short-id: 0123}}",
		"{name: n, type: ss, server: c.example, opts: {short-id: 0123}}",
	}
	if !slices.Equal(got, want) {
		t.Errorf("展开成了\n%s", strings.Join(got, "\n"))
	}
	// 层层引用会展开成天文数字，要放弃
	bomb := "x0: &x0 [a, a, a, a, a, a, a, a, a, a]\n"
	for i := range 9 {
		bomb += fmt.Sprintf("x%d: &x%d [%s*x%d]\n", i+1, i+1, strings.Repeat(fmt.Sprintf("*x%d, ", i), 9), i)
	}
	s, _ = parse([]byte(bomb + "proxies:\n  - {name: 坏, type: ss, y: *x9}\n  - {name: 好, type: ss}\n"))
	if s == nil || names(s.nodes) != "好" {
		t.Errorf("没有去掉引用太多的节点：%+v", s)
	}
}

// links 是各种写法的通用链接，注释是 mihomo 1.19.36 给它们起的名字。
func links() string {
	b64, raw := base64.StdEncoding.EncodeToString, base64.RawURLEncoding.EncodeToString
	const id = "b831381d-6324-4d53-ad4f-8cda48b30811"
	return strings.Join([]string{
		"vless://" + id + "@vl.example:443?security=tls&type=tcp&path=/@x#%E9%A6%99%E6%B8%AF%201",                                                   // 香港 1
		"unknown://认不出@x.example:1#丢掉的",                                                                                                             // 没有
		"vless://" + id + "@vl2.example:443?security=tls&type=tcp#%E9%A6%99%E6%B8%AF%201",                                                           // 香港 1-01
		"vmess://" + b64([]byte(`{"v":"2","ps":"VM 节点","add":"vm.example","port":443,"id":"`+id+`","aid":"0","net":"tcp","type":"none","tls":""}`)), // VM 节点
		"ss://" + b64([]byte("aes-128-gcm:x")) + "@ss.example:1#SS%20A",                                                                             // SS A
		"ss://" + b64([]byte("aes-128-gcm:x@old.example:8388")) + "#SS%20Old",                                                                       // SS Old
		"ssr://" + raw([]byte("ssr.example:8388:origin:aes-256-cfb:plain:"+raw([]byte("pw"))+"/?remarks="+raw([]byte("SSR 节点")))),                   // SSR 节点
		"trojan://pw@tr.example:443#TR+A",             // TR+A
		"hysteria2://pw@hy.example:443/?sni=a#HY",     // HY
		"tuic://" + id + ":pw@[2001:db8::1]:443#TUIC", // TUIC
	}, "\n")
}

const linkNames, linkServers = "香港 1,香港 1-01,VM 节点,SS A,SS Old,SSR 节点,TR+A,HY,TUIC", "vl.example,vl2.example,vm.example,ss.example,old.example,ssr.example,tr.example,hy.example,2001:db8::1"

func servers(nodes []*node) string {
	var l []string
	for _, n := range nodes {
		l = append(l, n.server)
	}
	return strings.Join(l, ",")
}

func TestFillServers(t *testing.T) {
	var nodes []*node
	for name := range strings.SplitSeq(linkNames, ",") {
		nodes = append(nodes, &node{Name: name, server: name})
	}
	nodes = append(nodes, &node{Name: "对不上", server: "对不上"})
	fillServers(nodes, []byte(links()))
	if got := servers(nodes); got != linkServers+",对不上" {
		t.Errorf("服务器是 %s", got)
	}
}

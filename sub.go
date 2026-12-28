package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// node 是订阅里的一个节点。三种来源：mihomo 的配置（raw）、tsubasa 链接（tsubasa）、通用链接（两个都没有，由 mihomo 解析）。
type node struct {
	Name string
	Kind string // 协议名
	Skip string // 不测的原因

	raw     *yaml.Node
	via     string // 要经过的中转（dialer-proxy），节点或分组原来的名字
	tsubasa *url.URL
	server  string // 同一台服务器的节点不同时测

	exit
	state []byte // 浏览器记住的「哪些网站支持 HTTP/3」
}

type subscription struct {
	nodes []*node
	links []byte         // 通用链接的原文，交给 mihomo 解析
	dns   map[string]any // 订阅自带的、解析节点域名用的 DNS

	// 全部节点和分组，按原来的名字找。没选中的节点也可能是别人的中转
	proxies map[string]*node
	groups  map[string]object
}

// usesFakeTCP 说明这个节点只能用伪装 TCP 连。
func (n *node) usesFakeTCP() bool {
	return n.tsubasa != nil && n.tsubasa.Query().Get("transport") == "faketcp"
}

var linkLine = regexp.MustCompile(`^[a-z][a-z0-9+.-]*://`)

// 机场放在节点列表里的提示信息，不是节点
var notice = regexp.MustCompile(`(?i)剩余流量|流量重置|距离.*重置|套餐到期|到期时间|过期时间|有效期|官网|网址|更新订阅|^traffic\b|^expire`)

const mihomoUA, yamabikoUA = "clash.meta/" + mihomoVersion + " mihomo/" + mihomoVersion, "yamabiko/" + yamabikoVersion

// fetch 用两种客户端的名义各取一次订阅：面板会按客户端返回不同的节点。
func fetch(ctx context.Context, link string) (*subscription, error) {
	type answer struct {
		body []byte
		err  error
	}
	get := func(ua string) chan answer {
		c := make(chan answer, 1)
		go func() { b, err := download(ctx, link, ua); c <- answer{b, err} }()
		return c
	}
	a, b := get(mihomoUA), get(yamabikoUA)
	normal, tsu := <-a, <-b
	if normal.err != nil && tsu.err != nil {
		return nil, normal.err
	}
	s, err := parse(normal.body)
	if other, _ := parse(tsu.body); other != nil {
		// 不认识 yamabiko 的面板会返回普通节点，只取 tsubasa 的
		for _, n := range other.nodes {
			if n.tsubasa != nil {
				if s == nil {
					s = &subscription{}
				}
				s.nodes = append(s.nodes, n)
			}
		}
	}
	if s == nil {
		return nil, err
	}
	s.tidy()
	return s, nil
}

func download(ctx context.Context, link, ua string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	var last error
	for try := range 3 {
		req, err := http.NewRequestWithContext(ctx, "GET", link, nil)
		if err != nil {
			return nil, errors.New("链接的格式不对")
		}
		req.Header.Set("User-Agent", ua)
		resp, err := web.Do(req)
		if err == nil {
			body, err2 := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
			resp.Body.Close()
			if resp.StatusCode == 200 && err2 == nil {
				return body, nil
			}
			if err = err2; err == nil {
				err = fmt.Errorf("服务器返回 %d", resp.StatusCode)
			}
		}
		var u *url.Error // 错误信息里带着完整链接，去掉
		if errors.As(err, &u) {
			err = u.Err
		}
		last = err
		select {
		case <-ctx.Done():
			return nil, last
		case <-time.After(time.Duration(try+1) * 500 * time.Millisecond):
		}
	}
	return nil, last
}

// parse 认出三种内容：Clash/mihomo 的 YAML、一行一个的链接、整体做过 base64 的链接。
func parse(body []byte) (*subscription, error) {
	text := strings.TrimSpace(strings.TrimPrefix(string(body), "\ufeff"))
	if text == "" {
		return nil, errors.New("订阅是空的")
	}
	if !strings.Contains(text, "://") {
		if b, ok := decode64(text); ok {
			text = strings.TrimSpace(b)
		}
	}
	var doc struct {
		Proxies []yaml.Node    `yaml:"proxies"`
		Groups  []yaml.Node    `yaml:"proxy-groups"`
		DNS     map[string]any `yaml:"dns"`
	}
	if yaml.Unmarshal([]byte(text), &doc) == nil && len(doc.Proxies) > 0 {
		s := &subscription{dns: doc.DNS, proxies: map[string]*node{}, groups: map[string]object{}}
		for i := range doc.Proxies {
			var p struct {
				Name, Type, Server string
				Via                string `yaml:"dialer-proxy"`
			}
			raw := flatten(&doc.Proxies[i])
			if raw == nil || raw.Decode(&p) != nil || p.Name == "" || p.Type == "" {
				continue
			}
			n := &node{Name: p.Name, Kind: p.Type, server: p.Server, raw: raw, via: p.Via}
			s.nodes = append(s.nodes, n)
			if s.proxies[p.Name] == nil {
				s.proxies[p.Name] = n
			}
		}
		for i := range doc.Groups {
			var g object
			if doc.Groups[i].Decode(&g) == nil {
				if name, _ := g["name"].(string); name != "" {
					s.groups[name] = g
				}
			}
		}
		return s, nil
	}
	s := &subscription{}
	var others []string
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "tsubasa://") {
			if n, err := parseTsubasa(line); err == nil {
				s.nodes = append(s.nodes, n)
			}
		} else if linkLine.MatchString(line) {
			others = append(others, line)
		}
	}
	s.links = []byte(strings.Join(others, "\n"))
	if len(s.nodes) == 0 && len(others) == 0 {
		return nil, errors.New("没有认出节点，请确认这是 Clash 或通用的订阅链接")
	}
	return s, nil
}

// decode64 认各种写法的 base64，中间有换行也可以。
func decode64(text string) (string, bool) {
	text = strings.Join(strings.Fields(text), "")
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(text); err == nil {
			return string(b), true
		}
	}
	return "", false
}

// flatten 把锚点（*x）和合并（<<: *x）展开成普通写法。节点会单独写进另一份配置，那里没有锚点的定义。
// 引用套得太多时返回 nil。
func flatten(n *yaml.Node) *yaml.Node {
	left := 10000
	var expand func(*yaml.Node) *yaml.Node
	expand = func(n *yaml.Node) *yaml.Node {
		if left--; left < 0 {
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"}
		}
		if n.Kind == yaml.AliasNode {
			return expand(n.Alias)
		}
		c := *n
		c.Anchor, c.Content = "", nil
		if n.Kind != yaml.MappingNode {
			for _, x := range n.Content {
				c.Content = append(c.Content, expand(x))
			}
			return &c
		}
		has := map[string]bool{}
		var merged []*yaml.Node
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], expand(n.Content[i+1])
			if k.Tag != "!!merge" {
				has[k.Value] = true
				c.Content = append(c.Content, expand(k), v)
			} else if v.Kind == yaml.SequenceNode {
				merged = append(merged, v.Content...)
			} else {
				merged = append(merged, v)
			}
		}
		for _, m := range merged { // 自己写的优先，然后是排在前面的
			for i := 0; m.Kind == yaml.MappingNode && i+1 < len(m.Content); i += 2 {
				if k := m.Content[i]; !has[k.Value] {
					has[k.Value] = true
					c.Content = append(c.Content, k, m.Content[i+1])
				}
			}
		}
		return &c
	}
	if out := expand(n); left >= 0 {
		return out
	}
	return nil
}

// linkServer 从通用链接里取出节点的名字和服务器。
func linkServer(link string) (name, server string) {
	kind, rest, _ := strings.Cut(link, "://")
	body, name, _ := strings.Cut(rest, "#")
	if s, err := url.PathUnescape(name); err == nil {
		name = s
	}
	body, _, _ = strings.Cut(body, "?")
	switch kind {
	case "vmess": // 常见的写法是一段 base64 的 JSON，也有和 vless 一样的
		var v struct{ PS, Add string }
		if text, ok := decode64(body); ok && json.Unmarshal([]byte(text), &v) == nil {
			return v.PS, v.Add
		}
	case "ssr": // 服务器:端口:协议:加密:混淆:密码/?remarks=名字
		text, _ := decode64(body)
		text, query, _ := strings.Cut(text, "/?")
		q, _ := url.ParseQuery(query)
		name, _ = decode64(q.Get("remarks"))
		parts := strings.Split(text, ":")
		return name, strings.Join(parts[:max(0, len(parts)-5)], ":")
	case "ss": // 旧的写法把服务器也编码进去了
		if text, ok := decode64(body); ok && !strings.Contains(body, "@") {
			body = text
		}
	}
	if u, err := url.Parse("x://" + body[strings.LastIndex(body, "@")+1:]); err == nil {
		server = u.Hostname()
	}
	return name, server
}

var repeated = regexp.MustCompile(`-\d{2,}$`)

// fillServers 给 mihomo 解析出来的节点补上服务器，它自己不说。
// 两边顺序一样，但 mihomo 会丢掉认不出的链接，给重名的加上「-01」。
func fillServers(nodes []*node, links []byte) {
	type entry struct{ name, server string }
	var list []entry
	for line := range strings.Lines(string(links)) {
		name, server := linkServer(strings.TrimSpace(line))
		list = append(list, entry{name, server})
	}
	for _, n := range nodes {
		for i, e := range list {
			if e.server != "" && (e.name == n.Name || e.name == repeated.ReplaceAllString(n.Name, "")) {
				n.server, list = e.server, list[i+1:]
				break
			}
		}
	}
}

func parseTsubasa(line string) (*node, error) {
	u, err := url.Parse(line)
	if err != nil {
		return nil, err
	}
	n := &node{Name: u.Fragment, Kind: "tsubasa", tsubasa: u, server: u.Hostname()}
	if n.Name == "" {
		n.Name = u.Host
	}
	q := u.Query()
	_, _, err = net.ParseCIDR(q.Get("ip"))
	switch t := q.Get("transport"); {
	case u.Port() == "" || u.User == nil || q.Get("ip") != "" && err != nil:
		n.Skip = "链接不完整"
	case t != "" && t != "udp" && t != "faketcp" && t != "faketcp-auto":
		n.Skip = "不认识的传输方式 " + t
	case q.Get("via") != "":
		n.Skip = "还不支持经过中继的节点"
	}
	return n, nil
}

// tidy 去掉提示信息和配置完全一样的节点，并让名字不重复。
func (s *subscription) tidy() {
	seen, names := map[string]bool{}, map[string]int{}
	kept := s.nodes[:0]
	for _, n := range s.nodes {
		if notice.MatchString(n.Name) {
			continue
		}
		if n.raw != nil {
			var m map[string]any
			_ = n.raw.Decode(&m)
			delete(m, "name")
			key, _ := yaml.Marshal(m)
			if seen[string(key)] {
				continue
			}
			seen[string(key)] = true
		}
		if names[n.Name]++; names[n.Name] > 1 {
			n.Name = fmt.Sprintf("%s (%d)", n.Name, names[n.Name])
		}
		kept = append(kept, n)
	}
	s.nodes = kept
}

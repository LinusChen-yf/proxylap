package main

import (
	"context"
	"encoding/base64"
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
	tsubasa *url.URL
	server  string // 同一台服务器的节点不同时测

	exit
	state []byte // 浏览器记住的「哪些网站支持 HTTP/3」
}

type subscription struct {
	nodes []*node
	links []byte         // 通用链接的原文，交给 mihomo 解析
	dns   map[string]any // 订阅自带的、解析节点域名用的 DNS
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
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
			if b, err := enc.DecodeString(strings.Join(strings.Fields(text), "")); err == nil {
				text = strings.TrimSpace(string(b))
				break
			}
		}
	}
	var doc struct {
		Proxies []yaml.Node    `yaml:"proxies"`
		DNS     map[string]any `yaml:"dns"`
	}
	if yaml.Unmarshal([]byte(text), &doc) == nil && len(doc.Proxies) > 0 {
		s := &subscription{dns: doc.DNS}
		for i := range doc.Proxies {
			var p struct{ Name, Type, Server string }
			if doc.Proxies[i].Decode(&p) == nil && p.Name != "" && p.Type != "" {
				s.nodes = append(s.nodes, &node{Name: p.Name, Kind: p.Type, server: p.Server, raw: &doc.Proxies[i]})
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

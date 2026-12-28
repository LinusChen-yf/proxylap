package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// mihomo 日志里的两种内容：哪个节点的配置有问题，和要给用户看的错误。
var badProxy, errorLine = regexp.MustCompile(`proxy (\d+): `), regexp.MustCompile(`level=(error|fatal)`)

// mihomoConfig 是不含节点的基本配置。dns 是订阅自带的 DNS 设置。
func mihomoConfig(card nic, dns map[string]any) object {
	conf := object{"mode": "rule", "log-level": "warning", "ipv6": true, "tcp-concurrent": true,
		"profile": object{"store-selected": false, "store-fake-ip": false}, "rules": []string{"MATCH,REJECT"}}
	if card.Index != 0 {
		conf["interface-name"] = card.Name
	}
	// 节点域名按订阅指定的 DNS 查，和平时的客户端一样。system 会问到正在用的代理软件，不能用；
	// # 后面可以是订阅里的分组名，这里没有那些分组，去掉，只留 h3=true 这样的参数
	usable := func(v any) (l []string) {
		items, ok := v.([]any)
		if !ok {
			items = []any{v}
		}
		for _, x := range items {
			s, _ := x.(string)
			server, rest, _ := strings.Cut(s, "#")
			if server == "" || server == "system" || strings.HasPrefix(server, "dhcp") {
				continue
			}
			var keep []string
			for p := range strings.SplitSeq(rest, "&") {
				if strings.Contains(p, "=") {
					keep = append(keep, p)
				}
			}
			if len(keep) > 0 {
				server += "#" + strings.Join(keep, "&")
			}
			l = append(l, server)
		}
		return l
	}
	d := object{"enable": true, "ipv6": true, "default-nameserver": []string{"223.5.5.5", "119.29.29.29", "1.1.1.1"},
		"nameserver": []string{"https://223.5.5.5/dns-query", "https://1.12.12.12/dns-query", "https://1.1.1.1/dns-query"}}
	for _, k := range []string{"default-nameserver", "proxy-server-nameserver"} {
		if l := usable(dns[k]); len(l) > 0 {
			d[k] = l
		}
	}
	if d["proxy-server-nameserver"] == nil {
		d["proxy-server-nameserver"] = d["nameserver"]
	}
	policy := object{}
	from, _ := dns["proxy-server-nameserver-policy"].(object)
	for k, v := range from {
		if l := usable(v); len(l) > 0 && !strings.HasPrefix(k, "geosite:") && !strings.HasPrefix(k, "rule-set:") { // 这两种要另外下载数据
			policy[k] = l
		}
	}
	if len(policy) > 0 {
		d["proxy-server-nameserver-policy"] = policy
	}
	conf["dns"] = d
	return conf
}

func runMihomo(ctx context.Context, home string, conf object, ports []int) (*output, error) {
	text, err := yaml.Marshal(conf)
	if err != nil {
		return nil, err
	}
	// 配置从标准输入给它，密码不写进硬盘
	cmd := exec.CommandContext(ctx, mihomoCore.exe(), "-d", home, "-f", "-")
	cmd.Stdin = bytes.NewReader(text)
	return launch(ctx, cmd, ports, 20*time.Second)
}

// listLinks 让 mihomo 解析通用链接（vless://、ss:// 等），得到节点的名字和协议。
func listLinks(ctx context.Context, home string, links []byte) ([]*node, error) {
	file := filepath.Join(home, "links.txt")
	defer os.Remove(file)
	if err := os.WriteFile(file, links, 0o600); err != nil {
		return nil, err
	}
	ports, err := freePorts(1)
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	conf := mihomoConfig(nic{}, nil)
	conf["external-controller"], conf["secret"] = local(ports[0]), rand.Text()
	conf["proxy-providers"] = linkProvider()
	if out, err := runMihomo(ctx, home, conf, ports); err != nil {
		return nil, fmt.Errorf("%w\n%s", err, errorLines(out))
	}
	// 接口开了之后它才读文件，等到有节点为止
	for range 50 {
		req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+local(ports[0])+"/providers/proxies/links", nil)
		req.Header.Set("Authorization", "Bearer "+conf["secret"].(string))
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			return nil, err
		}
		var r struct {
			Proxies []struct{ Name, Type string }
		}
		err = json.NewDecoder(resp.Body).Decode(&r)
		resp.Body.Close()
		if err == nil && len(r.Proxies) > 0 {
			var nodes []*node
			for _, p := range r.Proxies {
				nodes = append(nodes, &node{Name: p.Name, Kind: strings.ToLower(p.Type), server: p.Name})
			}
			fillServers(nodes, links)
			return nodes, nil
		}
		pause(ctx, 200*time.Millisecond)
	}
	return nil, errors.New("没有认出节点")
}

func linkProvider() object {
	return object{"links": object{"type": "file", "path": "./links.txt", "health-check": object{"enable": false}}}
}

// layout 把节点排进一份 mihomo 配置：要测的节点，加上它们要经过的中转。
// 配置里用内部的名字，原来的名字可能重复。
type layout struct {
	sub     *subscription
	nodes   []*node // 和 proxies 一一对应
	proxies []yaml.Node
	groups  []object
	names   map[*node]string // 空的表示正在加，再遇到就是绕回了自己
	grouped map[string]string
}

// add 写进一个节点，返回它在配置里的名字。它或者它的中转用不了时返回 false。
func (l *layout) add(n *node) (string, bool) {
	if as, ok := l.names[n]; ok {
		return as, as != ""
	}
	if n.Skip != "" {
		return "", false
	}
	l.names[n] = ""
	via := ""
	if n.via != "" {
		var ok bool
		if via, ok = l.target(n.via); !ok {
			delete(l.names, n)
			return "", false
		}
	}
	as := "n" + strconv.Itoa(len(l.nodes))
	l.names[n] = as
	l.nodes, l.proxies = append(l.nodes, n), append(l.proxies, renamed(*n.raw, as, via))
	return as, true
}

// target 写进一个中转，可以是节点，也可以是分组。
func (l *layout) target(name string) (string, bool) {
	if n := l.sub.proxies[name]; n != nil {
		return l.add(n)
	}
	if as, ok := l.grouped[name]; ok {
		return as, as != ""
	}
	g := l.sub.groups[name]
	if g == nil {
		return name, name == "DIRECT"
	}
	for _, k := range []string{"use", "include-all", "include-all-proxies", "include-all-providers"} {
		if g[k] != nil && g[k] != false { // 成员不是直接列出来的，这里还原不了
			return "", false
		}
	}
	l.grouped[name] = ""
	c := object{}
	for _, k := range []string{"type", "url", "interval", "tolerance", "lazy", "strategy", "expected-status"} {
		if g[k] != nil {
			c[k] = g[k]
		}
	}
	var members []string
	list, _ := g["proxies"].([]any)
	for _, x := range list {
		if s, ok := x.(string); ok {
			if as, ok := l.target(s); ok {
				members = append(members, as)
			}
		}
	}
	if len(members) == 0 {
		delete(l.grouped, name)
		return "", false
	}
	as := "g" + strconv.Itoa(len(l.groups))
	c["name"], c["proxies"] = as, members
	l.grouped[name], l.groups = as, append(l.groups, c)
	return as, true
}

// startMihomo 用一个 mihomo 带起所有普通节点，每个节点一个 SOCKS5 端口。
// 有问题的节点会让整份配置失效，所以按它报的序号去掉再试。
func startMihomo(ctx context.Context, home string, card nic, sub *subscription, nodes []*node) error {
	if len(sub.links) > 0 { // 测完和临时文件夹一起删
		if err := os.WriteFile(filepath.Join(home, "links.txt"), sub.links, 0o600); err != nil {
			return err
		}
	}
	for try := 0; ; try++ {
		l := &layout{sub: sub, names: map[*node]string{}, grouped: map[string]string{}}
		var links, listeners []object
		var use []*node
		var entries []string // 和 use 一一对应，是它们在配置里的名字
		for _, n := range nodes {
			if n.Skip != "" {
				continue
			}
			as, ok := "l"+strconv.Itoa(len(links)), true
			if n.raw == nil {
				links = append(links, object{"name": as, "type": "select", "use": []string{"links"}, "filter": "^" + regexp.QuoteMeta(n.Name) + "$"})
			} else if as, ok = l.add(n); !ok {
				n.Skip = "它要经过的中转「" + n.via + "」用不了"
				continue
			}
			use, entries = append(use, n), append(entries, as)
		}
		if len(use) == 0 {
			return nil
		}
		ports, err := freePorts(len(use))
		if err != nil {
			return err
		}
		for i, n := range use {
			n.addr = local(ports[i])
			listeners = append(listeners, object{"name": "in" + strconv.Itoa(i), "type": "socks", "listen": "127.0.0.1", "port": ports[i], "udp": true, "proxy": entries[i]})
		}
		conf := mihomoConfig(card, sub.dns)
		conf["proxies"], conf["listeners"], conf["proxy-groups"] = l.proxies, listeners, append(l.groups, links...)
		if len(links) > 0 {
			conf["proxy-providers"] = linkProvider()
		}
		attempt, stop := context.WithCancel(ctx)
		out, err := runMihomo(attempt, home, conf, ports)
		if err == nil {
			// 只有 TCP 打开、UDP 被占时它照常运行，只记一条日志，结果会悄悄变成没有 HTTP/3
			pause(ctx, 300*time.Millisecond)
			if !strings.Contains(out.String(), "listen err") {
				context.AfterFunc(ctx, stop)
				return nil
			}
			err = errors.New("本机端口被占用")
		}
		stop()
		if try < 3 && strings.Contains(out.String(), "listen err") {
			continue
		}
		m := badProxy.FindStringSubmatch(out.String())
		if m == nil {
			return fmt.Errorf("mihomo 没有正常启动：%w\n%s", err, errorLines(out))
		}
		if i, _ := strconv.Atoi(m[1]); i < len(l.nodes) {
			l.nodes[i].Skip = "mihomo 不接受这个节点的配置"
		} else {
			return fmt.Errorf("mihomo 没有正常启动：%w", err)
		}
	}
}

// renamed 把节点改成内部的名字；经别的节点中转的，中转也换成内部的名字。
func renamed(p yaml.Node, name, via string) yaml.Node {
	p.Content = append([]*yaml.Node(nil), p.Content...)
	for i := 0; i+1 < len(p.Content); i += 2 {
		switch k := p.Content[i].Value; {
		case k == "name":
			p.Content[i+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}
		case k == "dialer-proxy" && via != "":
			p.Content[i+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: via}
		}
	}
	return p
}

func errorLines(out *output) string {
	if out == nil {
		return ""
	}
	var l []string
	for line := range strings.Lines(out.String()) {
		if errorLine.MatchString(line) && len(l) < 3 {
			l = append(l, strings.TrimSpace(line))
		}
	}
	return strings.Join(l, "\n")
}

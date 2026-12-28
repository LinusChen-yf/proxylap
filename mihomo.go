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
			return nodes, nil
		}
		pause(ctx, 200*time.Millisecond)
	}
	return nil, errors.New("没有认出节点")
}

func linkProvider() object {
	return object{"links": object{"type": "file", "path": "./links.txt", "health-check": object{"enable": false}}}
}

// startMihomo 用一个 mihomo 带起所有普通节点，每个节点一个 SOCKS5 端口。
// 有问题的节点会让整份配置失效，所以按它报的序号去掉再试。
func startMihomo(ctx context.Context, home string, card nic, sub *subscription, nodes []*node) error {
	if len(sub.links) > 0 { // 测完和临时文件夹一起删
		if err := os.WriteFile(filepath.Join(home, "links.txt"), sub.links, 0o600); err != nil {
			return err
		}
	}
	alias := map[string]string{}
	for i, n := range nodes {
		alias[n.Name] = fmt.Sprintf("n%d", i)
	}
	for try := 0; ; try++ {
		var raw []*node
		var proxies []yaml.Node
		var groups, listeners []object
		var use []*node
		for _, n := range nodes {
			if n.Skip != "" {
				continue
			}
			use = append(use, n)
			if n.raw != nil {
				raw = append(raw, n)
				proxies = append(proxies, renamed(*n.raw, alias))
			} else {
				groups = append(groups, object{"name": alias[n.Name], "type": "select", "use": []string{"links"}, "filter": "^" + regexp.QuoteMeta(n.Name) + "$"})
			}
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
			listeners = append(listeners, object{"name": "in" + strconv.Itoa(i), "type": "socks", "listen": "127.0.0.1", "port": ports[i], "udp": true, "proxy": alias[n.Name]})
		}
		conf := mihomoConfig(card, sub.dns)
		conf["proxies"], conf["listeners"] = proxies, listeners
		if len(groups) > 0 {
			conf["proxy-groups"], conf["proxy-providers"] = groups, linkProvider()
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
		if i, _ := strconv.Atoi(m[1]); i < len(raw) {
			raw[i].Skip = "mihomo 不接受这个节点的配置"
		} else {
			return fmt.Errorf("mihomo 没有正常启动：%w", err)
		}
	}
}

// renamed 把节点改成内部的名字；经别的节点中转的（dialer-proxy）也跟着改。
func renamed(p yaml.Node, alias map[string]string) yaml.Node {
	p.Content = append([]*yaml.Node(nil), p.Content...)
	for i := 0; i+1 < len(p.Content); i += 2 {
		if k := p.Content[i].Value; k == "name" || k == "dialer-proxy" {
			if a := alias[p.Content[i+1].Value]; a != "" {
				p.Content[i+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: a}
			}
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

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// 浏览器启动时会自己先连上 Google，关掉才能测到真正的第一次连接
const noPreconnect = "--disable-features=AimEnabled,AimServerEligibilityEnabled,AimServerRequestOnStartupEnabled,AimServerRequestOnIdentityChangeEnabled,PreconnectToSearch,PreconnectToSearchDesktop,SearchEnginePreconnect2"

// browser 是用来测试的浏览器。
type browser struct {
	exe   string
	name  string
	dir   string // 临时文件夹
	hosts *hostList
	extra []string // 测试时另加的启动参数
}

// discover 打开一遍网页，收集它们用到的域名。这一次让浏览器走 SOCKS5，什么域名都能加载。
func (b *browser) discover(ctx context.Context, n *node, urls []string) error {
	_, err := b.session(ctx, n, urls, []string{"--proxy-server=socks5://" + n.addr}, func() {})
	n.state = nil
	return err
}

// visit 开一个全新的浏览器，依次在新标签里打开 urls。浏览器以为自己在直接上网。
func (b *browser) visit(ctx context.Context, s *slot, n *node, urls []string) ([]load, error) {
	var rules strings.Builder
	for _, h := range b.hosts.all() {
		p, err := s.port(h)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&rules, "MAP %s:443 127.0.0.1:%d,", h, p)
	}
	s.use(ctx, n)
	defer s.use(ctx, nil)
	return b.session(ctx, n, urls, []string{"--no-proxy-server", "--host-resolver-rules=" + rules.String() + "MAP * ~NOTFOUND"}, func() { s.open.Store(true) })
}

// session 开一个无头浏览器打开 urls，准备好时调用 begin。
// 返回错误表示浏览器本身出了问题，和节点无关。
func (b *browser) session(ctx context.Context, n *node, urls []string, network []string, begin func()) ([]load, error) {
	dir, err := os.MkdirTemp(b.dir, "browser")
	if err != nil {
		return nil, err
	}
	defer removeAll(dir)
	stateDir := filepath.Join(dir, "Default")
	if runtime.GOOS == "windows" {
		stateDir = filepath.Join(stateDir, "Network")
	}
	state := filepath.Join(stateDir, "Network Persistent State")
	if n.state != nil { // 平时用的浏览器早就知道哪些网站支持 HTTP/3
		if err := errors.Join(os.MkdirAll(filepath.Dir(state), 0o755), os.WriteFile(state, n.state, 0o600)); err != nil {
			return nil, err
		}
	}
	if runtime.GOOS == "darwin" {
		network = append(network, "--use-mock-keychain") // 临时资料不访问用户的登录钥匙串
	} else if runtime.GOOS == "linux" {
		network = append(network, "--password-store=basic") // 无桌面的机器也能用临时资料
	}
	network = append(network, b.extra...)
	cmd := exec.CommandContext(ctx, b.exe, append(network, "--headless=new", "--user-data-dir="+dir, "--remote-debugging-port=0", "--no-first-run", "--no-default-browser-check",
		"--disable-background-networking", "--disable-component-update", "--disable-sync", "--disable-extensions", "--mute-audio", "--window-size=1400,900", "--lang=en-US", noPreconnect, "about:blank")...)
	cmd.SysProcAttr = childAttrs()
	// Chromium 会在 TMPDIR 下再建一层目录和 SingletonSocket。
	// 为 Linux 的 Unix 套接字路径留出空间，目录太长时沿用原来的 TMPDIR。
	if runtime.GOOS == "linux" && len(b.dir) <= 54 {
		cmd.Env = append(os.Environ(), "TMPDIR="+b.dir)
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	gone := make(chan struct{})
	go func() { cmd.Wait(); close(gone) }()
	defer func() {
		select {
		case <-gone:
		case <-time.After(4 * time.Second):
			cmd.Process.Kill()
			<-gone
		}
		if saved, err := os.ReadFile(state); err == nil && n.state == nil {
			n.state = remember(saved, n.udp.Load())
		}
	}()
	address, err := debugAddress(ctx, filepath.Join(dir, "DevToolsActivePort"), gone)
	if err != nil {
		cmd.Process.Kill()
		return nil, err
	}
	ws, _, err := websocket.Dial(ctx, address, nil)
	if err != nil {
		cmd.Process.Kill()
		return nil, err
	}
	defer ws.CloseNow()
	ws.SetReadLimit(-1)
	c := &cdp{ws: ws, wait: map[int]chan json.RawMessage{}}
	reading, stop := context.WithCancel(ctx)
	defer stop()
	go c.read(reading)
	pause(ctx, time.Second) // 等浏览器自己启动时的动作做完
	begin()
	var loads []load
	for _, u := range urls {
		l, err := c.open(ctx, b.hosts, u)
		if err != nil {
			cmd.Process.Kill()
			return nil, err
		}
		loads = append(loads, l)
	}
	if c.call(ctx, "", "Browser.close", nil, nil) != nil && ctx.Err() != nil {
		cmd.Process.Kill()
	}
	return loads, nil
}

// remember 整理浏览器记住的内容。UDP 能用的节点，偶然一次没连好不该让后面每轮都不用 HTTP/3；
// UDP 不能用的节点保留「不可用」的记录，平时用的浏览器也是这样直接走 TCP 的。
func remember(state []byte, udp bool) []byte {
	var doc struct {
		Net struct {
			Props map[string]any `json:"http_server_properties"`
		} `json:"net"`
	}
	if !udp || json.Unmarshal(state, &doc) != nil || doc.Net.Props == nil {
		return state
	}
	delete(doc.Net.Props, "broken_alternative_services")
	b, err := json.Marshal(doc)
	if err != nil {
		return state
	}
	return b
}

// debugAddress 等浏览器写出调试接口的地址。
func debugAddress(ctx context.Context, file string, gone chan struct{}) (string, error) {
	for range 300 {
		if b, err := os.ReadFile(file); err == nil {
			if port, id, ok := strings.Cut(strings.TrimSpace(string(b)), "\n"); ok {
				return "ws://127.0.0.1:" + strings.TrimSpace(port) + strings.TrimSpace(id), nil
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-gone:
			return "", errors.New("浏览器一启动就退出了")
		case <-time.After(50 * time.Millisecond):
		}
	}
	return "", errors.New("浏览器没有在 15 秒内启动")
}

// measure 在网页里运行，取出浏览器自己记录的时间。
const measure = `(async()=>{const n=performance.getEntriesByType('navigation')[0];
const lcp=await new Promise(q=>{let v=0;new PerformanceObserver(l=>{for(const e of l.getEntries())v=e.startTime}).observe({type:'largest-contentful-paint',buffered:true});setTimeout(()=>q(v),100)});
return{fcp:performance.getEntriesByName('first-contentful-paint')[0]?.startTime??0,lcp,load:n.loadEventEnd,status:n.responseStatus}})()`

// open 在新标签里打开一个网页，量好时间再关掉标签。
func (c *cdp) open(ctx context.Context, hosts *hostList, address string) (load, error) {
	var target struct{ TargetID string }
	var attached struct{ SessionID string }
	if err := c.call(ctx, "", "Target.createTarget", object{"url": "about:blank"}, &target); err != nil {
		return load{}, err
	}
	if err := c.call(ctx, "", "Target.attachToTarget", object{"targetId": target.TargetID, "flatten": true}, &attached); err != nil {
		return load{}, err
	}
	tab := attached.SessionID
	defer c.call(ctx, "", "Target.closeTarget", object{"targetId": target.TargetID}, nil)
	for _, m := range []string{"Page.enable", "Network.enable"} {
		if err := c.call(ctx, tab, m, nil, nil); err != nil {
			return load{}, err
		}
	}
	var nav struct{ ErrorText string }
	start := time.Now()
	if err := c.call(ctx, tab, "Page.navigate", object{"url": address}, &nav); err != nil && ctx.Err() != nil {
		return load{}, ctx.Err()
	}
	loaded := false
	for !loaded && time.Since(start) < limit*time.Second && ctx.Err() == nil {
		pause(ctx, 25*time.Millisecond)
		loaded = slices.ContainsFunc(c.seen(tab), func(e event) bool { return e.Method == "Page.loadEventFired" })
	}
	c.settle(ctx, tab)
	var got struct {
		Result struct {
			Value struct{ FCP, LCP, Load, Status float64 }
		}
	}
	if err := c.call(ctx, tab, "Runtime.evaluate", object{"returnByValue": true, "awaitPromise": true, "expression": measure}, &got); err != nil && ctx.Err() != nil {
		return load{}, ctx.Err()
	}
	v := got.Result.Value
	l := load{See: v.FCP / 1000, Full: max(v.Load, v.LCP) / 1000}
	l.OK = loaded && nav.ErrorText == "" && v.Status >= 200 && v.Status < 300 && v.FCP > 0
	switch {
	case l.OK:
	case nav.ErrorText != "":
		l.Err = strings.TrimPrefix(nav.ErrorText, "net::")
	case !loaded:
		l.Err = "超时"
	default:
		l.Err = fmt.Sprintf("状态 %.0f", v.Status)
	}
	var used []string
	used, l.Proto, l.Reused = c.traffic(tab)
	hosts.add(used...)
	return l, nil
}

// settle 等首屏的主要内容画完：至少 0.7 秒，并且 0.5 秒内没有新请求，最多 3 秒。
func (c *cdp) settle(ctx context.Context, tab string) {
	for t := time.Now(); time.Since(t) < 3*time.Second && ctx.Err() == nil; {
		pause(ctx, 50*time.Millisecond)
		busy := map[string]bool{}
		var last time.Time
		for _, e := range c.seen(tab) {
			if !strings.HasPrefix(e.Method, "Network.") {
				continue
			}
			var p struct{ RequestID string }
			json.Unmarshal(e.Params, &p)
			last = e.at
			switch e.Method {
			case "Network.requestWillBeSent":
				busy[p.RequestID] = true
			case "Network.loadingFinished", "Network.loadingFailed":
				delete(busy, p.RequestID)
			}
		}
		if time.Since(t) > 700*time.Millisecond && len(busy) == 0 && time.Since(last) > 500*time.Millisecond {
			return
		}
	}
}

// traffic 是一个标签页请求过的域名，和网页本身用的协议、有没有沿用旧连接。
func (c *cdp) traffic(tab string) (hosts []string, proto string, reused bool) {
	for _, e := range c.seen(tab) {
		switch e.Method {
		case "Network.requestWillBeSent":
			var p struct{ Request struct{ URL string } }
			json.Unmarshal(e.Params, &p)
			if u, err := url.Parse(p.Request.URL); err == nil && u.Scheme == "https" && u.Port() == "" {
				hosts = append(hosts, u.Hostname())
			}
		case "Network.responseReceived":
			var p struct {
				Type     string
				Response struct {
					Protocol         string
					ConnectionReused bool
				}
			}
			if json.Unmarshal(e.Params, &p); p.Type == "Document" && proto == "" {
				proto, reused = p.Response.Protocol, p.Response.ConnectionReused
			}
		}
	}
	return hosts, proto, reused
}

// pause 等一会儿，ctx 取消时马上返回。
func pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// removeAll 删文件夹。浏览器刚退出时文件可能还占着，多试几次。
func removeAll(dir string) {
	for range 10 {
		if os.RemoveAll(dir) == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

package main

import (
	"cmp"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/net/http/httpproxy"
	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

func childAttrs() *syscall.SysProcAttr { return nil }

// physicalNIC 找 Wi-Fi 或以太网的默认路由。开着 TUN 时，物理网卡的
// 默认路由可能只对绑定了该网卡的连接有效（RTF_IFSCOPE）。
func physicalNIC() (nic, bool) {
	var fallback nic
	for _, family := range []int{unix.AF_INET, unix.AF_INET6} {
		data, err := route.FetchRIB(family, route.RIBTypeRoute, 0)
		if err != nil {
			continue
		}
		msgs, err := route.ParseRIB(route.RIBTypeRoute, data)
		if err != nil {
			continue
		}
		for _, msg := range msgs {
			m, ok := msg.(*route.RouteMessage)
			if !ok || m.Flags&unix.RTF_UP == 0 || m.Flags&unix.RTF_GATEWAY == 0 || len(m.Addrs) == 0 {
				continue
			}
			switch dst := m.Addrs[unix.RTAX_DST].(type) {
			case *route.Inet4Addr:
				if dst.IP != [4]byte{} {
					continue
				}
			case *route.Inet6Addr:
				if dst.IP != [16]byte{} {
					continue
				}
			default:
				continue
			}
			iface, err := net.InterfaceByIndex(m.Index)
			if err != nil || iface.Flags&net.FlagUp == 0 || !strings.HasPrefix(iface.Name, "en") {
				continue
			}
			card := nic{iface.Name, iface.Index}
			if m.Flags&unix.RTF_IFSCOPE == 0 {
				return card, true
			}
			if fallback.Index == 0 {
				fallback = card
			}
		}
	}
	return fallback, fallback.Index != 0
}

func (n nic) bind(network, _ string, c syscall.RawConn) error {
	if n.Index == 0 {
		return nil
	}
	level, option := unix.IPPROTO_IP, unix.IP_BOUND_IF
	if strings.HasSuffix(network, "6") {
		level, option = unix.IPPROTO_IPV6, unix.IPV6_BOUND_IF
	}
	var result error
	if err := c.Control(func(fd uintptr) {
		result = unix.SetsockoptInt(int(fd), level, option, n.Index)
	}); err != nil {
		return err
	}
	return result
}

// 从 Launch Services 查询默认浏览器的位置，不打开网页。
func findBrowser() (path, name string) {
	const query = `ObjC.import("AppKit");
		$.NSWorkspace.sharedWorkspace.URLForApplicationToOpenURL($.NSURL.URLWithString("https://example.com")).path.js`
	out, _ := exec.Command("/usr/bin/osascript", "-l", "JavaScript", "-e", query).Output()
	dirs := []string{"/Applications"}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, "Applications"))
	}
	return browserIn(strings.TrimSpace(string(out)), dirs)
}

func browserIn(preferred string, dirs []string) (string, string) {
	apps := []string{"Google Chrome", "Microsoft Edge", "Brave Browser", "Vivaldi", "Chromium"}
	check := func(app, name string) string {
		exe := filepath.Join(app, "Contents", "MacOS", name)
		if _, err := exec.LookPath(exe); err == nil {
			return exe
		}
		return ""
	}
	for _, name := range apps {
		if filepath.Base(preferred) == name+".app" {
			if exe := check(preferred, name); exe != "" {
				return exe, name
			}
		}
	}
	for _, name := range apps {
		for _, dir := range dirs {
			if exe := check(filepath.Join(dir, name+".app"), name); exe != "" {
				return exe, name
			}
		}
	}
	return "", ""
}

// scutil 的代理只用于下载。保留环境变量及 NO_PROXY 的优先级。
var macProxy = sync.OnceValue(func() func(*url.URL) (*url.URL, error) {
	out, _ := exec.Command("/usr/sbin/scutil", "--proxy").Output()
	return parseProxySettings(string(out), httpproxy.FromEnvironment())
})

func systemProxy(r *http.Request) (*url.URL, error) {
	return macProxy()(r.URL)
}

func parseProxySettings(text string, cfg *httpproxy.Config) func(*url.URL) (*url.URL, error) {
	values := map[string]string{}
	var exceptions []string
	inList := false
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if line == "}" {
			inList = false
			continue
		}
		key, value, ok := strings.Cut(line, " : ")
		if !ok {
			continue
		}
		if key == "ExceptionsList" {
			inList = true
		} else if inList {
			exceptions = append(exceptions, value)
		} else {
			values[key] = value
		}
	}
	proxy := func(kind, scheme string) string {
		host := values[kind+"Proxy"]
		port, err := strconv.ParseUint(values[kind+"Port"], 10, 16)
		if values[kind+"Enable"] != "1" || host == "" || err != nil || port == 0 {
			return ""
		}
		return scheme + "://" + net.JoinHostPort(strings.Trim(host, "[]"), values[kind+"Port"])
	}
	socks := proxy("SOCKS", "socks5")
	cfg.HTTPProxy = cmp.Or(cfg.HTTPProxy, proxy("HTTP", "http"), socks)
	cfg.HTTPSProxy = cmp.Or(cfg.HTTPSProxy, proxy("HTTPS", "http"), socks)
	cfg.NoProxy += "," + strings.Join(exceptions, ",")
	resolve := cfg.ProxyFunc()
	return func(u *url.URL) (*url.URL, error) {
		if values["ExcludeSimpleHostnames"] == "1" && !strings.ContainsAny(u.Hostname(), ".:") {
			return nil, nil
		}
		return resolve(u)
	}
}

func fakeTCP() (dir, why string) {
	return "", "macOS 版 yamabiko 不支持伪装 TCP"
}

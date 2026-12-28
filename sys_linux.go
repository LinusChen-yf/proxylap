package main

import (
	"cmp"
	"context"
	"encoding/binary"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/http/httpproxy"
	"golang.org/x/sys/unix"
)

// SSH 意外断开或主进程被强制终止时，内核和浏览器也跟着退出。
func childAttrs() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}

// 只看主路由表的默认出口，避开代理软件的策略路由和 TUN 接口。
func physicalNIC() (nic, bool) {
	buf, err := syscall.NetlinkRIB(unix.RTM_GETROUTE, unix.AF_UNSPEC)
	if err != nil {
		return nic{}, false
	}
	msgs, err := syscall.ParseNetlinkMessage(buf)
	if err != nil {
		return nic{}, false
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return nic{}, false
	}
	return defaultNIC(msgs, ifaces)
}

func defaultNIC(msgs []syscall.NetlinkMessage, ifaces []net.Interface) (nic, bool) {
	usable := map[int]string{}
	for _, i := range ifaces {
		if i.Flags&net.FlagUp != 0 && i.Flags&(net.FlagLoopback|net.FlagPointToPoint) == 0 && len(i.HardwareAddr) > 0 {
			usable[i.Index] = i.Name
		}
	}
	var best nic
	var rank uint64
	for _, m := range msgs {
		var rt syscall.RtMsg
		if m.Header.Type != unix.RTM_NEWROUTE {
			continue
		}
		if _, err := binary.Decode(m.Data, binary.NativeEndian, &rt); err != nil ||
			rt.Dst_len != 0 || rt.Src_len != 0 || rt.Table != unix.RT_TABLE_MAIN || rt.Type != unix.RTN_UNICAST {
			continue
		}
		attrs, err := syscall.ParseNetlinkRouteAttr(&m)
		if err != nil {
			continue
		}
		var index int
		var metric uint64
		for _, a := range attrs {
			if len(a.Value) < 4 {
				continue
			}
			switch a.Attr.Type {
			case unix.RTA_OIF:
				index = int(binary.NativeEndian.Uint32(a.Value))
			case unix.RTA_PRIORITY:
				metric = uint64(binary.NativeEndian.Uint32(a.Value))
			}
		}
		if rt.Family == unix.AF_INET6 {
			metric += 1 << 32 // 优先 IPv4，同一地址族选 metric 最小的网卡
		} else if rt.Family != unix.AF_INET {
			continue
		}
		if name := usable[index]; name != "" && (best.Index == 0 || metric < rank) {
			best, rank = nic{name, index}, metric
		}
	}
	return best, best.Index != 0
}

func (n nic) bind(_, _ string, c syscall.RawConn) error {
	if n.Index == 0 {
		return nil
	}
	var result error
	if err := c.Control(func(fd uintptr) {
		result = unix.BindToDevice(int(fd), n.Name)
	}); err != nil {
		return err
	}
	return result
}

// 只把桌面设置用于排序，不执行 .desktop 文件里的命令。
func findBrowser() (path, name string) {
	if p := os.Getenv("PROXYLAP_BROWSER"); p != "" {
		if exe, err := exec.LookPath(p); err == nil {
			return exe, filepath.Base(exe)
		}
		return "", ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "xdg-settings", "get", "default-web-browser").Output()
	return linuxBrowser(strings.TrimSuffix(strings.TrimSpace(string(out)), ".desktop"))
}

func linuxBrowser(preferred string) (string, string) {
	apps := []struct {
		name     string
		commands []string
	}{
		{"Google Chrome", []string{"google-chrome", "google-chrome-stable"}},
		{"Chromium", []string{"chromium", "chromium-browser", "/snap/bin/chromium"}},
		{"Microsoft Edge", []string{"microsoft-edge", "microsoft-edge-stable"}},
		{"Brave", []string{"brave-browser", "brave", "brave-browser-stable"}},
		{"Vivaldi", []string{"vivaldi", "vivaldi-stable"}},
	}
	var path, name string
	for _, app := range apps {
		for _, cmd := range app.commands {
			exe, err := exec.LookPath(cmd)
			if err != nil {
				continue
			}
			if slices.Contains(app.commands, preferred) {
				return exe, app.name
			}
			if path == "" {
				path, name = exe, app.name
			}
			break
		}
	}
	return path, name
}

func linuxProxy() func(*url.URL) (*url.URL, error) {
	cfg := httpproxy.FromEnvironment()
	all := cmp.Or(os.Getenv("all_proxy"), os.Getenv("ALL_PROXY"))
	cfg.HTTPProxy = cmp.Or(cfg.HTTPProxy, all)
	cfg.HTTPSProxy = cmp.Or(cfg.HTTPSProxy, all)
	return cfg.ProxyFunc()
}

var proxyForURL = linuxProxy()

func systemProxy(r *http.Request) (*url.URL, error) {
	return proxyForURL(r.URL)
}

func fakeTCP() (dir, why string) {
	// 容器里的 root 也可能没有原始套接字权限。
	h := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var caps [2]unix.CapUserData
	if unix.Capget(&h, &caps[0]) != nil || caps[0].Effective&(1<<unix.CAP_NET_RAW) == 0 {
		return "", "Linux 上伪装 TCP 需要原始套接字权限，当前用户无法使用"
	}
	return "", ""
}

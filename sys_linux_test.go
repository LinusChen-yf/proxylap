package main

import (
	"encoding/binary"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestLinuxDefaultNIC(t *testing.T) {
	ifaces := []net.Interface{
		{Index: 1, Name: "lo", Flags: net.FlagUp | net.FlagLoopback},
		{Index: 2, Name: "eth0", Flags: net.FlagUp, HardwareAddr: net.HardwareAddr{2, 0, 0, 0, 0, 1}},
		{Index: 3, Name: "wlan0", Flags: net.FlagUp, HardwareAddr: net.HardwareAddr{2, 0, 0, 0, 0, 2}},
		{Index: 4, Name: "tun0", Flags: net.FlagUp | net.FlagPointToPoint},
	}
	route := func(family, table, prefix uint8, index, metric uint32) syscall.NetlinkMessage {
		m := syscall.NetlinkMessage{Header: syscall.NlMsghdr{Type: unix.RTM_NEWROUTE}}
		rt := syscall.RtMsg{Family: family, Table: table, Dst_len: prefix, Type: unix.RTN_UNICAST}
		m.Data, _ = binary.Append(m.Data, binary.NativeEndian, rt)
		for kind, value := range map[uint16]uint32{unix.RTA_OIF: index, unix.RTA_PRIORITY: metric} {
			m.Data, _ = binary.Append(m.Data, binary.NativeEndian, syscall.RtAttr{Len: 8, Type: kind})
			m.Data = binary.NativeEndian.AppendUint32(m.Data, value)
		}
		return m
	}
	msgs := []syscall.NetlinkMessage{
		route(unix.AF_INET, unix.RT_TABLE_MAIN, 0, 4, 1),
		route(unix.AF_INET, unix.RT_TABLE_MAIN, 24, 2, 2),
		route(unix.AF_INET, 100, 0, 3, 3),
	}
	if n, ok := defaultNIC(msgs, ifaces); ok {
		t.Fatalf("误选了非默认物理出口 %v", n)
	}
	msgs = append(msgs, route(unix.AF_INET6, unix.RT_TABLE_MAIN, 0, 3, 4))
	if n, ok := defaultNIC(msgs, ifaces); !ok || n.Name != "wlan0" {
		t.Fatalf("IPv6 出口是 %v", n)
	}
	msgs = append(msgs, route(unix.AF_INET, unix.RT_TABLE_MAIN, 0, 2, 10),
		route(unix.AF_INET, unix.RT_TABLE_MAIN, 0, 3, 20))
	if n, ok := defaultNIC(msgs, ifaces); !ok || n != (nic{"eth0", 2}) {
		t.Fatalf("IPv4 出口是 %v", n)
	}
}

func TestLinuxBrowser(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("PROXYLAP_BROWSER", "")
	for _, cmd := range []string{"google-chrome-stable", "chromium", "brave-browser"} {
		if err := os.WriteFile(filepath.Join(dir, cmd), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, name := linuxBrowser("chromium"); name != "Chromium" {
		t.Fatalf("没有优先用默认浏览器：%s", name)
	}
	if _, name := linuxBrowser("firefox"); name != "Google Chrome" {
		t.Fatalf("没有找到 Chrome：%s", name)
	}
	t.Setenv("PROXYLAP_BROWSER", filepath.Join(dir, "brave-browser"))
	if exe, _ := findBrowser(); exe != os.Getenv("PROXYLAP_BROWSER") {
		t.Fatalf("没有使用指定路径：%s", exe)
	}
}

func TestLinuxProxy(t *testing.T) {
	for _, key := range []string{"http_proxy", "https_proxy", "all_proxy", "no_proxy", "HTTP_PROXY", "REQUEST_METHOD"} {
		t.Setenv(key, "")
	}
	t.Setenv("ALL_PROXY", "socks5://127.0.0.1:1080")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:7890")
	t.Setenv("NO_PROXY", ".local")
	proxy := linuxProxy()
	for addr, want := range map[string]string{
		"http://a.example":  "socks5://127.0.0.1:1080",
		"https://a.example": "http://127.0.0.1:7890",
		"https://a.local":   "", "http://127.0.0.1": "",
	} {
		u, _ := url.Parse(addr)
		p, err := proxy(u)
		if err != nil || p == nil && want != "" || p != nil && p.String() != want {
			t.Errorf("%s 代理为 %v，预期 %q：%v", addr, p, want, err)
		}
	}
}

package main

import (
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/net/http/httpproxy"
)

func TestMacBrowser(t *testing.T) {
	dirs := []string{t.TempDir(), t.TempDir()}
	app := func(dir, name string, mode os.FileMode) string {
		bundle := filepath.Join(dir, name+".app")
		bin := filepath.Join(bundle, "Contents", "MacOS")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bin, name), nil, mode); err != nil {
			t.Fatal(err)
		}
		return bundle
	}
	app(dirs[0], "Google Chrome", 0o644)
	if path, _ := browserIn("", dirs); path != "" {
		t.Fatalf("选了不可执行的浏览器 %s", path)
	}
	app(dirs[1], "Microsoft Edge", 0o755)
	brave := app(dirs[0], "Brave Browser", 0o755)
	if _, name := browserIn(brave, dirs); name != "Brave Browser" {
		t.Fatalf("没有优先用默认浏览器：%s", name)
	}
	if _, name := browserIn("/Applications/Safari.app", dirs); name != "Microsoft Edge" {
		t.Fatalf("没有找到用户安装的 Edge：%s", name)
	}
}

func TestMacProxy(t *testing.T) {
	const settings = `<dictionary> {
  ExceptionsList : <array> {
    0 : *.local
    1 : 10.0.0.0/8
  }
  ExcludeSimpleHostnames : 1
  HTTPEnable : 0
  HTTPProxy : disabled
  HTTPPort : 8080
  HTTPSEnable : 1
  HTTPSProxy : 127.0.0.1
  HTTPSPort : 7890
  SOCKSEnable : 1
  SOCKSProxy : ::1
  SOCKSPort : 1080
}`
	proxy := parseProxySettings(settings, &httpproxy.Config{NoProxy: "skip.example"})
	for raw, want := range map[string]string{
		"https://test.example": "http://127.0.0.1:7890",
		"http://test.example":  "socks5://[::1]:1080",
		"https://skip.example": "", "https://a.local": "", "https://10.0.0.1": "",
		"http://printer": "", "http://127.0.0.1": "", "https://[::1]": "",
	} {
		u, _ := url.Parse(raw)
		got, err := proxy(u)
		if err != nil || got == nil && want != "" || got != nil && got.String() != want {
			t.Errorf("%s 代理为 %v，预期 %q：%v", raw, got, want, err)
		}
	}
	proxy = parseProxySettings(settings, &httpproxy.Config{HTTPSProxy: "http://env:1234"})
	u, _ := url.Parse("https://test.example")
	if got, err := proxy(u); err != nil || got == nil || got.Host != "env:1234" {
		t.Errorf("没有优先用环境变量：%v %v", got, err)
	}
}

func TestMacBind(t *testing.T) {
	lo, err := net.InterfaceByName("lo0")
	if err != nil {
		t.Fatal(err)
	}
	card := nic{lo.Name, lo.Index}
	d := net.Dialer{Control: card.bind}
	for _, addr := range []string{"127.0.0.1:12345", "[::1]:12345"} {
		c, err := d.DialContext(t.Context(), "udp", addr)
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
	}
}

func TestMacFakeTCP(t *testing.T) {
	s, err := parse([]byte("tsubasa://p@example.com:1?transport=faketcp#A\ntsubasa://p@example.com:2?transport=udp#B"))
	if err != nil {
		t.Fatal(err)
	}
	if got := names(testable(pick(s.nodes, ""))); got != "B" || !strings.Contains(s.nodes[0].Skip, "macOS") {
		t.Errorf("筛选结果 %s，跳过原因 %q", got, s.nodes[0].Skip)
	}
}

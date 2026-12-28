//go:build darwin || linux

package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestRunScript 用假的 curl 跑 run.sh：正常下载、不重复下载、连不上时用以前的。
func TestRunScript(t *testing.T) {
	home, web, bin := t.TempDir(), t.TempDir(), t.TempDir()
	write := func(file, text string) {
		if err := os.WriteFile(file, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// 从 web 文件夹取最后一个参数里的文件名，没有这个文件就当作连不上
	write(filepath.Join(bin, "curl"), `#!/bin/sh
out=/dev/stdout
while [ $# -gt 1 ]; do [ "$1" = -o ] && out=$2; shift; done
cat "$WEB/${1##*/}" > "$out" 2>/dev/null
`)
	name := "proxylap-" + runtime.GOOS + "-" + runtime.GOARCH
	publish := func(version string) {
		body := "#!/bin/sh\necho " + version + " \"$@\"\n"
		write(filepath.Join(web, name), body)
		write(filepath.Join(web, "checksums.txt"), fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(body)), name))
	}
	run := func() string {
		cmd := exec.Command("sh", "run.sh", "-rounds", "3")
		cmd.Env = []string{"HOME=" + home, "WEB=" + web, "PATH=" + bin + ":/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "失败 " + string(out)
		}
		return string(out)
	}
	expect := func(step string, want ...string) {
		t.Helper()
		got := run()
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("%s：输出是 %q，应该有 %q", step, got, w)
			}
		}
	}
	remove := func(file string) { os.Remove(filepath.Join(web, file)) }

	expect("没下载过，又连不上", "失败", "连不上 GitHub")
	publish("v1")
	expect("第一次", "正在下载", "v1 -rounds 3")
	if got := run(); strings.Contains(got, "正在下载") || !strings.Contains(got, "v1 -rounds 3") {
		t.Errorf("已经有了还重新下载：%q", got)
	}
	publish("v2")
	remove(name)
	expect("新版本下载不了", "下载失败", "v1 -rounds 3")
	remove("checksums.txt")
	expect("连不上 GitHub", "连不上 GitHub", "v1 -rounds 3")
	publish("v2")
	write(filepath.Join(web, name), "echo 坏的")
	expect("校验值不对", "失败", "校验值对不上")
	publish("v2")
	expect("有新版本", "正在下载", "v2 -rounds 3")
	linux, _ := filepath.Glob(filepath.Join(home, ".cache", "proxylap", "*"))
	mac, _ := filepath.Glob(filepath.Join(home, "Library", "Caches", "proxylap", "*"))
	if len(linux)+len(mac) != 1 {
		t.Errorf("旧版本没有删掉：%v %v", linux, mac)
	}
}

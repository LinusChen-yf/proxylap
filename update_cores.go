//go:build ignore

// 更新内核的版本和校验值，写进 cores_table.go：
//
//	go run update_cores.go                    都用最新版
//	go run update_cores.go -mihomo 1.19.36    指定版本
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/format"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

type release struct {
	Tag    string `json:"tag_name"`
	Assets []struct {
		Name   string
		URL    string `json:"browser_download_url"`
		Size   int
		Digest string // sha256:…
	}
}

var client = &http.Client{Timeout: time.Minute}

func fetch(repo, version string) release {
	at := "latest"
	if version != "" {
		at = "tags/v" + version
	}
	resp, err := client.Get("https://api.github.com/repos/" + repo + "/releases/" + at)
	if err != nil {
		log.Fatal(err)
	}
	defer resp.Body.Close()
	var r release
	if resp.StatusCode != 200 {
		log.Fatalf("%s %s：服务器返回 %d", repo, at, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		log.Fatal(err)
	}
	return r
}

func main() {
	log.SetFlags(0)
	mihomo := flag.String("mihomo", "", "mihomo 的`版本`，不写就用最新的")
	yamabiko := flag.String("yamabiko", "", "yamabiko 的`版本`，不写就用最新的")
	flag.Parse()

	var out bytes.Buffer
	table := func(name string, r release, file func(system, arch, version string) string) {
		version := strings.TrimPrefix(r.Tag, "v")
		fmt.Fprintf(&out, "\nvar %sCore = map[string]core{\n", name)
		for _, system := range []string{"darwin", "linux", "windows"} {
		arches:
			for _, arch := range []string{"amd64", "arm64"} {
				want := file(system, arch, version)
				for _, a := range r.Assets {
					if sum, ok := strings.CutPrefix(a.Digest, "sha256:"); ok && a.Name == want {
						fmt.Fprintf(&out, "%q: {%q, %sVersion, %q, %q, %d},\n", system+"/"+arch, name, name, a.URL, sum, (a.Size+500_000)/1_000_000)
						continue arches
					}
				}
				log.Fatalf("%s %s 里没有 %s，或者没有校验值", name, r.Tag, want)
			}
		}
		fmt.Fprint(&out, "}[runtime.GOOS+\"/\"+runtime.GOARCH]\n")
		fmt.Printf("%s %s\n", name, version)
	}
	suffix := func(system, other string) string {
		if system == "windows" {
			return ".zip"
		}
		return other
	}
	m, y := fetch("MetaCubeX/mihomo", *mihomo), fetch("AFK-in-RL/yamabiko", *yamabiko)
	fmt.Fprintf(&out, "// 由 update_cores.go 生成，不要手改。\n\npackage main\n\nimport \"runtime\"\n\nconst mihomoVersion, yamabikoVersion = %q, %q\n", strings.TrimPrefix(m.Tag, "v"), strings.TrimPrefix(y.Tag, "v"))
	table("mihomo", m, func(system, arch, version string) string {
		if arch == "amd64" {
			arch = "amd64-compatible" // 旧的处理器也能用
		}
		return fmt.Sprintf("mihomo-%s-%s-v%s%s", system, arch, version, suffix(system, ".gz"))
	})
	fmt.Fprint(&out, "\n// Windows 没有 arm64 版，Windows 11 的 ARM 电脑可以直接运行 amd64 版")
	table("yamabiko", y, func(system, arch, version string) string {
		if system == "windows" {
			arch = "amd64"
		}
		return fmt.Sprintf("yamabiko-%s-%s-%s%s", version, system, arch, suffix(system, ".tar.gz"))
	})
	code, err := format.Source(out.Bytes())
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile("cores_table.go", code, 0o644); err != nil {
		log.Fatal(err)
	}
}

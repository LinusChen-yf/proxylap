package main

import (
	"archive/zip"
	"bytes"
	"fmt"
	"path"
	"runtime"
	"strings"
)

const exeSuffix, cacheSuffix = ".exe", ""

var mihomoCore = map[string]core{
	"amd64": {"mihomo", mihomoVersion, "https://github.com/MetaCubeX/mihomo/releases/download/v1.19.36/mihomo-windows-amd64-compatible-v1.19.36.zip", "db4f54de11ebc2e8dcfeb1fe5bee722a4cdcafe66c5f79fc652a55ad98911609", 25},
	"arm64": {"mihomo", mihomoVersion, "https://github.com/MetaCubeX/mihomo/releases/download/v1.19.36/mihomo-windows-arm64-v1.19.36.zip", "814bfafc43d5d5ddc51b7cf9d8c97f8a083a84b8ba9aab1a002d6ca4a69a96ed", 22},
}[runtime.GOARCH]

// 没有 arm64 版，Windows 11 的 ARM 电脑可以直接运行 amd64 版
var yamabikoCore = core{"yamabiko", yamabikoVersion, "https://github.com/AFK-in-RL/yamabiko/releases/download/v312.25/yamabiko-312.25-windows-amd64.zip", "1fcfcacb85bca2f5f449500c74894dd4e62c584f961ae97f81743472df55db0a", 19}

func (c core) unpack(body []byte) error {
	z, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return err
	}
	for _, f := range z.File {
		if base := path.Base(f.Name); strings.HasPrefix(base, c.name) && strings.HasSuffix(base, ".exe") && !strings.Contains(base, "gui") {
			r, err := f.Open()
			if err != nil {
				return err
			}
			defer r.Close()
			return c.install(r)
		}
	}
	return fmt.Errorf("%s 的压缩包里没有找到程序", c.name)
}

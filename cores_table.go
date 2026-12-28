// 由 update_cores.go 生成，不要手改。

package main

import "runtime"

const mihomoVersion, yamabikoVersion = "1.19.36", "312.25"

var mihomoCore = map[string]core{
	"darwin/amd64":  {"mihomo", mihomoVersion, "https://github.com/MetaCubeX/mihomo/releases/download/v1.19.36/mihomo-darwin-amd64-compatible-v1.19.36.gz", "36cd7990fe964a73fc17d0cfa7faf95e29e2d4cdfbd7c810bdb395f3e34c3f63", 25},
	"darwin/arm64":  {"mihomo", mihomoVersion, "https://github.com/MetaCubeX/mihomo/releases/download/v1.19.36/mihomo-darwin-arm64-v1.19.36.gz", "49ef7ee8877093f645c1c3b233af7846411591fca2c02c95e9626ae558536acb", 23},
	"linux/amd64":   {"mihomo", mihomoVersion, "https://github.com/MetaCubeX/mihomo/releases/download/v1.19.36/mihomo-linux-amd64-compatible-v1.19.36.gz", "fd5dffb1d8b3a9428fc63b42dc31c7620165cb46a76e0fe313eb1d41ef4d0f69", 25},
	"linux/arm64":   {"mihomo", mihomoVersion, "https://github.com/MetaCubeX/mihomo/releases/download/v1.19.36/mihomo-linux-arm64-v1.19.36.gz", "8ded8c0519e8c10cecdc0e41f1317e798c47947f7337c91a562600ab3ce60925", 23},
	"windows/amd64": {"mihomo", mihomoVersion, "https://github.com/MetaCubeX/mihomo/releases/download/v1.19.36/mihomo-windows-amd64-compatible-v1.19.36.zip", "db4f54de11ebc2e8dcfeb1fe5bee722a4cdcafe66c5f79fc652a55ad98911609", 25},
	"windows/arm64": {"mihomo", mihomoVersion, "https://github.com/MetaCubeX/mihomo/releases/download/v1.19.36/mihomo-windows-arm64-v1.19.36.zip", "814bfafc43d5d5ddc51b7cf9d8c97f8a083a84b8ba9aab1a002d6ca4a69a96ed", 22},
}[runtime.GOOS+"/"+runtime.GOARCH]

// Windows 没有 arm64 版，Windows 11 的 ARM 电脑可以直接运行 amd64 版
var yamabikoCore = map[string]core{
	"darwin/amd64":  {"yamabiko", yamabikoVersion, "https://github.com/AFK-in-RL/yamabiko/releases/download/v312.25/yamabiko-312.25-darwin-amd64.tar.gz", "ec20f61e0c75585badd4378c29c07e39837d1c41aa5fafeb8bb6a4dc3c961bf8", 6},
	"darwin/arm64":  {"yamabiko", yamabikoVersion, "https://github.com/AFK-in-RL/yamabiko/releases/download/v312.25/yamabiko-312.25-darwin-arm64.tar.gz", "3a3e78b1fc4db45eb1aac673bbf8070d9623dd5053878cc69a7c086d10ff66c6", 6},
	"linux/amd64":   {"yamabiko", yamabikoVersion, "https://github.com/AFK-in-RL/yamabiko/releases/download/v312.25/yamabiko-312.25-linux-amd64.tar.gz", "0a64c63fb0a39f3111e9b1ee84e5338de01bac38f0a60cdf50968acb76a1a875", 6},
	"linux/arm64":   {"yamabiko", yamabikoVersion, "https://github.com/AFK-in-RL/yamabiko/releases/download/v312.25/yamabiko-312.25-linux-arm64.tar.gz", "6e996da028a6dc513ecb57e3a0df61e8ddeddce0f38eb9d46e0c08c161a317e3", 6},
	"windows/amd64": {"yamabiko", yamabikoVersion, "https://github.com/AFK-in-RL/yamabiko/releases/download/v312.25/yamabiko-312.25-windows-amd64.zip", "1fcfcacb85bca2f5f449500c74894dd4e62c584f961ae97f81743472df55db0a", 19},
	"windows/arm64": {"yamabiko", yamabikoVersion, "https://github.com/AFK-in-RL/yamabiko/releases/download/v312.25/yamabiko-312.25-windows-amd64.zip", "1fcfcacb85bca2f5f449500c74894dd4e62c584f961ae97f81743472df55db0a", 19},
}[runtime.GOOS+"/"+runtime.GOARCH]

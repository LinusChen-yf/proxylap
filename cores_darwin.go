package main

import "runtime"

var mihomoCore = map[string]core{
	"amd64": {"mihomo", mihomoVersion, "https://github.com/MetaCubeX/mihomo/releases/download/v1.19.36/mihomo-darwin-amd64-compatible-v1.19.36.gz", "36cd7990fe964a73fc17d0cfa7faf95e29e2d4cdfbd7c810bdb395f3e34c3f63", 25},
	"arm64": {"mihomo", mihomoVersion, "https://github.com/MetaCubeX/mihomo/releases/download/v1.19.36/mihomo-darwin-arm64-v1.19.36.gz", "49ef7ee8877093f645c1c3b233af7846411591fca2c02c95e9626ae558536acb", 23},
}[runtime.GOARCH]

var yamabikoCore = map[string]core{
	"amd64": {"yamabiko", yamabikoVersion, "https://github.com/AFK-in-RL/yamabiko/releases/download/v312.25/yamabiko-312.25-darwin-amd64.tar.gz", "ec20f61e0c75585badd4378c29c07e39837d1c41aa5fafeb8bb6a4dc3c961bf8", 6},
	"arm64": {"yamabiko", yamabikoVersion, "https://github.com/AFK-in-RL/yamabiko/releases/download/v312.25/yamabiko-312.25-darwin-arm64.tar.gz", "3a3e78b1fc4db45eb1aac673bbf8070d9623dd5053878cc69a7c086d10ff66c6", 6},
}[runtime.GOARCH]

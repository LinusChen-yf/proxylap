package main

import "runtime"

var mihomoCore = map[string]core{
	"amd64": {"mihomo", mihomoVersion, "https://github.com/MetaCubeX/mihomo/releases/download/v1.19.36/mihomo-linux-amd64-compatible-v1.19.36.gz", "fd5dffb1d8b3a9428fc63b42dc31c7620165cb46a76e0fe313eb1d41ef4d0f69", 25},
	"arm64": {"mihomo", mihomoVersion, "https://github.com/MetaCubeX/mihomo/releases/download/v1.19.36/mihomo-linux-arm64-v1.19.36.gz", "8ded8c0519e8c10cecdc0e41f1317e798c47947f7337c91a562600ab3ce60925", 23},
}[runtime.GOARCH]

var yamabikoCore = map[string]core{
	"amd64": {"yamabiko", yamabikoVersion, "https://github.com/AFK-in-RL/yamabiko/releases/download/v312.25/yamabiko-312.25-linux-amd64.tar.gz", "0a64c63fb0a39f3111e9b1ee84e5338de01bac38f0a60cdf50968acb76a1a875", 6},
	"arm64": {"yamabiko", yamabikoVersion, "https://github.com/AFK-in-RL/yamabiko/releases/download/v312.25/yamabiko-312.25-linux-arm64.tar.gz", "6e996da028a6dc513ecb57e3a0df61e8ddeddce0f38eb9d46e0c08c161a317e3", 6},
}[runtime.GOARCH]

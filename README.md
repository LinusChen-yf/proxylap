# proxylap

用真实的浏览器，经订阅里的每个节点打开网页，给节点打分。测的是平时上网的感受：多久能看到网页，而不是延迟和下载速度。支持 Windows、macOS 和 Linux（x86-64、ARM64）。

```
      节点      综合评分
   1  节点 A    ██████████████████████████████████▍       86
   2  节点 B    ███████████████████████████▏              68
   3  节点 C    █████████████████▋                        44

  Google
  节点      评分                       首次打开   再次打开   最慢一次   失败
  节点 A    █████████████████▌    88   ● 0.45     ● 0.30     ● 0.92     ● 0
```

## 使用

复制一行命令到终端，自动下载最新版并运行，无需安装。

**macOS 和 Linux**

```sh
curl -fsSL https://github.com/LinusChen-yf/proxylap/releases/latest/download/run.sh | sh
```

**Windows**（PowerShell）

```powershell
irm https://github.com/LinusChen-yf/proxylap/releases/latest/download/run.ps1 | iex
```

按提示粘贴订阅链接，选好节点，按回车开始。节点超过 10 个时，第 1 轮后只留前 20 名，第 2 轮后只留前 10 名，省时间和流量。只碰巧失败过一次的节点不会因此被淘汰。没测满的节点排在后面，分数只作参考。默认测 Google、GitHub 和 YouTube。YouTube 测的是首页打开速度，不播放视频。测完用 ← → 切换「总览」和每个网站的数据，按 `q` 退出，结果会留在终端里。再次运行同一行命令时，有新版本才会重新下载。连不上 GitHub 时，直接用以前下载过的版本。

- 支持 Chrome、Chromium、Edge、Brave 和 Vivaldi。优先用支持的默认浏览器，全程在后台运行，没有窗口，也不碰正在用的浏览器。macOS 也会从 `/Applications` 和 `~/Applications` 查找。只有 Safari 时可以用 `-no-browser`。
- Linux 上请用普通用户运行。通过 SSH 也能做浏览器测试，无需图形桌面。浏览器不在 `PATH` 里时，用环境变量 `PROXYLAP_BROWSER=/path/to/chrome` 指定可执行文件。
- 不切换正在用的代理软件的节点，不改系统设置。下载订阅和内核时会读取代理环境变量。Linux 支持 `HTTP_PROXY`、`HTTPS_PROXY`、`ALL_PROXY` 和 `NO_PROXY`。macOS 也支持系统设置里的手动 HTTP、HTTPS 和 SOCKS 代理。
- 测试流量优先从物理网卡出去。如果提示找不到物理网卡，正在使用的 TUN 可能影响结果。
- 订阅链接和节点密码不写进硬盘。例外是 `vless://` 这类通用链接的订阅，要写成临时文件交给 mihomo 解析，测完删除。

## 支持的节点

| 节点 | 用什么测 |
|---|---|
| [mihomo](https://github.com/MetaCubeX/mihomo) 支持的协议（VLESS、VMess、Trojan、Shadowsocks、Hysteria 2、TUIC 等） | mihomo，自动下载 |
| tsubasa | [yamabiko](https://github.com/AFK-in-RL/yamabiko)，下载前会先问 |
| 只支持伪装 TCP 的 tsubasa | Linux 缺少原始套接字权限时跳过。macOS 自动跳过。Windows 检测到 WinDivert 驱动并且用管理员身份运行时才测，不会替你安装驱动 |

内核从 GitHub 下载，核对 SHA-256 后放在用户缓存目录。运行 `proxylap clean` 可以全部删除。

- Linux 默认使用 `~/.cache/proxylap`，设置了 `XDG_CACHE_HOME` 时使用 `$XDG_CACHE_HOME/proxylap`。
- macOS 使用 `~/Library/Caches/proxylap`。
- Windows 使用 `%LOCALAPPDATA%\proxylap`。

用一行命令运行时，proxylap 自己也放在这个文件夹里。Windows 上放在 `%TEMP%\proxylap-run`，不想要了直接删除。

## 选项

```
proxylap [选项] [订阅链接]

-rounds 10        测几轮，默认 5
-all              每个节点都测满，中途不淘汰
-node 香港        只测名字里带「香港」的节点
-url example.com  另外测这个网址，可以写多次
-no-browser       不用浏览器，只下载网页本身。分数不能和浏览器测的比
-json 结果.json   把结果另存成文件
-y                不提问，全部用默认选项
```

用一行命令运行时，选项这样写：

```sh
curl -fsSL https://github.com/LinusChen-yf/proxylap/releases/latest/download/run.sh | sh -s -- -rounds 10
```

```powershell
& ([scriptblock]::Create((irm https://github.com/LinusChen-yf/proxylap/releases/latest/download/run.ps1))) -rounds 10
```

## 其他安装方式

- 从 [Releases](https://github.com/LinusChen-yf/proxylap/releases/latest) 下载对应系统的程序。Windows 上可以双击运行。macOS 和 Linux 上要先 `chmod +x`。
- 装了 [Go](https://go.dev/dl/) 1.27.5 或更新的版本时，用 `go install github.com/LinusChen-yf/proxylap@latest` 安装，或者在项目目录用 `go build -o proxylap .` 编译。

## 开发

```sh
go test ./...                              # 不联网，不需要浏览器
PROXYLAP_REAL=1 go test -run Real -v .     # 用真的浏览器和 mihomo，缺少 mihomo 时会下载
go run update_cores.go                     # 把两个内核换成最新版，更新 cores_table.go
```

## 发布新版本

推送 `v1.2.3` 这样的标签后，GitHub Actions 会跑测试、编译全部平台并发布：

```sh
git tag v1.2.3
git push origin v1.2.3
```

# proxylap

在你自己的电脑上，经订阅里的每个节点反复请求网页，给节点打分，也可以测单线程速度。有些节点延迟差不多，打开网页却快慢差很多，往往是因为丢包，延迟测试看不出来，这里看得出来。支持 Windows、macOS 和 Linux（x86-64、ARM64）。

```
      节点      综合评分                         延迟       请求用时
   1  节点 A    ███████████████████▎         74  ● 718 ms   ● 809 ms
   2  节点 B    █████████████████▎           67  ● 829 ms   ● 996 ms
   3  节点 C    █████████████████▏           66  ● 886 ms   ● 981 ms

  Google
  节点      评分                       延迟       请求用时   最慢一次   失败
  节点 C    ██████████████▍        72  ● 761 ms   ● 807 ms   ● 942 ms   ● 0
  节点 B    █████████████▉         70  ● 717 ms   ● 904 ms   ● 927 ms   ● 0
  节点 A    ███████████▌           58  ● 1122 ms  ● 1291 ms  ● 1336 ms  ● 0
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

按提示粘贴订阅链接，选要不要测单线程速度，再选好节点，按回车开始。

- **延迟和请求用时**：同时请求几个网站，每个 10 次，每次都用新的连接，看多久有回应（延迟）、多久下载完网页本身（请求用时，不含图片和脚本）、最慢一次要多久、失败几次。默认测 Google、GitHub、X、Telegram 和 Instagram。
- **单线程测速**（可选）：每个节点用一个连接下载 10 秒，最多 500 MB，看平均速度和最长停顿。会消耗较大的流量。文件来自 Apple 的测速服务器。

没测速时，综合评分只看请求用时。测了速时，请求用时占七成，速度占三成，两种分数不能互相比。网速会波动，差得不多时可以再跑一遍确认。

节点超过 10 个时，第 1 轮后只留前 20 名，第 2 轮后只留前 10 名，省时间和流量。只碰巧失败过一次的节点不会因此被淘汰。没测满的节点排在后面，分数只作参考。

测完用 ← → 切换「总览」、每个网站和测速的数据，按 `q` 退出，结果会留在终端里。再次运行同一行命令时，有新版本才会重新下载。连不上 GitHub 时，直接用以前下载过的版本。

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

-rounds 20        测几轮，默认 10
-all              每个节点都测满，中途不淘汰
-node 香港        只测名字里带「香港」的节点，可以写多次
-url example.com  另外测这个网址，可以写多次
-speed            另外测单线程速度，不再询问
-json 结果.json   把结果另存成文件
-y                不提问，全部用默认选项
```

用一行命令运行时，选项这样写：

```sh
curl -fsSL https://github.com/LinusChen-yf/proxylap/releases/latest/download/run.sh | sh -s -- -rounds 20
```

```powershell
& ([scriptblock]::Create((irm https://github.com/LinusChen-yf/proxylap/releases/latest/download/run.ps1))) -rounds 20
```

## 其他安装方式

- 从 [Releases](https://github.com/LinusChen-yf/proxylap/releases/latest) 下载对应系统的程序。Windows 上可以双击运行。macOS 和 Linux 上要先 `chmod +x`。
- 装了 [Go](https://go.dev/dl/) 1.27.5 或更新的版本时，用 `go install github.com/LinusChen-yf/proxylap@latest` 安装，或者在项目目录用 `go build -o proxylap .` 编译。

## 开发

```sh
go test ./...                              # 不联网
PROXYLAP_REAL=1 go test -run Real -v .     # 用真的 mihomo，没有时会下载
go run update_cores.go                     # 把两个内核换成最新版，更新 cores_table.go
```

## 发布新版本

推送 `v1.2.3` 这样的标签后，GitHub Actions 会跑测试、编译全部平台并发布：

```sh
git tag v1.2.3
git push origin v1.2.3
```

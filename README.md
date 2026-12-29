# proxylap

测测订阅里的代理节点，看哪个打开网页最快。

它在你自己的电脑上运行，用每个节点去请求 Google、GitHub、X、Telegram 和 Instagram，按快慢打分排名。也可以测单线程下载速度。

```
      节点      综合评分                         延迟       请求用时
   1  节点 A    ███████████████████▎         74  ● 718 ms   ● 809 ms
   2  节点 B    █████████████████▎           67  ● 829 ms   ● 996 ms
   3  节点 C    █████████████████▏           66  ● 886 ms   ● 981 ms
```

## 使用

macOS 和 Linux：

```sh
curl -fsSL https://github.com/LinusChen-yf/proxylap/releases/latest/download/run.sh | sh
```

Windows（PowerShell）：

```powershell
irm https://github.com/LinusChen-yf/proxylap/releases/latest/download/run.ps1 | iex
```

粘贴订阅链接，选好节点，按回车开始。不会改动你正在用的代理软件。

也可以从 [Releases](https://github.com/LinusChen-yf/proxylap/releases/latest) 下载程序，直接运行。

## 选项

```
-node 香港        只测名字里带「香港」的节点，可以写多次
-url example.com  多测一个网站，可以写多次
-speed            测单线程速度，比较费流量
-rounds 20        每个网站请求几次，默认 10
-all              节点超过 10 个时也全部测完，不中途淘汰
-json 结果.json   把结果存成文件
-y                不提问，直接开始，订阅链接要写在命令里
```

macOS 和 Linux 写在命令最后，例如：

```sh
curl -fsSL https://github.com/LinusChen-yf/proxylap/releases/latest/download/run.sh | sh -s -- -node 香港 -speed
```

Windows 请先下载程序，再在后面加选项。

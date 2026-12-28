package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// startYamabiko 给一个 tsubasa 节点开一个客户端。它连上服务器之后才会打开端口。
func startYamabiko(ctx context.Context, home string, card nic, n *node) error {
	dir, err := os.MkdirTemp(home, "tsubasa")
	if err != nil {
		return err
	}
	ip, err := resolve(ctx, card, n.tsubasa.Hostname())
	if err != nil {
		return err
	}
	remote, _ := strconv.Atoi(n.tsubasa.Port())
	server := netip.AddrPortFrom(ip, uint16(remote))
	q, exe, transport := n.tsubasa.Query(), yamabikoCore.exe(), "udp"
	if n.usesFakeTCP() {
		// 伪装 TCP 不能经过转发，直接连服务器；驱动文件要放在程序旁边
		drivers, why := fakeTCP()
		if why != "" {
			return errors.New(why)
		}
		transport = "faketcp"
		if drivers != "" { // 只有 Windows 需要 WinDivert
			for from, to := range map[string]string{exe: "yamabiko.exe", filepath.Join(drivers, "WinDivert.dll"): "WinDivert.dll", filepath.Join(drivers, "WinDivert64.sys"): "WinDivert64.sys"} {
				b, err := os.ReadFile(from)
				if err == nil {
					err = os.WriteFile(filepath.Join(dir, to), b, 0o755)
				}
				if err != nil {
					return err
				}
			}
			exe = filepath.Join(dir, "yamabiko.exe")
		}
	} else {
		p, err := forward(ctx, card, server)
		if err != nil {
			return err
		}
		server = netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), uint16(p))
	}
	ports, err := freePorts(1)
	if err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "exits = [%q]\ntransport = %q\nsocks-listen = %q\ncontrol = \"unix:y.sock\"\n", "node="+server.String(), transport, local(ports[0]))
	// 每台设备在隧道里要有自己的地址。随机挑一个，避免和用户正在用的客户端撞上
	if pre, err := netip.ParsePrefix(q.Get("ip")); err == nil && pre.Addr().Is4() && pre.Bits() <= 24 {
		a := pre.Masked().Addr().As4()
		r := make([]byte, 1)
		rand.Read(r)
		a[3] = 2 + r[0]%250
		fmt.Fprintf(&b, "tun-addr = \"%s/%d\"\n", netip.AddrFrom4(a), pre.Bits())
	}
	if look := q.Get("look"); look != "" {
		fmt.Fprintf(&b, "look = %q\nlook-name = %q\n", look, q.Get("sni"))
	}
	obfs := q.Get("obfs")
	fmt.Fprintf(&b, "\n[fec]\nenabled = true\n\n[obfs]\nenabled = %v\n", obfs != "" && obfs != "none")
	if obfs != "" && obfs != "none" {
		fmt.Fprintf(&b, "prefix = %q\n", obfs)
	}
	file := filepath.Join(dir, "yamabiko.toml")
	if err := os.WriteFile(file, []byte(b.String()), 0o600); err != nil {
		return err
	}
	password := n.tsubasa.User.Username()
	if more, ok := n.tsubasa.User.Password(); ok {
		password += ":" + more
	}
	// 控制套接字相对于配置文件定位。用相对路径，避免超过 macOS 的 103 字节限制。
	cmd := exec.CommandContext(ctx, exe, "-config", filepath.Base(file))
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "TSUBASA_PASSWORD="+password) // 密码不写进文件
	n.addr = local(ports[0])
	if _, err := launch(ctx, cmd, ports, 20*time.Second); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("连不上服务器")
	}
	return nil
}

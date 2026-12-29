package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"time"
)

type nic struct {
	Name  string
	Index int
}

// doh 用 HTTPS 查一个域名。
func doh(ctx context.Context, t *http.Transport, server, host, kind string) (netip.Addr, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", "https://"+server+"?name="+host+"&type="+kind, nil)
	if err != nil {
		return netip.Addr{}, err
	}
	req.Header.Set("Accept", "application/dns-json")
	resp, err := (&http.Client{Transport: t}).Do(req)
	if err != nil {
		return netip.Addr{}, err
	}
	defer resp.Body.Close()
	var r struct{ Answer []struct{ Data string } }
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&r); err != nil {
		return netip.Addr{}, err
	}
	for _, a := range r.Answer {
		if ip, err := netip.ParseAddr(a.Data); err == nil && ip.Is4() == (kind == "A") {
			return ip, nil
		}
	}
	return netip.Addr{}, errors.New("查不到 " + host)
}

// forward 在本机开一个 UDP 端口，从物理网卡转给 to。
// yamabiko 自己不能选网卡，经过这里就不会进正在用的代理软件。
func forward(ctx context.Context, card nic, to netip.AddrPort) (int, error) {
	in, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return 0, err
	}
	context.AfterFunc(ctx, func() { in.Close() })
	go func() {
		flows := map[netip.AddrPort]net.Conn{}
		buf := make([]byte, 64<<10)
		for {
			size, from, err := in.ReadFromUDPAddrPort(buf)
			if errors.Is(err, net.ErrClosed) {
				return
			} else if err != nil {
				continue
			}
			out := flows[from]
			if out == nil {
				if out, err = (&net.Dialer{Control: card.bind}).DialContext(ctx, "udp", to.String()); err != nil {
					continue
				}
				out.(*net.UDPConn).SetReadBuffer(4 << 20)
				flows[from] = out
				context.AfterFunc(ctx, func() { out.Close() })
				go func() {
					b := make([]byte, 64<<10)
					for {
						size, err := out.Read(b)
						if errors.Is(err, net.ErrClosed) {
							return
						} else if err == nil {
							in.WriteToUDPAddrPort(b[:size], from)
						}
					}
				}()
			}
			out.Write(buf[:size])
		}
	}()
	return in.LocalAddr().(*net.UDPAddr).Port, nil
}

// resolve 从物理网卡查节点的域名，避开代理软件给的假 IP。
func resolve(ctx context.Context, card nic, host string) (netip.Addr, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	t := &http.Transport{DialContext: (&net.Dialer{Control: card.bind}).DialContext, DisableKeepAlives: true}
	for _, kind := range []string{"A", "AAAA"} {
		servers := []string{"223.5.5.5/resolve", "1.12.12.12/resolve", "1.1.1.1/dns-query", "8.8.8.8/resolve"}
		got := make(chan netip.Addr, len(servers))
		for _, s := range servers {
			go func() { ip, _ := doh(ctx, t, s, host, kind); got <- ip }()
		}
		for range servers {
			if ip := <-got; ip.IsValid() {
				return ip, nil
			}
		}
	}
	return netip.Addr{}, errors.New("查不到节点的域名")
}

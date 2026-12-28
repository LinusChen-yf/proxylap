package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/proxy"
)

type nic struct {
	Name  string
	Index int
}

// exit 是一个节点在本机的 SOCKS5 出口。
type exit struct {
	addr string
	dns  sync.Map    // 域名 → IP，经这个节点查到的
	udp  atomic.Bool // 收到过 UDP 的回答
}

func (e *exit) dial(ctx context.Context, _, addr string) (net.Conn, error) {
	d, err := proxy.SOCKS5("tcp", e.addr, nil, nil)
	if err != nil {
		return nil, err
	}
	return d.(proxy.ContextDialer).DialContext(ctx, "tcp", addr)
}

// lookup 经节点查域名。只有 HTTP/3（UDP）需要，TCP 直接把域名交给节点。
func (e *exit) lookup(ctx context.Context, host string) (netip.Addr, error) {
	if ip, ok := e.dns.Load(host); ok {
		return ip.(netip.Addr), nil
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	ip, err := doh(ctx, &http.Transport{DialContext: e.dial, DisableKeepAlives: true}, "8.8.8.8/resolve", host, "A")
	if err == nil {
		e.dns.Store(host, ip)
	}
	return ip, err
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

// associate 向 SOCKS5 要一条 UDP 通道。
func (e *exit) associate(ctx context.Context) (control net.Conn, udp *net.UDPConn, err error) {
	control, err = (&net.Dialer{}).DialContext(ctx, "tcp", e.addr)
	if err != nil {
		return nil, nil, err
	}
	fail := func(err error) (net.Conn, *net.UDPConn, error) { control.Close(); return nil, nil, err }
	control.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err = control.Write([]byte{5, 1, 0}); err != nil {
		return fail(err)
	}
	b := make([]byte, 256)
	if _, err = io.ReadFull(control, b[:2]); err != nil || b[1] != 0 {
		return fail(errors.Join(err, errors.New("SOCKS5 拒绝了连接")))
	}
	if _, err = control.Write([]byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return fail(err)
	}
	if _, err = io.ReadFull(control, b[:4]); err != nil || b[1] != 0 {
		return fail(errors.Join(err, errors.New("节点不支持 UDP")))
	}
	size := map[byte]int{1: 4, 4: 16}[b[3]]
	if size == 0 {
		return fail(errors.New("SOCKS5 的回答不对"))
	}
	if _, err = io.ReadFull(control, b[:size+2]); err != nil {
		return fail(err)
	}
	ip := net.IP(append([]byte(nil), b[:size]...))
	if ip.IsUnspecified() {
		ip = net.IPv4(127, 0, 0, 1)
	}
	if udp, err = net.DialUDP("udp", nil, &net.UDPAddr{IP: ip, Port: int(binary.BigEndian.Uint16(b[size:]))}); err != nil {
		return fail(err)
	}
	control.SetDeadline(time.Time{})
	return control, udp, nil
}

// hostList 是测试页面用到的全部域名。测试中发现新的会加进来，下一轮就能加载。
type hostList struct {
	mu   sync.Mutex
	list []string
	has  map[string]bool
}

func newHosts(l ...string) *hostList {
	h := &hostList{has: map[string]bool{}}
	h.add(l...)
	return h
}

func (h *hostList) add(l ...string) (added int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, x := range l {
		if x != "" && !h.has[x] {
			h.has[x] = true
			h.list = append(h.list, x)
			added++
		}
	}
	return added
}

func (h *hostList) all() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.list...)
}

// slot 是一个测试位：每个域名在本机有一个端口（TCP 和 UDP），浏览器连上来就转给正在测的节点。
// 浏览器以为自己在直接访问网站，所以会像平时一样用 HTTP/3。
type slot struct {
	mu    sync.Mutex
	node  *node
	ctx   context.Context
	stop  context.CancelFunc
	ports map[string]int
	open  atomic.Bool // 开始打开网页了。浏览器启动时会自己连几个网站，在这之前的连接都不放行
	bytes *atomic.Int64
}

// use 换一个节点，之前的连接全部断开。
func (s *slot) use(ctx context.Context, n *node) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stop != nil {
		s.stop()
	}
	s.open.Store(false)
	s.node = n
	s.ctx, s.stop = context.WithCancel(ctx)
}

func (s *slot) current() (*node, context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.node, s.ctx
}

func (s *slot) port(host string) (int, error) {
	if p := s.ports[host]; p != 0 {
		return p, nil
	}
	l, u, p, err := listenPair()
	if err != nil {
		return 0, err
	}
	go s.serveTCP(l, host)
	go s.serveUDP(u, host)
	s.ports[host] = p
	return p, nil
}

func (s *slot) serveTCP(l net.Listener, host string) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		n, ctx := s.current()
		if n == nil || !s.open.Load() {
			c.Close()
			continue
		}
		go func() {
			defer c.Close()
			d, err := n.dial(ctx, "tcp", net.JoinHostPort(host, "443"))
			if err != nil {
				return
			}
			defer d.Close()
			defer context.AfterFunc(ctx, func() { c.Close(); d.Close() })()
			done := make(chan struct{})
			go func() { s.copy(d, c); close(done) }()
			s.copy(c, d)
			<-done
		}()
	}
}

func (s *slot) copy(dst, src net.Conn) {
	n, _ := io.Copy(dst, src)
	s.bytes.Add(n)
	if t, ok := dst.(*net.TCPConn); ok {
		t.CloseWrite()
	} else {
		dst.Close()
	}
}

func (s *slot) serveUDP(u *net.UDPConn, host string) {
	var mu sync.Mutex
	flows := map[netip.AddrPort]chan []byte{}
	buf := make([]byte, 64<<10)
	for {
		size, from, err := u.ReadFromUDPAddrPort(buf)
		if errors.Is(err, net.ErrClosed) {
			return
		} else if err != nil {
			continue // 对方关掉端口时 Windows 会在这里报错
		}
		mu.Lock()
		q := flows[from]
		if q == nil {
			n, ctx := s.current()
			if n == nil || !s.open.Load() {
				mu.Unlock()
				continue
			}
			q = make(chan []byte, 512)
			flows[from] = q
			go func() {
				s.flow(ctx, n, host, q, func(b []byte) { u.WriteToUDPAddrPort(b, from) })
				mu.Lock()
				delete(flows, from)
				mu.Unlock()
			}()
		}
		mu.Unlock()
		select {
		case q <- append([]byte(nil), buf[:size]...):
		default:
		}
	}
}

func (s *slot) flow(ctx context.Context, n *node, host string, q chan []byte, reply func([]byte)) {
	wait := func() { // 走不通就当作这个节点没有 UDP，浏览器会自己换成 TCP
		for {
			select {
			case <-ctx.Done():
				return
			case <-q:
			}
		}
	}
	ip, err := n.lookup(ctx, host)
	if err != nil {
		wait()
		return
	}
	control, udp, err := n.associate(ctx)
	if err != nil {
		wait()
		return
	}
	defer control.Close()
	defer udp.Close()
	defer context.AfterFunc(ctx, func() { control.Close(); udp.Close() })()
	go func() {
		b := make([]byte, 64<<10)
		for {
			size, err := udp.Read(b)
			if errors.Is(err, net.ErrClosed) {
				return
			} else if err != nil || size < 10 {
				continue
			}
			head := map[byte]int{1: 10, 4: 22}[b[3]]
			if head != 0 && size > head {
				n.udp.Store(true)
				s.bytes.Add(int64(size - head))
				reply(b[head:size])
			}
		}
	}()
	head := append([]byte{0, 0, 0, 1}, ip.AsSlice()...)
	head = binary.BigEndian.AppendUint16(head, 443)
	for {
		select {
		case <-ctx.Done():
			return
		case p := <-q:
			s.bytes.Add(int64(len(p)))
			udp.Write(append(head[:len(head):len(head)], p...))
		}
	}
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

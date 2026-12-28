package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// core 是一个按需下载的内核。版本和校验值写死在 cores_table.go，用 go run update_cores.go 更新。
type core struct {
	name, version, url, sha256 string
	megabytes                  int
}

func cacheDir() string {
	d, err := os.UserCacheDir()
	if err != nil {
		d = os.TempDir()
	}
	return filepath.Join(d, "proxylap")
}

func (c core) exe() string {
	return filepath.Join(cacheDir(), c.name+"-"+c.version+cacheSuffix, c.name+exeSuffix)
}

func (c core) ready() bool {
	_, err := exec.LookPath(c.exe())
	return err == nil
}

// stall 是下载时最多等多久没有新数据。
var stall = 20 * time.Second

// get 下载内核，校验后放进缓存文件夹。断了会接着下，最多试三次。progress 收到 0 到 1。
func (c core) get(ctx context.Context, progress func(float64)) error {
	var body bytes.Buffer
	var err error
	for try := range 3 {
		if pause(ctx, time.Duration(try)*time.Second); ctx.Err() != nil {
			return ctx.Err()
		}
		if err = c.download(ctx, &body, progress); err == nil {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("下载 %s 失败：%w", c.name, err)
	}
	if sum := sha256.Sum256(body.Bytes()); hex.EncodeToString(sum[:]) != c.sha256 {
		return fmt.Errorf("%s 的校验值对不上，没有使用这个文件", c.name)
	}
	return c.unpack(body.Bytes())
}

// download 把内核接在 body 已有的内容后面。
func (c core) download(ctx context.Context, body *bytes.Buffer, progress func(float64)) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	req, err := http.NewRequestWithContext(ctx, "GET", c.url, nil)
	if err != nil {
		return err
	}
	if body.Len() > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", body.Len()))
	}
	resp, err := web.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == 206 && strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", body.Len())):
	case resp.StatusCode == 200:
		body.Reset() // 服务器不支持接着下
	default:
		body.Reset()
		return fmt.Errorf("服务器返回 %d", resp.StatusCode)
	}
	total := float64(body.Len()) + float64(resp.ContentLength)
	timer := time.AfterFunc(stall, func() { cancel(errors.New("太久没有收到数据")) })
	defer timer.Stop()
	chunk := make([]byte, 128<<10)
	for {
		n, err := resp.Body.Read(chunk)
		timer.Reset(stall)
		body.Write(chunk[:n])
		if resp.ContentLength > 0 {
			progress(float64(body.Len()) / total)
		}
		if err == io.EOF {
			return nil
		} else if err != nil {
			return cmp.Or(context.Cause(ctx), err)
		}
	}
}

// install 只在写完、能执行之后才让其他进程看到这个内核。
func (c core) install(r io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(c.exe()), 0o755); err != nil {
		return err
	}
	w, err := os.CreateTemp(filepath.Dir(c.exe()), ".part-*")
	if err != nil {
		return err
	}
	defer os.Remove(w.Name())
	if _, err = io.Copy(w, r); err == nil {
		err = w.Chmod(0o755)
	}
	if err = errors.Join(err, w.Close()); err != nil {
		return err
	}
	if err := os.Rename(w.Name(), c.exe()); err != nil {
		return err
	}
	// 新的能用了，删掉以前的版本
	old, _ := filepath.Glob(filepath.Join(cacheDir(), c.name+"-*"+cacheSuffix))
	for _, d := range old {
		if d != filepath.Dir(c.exe()) {
			os.RemoveAll(d)
		}
	}
	return nil
}

// output 收集内核的输出，出错时用。
type output struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.b.Len() < 1<<20 {
		o.b.Write(p)
	}
	return len(p), nil
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.String()
}

// running 是还没退出的内核。
var running sync.WaitGroup

// launch 启动一个内核，等它的本机端口全部打开。
func launch(ctx context.Context, cmd *exec.Cmd, ports []int, limit time.Duration) (*output, error) {
	out := &output{}
	cmd.Stdout, cmd.Stderr, cmd.SysProcAttr = out, out, childAttrs()
	if err := cmd.Start(); err != nil {
		return out, fmt.Errorf("启动不了 %s：%w", filepath.Base(cmd.Path), err)
	}
	gone := make(chan struct{})
	running.Go(func() { cmd.Wait(); close(gone) })
	deadline := time.After(limit)
	for _, p := range ports {
		for {
			c, err := net.DialTimeout("tcp", local(p), time.Second)
			if err == nil {
				c.Close()
				break
			}
			select {
			case <-gone:
				return out, errors.New("内核自己退出了")
			case <-deadline:
				cmd.Process.Kill()
				return out, errors.New("等了太久没有准备好")
			case <-ctx.Done():
				return out, ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	return out, nil
}

func local(port int) string { return "127.0.0.1:" + strconv.Itoa(port) }

// listenPair 在同一个端口号上打开 TCP 和 UDP。Windows 会给两者各自保留一些端口，只有一个能用时换一个号。
func listenPair() (net.Listener, *net.UDPConn, int, error) {
	var last error
	for range 1000 { // 保留的端口常常几百个连在一起
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, nil, 0, err
		}
		port := l.Addr().(*net.TCPAddr).Port
		u, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
		if err == nil {
			return l, u, port, nil
		}
		last = err
		defer l.Close() // 先占着，免得下次又分到它
	}
	return nil, nil, 0, fmt.Errorf("找不到空闲的本机端口：%w", last)
}

// freePorts 找 n 个 TCP 和 UDP 都空闲的本机端口。
func freePorts(n int) ([]int, error) {
	var ports []int
	for range n {
		l, u, port, err := listenPair()
		if err != nil {
			return nil, err
		}
		defer l.Close()
		defer u.Close()
		ports = append(ports, port)
	}
	return ports, nil
}

// object 是 JSON 或 YAML 里的一个对象。
type object = map[string]any

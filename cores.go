package main

import (
	"bytes"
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
	"sync"
	"time"
)

const mihomoVersion, yamabikoVersion = "1.19.36", "312.25"

// core 是一个按需下载的内核。版本和校验值写死在这里，换版本时一起改。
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

// get 下载内核，校验后放进缓存文件夹。progress 收到 0 到 1。
func (c core) get(ctx context.Context, progress func(float64)) error {
	req, err := http.NewRequestWithContext(ctx, "GET", c.url, nil)
	if err != nil {
		return err
	}
	resp, err := web.Do(req)
	if err != nil {
		return fmt.Errorf("下载 %s 失败：%w", c.name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("下载 %s 失败：服务器返回 %d", c.name, resp.StatusCode)
	}
	var body bytes.Buffer
	chunk := make([]byte, 128<<10)
	for {
		n, err := resp.Body.Read(chunk)
		body.Write(chunk[:n])
		if resp.ContentLength > 0 {
			progress(float64(body.Len()) / float64(resp.ContentLength))
		}
		if err == io.EOF {
			break
		} else if err != nil {
			return fmt.Errorf("下载 %s 中断：%w", c.name, err)
		}
	}
	if sum := sha256.Sum256(body.Bytes()); hex.EncodeToString(sum[:]) != c.sha256 {
		return fmt.Errorf("%s 的校验值对不上，没有使用这个文件", c.name)
	}
	return c.unpack(body.Bytes())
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
	return os.Rename(w.Name(), c.exe())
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

//go:build darwin || linux

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestUnixCoreDownload(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	for _, c := range []core{mihomoCore, yamabikoCore} {
		t.Run(c.name, func(t *testing.T) {
			var buf bytes.Buffer
			gz := gzip.NewWriter(&buf)
			body := []byte("test executable")
			if strings.HasSuffix(c.url, ".tar.gz") {
				tr := tar.NewWriter(gz)
				for _, file := range []string{"README.md", c.name} {
					if err := tr.WriteHeader(&tar.Header{Name: "folder/" + file, Size: int64(len(body)), Mode: 0o644}); err != nil {
						t.Fatal(err)
					}
					if file == "README.md" {
						tr.Write(make([]byte, len(body)))
					} else {
						tr.Write(body)
					}
				}
				if err := tr.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				gz.Write(body)
			}
			if err := gz.Close(); err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Write(buf.Bytes())
			}))
			defer srv.Close()
			c.url = srv.URL + "/" + filepath.Base(c.url)
			get := func() error { return c.get(t.Context(), func(float64) {}) }
			if err := get(); err == nil || c.ready() {
				t.Fatal("不应使用校验失败的内核")
			}
			c.sha256 = fmt.Sprintf("%x", sha256.Sum256(buf.Bytes()))
			old := filepath.Join(cacheDir(), c.name+"-0.1"+cacheSuffix)
			other := filepath.Join(cacheDir(), "proxylap-abc")
			if err := errors.Join(os.MkdirAll(old, 0o755), os.MkdirAll(other, 0o755)); err != nil {
				t.Fatal(err)
			}
			if err := get(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(old); err == nil {
				t.Error("旧版本没有删掉")
			}
			if _, err := os.Stat(other); err != nil {
				t.Error("删掉了别的文件")
			}
			if got, err := os.ReadFile(c.exe()); err != nil || !bytes.Equal(got, body) || !c.ready() {
				t.Fatalf("解压后内容或权限不对：%q %v", got, err)
			}
		})
	}
}

// TestDownloadResume 第一次下到一半不动了，第二次接着下。
func TestDownloadResume(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	defer func(d time.Duration) { stall = d }(stall)
	stall = 200 * time.Millisecond
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	gz.Write([]byte("test executable"))
	gz.Close()
	half := buf.Len() / 2
	var tries atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tries.Add(1) == 1 {
			w.Header().Set("Content-Length", fmt.Sprint(buf.Len()))
			w.Write(buf.Bytes()[:half])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		if got := r.Header.Get("Range"); got != fmt.Sprintf("bytes=%d-", half) {
			t.Errorf("第二次要的是 %q", got)
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(buf.Bytes()))
	}))
	defer srv.Close()
	c := core{name: "mihomo", version: "1", url: srv.URL + "/a.gz", sha256: fmt.Sprintf("%x", sha256.Sum256(buf.Bytes()))}
	last := 0.0
	if err := c.get(t.Context(), func(done float64) { last = done }); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(c.exe()); string(got) != "test executable" || tries.Load() != 2 || last != 1 {
		t.Errorf("下载到 %q，试了 %d 次，进度 %v", got, tries.Load(), last)
	}
}

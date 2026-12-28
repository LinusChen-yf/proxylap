//go:build darwin || linux

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
			if err := get(); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(c.exe()); err != nil || !bytes.Equal(got, body) || !c.ready() {
				t.Fatalf("解压后内容或权限不对：%q %v", got, err)
			}
		})
	}
}

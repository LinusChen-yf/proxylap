//go:build darwin || linux

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"path"
	"runtime"
	"strings"
)

// 不同架构的内核分别缓存。
const exeSuffix, cacheSuffix = "", "-" + runtime.GOARCH

// mihomo 是直接压缩的单个程序，yamabiko 的包里还有文档和示例配置。
func (c core) unpack(body []byte) error {
	r, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer r.Close()
	if !strings.HasSuffix(c.url, ".tar.gz") {
		return c.install(r)
	}
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return fmt.Errorf("%s 的压缩包里没有找到程序", c.name)
		}
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeReg && path.Base(h.Name) == c.name {
			return c.install(tr)
		}
	}
}

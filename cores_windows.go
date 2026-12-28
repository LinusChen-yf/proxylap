package main

import (
	"archive/zip"
	"bytes"
	"fmt"
	"path"
	"strings"
)

const exeSuffix, cacheSuffix = ".exe", ""

func (c core) unpack(body []byte) error {
	z, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return err
	}
	for _, f := range z.File {
		if base := path.Base(f.Name); strings.HasPrefix(base, c.name) && strings.HasSuffix(base, ".exe") && !strings.Contains(base, "gui") {
			r, err := f.Open()
			if err != nil {
				return err
			}
			defer r.Close()
			return c.install(r)
		}
	}
	return fmt.Errorf("%s 的压缩包里没有找到程序", c.name)
}

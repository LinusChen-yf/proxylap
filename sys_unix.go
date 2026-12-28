//go:build darwin || linux

package main

import "golang.org/x/sys/unix"

// 终端关闭时由主程序接收 SIGHUP，通过 context 停掉内核和浏览器。
func tieChildren() error { return nil }
func ownConsole() bool   { return false }

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := unix.Kill(pid, 0)
	return err == nil || err == unix.EPERM
}

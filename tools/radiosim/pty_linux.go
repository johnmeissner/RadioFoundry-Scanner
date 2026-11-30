//go:build linux

package main

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

func openPty() (*os.File, string, error) {
	f, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		return nil, "", err
	}
	var unlock int32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlock))); e != 0 {
		return nil, "", e
	}
	var n uint32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TIOCGPTN, uintptr(unsafe.Pointer(&n))); e != 0 {
		return nil, "", e
	}
	// raw mode on the slave side so frame bytes pass unchanged
	path := fmt.Sprintf("/dev/pts/%d", n)
	return f, path, nil
}

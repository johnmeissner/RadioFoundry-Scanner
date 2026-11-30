//go:build linux

package transport

import (
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"
	"unsafe"
)

// Serial is a tty (Linux support exists mainly for testing against a simulated radio on a pty).
type Serial struct {
	f    *os.File
	fd   int
	name string
}

// OpenSerial opens a tty raw, 115200 8N1.
func OpenSerial(name string) (*Serial, error) {
	fd, err := syscall.Open(name, syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	var t syscall.Termios
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.TCGETS, uintptr(unsafe.Pointer(&t))); e != 0 {
		syscall.Close(fd)
		return nil, e
	}
	t.Iflag = 0
	t.Oflag = 0
	t.Lflag = 0
	t.Cflag = syscall.CS8 | syscall.CREAD | syscall.CLOCAL | syscall.B115200
	t.Cc[syscall.VMIN] = 0
	t.Cc[syscall.VTIME] = 0
	t.Ispeed, t.Ospeed = syscall.B115200, syscall.B115200
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.TCSETS, uintptr(unsafe.Pointer(&t))); e != 0 {
		syscall.Close(fd)
		return nil, e
	}
	return &Serial{f: os.NewFile(uintptr(fd), name), fd: fd, name: name}, nil
}

func (s *Serial) Name() string { return s.name }

func (s *Serial) Read(b []byte) (int, error) {
	deadline := time.Now().Add(50 * time.Millisecond)
	for {
		n, err := syscall.Read(s.fd, b)
		if n > 0 {
			return n, nil
		}
		if err != nil && err != syscall.EAGAIN {
			return 0, err
		}
		if time.Now().After(deadline) {
			return 0, nil
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (s *Serial) Write(b []byte) (int, error) { return syscall.Write(s.fd, b) }

// Drain discards pending input.
func (s *Serial) Drain() {
	buf := make([]byte, 4096)
	for {
		n, _ := syscall.Read(s.fd, buf)
		if n <= 0 {
			return
		}
	}
}

func (s *Serial) Close() error { return s.f.Close() }

// ListSerialPorts lists USB serial ports (ttyACM*, ttyUSB*).
func ListSerialPorts() []string {
	var out []string
	for _, pat := range []string{"/dev/ttyACM*", "/dev/ttyUSB*"} {
		m, _ := filepath.Glob(pat)
		out = append(out, m...)
	}
	sort.Strings(out)
	return out
}

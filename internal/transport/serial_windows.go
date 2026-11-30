//go:build windows

package transport

import (
	"fmt"
	"sort"
	"strings"
	"syscall"
	"unsafe"
)

var (
	kernel32            = syscall.NewLazyDLL("kernel32.dll")
	procGetCommState    = kernel32.NewProc("GetCommState")
	procSetCommState    = kernel32.NewProc("SetCommState")
	procSetCommTimeouts = kernel32.NewProc("SetCommTimeouts")
	procPurgeComm       = kernel32.NewProc("PurgeComm")
	procEscapeCommFunc  = kernel32.NewProc("EscapeCommFunction")
	advapi32            = syscall.NewLazyDLL("advapi32.dll")
	procRegOpenKeyExW   = advapi32.NewProc("RegOpenKeyExW")
	procRegEnumValueW   = advapi32.NewProc("RegEnumValueW")
	procRegCloseKey     = advapi32.NewProc("RegCloseKey")
)

const (
	purgeRxClear = 0x0008
	purgeTxClear = 0x0004
	setDTR       = 5
	setRTS       = 3
)

// dcb is the Win32 DCB structure.
type dcb struct {
	DCBlength  uint32
	BaudRate   uint32
	Flags      uint32
	wReserved  uint16
	XonLim     uint16
	XoffLim    uint16
	ByteSize   byte
	Parity     byte
	StopBits   byte
	XonChar    byte
	XoffChar   byte
	ErrorChar  byte
	EofChar    byte
	EvtChar    byte
	wReserved1 uint16
}

type commTimeouts struct {
	ReadIntervalTimeout         uint32
	ReadTotalTimeoutMultiplier  uint32
	ReadTotalTimeoutConstant    uint32
	WriteTotalTimeoutMultiplier uint32
	WriteTotalTimeoutConstant   uint32
}

// Serial is a COM port.
type Serial struct {
	h    syscall.Handle
	name string
}

// OpenSerial opens a COM port (e.g. "COM5") at 115200 8N1, DTR and RTS on, no flow control.
// The radio's port is USB CDC-ACM, so the baud rate doesn't matter to it.
func OpenSerial(name string) (*Serial, error) {
	path := name
	if !strings.HasPrefix(path, `\\.\`) {
		path = `\\.\` + name
	}
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil,
		syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w (is another program, such as the codeplug editor, using it?)", name, err)
	}
	var d dcb
	d.DCBlength = uint32(unsafe.Sizeof(d))
	if r, _, e := procGetCommState.Call(uintptr(h), uintptr(unsafe.Pointer(&d))); r == 0 {
		syscall.CloseHandle(h)
		return nil, fmt.Errorf("GetCommState %s: %v", name, e)
	}
	d.BaudRate = 115200
	d.ByteSize = 8
	d.Parity = 0
	d.StopBits = 0
	// fBinary (bit 0) = 1, fDtrControl (bits 4-5) = DTR_CONTROL_ENABLE (1), fRtsControl (bits 12-13) = ENABLE (1)
	d.Flags = 0x0001 | (1 << 4) | (1 << 12)
	if r, _, e := procSetCommState.Call(uintptr(h), uintptr(unsafe.Pointer(&d))); r == 0 {
		syscall.CloseHandle(h)
		return nil, fmt.Errorf("SetCommState %s: %v", name, e)
	}
	// Return within 50 ms with whatever arrived.
	to := commTimeouts{ReadIntervalTimeout: 0xFFFFFFFF, ReadTotalTimeoutMultiplier: 0xFFFFFFFF,
		ReadTotalTimeoutConstant: 50, WriteTotalTimeoutConstant: 1000}
	if r, _, e := procSetCommTimeouts.Call(uintptr(h), uintptr(unsafe.Pointer(&to))); r == 0 {
		syscall.CloseHandle(h)
		return nil, fmt.Errorf("SetCommTimeouts %s: %v", name, e)
	}
	procEscapeCommFunc.Call(uintptr(h), setDTR)
	procEscapeCommFunc.Call(uintptr(h), setRTS)
	return &Serial{h: h, name: name}, nil
}

func (s *Serial) Name() string { return s.name }

func (s *Serial) Read(b []byte) (int, error) {
	var n uint32
	err := syscall.ReadFile(s.h, b, &n, nil)
	return int(n), err
}

func (s *Serial) Write(b []byte) (int, error) {
	var n uint32
	err := syscall.WriteFile(s.h, b, &n, nil)
	return int(n), err
}

// Drain discards pending input.
func (s *Serial) Drain() { procPurgeComm.Call(uintptr(s.h), purgeRxClear) }

func (s *Serial) Close() error { return syscall.CloseHandle(s.h) }

// ListSerialPorts lists COM ports from HKLM\HARDWARE\DEVICEMAP\SERIALCOMM.
func ListSerialPorts() []string {
	const hklm = 0x80000002
	const keyRead = 0x20019
	sub, _ := syscall.UTF16PtrFromString(`HARDWARE\DEVICEMAP\SERIALCOMM`)
	var key syscall.Handle
	if r, _, _ := procRegOpenKeyExW.Call(hklm, uintptr(unsafe.Pointer(sub)), 0, keyRead,
		uintptr(unsafe.Pointer(&key))); r != 0 {
		return nil
	}
	defer procRegCloseKey.Call(uintptr(key))
	var out []string
	for i := uint32(0); ; i++ {
		name := make([]uint16, 256)
		nameLen := uint32(len(name))
		data := make([]uint16, 256)
		dataLen := uint32(len(data) * 2)
		var typ uint32
		r, _, _ := procRegEnumValueW.Call(uintptr(key), uintptr(i), uintptr(unsafe.Pointer(&name[0])),
			uintptr(unsafe.Pointer(&nameLen)), 0, uintptr(unsafe.Pointer(&typ)),
			uintptr(unsafe.Pointer(&data[0])), uintptr(unsafe.Pointer(&dataLen)))
		if r != 0 {
			break
		}
		out = append(out, syscall.UTF16ToString(data))
	}
	sort.Slice(out, func(a, b int) bool { return comNum(out[a]) < comNum(out[b]) })
	return out
}

func comNum(s string) int {
	n := 0
	for _, c := range s {
		if c >= '0' && c <= '9' {
			n = n*10 + int(c-'0')
		}
	}
	return n
}

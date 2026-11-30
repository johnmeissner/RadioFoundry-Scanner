//go:build windows

package audio

import (
	"fmt"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	winmm                = syscall.NewLazyDLL("winmm.dll")
	procWaveInGetNumDevs = winmm.NewProc("waveInGetNumDevs")
	procWaveInGetDevCaps = winmm.NewProc("waveInGetDevCapsW")
	procWaveInOpen       = winmm.NewProc("waveInOpen")
	procWaveInPrepare    = winmm.NewProc("waveInPrepareHeader")
	procWaveInUnprepare  = winmm.NewProc("waveInUnprepareHeader")
	procWaveInAddBuffer  = winmm.NewProc("waveInAddBuffer")
	procWaveInStart      = winmm.NewProc("waveInStart")
	procWaveInReset      = winmm.NewProc("waveInReset")
	procWaveInClose      = winmm.NewProc("waveInClose")

	kernel32        = syscall.NewLazyDLL("kernel32.dll")
	procGlobalAlloc = kernel32.NewProc("GlobalAlloc")
	procGlobalFree  = kernel32.NewProc("GlobalFree")
)

const (
	waveMapper  = 0xFFFFFFFF
	whdrDone    = 0x00000001
	gmemFixed   = 0x0000
	gmemZeroIni = 0x0040
	nBuffers    = 8
	bufSamples  = 320 // 40 ms
)

type waveFormatEx struct {
	FormatTag      uint16
	Channels       uint16
	SamplesPerSec  uint32
	AvgBytesPerSec uint32
	BlockAlign     uint16
	BitsPerSample  uint16
	CbSize         uint16
}

type waveHdr struct {
	Data          uintptr
	BufferLength  uint32
	BytesRecorded uint32
	User          uintptr
	Flags         uint32
	Loops         uint32
	Next          uintptr
	Reserved      uintptr
}

type waveInCaps struct {
	Mid, Pid      uint16
	DriverVersion uint32
	Pname         [32]uint16
	Formats       uint32
	Channels      uint16
	Reserved1     uint16
}

// ListDevices lists capture devices (names are cut to 31 characters by the winmm API).
func ListDevices() []Device {
	out := []Device{{Index: -1, Name: "Default input device"}}
	n, _, _ := procWaveInGetNumDevs.Call()
	for i := uintptr(0); i < n; i++ {
		var c waveInCaps
		if r, _, _ := procWaveInGetDevCaps.Call(i, uintptr(unsafe.Pointer(&c)), unsafe.Sizeof(c)); r == 0 {
			out = append(out, Device{Index: int(i), Name: syscall.UTF16ToString(c.Pname[:])})
		}
	}
	return out
}

type winCapture struct {
	h      uintptr
	hdrs   [nBuffers]uintptr // GlobalAlloc'd waveHdr, outside the Go heap: the driver writes them later
	bufs   [nBuffers]uintptr
	blocks chan []int16
	stop   chan struct{}
	wg     sync.WaitGroup
	once   sync.Once
}

// osPtr turns the address of memory that Windows allocated (GlobalAlloc, outside the Go heap, never moved
// or collected) into a pointer.
func osPtr(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

func galloc(n uintptr) (uintptr, error) {
	p, _, e := procGlobalAlloc.Call(gmemFixed|gmemZeroIni, n)
	if p == 0 {
		return 0, fmt.Errorf("GlobalAlloc: %v", e)
	}
	return p, nil
}

// Open starts capturing from device index (-1 = default) at 8 kHz 16-bit mono.
func Open(index int) (Capture, error) {
	dev := uintptr(waveMapper)
	if index >= 0 {
		dev = uintptr(index)
	}
	wf := waveFormatEx{FormatTag: 1, Channels: 1, SamplesPerSec: SampleRate, AvgBytesPerSec: SampleRate * 2,
		BlockAlign: 2, BitsPerSample: 16}
	c := &winCapture{blocks: make(chan []int16, 64), stop: make(chan struct{})}
	if r, _, _ := procWaveInOpen.Call(uintptr(unsafe.Pointer(&c.h)), dev, uintptr(unsafe.Pointer(&wf)), 0, 0, 0); r != 0 {
		return nil, fmt.Errorf("waveInOpen: MMRESULT %d (device %d)", r, index)
	}
	for i := 0; i < nBuffers; i++ {
		var err error
		if c.bufs[i], err = galloc(bufSamples * 2); err != nil {
			c.free()
			return nil, err
		}
		if c.hdrs[i], err = galloc(unsafe.Sizeof(waveHdr{})); err != nil {
			c.free()
			return nil, err
		}
		h := (*waveHdr)(osPtr(c.hdrs[i]))
		h.Data = c.bufs[i]
		h.BufferLength = bufSamples * 2
		if r, _, _ := procWaveInPrepare.Call(c.h, c.hdrs[i], unsafe.Sizeof(waveHdr{})); r != 0 {
			c.free()
			return nil, fmt.Errorf("waveInPrepareHeader: MMRESULT %d", r)
		}
		procWaveInAddBuffer.Call(c.h, c.hdrs[i], unsafe.Sizeof(waveHdr{}))
	}
	if r, _, _ := procWaveInStart.Call(c.h); r != 0 {
		c.free()
		return nil, fmt.Errorf("waveInStart: MMRESULT %d", r)
	}
	c.wg.Add(1)
	go c.loop()
	return c, nil
}

func (c *winCapture) loop() {
	defer c.wg.Done()
	next := 0
	for {
		select {
		case <-c.stop:
			return
		default:
		}
		h := (*waveHdr)(osPtr(c.hdrs[next]))
		if h.Flags&whdrDone == 0 {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		n := int(h.BytesRecorded / 2)
		block := make([]int16, n)
		src := unsafe.Slice((*int16)(osPtr(h.Data)), n)
		copy(block, src)
		h.Flags &^= whdrDone
		h.BytesRecorded = 0
		procWaveInAddBuffer.Call(c.h, c.hdrs[next], unsafe.Sizeof(waveHdr{}))
		next = (next + 1) % nBuffers
		if n > 0 {
			select {
			case c.blocks <- block:
			default:
			}
		}
	}
}

func (c *winCapture) Blocks() <-chan []int16 { return c.blocks }

func (c *winCapture) free() {
	if c.h != 0 {
		procWaveInReset.Call(c.h)
		for i := 0; i < nBuffers; i++ {
			if c.hdrs[i] != 0 {
				procWaveInUnprepare.Call(c.h, c.hdrs[i], unsafe.Sizeof(waveHdr{}))
			}
		}
		procWaveInClose.Call(c.h)
		c.h = 0
	}
	for i := 0; i < nBuffers; i++ {
		if c.hdrs[i] != 0 {
			procGlobalFree.Call(c.hdrs[i])
			c.hdrs[i] = 0
		}
		if c.bufs[i] != 0 {
			procGlobalFree.Call(c.bufs[i])
			c.bufs[i] = 0
		}
	}
}

func (c *winCapture) Close() error {
	c.once.Do(func() {
		close(c.stop)
		c.wg.Wait()
		c.free()
	})
	return nil
}

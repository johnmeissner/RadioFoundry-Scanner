//go:build !windows

package audio

import (
	"errors"
	"sync"
	"time"
)

// ListDevices on non-Windows offers only a silent test source.
func ListDevices() []Device {
	return []Device{{Index: -1, Name: "Silence (sound card capture is Windows only)"}}
}

type silent struct {
	blocks chan []int16
	stop   chan struct{}
	once   sync.Once
}

// Open returns a source of silence, so serial mode can be exercised on other systems.
func Open(index int) (Capture, error) {
	if index >= 0 {
		return nil, errors.New("sound card capture is only implemented on Windows")
	}
	s := &silent{blocks: make(chan []int16, 64), stop: make(chan struct{})}
	go func() {
		t := time.NewTicker(40 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-t.C:
				select {
				case s.blocks <- make([]int16, 320):
				default:
				}
			}
		}
	}()
	return s, nil
}

func (s *silent) Blocks() <-chan []int16 { return s.blocks }
func (s *silent) Close() error           { s.once.Do(func() { close(s.stop) }); return nil }

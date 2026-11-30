// Package audio captures PCM from a sound card input (serial mode: the radio's speaker or accessory
// audio wired to the PC's line or mic input). Capture is 8 kHz 16-bit mono, the same as USRP audio.
package audio

// Device is one capture device.
type Device struct {
	Index int    `json:"index"` // -1 = the system default
	Name  string `json:"name"`
}

// SampleRate of every capture.
const SampleRate = 8000

// Capture is a running capture.
type Capture interface {
	// Blocks delivers 20-40 ms blocks of samples.
	Blocks() <-chan []int16
	Close() error
}

//go:build !windows && !linux

package transport

import "errors"

// Serial is not supported on this OS.
type Serial struct{}

func OpenSerial(name string) (*Serial, error) { return nil, errors.New("serial ports: unsupported OS") }
func (s *Serial) Name() string                { return "" }
func (s *Serial) Read(b []byte) (int, error)  { return 0, errors.New("unsupported") }
func (s *Serial) Write(b []byte) (int, error) { return 0, errors.New("unsupported") }
func (s *Serial) Close() error                { return nil }
func ListSerialPorts() []string               { return nil }

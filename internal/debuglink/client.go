package debuglink

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// Transport is a byte stream to the radio's host port: a serial port, or the UDP 3334 stream.
// Read must return within a short time (tens of ms) with n=0 when nothing arrived.
type Transport interface {
	io.ReadWriter
	Close() error
	Name() string
}

// StatusError is a reply whose status byte isn't OK.
type StatusError struct {
	Cmd    byte
	Status byte
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("debug link command 0x%02X: %s", e.Cmd, StatusText(e.Status))
}

// ErrTimeout is returned when the radio didn't answer.
var ErrTimeout = errors.New("debug link: no answer from the radio")

// Client sends requests one at a time and waits for the matching reply.
type Client struct {
	t       Transport
	mu      sync.Mutex
	seq     byte
	dec     Decoder
	Timeout time.Duration
}

// NewClient wraps a transport.
func NewClient(t Transport) *Client {
	return &Client{t: t, seq: 0x40, Timeout: 800 * time.Millisecond}
}

// Transport returns the underlying transport.
func (c *Client) Transport() Transport { return c.t }

// Close closes the transport.
func (c *Client) Close() error { return c.t.Close() }

// Request sends one command and returns the reply payload after the status byte.
func (c *Client) Request(cmd byte, payload []byte) ([]byte, error) {
	if len(payload) > MaxRequest {
		return nil, fmt.Errorf("debug link: request payload %d bytes > %d", len(payload), MaxRequest)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	seq := c.seq
	c.drain()
	if _, err := c.t.Write(Encode(cmd, seq, payload)); err != nil {
		return nil, err
	}
	buf := make([]byte, 2048)
	deadline := time.Now().Add(c.Timeout)
	for time.Now().Before(deadline) {
		n, err := c.t.Read(buf)
		if err != nil && !errors.Is(err, io.EOF) && !isTimeout(err) {
			return nil, err
		}
		if n == 0 {
			continue
		}
		for _, f := range c.dec.Feed(buf[:n]) {
			if f.Seq != seq || (f.Cmd != cmd|replyBitCmd && f.Cmd != CmdError) {
				continue
			}
			if len(f.Payload) == 0 {
				return nil, &StatusError{Cmd: cmd, Status: 0xFE}
			}
			if f.Payload[0] != 0 {
				return nil, &StatusError{Cmd: cmd, Status: f.Payload[0]}
			}
			return f.Payload[1:], nil
		}
	}
	return nil, ErrTimeout
}

// drain discards anything left over from an earlier exchange.
func (c *Client) drain() {
	c.dec.Reset()
	if d, ok := c.t.(interface{ Drain() }); ok {
		d.Drain()
	}
}

func isTimeout(err error) bool {
	var te interface{ Timeout() bool }
	return errors.As(err, &te) && te.Timeout()
}

// Version asks VERSION (3.1): board=, git=, features=, ...
func (c *Client) Version() (map[string]string, error) {
	r, err := c.Request(CmdVersion, nil)
	if err != nil {
		return nil, err
	}
	return ParseKV(string(r)), nil
}

// View reads one GET_VIEW section (3.7) as key=value pairs. ms is the firmware clock.
func (c *Client) View(section byte) (ms uint32, kv map[string]string, err error) {
	r, err := c.Request(CmdGetView, []byte{section})
	if err != nil {
		return 0, nil, err
	}
	if len(r) < 5 {
		return 0, nil, fmt.Errorf("debug link: short GET_VIEW reply (%d bytes)", len(r))
	}
	return binary.LittleEndian.Uint32(r), ParseKV(string(r[5:])), nil
}

// Radio sends a RADIO operation (3.8).
func (c *Client) Radio(op byte, args ...byte) error {
	_, err := c.Request(CmdRadio, append([]byte{op}, args...))
	return err
}

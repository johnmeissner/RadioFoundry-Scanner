// Package usrp receives the radio's audio as USRP voice frames over UDP (RadioFoundry usb-audio.md 4.2, 9.1).
//
// A RadioFoundry radio in its USB network personality, built with CONFIG_NET_USRP, sends a VOICE frame
// (160 samples of 8 kHz 16-bit PCM, 20 ms) every 20 ms to UDP port 32001 while its receiver is active
// (FM squelch open, or a DMR call playing: the decoded vocoder audio), keyup 1, and one keyup 0 frame
// when it closes. It sends to the address of the last valid frame it received (forgotten after 60 s),
// else to the host's address on the USB link.
//
// This package is receive-only. The only frames it sends are header-only PING frames with keyup 0, to
// make this host the radio's peer. It never sends keyup 1, so it can never key the radio's transmitter.
package usrp

import (
	"encoding/binary"
	"errors"
	"net"
	"sync"
	"time"
)

const (
	RadioPort  = 34001 // the radio listens here
	PeerPort   = 32001 // and sends here
	Samples    = 160   // 20 ms at 8 kHz
	SampleRate = 8000
	HeaderLen  = 32

	TypeVoice = 0
	TypePing  = 3
	TypeULaw  = 6
)

// Frame is one received datagram.
type Frame struct {
	Seq   uint32
	Keyup bool
	Type  uint32
	PCM   []int16 // nil when the frame carried no audio
	At    time.Time
}

// Parse decodes a datagram. Header words are big endian; samples little endian.
func Parse(b []byte) (Frame, bool) {
	if len(b) < HeaderLen || string(b[:4]) != "USRP" {
		return Frame{}, false
	}
	f := Frame{
		Seq:   binary.BigEndian.Uint32(b[4:]),
		Keyup: binary.BigEndian.Uint32(b[12:]) != 0,
		Type:  binary.BigEndian.Uint32(b[20:]),
	}
	body := b[HeaderLen:]
	switch {
	case f.Type == TypeVoice && len(body) == 2*Samples:
		f.PCM = make([]int16, Samples)
		for i := range f.PCM {
			f.PCM[i] = int16(binary.LittleEndian.Uint16(body[2*i:]))
		}
	case f.Type == TypeULaw && len(body) == Samples:
		f.PCM = make([]int16, Samples)
		for i := range f.PCM {
			f.PCM[i] = ULawDecode(body[i])
		}
	}
	return f, true
}

// Pack builds a datagram (used by the hello and by the test simulator).
func Pack(seq uint32, keyup bool, typ uint32, pcm []int16) []byte {
	out := make([]byte, HeaderLen, HeaderLen+2*len(pcm))
	copy(out, "USRP")
	binary.BigEndian.PutUint32(out[4:], seq)
	if keyup {
		binary.BigEndian.PutUint32(out[12:], 1)
	}
	binary.BigEndian.PutUint32(out[20:], typ)
	for _, s := range pcm {
		out = binary.LittleEndian.AppendUint16(out, uint16(s))
	}
	return out
}

// ULawDecode is G.711 mu-law to 16-bit linear.
func ULawDecode(code byte) int16 {
	c := ^code
	seg := (c >> 4) & 7
	mag := ((int(c&0x0F) << 3) + 132) << seg
	mag -= 132
	if c&0x80 != 0 {
		return int16(-mag)
	}
	return int16(mag)
}

// Receiver listens on PeerPort and keeps itself registered as the radio's peer.
type Receiver struct {
	conn   *net.UDPConn
	radio  *net.UDPAddr
	frames chan Frame
	stop   chan struct{}
	wg     sync.WaitGroup
	seq    uint32

	mu       sync.Mutex
	received uint64
	lost     uint64
	lastSeq  uint32
	haveSeq  bool
	lastAt   time.Time
}

// Listen binds UDP PeerPort on all addresses. radioIP may be empty (no hello sent then).
func Listen(radioIP string, port int) (*Receiver, error) {
	if port == 0 {
		port = PeerPort
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{Port: port})
	if err != nil {
		return nil, err
	}
	r := &Receiver{conn: conn, frames: make(chan Frame, 256), stop: make(chan struct{})}
	if radioIP != "" {
		r.radio = &net.UDPAddr{IP: net.ParseIP(radioIP), Port: RadioPort}
	}
	r.wg.Add(2)
	go r.readLoop()
	go r.helloLoop()
	return r, nil
}

// Frames delivers received frames.
func (r *Receiver) Frames() <-chan Frame { return r.frames }

// Stats returns frames received, sequence gaps and when the last frame arrived.
func (r *Receiver) Stats() (received, lost uint64, last time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.received, r.lost, r.lastAt
}

func (r *Receiver) readLoop() {
	defer r.wg.Done()
	buf := make([]byte, 2048)
	for {
		_ = r.conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		n, src, err := r.conn.ReadFromUDP(buf)
		select {
		case <-r.stop:
			return
		default:
		}
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		if r.radio != nil && !src.IP.Equal(r.radio.IP) {
			continue
		}
		f, ok := Parse(buf[:n])
		if !ok {
			continue
		}
		f.At = time.Now()
		r.mu.Lock()
		r.received++
		if r.haveSeq && f.Seq > r.lastSeq+1 && f.Seq-r.lastSeq < 1000 {
			r.lost += uint64(f.Seq - r.lastSeq - 1)
		}
		r.lastSeq, r.haveSeq, r.lastAt = f.Seq, true, f.At
		r.mu.Unlock()
		select {
		case r.frames <- f:
		default: // consumer stalled: drop rather than block the socket
		}
	}
}

// helloLoop sends a keyup-0 PING every 15 s so the radio keeps answering this host (peer idle is 60 s).
func (r *Receiver) helloLoop() {
	defer r.wg.Done()
	if r.radio == nil {
		return
	}
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		r.hello()
		select {
		case <-r.stop:
			return
		case <-t.C:
		}
	}
}

func (r *Receiver) hello() {
	r.seq++
	_, _ = r.conn.WriteToUDP(Pack(r.seq, false, TypePing, nil), r.radio)
}

// Close stops the receiver.
func (r *Receiver) Close() error {
	close(r.stop)
	err := r.conn.Close()
	r.wg.Wait()
	return err
}

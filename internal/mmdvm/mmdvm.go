// Package mmdvm runs a RadioFoundry radio as an MMDVM hotspot modem, receive only, and hands up the DMR
// bursts it hears (RadioFoundry docs/spec/mmdvm-protocol.md). The host link stays shared with the debug link,
// which the radio still answers between MMDVM frames, so the same port can look up names in the radio's ID
// database while the hotspot runs.
//
// This package never sends DMR data, CW ID or anything else the modem would transmit.
package mmdvm

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/debuglink"
)

// Commands.
const (
	CmdGetVersion = 0x00
	CmdGetStatus  = 0x01
	CmdSetConfig  = 0x02
	CmdSetMode    = 0x03
	CmdSetFreq    = 0x04
	CmdDMRData1   = 0x18
	CmdDMRLost1   = 0x19
	CmdDMRData2   = 0x1A
	CmdDMRLost2   = 0x1B
	// CmdBothSlots is RadioFoundry's extension (its docs/spec/mmdvm-protocol.md 6.6): E0 04 D7 01 sends slot 1 up
	// as DMR_DATA1 / DMR_LOST1, so both slots of a repeater are heard at once. Announced by " SLOTS1" in the
	// GET_VERSION description; it only chooses how received bursts are labeled.
	CmdBothSlots = 0xD7
	CmdACK       = 0x70
	CmdNAK       = 0x7F

	ModeIdle = 0x00
	ModeDMR  = 0x02

	frameStart = 0xE0
)

// Encode builds a short MMDVM frame.
func Encode(cmd byte, payload ...byte) []byte {
	return append([]byte{frameStart, byte(3 + len(payload)), cmd}, payload...)
}

// Burst is one DMR burst heard on air.
type Burst struct {
	Slot    int  // 1 or 2 as the modem labeled it (a simplex hotspot labels everything 2)
	Control byte // 0x41 header, 0x42 terminator, 0x20 voice A, 0x01-0x05 voice B-F, 0x40+type data
	Data    []byte
	RSSI    int // raw, -1 if absent
	Lost    bool
	At      time.Time
}

// IsVoice reports a voice burst (A-F).
func (b Burst) IsVoice() bool { return b.Control == 0x20 || (b.Control >= 1 && b.Control <= 5) }

// Config is what the hotspot is set to.
type Config struct {
	RxHz      uint32
	ColorCode byte
	// SingleSlot keeps the standard uplink even when the firmware offers both slots.
	SingleSlot bool
}

// Status is the latest GET_STATUS answer.
type Status struct {
	State   byte
	Flags   byte
	At      time.Time
	Version string
	// BothSlots: the radio sends each slot up on its own (the firmware's both-slots uplink is on).
	BothSlots bool
}

// AnnouncesBothSlots reports whether a GET_VERSION description offers the both-slots uplink.
func AnnouncesBothSlots(version string) bool {
	for _, w := range strings.Fields(version) {
		if strings.HasPrefix(w, "SLOTS") && len(w) > 5 {
			return true
		}
	}
	return false
}

// Session runs the hotspot over a transport.
type Session struct {
	t      debuglink.Transport
	cfg    Config
	bursts chan Burst
	stop   chan struct{}
	wg     sync.WaitGroup

	wmu sync.Mutex // writes
	dmu sync.Mutex // one debug link request at a time
	seq byte

	mu      sync.Mutex
	status  Status
	acks    chan [2]byte // cmd, 0 for ACK or the NAK reason+1
	version chan string
	dlReply chan debuglink.Frame
	err     error
	frames  uint64
}

// Start enters hotspot mode: GET_VERSION until answered, SET_FREQ, SET_CONFIG (simplex, DMR, the color code),
// SET_MODE DMR, then GET_STATUS every 250 ms. The radio leaves hotspot mode by itself 20 s after the host goes
// quiet, or when Close sends SET_MODE idle and stops polling.
func Start(t debuglink.Transport, cfg Config) (*Session, error) {
	s := &Session{t: t, cfg: cfg, bursts: make(chan Burst, 512), stop: make(chan struct{}),
		acks: make(chan [2]byte, 16), version: make(chan string, 1), dlReply: make(chan debuglink.Frame, 4)}
	s.wg.Add(1)
	go s.reader()

	var ver string
	for try := 0; try < 6 && ver == ""; try++ {
		s.write(Encode(CmdGetVersion))
		select {
		case ver = <-s.version:
		case <-time.After(1800 * time.Millisecond):
		}
	}
	if ver == "" {
		s.Close()
		return nil, errors.New("the radio didn't answer as an MMDVM modem (is it RadioFoundry with the hotspot built in, and the port right?)")
	}
	s.mu.Lock()
	s.status.Version = ver
	s.mu.Unlock()

	freq := make([]byte, 14)
	binary.LittleEndian.PutUint32(freq[1:], cfg.RxHz)
	binary.LittleEndian.PutUint32(freq[5:], cfg.RxHz) // TX = RX: a simplex hotspot that never transmits
	freq[9] = 0xFF                                    // RF level: the radio's own (unused, nothing is sent)
	binary.LittleEndian.PutUint32(freq[10:], cfg.RxHz)
	if err := s.command(CmdSetFreq, freq); err != nil {
		s.Close()
		return nil, fmt.Errorf("SET_FREQ %.4f MHz: %w", float64(cfg.RxHz)/1e6, err)
	}
	conf := make([]byte, 23)
	conf[0] = 0x80 // simplex
	conf[1] = 0x02 // DMR
	conf[2] = 10   // TX delay (unused)
	conf[3] = ModeDMR
	conf[6] = cfg.ColorCode
	if err := s.command(CmdSetConfig, conf); err != nil {
		s.Close()
		return nil, fmt.Errorf("SET_CONFIG (color code %d): %w", cfg.ColorCode, err)
	}
	if err := s.command(CmdSetMode, []byte{ModeDMR}); err != nil {
		s.Close()
		return nil, fmt.Errorf("SET_MODE DMR: %w", err)
	}
	// Both slots when the firmware offers it; without it the radio sends one call at a time, all labeled slot 2.
	if AnnouncesBothSlots(ver) && !cfg.SingleSlot {
		if err := s.command(CmdBothSlots, []byte{0x01}); err == nil {
			s.mu.Lock()
			s.status.BothSlots = true
			s.mu.Unlock()
		}
	}
	s.wg.Add(1)
	go s.poller()
	return s, nil
}

// Bursts delivers what the radio hears.
func (s *Session) Bursts() <-chan Burst { return s.bursts }

// Status returns the latest status and the description from GET_VERSION.
func (s *Session) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// Err is set when the radio stopped answering.
func (s *Session) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *Session) write(b []byte) { _ = s.writeErr(b) }

func (s *Session) writeErr(b []byte) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, err := s.t.Write(b)
	return err
}

// Request is a debug link request with the session's own sequence numbers.
func (s *Session) Request(cmd byte, payload []byte) ([]byte, error) {
	s.dmu.Lock()
	s.seq++
	seq := s.seq | 0x80
	s.dmu.Unlock()
	return s.DebugRequest(cmd, seq, payload)
}

// command sends one and waits for its ACK or NAK.
func (s *Session) command(cmd byte, payload []byte) error {
	for {
		select {
		case <-s.acks: // stale
			continue
		default:
		}
		break
	}
	s.write(Encode(cmd, payload...))
	deadline := time.After(1500 * time.Millisecond)
	for {
		select {
		case a := <-s.acks:
			if a[0] != cmd {
				continue
			}
			if a[1] == 0 {
				return nil
			}
			return fmt.Errorf("NAK, reason %d", a[1]-1)
		case <-deadline:
			return errors.New("no answer")
		}
	}
}

// DebugRequest sends a debug link request on the shared port and waits for its reply (payload after the status).
func (s *Session) DebugRequest(cmd, seq byte, payload []byte) ([]byte, error) {
	s.dmu.Lock()
	defer s.dmu.Unlock()
	select {
	case <-s.dlReply:
	default:
	}
	if err := s.writeErr(debuglink.Encode(cmd, seq, payload)); err != nil {
		return nil, err
	}
	deadline := time.After(600 * time.Millisecond)
	for {
		select {
		case f := <-s.dlReply:
			if f.Seq != seq {
				continue
			}
			if len(f.Payload) == 0 || f.Payload[0] != 0 {
				return nil, errors.New("debug link: refused")
			}
			return f.Payload[1:], nil
		case <-deadline:
			return nil, debuglink.ErrTimeout
		case <-s.stop:
			return nil, errors.New("closed")
		}
	}
}

func (s *Session) poller() {
	defer s.wg.Done()
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	polls := 0
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
			s.write(Encode(CmdGetStatus))
			s.mu.Lock()
			last, both := s.status.At, s.status.BothSlots
			s.mu.Unlock()
			// The radio turns it off when its session ends (a reboot, its 20 s timeout): asked again now and then.
			// It's idempotent, and its ACK is just dropped.
			if polls++; both && polls%40 == 0 {
				s.write(Encode(CmdBothSlots, 0x01))
			}
			if !last.IsZero() && time.Since(last) > 3*time.Second {
				s.mu.Lock()
				if s.err == nil {
					s.err = errors.New("the hotspot stopped answering GET_STATUS")
				}
				s.mu.Unlock()
			}
		}
	}
}

// reader splits the incoming stream: MMDVM frames start with E0, debug link frames with A5 5A.
func (s *Session) reader() {
	defer s.wg.Done()
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 2048)
	for {
		select {
		case <-s.stop:
			return
		default:
		}
		n, err := s.t.Read(tmp)
		if err != nil && n == 0 {
			select {
			case <-s.stop:
				return
			default:
			}
			time.Sleep(20 * time.Millisecond)
			continue
		}
		buf = append(buf, tmp[:n]...)
		for {
			consumed := s.parse(buf)
			if consumed == 0 {
				break
			}
			buf = buf[consumed:]
		}
		if len(buf) > 2048 {
			buf = buf[len(buf)-1024:]
		}
		buf = append(make([]byte, 0, 4096), buf...)
	}
}

// parse handles one frame at the start of b; returns the bytes consumed (0: need more).
func (s *Session) parse(b []byte) int {
	if len(b) == 0 {
		return 0
	}
	switch {
	case b[0] == frameStart:
		if len(b) < 3 {
			return 0
		}
		l := int(b[1])
		hdr := 3
		if l == 0 { // long frame
			if len(b) < 4 {
				return 0
			}
			l = int(b[2]) + 255
			hdr = 4
		}
		if l < hdr {
			return 1 // bad length: resync
		}
		if len(b) < l {
			return 0
		}
		s.handle(b[hdr-1], append([]byte{}, b[hdr:l]...))
		return l
	case b[0] == debuglink.SOF1:
		if len(b) < 2 {
			return 0
		}
		if b[1] != debuglink.SOF2 {
			return 1
		}
		if len(b) < 6 {
			return 0
		}
		pl := int(binary.LittleEndian.Uint16(b[4:]))
		if pl > debuglink.MaxReply+16 {
			return 1
		}
		total := 6 + pl + 2
		if len(b) < total {
			return 0
		}
		var d debuglink.Decoder
		for _, f := range d.Feed(b[:total]) {
			select {
			case s.dlReply <- f:
			default:
			}
		}
		return total
	default:
		return 1 // junk between frames
	}
}

func (s *Session) handle(cmd byte, p []byte) {
	now := time.Now()
	switch cmd {
	case CmdGetVersion:
		v := ""
		if len(p) > 1 {
			v = string(p[1:])
			for i, c := range v {
				if c == 0 {
					v = v[:i]
					break
				}
			}
		}
		select {
		case s.version <- v:
		default:
		}
	case CmdGetStatus:
		s.mu.Lock()
		if len(p) >= 3 {
			s.status.State, s.status.Flags = p[1], p[2]
		}
		s.status.At = now
		s.mu.Unlock()
	case CmdACK:
		if len(p) >= 1 {
			select {
			case s.acks <- [2]byte{p[0], 0}:
			default:
			}
		}
	case CmdNAK:
		if len(p) >= 2 {
			select {
			case s.acks <- [2]byte{p[0], p[1] + 1}:
			default:
			}
		}
	case CmdDMRData1, CmdDMRData2:
		if len(p) < 34 {
			return
		}
		b := Burst{Slot: 2, Control: p[0], Data: p[1:34], RSSI: -1, At: now}
		if cmd == CmdDMRData1 {
			b.Slot = 1
		}
		if len(p) >= 36 {
			b.RSSI = int(binary.BigEndian.Uint16(p[34:36]))
		}
		s.deliver(b)
	case CmdDMRLost1, CmdDMRLost2:
		slot := 2
		if cmd == CmdDMRLost1 {
			slot = 1
		}
		s.deliver(Burst{Slot: slot, Lost: true, At: now})
	}
}

func (s *Session) deliver(b Burst) {
	s.mu.Lock()
	s.frames++
	s.mu.Unlock()
	select {
	case s.bursts <- b:
	default:
	}
}

// Frames counts bursts received.
func (s *Session) Frames() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.frames
}

// Close sends SET_MODE idle and stops. The transport stays open (the caller owns it).
func (s *Session) Close() {
	select {
	case <-s.stop:
		return
	default:
	}
	s.write(Encode(CmdSetMode, ModeIdle))
	close(s.stop)
	s.wg.Wait()
}

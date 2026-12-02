// Package txguard sits between the program and the radio's host port and lets through only commands that can't
// make the radio transmit. Everything else is refused before it reaches the wire.
//
// Allowed (RadioFoundry docs/spec/mmdvm-protocol.md, docs/spec/debuglink.md):
//
//	MMDVM:      GET_VERSION 00, GET_STATUS 01, SET_CONFIG 02, SET_MODE 03 (idle or DMR), SET_FREQ 04.
//	            Never DMR_DATA 18/1A, SEND_CWID 0A, DMR_START/ABORT/SHORTLC, POCSAG or any other.
//	Debug link: PING 01, VERSION 02, GET_VIEW 09, IDDB 1F, and RADIO 0A with only these operations:
//	            35 test TX limit with the "block every transmission" flag set,
//	            24 setting 5 (TX inhibit) = 1, and = 0 only inside Release,
//	            25 USB personality switch.
//	            Never KEY 06 (a key press could be PTT), PTT 07, DMR_DATA 0E, APRS 11, SNMP, any other RADIO op.
package txguard

import (
	"encoding/binary"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/johnmeissner/radiofoundry-scanner/internal/debuglink"
)

// Refused counts writes the guard refused (all transports, since start).
var Refused atomic.Uint64

// Transport wraps a host port transport.
type Transport struct {
	debuglink.Transport
	mu      sync.Mutex
	release bool
	OnBlock func(reason string)
}

// Wrap guards t.
func Wrap(t debuglink.Transport) *Transport { return &Transport{Transport: t} }

// Write sends one frame if it is allowed.
func (g *Transport) Write(b []byte) (int, error) {
	g.mu.Lock()
	rel := g.release
	g.mu.Unlock()
	if err := Check(b, rel); err != nil {
		Refused.Add(1)
		if g.OnBlock != nil {
			g.OnBlock(err.Error())
		}
		return 0, err
	}
	return g.Transport.Write(b)
}

// Drain passes through when the transport has it.
func (g *Transport) Drain() {
	if d, ok := g.Transport.(interface{ Drain() }); ok {
		d.Drain()
	}
}

// Release runs f with clearing the saved TX inhibit allowed (an explicit user action).
func (g *Transport) Release(f func() error) error {
	g.mu.Lock()
	g.release = true
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.release = false
		g.mu.Unlock()
	}()
	return f()
}

// Check reports why a frame must not be sent (nil: allowed). A write must hold exactly one whole frame.
func Check(b []byte, allowRelease bool) error {
	if len(b) < 3 {
		return fmt.Errorf("txguard: refused a %d-byte write", len(b))
	}
	switch {
	case b[0] == 0xE0:
		if int(b[1]) != len(b) {
			return fmt.Errorf("txguard: refused an MMDVM write that isn't exactly one frame")
		}
		switch b[2] {
		case 0x00, 0x01, 0x02, 0x04:
			return nil
		case 0x03:
			if len(b) == 4 && (b[3] == 0x00 || b[3] == 0x02) {
				return nil
			}
			return fmt.Errorf("txguard: refused MMDVM SET_MODE %x", b[3:])
		case 0xD7:
			// RadioFoundry's both-slots uplink: only how received bursts are labeled (slot 1 or 2)
			if len(b) == 4 && (b[3] == 0x00 || b[3] == 0x01) {
				return nil
			}
			return fmt.Errorf("txguard: refused MMDVM both-slots %x", b[3:])
		}
		return fmt.Errorf("txguard: refused MMDVM command %02X", b[2])
	case b[0] == debuglink.SOF1 && b[1] == debuglink.SOF2:
		if len(b) < 8 {
			return fmt.Errorf("txguard: refused a short debug link write")
		}
		n := int(binary.LittleEndian.Uint16(b[4:]))
		if len(b) != 8+n {
			return fmt.Errorf("txguard: refused a debug link write that isn't exactly one frame")
		}
		p := b[6 : 6+n]
		switch b[2] {
		case debuglink.CmdPing, debuglink.CmdVersion, debuglink.CmdGetView, debuglink.CmdIDDB:
			return nil
		case debuglink.CmdRadio:
			if len(p) == 0 {
				return fmt.Errorf("txguard: refused an empty RADIO request")
			}
			switch p[0] {
			case debuglink.RadioOpTxLimit:
				if len(p) == 3 && p[1]&1 == 1 && p[2] == 0 {
					return nil
				}
				return fmt.Errorf("txguard: refused a TX limit other than block")
			case debuglink.RadioOpSetting:
				if len(p) == 4 && p[1] == debuglink.SettingTxInhibit {
					v := binary.LittleEndian.Uint16(p[2:])
					if v == 1 || (v == 0 && allowRelease) {
						return nil
					}
				}
				return fmt.Errorf("txguard: refused RADIO setting %x", p[1:])
			case debuglink.RadioOpUSBNetwork:
				return nil
			}
			return fmt.Errorf("txguard: refused RADIO operation %d", p[0])
		}
		return fmt.Errorf("txguard: refused debug link command %02X", b[2])
	}
	return fmt.Errorf("txguard: refused a write that is neither an MMDVM nor a debug link frame")
}

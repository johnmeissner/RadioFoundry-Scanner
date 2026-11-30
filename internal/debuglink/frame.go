// Package debuglink speaks the RadioFoundry USB debug link (RadioFoundry docs/spec/debuglink.md):
// a small framed request/reply protocol on the radio's host port (USB CDC-ACM serial), or on UDP
// port 3334 at the radio's address when the radio is in its USB network personality.
//
// Frame (both directions):
//
//	0  A5 5A
//	2  command (replies: command|0x80)
//	3  sequence (host's choice, echoed)
//	4  payload length u16 LE (requests <= 64, replies <= 1024)
//	6  payload
//	.. CRC-16/CCITT-FALSE u16 LE over command..payload
package debuglink

import (
	"encoding/binary"
	"strconv"
	"strings"
)

const (
	SOF1 = 0xA5
	SOF2 = 0x5A

	CmdPing     = 0x01
	CmdVersion  = 0x02
	CmdGetView  = 0x09
	CmdRadio    = 0x0A
	CmdIDDB     = 0x1F
	CmdError    = 0xFF
	MaxRequest  = 64
	MaxReply    = 1024
	UDPPort     = 3334
	headerLen   = 6
	trailerLen  = 2
	replyBitCmd = 0x80
)

// View sections used by this program (debuglink.md 3.7).
const (
	SectionCore    = 0
	SectionChannel = 1
	SectionDMR     = 2
	SectionDMRCall = 3
	SectionHotspot = 5
	SectionUSRP    = 18
)

// RADIO operations used by this program (debuglink.md 3.8).
const (
	RadioOpSetting    = 24 // id u8, value u16
	RadioOpUSBNetwork = 25 // on u8: 1 network, 0 serial
	RadioOpTxLimit    = 35 // flags u8 (bit 0: block every transmission), n u8, hz u32 x n

	SettingTxInhibit = 5 // RADIO op 24 setting: refuse every transmission (saved)
)

// Status codes in the first byte of every reply payload.
var statusText = map[byte]string{
	0: "ok", 1: "unknown command", 2: "bad argument", 3: "busy", 4: "unavailable",
	5: "bad CRC", 6: "request too long", 7: "refused",
}

// StatusText names a reply status byte.
func StatusText(s byte) string {
	if t, ok := statusText[s]; ok {
		return t
	}
	return "status " + strconv.Itoa(int(s))
}

// CRC16 is CRC-16/CCITT-FALSE (poly 0x1021, init 0xFFFF, no reflection, no xorout).
func CRC16(data []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, b := range data {
		crc ^= uint16(b) << 8
		for i := 0; i < 8; i++ {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

// Encode builds one frame.
func Encode(cmd, seq byte, payload []byte) []byte {
	out := make([]byte, headerLen+len(payload)+trailerLen)
	out[0], out[1], out[2], out[3] = SOF1, SOF2, cmd, seq
	binary.LittleEndian.PutUint16(out[4:], uint16(len(payload)))
	copy(out[6:], payload)
	binary.LittleEndian.PutUint16(out[6+len(payload):], CRC16(out[2:6+len(payload)]))
	return out
}

// Frame is one decoded frame.
type Frame struct {
	Cmd, Seq byte
	Payload  []byte
}

// Decoder pulls frames out of a byte stream that may also carry other protocols' bytes.
type Decoder struct {
	buf []byte
}

// Feed adds bytes and returns every complete, CRC-valid frame found.
func (d *Decoder) Feed(b []byte) []Frame {
	d.buf = append(d.buf, b...)
	var out []Frame
	i := 0
	for i+headerLen+trailerLen <= len(d.buf) {
		if d.buf[i] != SOF1 || d.buf[i+1] != SOF2 {
			i++
			continue
		}
		n := int(binary.LittleEndian.Uint16(d.buf[i+4:]))
		if n > MaxReply+16 { // not a plausible frame: resync
			i++
			continue
		}
		end := i + headerLen + n + trailerLen
		if end > len(d.buf) {
			break // wait for the rest
		}
		body := d.buf[i+2 : i+headerLen+n]
		if binary.LittleEndian.Uint16(d.buf[i+headerLen+n:]) == CRC16(body) {
			p := make([]byte, n)
			copy(p, d.buf[i+headerLen:i+headerLen+n])
			out = append(out, Frame{Cmd: d.buf[i+2], Seq: d.buf[i+3], Payload: p})
			i = end
		} else {
			i++
		}
	}
	d.buf = append(d.buf[:0], d.buf[i:]...)
	if len(d.buf) > 8192 { // never grow without bound on junk
		d.buf = d.buf[len(d.buf)-4096:]
	}
	return out
}

// Reset drops buffered bytes.
func (d *Decoder) Reset() { d.buf = d.buf[:0] }

// ParseKV parses key=value lines.
func ParseKV(text string) map[string]string {
	out := make(map[string]string)
	for _, line := range strings.Split(text, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
}

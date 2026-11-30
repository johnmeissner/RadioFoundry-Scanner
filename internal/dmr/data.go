package dmr

// DMR data on air (ETSI TS 102 361-1 annex B, -3, -4): CSBKs, data headers and their blocks at rate 1/2, 3/4 and 1,
// assembled into packets and decoded where the format is known: text messages (ETSI defined short data, UDT, ETSI IP
// text, Motorola TMS), locations and registrations. The burst conversions, CRCs and text formats follow RadioFoundry's
// core/hotspot/dmrDataFrame.c and core/dmr/dmrData.c (MIT, see THIRD_PARTY.md).

import (
	"encoding/binary"
	"fmt"
	"strings"
	"unicode/utf16"
)

// Data types (low nibble of an MMDVM data-sync control byte).
const (
	TypePIHeader   = 0
	TypeVoiceLC    = 1
	TypeTerminator = 2
	TypeCSBK       = 3
	TypeMBCHeader  = 4
	TypeMBCCont    = 5
	TypeDataHeader = 6
	TypeRate12     = 7
	TypeRate34     = 8
	TypeIdle       = 9
	TypeRate1      = 10
)

// TypeName names a data type.
func TypeName(t byte) string {
	n := []string{"PI header", "voice header", "terminator", "CSBK", "MBC header", "MBC continuation", "data header",
		"rate 1/2 data", "rate 3/4 data", "idle", "rate 1 data"}
	if int(t) < len(n) {
		return n[t]
	}
	return fmt.Sprintf("data type %d", t)
}

func getBit(d []byte, n int) byte { return d[n>>3] >> (7 - (n & 7)) & 1 }

func setBit(d []byte, n int, b byte) {
	if b != 0 {
		d[n>>3] |= 0x80 >> (n & 7)
	}
}

// BPTC96 decodes the 12 octets of a BPTC(196,96) burst (CSBK, MBC, data header, rate 1/2 block, LC).
func BPTC96(burst []byte) [12]byte {
	in := infoBits(Bits(burst))
	var de [196]byte
	for i := 0; i < 196; i++ {
		de[i] = in[(i*181)%196]
	}
	var data [96]byte
	for i, p := range bptcIndex {
		data[i] = de[p]
	}
	var out [12]byte
	copy(out[:], Pack(data[:]))
	return out
}

// Rate1 returns a rate 1 block's 24 octets: info bits 0-95 and 100-195.
func Rate1(burst []byte) [24]byte {
	in := infoBits(Bits(burst))
	var out [24]byte
	for i := 0; i < 192; i++ {
		j := i
		if i >= 96 {
			j = i + 4
		}
		setBit(out[:], i, in[j])
	}
	return out
}

// Rate 3/4 trellis (tables B.7-B.9).
var (
	trellisInterleave = [98]byte{
		0, 1, 8, 9, 16, 17, 24, 25, 32, 33, 40, 41, 48, 49, 56, 57, 64, 65, 72, 73, 80, 81, 88, 89, 96, 97,
		2, 3, 10, 11, 18, 19, 26, 27, 34, 35, 42, 43, 50, 51, 58, 59, 66, 67, 74, 75, 82, 83, 90, 91,
		4, 5, 12, 13, 20, 21, 28, 29, 36, 37, 44, 45, 52, 53, 60, 61, 68, 69, 76, 77, 84, 85, 92, 93,
		6, 7, 14, 15, 22, 23, 30, 31, 38, 39, 46, 47, 54, 55, 62, 63, 70, 71, 78, 79, 86, 87, 94, 95,
	}
	trellisEncode = [64]byte{
		0, 8, 4, 12, 2, 10, 6, 14,
		4, 12, 2, 10, 6, 14, 0, 8,
		1, 9, 5, 13, 3, 11, 7, 15,
		5, 13, 3, 11, 7, 15, 1, 9,
		3, 11, 7, 15, 1, 9, 5, 13,
		7, 15, 1, 9, 5, 13, 3, 11,
		2, 10, 6, 14, 0, 8, 4, 12,
		6, 14, 0, 8, 4, 12, 2, 10,
	}
	trellisPointBits = [16]byte{0x2, 0xA, 0x7, 0xF, 0xE, 0x6, 0xB, 0x3, 0xD, 0x5, 0x8, 0x0, 0x1, 0x9, 0x4, 0xC}
)

func pointDistance(a, b byte) int {
	v := a ^ b
	return int(v&1 + v>>1&1 + v>>2&1 + v>>3&1)
}

// Rate34 decodes a rate 3/4 block's 18 octets (hard-decision Viterbi); errs is the bit errors on the best path.
func Rate34(burst []byte) (out [18]byte, errs int) {
	in := infoBits(Bits(burst))
	var dibits [98]byte
	for i := 0; i < 98; i++ {
		dibits[trellisInterleave[i]] = in[2*i]<<1 | in[2*i+1]
	}
	const steps, states, unreached = 49, 8, 0xFFFF
	var from [steps][states]byte
	metric := [states]int{0, unreached, unreached, unreached, unreached, unreached, unreached, unreached}
	for i := 0; i < steps; i++ {
		rx := dibits[2*i]<<2 | dibits[2*i+1]
		tribits := 8
		if i == steps-1 {
			tribits = 1 // the flushing zero
		}
		next := [states]int{unreached, unreached, unreached, unreached, unreached, unreached, unreached, unreached}
		for s := 0; s < states; s++ {
			if metric[s] == unreached {
				continue
			}
			for t := 0; t < tribits; t++ {
				m := metric[s] + pointDistance(trellisPointBits[trellisEncode[s*8+t]], rx)
				if m < next[t] {
					next[t] = m
					from[i][t] = byte(s)
				}
			}
		}
		metric = next
	}
	state := 0
	for i := steps - 1; i > 0; i-- {
		state = int(from[i][state])
		bit := 3 * (i - 1)
		setBit(out[:], bit, byte(state>>2&1))
		setBit(out[:], bit+1, byte(state>>1&1))
		setBit(out[:], bit+2, byte(state&1))
	}
	return out, metric[0]
}

// EncodeRate34 is the inverse of Rate34, for tests and the simulator: it writes the info bits of burst.
func EncodeRate34(burst []byte, payload [18]byte) {
	var dibits [98]byte
	state := 0
	for i := 0; i < 49; i++ {
		tribit := 0
		if i < 48 {
			tribit = int(getBit(payload[:], 3*i))<<2 | int(getBit(payload[:], 3*i+1))<<1 | int(getBit(payload[:], 3*i+2))
		}
		p := trellisPointBits[trellisEncode[state*8+tribit]]
		dibits[2*i], dibits[2*i+1] = p>>2, p&3
		state = tribit
	}
	b := Bits(burst)
	for i := 0; i < 98; i++ {
		d := dibits[trellisInterleave[i]]
		pos := func(n int) int {
			if n < 98 {
				return n
			}
			return n + 68
		}
		b[pos(2*i)], b[pos(2*i+1)] = d>>1, d&1
	}
	copy(burst, Pack(b))
}

// EncodeBPTC96 writes 12 octets as a BPTC(196,96) burst's info bits (Hamming parity 0, which BPTC96 doesn't check).
func EncodeBPTC96(burst []byte, p [12]byte) {
	data := Bits(p[:])
	var de [196]byte
	for i, pos := range bptcIndex {
		de[pos] = data[i]
	}
	var in [196]byte
	for i := 0; i < 196; i++ {
		in[(i*181)%196] = de[i]
	}
	b := Bits(burst)
	copy(b[0:98], in[0:98])
	copy(b[166:264], in[98:196])
	copy(burst, Pack(b))
}

// --- CRCs (B.3) ---

// CRC16 is CRC-CCITT over the first 10 octets (polynomial 0x1021, initial 0, inverted), then masked
// (0xA5 CSBK, 0xCC data header, 0x0F rate 1/2 last block... as mask octet repeated).
func CRC16(buf []byte, mask byte) uint16 {
	return crcCCITT(buf[:10]) ^ (uint16(mask)<<8 | uint16(mask))
}

func crcCCITT(buf []byte) uint16 {
	crc := uint16(0)
	for _, b := range buf {
		crc ^= uint16(b) << 8
		for i := 0; i < 8; i++ {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return ^crc
}

// CheckCRC16 checks octets 10-11 of a 12-octet CSBK or header.
func CheckCRC16(p [12]byte, mask byte) bool {
	c := CRC16(p[:], mask)
	return p[10] == byte(c>>8) && p[11] == byte(c)
}

// AddCRC16 sets octets 10-11.
func AddCRC16(p *[12]byte, mask byte) {
	c := CRC16(p[:], mask)
	p[10], p[11] = byte(c>>8), byte(c)
}

// CRC32 is the packet CRC (B.3.8): the octets of each 16-bit word swapped.
func CRC32(data []byte) uint32 {
	crc := uint32(0)
	n := (len(data) + 1) &^ 1
	for i := 0; i < n; i++ {
		idx := i ^ 1
		v := byte(0)
		if idx < len(data) {
			v = data[idx]
		}
		crc ^= uint32(v) << 24
		for b := 0; b < 8; b++ {
			if crc&0x80000000 != 0 {
				crc = crc<<1 ^ 0x04C11DB7
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

func id24(p []byte) uint32 { return uint32(p[0])<<16 | uint32(p[1])<<8 | uint32(p[2]) }

// --- CSBK ---

// CSBK is a decoded control signaling block.
type CSBK struct {
	Opcode, FID byte
	Raw         [12]byte
	CRCOK       bool
}

// Feature set IDs.
const (
	FIDETSI     = 0x00
	FIDMotorola = 0x10
)

// CSBK opcodes this program names.
const (
	CSBKOUUVoiceReq   = 0x04
	CSBKOUUAnswer     = 0x05
	CSBKOCallAlert    = 0x1F
	CSBKOCallAlertAck = 0x20
	CSBKORadioCheck   = 0x24
	CSBKOEmergency    = 0x27
	CSBKOBSActivation = 0x38
	CSBKOPreamble     = 0x3D
)

// ParseCSBK decodes a CSBK burst.
func ParseCSBK(burst []byte) CSBK {
	p := BPTC96(burst)
	return CSBK{Opcode: p[0] & 0x3F, FID: p[1], Raw: p, CRCOK: CheckCRC16(p, 0xA5)}
}

// Describe says what the CSBK means; important is false for routine signaling (preambles, activation).
func (c CSBK) Describe() (text string, important bool) {
	p := c.Raw
	first, second := id24(p[4:7]), id24(p[7:10])
	bit7 := p[3]&0x80 != 0
	switch c.Opcode {
	case CSBKOPreamble:
		what := "data"
		if p[2]&0x80 != 0 {
			what = "CSBK"
		}
		kind := "to"
		if p[2]&0x40 != 0 {
			kind = "to TG"
		}
		return fmt.Sprintf("preamble: %s follows, %d -> %s %d (%d blocks)", what, second, kind, first, p[3]), false
	case CSBKOCallAlert:
		return fmt.Sprintf("call alert: %d calls %d", second, first), true
	case CSBKOCallAlertAck:
		return fmt.Sprintf("call alert answered: %d -> %d", second, first), true
	case CSBKORadioCheck:
		if p[3]&0x7F != 0 {
			break
		}
		switch {
		case c.FID == FIDMotorola && !bit7:
			return fmt.Sprintf("radio check: %d checks %d", first, second), true
		case c.FID == FIDMotorola && bit7:
			return fmt.Sprintf("radio check answered: %d is there (asked by %d)", second, first), true
		case c.FID == FIDETSI && bit7:
			return fmt.Sprintf("radio check: %d checks %d", second, first), true
		case c.FID == FIDETSI:
			return fmt.Sprintf("radio check answered: %d / %d", first, second), true
		}
	case CSBKOEmergency:
		return fmt.Sprintf("EMERGENCY ALARM from %d (to %d)", second, first), true
	case CSBKOUUVoiceReq:
		return fmt.Sprintf("private call request: %d -> %d", second, first), true
	case CSBKOUUAnswer:
		return fmt.Sprintf("private call answer: %d -> %d", second, first), true
	case CSBKOBSActivation:
		return fmt.Sprintf("repeater wake-up: %d", second), false
	}
	return fmt.Sprintf("CSBK opcode 0x%02X FID 0x%02X: % X", c.Opcode, c.FID, p[2:10]), false
}

// --- data packets ---

// Data packet formats (DPF) and service access points (SAP).
const (
	DPFUDT         = 0x0
	DPFResponse    = 0x1
	DPFUnconfirmed = 0x2
	DPFConfirmed   = 0x3
	DPFDefShort    = 0xD
	DPFRawShort    = 0xE
	DPFProprietary = 0xF

	SAPUDT     = 0x0
	SAPUDPComp = 0x3
	SAPIP      = 0x4
	SAPProp    = 0x9
	SAPShort   = 0xA
)

// Packet is an assembled data packet.
type Packet struct {
	DPF, SAP      byte
	Group         bool
	Src, Dst      uint32
	Blocks        int
	PadOctets     int
	PadBits       int
	Format        byte // defined short data DD format, or the UDT format
	Response      byte // response packets
	DataType      byte // the blocks' data type
	Encrypted     bool
	Data          []byte
	Complete      bool   // every block arrived and the CRC passed
	Problem       string // why not, if not
	headerPayload [12]byte
}

// DataRx assembles packets from data headers and blocks.
type DataRx struct {
	p          *Packet
	got        int
	blocks     map[int][]byte // confirmed: by serial number
	order      [][]byte
	secondHead bool
}

// Header starts a packet; it returns a packet with no blocks to follow at once.
func (r *DataRx) Header(burst []byte) (*Packet, string) {
	h := BPTC96(burst)
	if r.p != nil && r.got == 0 && !r.secondHead && (r.p.SAP == SAPProp || h[0]&0x0F == DPFProprietary) &&
		CheckCRC16(h, 0xCC) {
		// a proprietary second header (often a privacy header): one of the blocks to follow
		r.secondHead = true
		if h[0]&0x0F == DPFProprietary && h[1] == 0x10 && h[0]>>4 != 1 {
			r.p.Encrypted = true
			if r.p.SAP == SAPProp {
				r.p.SAP = h[0] >> 4
			}
		}
		if r.p.Blocks > 0 {
			r.p.Blocks--
		}
		return r.finishIfDone()
	}
	r.p, r.got, r.blocks, r.order, r.secondHead = nil, 0, map[int][]byte{}, nil, false
	if !CheckCRC16(h, 0xCC) {
		return nil, "data header with a bad CRC"
	}
	p := &Packet{DPF: h[0] & 0x0F, SAP: h[1] >> 4, Group: h[0]&0x80 != 0, Dst: id24(h[2:5]), Src: id24(h[5:8]),
		headerPayload: h}
	switch p.DPF {
	case DPFUnconfirmed, DPFConfirmed:
		p.Blocks = int(h[8] & 0x7F)
		p.PadOctets = int(h[0]&0x10) | int(h[1]&0x0F)
	case DPFDefShort, DPFRawShort:
		p.Blocks = int(h[0]>>4&0x03)<<4 | int(h[1]&0x0F)
		p.PadOctets = int(h[9]) / 8
		p.PadBits = int(h[9])
		if p.DPF == DPFDefShort {
			p.Format = h[8] >> 2
		}
	case DPFResponse:
		p.Blocks = int(h[8] & 0x7F)
		p.Response = h[9]
	case DPFUDT:
		p.Blocks = int(h[8]&0x03) + 1
		p.Format = h[1] & 0x0F
		p.PadBits = int(h[8]>>3) * 4
	default:
		return nil, fmt.Sprintf("data header DPF %d", p.DPF)
	}
	r.p = p
	if p.Blocks == 0 {
		r.p = nil
		p.Complete = true
		return p, ""
	}
	return nil, ""
}

// Block adds a rate 1/2, 3/4 or 1 block; it returns the packet when it is complete.
func (r *DataRx) Block(dataType byte, burst []byte) (*Packet, string) {
	if r.p == nil {
		return nil, ""
	}
	var b []byte
	switch dataType {
	case TypeRate12:
		x := BPTC96(burst)
		b = x[:]
	case TypeRate34:
		x, _ := Rate34(burst)
		b = x[:]
	case TypeRate1:
		x := Rate1(burst)
		b = x[:]
	default:
		return nil, ""
	}
	r.p.DataType = dataType
	if r.p.DPF == DPFConfirmed {
		serial := int(b[0] >> 1)
		if _, dup := r.blocks[serial]; dup || serial >= r.p.Blocks {
			serial = len(r.order) // a bad serial: keep arrival order
		}
		r.blocks[serial] = b[2:]
	}
	r.order = append(r.order, b)
	r.got++
	return r.finishIfDone()
}

func (r *DataRx) finishIfDone() (*Packet, string) {
	p := r.p
	if p == nil || r.got < p.Blocks {
		return nil, ""
	}
	r.p = nil
	var data []byte
	if p.DPF == DPFConfirmed {
		for i := 0; i < p.Blocks; i++ {
			data = append(data, r.blocks[i]...)
		}
	} else {
		for _, b := range r.order {
			data = append(data, b...)
		}
	}
	switch p.DPF {
	case DPFUDT:
		p.Data, p.Complete = data, true
		return p, ""
	case DPFUnconfirmed, DPFConfirmed, DPFDefShort, DPFRawShort, DPFResponse:
		if len(data) < 4+p.PadOctets {
			p.Problem = "too short"
			return p, ""
		}
		c := data[len(data)-4:]
		if CRC32(data[:len(data)-4]) != uint32(c[0])|uint32(c[1])<<8|uint32(c[2])<<16|uint32(c[3])<<24 {
			p.Problem = "CRC failed (blocks lost or damaged)"
			p.Data = data[:len(data)-4]
			return p, ""
		}
		p.Data = data[:len(data)-4-p.PadOctets]
		p.Complete = true
	}
	return p, ""
}

// Abort drops a packet in progress (the call ended).
func (r *DataRx) Abort() { r.p = nil }

// --- decoding what a packet carries ---

func latin1(r rune) rune {
	if r < 0x20 || (r >= 0x7F && r < 0xA0) {
		return -1
	}
	return r
}

func clean(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		return latin1(r)
	}, s))
}

func decodeUTF16(d []byte, big bool) string {
	var u []uint16
	for i := 0; i+1 < len(d); i += 2 {
		v := uint16(d[i])<<8 | uint16(d[i+1])
		if !big {
			v = uint16(d[i+1])<<8 | uint16(d[i])
		}
		if v == 0 {
			break
		}
		u = append(u, v)
	}
	return clean(string(utf16.Decode(u)))
}

func decode7bit(d []byte, bits int) string {
	var sb strings.Builder
	for pos := 0; pos+7 <= bits && (pos+7)/8 <= len(d)+1; pos += 7 {
		c := byte(0)
		for k := 0; k < 7; k++ {
			bit := pos + k
			if bit>>3 >= len(d) {
				return clean(sb.String())
			}
			c = c<<1 | getBit(d, bit)
		}
		if c == 0 {
			break
		}
		sb.WriteByte(c)
	}
	return clean(sb.String())
}

func decode8bit(d []byte) string {
	r := make([]rune, 0, len(d))
	for _, c := range d {
		if c == 0 {
			break
		}
		r = append(r, rune(c))
	}
	return clean(string(r))
}

// Message is what a packet says, for the log.
type Message struct {
	Kind string // "text", "location", "registration", "data", "ack"
	Text string
}

// Decode says what a complete packet carries.
func (p *Packet) Decode() Message {
	if p.Encrypted {
		return Message{Kind: "data", Text: "encrypted data"}
	}
	d := p.Data
	switch p.DPF {
	case DPFResponse:
		class, typ := p.Response>>6, p.Response>>3&7
		switch {
		case class == 0 && typ == 1:
			return Message{Kind: "ack", Text: "data received OK (ACK)"}
		case class == 1:
			return Message{Kind: "ack", Text: "data refused (NACK)"}
		case class == 2:
			return Message{Kind: "ack", Text: "asks for blocks again (selective ACK)"}
		}
		return Message{Kind: "ack", Text: fmt.Sprintf("data response 0x%02X", p.Response)}
	case DPFDefShort:
		var t string
		switch f := p.Format; {
		case f == 0x02:
			t = decode7bit(d, len(d)*8-(p.PadBits&7))
		case f >= 0x03 && f <= 0x11:
			t = decode8bit(d)
		case f == 0x12:
			t = clean(strings.ToValidUTF8(string(d), "?"))
		case f == 0x13 || f == 0x14 || f == 0x15:
			big := f != 0x15
			if f == 0x13 && len(d) >= 2 && (d[0] == 0xFE && d[1] == 0xFF || d[0] == 0xFF && d[1] == 0xFE) {
				big, d = d[0] == 0xFE, d[2:]
			}
			t = decodeUTF16(d, big)
		default:
			return Message{Kind: "data", Text: fmt.Sprintf("short data (format %d), %d bytes", p.Format, len(d))}
		}
		return Message{Kind: "text", Text: t}
	case DPFUDT:
		if len(d) < 3 {
			break
		}
		body := d[:len(d)-2]
		if crcCCITT(body) != binary.BigEndian.Uint16(d[len(d)-2:]) {
			return Message{Kind: "data", Text: "UDT data with a bad CRC"}
		}
		bits := len(body)*8 - p.PadBits
		switch p.Format {
		case 0x03:
			return Message{Kind: "text", Text: decode7bit(body, bits)}
		case 0x04:
			return Message{Kind: "text", Text: decode8bit(body[:bits/8])}
		case 0x07:
			return Message{Kind: "text", Text: decodeUTF16(body[:bits/8], true)}
		case 0x05:
			return Message{Kind: "location", Text: "location (NMEA): " + decode8bit(body[:bits/8])}
		}
		return Message{Kind: "data", Text: fmt.Sprintf("UDT format %d, %d bytes", p.Format, len(body))}
	case DPFUnconfirmed, DPFConfirmed:
		if m, ok := p.decodeUDP(); ok {
			return m
		}
	}
	return Message{Kind: "data", Text: fmt.Sprintf("data (DPF %d, SAP %d), %d bytes", p.DPF, p.SAP, len(d))}
}

var udpcPorts = map[byte]uint16{1: 5016, 2: 4001, 98: 4007}

func (p *Packet) decodeUDP() (Message, bool) {
	d := p.Data
	var src, dst uint16
	var payload []byte
	switch p.SAP {
	case SAPIP:
		if len(d) < 28 || d[0]>>4 != 4 {
			return Message{}, false
		}
		ihl := int(d[0]&0x0F) * 4
		if ihl < 20 || len(d) < ihl+8 {
			return Message{}, false
		}
		if d[9] != 17 {
			return Message{Kind: "data", Text: fmt.Sprintf("IP packet (protocol %d), %d bytes", d[9], len(d))}, true
		}
		src, dst = binary.BigEndian.Uint16(d[ihl:]), binary.BigEndian.Uint16(d[ihl+2:])
		payload = d[ihl+8:]
		if l := int(binary.BigEndian.Uint16(d[ihl+4:])); l >= 8 && l-8 < len(payload) {
			payload = payload[:l-8]
		}
	case SAPUDPComp:
		if len(d) < 5 || (d[3]|d[4])&0x80 != 0 {
			return Message{}, false
		}
		i := 5
		port := func(id byte) uint16 {
			if id == 0 {
				if i+2 > len(d) {
					return 0
				}
				v := binary.BigEndian.Uint16(d[i:])
				i += 2
				return v
			}
			if v, ok := udpcPorts[id]; ok {
				return v
			}
			return 0x8000 | uint16(id)
		}
		src, dst = port(d[3]&0x7F), port(d[4]&0x7F)
		if i > len(d) {
			return Message{}, false
		}
		payload = d[i:]
	default:
		return Message{}, false
	}
	known := func(p uint16) bool { return p == 4001 || p == 4005 || p == 4007 || p == 5016 || p == 10110 }
	app := dst
	if !known(dst) && known(src) {
		app = src
	}
	switch app {
	case 5016: // ETSI IP text: UTF-16BE (a byte order mark honored)
		big := true
		if len(payload) >= 2 && (payload[0] == 0xFE && payload[1] == 0xFF || payload[0] == 0xFF && payload[1] == 0xFE) {
			big, payload = payload[0] == 0xFE, payload[2:]
		}
		return Message{Kind: "text", Text: decodeUTF16(payload, big)}, true
	case 4007:
		return decodeTMS(payload), true
	case 10110:
		return Message{Kind: "location", Text: "location (NMEA): " + decode8bit(payload)}, true
	case 4001:
		return Message{Kind: "location", Text: fmt.Sprintf("location report (LRRP), %d bytes", len(payload))}, true
	case 4005:
		if len(payload) >= 3 && payload[2]&0x10 != 0 {
			switch payload[2] & 0x0F {
			case 0:
				return Message{Kind: "registration", Text: "registers on the system (ARS)"}, true
			case 1:
				return Message{Kind: "registration", Text: "signs off (ARS)"}, true
			case 0xF:
				return Message{Kind: "registration", Text: "registration answer (ARS)"}, true
			}
		}
		return Message{Kind: "registration", Text: "registration (ARS)"}, true
	}
	return Message{Kind: "data", Text: fmt.Sprintf("UDP %d -> %d, %d bytes", src, dst, len(payload))}, true
}

// decodeTMS reads a Motorola text message (UDP 4007): UTF-16LE after its header.
func decodeTMS(p []byte) Message {
	if len(p) < 4 {
		return Message{Kind: "data", Text: "text message (TMS), cut short"}
	}
	h := p[2]
	end := int(binary.BigEndian.Uint16(p[0:2])) + 2
	if end > len(p) {
		end = len(p)
	}
	if h&0x1F == 0x1F {
		return Message{Kind: "ack", Text: "text message received (TMS ACK)"}
	}
	if h&0x10 != 0 || h&0x0F != 0 {
		return Message{Kind: "data", Text: fmt.Sprintf("text message service control 0x%02X", h)}
	}
	idx := 4 + int(p[3])
	if h&0x80 != 0 {
		for idx < end {
			ext := p[idx]&0x80 != 0
			idx++
			if !ext {
				break
			}
		}
	}
	if idx > end {
		idx = end
	}
	return Message{Kind: "text", Text: decodeUTF16(p[idx:end], false)}
}

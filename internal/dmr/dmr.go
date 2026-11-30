// Package dmr takes apart DMR bursts as an MMDVM modem delivers them (ETSI TS 102 361-1): the voice frames,
// the full link control of voice headers and terminators (BPTC(196,96), RS(12,9)), and the embedded link
// control of voice bursts B-E, which carries talker alias and GPS.
package dmr

import (
	"strings"
	"unicode/utf16"
)

// BurstBits is one 264-bit burst.
const BurstBits = 264

// Bits unpacks 33 bytes, first bit in the top bit of byte 0, one bit per byte.
func Bits(b []byte) []byte {
	out := make([]byte, len(b)*8)
	for i, v := range b {
		for k := 0; k < 8; k++ {
			out[i*8+k] = v >> (7 - k) & 1
		}
	}
	return out
}

// Pack is the inverse of Bits.
func Pack(bits []byte) []byte {
	out := make([]byte, (len(bits)+7)/8)
	for i, v := range bits {
		out[i/8] |= (v & 1) << (7 - i%8)
	}
	return out
}

// VoiceFrames returns a voice burst's three 72-bit AMBE frames (bits one per byte): bits 0-71, 72-107 with
// 156-191 (around the sync or embedded signaling), and 192-263.
func VoiceFrames(burst []byte) [3][]byte {
	b := Bits(burst)
	f2 := append(append([]byte{}, b[72:108]...), b[156:192]...)
	return [3][]byte{b[0:72], f2, b[192:264]}
}

// --- full link control: BPTC(196,96) ---

// bptcIndex lists the 96 data positions of the de-interleaved 196-bit BPTC matrix (13 rows of 15 after one
// reserved bit): row 0 holds 3 reserved bits then 8 data bits, rows 1-8 11 data bits each, then Hamming parity;
// rows 9-12 are column parity.
var bptcIndex = func() []int {
	var idx []int
	for i := 4; i <= 11; i++ {
		idx = append(idx, i)
	}
	for r := 1; r <= 8; r++ {
		for c := 0; c < 11; c++ {
			idx = append(idx, 1+15*r+c)
		}
	}
	return idx
}()

// infoBits gathers the 196 info bits around the slot type and sync: burst bits 0-97 and 166-263.
func infoBits(b []byte) []byte {
	return append(append([]byte{}, b[0:98]...), b[166:264]...)
}

// LC is a decoded link control.
type LC struct {
	FLCO      byte // 0 group voice, 3 unit to unit
	FID       byte
	Options   byte
	Dst, Src  uint32
	Group     bool
	Encrypted bool // service options: privacy
	Emergency bool
	Raw       [9]byte
}

func parseLC(b [9]byte) LC {
	lc := LC{FLCO: b[0] & 0x3F, FID: b[1], Options: b[2], Raw: b}
	lc.Dst = uint32(b[3])<<16 | uint32(b[4])<<8 | uint32(b[5])
	lc.Src = uint32(b[6])<<16 | uint32(b[7])<<8 | uint32(b[8])
	lc.Group = lc.FLCO == 0
	lc.Emergency = b[2]&0x80 != 0
	lc.Encrypted = b[2]&0x40 != 0
	return lc
}

// Voice header and terminator RS(12,9) parity masks.
const (
	MaskVoiceHeader = 0x969696
	MaskTerminator  = 0x999999
)

// FullLC decodes the link control of a voice LC header (mask MaskVoiceHeader) or terminator (MaskTerminator).
// ok is false when the Reed-Solomon check fails.
func FullLC(burst []byte, mask uint32) (LC, bool) {
	in := infoBits(Bits(burst))
	var de [196]byte
	for i := 0; i < 196; i++ {
		de[i] = in[(i*181)%196]
	}
	var data [96]byte
	for i, p := range bptcIndex {
		data[i] = de[p]
	}
	var raw [12]byte
	copy(raw[:], Pack(data[:]))
	raw[9] ^= byte(mask >> 16)
	raw[10] ^= byte(mask >> 8)
	raw[11] ^= byte(mask)
	var lc [9]byte
	copy(lc[:], raw[:9])
	p := rsParity(lc)
	return parseLC(lc), p[0] == raw[9] && p[1] == raw[10] && p[2] == raw[11]
}

// EncodeFullLC builds the 196 info bits of a header or terminator (Hamming parity left at 0, which FullLC
// doesn't check) into a burst; used by tests and the simulator. The slot type and sync are left to the caller.
func EncodeFullLC(burst []byte, lc [9]byte, mask uint32) {
	p := rsParity(lc)
	var raw [12]byte
	copy(raw[:], lc[:])
	raw[9], raw[10], raw[11] = p[0]^byte(mask>>16), p[1]^byte(mask>>8), p[2]^byte(mask)
	data := Bits(raw[:])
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

// --- RS(12,9) over GF(2^8), primitive polynomial 0x11D (ETSI TS 102 361-1 B.3.6) ---

var gfExp, gfLog = func() ([512]byte, [256]byte) {
	var e [512]byte
	var l [256]byte
	x := 1
	for i := 0; i < 255; i++ {
		e[i] = byte(x)
		l[x] = byte(i)
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11D
		}
	}
	for i := 255; i < 512; i++ {
		e[i] = e[i-255]
	}
	return e, l
}()

func gfMul(a, b byte) byte {
	if a == 0 || b == 0 {
		return 0
	}
	return gfExp[int(gfLog[a])+int(gfLog[b])]
}

// rsGen is the generator polynomial (x-a)(x-a^2)(x-a^3): x^3 + 0x0E x^2 + 0x38 x + 0x40.
var rsGen = [3]byte{0x0E, 0x38, 0x40}

func rsParity(msg [9]byte) [3]byte {
	var r [3]byte
	for _, m := range msg {
		fb := m ^ r[0]
		r[0] = r[1] ^ gfMul(fb, rsGen[0])
		r[1] = r[2] ^ gfMul(fb, rsGen[1])
		r[2] = gfMul(fb, rsGen[2])
	}
	return r
}

// --- embedded link control (voice bursts B-E) ---

// EmbeddedFragment returns the 32 embedded signaling bits of a voice B-F burst (burst bits 116-147).
func EmbeddedFragment(burst []byte) []byte {
	b := Bits(burst)
	return append([]byte{}, b[116:148]...)
}

// embedded data positions in the 8x16 matrix (row-major after de-interleaving): rows 0 and 1 carry 11 LC bits,
// rows 2-6 10 LC bits and one checksum bit (position 10 of the row).
var embLC, embCRC = func() ([]int, []int) {
	var lc, crc []int
	for a := 0; a < 11; a++ {
		lc = append(lc, a)
	}
	for a := 16; a < 27; a++ {
		lc = append(lc, a)
	}
	for r := 2; r <= 6; r++ {
		for a := 16 * r; a < 16*r+10; a++ {
			lc = append(lc, a)
		}
		crc = append(crc, 16*r+10)
	}
	return lc, crc
}()

// EmbeddedLC decodes 128 bits gathered from voice bursts B, C, D and E in order. ok is false when the
// 5-bit checksum fails.
func EmbeddedLC(raw []byte) (LC, bool) {
	if len(raw) != 128 {
		return LC{}, false
	}
	var m [128]byte
	b := 0
	for a := 0; a < 128; a++ { // transmitted column by column
		m[b] = raw[a]
		b += 16
		if b > 127 {
			b -= 127
		}
	}
	var bits [72]byte
	for i, p := range embLC {
		bits[i] = m[p]
	}
	var lc [9]byte
	copy(lc[:], Pack(bits[:]))
	crc := 0
	for _, p := range embCRC {
		crc = crc<<1 | int(m[p])
	}
	sum := 0
	for _, v := range lc {
		sum += int(v)
	}
	return parseLC(lc), sum%31 == crc
}

// EncodeEmbeddedLC is the inverse of EmbeddedLC (Hamming parity left at 0); for tests and the simulator.
func EncodeEmbeddedLC(lc [9]byte) []byte {
	var m [128]byte
	bits := Bits(lc[:])
	for i, p := range embLC {
		m[p] = bits[i]
	}
	sum := 0
	for _, v := range lc {
		sum += int(v)
	}
	crc := sum % 31
	for i, p := range embCRC {
		m[p] = byte(crc >> (4 - i) & 1)
	}
	raw := make([]byte, 128)
	b := 0
	for a := 0; a < 128; a++ {
		raw[a] = m[b]
		b += 16
		if b > 127 {
			b -= 127
		}
	}
	return raw
}

// PutEmbeddedFragment writes 32 embedded bits into a burst (bits 116-147).
func PutEmbeddedFragment(burst []byte, frag []byte) {
	b := Bits(burst)
	copy(b[116:148], frag)
	copy(burst, Pack(b))
}

// --- talker alias (embedded LC FLCO 4 header, 5-7 blocks; ETSI TS 102 361-2 7.2.18) ---

// Alias assembles a talker alias.
type Alias struct {
	format, length int
	have           [4]bool
	data           [4][7]byte
}

// Reset forgets the alias (new call).
func (a *Alias) Reset() { *a = Alias{} }

// Add takes an embedded LC; reports whether it was a talker alias part.
func (a *Alias) Add(lc LC) bool {
	if lc.FLCO < 4 || lc.FLCO > 7 {
		return false
	}
	i := int(lc.FLCO - 4)
	copy(a.data[i][:], lc.Raw[2:9])
	a.have[i] = true
	if i == 0 {
		a.format = int(lc.Raw[2] >> 6)
		a.length = int(lc.Raw[2] >> 1 & 0x1F)
	}
	return true
}

// Text is the alias so far ("" until the header has been heard).
func (a *Alias) Text() string {
	if !a.have[0] {
		return ""
	}
	var bits []byte
	var bytes []byte
	// header: 1 data bit (bit 0 of payload byte 0) and 6 bytes; blocks: 7 bytes
	for i := 0; i < 4; i++ {
		if !a.have[i] {
			break
		}
		if i == 0 {
			bits = append(bits, a.data[0][0]&1)
			bits = append(bits, Bits(a.data[0][1:])...)
			bytes = append(bytes, a.data[0][1:]...)
		} else {
			bits = append(bits, Bits(a.data[i][:])...)
			bytes = append(bytes, a.data[i][:]...)
		}
	}
	var s string
	switch a.format {
	case 0: // 7-bit
		var sb strings.Builder
		for k := 0; k+7 <= len(bits) && sb.Len() < a.length; k += 7 {
			c := 0
			for j := 0; j < 7; j++ {
				c = c<<1 | int(bits[k+j])
			}
			sb.WriteByte(byte(c))
		}
		s = sb.String()
	case 1: // ISO 8-bit
		if len(bytes) > a.length {
			bytes = bytes[:a.length]
		}
		r := make([]rune, len(bytes))
		for i, c := range bytes {
			r[i] = rune(c)
		}
		s = string(r)
	case 2: // UTF-8
		if len(bytes) > a.length {
			bytes = bytes[:a.length]
		}
		s = strings.ToValidUTF8(string(bytes), "")
	case 3: // UTF-16BE
		n := a.length
		if 2*n > len(bytes) {
			n = len(bytes) / 2
		}
		u := make([]uint16, n)
		for i := range u {
			u[i] = uint16(bytes[2*i])<<8 | uint16(bytes[2*i+1])
		}
		s = string(utf16.Decode(u))
	}
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, s))
}

// EncodeAlias7 makes the embedded LCs (FLCO 4-7) for a 7-bit talker alias; for tests and the simulator.
func EncodeAlias7(text string) [][9]byte {
	if len(text) > 31 {
		text = text[:31]
	}
	var bits []byte
	for _, c := range []byte(text) {
		for j := 6; j >= 0; j-- {
			bits = append(bits, c>>j&1)
		}
	}
	for len(bits) < 49+3*56 {
		bits = append(bits, 0)
	}
	var out [][9]byte
	h := [9]byte{4, 0, byte(len(text)<<1) | bits[0]}
	copy(h[3:], Pack(bits[1:49]))
	out = append(out, h)
	for i := 0; i < 3; i++ {
		var blk [9]byte
		blk[0] = byte(5 + i)
		copy(blk[2:], Pack(bits[49+56*i:49+56*(i+1)]))
		out = append(out, blk)
		if 49+56*(i+1) >= len(text)*7 {
			break
		}
	}
	return out
}

// GPSInfo reads a GPS Info embedded LC (FLCO 8, ETSI TS 102 361-2 7.2.16): after the FLCO and FID octets, 4 reserved
// bits, a 3-bit position error, then longitude (25 bits) and latitude (24 bits), both two's complement. ok is false
// when the radio says its position isn't known (position error 7).
func GPSInfo(lc LC) (lat, lon float64, ok bool) {
	if lc.FLCO != 8 {
		return 0, 0, false
	}
	b := Bits(lc.Raw[2:9]) // 56 bits
	val := func(from, n int) int64 {
		var v int64
		for i := 0; i < n; i++ {
			v = v<<1 | int64(b[from+i])
		}
		if b[from] == 1 {
			v -= 1 << n
		}
		return v
	}
	posErr := int(b[4])<<2 | int(b[5])<<1 | int(b[6])
	if posErr == 7 {
		return 0, 0, false
	}
	lon = float64(val(7, 25)) * 360 / float64(int64(1)<<25)
	lat = float64(val(32, 24)) * 180 / float64(int64(1)<<24)
	return lat, lon, true
}

// EncodeGPSInfo makes a GPS Info LC (for tests and the simulator).
func EncodeGPSInfo(lat, lon float64) [9]byte {
	var b [56]byte
	put := func(from, n int, v int64) {
		if v < 0 {
			v += 1 << n
		}
		for i := n - 1; i >= 0; i-- {
			b[from+i] = byte(v & 1)
			v >>= 1
		}
	}
	put(4, 3, 2) // position error: < 20 m
	put(7, 25, int64(lon*float64(int64(1)<<25)/360))
	put(32, 24, int64(lat*float64(int64(1)<<24)/180))
	var lc [9]byte
	lc[0] = 8
	copy(lc[2:], Pack(b[:]))
	return lc
}

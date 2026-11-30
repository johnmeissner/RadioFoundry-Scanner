package dmr

import (
	"encoding/binary"
	"unicode/utf16"
)

// Builders for tests and the radio simulator (they mirror RadioFoundry's dmrDataBuildPacket and friends). Each
// returns bursts as 33-octet frames with the data type alongside; the slot type and sync are left zero.

// Frame is one built burst.
type Frame struct {
	Type  byte
	Burst []byte
}

func putID(p []byte, id uint32) { p[0], p[1], p[2] = byte(id>>16), byte(id>>8), byte(id) }

func blockPayload(dataType byte) int {
	switch dataType {
	case TypeRate34:
		return 18
	case TypeRate1:
		return 24
	}
	return 12
}

func encodeBlock(dataType byte, b []byte) []byte {
	f := make([]byte, 33)
	switch dataType {
	case TypeRate34:
		var p [18]byte
		copy(p[:], b)
		EncodeRate34(f, p)
	case TypeRate1:
		bits := Bits(f)
		for i := 0; i < 192; i++ {
			j := i
			if i >= 96 {
				j = i + 4
			}
			pos := j
			if j >= 98 {
				pos = j + 68
			}
			bits[pos] = getBit(b, i)
		}
		copy(f, Pack(bits))
	default:
		var p [12]byte
		copy(p[:], b)
		EncodeBPTC96(f, p)
	}
	return f
}

// BuildPacket makes an unconfirmed or confirmed packet carrying user data, as the given block type.
func BuildPacket(dpf, sap byte, group bool, dst, src uint32, user []byte, dataType byte) []Frame {
	per := blockPayload(dataType)
	if dpf == DPFConfirmed {
		per -= 2 // serial number and CRC-9
	}
	n := len(user) + 4
	blocks := (n + per - 1) / per
	pad := blocks*per - n
	data := append(append([]byte{}, user...), make([]byte, pad)...)
	crc := CRC32(data)
	data = append(data, byte(crc), byte(crc>>8), byte(crc>>16), byte(crc>>24))

	var h [12]byte
	h[0] = dpf
	if group {
		h[0] |= 0x80
	}
	if pad&0x10 != 0 {
		h[0] |= 0x10
	}
	h[1] = sap<<4 | byte(pad&0x0F)
	putID(h[2:5], dst)
	putID(h[5:8], src)
	h[8] = byte(blocks)
	if dpf == DPFConfirmed {
		h[8] |= 0x80 // first try
	}
	AddCRC16(&h, 0xCC)
	hf := make([]byte, 33)
	EncodeBPTC96(hf, h)
	out := []Frame{{TypeDataHeader, hf}}
	for i := 0; i < blocks; i++ {
		chunk := data[i*per : (i+1)*per]
		if dpf == DPFConfirmed {
			chunk = append([]byte{byte(i << 1), 0}, chunk...) // CRC-9 not checked by the receiver here
		}
		out = append(out, Frame{dataType, encodeBlock(dataType, chunk)})
	}
	return out
}

// IPText makes an ETSI IP text message (UDP 5016, UTF-16BE) as a full IPv4/UDP datagram.
func IPText(dst, src uint32, text string) []byte {
	var body []byte
	for _, u := range utf16.Encode([]rune(text)) {
		body = append(body, byte(u>>8), byte(u))
	}
	return ipUDP(dst, src, 5016, 5016, body)
}

// TMSText makes a Motorola text message (UDP 4007, UTF-16LE).
func TMSText(dst, src uint32, text string) []byte {
	body := []byte{0, 0, 0xC0, 0x00, 0x81, 0x04} // header: ext + ack requested, no address, seq 1, encoding
	for _, u := range utf16.Encode([]rune(text)) {
		body = append(body, byte(u), byte(u>>8))
	}
	binary.BigEndian.PutUint16(body, uint16(len(body)-2))
	return ipUDP(dst, src, 4007, 4007, body)
}

func ipUDP(dst, src uint32, sport, dport uint16, payload []byte) []byte {
	ip := make([]byte, 28)
	ip[0] = 0x45
	binary.BigEndian.PutUint16(ip[2:], uint16(28+len(payload)))
	ip[8] = 64
	ip[9] = 17
	binary.BigEndian.PutUint32(ip[12:], 12<<24|src)
	binary.BigEndian.PutUint32(ip[16:], 12<<24|dst)
	binary.BigEndian.PutUint16(ip[20:], sport)
	binary.BigEndian.PutUint16(ip[22:], dport)
	binary.BigEndian.PutUint16(ip[24:], uint16(8+len(payload)))
	return append(ip, payload...)
}

// BuildShortText makes a defined short data text (ISO 8859-1).
func BuildShortText(dst, src uint32, group bool, text string) []Frame {
	user := []byte(text)
	f := BuildPacket(DPFUnconfirmed, SAPShort, group, dst, src, user, TypeRate12)
	// rewrite the header as defined short data: appended blocks, DD format, bit padding
	blocks := len(f) - 1
	pad := blocks*12 - 4 - len(user)
	var h [12]byte
	h[0] = DPFDefShort | byte(blocks>>4&3)<<4
	if group {
		h[0] |= 0x80
	}
	h[1] = SAPShort<<4 | byte(blocks&0x0F)
	putID(h[2:5], dst)
	putID(h[5:8], src)
	h[8] = 0x03 << 2 // ISO 8859-1
	h[9] = byte(pad * 8)
	AddCRC16(&h, 0xCC)
	hf := make([]byte, 33)
	EncodeBPTC96(hf, h)
	f[0] = Frame{TypeDataHeader, hf}
	return f
}

// BuildCSBK makes a CSBK burst.
func BuildCSBK(opcode, fid, octet2, octet3 byte, first, second uint32) Frame {
	var p [12]byte
	p[0] = 0x80 | opcode
	p[1] = fid
	p[2], p[3] = octet2, octet3
	putID(p[4:7], first)
	putID(p[7:10], second)
	AddCRC16(&p, 0xA5)
	f := make([]byte, 33)
	EncodeBPTC96(f, p)
	return Frame{TypeCSBK, f}
}

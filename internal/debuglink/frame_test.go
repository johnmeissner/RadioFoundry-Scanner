package debuglink

import (
	"bytes"
	"testing"
)

func TestCRCCheckValue(t *testing.T) {
	if got := CRC16([]byte("123456789")); got != 0x29B1 {
		t.Fatalf("CRC16 check value = %04X, want 29B1", got)
	}
}

func TestEncodeDecodeWithJunk(t *testing.T) {
	f1 := Encode(0x82, 7, []byte("board=X\n"))
	f2 := Encode(0x89, 8, []byte{0, 1, 2, 3})
	stream := append([]byte{0xE0, 0xA5, 0x00, 'R'}, f1...)
	stream = append(stream, 0x13, 0x37)
	stream = append(stream, f2...)
	var d Decoder
	// feed byte by byte to exercise partial frames
	var got []Frame
	for _, b := range stream {
		got = append(got, d.Feed([]byte{b})...)
	}
	if len(got) != 2 {
		t.Fatalf("got %d frames, want 2", len(got))
	}
	if got[0].Cmd != 0x82 || got[0].Seq != 7 || !bytes.Equal(got[0].Payload, []byte("board=X\n")) {
		t.Fatalf("frame 0 = %+v", got[0])
	}
	if got[1].Seq != 8 || len(got[1].Payload) != 4 {
		t.Fatalf("frame 1 = %+v", got[1])
	}
}

func TestBadCRCDropped(t *testing.T) {
	f := Encode(0x82, 1, []byte("x"))
	f[len(f)-1] ^= 0xFF
	var d Decoder
	if n := len(d.Feed(f)); n != 0 {
		t.Fatalf("bad CRC frame accepted")
	}
}

func TestParseKV(t *testing.T) {
	kv := ParseKV("section=dmr_call\ncall.src=3123456\ncall.alias=N0CALL John\nbad line\n")
	if kv["call.src"] != "3123456" || kv["call.alias"] != "N0CALL John" || kv["section"] != "dmr_call" {
		t.Fatalf("kv = %v", kv)
	}
}

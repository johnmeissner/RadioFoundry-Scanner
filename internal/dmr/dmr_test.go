package dmr

import (
	"bytes"
	"testing"
)

func TestRSParityKnown(t *testing.T) {
	// RS(12,9) is linear: the parity of a message equals the XOR of the parities of its bytes.
	a := [9]byte{0, 0, 0, 0, 0, 1, 0x2F, 0x9B, 0xE5}
	b := [9]byte{3, 0x10, 0x40, 0x31, 0x2B, 0x00, 0, 0, 0}
	var c [9]byte
	for i := range c {
		c[i] = a[i] ^ b[i]
	}
	pa, pb, pc := rsParity(a), rsParity(b), rsParity(c)
	for i := 0; i < 3; i++ {
		if pa[i]^pb[i] != pc[i] {
			t.Fatal("RS parity not linear")
		}
	}
	if rsParity([9]byte{}) != [3]byte{} {
		t.Fatal("parity of zero")
	}
}

func TestFullLCRoundTrip(t *testing.T) {
	lc := [9]byte{0x00, 0x00, 0x40, 0x00, 0x0C, 0x1C, 0x2F, 0xA8, 0x00} // group, privacy bit, TG 3100, src 3123200
	burst := make([]byte, 33)
	for i := range burst {
		burst[i] = byte(i * 37) // junk in the slot type and sync: must not matter
	}
	EncodeFullLC(burst, lc, MaskVoiceHeader)
	got, ok := FullLC(burst, MaskVoiceHeader)
	if !ok {
		t.Fatal("RS check failed on our own header")
	}
	if got.Dst != 3100 || got.Src != 0x2FA800 || !got.Group || !got.Encrypted || got.Emergency {
		t.Fatalf("%+v", got)
	}
	if _, ok := FullLC(burst, MaskTerminator); ok {
		t.Fatal("a header passed the terminator's check")
	}
}

func TestEmbeddedLCRoundTrip(t *testing.T) {
	lc := [9]byte{0x03, 0x00, 0x00, 0x2F, 0xA8, 0x01, 0x2F, 0xA8, 0x00}
	raw := EncodeEmbeddedLC(lc)
	// through four bursts
	var gathered []byte
	for i := 0; i < 4; i++ {
		burst := make([]byte, 33)
		PutEmbeddedFragment(burst, raw[32*i:32*(i+1)])
		gathered = append(gathered, EmbeddedFragment(burst)...)
	}
	got, ok := EmbeddedLC(gathered)
	if !ok || got.Raw != lc || got.Group || got.Dst != 0x2FA801 {
		t.Fatalf("ok=%v %+v", ok, got)
	}
	gathered[5] ^= 1
	if _, ok := EmbeddedLC(gathered); ok {
		// a flipped LC bit may in rare cases keep the checksum; this one doesn't
		t.Fatal("corrupted embedded LC passed")
	}
}

func TestAlias7(t *testing.T) {
	for _, text := range []string{"N0CALL", "N0CALL Joe Smith", "KD9ABC John Q Public Esq"} {
		var a Alias
		for _, lc := range EncodeAlias7(text) {
			raw := EncodeEmbeddedLC(lc)
			got, ok := EmbeddedLC(raw)
			if !ok {
				t.Fatal("alias LC failed its checksum")
			}
			a.Add(got)
		}
		if a.Text() != text {
			t.Fatalf("alias %q, want %q", a.Text(), text)
		}
	}
}

func TestVoiceFrames(t *testing.T) {
	bits := make([]byte, 264)
	for i := range bits {
		bits[i] = byte(i % 2)
	}
	bits[72], bits[156] = 1, 0
	f := VoiceFrames(Pack(bits))
	if len(f[0]) != 72 || len(f[1]) != 72 || len(f[2]) != 72 {
		t.Fatal("frame sizes")
	}
	if f[1][0] != 1 || f[1][36] != 0 || !bytes.Equal(f[2], bits[192:]) {
		t.Fatal("frame 2/3 positions")
	}
}

func TestGPSInfo(t *testing.T) {
	raw := EncodeGPSInfo(41.87811, -87.62980)
	got, ok := EmbeddedLC(EncodeEmbeddedLC(raw))
	if !ok {
		t.Fatal("GPS LC failed its checksum")
	}
	lat, lon, ok := GPSInfo(got)
	if !ok || lat < 41.8780 || lat > 41.8782 || lon < -87.6299 || lon > -87.6297 {
		t.Fatalf("%v %v %v", lat, lon, ok)
	}
}

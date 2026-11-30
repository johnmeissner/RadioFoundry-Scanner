package usrp

import "testing"

func TestPackParse(t *testing.T) {
	pcm := make([]int16, Samples)
	for i := range pcm {
		pcm[i] = int16(i*200 - 16000)
	}
	f, ok := Parse(Pack(42, true, TypeVoice, pcm))
	if !ok || f.Seq != 42 || !f.Keyup || f.Type != TypeVoice || len(f.PCM) != Samples || f.PCM[5] != pcm[5] {
		t.Fatalf("%+v", f)
	}
	// header-only keyup 0 end frame
	f, ok = Parse(Pack(43, false, TypeVoice, nil))
	if !ok || f.Keyup || f.PCM != nil {
		t.Fatalf("end frame: %+v", f)
	}
	if _, ok := Parse([]byte("NOPE0000000000000000000000000000")); ok {
		t.Fatal("bad magic accepted")
	}
}

func TestHelloNeverKeys(t *testing.T) {
	b := Pack(1, false, TypePing, nil)
	if len(b) != HeaderLen || b[12]|b[13]|b[14]|b[15] != 0 {
		t.Fatalf("hello frame keyup bytes = % x", b[12:16])
	}
}

func TestULaw(t *testing.T) {
	if ULawDecode(0xFF) != 0 || ULawDecode(0x7F) != 0 {
		t.Fatalf("zero codes: %d %d", ULawDecode(0xFF), ULawDecode(0x7F))
	}
	if ULawDecode(0x00) != -32124 || ULawDecode(0x80) != 32124 {
		t.Fatalf("full scale: %d %d", ULawDecode(0x00), ULawDecode(0x80))
	}
}

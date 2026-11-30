package dmr

import (
	"math/rand"
	"strings"
	"testing"
)

func receive(t *testing.T, frames []Frame) *Packet {
	t.Helper()
	var rx DataRx
	var got *Packet
	for _, f := range frames {
		var p *Packet
		var why string
		if f.Type == TypeDataHeader {
			p, why = rx.Header(f.Burst)
		} else {
			p, why = rx.Block(f.Type, f.Burst)
		}
		if why != "" {
			t.Fatalf("receive: %s", why)
		}
		if p != nil {
			got = p
		}
	}
	if got == nil {
		t.Fatal("no packet")
	}
	return got
}

func TestRate34RoundTripWithErrors(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	for n := 0; n < 200; n++ {
		var p [18]byte
		r.Read(p[:])
		b := make([]byte, 33)
		EncodeRate34(b, p)
		if n%2 == 1 { // a bit error in the info bits: the Viterbi decoder always corrects one
			bits := Bits(b)
			for k := 0; k < 1; k++ {
				i := r.Intn(196)
				if i >= 98 {
					i += 68
				}
				bits[i] ^= 1
			}
			copy(b, Pack(bits))
		}
		got, _ := Rate34(b)
		if got != p {
			t.Fatalf("block %d didn't survive", n)
		}
	}
}

func TestIPTextEveryRate(t *testing.T) {
	for _, dt := range []byte{TypeRate12, TypeRate34, TypeRate1} {
		for _, dpf := range []byte{DPFUnconfirmed, DPFConfirmed} {
			f := BuildPacket(dpf, SAPIP, false, 3987654, 3123456, IPText(3987654, 3123456, "Net at 8 pm on 3100, über"), dt)
			p := receive(t, f)
			if !p.Complete || p.Src != 3123456 || p.Dst != 3987654 || p.Group {
				t.Fatalf("%s dpf %d: %+v", TypeName(dt), dpf, p)
			}
			if m := p.Decode(); m.Kind != "text" || m.Text != "Net at 8 pm on 3100, über" {
				t.Fatalf("%s dpf %d: %+v", TypeName(dt), dpf, m)
			}
		}
	}
}

func TestTMSAndShortText(t *testing.T) {
	p := receive(t, BuildPacket(DPFConfirmed, SAPIP, false, 3987654, 3123456, TMSText(3987654, 3123456, "copy that"), TypeRate34))
	if m := p.Decode(); m.Kind != "text" || m.Text != "copy that" {
		t.Fatalf("TMS: %+v", m)
	}
	p = receive(t, BuildShortText(91, 3123456, true, "hello from the hotspot"))
	if m := p.Decode(); !p.Group || m.Kind != "text" || m.Text != "hello from the hotspot" {
		t.Fatalf("short data: %+v %+v", p, m)
	}
}

func TestDamagedPacketReported(t *testing.T) {
	f := BuildPacket(DPFUnconfirmed, SAPIP, false, 2, 1, IPText(2, 1, "a fairly long message that spans blocks"), TypeRate1)
	bits := Bits(f[2].Burst) // rate 1 has no FEC: one flipped bit breaks the CRC-32
	bits[10] ^= 1
	copy(f[2].Burst, Pack(bits))
	p := receive(t, f)
	if p.Complete || !strings.Contains(p.Problem, "CRC") {
		t.Fatalf("%+v", p)
	}
}

func TestCSBKs(t *testing.T) {
	cases := map[string]Frame{
		"call alert: 3123456 calls 3987654":       BuildCSBK(CSBKOCallAlert, FIDMotorola, 0, 0, 3987654, 3123456),
		"radio check: 3123456 checks 3987654":     BuildCSBK(CSBKORadioCheck, FIDMotorola, 0, 0, 3123456, 3987654),
		"EMERGENCY ALARM from 3123456 (to 9)":     BuildCSBK(CSBKOEmergency, FIDETSI, 0, 0, 9, 3123456),
		"call alert answered: 3987654 -> 3123456": BuildCSBK(CSBKOCallAlertAck, FIDMotorola, 0, 0, 3123456, 3987654),
	}
	for want, f := range cases {
		c := ParseCSBK(f.Burst)
		text, important := c.Describe()
		if !c.CRCOK || text != want || !important {
			t.Errorf("got %q (crc %v, important %v), want %q", text, c.CRCOK, important, want)
		}
	}
	pre := ParseCSBK(BuildCSBK(CSBKOPreamble, FIDETSI, 0, 5, 91, 3123456).Burst)
	if _, important := pre.Describe(); important {
		t.Error("a preamble is routine")
	}
	bad := BuildCSBK(CSBKOCallAlert, FIDMotorola, 0, 0, 1, 2)
	p := BPTC96(bad.Burst)
	p[5] ^= 0x01 // a changed ID with the old CRC
	EncodeBPTC96(bad.Burst, p)
	if ParseCSBK(bad.Burst).CRCOK {
		t.Error("damaged CSBK passed its CRC")
	}
}

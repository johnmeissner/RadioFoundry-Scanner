package txguard

import (
	"testing"

	"github.com/johnmeissner/radiofoundry-scanner/internal/debuglink"
)

func mm(cmd byte, p ...byte) []byte { return append([]byte{0xE0, byte(3 + len(p)), cmd}, p...) }

func dl(cmd byte, p ...byte) []byte { return debuglink.Encode(cmd, 1, p) }

func TestAllowed(t *testing.T) {
	ok := [][]byte{
		mm(0x00), mm(0x01), mm(0x02, make([]byte, 23)...), mm(0x03, 0x02), mm(0x03, 0x00), mm(0x04, make([]byte, 14)...),
		mm(0xD7, 0x01), mm(0xD7, 0x00),
		dl(debuglink.CmdVersion), dl(debuglink.CmdGetView, 3), dl(debuglink.CmdIDDB, 1, 2, 3, 4), dl(debuglink.CmdPing, 9),
		dl(debuglink.CmdRadio, 35, 1, 0), dl(debuglink.CmdRadio, 24, 5, 1, 0), dl(debuglink.CmdRadio, 25, 1),
	}
	for _, b := range ok {
		if err := Check(b, false); err != nil {
			t.Errorf("% x: %v", b, err)
		}
	}
}

func TestRefused(t *testing.T) {
	bad := map[string][]byte{
		"DMR_DATA2":          mm(0x1A, make([]byte, 34)...),
		"DMR_DATA1":          mm(0x18, make([]byte, 34)...),
		"SEND_CWID":          mm(0x0A, 'N', '0'),
		"DMR_START":          mm(0x1D, 1),
		"DMR_SHORTLC":        mm(0x1C, make([]byte, 9)...),
		"SET_MODE POCSAG":    mm(0x03, 0x06),
		"both slots, bad":    mm(0xD7, 0x02),
		"both slots, long":   mm(0xD7, 0x01, 0x00),
		"SFR debug":          mm(0xD5, 0x00, 0x00),
		"split duplex role":  mm(0xD6, 0x01, 0x01),
		"two frames":         append(mm(0x01), mm(0x1A, make([]byte, 34)...)...),
		"debug PTT":          dl(0x07, 1),
		"debug KEY":          dl(0x06, 1, 0),
		"debug DMR_DATA":     dl(0x0E, 1),
		"debug APRS":         dl(0x11, 1),
		"TX limit off":       dl(debuglink.CmdRadio, 35, 0, 0),
		"TX limit freq list": dl(debuglink.CmdRadio, 35, 0, 1, 0, 0, 0, 0),
		"inhibit off":        dl(debuglink.CmdRadio, 24, 5, 0, 0),
		"other setting":      dl(debuglink.CmdRadio, 24, 1, 30, 0),
		"radio PTT-ish op":   dl(debuglink.CmdRadio, 23, 1),
		"raw bytes":          {'R', 'W', 'X'},
		"too short":          {0xE0},
	}
	for name, b := range bad {
		if err := Check(b, false); err == nil {
			t.Errorf("%s was allowed", name)
		}
	}
	if Check(dl(debuglink.CmdRadio, 24, 5, 0, 0), true) != nil {
		t.Error("release path refused")
	}
}

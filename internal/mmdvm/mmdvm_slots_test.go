package mmdvm

import "testing"

func TestAnnouncesBothSlots(t *testing.T) {
	cases := map[string]bool{
		"MMDVM RadioFoundry DM-32 v26.12 SLOTS1":                true,
		"MMDVM RadioFoundry DM-32 v26.12 SFR TS1>TS2 TS SLOTS1": true,
		"MMDVM RadioFoundry DM-32 v26.12 SPLIT1 SLOTS2":         true,
		"MMDVM RadioFoundry DM-32 v26.12":                       false,
		"MMDVM RadioFoundry DM-32 v26.12 SPLIT1":                false,
		"MMDVM_HS-Hat v1.6.1 SLOTS":                             false,
	}
	for v, want := range cases {
		if got := AnnouncesBothSlots(v); got != want {
			t.Errorf("%q: %v, want %v", v, got, want)
		}
	}
}

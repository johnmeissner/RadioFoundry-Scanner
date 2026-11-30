package mmdvm

import (
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/ambe"
	"github.com/johnmeissner/radiofoundry-scanner/internal/dmr"
	"github.com/johnmeissner/radiofoundry-scanner/internal/radio"
)

// Event is what one burst changed.
type Event struct {
	Started bool
	Ended   bool
	Audio   []int16 // 480 samples (60 ms) for a voice burst
	Info    radio.CallInfo
}

// Tracker follows calls in the hotspot's burst stream and decodes their voice.
type Tracker struct {
	dec     *ambe.Decoder
	open    bool
	info    radio.CallInfo
	alias   dmr.Alias
	emb     [4][]byte
	lastAt  time.Time
	Timeout time.Duration
	// counters
	Calls, Bursts, BadFrames uint64
}

// NewTracker makes a tracker.
func NewTracker() *Tracker { return &Tracker{dec: ambe.New(), Timeout: 500 * time.Millisecond} }

// Open reports a call in progress, and its details.
func (t *Tracker) Open() (bool, radio.CallInfo) { return t.open, t.info }

func (t *Tracker) start(now time.Time) {
	t.open = true
	t.info = radio.CallInfo{}
	t.alias.Reset()
	t.emb = [4][]byte{}
	t.dec.Reset()
	t.Calls++
}

func (t *Tracker) setLC(lc dmr.LC) {
	t.info.Src, t.info.Dst, t.info.Group = lc.Src, lc.Dst, lc.Group
	t.info.Encrypted = t.info.Encrypted || lc.Encrypted
	t.info.Emergency = t.info.Emergency || lc.Emergency
}

// Burst takes one burst from the hotspot.
func (t *Tracker) Burst(b Burst) []Event {
	var evs []Event
	end := func() {
		if t.open {
			t.open = false
			evs = append(evs, Event{Ended: true, Info: t.info})
		}
	}
	t.Bursts++
	if b.Lost {
		end()
		return evs
	}
	t.lastAt = b.At
	switch {
	case b.Control == 0x41: // voice LC header
		lc, _ := dmr.FullLC(b.Data, dmr.MaskVoiceHeader) // the radio sends only headers that decoded
		if lc.FLCO != 0 && lc.FLCO != 3 {
			return evs
		}
		if t.open && (lc.Src != t.info.Src || lc.Dst != t.info.Dst) {
			end()
		}
		if !t.open {
			t.start(b.At)
			t.setLC(lc)
			evs = append(evs, Event{Started: true, Info: t.info})
		} else {
			t.setLC(lc)
		}
	case b.Control == 0x40: // privacy indicator header
		t.info.Encrypted = true
	case b.Control == 0x42: // terminator with LC
		if t.open && t.info.Src == 0 {
			if lc, _ := dmr.FullLC(b.Data, dmr.MaskTerminator); lc.FLCO == 0 || lc.FLCO == 3 {
				t.setLC(lc)
			}
		}
		end()
	case b.IsVoice():
		if !t.open { // late entry with no header yet
			t.start(b.At)
			evs = append(evs, Event{Started: true, Info: t.info})
		}
		t.embedded(b)
		pcm := make([]int16, 480)
		if !t.info.Encrypted {
			for i, f := range dmr.VoiceFrames(b.Data) {
				t.dec.DecodeDMR(f, pcm[i*160:(i+1)*160])
				if t.dec.Errs2 > 3 {
					t.BadFrames++
				}
			}
		}
		evs = append(evs, Event{Audio: pcm, Info: t.info})
	}
	return evs
}

func (t *Tracker) embedded(b Burst) {
	switch {
	case b.Control == 0x20:
		t.emb = [4][]byte{}
	case b.Control >= 1 && b.Control <= 4:
		t.emb[b.Control-1] = dmr.EmbeddedFragment(b.Data)
		if b.Control != 4 {
			return
		}
		var raw []byte
		for _, f := range t.emb {
			if f == nil {
				return
			}
			raw = append(raw, f...)
		}
		lc, ok := dmr.EmbeddedLC(raw)
		if !ok {
			return
		}
		switch {
		case lc.FLCO == 0 || lc.FLCO == 3:
			if t.info.Src == 0 && t.info.Dst == 0 {
				t.setLC(lc)
			}
			t.info.Encrypted = t.info.Encrypted || lc.Encrypted
		case t.alias.Add(lc):
			if a := t.alias.Text(); a != "" {
				t.info.Alias = a
			}
		}
	}
}

// Tick ends a call whose bursts stopped (no terminator, no lost frame).
func (t *Tracker) Tick(now time.Time) []Event {
	if t.open && now.Sub(t.lastAt) > t.Timeout {
		t.open = false
		return []Event{{Ended: true, Info: t.info}}
	}
	return nil
}

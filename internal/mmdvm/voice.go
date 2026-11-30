package mmdvm

import (
	"fmt"
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/ambe"
	"github.com/johnmeissner/radiofoundry-scanner/internal/dmr"
	"github.com/johnmeissner/radiofoundry-scanner/internal/radio"
)

// Event is what one burst changed.
type Event struct {
	Started bool
	Ended   bool
	Audio   []int16 // decoded voice (480 samples per burst), with silence first for bursts lost in a fade
	Info    radio.CallInfo
	// Notice is a line for the log: a data message, signaling, GPS, a fade. Important: worth logging even when
	// only messages are logged (texts, alerts, checks, emergencies, locations), as opposed to routine traffic.
	Notice    string
	Important bool
}

const burstTime = 60 * time.Millisecond

// Tracker follows calls in the hotspot's burst stream, decodes their voice and the data and signaling around them.
type Tracker struct {
	dec     *ambe.Decoder
	open    bool
	info    radio.CallInfo
	alias   dmr.Alias
	emb     [4][]byte
	lastAt  time.Time // the last burst of the call
	voiceAt time.Time // the last voice burst
	data    dmr.DataRx
	// FadeTolerance keeps a call open through a fade (lost bursts, DMR_LOST) this long: voice resuming in it
	// continues the call, the gap filled with silence. 0 ends the call at the first loss, as before.
	FadeTolerance time.Duration
	// counters
	Calls, Bursts, BadFrames uint64
}

// NewTracker makes a tracker (2 s fade tolerance).
func NewTracker() *Tracker { return &Tracker{dec: ambe.New(), FadeTolerance: 2 * time.Second} }

// Open reports a call in progress, and its details.
func (t *Tracker) Open() (bool, radio.CallInfo) { return t.open, t.info }

func (t *Tracker) start(now time.Time) {
	t.open = true
	t.info = radio.CallInfo{}
	t.alias.Reset()
	t.emb = [4][]byte{}
	t.dec.Reset()
	t.voiceAt = time.Time{}
	t.Calls++
}

func (t *Tracker) setLC(lc dmr.LC) {
	t.info.Src, t.info.Dst, t.info.Group = lc.Src, lc.Dst, lc.Group
	t.info.Encrypted = t.info.Encrypted || lc.Encrypted
	t.info.Emergency = t.info.Emergency || lc.Emergency
}

func target(group bool, dst uint32) string {
	if group {
		return fmt.Sprintf("TG %d", dst)
	}
	return fmt.Sprint(dst)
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
	note := func(important bool, f string, a ...any) {
		evs = append(evs, Event{Notice: fmt.Sprintf(f, a...), Important: important, Info: t.info})
	}
	t.Bursts++
	if b.Lost {
		// A fade: the call stays open for the fade tolerance (Tick ends it if nothing comes back)
		if t.open && t.FadeTolerance == 0 {
			end()
		}
		t.data.Abort()
		return evs
	}
	t.lastAt = b.At
	dataSync := b.Control&0x40 != 0
	dt := b.Control & 0x0F
	switch {
	case dataSync && dt == dmr.TypeVoiceLC:
		lc, _ := dmr.FullLC(b.Data, dmr.MaskVoiceHeader) // the radio sends only headers that decoded
		if lc.FLCO != 0 && lc.FLCO != 3 {
			return evs
		}
		if t.open && (lc.Src != t.info.Src || lc.Dst != t.info.Dst) && t.info.Src != 0 {
			end()
		}
		if !t.open {
			t.start(b.At)
			t.setLC(lc)
			evs = append(evs, Event{Started: true, Info: t.info})
		} else {
			t.setLC(lc)
		}
	case dataSync && dt == dmr.TypePIHeader:
		t.info.Encrypted = true
	case dataSync && dt == dmr.TypeTerminator:
		if t.open && t.info.Src == 0 {
			if lc, _ := dmr.FullLC(b.Data, dmr.MaskTerminator); lc.FLCO == 0 || lc.FLCO == 3 {
				t.setLC(lc)
			}
		}
		end()
	case dataSync && dt == dmr.TypeCSBK:
		c := dmr.ParseCSBK(b.Data)
		if !c.CRCOK {
			note(false, "CSBK with a bad CRC (damaged)")
			break
		}
		text, important := c.Describe()
		note(important, "%s", text)
	case dataSync && dt == dmr.TypeDataHeader:
		p, why := t.data.Header(b.Data)
		if why != "" {
			note(false, "%s", why)
		}
		if p != nil {
			evs = append(evs, packetEvent(p, t.info))
		}
	case dataSync && (dt == dmr.TypeRate12 || dt == dmr.TypeRate34 || dt == dmr.TypeRate1):
		if p, why := t.data.Block(dt, b.Data); p != nil || why != "" {
			if why != "" {
				note(false, "%s", why)
			} else {
				evs = append(evs, packetEvent(p, t.info))
			}
		}
	case dataSync && (dt == dmr.TypeMBCHeader || dt == dmr.TypeMBCCont):
		note(false, "%s (multi-block control)", dmr.TypeName(dt))
	case b.IsVoice():
		if !t.open { // late entry, or voice resuming after the call was given up
			t.start(b.At)
			evs = append(evs, Event{Started: true, Info: t.info})
		}
		var pcm []int16
		if !t.voiceAt.IsZero() {
			if gap := b.At.Sub(t.voiceAt); gap > burstTime*3/2 {
				// bursts lost in a fade: keep the recording's timing with silence
				missing := int((gap+burstTime/2)/burstTime) - 1
				if max := int(t.FadeTolerance / burstTime); missing > max {
					missing = max
				}
				if missing > 0 {
					pcm = make([]int16, missing*480)
					t.info.Fades++
					t.info.LostBursts += missing
					t.dec.Reset() // start the voice afresh rather than stretch the last sound over the gap
				}
			}
		}
		t.voiceAt = b.At
		t.embedded(b, &evs)
		voice := make([]int16, 480)
		if !t.info.Encrypted {
			for i, f := range dmr.VoiceFrames(b.Data) {
				t.dec.DecodeDMR(f, voice[i*160:(i+1)*160])
				if t.dec.Errs2 > 3 {
					t.BadFrames++
					t.info.BadFrames++
				}
			}
		}
		evs = append(evs, Event{Audio: append(pcm, voice...), Info: t.info})
	}
	return evs
}

func packetEvent(p *dmr.Packet, call radio.CallInfo) Event {
	to := target(p.Group, p.Dst)
	if !p.Complete {
		return Event{Notice: fmt.Sprintf("data %d -> %s (%s): damaged, %s", p.Src, to, dmr.TypeName(p.DataType), p.Problem),
			Important: true, Info: call}
	}
	m := p.Decode()
	switch m.Kind {
	case "text":
		return Event{Notice: fmt.Sprintf("text message %d -> %s: \"%s\"", p.Src, to, m.Text), Important: true, Info: call}
	case "ack", "registration":
		return Event{Notice: fmt.Sprintf("%d -> %s: %s", p.Src, to, m.Text), Important: false, Info: call}
	}
	return Event{Notice: fmt.Sprintf("%d -> %s: %s", p.Src, to, m.Text), Important: true, Info: call}
}

func (t *Tracker) embedded(b Burst, evs *[]Event) {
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
		if !ok || lc.Raw == ([9]byte{}) { // all zero: no embedded data in this superframe
			return
		}
		switch {
		case lc.FLCO == 0 || lc.FLCO == 3:
			if t.info.Src == 0 && t.info.Dst == 0 {
				t.setLC(lc)
			} else if lc.Src != 0 && lc.Dst != 0 && (lc.Src != t.info.Src || lc.Dst != t.info.Dst) {
				// voice that resumed after a fade belongs to another call: split
				prev := t.info
				*evs = append(*evs, Event{Ended: true, Info: prev})
				t.start(b.At)
				t.setLC(lc)
				t.voiceAt = b.At
				*evs = append(*evs, Event{Started: true, Info: t.info})
			}
			t.info.Encrypted = t.info.Encrypted || lc.Encrypted
		case lc.FLCO == 8:
			if lat, lon, ok := dmr.GPSInfo(lc); ok {
				t.info.GPSLat, t.info.GPSLon = fmt.Sprintf("%.5f", lat), fmt.Sprintf("%.5f", lon)
				*evs = append(*evs, Event{Notice: fmt.Sprintf("GPS from %d: %.5f, %.5f", t.info.Src, lat, lon),
					Important: true, Info: t.info})
			}
		case t.alias.Add(lc):
			if a := t.alias.Text(); a != "" {
				t.info.Alias = a
			}
		}
	}
}

// Tick ends a call that has been silent longer than the fade tolerance (or 500 ms with no tolerance).
func (t *Tracker) Tick(now time.Time) []Event {
	wait := t.FadeTolerance
	if wait < 500*time.Millisecond {
		wait = 500 * time.Millisecond
	}
	if t.open && now.Sub(t.lastAt) > wait {
		t.open = false
		return []Event{{Ended: true, Info: t.info}}
	}
	return nil
}

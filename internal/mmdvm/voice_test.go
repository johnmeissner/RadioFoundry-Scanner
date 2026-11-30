package mmdvm

import (
	"testing"
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/ambe"
	"github.com/johnmeissner/radiofoundry-scanner/internal/dmr"
)

func lc(src, dst uint32, group bool) [9]byte {
	var b [9]byte
	if !group {
		b[0] = 3
	}
	b[3], b[4], b[5] = byte(dst>>16), byte(dst>>8), byte(dst)
	b[6], b[7], b[8] = byte(src>>16), byte(src>>8), byte(src)
	return b
}

type feeder struct {
	tr  *Tracker
	now time.Time
	evs []Event
}

func (f *feeder) burst(control byte, data []byte) {
	f.now = f.now.Add(60 * time.Millisecond)
	f.evs = append(f.evs, f.tr.Burst(Burst{Slot: 2, Control: control, Data: data, At: f.now})...)
}

func (f *feeder) header(l [9]byte) {
	b := make([]byte, 33)
	dmr.EncodeFullLC(b, l, dmr.MaskVoiceHeader)
	f.burst(0x41, b)
}

func (f *feeder) term(l [9]byte) {
	b := make([]byte, 33)
	dmr.EncodeFullLC(b, l, dmr.MaskTerminator)
	f.burst(0x42, b)
}

func (f *feeder) superframes(n int, embs [][9]byte) {
	voice := ambe.EncodeDMR(ambe.Params([9]int{40, 0, 18, 100, 40, 10, 5, 5, 3}))
	for sf := 0; sf < n; sf++ {
		var emb []byte
		if len(embs) > 0 {
			emb = dmr.EncodeEmbeddedLC(embs[sf%len(embs)])
		}
		for pos := 0; pos < 6; pos++ {
			bits := make([]byte, 264)
			copy(bits[0:72], voice)
			copy(bits[72:108], voice[:36])
			copy(bits[156:192], voice[36:])
			copy(bits[192:], voice)
			b := dmr.Pack(bits)
			c := byte(0x20)
			if pos > 0 {
				c = byte(pos)
				if emb != nil && pos <= 4 {
					dmr.PutEmbeddedFragment(b, emb[32*(pos-1):32*pos])
				}
			}
			f.burst(c, b)
		}
	}
}

func (f *feeder) summary() (starts, ends, audio int, last Event) {
	for _, e := range f.evs {
		if e.Started {
			starts++
		}
		if e.Ended {
			ends++
			last = e
		}
		if e.Audio != nil {
			audio += len(e.Audio)
		}
	}
	return
}

func TestTrackerCallWithAlias(t *testing.T) {
	f := &feeder{tr: NewTracker(), now: time.Unix(1e9, 0)}
	l := lc(3123456, 3100, true)
	f.header(l)
	f.header(l)
	f.superframes(6, append([][9]byte{l}, dmr.EncodeAlias7("N0CALL Joe")...))
	f.term(l)
	starts, ends, audio, last := f.summary()
	if starts != 1 || ends != 1 {
		t.Fatalf("starts %d ends %d", starts, ends)
	}
	if audio != 36*480 {
		t.Fatalf("audio samples %d, want %d", audio, 36*480)
	}
	if last.Info.Src != 3123456 || last.Info.Dst != 3100 || !last.Info.Group || last.Info.Alias != "N0CALL Joe" {
		t.Fatalf("%+v", last.Info)
	}
	// the decoded voice isn't silence
	peak := 0
	for _, e := range f.evs {
		for _, s := range e.Audio {
			if int(s) > peak {
				peak = int(s)
			}
		}
	}
	if peak < 1000 {
		t.Fatalf("decoded voice peak %d", peak)
	}
}

func TestTrackerLateEntryAndNewCall(t *testing.T) {
	f := &feeder{tr: NewTracker(), now: time.Unix(1e9, 0)}
	a := lc(3333333, 3100, true)
	f.superframes(2, [][9]byte{a}) // no header: IDs from the embedded LC
	b := lc(3222222, 91, true)
	f.header(b) // a different call starts without a terminator in between
	f.superframes(1, nil)
	f.term(b)
	var ended []Event
	for _, e := range f.evs {
		if e.Ended {
			ended = append(ended, e)
		}
	}
	if len(ended) != 2 {
		t.Fatalf("calls ended %d, want 2", len(ended))
	}
	if ended[0].Info.Src != 3333333 || ended[0].Info.Dst != 3100 {
		t.Fatalf("late entry: %+v", ended[0].Info)
	}
	if ended[1].Info.Src != 3222222 || ended[1].Info.Dst != 91 {
		t.Fatalf("second call: %+v", ended[1].Info)
	}
}

func TestTrackerEncryptedAndTimeout(t *testing.T) {
	f := &feeder{tr: NewTracker(), now: time.Unix(1e9, 0)}
	l := lc(1, 9, true)
	f.header(l)
	f.burst(0x40, make([]byte, 33)) // PI header
	f.superframes(1, nil)
	for _, e := range f.evs {
		for _, s := range e.Audio {
			if s != 0 {
				t.Fatal("encrypted voice was decoded")
			}
		}
	}
	if evs := f.tr.Tick(f.now.Add(time.Second)); len(evs) != 0 { // within the fade tolerance: still open
		t.Fatalf("ended during a fade: %+v", evs)
	}
	evs := f.tr.Tick(f.now.Add(3 * time.Second)) // bursts stopped: no terminator
	if len(evs) != 1 || !evs[0].Ended || !evs[0].Info.Encrypted {
		t.Fatalf("%+v", evs)
	}
}

func TestParseSplitsStreams(t *testing.T) {
	s := &Session{bursts: make(chan Burst, 8), acks: make(chan [2]byte, 4), version: make(chan string, 1),
		dlReply: make(chan debuglinkFrame, 4)}
	stream := append(Encode(CmdACK, CmdSetFreq), debuglinkEncode(0x9F, 7, []byte{0, 'N', 0xE0, 0, 0, 0, 1, 'J', 'o'})...)
	stream = append(stream, Encode(CmdDMRData2, append([]byte{0x41}, make([]byte, 35)...)...)...)
	stream = append(stream, 0x55, 0x13) // junk
	stream = append(stream, Encode(CmdDMRLost2)...)
	for len(stream) > 0 {
		n := s.parse(stream)
		if n == 0 {
			t.Fatal("stuck")
		}
		stream = stream[n:]
	}
	if a := <-s.acks; a[0] != CmdSetFreq || a[1] != 0 {
		t.Fatalf("ack %v", a)
	}
	if f := <-s.dlReply; f.Seq != 7 || string(f.Payload[7:]) != "Jo" {
		t.Fatalf("debug reply %+v", f)
	}
	if b := <-s.bursts; b.Control != 0x41 || len(b.Data) != 33 || b.RSSI != 0 {
		t.Fatalf("burst %+v", b)
	}
	if b := <-s.bursts; !b.Lost {
		t.Fatalf("lost %+v", b)
	}
}

func TestFadeBridged(t *testing.T) {
	f := &feeder{tr: NewTracker(), now: time.Unix(1e9, 0)}
	l := lc(3123456, 3100, true)
	f.header(l)
	f.superframes(2, [][9]byte{l})
	// the signal drops: the radio reports DMR_LOST, then voice comes back 1.2 s after the last burst
	f.now = f.now.Add(500 * time.Millisecond)
	f.evs = append(f.evs, f.tr.Burst(Burst{Lost: true, At: f.now})...)
	f.now = f.now.Add(640 * time.Millisecond)
	f.superframes(2, [][9]byte{l})
	f.term(l)
	starts, ends, audio, last := f.summary()
	if starts != 1 || ends != 1 {
		t.Fatalf("starts %d ends %d: the fade split the call", starts, ends)
	}
	if last.Info.Fades != 1 || last.Info.LostBursts < 18 || last.Info.LostBursts > 20 {
		t.Fatalf("fades %d lost %d", last.Info.Fades, last.Info.LostBursts)
	}
	// 24 voice bursts plus the bridged gap, so the recording keeps real time
	if want := (24 + last.Info.LostBursts) * 480; audio != want {
		t.Fatalf("audio %d samples, want %d", audio, want)
	}
}

func TestNoToleranceEndsAtLoss(t *testing.T) {
	f := &feeder{tr: NewTracker(), now: time.Unix(1e9, 0)}
	f.tr.FadeTolerance = 0
	l := lc(1, 2, true)
	f.header(l)
	f.superframes(1, nil)
	f.evs = append(f.evs, f.tr.Burst(Burst{Lost: true, At: f.now})...)
	if _, ends, _, _ := f.summary(); ends != 1 {
		t.Fatalf("ends %d", ends)
	}
}

func TestDataNotices(t *testing.T) {
	tr := NewTracker()
	now := time.Unix(1e9, 0)
	var notes []string
	feed := func(frames []dmr.Frame) {
		for _, fr := range frames {
			now = now.Add(60 * time.Millisecond)
			for _, e := range tr.Burst(Burst{Slot: 2, Control: 0x40 | fr.Type, Data: fr.Burst, At: now}) {
				if e.Notice != "" && e.Important {
					notes = append(notes, e.Notice)
				}
			}
		}
	}
	feed([]dmr.Frame{dmr.BuildCSBK(dmr.CSBKOPreamble, 0, 0, 3, 3987654, 3123456)})
	feed(dmr.BuildPacket(dmr.DPFUnconfirmed, dmr.SAPIP, false, 3987654, 3123456, dmr.IPText(3987654, 3123456, "hi Joe"), dmr.TypeRate12))
	feed([]dmr.Frame{dmr.BuildCSBK(dmr.CSBKOCallAlert, dmr.FIDMotorola, 0, 0, 3987654, 3123456)})
	want := []string{`text message 3123456 -> 3987654: "hi Joe"`, "call alert: 3123456 calls 3987654"}
	if len(notes) != 2 || notes[0] != want[0] || notes[1] != want[1] {
		t.Fatalf("notices %q", notes)
	}
}

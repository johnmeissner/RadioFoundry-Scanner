package recorder

import (
	"testing"
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/radio"
)

func block(v int16) []int16 {
	b := make([]int16, 160)
	for i := range b {
		b[i] = v
	}
	return b
}

type rig struct {
	a     *Assembler
	now   time.Time
	calls []*Call
}

func newRig(opt Options) *rig {
	r := &rig{now: time.Unix(1_700_000_000, 0)}
	r.a = New(opt, func(c *Call) { r.calls = append(r.calls, c) })
	return r
}

// run feeds n 20 ms blocks, active or not, with the status.
func (r *rig) run(n int, active bool, st radio.Status) {
	for i := 0; i < n; i++ {
		r.now = r.now.Add(20 * time.Millisecond)
		r.a.Status(st)
		r.a.Audio(block(1000), active, r.now)
		r.a.Tick(r.now)
	}
}

func (r *rig) idle(d time.Duration, st radio.Status) {
	end := r.now.Add(d)
	for r.now.Before(end) {
		r.now = r.now.Add(50 * time.Millisecond)
		r.a.Status(st)
		r.a.Tick(r.now)
	}
}

func dmr(src, dst uint32, group bool) radio.Status {
	return radio.Status{State: "rx", Mode: "dmr", RxHz: 441_000_000,
		Call: radio.CallInfo{Src: src, Dst: dst, Group: group, Alias: "N0CALL"}}
}

func TestOneDMRCall(t *testing.T) {
	r := newRig(DefaultOptions())
	r.run(100, true, dmr(3123456, 3100, true)) // 2 s
	r.idle(2*time.Second, radio.Status{State: "idle", Mode: "dmr"})
	if len(r.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(r.calls))
	}
	c := r.calls[0]
	if c.Meta.Src != 3123456 || c.Meta.Dst != 3100 || !c.Meta.Group || c.Meta.Alias != "N0CALL" {
		t.Fatalf("meta = %+v", c.Meta)
	}
	if c.Dur < 1900*time.Millisecond || c.Dur > 2100*time.Millisecond {
		t.Fatalf("duration = %v", c.Dur)
	}
	if c.Meta.RxHz != 441_000_000 {
		t.Fatalf("rx hz = %d", c.Meta.RxHz)
	}
}

func TestShortGapSameCallMerges(t *testing.T) {
	r := newRig(DefaultOptions())
	st := dmr(1, 9, true)
	r.run(50, true, st)
	r.run(10, false, st) // 200 ms gap < hang time
	r.run(50, true, st)
	r.idle(2*time.Second, radio.Status{State: "idle", Mode: "dmr"})
	if len(r.calls) != 1 {
		t.Fatalf("calls = %d, want 1 (gap shorter than the hang time)", len(r.calls))
	}
	if r.calls[0].Dur < 2100*time.Millisecond {
		t.Fatalf("merged call lost the gap audio: %v", r.calls[0].Dur)
	}
}

func TestLongGapSplits(t *testing.T) {
	r := newRig(DefaultOptions())
	st := dmr(1, 9, true)
	r.run(50, true, st)
	r.idle(1500*time.Millisecond, st) // no audio at all for 1.5 s (USRP stops sending)
	r.run(50, true, st)
	r.idle(2*time.Second, radio.Status{State: "idle", Mode: "dmr"})
	if len(r.calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(r.calls))
	}
}

func TestNewTalkerSplitsImmediately(t *testing.T) {
	r := newRig(DefaultOptions())
	r.run(50, true, dmr(1, 9, true))
	r.run(5, false, dmr(1, 9, true))
	r.run(50, true, dmr(2, 9, true)) // someone else keys up during the hang time
	r.idle(2*time.Second, radio.Status{State: "idle", Mode: "dmr"})
	if len(r.calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(r.calls))
	}
	if r.calls[0].Meta.Src != 1 || r.calls[1].Meta.Src != 2 {
		t.Fatalf("sources = %d, %d", r.calls[0].Meta.Src, r.calls[1].Meta.Src)
	}
}

func TestTooShortDropped(t *testing.T) {
	r := newRig(DefaultOptions())
	r.run(10, true, dmr(1, 9, true)) // 200 ms
	r.idle(2*time.Second, radio.Status{State: "idle"})
	if len(r.calls) != 0 {
		t.Fatalf("a 200 ms call was kept")
	}
}

func TestLateEntryFilledFromLast(t *testing.T) {
	r := newRig(DefaultOptions())
	// The radio never decoded the header during the call (late entry): no IDs live.
	st := radio.Status{State: "rx", Mode: "dmr", LastMs: 1000}
	r.run(60, true, st)
	// After the call the radio's last-call record has it.
	after := radio.Status{State: "idle", Mode: "dmr", LastMs: 5000,
		Last: radio.CallInfo{Src: 77, Dst: 3100, Group: true, SrcName: "Bob"}}
	r.idle(2*time.Second, after)
	if len(r.calls) != 1 {
		t.Fatalf("calls = %d", len(r.calls))
	}
	if m := r.calls[0].Meta; m.Src != 77 || m.Dst != 3100 || !m.Group || m.SrcName != "Bob" {
		t.Fatalf("meta = %+v", m)
	}
}

func TestStaleLastNotUsed(t *testing.T) {
	r := newRig(DefaultOptions())
	old := radio.CallInfo{Src: 5, Dst: 6, Group: true}
	st := radio.Status{State: "rx", Mode: "dmr", LastMs: 1000, Last: old}
	r.run(60, true, st)
	r.idle(2*time.Second, radio.Status{State: "idle", Mode: "dmr", LastMs: 1000, Last: old})
	if m := r.calls[0].Meta; m.Src != 0 || m.Dst != 0 {
		t.Fatalf("a previous call's IDs were attached: %+v", m)
	}
}

func TestPreRoll(t *testing.T) {
	opt := DefaultOptions()
	opt.PreRoll = 400 * time.Millisecond
	r := newRig(opt)
	r.run(50, false, radio.Status{State: "idle", Mode: "fm"})
	r.run(50, true, radio.Status{State: "rx", Mode: "fm", ChannelName: "Ch 1", ChannelNumber: 1})
	r.idle(2*time.Second, radio.Status{State: "idle", Mode: "fm"})
	if len(r.calls) != 1 {
		t.Fatalf("calls = %d", len(r.calls))
	}
	if d := r.calls[0].Dur; d < 1350*time.Millisecond || d > 1450*time.Millisecond {
		t.Fatalf("duration with 400 ms pre-roll = %v, want ~1.4 s", d)
	}
	if r.calls[0].Meta.ChannelNumber != 1 {
		t.Fatalf("channel = %d", r.calls[0].Meta.ChannelNumber)
	}
}

func TestMaxDurationSplits(t *testing.T) {
	opt := DefaultOptions()
	opt.MaxDuration = 2 * time.Second
	r := newRig(opt)
	r.run(250, true, dmr(1, 2, true)) // 5 s
	r.idle(2*time.Second, radio.Status{State: "idle"})
	if len(r.calls) != 3 {
		t.Fatalf("calls = %d, want 3 (2 s + 2 s + 1 s)", len(r.calls))
	}
}

func TestStaleSnapshotAtStartReplaced(t *testing.T) {
	r := newRig(DefaultOptions())
	stale := radio.Status{State: "idle", Mode: "dmr", ChannelName: "BM 3100", ChannelNumber: 3, RxHz: 441_000_000}
	// USRP audio arrives before the next poll sees the FM call
	r.a.Status(stale)
	for i := 0; i < 5; i++ {
		r.now = r.now.Add(20 * time.Millisecond)
		r.a.Audio(block(1000), true, r.now)
	}
	r.run(80, true, radio.Status{State: "rx", Mode: "fm", ChannelName: "Fire Disp", ChannelNumber: 12, RxHz: 154_400_000})
	r.idle(2*time.Second, radio.Status{State: "idle", Mode: "fm"})
	if len(r.calls) != 1 {
		t.Fatalf("calls = %d", len(r.calls))
	}
	if m := r.calls[0].Meta; m.Mode != "fm" || m.ChannelNumber != 12 || m.RxHz != 154_400_000 {
		t.Fatalf("meta = %+v", m)
	}
}

func TestDMRFadeBridgedWithSilence(t *testing.T) {
	opt := DefaultOptions()
	opt.FadeTolerance = 2 * time.Second
	r := newRig(opt)
	st := dmr(1, 9, true)
	r.run(50, true, st)               // 1 s
	r.idle(1200*time.Millisecond, st) // no audio at all for 1.2 s (the radio's fade)
	r.run(50, true, st)               // 1 s
	r.idle(3*time.Second, radio.Status{State: "idle", Mode: "dmr"})
	if len(r.calls) != 1 {
		t.Fatalf("calls = %d, want 1 (the fade is shorter than the tolerance)", len(r.calls))
	}
	if d := r.calls[0].Dur; d < 3100*time.Millisecond || d > 3300*time.Millisecond {
		t.Fatalf("duration %v, want ~3.2 s (the gap kept as silence)", d)
	}
	opt.NoGapFill = true
	r = newRig(opt)
	r.run(50, true, st)
	r.idle(1200*time.Millisecond, st)
	r.run(50, true, st)
	r.idle(3*time.Second, radio.Status{State: "idle", Mode: "dmr"})
	if d := r.calls[0].Dur; d > 2100*time.Millisecond {
		t.Fatalf("with NoGapFill the recorder added silence: %v", d)
	}
}

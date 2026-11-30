// Package recorder cuts the radio's audio into calls and attaches each call's metadata.
//
// Audio arrives as blocks marked active or not: in network mode "active" is the USRP keyup flag (the radio
// sends frames only while its receiver is active), in serial mode it's the debug link's state=rx, and the
// sound card's audio is buffered so the first moments of a call (before the next poll saw it) are kept.
package recorder

import (
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/radio"
)

// Options tune the cutting.
type Options struct {
	SampleRate  int
	PreRoll     time.Duration // audio kept from before the call was seen (serial mode)
	HangTime    time.Duration // a gap shorter than this, with the same caller and target, continues the call
	MinDuration time.Duration // shorter calls are dropped
	MaxDuration time.Duration // longer calls are split
	Settle      time.Duration // after a call ends, wait this long for the radio's "last call" record
	// FadeTolerance: a DMR call whose audio stops and comes back from the same caller to the same target within
	// this long is one call, the gap filled with silence (0: the hang time only).
	FadeTolerance time.Duration
	// NoGapFill: the source fills gaps itself (the hotspot call tracker does), so don't add silence for them.
	NoGapFill bool
}

// DefaultOptions are sensible for both modes.
func DefaultOptions() Options {
	return Options{SampleRate: 8000, PreRoll: 400 * time.Millisecond, HangTime: 700 * time.Millisecond,
		MinDuration: 500 * time.Millisecond, MaxDuration: 5 * time.Minute, Settle: 600 * time.Millisecond}
}

// Meta is what's known about a call.
type Meta struct {
	Mode          string `json:"mode"`
	RxHz          uint64 `json:"rxHz"`
	ChannelName   string `json:"channelName"`
	ChannelNumber int    `json:"channelNumber"`
	ZoneName      string `json:"zoneName"`
	ColorCode     string `json:"colorCode,omitempty"`
	Timeslot      string `json:"timeslot,omitempty"`
	radio.CallInfo
}

// Call is one finished call.
type Call struct {
	lastMs    uint32        // the radio's last.ms when the call started
	confirmed bool          // a snapshot taken while the radio was receiving has been merged
	Start     time.Time     `json:"start"`
	End       time.Time     `json:"end"`
	PCM       []int16       `json:"-"`
	Meta      Meta          `json:"meta"`
	Peak      int           `json:"peak"`
	Dur       time.Duration `json:"duration"`
}

// Assembler is not safe for concurrent use; feed it from one goroutine.
type Assembler struct {
	opt    Options
	out    func(*Call)
	status radio.Status

	pre []int16 // ring of recent inactive audio (serial pre-roll)

	open      bool
	cur       *Call
	lastAct   time.Time
	tail      []int16 // inactive audio after the call went quiet, kept if it resumes
	pending   []*Call
	pendingAt []time.Time
}

// New makes an assembler that hands finished calls to out.
func New(opt Options, out func(*Call)) *Assembler {
	if opt.SampleRate == 0 {
		opt.SampleRate = 8000
	}
	return &Assembler{opt: opt, out: out}
}

func (a *Assembler) samples(d time.Duration) int { return int(d.Seconds() * float64(a.opt.SampleRate)) }

// Active reports whether a call is being recorded.
func (a *Assembler) Active() bool { return a.open }

// Current returns the call in progress (nil if none). Don't keep it.
func (a *Assembler) Current() *Call { return a.cur }

// Status takes a radio snapshot.
func (a *Assembler) Status(st radio.Status) {
	a.status = st
	if a.open {
		// The audio can start before a poll sees the call: the first snapshot that shows the radio receiving
		// replaces what the start guessed from the snapshot before (mode, channel, frequency).
		first := !a.cur.confirmed && st.Receiving()
		if first {
			a.cur.confirmed = true
		}
		merge(&a.cur.Meta, st, first)
	}
	// Calls that ended: the radio moves the ended call to last.*: take what the live view missed.
	for _, c := range a.pending {
		if st.LastMs != c.lastMs {
			fillFromLast(&c.Meta, st.Last)
		}
	}
}

// Audio takes one block at time now.
func (a *Assembler) Audio(pcm []int16, active bool, now time.Time) {
	if active {
		if a.open && a.differs() {
			a.finish(now) // someone else, or another target: a new call
		}
		if !a.open {
			a.start(now)
		} else if len(a.tail) > 0 {
			a.cur.PCM = append(a.cur.PCM, a.tail...)
			a.tail = a.tail[:0]
		} else if gap := now.Sub(a.lastAct); gap > 100*time.Millisecond && !a.opt.NoGapFill {
			// audio stopped arriving (a fade): silence for the gap keeps the recording's timing
			a.cur.PCM = append(a.cur.PCM, make([]int16, a.samples(gap-20*time.Millisecond))...)
		}
		a.lastAct = now
		a.cur.PCM = append(a.cur.PCM, pcm...)
		a.cur.End = now
		if a.opt.MaxDuration > 0 && len(a.cur.PCM) >= a.samples(a.opt.MaxDuration) {
			a.finish(now)
		}
		return
	}
	if a.open {
		a.tail = append(a.tail, pcm...)
		if now.Sub(a.lastAct) >= a.hang() {
			a.finish(now)
		}
		return
	}
	// idle: keep the pre-roll ring
	if n := a.samples(a.opt.PreRoll); n > 0 {
		a.pre = append(a.pre, pcm...)
		if len(a.pre) > n {
			a.pre = a.pre[len(a.pre)-n:]
		}
	}
}

// Tick finishes a call whose audio stopped arriving altogether and releases settled calls.
func (a *Assembler) Tick(now time.Time) {
	if a.open && now.Sub(a.lastAct) >= a.hang() {
		a.finish(now)
	}
	for len(a.pending) > 0 && !now.Before(a.pendingAt[0]) {
		c := a.pending[0]
		a.pending, a.pendingAt = a.pending[1:], a.pendingAt[1:]
		a.out(c)
	}
}

// End finishes the call in progress now (the radio said it ended: a terminator).
func (a *Assembler) End(now time.Time) {
	if a.open {
		a.finish(now)
	}
}

// Flush finishes everything now (on disconnect).
func (a *Assembler) Flush() {
	if a.open {
		a.finish(time.Now())
	}
	for _, c := range a.pending {
		a.out(c)
	}
	a.pending, a.pendingAt = nil, nil
}

func (a *Assembler) start(now time.Time) {
	pre := time.Duration(float64(len(a.pre)) / float64(a.opt.SampleRate) * float64(time.Second))
	a.cur = &Call{Start: now.Add(-pre), End: now}
	a.cur.PCM = append(make([]int16, 0, a.opt.SampleRate*10), a.pre...)
	a.pre = a.pre[:0]
	a.tail = a.tail[:0]
	merge(&a.cur.Meta, a.status, true)
	a.cur.confirmed = a.status.Receiving()
	a.cur.lastMs = a.status.LastMs
	a.open = true
}

// hang is how long a quiet call stays open: the fade tolerance for a DMR call, else the hang time.
func (a *Assembler) hang() time.Duration {
	if a.cur != nil && a.cur.Meta.Mode == "dmr" && a.opt.FadeTolerance > a.opt.HangTime {
		return a.opt.FadeTolerance
	}
	return a.opt.HangTime
}

// differs reports the radio now hears another caller or target than the open call's.
func (a *Assembler) differs() bool {
	c, m := a.status.Call, a.cur.Meta
	if !c.Valid() || !m.Valid() {
		return false
	}
	return (c.Dst != 0 && m.Dst != 0 && c.Dst != m.Dst) || (c.Src != 0 && m.Src != 0 && c.Src != m.Src)
}

func (a *Assembler) finish(now time.Time) {
	c := a.cur
	a.open, a.cur = false, nil
	a.tail = a.tail[:0]
	c.Dur = time.Duration(float64(len(c.PCM)) / float64(a.opt.SampleRate) * float64(time.Second))
	if c.Dur < a.opt.MinDuration {
		return
	}
	for _, s := range c.PCM {
		v := int(s)
		if v < 0 {
			v = -v
		}
		if v > c.Peak {
			c.Peak = v
		}
	}
	a.pending = append(a.pending, c)
	a.pendingAt = append(a.pendingAt, now.Add(a.opt.Settle)) // time for the radio's last-call record
}

// merge copies the snapshot's facts into m without losing what an earlier snapshot knew.
func merge(m *Meta, st radio.Status, first bool) {
	if first {
		m.Mode, m.RxHz = st.Mode, st.RxHz
		m.ChannelName, m.ChannelNumber, m.ZoneName = st.ChannelName, st.ChannelNumber, st.ZoneName
		m.ColorCode, m.Timeslot = st.ColorCode, st.Timeslot
		if st.Mode != "dmr" && st.Mode != "p25" {
			m.CallInfo = radio.CallInfo{} // no IDs on FM
		}
	}
	if m.Mode == "" {
		m.Mode = st.Mode
	}
	if m.RxHz == 0 {
		m.RxHz = st.RxHz
	}
	if m.ChannelName == "" {
		m.ChannelName, m.ChannelNumber, m.ZoneName = st.ChannelName, st.ChannelNumber, st.ZoneName
	}
	if m.ColorCode == "" {
		m.ColorCode, m.Timeslot = st.ColorCode, st.Timeslot
	}
	c := st.Call
	if !c.Valid() {
		return
	}
	if (m.Dst != 0 && c.Dst != m.Dst) || (m.Src != 0 && c.Src != 0 && c.Src != m.Src) {
		return // another call: Audio will split
	}
	if c.Src != 0 {
		m.Src = c.Src
	}
	if c.Dst != 0 {
		m.Dst, m.Group, m.ToUs = c.Dst, c.Group, c.ToUs
	}
	m.Encrypted = m.Encrypted || c.Encrypted
	m.Emergency = m.Emergency || c.Emergency
	if c.SrcName != "" {
		m.SrcName = c.SrcName
	}
	if c.DstName != "" {
		m.DstName = c.DstName
	}
	if len(c.Alias) >= len(m.Alias) {
		m.Alias = c.Alias
	}
	if c.Fades > m.Fades {
		m.Fades = c.Fades
	}
	if c.LostBursts > m.LostBursts {
		m.LostBursts = c.LostBursts
	}
	if c.BadFrames > m.BadFrames {
		m.BadFrames = c.BadFrames
	}
	if c.RSSI != 0 && (m.RSSI == 0 || c.RSSI > m.RSSI) {
		m.RSSI = c.RSSI
	}
	if c.GPSLat != "" {
		m.GPSLat, m.GPSLon = c.GPSLat, c.GPSLon
	}
}

func fillFromLast(m *Meta, l radio.CallInfo) {
	if !l.Valid() || (m.Dst != 0 && l.Dst != m.Dst) || (m.Src != 0 && l.Src != m.Src) {
		return
	}
	if m.Mode != "" && m.Mode != "dmr" {
		return
	}
	if m.Src == 0 {
		m.Src = l.Src
	}
	if m.Dst == 0 {
		m.Dst, m.Group = l.Dst, l.Group
	}
	if m.SrcName == "" {
		m.SrcName = l.SrcName
	}
	if m.DstName == "" {
		m.DstName = l.DstName
	}
	m.Encrypted = m.Encrypted || l.Encrypted
	m.Emergency = m.Emergency || l.Emergency
}

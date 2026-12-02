package app

import (
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/config"
	"github.com/johnmeissner/radiofoundry-scanner/internal/debuglink"
	"github.com/johnmeissner/radiofoundry-scanner/internal/mmdvm"
	"github.com/johnmeissner/radiofoundry-scanner/internal/radio"
	"github.com/johnmeissner/radiofoundry-scanner/internal/recorder"
	"github.com/johnmeissner/radiofoundry-scanner/internal/transport"
	"github.com/johnmeissner/radiofoundry-scanner/internal/txguard"
)

// sessionMMDVM runs the radio as a receive-only MMDVM hotspot: it hands up the DMR bursts it hears, and this
// program decodes the voice (AMBE+2) itself. This works on radios without USB audio, such as the DM-32UV
// (programming cable, 115200 baud).
func (a *App) sessionMMDVM(stop chan struct{}, cfg config.Config) error {
	var (
		t   debuglink.Transport
		via string
	)
	if cfg.MMDVMVia == "network" {
		ip := cfg.RadioIP
		if ip == "" {
			var err error
			if ip, _, err = FindNetworkRadio(); err != nil {
				return err
			}
		}
		u, err := transport.OpenUDP(ip)
		if err != nil {
			return err
		}
		t, via = guardLog(a, txguard.Wrap(u)), "UDP "+ip
	} else {
		port := cfg.SerialPort
		if port == "" {
			var err error
			if port, err = FindSerialRadio(); err != nil {
				return err
			}
		}
		s, err := transport.OpenSerial(port)
		if err != nil {
			return err
		}
		t, via = guardLog(a, txguard.Wrap(s)), port
	}
	defer t.Close()

	// Before the hotspot starts: what radio, and its current channel (frequency and color code).
	dl := debuglink.NewClient(t)
	ver, err := dl.Version()
	if err != nil {
		return fmt.Errorf("%s: %w", via, err)
	}
	rxHz, cc := cfg.HotspotFreqHz, cfg.HotspotColorCode
	chName := "Hotspot"
	if rxHz == 0 || cc < 0 {
		_, core, err1 := dl.View(debuglink.SectionCore)
		_, ch, err2 := dl.View(debuglink.SectionChannel)
		if err1 != nil || err2 != nil {
			return fmt.Errorf("reading the radio's channel: %v %v (or set a hotspot frequency and color code)", err1, err2)
		}
		if rxHz == 0 {
			v, _ := strconv.ParseUint(firstNonEmpty(core["rx_hz"], ch["ch.rx_hz"]), 10, 32)
			rxHz = uint32(v)
		}
		if cc < 0 {
			v, err := strconv.Atoi(ch["ch.color_code"])
			if err != nil || v < 0 || v > 15 {
				v = 1
			}
			cc = v
		}
		if n := core["channel_name"]; n != "" && cfg.HotspotFreqHz == 0 {
			chName = n
		}
	}
	if rxHz == 0 {
		return fmt.Errorf("no frequency: the radio's channel has none; set one under Settings > Connection")
	}
	lock, err := engageLock(clientRequester(dl), cfg, a.Log)
	if err != nil {
		return err
	}

	hs, err := mmdvm.Start(t, mmdvm.Config{RxHz: rxHz, ColorCode: byte(cc)})
	if err != nil {
		return err
	}
	defer hs.Close()

	desc := fmt.Sprintf("MMDVM hotspot on %s, %.5f MHz CC%d", via, float64(rxHz)/1e6, cc)
	a.mu.Lock()
	a.link = LinkInfo{State: StateConnected, Mode: cfg.Mode, Via: desc, Version: ver, Since: time.Now(), TxLock: lock}
	a.req, a.guard = hs.Request, t.(*txguard.Transport)
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.req, a.guard = nil, nil
		a.mu.Unlock()
	}()
	lockCheck := time.NewTicker(5 * time.Second)
	defer lockCheck.Stop()
	a.Log.Infof("radio: %s: %s %s (%s)", desc, ver["board"], ver["release"]+" "+ver["git"], hs.Status().Version)

	// One receiver per slot when the firmware sends both slots up (TS1 as DMR_DATA1): two calls at once, each its own
	// recording. Otherwise the radio sends one call at a time, all as slot 2, and only rx[1] is used.
	both := hs.Status().BothSlots
	if both {
		a.Log.Infof("radio: both timeslots are received (TS1 and TS2 recorded separately)")
	} else {
		a.Log.Infof("radio: one call at a time from either timeslot (this firmware doesn't send the slots apart)")
	}
	type slotRx struct {
		tr   *mmdvm.Tracker
		asm  *recorder.Assembler
		open bool
		info radio.CallInfo
	}
	var rx [2]*slotRx
	for i := range rx {
		rx[i] = &slotRx{tr: mmdvm.NewTracker(), asm: recorder.New(recorderOptions(cfg), a.callFinished)}
		rx[i].tr.FadeTolerance = time.Duration(cfg.FadeToleranceMs) * time.Millisecond
		defer rx[i].asm.Flush()
	}
	slotIndex := func(slot int) int {
		if both && slot == 1 {
			return 0
		}
		return 1
	}
	seen := map[string]time.Time{} // the same notice within 10 s is logged once (senders repeat alerts and checks)
	names := newNameCache(hs, cfg.LookupNames)

	base := radio.Status{Mode: "dmr", RxHz: uint64(rxHz), ChannelName: chName, ZoneName: "Hotspot",
		ColorCode: strconv.Itoa(cc)}
	var lastMs uint32
	var last radio.CallInfo
	status := func(i int, now time.Time, open bool, info radio.CallInfo) radio.Status {
		st := base
		st.At = now
		st.State = "idle"
		if both {
			st.Timeslot = strconv.Itoa(i + 1)
		}
		if open {
			st.State = "rx"
			info.SrcName = names.get(info.Src)
			st.Call = info
		}
		st.Last, st.LastMs = last, lastMs
		return st
	}
	apply := func(i int, evs []mmdvm.Event, now time.Time) {
		r := rx[i]
		for _, ev := range evs {
			if ev.Notice != "" {
				if cfg.DMRLog == "all" || (cfg.DMRLog == "messages" && ev.Important) {
					notice := ev.Notice
					if both {
						notice = fmt.Sprintf("TS%d %s", i+1, notice)
					}
					if t, ok := seen[notice]; !ok || now.Sub(t) > 10*time.Second {
						a.Log.Infof("DMR: %s", notice)
					}
					seen[notice] = now
					if len(seen) > 200 {
						seen = map[string]time.Time{}
					}
				}
				continue
			}
			if ev.Ended {
				last = ev.Info
				last.SrcName = names.get(ev.Info.Src)
				lastMs = uint32(now.UnixMilli())
				r.open = false
				st := status(i, now, false, radio.CallInfo{})
				r.asm.Status(st)
				r.asm.End(now)
				// The dashboard shows the call still going on the other slot, if there is one
				if o := rx[1-i]; o.open {
					a.setStatus(status(1-i, now, true, o.info))
				} else {
					a.setStatus(st)
				}
				continue
			}
			if ev.Info.Src != 0 {
				names.want(ev.Info.Src)
			}
			r.open, r.info = true, ev.Info
			st := status(i, now, true, ev.Info)
			r.asm.Status(st)
			a.setStatus(st)
			if ev.Audio != nil {
				r.asm.Audio(ev.Audio, true, now)
				a.setLevel(ev.Audio)
			}
		}
	}

	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return nil
		case b := <-hs.Bursts():
			i := slotIndex(b.Slot)
			apply(i, rx[i].tr.Burst(b), b.At)
		case <-lockCheck.C:
			if core, err := viewOf(hs.Request, debuglink.SectionCore); err == nil {
				a.keepLocked(hs.Request, core["txlim"], cfg)
			}
		case now := <-tick.C:
			var bursts, bad uint64
			var cur *recorder.Call
			for i, r := range rx {
				apply(i, r.tr.Tick(now), now)
				r.asm.Tick(now)
				bursts += r.tr.Bursts
				bad += r.tr.BadFrames
				if c := r.asm.Current(); c != nil && (cur == nil || c.Start.After(cur.Start)) {
					cur = c
				}
			}
			if err := hs.Err(); err != nil {
				return err
			}
			st := hs.Status()
			a.mu.Lock()
			a.link.Polls = bursts
			a.link.AudioRx = bursts
			a.link.AudioLost = bad
			a.link.AudioAt = st.At
			if c := cur; c != nil {
				a.live = &LiveCall{Start: c.Start, Dur: now.Sub(c.Start), Meta: c.Meta}
			} else {
				a.live = nil
			}
			a.mu.Unlock()
		}
	}
}

func (a *App) setStatus(st radio.Status) {
	a.mu.Lock()
	a.status = st
	a.mu.Unlock()
}

// nameCache asks the radio's DMR ID database (debug link IDDB, 3.23) for callers' names, one at a time,
// between the hotspot's frames.
type nameCache struct {
	hs      *mmdvm.Session
	on      bool
	mu      sync.Mutex
	names   map[uint32]string
	pending map[uint32]bool
	queue   chan uint32
	seq     byte
}

func newNameCache(hs *mmdvm.Session, on bool) *nameCache {
	c := &nameCache{hs: hs, on: on, names: map[uint32]string{}, pending: map[uint32]bool{},
		queue: make(chan uint32, 64), seq: 0x20}
	if on {
		go c.loop()
	}
	return c
}

func (c *nameCache) get(id uint32) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.names[id]
}

func (c *nameCache) want(id uint32) {
	if !c.on || id == 0 {
		return
	}
	c.mu.Lock()
	_, known := c.names[id]
	busy := c.pending[id]
	if !known && !busy {
		c.pending[id] = true
	}
	c.mu.Unlock()
	if !known && !busy {
		select {
		case c.queue <- id:
		default:
		}
	}
}

func (c *nameCache) loop() {
	for id := range c.queue {
		c.seq++
		var req [4]byte
		binary.LittleEndian.PutUint32(req[:], id)
		r, err := c.hs.DebugRequest(debuglink.CmdIDDB, c.seq, req[:])
		name := ""
		if err == nil && len(r) >= 6 && r[5] != 0 {
			name = strings.TrimSpace(string(r[6:]))
		}
		c.mu.Lock()
		delete(c.pending, id)
		if err == nil {
			c.names[id] = name // "" = not in the database: don't ask again
		}
		c.mu.Unlock()
		if err != nil {
			time.Sleep(500 * time.Millisecond)
		}
	}
}

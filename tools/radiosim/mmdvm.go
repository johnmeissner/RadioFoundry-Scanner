package main

import (
	"encoding/binary"
	"log"
	"os"
	"sync"
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/ambe"
	"github.com/johnmeissner/radiofoundry-scanner/internal/debuglink"
	"github.com/johnmeissner/radiofoundry-scanner/internal/dmr"
)

// hotspotCall is one call the MMDVM script plays.
type hotspotCall struct {
	src, dst  uint32
	group     bool
	enc       bool
	alias     string
	pitch     int // AMBE b0
	superfr   int
	lateEntry bool
	fadeAfter int              // superframe after which the signal fades for about a second (0: none)
	gps       bool             // send a GPS Info embedded LC
	data      func(h *hotspot) // instead of voice: data or signaling
	slot      int              // 1 or 2 (0: 2)
	overlap   []hotspotCall    // instead of one call: these at once, each on its slot
}

var hotspotScript = []hotspotCall{
	{src: 3123456, dst: 3100, group: true, alias: "N0CALL Joe", pitch: 30, superfr: 6},
	{src: 3222222, dst: 91, group: true, alias: "KD9ABC Ann", pitch: 60, superfr: 4},
	{src: 3123456, dst: 3987654, group: false, pitch: 45, superfr: 3},
	{src: 3111111, dst: 9, group: true, enc: true, pitch: 20, superfr: 3},
	{src: 3333333, dst: 3100, group: true, pitch: 80, superfr: 4, lateEntry: true},
	{src: 3123456, dst: 3100, group: true, alias: "N0CALL Joe", pitch: 30, superfr: 6, fadeAfter: 2, gps: true},
	{data: func(h *hotspot) {
		h.sendData(dmr.BuildCSBK(dmr.CSBKOPreamble, 0, 0, 2, 3987654, 3123456))
		h.sendData(dmr.BuildPacket(dmr.DPFUnconfirmed, dmr.SAPIP, false, 3987654, 3123456,
			dmr.IPText(3987654, 3123456, "Net tonight at 8 on TG 3100"), dmr.TypeRate12)...)
	}},
	{data: func(h *hotspot) {
		h.sendData(dmr.BuildPacket(dmr.DPFConfirmed, dmr.SAPIP, false, 3123456, 3222222,
			dmr.TMSText(3123456, 3222222, "Copy, see you there"), dmr.TypeRate34)...)
	}},
	// A repeater busy on both slots: two calls heard at once
	{overlap: []hotspotCall{
		{src: 3123456, dst: 3100, group: true, alias: "N0CALL Joe", pitch: 30, superfr: 5, slot: 1},
		{src: 3222222, dst: 91, group: true, alias: "KD9ABC Ann", pitch: 70, superfr: 4, slot: 2},
	}},
	{data: func(h *hotspot) {
		h.sendData(dmr.BuildCSBK(dmr.CSBKOCallAlert, dmr.FIDMotorola, 0, 0, 3987654, 3123456))
		h.sendData(dmr.BuildCSBK(dmr.CSBKOEmergency, dmr.FIDETSI, 0, 0, 3100, 3111111))
	}},
}

// sendData sends data bursts, one every 60 ms.
func (h *hotspot) sendData(fs ...dmr.Frame) {
	for _, f := range fs {
		time.Sleep(60 * time.Millisecond)
		h.burst(2, 0x40|f.Type, f.Burst)
	}
}

var hotspotNames = map[uint32]string{3123456: "Joe Smith", 3222222: "Ann Jones"}

// hotspot imitates RadioFoundry's MMDVM modem on the host port (debug link answered between frames).
type hotspot struct {
	r      *radio
	write  func([]byte)
	mu     sync.Mutex
	inDMR  bool
	rxHz   uint32
	cc     byte
	frames int
	both   bool // the host asked for both slots (E0 04 D7 01)
}

func (h *hotspot) send(b []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.write(b)
}

func mm(cmd byte, p ...byte) []byte { return append([]byte{0xE0, byte(3 + len(p)), cmd}, p...) }

// feed parses what the host sent: MMDVM frames (E0) and debug link frames (A5 5A).
func (h *hotspot) feed(buf []byte) []byte {
	for len(buf) > 0 {
		switch {
		case buf[0] == 0xE0:
			if len(buf) < 3 || len(buf) < int(buf[1]) {
				return buf
			}
			l := int(buf[1])
			h.command(buf[2], buf[3:l])
			buf = buf[l:]
		case buf[0] == 0xA5:
			if len(buf) < 8 {
				return buf
			}
			n := int(binary.LittleEndian.Uint16(buf[4:]))
			if len(buf) < 8+n {
				return buf
			}
			var d debuglink.Decoder
			for _, f := range d.Feed(buf[:8+n]) {
				h.send(h.debug(f))
			}
			buf = buf[8+n:]
		default:
			buf = buf[1:]
		}
	}
	return buf
}

func (h *hotspot) debug(f debuglink.Frame) []byte {
	if f.Cmd == debuglink.CmdIDDB && len(f.Payload) == 4 {
		id := binary.LittleEndian.Uint32(f.Payload)
		name, found := hotspotNames[id]
		p := []byte{0, 'N', 0x10, 0x27, 0, 0, 0}
		if found {
			p[6] = 1
			p = append(p, name...)
		}
		log.Printf("IDDB %d -> %q", id, name)
		return debuglink.Encode(f.Cmd|0x80, f.Seq, p)
	}
	if f.Cmd == debuglink.CmdGetView && len(f.Payload) > 0 && f.Payload[0] == 1 {
		hdr := make([]byte, 5)
		return debuglink.Encode(f.Cmd|0x80, f.Seq, append(append([]byte{0}, hdr...),
			[]byte("section=channel\nch.name=BM 3100\nch.rx_hz=441000000\nch.mode=dmr\nch.color_code=1\nch.timeslot=2\n")...))
	}
	return h.r.answer(f)
}

func (h *hotspot) command(cmd byte, p []byte) {
	switch cmd {
	case 0x00:
		desc := "MMDVM RadioFoundry SIM-DM32 v26.11-sim"
		if os.Getenv("RADIOSIM_NO_SLOTS") == "" {
			desc += " SLOTS1" // the firmware can send both slots up
		}
		h.send(mm(0x00, append([]byte{1}, desc...)...))
	case 0x01:
		h.mu.Lock()
		state := byte(0)
		if h.inDMR {
			state = 2
		}
		h.mu.Unlock()
		h.send(mm(0x01, 0x02, state, 0, 0, 0, 16, 0, 0, 0, 0))
	case 0x04:
		if len(p) >= 9 {
			h.mu.Lock()
			h.rxHz = binary.LittleEndian.Uint32(p[1:])
			h.mu.Unlock()
			log.Printf("SET_FREQ rx %d tx %d", binary.LittleEndian.Uint32(p[1:]), binary.LittleEndian.Uint32(p[5:]))
		}
		h.send(mm(0x70, cmd))
	case 0x02:
		if len(p) >= 7 {
			h.mu.Lock()
			h.cc = p[6]
			h.mu.Unlock()
			log.Printf("SET_CONFIG flags %02X modes %02X cc %d", p[0], p[1], p[6])
		}
		h.send(mm(0x70, cmd))
	case 0x03:
		h.mu.Lock()
		h.inDMR = len(p) > 0 && p[0] == 2
		h.mu.Unlock()
		log.Printf("SET_MODE %v", p)
		h.send(mm(0x70, cmd))
	case 0xD7:
		if os.Getenv("RADIOSIM_NO_SLOTS") != "" {
			h.send(mm(0x7F, cmd, 1))
			return
		}
		if len(p) != 1 || p[0] > 1 {
			h.send(mm(0x7F, cmd, 4))
			return
		}
		h.mu.Lock()
		h.both = p[0] == 1
		h.mu.Unlock()
		log.Printf("both slots: %v", p[0] == 1)
		h.send(mm(0x70, cmd))
	case 0x18, 0x1A, 0x0A:
		log.Fatalf("FAIL: the scanner sent command %02X (it would make the radio transmit)", cmd)
	}
}

// slotCmd is the command a burst of the slot goes up with: DMR_DATA1 / DMR_LOST1 only after the host asked for both.
func (h *hotspot) slotCmd(slot int, data1, data2 byte) byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	if slot == 1 && h.both {
		return data1
	}
	return data2
}

func (h *hotspot) burst(slot int, control byte, data []byte) {
	p := append(append([]byte{control}, data...), 0x00, 0x60) // + RSSI, big endian
	h.send(mm(h.slotCmd(slot, 0x18, 0x1A), p...))
}

// play runs the hotspot script once the host has put the modem in DMR mode.
func (h *hotspot) play(once bool) {
	for {
		h.mu.Lock()
		ok := h.inDMR
		h.mu.Unlock()
		if ok {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(time.Second)
	for {
		for _, c := range hotspotScript {
			h.playCall(c)
			time.Sleep(2 * time.Second)
		}
		if once {
			log.Printf("script done")
			time.Sleep(3 * time.Second)
			return
		}
	}
}

func lcBytes(c hotspotCall) [9]byte {
	var lc [9]byte
	if !c.group {
		lc[0] = 3
	}
	if c.enc {
		lc[2] = 0x40
	}
	lc[3], lc[4], lc[5] = byte(c.dst>>16), byte(c.dst>>8), byte(c.dst)
	lc[6], lc[7], lc[8] = byte(c.src>>16), byte(c.src>>8), byte(c.src)
	return lc
}

func (h *hotspot) playCall(c hotspotCall) {
	if len(c.overlap) > 0 {
		var wg sync.WaitGroup
		for i, o := range c.overlap {
			wg.Add(1)
			go func(o hotspotCall, delay time.Duration) {
				defer wg.Done()
				time.Sleep(delay) // the two slots alternate on air, 30 ms apart
				h.playCall(o)
			}(o, time.Duration(i)*(30*time.Millisecond+500*time.Millisecond))
		}
		wg.Wait()
		return
	}
	slot := c.slot
	if slot == 0 {
		slot = 2
	}
	if c.data != nil {
		log.Printf("hotspot data")
		c.data(h)
		return
	}
	log.Printf("hotspot call TS%d: %d -> %d alias %q pitch %.0f Hz fade %v", slot, c.src, c.dst, c.alias, ambe.PitchHz(c.pitch), c.fadeAfter > 0)
	lc := lcBytes(c)
	t := time.NewTicker(60 * time.Millisecond)
	defer t.Stop()
	if !c.lateEntry {
		for i := 0; i < 3; i++ {
			<-t.C
			b := make([]byte, 33)
			dmr.EncodeFullLC(b, lc, dmr.MaskVoiceHeader)
			h.burst(slot, 0x41, b)
		}
		if c.enc {
			<-t.C
			h.burst(slot, 0x40, make([]byte, 33))
		}
	}
	// embedded LCs to rotate through: the call's LC, then the talker alias parts
	embs := [][9]byte{lc}
	if c.alias != "" {
		embs = append(embs, dmr.EncodeAlias7(c.alias)...)
	}
	if c.gps {
		embs = append(embs, dmr.EncodeGPSInfo(41.87811, -87.62980))
	}
	voice := ambe.EncodeDMR(ambe.Params([9]int{c.pitch, 0, 18, 100, 40, 10, 5, 5, 3}))
	for sf := 0; sf < c.superfr; sf++ {
		if c.fadeAfter > 0 && sf == c.fadeAfter {
			// the signal drops: nothing for 500 ms, the radio reports DMR_LOST, more silence, then voice again
			time.Sleep(500 * time.Millisecond)
			h.send(mm(h.slotCmd(slot, 0x19, 0x1B)))
			time.Sleep(600 * time.Millisecond)
		}
		emb := dmr.EncodeEmbeddedLC(embs[sf%len(embs)])
		for pos := 0; pos < 6; pos++ {
			<-t.C
			bits := make([]byte, 264)
			copy(bits[0:72], voice)
			copy(bits[72:108], voice[0:36])
			copy(bits[156:192], voice[36:72])
			copy(bits[192:264], voice)
			b := dmr.Pack(bits)
			control := byte(0x20)
			if pos > 0 {
				control = byte(pos)
				if pos <= 4 {
					dmr.PutEmbeddedFragment(b, emb[32*(pos-1):32*pos])
				}
			}
			h.burst(slot, control, b)
		}
	}
	<-t.C
	b := make([]byte, 33)
	dmr.EncodeFullLC(b, lc, dmr.MaskTerminator)
	h.burst(slot, 0x42, b)
}

func runHotspot(r *radio, write func([]byte), read func([]byte) (int, error), once bool) {
	h := &hotspot{r: r, write: write}
	go func() {
		var pending []byte
		buf := make([]byte, 2048)
		for {
			n, err := read(buf)
			if err != nil || n == 0 {
				time.Sleep(5 * time.Millisecond)
				continue
			}
			pending = h.feed(append(pending, buf[:n]...))
		}
	}()
	h.play(once)
}

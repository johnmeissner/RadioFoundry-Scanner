// radiosim imitates a RadioFoundry radio for testing RadioFoundry Scanner without hardware.
//
// Network mode (default): answers the debug link on UDP 3334 and sends USRP audio from UDP 34001 to
// the peer's port 32001 during calls, as a radio in USB network mode with CONFIG_NET_USRP does.
// Serial mode (-pty, Linux): serves the debug link on a pseudo-terminal and prints its path.
//
// It plays a fixed script: a DMR group call with a talker alias, an FM call, a DMR private call,
// an encrypted call and a late-entry call (IDs only known after it ends), then repeats.
package main

import (
	"encoding/binary"
	"flag"
	"fmt"
	"log"
	"math"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/debuglink"
	"github.com/johnmeissner/radiofoundry-scanner/internal/usrp"
)

type call struct {
	mode         string
	src, dst     uint32
	group        bool
	enc          bool
	srcName      string
	dstName      string
	alias        string
	ch           int
	chName       string
	hz           uint64
	dur          time.Duration
	tone         float64
	lateEntry    bool // IDs not shown while live, only in last.* afterwards
	usrpDisabled bool
}

var script = []call{
	{mode: "dmr", src: 3123456, dst: 3100, group: true, srcName: "Joe", dstName: "Statewide", alias: "N0CALL Joe",
		ch: 3, chName: "BM 3100", hz: 441_000_000, dur: 3 * time.Second, tone: 700},
	{mode: "fm", ch: 12, chName: "Fire Disp", hz: 154_400_000, dur: 2 * time.Second, tone: 1000},
	{mode: "dmr", src: 3123456, dst: 3987654, group: false, srcName: "Joe", ch: 3, chName: "BM 3100",
		hz: 441_000_000, dur: 2 * time.Second, tone: 500},
	{mode: "dmr", src: 3111111, dst: 9, group: true, enc: true, ch: 3, chName: "BM 3100", hz: 441_000_000,
		dur: 2 * time.Second, tone: 300},
	{mode: "dmr", src: 3222222, dst: 91, group: true, srcName: "Ann", dstName: "Worldwide", ch: 3,
		chName: "BM 3100", hz: 441_000_000, dur: 2500 * time.Millisecond, tone: 900, lateEntry: true},
}

type radio struct {
	txlim   string
	inhibit bool
	mu      sync.Mutex
	cur     *call
	last    *call
	lastMs  uint32
	boot    time.Time
	peer    *net.UDPAddr
	sent    uint64
}

func (r *radio) ms() uint32 { return uint32(time.Since(r.boot).Milliseconds()) }

func (r *radio) view(section byte) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var b strings.Builder
	kv := func(k string, v any) { fmt.Fprintf(&b, "%s=%v\n", k, v) }
	c := r.cur
	switch section {
	case 0:
		kv("section", "core")
		kv("view", 5)
		state, mode, ch, name, hz := "idle", "dmr", 3, "BM 3100", uint64(441_000_000)
		if c != nil {
			state, mode, ch, name, hz = "rx", c.mode, c.ch, c.chName, c.hz
		} else if r.last != nil {
			mode, ch, name, hz = r.last.mode, r.last.ch, r.last.chName, r.last.hz
		}
		kv("state", state)
		kv("mode", mode)
		kv("vfo", 0)
		kv("zone_name", "Home")
		kv("channel_number", ch)
		kv("channel_name", name)
		kv("rx_hz", hz)
		kv("rssi_dbm", -87)
		kv("txlim", orDefault(r.txlim, "off"))
		deny := "none"
		if r.inhibit {
			deny = "inhibit"
		}
		kv("tx_deny", deny)
		kv("hotspot", 0)
	case 2:
		kv("section", "dmr")
		kv("dmr.rx_cc", 1)
		kv("dmr.rx_ts", 2)
	case 3:
		kv("section", "dmr_call")
		info := func(p string, c *call) {
			if c == nil || c.mode != "dmr" {
				kv(p+".src", 0)
				kv(p+".dst", 0)
				return
			}
			kv(p+".src", c.src)
			kv(p+".dst", c.dst)
			kv(p+".group", b2i(c.group))
			kv(p+".encrypted", b2i(c.enc))
			kv(p+".emergency", 0)
			kv(p+".src_name", c.srcName)
			kv(p+".dst_name", c.dstName)
			kv(p+".gps_valid", 0)
		}
		if c != nil && c.lateEntry {
			info("call", nil)
		} else {
			info("call", c)
		}
		if c != nil && c.mode == "dmr" && !c.lateEntry {
			kv("call.alias", c.alias)
			kv("call.rssi_dbm", -85)
		}
		info("last", r.last)
		kv("last.ms", r.lastMs)
	case 7:
		kv("section", "features")
		kv("set.tx_inhibit", b2i(r.inhibit))
	case 18:
		kv("section", "usrp")
		kv("usrp.built", 1)
		kv("usrp.sent", r.sent)
	default:
		kv("section", "other")
	}
	return b.String()
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func b2i(v bool) int {
	if v {
		return 1
	}
	return 0
}

func (r *radio) answer(f debuglink.Frame) []byte {
	reply := func(payload ...[]byte) []byte {
		p := []byte{0}
		for _, x := range payload {
			p = append(p, x...)
		}
		return debuglink.Encode(f.Cmd|0x80, f.Seq, p)
	}
	switch f.Cmd {
	case debuglink.CmdVersion:
		return reply([]byte("proto=1\nview=5\ngit=sim00000\nrelease=v26.11-sim\nboard=SIM-1701\nfeatures=FM,DMR,USB,HOSTLINK,DEBUGLINK,NET_USRP\n"))
	case debuglink.CmdGetView:
		if len(f.Payload) < 1 {
			return debuglink.Encode(f.Cmd|0x80, f.Seq, []byte{2})
		}
		hdr := make([]byte, 5)
		binary.LittleEndian.PutUint32(hdr, r.ms())
		hdr[4] = f.Payload[0] + 1
		return reply(hdr, []byte(r.view(f.Payload[0])))
	case debuglink.CmdRadio:
		log.Printf("RADIO op %v", f.Payload)
		r.mu.Lock()
		defer r.mu.Unlock()
		p := f.Payload
		switch {
		case len(p) == 3 && p[0] == 35:
			r.txlim = map[bool]string{true: "block", false: "off"}[p[1]&1 == 1]
		case len(p) == 4 && p[0] == 24 && p[1] == 5:
			r.inhibit = p[2] == 1
		case len(p) >= 1 && p[0] == 25:
		default:
			return debuglink.Encode(f.Cmd|0x80, f.Seq, []byte{2})
		}
		return reply()
	}
	return debuglink.Encode(f.Cmd|0x80, f.Seq, []byte{1})
}

func (r *radio) runScript(audio func(keyup bool, pcm []int16)) {
	time.Sleep(3 * time.Second)
	for {
		for i := range script {
			c := script[i]
			log.Printf("call: %s %d -> %d %s (%s)", c.mode, c.src, c.dst, c.chName, c.dur)
			r.mu.Lock()
			r.cur = &c
			r.mu.Unlock()
			frames := int(c.dur / (20 * time.Millisecond))
			t := time.NewTicker(20 * time.Millisecond)
			for n := 0; n < frames; n++ {
				<-t.C
				pcm := make([]int16, usrp.Samples)
				for k := range pcm {
					s := float64(n*usrp.Samples + k)
					pcm[k] = int16(6000 * math.Sin(2*math.Pi*c.tone*s/8000))
				}
				if !c.enc {
					audio(true, pcm)
				} else {
					audio(true, make([]int16, usrp.Samples)) // muted: the radio plays nothing
				}
			}
			t.Stop()
			audio(false, make([]int16, usrp.Samples))
			r.mu.Lock()
			r.cur = nil
			if c.mode == "dmr" {
				r.last = &c
				r.lastMs = r.ms()
			}
			r.mu.Unlock()
			time.Sleep(2500 * time.Millisecond)
		}
	}
}

func main() {
	addr := flag.String("addr", "127.0.0.1", "address to answer on (network mode)")
	usePty := flag.Bool("pty", false, "serial mode: serve the debug link on a pseudo-terminal (Linux)")
	once := flag.Bool("once", false, "play the script once, then exit")
	forget := flag.Duration("forget-lock", 0, "clear the TX limit after this long, as a restart would")
	hot := flag.Bool("mmdvm", false, "be an MMDVM hotspot modem (with -pty: a DM-32UV on its programming cable)")
	flag.Parse()
	r := &radio{boot: time.Now()}
	if *forget > 0 {
		go func() {
			time.Sleep(*forget)
			r.mu.Lock()
			r.txlim = "off"
			r.mu.Unlock()
			log.Printf("TX limit cleared (simulated restart)")
		}()
	}

	if *hot {
		if *usePty {
			f, path, err := openPty()
			if err != nil {
				log.Fatal(err)
			}
			fmt.Println(path)
			os.Stdout.Sync()
			runHotspot(r, func(b []byte) { f.Write(b) }, f.Read, *once)
			return
		}
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(*addr), Port: debuglink.UDPPort})
		if err != nil {
			log.Fatal(err)
		}
		var peer *net.UDPAddr
		var pmu sync.Mutex
		log.Printf("hotspot sim on %s UDP %d", *addr, debuglink.UDPPort)
		runHotspot(r, func(b []byte) {
			pmu.Lock()
			p := peer
			pmu.Unlock()
			if p != nil {
				conn.WriteToUDP(b, p)
			}
		}, func(b []byte) (int, error) {
			n, src, err := conn.ReadFromUDP(b)
			if err == nil {
				pmu.Lock()
				peer = src
				pmu.Unlock()
			}
			return n, err
		}, *once)
		return
	}

	if *usePty {
		f, path, err := openPty()
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(path)
		os.Stdout.Sync()
		go func() {
			var d debuglink.Decoder
			buf := make([]byte, 1024)
			for {
				n, err := f.Read(buf)
				if err != nil {
					time.Sleep(10 * time.Millisecond)
					continue
				}
				for _, fr := range d.Feed(buf[:n]) {
					f.Write(r.answer(fr))
				}
			}
		}()
		go exitAfter(*once)
		r.runScript(func(bool, []int16) {})
		return
	}

	dl, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(*addr), Port: debuglink.UDPPort})
	if err != nil {
		log.Fatal(err)
	}
	au, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(*addr), Port: usrp.RadioPort})
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("radio sim on %s: debug link UDP %d, USRP from %d", *addr, debuglink.UDPPort, usrp.RadioPort)
	go func() { // debug link over UDP: replies to the address that last sent
		buf := make([]byte, 2048)
		var d debuglink.Decoder
		for {
			n, src, err := dl.ReadFromUDP(buf)
			if err != nil {
				continue
			}
			for _, fr := range d.Feed(buf[:n]) {
				dl.WriteToUDP(r.answer(fr), src)
			}
		}
	}()
	go func() { // USRP: learn the peer from any valid frame
		buf := make([]byte, 2048)
		for {
			n, src, err := au.ReadFromUDP(buf)
			if err != nil {
				continue
			}
			if f, ok := usrp.Parse(buf[:n]); ok {
				if f.Keyup {
					log.Fatalf("FAIL: the scanner sent keyup 1 (it would key the transmitter)")
				}
				r.mu.Lock()
				if r.peer == nil {
					log.Printf("USRP peer: %s", src.IP)
				}
				r.peer = &net.UDPAddr{IP: src.IP, Port: usrp.PeerPort}
				r.mu.Unlock()
			}
		}
	}()
	var seq uint32
	go exitAfter(*once)
	r.runScript(func(keyup bool, pcm []int16) {
		r.mu.Lock()
		p := r.peer
		r.mu.Unlock()
		if p == nil {
			p = &net.UDPAddr{IP: net.ParseIP(*addr), Port: usrp.PeerPort}
		}
		seq++
		au.WriteToUDP(usrp.Pack(seq, keyup, usrp.TypeVoice, pcm), p)
		r.mu.Lock()
		r.sent++
		r.mu.Unlock()
	})
}

func exitAfter(once bool) {
	if !once {
		return
	}
	total := 3 * time.Second
	for _, c := range script {
		total += c.dur + 2500*time.Millisecond
	}
	time.Sleep(total + time.Second)
	log.Printf("script done")
	os.Exit(0)
}

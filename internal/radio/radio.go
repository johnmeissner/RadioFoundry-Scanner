// Package radio polls a RadioFoundry radio's state over the debug link: whether the receiver is
// active, the channel and frequency, and the DMR (or P25) call being heard, with its source and
// destination IDs, names and talker alias.
package radio

import (
	"strconv"
	"strings"
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/debuglink"
)

// CallInfo is the metadata of one DMR or P25 call (view section dmr_call / p25).
type CallInfo struct {
	Src       uint32 `json:"src"`
	Dst       uint32 `json:"dst"`
	Group     bool   `json:"group"`
	ToUs      bool   `json:"toUs"`
	Encrypted bool   `json:"encrypted"`
	Emergency bool   `json:"emergency"`
	SrcName   string `json:"srcName,omitempty"`
	DstName   string `json:"dstName,omitempty"`
	Alias     string `json:"alias,omitempty"`
	RSSI      int    `json:"rssi"`
	GPSLat    string `json:"gpsLat,omitempty"`
	GPSLon    string `json:"gpsLon,omitempty"`

	// Reception quality (MMDVM hotspot mode): fades bridged, bursts missing in them, voice frames too damaged to
	// correct (concealed).
	Fades      int `json:"fades,omitempty"`
	LostBursts int `json:"lostBursts,omitempty"`
	BadFrames  int `json:"badFrames,omitempty"`
}

// Valid reports whether there's a call at all.
func (c CallInfo) Valid() bool { return c.Src != 0 || c.Dst != 0 }

// Status is one snapshot of the radio.
type Status struct {
	At            time.Time `json:"at"`
	State         string    `json:"state"` // idle, rx, tx, tx_denied
	Mode          string    `json:"mode"`  // fm, dmr, p25, nxdn
	RxHz          uint64    `json:"rxHz"`
	ChannelName   string    `json:"channelName"`
	ChannelNumber int       `json:"channelNumber"`
	ZoneName      string    `json:"zoneName"`
	VFO           bool      `json:"vfo"`
	RSSI          int       `json:"rssi"`
	ColorCode     string    `json:"colorCode,omitempty"`
	Timeslot      string    `json:"timeslot,omitempty"`
	Call          CallInfo  `json:"call"`
	Last          CallInfo  `json:"last"`
	LastMs        uint32    `json:"lastMs"` // when the radio recorded its last call (changes as each call ends)
	Hotspot       bool      `json:"hotspot"`
	TxLimit       string    `json:"txLimit"` // the radio's test TX limit: off, block, list
	TxDeny        string    `json:"txDeny"`  // why the radio would refuse to transmit now (none = it wouldn't)
}

// Receiving reports the receiver is active (squelch open or a call playing).
func (s Status) Receiving() bool { return s.State == "rx" }

// Poll reads the sections this program needs.
func Poll(c *debuglink.Client) (Status, error) {
	_, core, err := c.View(debuglink.SectionCore)
	if err != nil {
		return Status{}, err
	}
	st := Status{
		At:            time.Now(),
		State:         core["state"],
		Mode:          core["mode"],
		RxHz:          u64(core["rx_hz"]),
		ChannelName:   core["channel_name"],
		ChannelNumber: atoi(core["channel_number"]),
		ZoneName:      core["zone_name"],
		VFO:           core["vfo"] == "1",
		RSSI:          atoi(core["rssi_dbm"]),
		Hotspot:       core["hotspot"] == "1",
		TxLimit:       core["txlim"],
		TxDeny:        core["tx_deny"],
	}
	switch st.Mode {
	case "dmr":
		_, d, err := c.View(debuglink.SectionDMRCall)
		if err != nil {
			return st, err
		}
		st.Call = callFrom(d, "call.")
		st.Last = callFrom(d, "last.")
		st.LastMs = u32(d["last.ms"])
		if st.Call.RSSI == 0 {
			st.Call.RSSI = st.RSSI
		}
		if _, dm, err := c.View(debuglink.SectionDMR); err == nil {
			st.ColorCode, st.Timeslot = dm["dmr.rx_cc"], dm["dmr.rx_ts"]
		}
	case "p25":
		_, p, err := c.View(36)
		if err == nil {
			st.Call = CallInfo{
				Src:       u32(p["p25.src"]),
				Dst:       u32(p["p25.dst"]),
				Group:     p["p25.unit"] != "1",
				Encrypted: p["p25.enc"] == "1",
				RSSI:      st.RSSI,
			}
		}
	}
	return st, nil
}

func callFrom(kv map[string]string, p string) CallInfo {
	return CallInfo{
		Src:       u32(kv[p+"src"]),
		Dst:       u32(kv[p+"dst"]),
		Group:     kv[p+"group"] == "1",
		ToUs:      kv[p+"to_us"] == "1",
		Encrypted: kv[p+"encrypted"] == "1",
		Emergency: kv[p+"emergency"] == "1",
		SrcName:   clean(kv[p+"src_name"]),
		DstName:   clean(kv[p+"dst_name"]),
		Alias:     clean(kv[p+"alias"]),
		RSSI:      atoi(kv[p+"rssi_dbm"]),
		GPSLat:    gps(kv, p, "gps_lat"),
		GPSLon:    gps(kv, p, "gps_lon"),
	}
}

func gps(kv map[string]string, p, k string) string {
	if kv[p+"gps_valid"] != "1" {
		return ""
	}
	return kv[p+k]
}

func clean(s string) string {
	s = strings.TrimSpace(s)
	if s == "-" {
		return ""
	}
	return s
}

func atoi(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}

func u32(s string) uint32 {
	n, _ := strconv.ParseUint(strings.TrimSpace(s), 10, 32)
	return uint32(n)
}

func u64(s string) uint64 {
	n, _ := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
	return n
}

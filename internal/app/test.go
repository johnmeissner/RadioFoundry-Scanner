package app

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/audio"
	"github.com/johnmeissner/radiofoundry-scanner/internal/thinline"
	"github.com/johnmeissner/radiofoundry-scanner/internal/transport"
	"github.com/johnmeissner/radiofoundry-scanner/internal/wav"
)

// TestUpload sends a 2-second 1 kHz tone to one server as a real call on talkgroup tg.
func (a *App) TestUpload(index int, tg uint32) (string, error) {
	cfg := a.Store.Get()
	if index < 0 || index >= len(cfg.Servers) {
		return "", errors.New("no such server")
	}
	if tg == 0 {
		return "", errors.New("choose a talkgroup for the test call")
	}
	pcm := make([]int16, 16000)
	for i := range pcm {
		env := math.Min(1, math.Min(float64(i), float64(len(pcm)-i))/400)
		pcm[i] = int16(9000 * env * math.Sin(2*math.Pi*1000*float64(i)/8000))
	}
	start := time.Now().Add(-2 * time.Second)
	up := thinline.Upload{Talkgroup: tg, TalkgroupLabel: "RadioFoundry Scanner test", Start: start,
		Duration: 2 * time.Second, Audio: wav.Encode(pcm, 8000), AudioName: AudioName(start, tg, 0),
		AudioType: "audio/wav"}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return thinline.NewClient().Send(ctx, cfg.Servers[index], up)
}

// Devices lists what the settings page can choose from.
type Devices struct {
	SerialPorts []string       `json:"serialPorts"`
	RadioIPs    []string       `json:"radioIps"`
	Audio       []audio.Device `json:"audio"`
}

// ListDevices lists serial ports, likely radio addresses and capture devices.
func ListDevices() Devices {
	return Devices{SerialPorts: transport.ListSerialPorts(), RadioIPs: transport.RadioCandidates(),
		Audio: audio.ListDevices()}
}

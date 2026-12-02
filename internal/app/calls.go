package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/config"
	"github.com/johnmeissner/radiofoundry-scanner/internal/recorder"
	"github.com/johnmeissner/radiofoundry-scanner/internal/thinline"
	"github.com/johnmeissner/radiofoundry-scanner/internal/wav"
)

// UploadState is one server's view of a call.
type UploadState struct {
	Server  string    `json:"server"`
	State   string    `json:"state"` // queued, sent, retrying, failed
	Message string    `json:"message,omitempty"`
	At      time.Time `json:"at"`
}

// CallRecord is a finished call as the dashboard lists it.
type CallRecord struct {
	ID             int           `json:"id"`
	Start          time.Time     `json:"start"`
	Duration       time.Duration `json:"duration"`
	Meta           recorder.Meta `json:"meta"`
	Talkgroup      uint32        `json:"talkgroup"`
	TalkgroupLabel string        `json:"talkgroupLabel"`
	SourceTag      string        `json:"sourceTag"`
	Skipped        string        `json:"skipped,omitempty"`
	File           string        `json:"file,omitempty"`
	Uploads        []UploadState `json:"uploads"`
	PeakDB         float64       `json:"peakDb"`
	wav            []byte
}

const keepCalls = 300
const keepWavInMemory = 40

// Mapping is what a call becomes on ThinLine.
type Mapping struct {
	Talkgroup uint32
	Label     string
	Name      string
	SourceTag string
	Skip      string
}

// MapCall applies the settings: which talkgroup a call is filed under, and whether it's uploaded at all.
func MapCall(cfg config.Config, m recorder.Meta) Mapping {
	var out Mapping
	switch cfg.SourceTag {
	case "name":
		out.SourceTag = firstNonEmpty(m.SrcName, m.Alias)
	case "none":
	default:
		out.SourceTag = firstNonEmpty(m.Alias, m.SrcName)
	}
	switch m.Mode {
	case "dmr":
		if m.Encrypted && cfg.SkipEncrypted {
			out.Skip = "encrypted"
			return out
		}
		if m.Dst == 0 {
			out.Skip = "no DMR target heard"
			return out
		}
		if m.Group {
			if !cfg.UploadDMRGroup {
				out.Skip = "group calls off"
				return out
			}
			out.Talkgroup = m.Dst
			out.Name = m.DstName
			out.Label = firstNonEmpty(m.DstName, fmt.Sprintf("TG %d", m.Dst))
			return out
		}
		switch cfg.PrivateCalls {
		case "dst":
			out.Talkgroup = m.Dst
			out.Label = firstNonEmpty(m.DstName, fmt.Sprintf("Private %d", m.Dst))
		case "fixed":
			if cfg.PrivateTalkgroup == 0 {
				out.Skip = "private call talkgroup not set"
				return out
			}
			out.Talkgroup = cfg.PrivateTalkgroup
			out.Label = "Private calls"
		default:
			out.Skip = "private call"
		}
		return out
	case "fm":
		switch cfg.FMCalls {
		case "fixed":
			if cfg.FMTalkgroup == 0 {
				out.Skip = "FM talkgroup not set"
				return out
			}
			out.Talkgroup = cfg.FMTalkgroup
		case "channel":
			if m.ChannelNumber <= 0 {
				// the VFO: file it by frequency in kHz so different VFO frequencies stay apart
				if m.RxHz == 0 {
					out.Skip = "FM on the VFO with no frequency"
					return out
				}
				out.Talkgroup = cfg.FMOffset + uint32(m.RxHz/1000%100000)
			} else {
				out.Talkgroup = cfg.FMOffset + uint32(m.ChannelNumber)
			}
		default:
			out.Skip = "FM calls off"
			return out
		}
		out.Label = firstNonEmpty(m.ChannelName, fmt.Sprintf("%.4f MHz", float64(m.RxHz)/1e6))
		out.Name = out.Label
		return out
	default: // p25, nxdn
		if m.Encrypted && cfg.SkipEncrypted {
			out.Skip = "encrypted"
			return out
		}
		if m.Group && m.Dst != 0 {
			out.Talkgroup = m.Dst
			out.Label = fmt.Sprintf("TG %d", m.Dst)
			return out
		}
		if cfg.OtherTalkgroup == 0 {
			out.Skip = strings.ToUpper(m.Mode) + " call without a talkgroup"
			return out
		}
		out.Talkgroup = cfg.OtherTalkgroup
		out.Label = firstNonEmpty(m.ChannelName, strings.ToUpper(m.Mode))
		return out
	}
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// UploadName is the uploaded file's name, the way SDRTrunk names its Rdio Scanner / ThinLine uploads: the
// recording's local time as yyyyMMdd_HHmmss.SSS (SDRTrunk's TimeStamp.getLongTimeStamp("_")), here with .wav.
func UploadName(start time.Time) string {
	return start.Local().Format("20060102_150405.000") + ".wav"
}

// AudioName is a local copy's file name: time, talkgroup and source.
func AudioName(start time.Time, tg, src uint32) string {
	n := start.UTC().Format("20060102_150405") + fmt.Sprintf("_TG%d", tg)
	if src != 0 {
		n += fmt.Sprintf("_SRC%d", src)
	}
	return n + ".wav"
}

func (a *App) callFinished(c *recorder.Call) {
	cfg := a.Store.Get()
	m := MapCall(cfg, c.Meta)
	pcm := c.PCM
	if cfg.Normalize {
		pcm = wav.Gain(pcm, 26000, cfg.MaxGain)
	}
	data := wav.Encode(pcm, 8000)
	peak := -90.0
	if c.Peak > 0 {
		peak = 20 * log10(float64(c.Peak)/32768)
	}
	rec := &CallRecord{Start: c.Start, Duration: c.Dur, Meta: c.Meta, Talkgroup: m.Talkgroup,
		TalkgroupLabel: m.Label, SourceTag: m.SourceTag, Skipped: m.Skip, PeakDB: peak, wav: data}

	a.mu.Lock()
	a.nextID++
	rec.ID = a.nextID
	a.calls = append(a.calls, rec)
	if len(a.calls) > keepCalls {
		a.calls = a.calls[len(a.calls)-keepCalls:]
	}
	if n := len(a.calls) - keepWavInMemory; n > 0 {
		a.calls[n-1].wav = nil
	}
	a.mu.Unlock()

	desc := describe(c.Meta)
	if m.Skip != "" {
		a.Log.Infof("call %s, %.1fs: not uploaded (%s)", desc, c.Dur.Seconds(), m.Skip)
	} else {
		a.Log.Infof("call %s, %.1fs -> talkgroup %d (%s)", desc, c.Dur.Seconds(), m.Talkgroup, m.Label)
	}

	if cfg.KeepLocal {
		dir := filepath.Join(cfg.DataDir, "recordings", c.Start.Format("2006-01-02"))
		if err := os.MkdirAll(dir, 0o755); err == nil {
			name := AudioName(c.Start, m.Talkgroup, c.Meta.Src)
			if m.Talkgroup == 0 {
				name = c.Start.UTC().Format("20060102_150405") + "_" + c.Meta.Mode + ".wav"
			}
			p := filepath.Join(dir, name)
			if err := os.WriteFile(p, data, 0o644); err == nil {
				j, _ := json.MarshalIndent(rec, "", "  ")
				_ = os.WriteFile(strings.TrimSuffix(p, ".wav")+".json", j, 0o644)
				a.mu.Lock()
				rec.File = p
				a.mu.Unlock()
			} else {
				a.Log.Warnf("save %s: %v", p, err)
			}
		}
	}
	if m.Skip != "" {
		return
	}
	up := thinline.Upload{
		Talkgroup: m.Talkgroup, TalkgroupLabel: m.Label, TalkgroupName: m.Name,
		TalkgroupTag: cfg.TalkgroupTag, TalkgroupGroup: cfg.TalkgroupGroup,
		Source: c.Meta.Src, SourceTag: m.SourceTag, FrequencyHz: c.Meta.RxHz,
		Start: c.Start, Duration: c.Dur, Audio: data,
		AudioName: UploadName(c.Start), AudioType: "audio/wav",
	}
	var states []UploadState
	for _, s := range cfg.Servers {
		if !s.Enabled {
			continue
		}
		states = append(states, UploadState{Server: s.Name, State: "queued", At: time.Now()})
		a.Up.Enqueue(rec.ID, s, up)
	}
	if len(states) == 0 {
		states = []UploadState{{Server: "-", State: "failed", Message: "no server enabled", At: time.Now()}}
	}
	a.mu.Lock()
	rec.Uploads = states
	a.mu.Unlock()
}

func (a *App) uploadDone(callID int, server, state, msg string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, c := range a.calls {
		if c.ID != callID {
			continue
		}
		for i := range c.Uploads {
			if c.Uploads[i].Server == server {
				c.Uploads[i].State, c.Uploads[i].Message, c.Uploads[i].At = state, msg, time.Now()
			}
		}
	}
}

func describe(m recorder.Meta) string {
	switch m.Mode {
	case "dmr":
		kind := "TG"
		if !m.Group {
			kind = "private"
		}
		s := fmt.Sprintf("DMR %d -> %s %d", m.Src, kind, m.Dst)
		if m.Timeslot != "" {
			s = "DMR TS" + m.Timeslot + s[3:]
		}
		if t := firstNonEmpty(m.Alias, m.SrcName); t != "" {
			s += " (" + t + ")"
		}
		if m.Encrypted {
			s += " [encrypted]"
		}
		if m.Fades > 0 || m.BadFrames > 0 {
			var q []string
			if m.Fades > 0 {
				q = append(q, fmt.Sprintf("%d fade(s) bridged, %.1fs", m.Fades, float64(m.LostBursts)*0.06))
			}
			if m.BadFrames > 0 {
				q = append(q, fmt.Sprintf("%d damaged voice frames concealed", m.BadFrames))
			}
			s += " [" + strings.Join(q, ", ") + "]"
		}
		return s
	case "fm":
		return fmt.Sprintf("FM %s %.4f MHz", m.ChannelName, float64(m.RxHz)/1e6)
	}
	return fmt.Sprintf("%s %d -> %d", strings.ToUpper(m.Mode), m.Src, m.Dst)
}

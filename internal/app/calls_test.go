package app

import (
	"testing"
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/config"
	"github.com/johnmeissner/radiofoundry-scanner/internal/radio"
	"github.com/johnmeissner/radiofoundry-scanner/internal/recorder"
)

func meta(mode string, ci radio.CallInfo) recorder.Meta {
	return recorder.Meta{Mode: mode, RxHz: 446_006_250, CallInfo: ci}
}

func TestMapDMRGroup(t *testing.T) {
	m := MapCall(config.Default(), meta("dmr", radio.CallInfo{Src: 1, Dst: 3100, Group: true, DstName: "TAC 1", Alias: "N0CALL Joe", SrcName: "Joe"}))
	if m.Skip != "" || m.Talkgroup != 3100 || m.Label != "TAC 1" || m.SourceTag != "N0CALL Joe" {
		t.Fatalf("%+v", m)
	}
	m = MapCall(config.Default(), meta("dmr", radio.CallInfo{Src: 1, Dst: 91, Group: true}))
	if m.Label != "TG 91" {
		t.Fatalf("label = %q", m.Label)
	}
}

func TestMapDMRPrivate(t *testing.T) {
	cfg := config.Default()
	ci := radio.CallInfo{Src: 1, Dst: 3123456, Group: false}
	if m := MapCall(cfg, meta("dmr", ci)); m.Skip == "" {
		t.Fatal("private call uploaded by default")
	}
	cfg.PrivateCalls = "dst"
	if m := MapCall(cfg, meta("dmr", ci)); m.Talkgroup != 3123456 {
		t.Fatalf("%+v", m)
	}
	cfg.PrivateCalls, cfg.PrivateTalkgroup = "fixed", 9999
	if m := MapCall(cfg, meta("dmr", ci)); m.Talkgroup != 9999 {
		t.Fatalf("%+v", m)
	}
}

func TestMapEncryptedAndUnknown(t *testing.T) {
	cfg := config.Default()
	if m := MapCall(cfg, meta("dmr", radio.CallInfo{Src: 1, Dst: 9, Group: true, Encrypted: true})); m.Skip != "encrypted" {
		t.Fatalf("%+v", m)
	}
	if m := MapCall(cfg, meta("dmr", radio.CallInfo{})); m.Skip == "" {
		t.Fatal("call with no target uploaded")
	}
}

func TestMapFM(t *testing.T) {
	cfg := config.Default() // channel mode, offset 90000
	mt := recorder.Meta{Mode: "fm", ChannelName: "Fire Disp", ChannelNumber: 12, RxHz: 154_400_000}
	if m := MapCall(cfg, mt); m.Talkgroup != 90012 || m.Label != "Fire Disp" {
		t.Fatalf("%+v", m)
	}
	vfo := recorder.Meta{Mode: "fm", RxHz: 146_520_000}
	if m := MapCall(cfg, vfo); m.Talkgroup != 90000+46520 {
		t.Fatalf("VFO: %+v", m)
	}
	cfg.FMCalls = "skip"
	if m := MapCall(cfg, mt); m.Skip == "" {
		t.Fatal("FM uploaded while off")
	}
	cfg.FMCalls, cfg.FMTalkgroup = "fixed", 5
	if m := MapCall(cfg, mt); m.Talkgroup != 5 {
		t.Fatalf("%+v", m)
	}
}

func TestSourceTagChoice(t *testing.T) {
	cfg := config.Default()
	ci := radio.CallInfo{Src: 1, Dst: 2, Group: true, Alias: "ALIAS", SrcName: "NAME"}
	cfg.SourceTag = "name"
	if m := MapCall(cfg, meta("dmr", ci)); m.SourceTag != "NAME" {
		t.Fatalf("%q", m.SourceTag)
	}
	cfg.SourceTag = "none"
	if m := MapCall(cfg, meta("dmr", ci)); m.SourceTag != "" {
		t.Fatalf("%q", m.SourceTag)
	}
}

func TestUploadNameLikeSDRTrunk(t *testing.T) {
	loc := time.FixedZone("CST", -6*3600)
	at := time.Date(2026, 11, 29, 22, 9, 13, 512_000_000, loc)
	if got := UploadName(at.In(time.Local)); got != at.In(time.Local).Format("20060102_150405")+".512.wav" {
		t.Fatalf("got %q", got)
	}
	old := time.Local
	time.Local = loc
	defer func() { time.Local = old }()
	if got := UploadName(at.UTC()); got != "20261129_220913.512.wav" {
		t.Fatalf("got %q, want 20261129_220913.512.wav (local time)", got)
	}
}

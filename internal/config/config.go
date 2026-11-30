// Package config holds the program's settings, saved as JSON.
package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"github.com/johnmeissner/radiofoundry-scanner/internal/thinline"
)

// Config is everything the user can set.
type Config struct {
	// Connection
	Mode        string `json:"mode"`        // "network" (USB network: USRP audio + debug link over UDP), "serial", or "mmdvm"
	RadioIP     string `json:"radioIp"`     // network mode; empty = find it
	SerialPort  string `json:"serialPort"`  // serial mode, e.g. COM5; empty = find it
	AudioDevice int    `json:"audioDevice"` // serial mode capture device, -1 = default
	AutoConnect bool   `json:"autoConnect"` // connect at start-up
	PollMs      int    `json:"pollMs"`      // debug link poll interval

	// MMDVM hotspot mode: the radio passes the DMR bursts it hears, this program decodes the voice
	MMDVMVia         string `json:"mmdvmVia"`         // "serial" (COM port / programming cable) or "network" (UDP 3334)
	HotspotFreqHz    uint32 `json:"hotspotFreqHz"`    // 0 = the radio's current channel
	HotspotColorCode int    `json:"hotspotColorCode"` // -1 = the radio's current channel
	LookupNames      bool   `json:"lookupNames"`      // ask the radio's DMR ID database for callers' names

	// Transmit lock (on every connect): the radio's test TX limit "block" (RAM), optionally its saved TX inhibit
	RequireTxLock       bool `json:"requireTxLock"`       // don't run unless a lock is verified
	PersistentTxInhibit bool `json:"persistentTxInhibit"` // also set the saved TX inhibit (stays after power off)

	// Servers
	Servers []thinline.Server `json:"servers"`

	// What to upload and how to label it
	UploadDMRGroup   bool   `json:"uploadDmrGroup"`
	PrivateCalls     string `json:"privateCalls"` // "skip", "dst" (talkgroup = target ID), "fixed"
	PrivateTalkgroup uint32 `json:"privateTalkgroup"`
	SkipEncrypted    bool   `json:"skipEncrypted"`
	FMCalls          string `json:"fmCalls"` // "skip", "fixed", "channel" (talkgroup = offset + channel number)
	FMTalkgroup      uint32 `json:"fmTalkgroup"`
	FMOffset         uint32 `json:"fmOffset"`
	OtherTalkgroup   uint32 `json:"otherTalkgroup"` // P25/NXDN calls without a known talkgroup; 0 = skip
	TalkgroupTag     string `json:"talkgroupTag"`
	TalkgroupGroup   string `json:"talkgroupGroup"`
	SourceTag        string `json:"sourceTag"` // "alias" (talker alias, then name), "name", "none"

	// Calls
	FadeToleranceMs int     `json:"fadeToleranceMs"` // DMR: keep a call through a fade this long (0 = end at the first loss)
	DMRLog          string  `json:"dmrLog"`          // hotspot mode: log DMR data and signaling: "off", "messages", "all"
	MinDurationMs   int     `json:"minDurationMs"`
	HangTimeMs      int     `json:"hangTimeMs"`
	PreRollMs       int     `json:"preRollMs"`
	Normalize       bool    `json:"normalize"`
	MaxGain         float64 `json:"maxGain"`
	KeepLocal       bool    `json:"keepLocal"` // keep a WAV + JSON of every call in the recordings folder
	DataDir         string  `json:"dataDir"`

	// Web dashboard
	Listen          string `json:"listen"`          // 0.0.0.0:8095 = every interface; 127.0.0.1:8095 = this PC only
	HTTPS           bool   `json:"https"`           // serve the dashboard over HTTPS
	HTTPSCert       string `json:"httpsCert"`       // "letsencrypt": the newest Let's Encrypt certificate in the store; "self-signed"
	HTTPSHost       string `json:"httpsHost"`       // optional: only certificates for this name
	PasswordHash    string `json:"passwordHash"`    // set from the dashboard; never sent to the browser
	LocalNoPassword bool   `json:"localNoPassword"` // this PC (127.0.0.1) doesn't need the password

	KeepAwake bool `json:"keepAwake"` // stop Windows sleeping while the program runs
}

// Default is a first run's configuration.
func Default() Config {
	return Config{
		Mode: "network", AudioDevice: -1, AutoConnect: true, PollMs: 150,
		MMDVMVia: "serial", HotspotColorCode: -1, LookupNames: true, RequireTxLock: true,
		Servers: []thinline.Server{{Name: "ThinLine", Enabled: true, SystemID: 1,
			SystemLabel: "RadioFoundry"}},
		UploadDMRGroup: true, PrivateCalls: "skip", SkipEncrypted: true,
		FMCalls: "channel", FMOffset: 90000, SourceTag: "alias",
		FadeToleranceMs: 2000, DMRLog: "messages", MinDurationMs: 500, HangTimeMs: 700, PreRollMs: 400, Normalize: true, MaxGain: 8,
		KeepLocal: true, Listen: "0.0.0.0:8095", LocalNoPassword: true, HTTPSCert: "letsencrypt", KeepAwake: true,
	}
}

// Dir is where settings and data live: %APPDATA%\RadioFoundryScanner on Windows.
func Dir() string {
	base, err := os.UserConfigDir()
	if err != nil {
		base = "."
	}
	name := "RadioFoundryScanner"
	if runtime.GOOS != "windows" {
		name = "radiofoundry-scanner"
	}
	return filepath.Join(base, name)
}

// Store loads and saves a Config.
type Store struct {
	path string
	mu   sync.Mutex
	cfg  Config
}

// Open loads path (created with defaults if missing).
func Open(path string) (*Store, error) {
	if path == "" {
		path = filepath.Join(Dir(), "config.json")
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs // the start-at-boot task gets this path
	}
	s := &Store{path: path, cfg: Default()}
	b, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(b, &s.cfg); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	s.fix()
	return s, s.save()
}

func (s *Store) fix() {
	d := Default()
	c := &s.cfg
	if c.Mode != "serial" && c.Mode != "mmdvm" {
		c.Mode = "network"
	}
	if c.MMDVMVia != "network" {
		c.MMDVMVia = "serial"
	}
	if c.HotspotColorCode < -1 || c.HotspotColorCode > 15 {
		c.HotspotColorCode = -1
	}
	if c.PollMs < 50 {
		c.PollMs = d.PollMs
	}
	if c.Listen == "" || c.Listen == "127.0.0.1:8095" { // the old default: now every interface, behind the password
		c.Listen = d.Listen
	}
	if c.DMRLog != "off" && c.DMRLog != "all" {
		c.DMRLog = "messages"
	}
	if c.FadeToleranceMs < 0 || c.FadeToleranceMs > 10000 {
		c.FadeToleranceMs = d.FadeToleranceMs
	}
	if c.HTTPSCert != "self-signed" {
		c.HTTPSCert = "letsencrypt"
	}
	if c.MaxGain < 1 {
		c.MaxGain = 1
	}
	if c.DataDir == "" {
		c.DataDir = filepath.Dir(s.path)
	}
	if c.Servers == nil {
		c.Servers = []thinline.Server{}
	}
}

// Path is the config file.
func (s *Store) Path() string { return s.path }

// Get returns a copy.
func (s *Store) Get() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cfg
	c.Servers = append([]thinline.Server(nil), s.cfg.Servers...)
	return c
}

// Set replaces and saves.
func (s *Store) Set(c Config) error {
	s.mu.Lock()
	s.cfg = c
	s.fix()
	s.mu.Unlock()
	return s.save()
}

func (s *Store) save() error {
	s.mu.Lock()
	b, err := json.MarshalIndent(s.cfg, "", "  ")
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

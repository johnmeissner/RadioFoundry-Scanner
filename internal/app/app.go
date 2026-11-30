// Package app ties the radio link, the call recorder and the ThinLine uploader together.
package app

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/audio"
	"github.com/johnmeissner/radiofoundry-scanner/internal/config"
	"github.com/johnmeissner/radiofoundry-scanner/internal/debuglink"
	"github.com/johnmeissner/radiofoundry-scanner/internal/radio"
	"github.com/johnmeissner/radiofoundry-scanner/internal/recorder"
	"github.com/johnmeissner/radiofoundry-scanner/internal/transport"
	"github.com/johnmeissner/radiofoundry-scanner/internal/txguard"
	"github.com/johnmeissner/radiofoundry-scanner/internal/usrp"
)

// Link states.
const (
	StateDisconnected = "disconnected"
	StateConnecting   = "connecting"
	StateConnected    = "connected"
)

// LinkInfo describes the connection.
type LinkInfo struct {
	State     string            `json:"state"`
	Mode      string            `json:"mode"`
	Via       string            `json:"via"`
	Error     string            `json:"error,omitempty"`
	Warning   string            `json:"warning,omitempty"`
	Version   map[string]string `json:"version,omitempty"`
	Since     time.Time         `json:"since"`
	AudioRx   uint64            `json:"audioFrames"`
	AudioLost uint64            `json:"audioLost"`
	AudioAt   time.Time         `json:"audioAt"`
	Polls     uint64            `json:"polls"`
	PollErrs  uint64            `json:"pollErrors"`
	TxLock    TxLock            `json:"txLock"`
	TxRefused uint64            `json:"txRefused"` // writes the command filter refused since start
}

// LiveCall is the call being recorded now.
type LiveCall struct {
	Start time.Time     `json:"start"`
	Dur   time.Duration `json:"duration"`
	Meta  recorder.Meta `json:"meta"`
}

// App is the running program.
type App struct {
	Store *config.Store
	Log   *Log
	Up    *Uploader

	mu      sync.Mutex
	link    LinkInfo
	status  radio.Status
	live    *LiveCall
	level   float64 // dBFS of the latest audio block
	calls   []*CallRecord
	nextID  int
	want    bool
	kick    chan struct{}
	stopRun chan struct{}
	client  *debuglink.Client // while connected (for one-off commands)
	req     requester         // debug link requests on the connected port
	guard   *txguard.Transport
	runWG   sync.WaitGroup
}

// New makes the app; call Start.
func New(store *config.Store) *App {
	a := &App{Store: store, Log: NewLog(500), kick: make(chan struct{}, 1)}
	a.link.State = StateDisconnected
	a.Up = NewUploader(store, a.Log, a.uploadDone)
	return a
}

// Start runs the uploader and, if configured, connects.
func (a *App) Start() {
	a.Up.Start()
	a.Log.Infof("settings: %s", a.Store.Path())
	if a.Store.Get().AutoConnect {
		a.Connect()
	}
}

// Connect starts (or restarts) the link.
func (a *App) Connect() {
	a.Disconnect()
	a.mu.Lock()
	a.want = true
	a.stopRun = make(chan struct{})
	stop := a.stopRun
	a.mu.Unlock()
	a.runWG.Add(1)
	go a.runner(stop)
}

// Disconnect stops the link.
func (a *App) Disconnect() {
	a.mu.Lock()
	a.want = false
	stop := a.stopRun
	a.stopRun = nil
	a.mu.Unlock()
	if stop != nil {
		close(stop)
	}
	a.runWG.Wait()
}

func (a *App) setLink(f func(l *LinkInfo)) {
	a.mu.Lock()
	f(&a.link)
	a.mu.Unlock()
}

func (a *App) runner(stop chan struct{}) {
	defer a.runWG.Done()
	backoff := 2 * time.Second
	for {
		select {
		case <-stop:
			a.setLink(func(l *LinkInfo) { *l = LinkInfo{State: StateDisconnected} })
			return
		default:
		}
		err := a.session(stop)
		select {
		case <-stop:
			a.setLink(func(l *LinkInfo) { *l = LinkInfo{State: StateDisconnected} })
			return
		default:
		}
		msg := "link closed"
		if err != nil {
			msg = err.Error()
		}
		a.Log.Warnf("radio: %s; retrying in %s", msg, backoff)
		a.setLink(func(l *LinkInfo) { l.State, l.Error = StateConnecting, msg })
		select {
		case <-stop:
			a.setLink(func(l *LinkInfo) { *l = LinkInfo{State: StateDisconnected} })
			return
		case <-time.After(backoff):
		}
		if backoff < 15*time.Second {
			backoff += 2 * time.Second
		}
	}
}

// probe opens a debug link and asks VERSION.
func probe(t debuglink.Transport) (*debuglink.Client, map[string]string, error) {
	c := debuglink.NewClient(txguard.Wrap(t))
	v, err := c.Version()
	if err != nil {
		c.Close()
		return nil, nil, err
	}
	return c, v, nil
}

// FindNetworkRadio returns the first candidate address that answers the debug link on UDP 3334.
func FindNetworkRadio() (string, map[string]string, error) {
	for _, ip := range transport.RadioCandidates() {
		t, err := transport.OpenUDP(ip)
		if err != nil {
			continue
		}
		c := debuglink.NewClient(txguard.Wrap(t))
		c.Timeout = 400 * time.Millisecond
		v, err := c.Version()
		c.Close()
		if err == nil {
			return ip, v, nil
		}
	}
	return "", nil, errors.New("no RadioFoundry radio answered on the USB network link (is the radio in USB network mode, and the adapter up?)")
}

// FindSerialRadio returns the first COM port whose device answers VERSION.
func FindSerialRadio() (string, error) {
	ports := transport.ListSerialPorts()
	for _, p := range ports {
		s, err := transport.OpenSerial(p)
		if err != nil {
			continue
		}
		c, _, err := probe(s)
		if err == nil {
			c.Close()
			return p, nil
		}
	}
	if len(ports) == 0 {
		return "", errors.New("no serial ports found (is the radio plugged in, in serial mode?)")
	}
	return "", fmt.Errorf("no RadioFoundry radio answered on %s", strings.Join(ports, ", "))
}

func (a *App) session(stop chan struct{}) error {
	cfg := a.Store.Get()
	a.setLink(func(l *LinkInfo) { *l = LinkInfo{State: StateConnecting, Mode: cfg.Mode} })
	if cfg.Mode == "mmdvm" {
		return a.sessionMMDVM(stop, cfg)
	}

	var (
		client *debuglink.Client
		ver    map[string]string
		err    error
		frames <-chan usrp.Frame
		blocks <-chan []int16
		closer []func()
		via    string
		warn   string
	)
	defer func() {
		for i := len(closer) - 1; i >= 0; i-- {
			closer[i]()
		}
		a.mu.Lock()
		a.client = nil
		a.req, a.guard = nil, nil
		a.live = nil
		a.mu.Unlock()
	}()

	switch cfg.Mode {
	case "serial":
		port := cfg.SerialPort
		if port == "" {
			if port, err = FindSerialRadio(); err != nil {
				return err
			}
		}
		s, err := transport.OpenSerial(port)
		if err != nil {
			return err
		}
		if client, ver, err = probe(s); err != nil {
			return fmt.Errorf("%s: %w", port, err)
		}
		closer = append(closer, func() { client.Close() })
		capt, err := audio.Open(cfg.AudioDevice)
		if err != nil {
			return fmt.Errorf("sound card: %w", err)
		}
		closer = append(closer, func() { capt.Close() })
		blocks = capt.Blocks()
		via = port + " + sound card"
	default:
		ip := cfg.RadioIP
		if ip == "" {
			if ip, ver, err = FindNetworkRadio(); err != nil {
				return err
			}
		}
		t, err := transport.OpenUDP(ip)
		if err != nil {
			return err
		}
		if client, ver, err = probe(t); err != nil {
			return fmt.Errorf("%s: %w", ip, err)
		}
		closer = append(closer, func() { client.Close() })
		if _, u, err := client.View(debuglink.SectionUSRP); err == nil && u["usrp.built"] == "0" {
			warn = "this firmware was built without USRP audio (CONFIG_NET_USRP): calls are seen but have no audio"
		}
		rx, err := usrp.Listen(ip, 0)
		if err != nil {
			return fmt.Errorf("USRP audio port %d: %w (is another program, such as Analog_Bridge, using it?)", usrp.PeerPort, err)
		}
		closer = append(closer, func() { rx.Close() })
		frames = rx.Frames()
		via = "USB network " + ip
		go a.watchUSRP(rx, stop)
	}

	g := guardLog(a, client.Transport().(*txguard.Transport))
	lock, err := engageLock(clientRequester(client), cfg, a.Log)
	if err != nil {
		return err
	}
	a.mu.Lock()
	a.client = client
	a.req, a.guard = clientRequester(client), g
	a.link = LinkInfo{State: StateConnected, Mode: cfg.Mode, Via: via, Version: ver, Since: time.Now(), Warning: warn,
		TxLock: lock}
	a.mu.Unlock()
	a.Log.Infof("radio: connected via %s: %s %s", via, ver["board"], ver["release"]+" "+ver["git"])
	if warn != "" {
		a.Log.Warnf("radio: %s", warn)
	}

	asm := recorder.New(recorderOptions(cfg), a.callFinished)
	defer asm.Flush()

	statusC := make(chan radio.Status, 4)
	errC := make(chan error, 1)
	pollStop := make(chan struct{})
	defer close(pollStop)
	go a.poll(client, time.Duration(cfg.PollMs)*time.Millisecond, statusC, errC, pollStop)

	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return nil
		case err := <-errC:
			return err
		case st := <-statusC:
			a.keepLocked(clientRequester(client), st.TxLimit, cfg)
			asm.Status(st)
			a.mu.Lock()
			a.status = st
			a.mu.Unlock()
		case f := <-frames:
			if f.PCM != nil {
				asm.Audio(f.PCM, f.Keyup, f.At)
				a.setLevel(f.PCM)
			}
		case b := <-blocks:
			a.mu.Lock()
			rx := a.status.Receiving()
			a.mu.Unlock()
			asm.Audio(b, rx, time.Now())
			a.setLevel(b)
		case now := <-tick.C:
			asm.Tick(now)
			a.mu.Lock()
			if c := asm.Current(); c != nil {
				a.live = &LiveCall{Start: c.Start, Dur: now.Sub(c.Start), Meta: c.Meta}
			} else {
				a.live = nil
			}
			a.mu.Unlock()
		}
	}
}

func recorderOptions(cfg config.Config) recorder.Options {
	opt := recorder.DefaultOptions()
	opt.SampleRate = usrp.SampleRate
	opt.MinDuration = time.Duration(cfg.MinDurationMs) * time.Millisecond
	opt.HangTime = time.Duration(cfg.HangTimeMs) * time.Millisecond
	opt.FadeTolerance = time.Duration(cfg.FadeToleranceMs) * time.Millisecond
	if cfg.Mode == "mmdvm" {
		opt.NoGapFill = true // the call tracker puts the silence for lost bursts in itself
		// the call tracker decides when a hotspot call ends (terminator, or the fade tolerance): the recorder waits
		if h := opt.FadeTolerance + 500*time.Millisecond; h > opt.HangTime {
			opt.HangTime = h
		}
	}
	if cfg.Mode == "serial" {
		opt.PreRoll = time.Duration(cfg.PreRollMs) * time.Millisecond
	} else {
		opt.PreRoll = 0 // USRP frames and hotspot bursts only flow during calls
	}
	return opt
}

func (a *App) watchUSRP(rx *usrp.Receiver, stop chan struct{}) {
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			n, lost, at := rx.Stats()
			a.setLink(func(l *LinkInfo) { l.AudioRx, l.AudioLost, l.AudioAt = n, lost, at })
		}
	}
}

func (a *App) poll(c *debuglink.Client, every time.Duration, out chan<- radio.Status, errC chan<- error, stop chan struct{}) {
	t := time.NewTicker(every)
	defer t.Stop()
	fails := 0
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		st, err := radio.Poll(c)
		a.setLink(func(l *LinkInfo) {
			l.Polls++
			if err != nil {
				l.PollErrs++
			}
		})
		if err != nil {
			fails++
			if fails >= 10 {
				select {
				case errC <- fmt.Errorf("radio stopped answering: %w", err):
				default:
				}
				return
			}
			continue
		}
		fails = 0
		select {
		case out <- st:
		default:
		}
	}
}

func (a *App) setLevel(pcm []int16) {
	var sum float64
	for _, s := range pcm {
		sum += float64(s) * float64(s)
	}
	db := -90.0
	if len(pcm) > 0 && sum > 0 {
		db = 20 * math.Log10(math.Sqrt(sum/float64(len(pcm)))/32768)
	}
	a.mu.Lock()
	a.level = db
	a.mu.Unlock()
}

// SwitchToNetwork asks a radio connected over serial to become a USB network adapter (RADIO op 25),
// then reconnects in network mode.
func (a *App) SwitchToNetwork() error {
	a.mu.Lock()
	c := a.client
	mode := a.link.Mode
	a.mu.Unlock()
	if c == nil || mode != "serial" {
		return errors.New("connect over serial first")
	}
	if err := c.Radio(debuglink.RadioOpUSBNetwork, 1); err != nil {
		return err
	}
	cfg := a.Store.Get()
	cfg.Mode = "network"
	if err := a.Store.Set(cfg); err != nil {
		return err
	}
	a.Log.Infof("radio: switching to USB network mode; reconnecting in 5 s")
	go func() {
		time.Sleep(5 * time.Second)
		a.Connect()
	}()
	return nil
}

// Snapshot is the dashboard's view.
type Snapshot struct {
	Link    LinkInfo      `json:"link"`
	Status  radio.Status  `json:"status"`
	Live    *LiveCall     `json:"live"`
	LevelDB float64       `json:"levelDb"`
	Calls   []*CallRecord `json:"calls"`
	Queue   QueueInfo     `json:"queue"`
	Log     []LogLine     `json:"log"`
	Config  config.Config `json:"config"`
}

// State returns a snapshot (calls newest first, at most n).
func (a *App) State(n int) Snapshot {
	a.mu.Lock()
	s := Snapshot{Link: a.link, Status: a.status, LevelDB: a.level}
	s.Link.TxRefused = txguard.Refused.Load()
	if a.live != nil {
		l := *a.live
		s.Live = &l
	}
	for i := len(a.calls) - 1; i >= 0 && len(s.Calls) < n; i-- {
		c := *a.calls[i]
		c.Uploads = append([]UploadState(nil), a.calls[i].Uploads...)
		s.Calls = append(s.Calls, &c)
	}
	a.mu.Unlock()
	s.Queue = a.Up.Info()
	s.Log = a.Log.Lines(150)
	s.Config = a.Store.Get()
	return s
}

// CallAudio returns a recent call's WAV.
func (a *App) CallAudio(id int) ([]byte, bool) {
	a.mu.Lock()
	var rec *CallRecord
	for _, c := range a.calls {
		if c.ID == id {
			rec = c
		}
	}
	var wav []byte
	var file string
	if rec != nil {
		wav, file = rec.wav, rec.File
	}
	a.mu.Unlock()
	if wav != nil {
		return wav, true
	}
	if file != "" {
		if b, err := os.ReadFile(file); err == nil {
			return b, true
		}
	}
	return nil, false
}

// RecordingsDir is where local copies go.
func (a *App) RecordingsDir() string { return filepath.Join(a.Store.Get().DataDir, "recordings") }

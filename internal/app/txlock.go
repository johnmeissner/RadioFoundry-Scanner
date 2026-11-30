package app

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/config"
	"github.com/johnmeissner/radiofoundry-scanner/internal/debuglink"
	"github.com/johnmeissner/radiofoundry-scanner/internal/txguard"
)

// TxLock is the radio's transmit lock as last read back from it.
type TxLock struct {
	Limit     bool      `json:"limit"`   // test TX limit "block" (RAM: cleared by a restart)
	Inhibit   bool      `json:"inhibit"` // the saved TX inhibit setting
	CheckedAt time.Time `json:"checkedAt"`
	Relocks   int       `json:"relocks"` // times the lock was found gone and put back
}

// Locked reports at least one of the two holds.
func (l TxLock) Locked() bool { return l.Limit || l.Inhibit }

func (l TxLock) String() string {
	var p []string
	if l.Limit {
		p = append(p, "TX limit: block")
	}
	if l.Inhibit {
		p = append(p, "TX inhibit (saved)")
	}
	if len(p) == 0 {
		return "not locked"
	}
	return strings.Join(p, " + ")
}

// requester is either a plain debug link client or the hotspot session's shared port.
type requester func(cmd byte, payload []byte) ([]byte, error)

func clientRequester(c *debuglink.Client) requester { return c.Request }

func viewOf(req requester, section byte) (map[string]string, error) {
	r, err := req(debuglink.CmdGetView, []byte{section})
	if err != nil {
		return nil, err
	}
	if len(r) < 5 {
		return nil, errors.New("short GET_VIEW reply")
	}
	return debuglink.ParseKV(string(r[5:])), nil
}

// readLock reads both holds back from the radio.
func readLock(req requester) (TxLock, error) {
	core, err := viewOf(req, debuglink.SectionCore)
	if err != nil {
		return TxLock{}, err
	}
	l := TxLock{Limit: core["txlim"] == "block", CheckedAt: time.Now()}
	if f, err := viewOf(req, 7); err == nil {
		l.Inhibit = f["set.tx_inhibit"] == "1"
	}
	if core["tx_deny"] == "inhibit" && !l.Limit {
		l.Inhibit = true
	}
	return l, nil
}

// engageLock sets the holds and verifies them. The RAM limit is set every time; the saved TX inhibit only when
// the settings ask for it. Without a verified hold it refuses (unless the settings allow running unlocked).
func engageLock(req requester, cfg config.Config, log *Log) (TxLock, error) {
	var errs []string
	if _, err := req(debuglink.CmdRadio, []byte{debuglink.RadioOpTxLimit, 1, 0}); err != nil {
		errs = append(errs, "TX limit: "+err.Error())
	}
	if cfg.PersistentTxInhibit {
		if _, err := req(debuglink.CmdRadio, []byte{debuglink.RadioOpSetting, debuglink.SettingTxInhibit, 1, 0}); err != nil {
			errs = append(errs, "TX inhibit: "+err.Error())
		}
	}
	l, err := readLock(req)
	if err != nil {
		errs = append(errs, "reading it back: "+err.Error())
	}
	if !l.Locked() {
		msg := "couldn't lock the radio's transmitter (" + strings.Join(errs, "; ") + ")"
		if cfg.RequireTxLock {
			return l, errors.New(msg + "; not connecting. Settings > Connection can allow running without the lock")
		}
		log.Warnf("radio: %s; running anyway (the program still sends nothing that transmits)", msg)
		return l, nil
	}
	if cfg.PersistentTxInhibit && !l.Inhibit {
		log.Warnf("radio: the saved TX inhibit didn't take (%s); the TX limit holds", strings.Join(errs, "; "))
	}
	log.Infof("radio: transmitter locked: %s", l)
	return l, nil
}

// keepLocked checks the lock read in a poll and puts the RAM limit back when it's gone (the radio restarted).
func (a *App) keepLocked(req requester, txlim string, cfg config.Config) {
	a.mu.Lock()
	had := a.link.TxLock
	a.mu.Unlock()
	if !had.Limit || txlim == "block" {
		return
	}
	a.Log.Warnf("radio: the TX limit is gone (did the radio restart?): locking again")
	if _, err := req(debuglink.CmdRadio, []byte{debuglink.RadioOpTxLimit, 1, 0}); err != nil {
		a.Log.Errorf("radio: re-lock failed: %v", err)
	}
	l, err := readLock(req)
	a.mu.Lock()
	if err == nil {
		l.Relocks = had.Relocks + 1
		a.link.TxLock = l
	}
	a.mu.Unlock()
	if err == nil && !l.Locked() && cfg.RequireTxLock {
		a.mu.Lock()
		a.link.Warning = "the transmitter lock could not be restored"
		a.mu.Unlock()
	}
}

// ReleaseInhibit clears the saved TX inhibit (an explicit user action) and stops setting it. The RAM TX limit
// stays until the radio is switched off and on, so the radio still can't transmit while connected.
func (a *App) ReleaseInhibit() error {
	a.mu.Lock()
	req, g := a.req, a.guard
	a.mu.Unlock()
	cfg := a.Store.Get()
	cfg.PersistentTxInhibit = false
	if err := a.Store.Set(cfg); err != nil {
		return err
	}
	if req == nil || g == nil {
		return errors.New("connect to the radio first")
	}
	err := g.Release(func() error {
		_, err := req(debuglink.CmdRadio, []byte{debuglink.RadioOpSetting, debuglink.SettingTxInhibit, 0, 0})
		return err
	})
	if err != nil {
		return fmt.Errorf("clearing TX inhibit: %w", err)
	}
	l, err := readLock(req)
	if err == nil {
		a.mu.Lock()
		l.Relocks = a.link.TxLock.Relocks
		a.link.TxLock = l
		a.mu.Unlock()
	}
	a.Log.Infof("radio: saved TX inhibit cleared; the TX limit (RAM) stays until the radio is switched off and on")
	return nil
}

func guardLog(a *App, g *txguard.Transport) *txguard.Transport {
	g.OnBlock = func(reason string) { a.Log.Errorf("%s", reason) }
	return g
}

package app

import (
	"errors"
	"strings"
	"testing"

	"github.com/johnmeissner/radiofoundry-scanner/internal/config"
	"github.com/johnmeissner/radiofoundry-scanner/internal/debuglink"
)

// fakeRadio answers RADIO and GET_VIEW like a radio that does or doesn't take the lock.
func fakeRadio(takes bool) (requester, *[]string) {
	var sent []string
	txlim, inhibit := "off", false
	return func(cmd byte, p []byte) ([]byte, error) {
		switch cmd {
		case debuglink.CmdRadio:
			sent = append(sent, string(rune('0'+p[0]/10))+string(rune('0'+p[0]%10)))
			if !takes {
				return nil, &debuglink.StatusError{Cmd: cmd, Status: 1}
			}
			if p[0] == 35 {
				txlim = "block"
			}
			if p[0] == 24 && p[1] == 5 {
				inhibit = p[2] == 1
			}
			return nil, nil
		case debuglink.CmdGetView:
			hdr := make([]byte, 5)
			if p[0] == 0 {
				return append(hdr, []byte("section=core\ntxlim="+txlim+"\n")...), nil
			}
			v := "0"
			if inhibit {
				v = "1"
			}
			return append(hdr, []byte("section=features\nset.tx_inhibit="+v+"\n")...), nil
		}
		return nil, errors.New("unexpected")
	}, &sent
}

func TestLockRefusesWhenRadioWontLock(t *testing.T) {
	req, _ := fakeRadio(false)
	cfg := config.Default()
	if _, err := engageLock(req, cfg, NewLog(10)); err == nil || !strings.Contains(err.Error(), "not connecting") {
		t.Fatalf("err = %v", err)
	}
	cfg.RequireTxLock = false
	if l, err := engageLock(req, cfg, NewLog(10)); err != nil || l.Locked() {
		t.Fatalf("unlocked run: %v %+v", err, l)
	}
}

func TestLockEngagesBoth(t *testing.T) {
	req, sent := fakeRadio(true)
	cfg := config.Default()
	l, err := engageLock(req, cfg, NewLog(10))
	if err != nil || !l.Limit || l.Inhibit {
		t.Fatalf("%v %+v", err, l)
	}
	cfg.PersistentTxInhibit = true
	l, err = engageLock(req, cfg, NewLog(10))
	if err != nil || !l.Limit || !l.Inhibit {
		t.Fatalf("%v %+v", err, l)
	}
	if strings.Join(*sent, ",") != "35,35,24" {
		t.Fatalf("sent %v", *sent)
	}
}

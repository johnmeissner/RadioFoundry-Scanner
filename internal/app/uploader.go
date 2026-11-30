package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/config"
	"github.com/johnmeissner/radiofoundry-scanner/internal/thinline"
)

// job is one call for one server. It's written to the spool folder before the first attempt and
// removed once the server accepts it, so nothing is lost if the network or the program goes down.
type job struct {
	ID       string          `json:"id"`
	CallID   int             `json:"callId"`
	Server   string          `json:"server"` // the server's name in the settings
	Upload   thinline.Upload `json:"upload"`
	Tries    int             `json:"tries"`
	NextAt   time.Time       `json:"nextAt"`
	LastErr  string          `json:"lastError,omitempty"`
	Created  time.Time       `json:"created"`
	fileName string
}

// QueueInfo is the uploader's state.
type QueueInfo struct {
	Pending int    `json:"pending"`
	Failed  int    `json:"failed"`
	Sent    uint64 `json:"sent"`
	Spool   string `json:"spool"`
}

// Uploader sends jobs with retries.
type Uploader struct {
	store  *config.Store
	log    *Log
	done   func(callID int, server, state, msg string)
	client *thinline.Client

	mu    sync.Mutex
	jobs  []*job
	sent  uint64
	wake  chan struct{}
	seq   int
	spool string
}

// NewUploader makes an uploader spooling under the data folder.
func NewUploader(store *config.Store, log *Log, done func(int, string, string, string)) *Uploader {
	return &Uploader{store: store, log: log, done: done, client: thinline.NewClient(), wake: make(chan struct{}, 1)}
}

func (u *Uploader) dirs() (pending, failed string) {
	base := filepath.Join(u.store.Get().DataDir, "spool")
	return base, filepath.Join(base, "failed")
}

// Start loads the spool and runs the sender.
func (u *Uploader) Start() {
	pending, failed := u.dirs()
	_ = os.MkdirAll(failed, 0o755)
	u.spool = pending
	entries, _ := os.ReadDir(pending)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(pending, e.Name()))
		if err != nil {
			continue
		}
		var j job
		if json.Unmarshal(b, &j) != nil {
			continue
		}
		j.fileName = filepath.Join(pending, e.Name())
		j.CallID = 0 // not in this run's call list
		j.NextAt = time.Now()
		u.jobs = append(u.jobs, &j)
	}
	if len(u.jobs) > 0 {
		u.log.Infof("upload: %d call(s) waiting in the spool from an earlier run", len(u.jobs))
	}
	go u.loop()
}

// Enqueue adds a call for a server.
func (u *Uploader) Enqueue(callID int, s thinline.Server, up thinline.Upload) {
	u.mu.Lock()
	u.seq++
	j := &job{ID: fmt.Sprintf("%s_%d_%s", up.Start.UTC().Format("20060102T150405.000"), u.seq, safe(s.Name)),
		CallID: callID, Server: s.Name, Upload: up, NextAt: time.Now(), Created: time.Now()}
	j.fileName = filepath.Join(u.spool, j.ID+".json")
	u.jobs = append(u.jobs, j)
	u.mu.Unlock()
	if err := writeJob(j); err != nil {
		u.log.Warnf("upload: can't spool %s: %v (kept in memory)", j.ID, err)
	}
	select {
	case u.wake <- struct{}{}:
	default:
	}
}

func safe(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return '_'
	}, s)
}

func writeJob(j *job) error {
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(j.fileName), 0o755); err != nil {
		return err
	}
	tmp := j.fileName + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, j.fileName)
}

// Info reports the queue.
func (u *Uploader) Info() QueueInfo {
	u.mu.Lock()
	defer u.mu.Unlock()
	_, failed := u.dirs()
	n := 0
	if e, err := os.ReadDir(failed); err == nil {
		for _, f := range e {
			if strings.HasSuffix(f.Name(), ".json") {
				n++
			}
		}
	}
	return QueueInfo{Pending: len(u.jobs), Failed: n, Sent: u.sent, Spool: u.spool}
}

// RetryFailed moves every failed job back to the queue.
func (u *Uploader) RetryFailed() int {
	pending, failed := u.dirs()
	entries, _ := os.ReadDir(failed)
	n := 0
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(failed, e.Name()))
		if err != nil {
			continue
		}
		var j job
		if json.Unmarshal(b, &j) != nil {
			continue
		}
		_ = os.Remove(filepath.Join(failed, e.Name()))
		j.fileName = filepath.Join(pending, e.Name())
		j.Tries, j.NextAt, j.CallID = 0, time.Now(), 0
		_ = writeJob(&j)
		u.mu.Lock()
		u.jobs = append(u.jobs, &j)
		u.mu.Unlock()
		n++
	}
	select {
	case u.wake <- struct{}{}:
	default:
	}
	return n
}

func backoff(tries int) time.Duration {
	d := []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute,
		5 * time.Minute, 10 * time.Minute}
	if tries-1 < len(d) {
		return d[tries-1]
	}
	return 10 * time.Minute
}

// A call older than this is given up on (it would show up hours late on the scanner).
const maxAge = 24 * time.Hour

func (u *Uploader) loop() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-t.C:
		case <-u.wake:
		}
		for {
			j := u.next()
			if j == nil {
				break
			}
			u.send(j)
		}
	}
}

func (u *Uploader) next() *job {
	u.mu.Lock()
	defer u.mu.Unlock()
	sort.SliceStable(u.jobs, func(a, b int) bool { return u.jobs[a].Upload.Start.Before(u.jobs[b].Upload.Start) })
	now := time.Now()
	for _, j := range u.jobs {
		if !now.Before(j.NextAt) {
			j.NextAt = now.Add(time.Hour) // claimed
			return j
		}
	}
	return nil
}

func (u *Uploader) remove(j *job) {
	u.mu.Lock()
	for i, x := range u.jobs {
		if x == j {
			u.jobs = append(u.jobs[:i], u.jobs[i+1:]...)
			break
		}
	}
	u.mu.Unlock()
}

func (u *Uploader) server(name string) (thinline.Server, bool) {
	for _, s := range u.store.Get().Servers {
		if s.Name == name {
			return s, true
		}
	}
	return thinline.Server{}, false
}

func (u *Uploader) send(j *job) {
	s, ok := u.server(j.Server)
	if !ok {
		u.fail(j, "server \""+j.Server+"\" is no longer in the settings")
		return
	}
	if !s.Enabled {
		u.mu.Lock()
		j.NextAt = time.Now().Add(30 * time.Second)
		u.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	msg, err := u.client.Send(ctx, s, j.Upload)
	cancel()
	if err == nil {
		u.remove(j)
		_ = os.Remove(j.fileName)
		u.mu.Lock()
		u.sent++
		u.mu.Unlock()
		u.done(j.CallID, j.Server, "sent", msg)
		return
	}
	var te *thinline.Error
	perm := errors.As(err, &te) && te.Permanent
	j.Tries++
	j.LastErr = err.Error()
	if perm || time.Since(j.Upload.Start) > maxAge {
		u.fail(j, err.Error())
		return
	}
	u.mu.Lock()
	j.NextAt = time.Now().Add(backoff(j.Tries))
	u.mu.Unlock()
	_ = writeJob(j)
	u.log.Warnf("upload to %s (TG %d): %v; retry %d in %s", j.Server, j.Upload.Talkgroup, err, j.Tries, backoff(j.Tries))
	u.done(j.CallID, j.Server, "retrying", err.Error())
}

func (u *Uploader) fail(j *job, why string) {
	u.remove(j)
	_, failed := u.dirs()
	j.LastErr = why
	old := j.fileName
	j.fileName = filepath.Join(failed, filepath.Base(old))
	if err := writeJob(j); err == nil {
		_ = os.Remove(old)
	}
	u.log.Errorf("upload to %s (TG %d) failed: %s (kept in %s; use Retry failed)", j.Server, j.Upload.Talkgroup, why, failed)
	u.done(j.CallID, j.Server, "failed", why)
}

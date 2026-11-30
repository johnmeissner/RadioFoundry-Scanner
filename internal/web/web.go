// Package web serves the dashboard and its JSON API.
package web

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/johnmeissner/radiofoundry-scanner/internal/app"
	"github.com/johnmeissner/radiofoundry-scanner/internal/config"
)

//go:embed index.html
var indexHTML []byte

// Handler returns the dashboard's routes.
func Handler(a *app.App) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(indexHTML)
	})
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, a.State(100))
	})
	mux.HandleFunc("/api/devices", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, app.ListDevices())
	})
	mux.HandleFunc("/api/config", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, a.Store.Get())
			return
		}
		var c config.Config
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			httpErr(w, err)
			return
		}
		old := a.Store.Get()
		c.DataDir = old.DataDir // not editable from the page
		if err := a.Store.Set(c); err != nil {
			httpErr(w, err)
			return
		}
		a.Log.Infof("settings saved")
		if c.Mode != old.Mode || c.RadioIP != old.RadioIP || c.SerialPort != old.SerialPort ||
			c.AudioDevice != old.AudioDevice || c.PollMs != old.PollMs || c.HangTimeMs != old.HangTimeMs ||
			c.MinDurationMs != old.MinDurationMs || c.PreRollMs != old.PreRollMs {
			if a.State(0).Link.State != app.StateDisconnected {
				go a.Connect()
			}
		}
		writeJSON(w, map[string]string{"ok": "saved"})
	})
	post := func(path string, f func(r *http.Request) (any, error)) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "POST only", http.StatusMethodNotAllowed)
				return
			}
			v, err := f(r)
			if err != nil {
				httpErr(w, err)
				return
			}
			writeJSON(w, v)
		})
	}
	post("/api/connect", func(r *http.Request) (any, error) { go a.Connect(); return ok(), nil })
	post("/api/disconnect", func(r *http.Request) (any, error) { go a.Disconnect(); return ok(), nil })
	post("/api/network-mode", func(r *http.Request) (any, error) { return ok(), a.SwitchToNetwork() })
	post("/api/release-tx-inhibit", func(r *http.Request) (any, error) { return ok(), a.ReleaseInhibit() })
	post("/api/retry-failed", func(r *http.Request) (any, error) {
		return map[string]int{"requeued": a.Up.RetryFailed()}, nil
	})
	post("/api/test-upload", func(r *http.Request) (any, error) {
		idx, _ := strconv.Atoi(r.URL.Query().Get("server"))
		tg, _ := strconv.ParseUint(r.URL.Query().Get("talkgroup"), 10, 32)
		msg, err := a.TestUpload(idx, uint32(tg))
		if err != nil {
			return nil, err
		}
		a.Log.Infof("test call to talkgroup %d accepted: %s", tg, msg)
		return map[string]string{"ok": msg}, nil
	})
	mux.HandleFunc("/api/calls/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/api/calls/")
		idStr, _, _ := strings.Cut(rest, "/")
		id, err := strconv.Atoi(idStr)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		b, found := a.CallAudio(id)
		if !found {
			http.Error(w, "audio no longer kept", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "audio/wav")
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		w.Write(b)
	})
	return guard(mux)
}

// guard refuses cross-site POSTs (another web page in the browser poking the local API).
func guard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			if o := r.Header.Get("Origin"); o != "" && !strings.HasSuffix(o, "://"+r.Host) {
				http.Error(w, "cross-origin request refused", http.StatusForbidden)
				return
			}
			if r.Header.Get("X-RFS") != "1" {
				http.Error(w, "missing X-RFS header", http.StatusForbidden)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

func ok() map[string]string { return map[string]string{"ok": "ok"} }

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

func httpErr(w http.ResponseWriter, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprint(err)})
}

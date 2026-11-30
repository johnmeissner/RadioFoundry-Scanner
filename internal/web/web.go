// Package web serves the dashboard and its JSON API.
package web

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/johnmeissner/radiofoundry-scanner/internal/app"
	"github.com/johnmeissner/radiofoundry-scanner/internal/config"
	"github.com/johnmeissner/radiofoundry-scanner/internal/desktop"
)

//go:embed index.html
var indexHTML []byte

//go:embed login.html
var loginHTML []byte

// apiKeyMask stands in for a saved API key in what the browser sees; saving it back keeps the key.
const apiKeyMask = "********"

// publicConfig is the settings as the browser may see them: no API keys, no password hash.
func publicConfig(c config.Config) config.Config {
	c.PasswordHash = ""
	for i := range c.Servers {
		if c.Servers[i].APIKey != "" {
			c.Servers[i].APIKey = apiKeyMask
		}
	}
	return c
}

// Handler returns the dashboard's routes.
func Handler(a *app.App, s *Server) http.Handler {
	au := s.auth
	mux := http.NewServeMux()
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(loginHTML)
	})
	mux.HandleFunc("/api/login", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		var body struct{ Password string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		if err := au.Login(w, r, body.Password); err != nil {
			a.Log.Warnf("dashboard: login from %s refused: %v", clientIP(r), err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		a.Log.Infof("dashboard: login from %s", clientIP(r))
		writeJSON(w, ok())
	})
	mux.HandleFunc("/api/logout", func(w http.ResponseWriter, r *http.Request) {
		au.Logout(w, r)
		writeJSON(w, ok())
	})
	mux.HandleFunc("/api/access", func(w http.ResponseWriter, r *http.Request) {
		cfg := a.Store.Get()
		writeJSON(w, map[string]any{"local": au.Local(r), "listen": cfg.Listen, "https": cfg.HTTPS,
			"passwordSet": cfg.PasswordHash != "", "localNoPassword": cfg.LocalNoPassword, "urls": s.URLs(),
			"cert": s.CertInfo(), "tray": s.HasTray})
	})
	mux.HandleFunc("/api/autostart", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var body struct {
				Logon *bool `json:"logon"`
				Boot  *bool `json:"boot"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Logon != nil {
				if err := desktop.SetAutostart(*body.Logon); err != nil {
					httpErr(w, err)
					return
				}
				a.Log.Infof("start at logon: %v", *body.Logon)
			}
			if body.Boot != nil {
				if !desktop.Elevated() && !isLoopback(r) {
					httpErr(w, fmt.Errorf("change start-at-boot on the PC itself: Windows asks there for administrator permission"))
					return
				}
				if err := desktop.SetBootTask(*body.Boot, a.Store.Path()); err != nil {
					httpErr(w, err)
					return
				}
				a.Log.Infof("start at boot (scheduled task %q, as SYSTEM): %v", desktop.TaskName, *body.Boot)
				if *body.Boot {
					// the tray icon at logon attaches to the copy started at boot
					_ = desktop.SetAutostart(true)
				}
			}
		}
		logon, cmd := desktop.AutostartEnabled()
		writeJSON(w, map[string]any{"supported": desktop.Supported, "logon": logon, "command": cmd,
			"boot": desktop.BootTaskInstalled(), "elevated": desktop.Elevated(), "local": isLoopback(r)})
	})
	mux.HandleFunc("/api/quit", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		writeJSON(w, ok())
		a.Log.Infof("quit requested from %s", clientIP(r))
		if s.Quit != nil {
			go s.Quit()
		}
	})
	mux.HandleFunc("/api/password", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		var body struct{ Current, New string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		if err := au.SetPassword(w, r, body.Current, body.New); err != nil {
			httpErr(w, err)
			return
		}
		a.Log.Infof("dashboard: password changed from %s", clientIP(r))
		writeJSON(w, ok())
	})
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
		n := 100
		if v, err := strconv.Atoi(r.URL.Query().Get("calls")); err == nil && v >= 0 && v < 100 {
			n = v
		}
		st := a.State(n)
		st.Config = publicConfig(st.Config)
		writeJSON(w, st)
	})
	mux.HandleFunc("/api/devices", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, app.ListDevices())
	})
	mux.HandleFunc("/api/config", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, publicConfig(a.Store.Get()))
			return
		}
		var c config.Config
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			httpErr(w, err)
			return
		}
		old := a.Store.Get()
		c.DataDir = old.DataDir           // not editable from the page
		c.PasswordHash = old.PasswordHash // changed only through /api/password
		for i := range c.Servers {        // the mask means "keep the saved key"
			if c.Servers[i].APIKey == apiKeyMask {
				c.Servers[i].APIKey = ""
				for _, o := range old.Servers {
					if o.Name == c.Servers[i].Name || (o.URL == c.Servers[i].URL && o.URL != "") {
						c.Servers[i].APIKey = o.APIKey
						break
					}
				}
			}
		}
		if c.Listen != old.Listen {
			if _, _, err := net.SplitHostPort(c.Listen); err != nil {
				httpErr(w, fmt.Errorf("dashboard address %q: %v", c.Listen, err))
				return
			}
		}
		if err := a.Store.Set(c); err != nil {
			httpErr(w, err)
			return
		}
		a.Log.Infof("settings saved")
		if c.KeepAwake && !old.KeepAwake {
			desktop.KeepAwake()
		}
		if c.Mode != old.Mode || c.RadioIP != old.RadioIP || c.SerialPort != old.SerialPort ||
			c.AudioDevice != old.AudioDevice || c.PollMs != old.PollMs || c.HangTimeMs != old.HangTimeMs ||
			c.MinDurationMs != old.MinDurationMs || c.PreRollMs != old.PreRollMs ||
			c.FadeToleranceMs != old.FadeToleranceMs || c.DMRLog != old.DMRLog || c.MMDVMVia != old.MMDVMVia ||
			c.HotspotFreqHz != old.HotspotFreqHz || c.HotspotColorCode != old.HotspotColorCode {
			if a.State(0).Link.State != app.StateDisconnected {
				go a.Connect()
			}
		}
		writeJSON(w, map[string]string{"ok": "saved"})
		if c.Listen != old.Listen || c.HTTPS != old.HTTPS || c.HTTPSCert != old.HTTPSCert || c.HTTPSHost != old.HTTPSHost {
			go s.Apply()
		}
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
	return guard(requireAuth(au, a, mux))
}

// requireAuth lets this PC through (unless the setting says otherwise) and anyone else only with a session.
func requireAuth(au *Auth, a *app.App, h http.Handler) http.Handler {
	open := map[string]bool{"/login": true, "/api/login": true, "/api/logout": true}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if open[r.URL.Path] || au.Allowed(r) {
			w.Header().Set("X-Frame-Options", "DENY")
			h.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "log in first"})
			return
		}
		http.Redirect(w, r, "/login", http.StatusFound)
	})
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

func isLoopback(r *http.Request) bool {
	ip := clientIP(r)
	return ip != nil && ip.IsLoopback()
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

// RadioFoundry Scanner: records calls from a radio running RadioFoundry firmware and uploads them
// to ThinLine Radio (Rdio Scanner) servers. Open the dashboard at http://127.0.0.1:8095.
//
// On Windows it's a windowed program with a notification area icon; started from a command prompt it writes its
// log there too. It never opens a browser by itself: open the dashboard from the tray icon, or pass -open-browser.
// -no-browser marks a start at logon (the logon entry uses it).
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/app"
	"github.com/johnmeissner/radiofoundry-scanner/internal/config"
	"github.com/johnmeissner/radiofoundry-scanner/internal/desktop"
	"github.com/johnmeissner/radiofoundry-scanner/internal/web"
)

var version = "dev"

// service: started at boot by the scheduled task, as SYSTEM, with nobody to show anything to.
var service bool

func fatal(f string, args ...any) {
	msg := fmt.Sprintf(f, args...)
	log.Print(msg)
	if !service { // a message box in the boot session would wait forever, unseen
		desktop.Alert("RadioFoundry Scanner", msg)
	}
	os.Exit(1)
}

func main() {
	console := desktop.AttachConsole()
	cfgPath := flag.String("config", "", "settings file (default: "+filepath.Join(config.Dir(), "config.json")+")")
	listen := flag.String("listen", "", "dashboard address, overrides the setting (e.g. 0.0.0.0:8095 for the LAN)")
	noBrowser := flag.Bool("no-browser", false, "started at logon (the logon entry uses this; the browser is never opened anyway)")
	openAtStart := flag.Bool("open-browser", false, "open the dashboard in the browser at start")
	noTray := flag.Bool("no-tray", false, "no notification area icon (Windows)")
	showVersion := flag.Bool("version", false, "print the version")
	flag.BoolVar(&service, "service", false, "started at boot by the scheduled task: no tray, browser or dialogs")
	flag.Parse()
	if service {
		*noBrowser, *noTray = true, true
	}
	if *showVersion {
		fmt.Println("rfscanner", version)
		return
	}

	store, err := config.Open(*cfgPath)
	if err != nil {
		fatal("settings: %v", err)
	}
	cfg := store.Get()
	if *listen != "" {
		cfg.Listen = *listen
		_ = store.Set(cfg)
	}
	if f, err := os.OpenFile(filepath.Join(cfg.DataDir, "rfscanner.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
		if console {
			log.SetOutput(io.MultiWriter(f, os.Stderr)) // the file first: a dead console must not stop it
		} else {
			log.SetOutput(f)
		}
		defer f.Close()
	}
	log.Printf("RadioFoundry Scanner %s", version)

	// Started at logon while the start-at-boot task is set up: let the copy started at boot run things, and be
	// its tray icon.
	if *noBrowser && !service && !*noTray && desktop.Supported && desktop.BootTaskInstalled() {
		for i := 0; i < 45; i++ {
			if existing, hasTray := runningInstance(cfg); existing != "" {
				if !hasTray {
					companion(existing)
				}
				return
			}
			time.Sleep(2 * time.Second)
		}
		log.Printf("the copy started at boot isn't running: starting here")
	}

	a := app.New(store)
	srv := web.NewServer(a)
	if err := srv.Start(); err != nil {
		// already running? then just show its dashboard
		if existing, hasTray := runningInstance(cfg); existing != "" {
			log.Printf("already running at %s", existing)
			if *openAtStart {
				openBrowser(existing)
			}
			// the copy started at boot has no tray icon: this one becomes it
			if !hasTray && !service && !*noTray && desktop.Supported {
				companion(existing)
			}
			return
		}
		fatal("%v\n\nIs another program using the port? Change it with -listen.", err)
	}
	urls := srv.URLs()
	for _, u := range urls {
		log.Printf("dashboard: %s", u)
	}
	if store.Get().PasswordHash == "" && len(urls) > 1 {
		a.Log.Warnf("dashboard: other devices can't log in until you set a password (Settings > Remote)")
	}
	if cfg.KeepAwake {
		desktop.KeepAwake()
	}
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	srv.Quit = func() { quit <- os.Interrupt }
	srv.HasTray = desktop.Supported && !*noTray
	if service {
		log.Printf("started at boot (scheduled task), as %s", os.Getenv("USERNAME"))
	}
	a.Start()

	open := func() { openBrowser(localURL(srv)) }
	if desktop.Supported && !*noTray {
		tray, err := desktop.StartTray(desktop.Callbacks{
			Open:       open,
			Connect:    a.Connect,
			Disconnect: a.Disconnect,
			Exit:       func() { quit <- os.Interrupt },
			State: func() desktop.MenuState {
				st := a.State(0)
				tip := "RadioFoundry Scanner: " + st.Link.State
				if st.Live != nil {
					tip = fmt.Sprintf("RadioFoundry Scanner: hearing %d -> %d", st.Live.Meta.Src, st.Live.Meta.Dst)
				} else if st.Link.State == app.StateConnected && st.Link.Via != "" {
					tip += " (" + st.Link.Via + ")"
				}
				return desktop.MenuState{Tooltip: tip, Connected: st.Link.State != app.StateDisconnected}
			},
		})
		if err != nil {
			a.Log.Warnf("tray icon: %v", err)
		} else {
			defer tray.Close()
		}
	}
	if *openAtStart && !service {
		open()
	}

	<-quit
	log.Printf("shutting down")
	a.Disconnect() // finishes and queues the call in progress
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

// localURL is the address to open on this PC: with a Let's Encrypt certificate, its name (no warning).
func localURL(srv *web.Server) string {
	urls := srv.URLs()
	if ci := srv.CertInfo(); ci != nil && ci.Issuer != "self-signed" {
		for _, u := range urls[1:] {
			if p, err := url.Parse(u); err == nil && net.ParseIP(p.Hostname()) == nil {
				return u
			}
		}
	}
	return urls[0]
}

// localClient talks to a copy on this PC (its certificate is for a name, not 127.0.0.1).
var localClient = &http.Client{Timeout: 3 * time.Second,
	Transport: &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}

// runningInstance returns the dashboard address of a copy already running with these settings, if any, and
// whether it shows its own tray icon.
func runningInstance(cfg config.Config) (string, bool) {
	_, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return "", false
	}
	client := localClient
	schemes := []string{"http", "https"}
	if cfg.HTTPS {
		schemes = []string{"https", "http"}
	}
	for _, scheme := range schemes {
		u := fmt.Sprintf("%s://127.0.0.1:%s/", scheme, port)
		resp, err := client.Get(u + "api/access")
		if err != nil {
			continue
		}
		var acc struct{ Tray bool }
		_ = json.NewDecoder(resp.Body).Decode(&acc)
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusUnauthorized {
			return u, acc.Tray || resp.StatusCode == http.StatusUnauthorized
		}
	}
	return "", false
}

// companion shows the tray icon for the copy started at boot and controls it through its dashboard.
func companion(base string) {
	post := func(path string) {
		req, _ := http.NewRequest(http.MethodPost, base+path, strings.NewReader("{}"))
		req.Header.Set("X-RFS", "1")
		req.Header.Set("Content-Type", "application/json")
		if resp, err := localClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}
	done := make(chan struct{})
	var once sync.Once
	stop := func() { once.Do(func() { close(done) }) }
	tray, err := desktop.StartTray(desktop.Callbacks{
		Open:       func() { openBrowser(base) },
		Connect:    func() { post("api/connect") },
		Disconnect: func() { post("api/disconnect") },
		Exit: func() {
			post("api/quit") // stops the copy started at boot too (it starts again at the next boot)
			stop()
		},
		State: func() desktop.MenuState {
			resp, err := localClient.Get(base + "api/state?calls=0")
			if err != nil {
				return desktop.MenuState{Tooltip: "RadioFoundry Scanner: not running"}
			}
			defer resp.Body.Close()
			var st app.Snapshot
			if json.NewDecoder(resp.Body).Decode(&st) != nil {
				return desktop.MenuState{Tooltip: "RadioFoundry Scanner (log in to the dashboard)"}
			}
			tip := "RadioFoundry Scanner (at boot): " + st.Link.State
			if st.Live != nil {
				tip = fmt.Sprintf("RadioFoundry Scanner: hearing %d -> %d", st.Live.Meta.Src, st.Live.Meta.Dst)
			}
			return desktop.MenuState{Tooltip: tip, Connected: st.Link.State != app.StateDisconnected}
		},
	})
	if err != nil {
		log.Printf("tray icon: %v", err)
		return
	}
	defer tray.Close()
	// stay while the copy started at boot does
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			if resp, err := localClient.Get(base + "api/access"); err == nil {
				resp.Body.Close()
				continue
			}
			return
		}
	}
}

func openBrowser(u string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	case "darwin":
		cmd = exec.Command("open", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	_ = cmd.Start()
}

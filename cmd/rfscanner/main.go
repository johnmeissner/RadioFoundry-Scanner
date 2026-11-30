// RadioFoundry Scanner: records calls from a radio running RadioFoundry firmware and uploads them
// to ThinLine Radio (Rdio Scanner) servers. Open the dashboard at http://127.0.0.1:8095.
//
// On Windows it's a windowed program with a notification area icon; started from a command prompt it writes its
// log there too. -no-browser (what the start-at-logon entry uses) starts it without opening the dashboard.
package main

import (
	"context"
	"crypto/tls"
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
	"syscall"
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/app"
	"github.com/johnmeissner/radiofoundry-scanner/internal/config"
	"github.com/johnmeissner/radiofoundry-scanner/internal/desktop"
	"github.com/johnmeissner/radiofoundry-scanner/internal/web"
)

var version = "dev"

func fatal(f string, args ...any) {
	msg := fmt.Sprintf(f, args...)
	log.Print(msg)
	desktop.Alert("RadioFoundry Scanner", msg)
	os.Exit(1)
}

func main() {
	console := desktop.AttachConsole()
	cfgPath := flag.String("config", "", "settings file (default: "+filepath.Join(config.Dir(), "config.json")+")")
	listen := flag.String("listen", "", "dashboard address, overrides the setting (e.g. 0.0.0.0:8095 for the LAN)")
	noBrowser := flag.Bool("no-browser", false, "don't open the dashboard in the browser (start at logon uses this)")
	noTray := flag.Bool("no-tray", false, "no notification area icon (Windows)")
	showVersion := flag.Bool("version", false, "print the version")
	flag.Parse()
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

	a := app.New(store)
	srv := web.NewServer(a)
	if err := srv.Start(); err != nil {
		// already running? then just show its dashboard
		if existing := runningInstance(cfg); existing != "" {
			log.Printf("already running at %s", existing)
			if !*noBrowser {
				openBrowser(existing)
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
	a.Start()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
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
	if !*noBrowser {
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

// runningInstance returns the dashboard address of a copy already running with these settings, if any.
func runningInstance(cfg config.Config) string {
	_, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return ""
	}
	client := &http.Client{Timeout: 2 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} // only asks localhost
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
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusUnauthorized {
			return u
		}
	}
	return ""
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

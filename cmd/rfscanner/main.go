// RadioFoundry Scanner: records calls from a radio running RadioFoundry firmware and uploads them
// to ThinLine Radio (Rdio Scanner) servers. Open the dashboard at http://127.0.0.1:8095.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/app"
	"github.com/johnmeissner/radiofoundry-scanner/internal/config"
	"github.com/johnmeissner/radiofoundry-scanner/internal/web"
)

var version = "dev"

func main() {
	cfgPath := flag.String("config", "", "settings file (default: "+filepath.Join(config.Dir(), "config.json")+")")
	listen := flag.String("listen", "", "dashboard address, overrides the setting (e.g. 0.0.0.0:8095 for the LAN)")
	noBrowser := flag.Bool("no-browser", false, "don't open the dashboard in the browser")
	showVersion := flag.Bool("version", false, "print the version")
	flag.Parse()
	if *showVersion {
		fmt.Println("rfscanner", version)
		return
	}

	store, err := config.Open(*cfgPath)
	if err != nil {
		log.Fatalf("settings: %v", err)
	}
	cfg := store.Get()
	if *listen != "" {
		cfg.Listen = *listen
		_ = store.Set(cfg)
	}
	if f, err := os.OpenFile(filepath.Join(cfg.DataDir, "rfscanner.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
		log.SetOutput(io.MultiWriter(os.Stderr, f))
		defer f.Close()
	}
	log.Printf("RadioFoundry Scanner %s", version)

	a := app.New(store)
	srv := web.NewServer(a)
	if err := srv.Start(); err != nil {
		log.Fatalf("%v (is RadioFoundry Scanner already running?)", err)
	}
	urls := srv.URLs()
	url := urls[0]
	for _, u := range urls {
		log.Printf("dashboard: %s", u)
	}
	if store.Get().PasswordHash == "" && len(urls) > 1 {
		a.Log.Warnf("dashboard: other devices can't log in until you set a password (Settings > Remote)")
	}
	a.Start()
	if !*noBrowser {
		openBrowser(url)
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	log.Printf("shutting down")
	a.Disconnect() // finishes and queues the call in progress
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}

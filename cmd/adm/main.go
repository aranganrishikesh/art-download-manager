package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

var theApp *App

// onEndSession runs when Windows signs out or shuts down while ADM is running.
var onEndSession func()

func main() {
	for _, a := range os.Args[1:] {
		if a == "--quit" { // used by the installer and uninstaller
			quitRunning(NewConfig(filepath.Join(appDir(), "settings.json")).Get().BridgePort)
			return
		}
	}
	home := appDir()
	if f, err := os.OpenFile(filepath.Join(home, "adm.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644); err == nil {
		log.SetOutput(f)
	}
	cfg := NewConfig(filepath.Join(home, "settings.json"))
	port := cfg.Get().BridgePort
	if otherInstance(port) {
		return // the running copy brings its window forward
	}
	mgr := NewManager(cfg, filepath.Join(home, "downloads.json"))
	token := os.Getenv("ADM_TOKEN")
	if token == "" {
		b := make([]byte, 16)
		rand.Read(b)
		token = hex.EncodeToString(b)
	}
	app := NewApp(cfg, mgr, token)
	l, err := app.Listen()
	if err != nil {
		showError(AppFullName, fmt.Sprintf("Art Download Manager (ADM) could not start its browser connection on port %d.\n\n%v\n\n"+
			"Another program is using this port. Close it, or change the port in settings.json and in the extension's settings.", port, err))
		mgr.Shutdown()
		return
	}
	app.Serve(l)
	theApp = app
	onEndSession = func() { // Windows is signing out or shutting down: save everything now
		app.Close()
		mgr.Shutdown()
	}
	log.Printf("ADM %s listening on 127.0.0.1:%d", AppVersion, port)
	minimized := false
	for _, a := range os.Args[1:] {
		if a == "--minimized" || a == "--background" {
			minimized = true
		}
	}
	if !minimized {
		go app.ShowMain()
	}
	runMainLoop(app) // blocks until Exit
	app.Close()
	mgr.Shutdown()
}

// otherInstance returns true if ADM already runs on this port (and asks it to show its window).
func otherInstance(port int) bool {
	c := &http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d/ping", port))
	if err != nil {
		return false
	}
	var v map[string]any
	json.NewDecoder(resp.Body).Decode(&v)
	resp.Body.Close()
	if v["app"] != AppName {
		return false
	}
	r, err := c.Post(fmt.Sprintf("http://127.0.0.1:%d/show", port), "application/json", bytes.NewReader([]byte("{}")))
	if err == nil {
		r.Body.Close()
	}
	return true
}

// quitRunning asks a running ADM to exit and waits (up to 10 s) until it has saved and closed.
func quitRunning(port int) {
	c := &http.Client{Timeout: 3 * time.Second}
	addr := fmt.Sprintf("http://127.0.0.1:%d", port)
	r, err := c.Post(addr+"/quit", "application/json", bytes.NewReader([]byte("{}")))
	if err != nil {
		return // not running
	}
	r.Body.Close()
	if r.StatusCode != 200 {
		return // an older ADM without /quit
	}
	for i := 0; i < 100; i++ {
		time.Sleep(100 * time.Millisecond)
		if resp, err := c.Get(addr + "/ping"); err != nil {
			return
		} else {
			resp.Body.Close()
		}
	}
}

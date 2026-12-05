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

func main() {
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

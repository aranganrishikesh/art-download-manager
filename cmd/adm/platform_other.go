//go:build !windows

package main

// Non-Windows stand-ins, used to run and test the app on Linux/macOS.

import (
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
)

var quitCh = make(chan struct{}, 1)

func askYesNo(title, msg string) bool {
	log.Printf("approval asked (%s) - refused (no dialog on this platform; set ADM_AUTO_APPROVE=1 for tests)", title)
	return false
}

func showError(title, msg string) {
	log.Printf("%s: %s", title, msg)
	os.Stderr.WriteString(msg + "\n")
}

func openAppWindow(url string, w, h int) {
	if os.Getenv("ADM_NO_WINDOW") == "1" {
		return
	}
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	exec.Command(opener, url).Start()
}

func focusAppWindow(prefix string) bool { return false }

func openPath(p string) error {
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	return exec.Command(opener, p).Start()
}

func revealInFolder(p string) {
	if st, err := os.Stat(p); err == nil && !st.IsDir() {
		p = filepath.Dir(p)
	}
	openPath(p)
}

func pickFolder(initial string) string { return "" }

func pickFile(title string) string { return "" }

func notify(title, msg string, onClick func()) { log.Printf("notify: %s: %s", title, msg) }

func powerAction(action string) { log.Printf("power action %q skipped on this platform", action) }

func hideWindow(cmd *exec.Cmd) {}

func runMainLoop(app *App) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	select {
	case <-sig:
	case <-quitCh:
	}
}

func quitApp() {
	select {
	case quitCh <- struct{}{}:
	default:
	}
}

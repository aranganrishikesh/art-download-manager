//go:build windows

package main

// Windows integration using only standard Win32 calls: a notification-area
// (tray) icon with a menu, balloon notifications, a Yes/No prompt, a folder
// picker, opening files, and showing the app window in Edge/Chrome app mode.

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

func init() {
	// the tray window and its message loop must live on the main OS thread
	runtime.LockOSThread()
}

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	ole32    = syscall.NewLazyDLL("ole32.dll")
	powrprof = syscall.NewLazyDLL("powrprof.dll")

	pMessageBoxW            = user32.NewProc("MessageBoxW")
	pRegisterClassExW       = user32.NewProc("RegisterClassExW")
	pCreateWindowExW        = user32.NewProc("CreateWindowExW")
	pDefWindowProcW         = user32.NewProc("DefWindowProcW")
	pDestroyWindow          = user32.NewProc("DestroyWindow")
	pGetMessageW            = user32.NewProc("GetMessageW")
	pTranslateMessage       = user32.NewProc("TranslateMessage")
	pDispatchMessageW       = user32.NewProc("DispatchMessageW")
	pPostQuitMessage        = user32.NewProc("PostQuitMessage")
	pPostMessageW           = user32.NewProc("PostMessageW")
	pLoadImageW             = user32.NewProc("LoadImageW")
	pCreatePopupMenu        = user32.NewProc("CreatePopupMenu")
	pAppendMenuW            = user32.NewProc("AppendMenuW")
	pTrackPopupMenu         = user32.NewProc("TrackPopupMenu")
	pDestroyMenu            = user32.NewProc("DestroyMenu")
	pSetForegroundWindow    = user32.NewProc("SetForegroundWindow")
	pGetForegroundWindow    = user32.NewProc("GetForegroundWindow")
	pGetCursorPos           = user32.NewProc("GetCursorPos")
	pRegisterWindowMessageW = user32.NewProc("RegisterWindowMessageW")
	pEnumWindows            = user32.NewProc("EnumWindows")
	pGetWindowTextW         = user32.NewProc("GetWindowTextW")
	pIsWindowVisible        = user32.NewProc("IsWindowVisible")
	pIsIconic               = user32.NewProc("IsIconic")
	pShowWindow             = user32.NewProc("ShowWindow")
	pGetSystemMetrics       = user32.NewProc("GetSystemMetrics")
	pGetDpiForSystem        = user32.NewProc("GetDpiForSystem")
	pShellNotifyIconW       = shell32.NewProc("Shell_NotifyIconW")
	pShellExecuteW          = shell32.NewProc("ShellExecuteW")
	pSHBrowseForFolderW     = shell32.NewProc("SHBrowseForFolderW")
	pSHGetPathFromIDListW   = shell32.NewProc("SHGetPathFromIDListW")
	comdlg32                = syscall.NewLazyDLL("comdlg32.dll")
	pGetOpenFileNameW       = comdlg32.NewProc("GetOpenFileNameW")
	pGetModuleHandleW       = kernel32.NewProc("GetModuleHandleW")
	pCreateMutexW           = kernel32.NewProc("CreateMutexW")
	pCoInitializeEx         = ole32.NewProc("CoInitializeEx")
	pCoUninitialize         = ole32.NewProc("CoUninitialize")
	pCoTaskMemFree          = ole32.NewProc("CoTaskMemFree")
	pSetSuspendState        = powrprof.NewProc("SetSuspendState")
)

const (
	wmDestroy       = 0x0002
	wmQueryEndSess  = 0x0011
	wmEndSession    = 0x0016
	wmCommand       = 0x0111
	wmNull          = 0x0000
	wmUser          = 0x0400
	wmApp           = 0x8000
	wmTray          = wmApp + 1
	wmQuit          = wmApp + 2
	wmLButtonUp     = 0x0202
	wmLDblClk       = 0x0203
	wmRButtonUp     = 0x0205
	wmContext       = 0x007B
	ninSelect       = wmUser + 0
	ninKeySel       = wmUser + 1
	ninBalloonClick = wmUser + 5

	nimAdd     = 0
	nimModify  = 1
	nimDelete  = 2
	nifMessage = 0x1
	nifIcon    = 0x2
	nifTip     = 0x4
	nifInfo    = 0x10
	niifInfo   = 0x1
	niifError  = 0x3

	mbOK          = 0x0
	mbYesNo       = 0x4
	mbIconError   = 0x10
	mbIconQuest   = 0x20
	mbSystemModal = 0x1000
	mbSetFg       = 0x10000
	mbTopmost     = 0x40000
	idYes         = 6

	tpmRightButton = 0x0002
	tpmReturnCmd   = 0x0100
	tpmNoNotify    = 0x0080
	mfString       = 0x0
	mfSeparator    = 0x800

	menuOpen      = 1
	menuAdd       = 2
	menuStopAll   = 3
	menuStartQ    = 4
	menuExtension = 5
	menuExit      = 9
)

type notifyIconData struct {
	CbSize           uint32
	HWnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         [16]byte
	HBalloonIcon     uintptr
}

type wndClassEx struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type point struct{ X, Y int32 }

type msg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
	Private uint32
}

type browseInfo struct {
	HwndOwner      uintptr
	PidlRoot       uintptr
	PszDisplayName *uint16
	LpszTitle      *uint16
	UlFlags        uint32
	Lpfn           uintptr
	LParam         uintptr
	IImage         int32
}

func u16(s string) *uint16 {
	p, err := syscall.UTF16PtrFromString(strings.ReplaceAll(s, "\x00", ""))
	if err != nil {
		p, _ = syscall.UTF16PtrFromString("?")
	}
	return p
}

func copyU16(dst []uint16, s string) {
	w, _ := syscall.UTF16FromString(strings.ReplaceAll(s, "\x00", ""))
	if len(w) > len(dst) {
		w = w[:len(dst)]
		w[len(w)-1] = 0
	}
	copy(dst, w)
}

// ---------------------------------------------------------------------------
// dialogs
// ---------------------------------------------------------------------------
func askYesNo(title, text string) bool {
	r, _, _ := pMessageBoxW.Call(0, uintptr(unsafe.Pointer(u16(text))), uintptr(unsafe.Pointer(u16(title))),
		mbYesNo|mbIconQuest|mbSetFg|mbTopmost|mbSystemModal)
	return r == idYes
}

func showError(title, text string) {
	pMessageBoxW.Call(0, uintptr(unsafe.Pointer(u16(text))), uintptr(unsafe.Pointer(u16(title))),
		mbOK|mbIconError|mbSetFg|mbTopmost)
}

func pickFolder(initial string) string {
	out := make(chan string, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		pCoInitializeEx.Call(0, 0x2) // apartment threaded
		defer pCoUninitialize.Call()
		owner, _, _ := pGetForegroundWindow.Call()
		var display [1024]uint16
		bi := browseInfo{HwndOwner: owner, PszDisplayName: &display[0], LpszTitle: u16("Choose the folder for your downloads"),
			UlFlags: 0x1 | 0x10 | 0x40} // RETURNONLYFSDIRS | EDITBOX | NEWDIALOGSTYLE
		pidl, _, _ := pSHBrowseForFolderW.Call(uintptr(unsafe.Pointer(&bi)))
		if pidl == 0 {
			out <- ""
			return
		}
		var buf [1024]uint16
		pSHGetPathFromIDListW.Call(pidl, uintptr(unsafe.Pointer(&buf[0])))
		pCoTaskMemFree.Call(pidl)
		out <- syscall.UTF16ToString(buf[:])
	}()
	return <-out
}

type openFileName struct {
	LStructSize       uint32
	HwndOwner         uintptr
	HInstance         uintptr
	LpstrFilter       *uint16
	LpstrCustomFilter *uint16
	NMaxCustFilter    uint32
	NFilterIndex      uint32
	LpstrFile         *uint16
	NMaxFile          uint32
	LpstrFileTitle    *uint16
	NMaxFileTitle     uint32
	LpstrInitialDir   *uint16
	LpstrTitle        *uint16
	Flags             uint32
	NFileOffset       uint16
	NFileExtension    uint16
	LpstrDefExt       *uint16
	LCustData         uintptr
	LpfnHook          uintptr
	LpTemplateName    *uint16
	PvReserved        uintptr
	DwReserved        uint32
	FlagsEx           uint32
}

// pickFile shows the standard Windows "Open" dialog and returns the chosen path ("" if cancelled).
func pickFile(title string) string {
	out := make(chan string, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		owner, _, _ := pGetForegroundWindow.Call()
		buf := make([]uint16, 4096)
		filter := utf16.Encode([]rune("All files\x00*.*\x00\x00")) // double-NUL terminated list
		if title == "" {
			title = "Choose a file"
		}
		ofn := openFileName{HwndOwner: owner, LpstrFilter: &filter[0], LpstrFile: &buf[0], NMaxFile: uint32(len(buf)),
			LpstrTitle: u16(title), Flags: 0x00001000 | 0x00000800 | 0x00080000 | 0x00000008} // FILEMUSTEXIST|PATHMUSTEXIST|EXPLORER|NOCHANGEDIR
		ofn.LStructSize = uint32(unsafe.Sizeof(ofn))
		r, _, _ := pGetOpenFileNameW.Call(uintptr(unsafe.Pointer(&ofn)))
		if r == 0 {
			out <- ""
			return
		}
		out <- syscall.UTF16ToString(buf)
	}()
	return <-out
}

// ---------------------------------------------------------------------------
// files and windows
// ---------------------------------------------------------------------------
func shellOpen(target string) error {
	r, _, _ := pShellExecuteW.Call(0, uintptr(unsafe.Pointer(u16("open"))), uintptr(unsafe.Pointer(u16(target))), 0, 0, 1)
	if r <= 32 {
		return fmt.Errorf("Windows could not open %s (code %d)", target, r)
	}
	return nil
}

func openPath(p string) error {
	if _, err := os.Stat(p); err != nil {
		return fmt.Errorf("the file was moved or deleted: %s", p)
	}
	return shellOpen(p)
}

func revealInFolder(p string) {
	if st, err := os.Stat(p); err == nil && !st.IsDir() {
		cmd := exec.Command(filepath.Join(os.Getenv("WINDIR"), "explorer.exe"))
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `explorer.exe /select,"` + p + `"`}
		if cmd.Start() == nil {
			go cmd.Wait()
			return
		}
	}
	dir := p
	if st, err := os.Stat(p); err != nil || !st.IsDir() {
		dir = filepath.Dir(p)
	}
	os.MkdirAll(dir, 0o755)
	shellOpen(dir)
}

func findBrowser() string {
	var cands []string
	for _, env := range []string{"ProgramFiles(x86)", "ProgramFiles", "LOCALAPPDATA"} {
		if base := os.Getenv(env); base != "" {
			cands = append(cands,
				filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe"),
				filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe"))
		}
	}
	for _, c := range cands {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

// openAppWindow shows one of ADM's windows: Edge (or Chrome) in "app" mode with
// a private profile, so it looks like a normal desktop window without browser bars.
func openAppWindow(url string, w, h int) {
	browser := findBrowser()
	if browser == "" {
		shellOpen(url) // fall back to the default browser
		return
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		cache = os.TempDir()
	}
	profile := filepath.Join(cache, AppName, "window")
	args := []string{"--app=" + url, "--user-data-dir=" + profile, fmt.Sprintf("--window-size=%d,%d", w, h),
		"--no-first-run", "--no-default-browser-check", "--disable-sync", "--disable-features=Translate"}
	sw, _, _ := pGetSystemMetrics.Call(0)
	sh, _, _ := pGetSystemMetrics.Call(1)
	scale := 1.0
	if pGetDpiForSystem.Find() == nil {
		if dpi, _, _ := pGetDpiForSystem.Call(); dpi > 0 {
			scale = float64(dpi) / 96.0
		}
	}
	if sw > 0 && sh > 0 {
		x := int((float64(sw)/scale - float64(w)) / 2)
		y := int((float64(sh)/scale - float64(h)) / 2.4)
		args = append(args, fmt.Sprintf("--window-position=%d,%d", max(0, x), max(0, y)))
	}
	cmd := exec.Command(browser, args...)
	if err := cmd.Start(); err != nil {
		log.Printf("could not start %s: %v", browser, err)
		shellOpen(url)
		return
	}
	go cmd.Wait()
}

var (
	enumMu     sync.Mutex
	enumPrefix string
	enumFound  uintptr
	enumCB     = syscall.NewCallback(func(hwnd, lparam uintptr) uintptr {
		if v, _, _ := pIsWindowVisible.Call(hwnd); v == 0 {
			return 1
		}
		var buf [256]uint16
		pGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), 256)
		if strings.HasPrefix(syscall.UTF16ToString(buf[:]), enumPrefix) {
			enumFound = hwnd
			return 0
		}
		return 1
	})
)

func focusAppWindow(prefix string) bool {
	enumMu.Lock()
	defer enumMu.Unlock()
	enumPrefix, enumFound = prefix, 0
	pEnumWindows.Call(enumCB, 0)
	if enumFound == 0 {
		return false
	}
	if ic, _, _ := pIsIconic.Call(enumFound); ic != 0 {
		pShowWindow.Call(enumFound, 9) // SW_RESTORE
	}
	pSetForegroundWindow.Call(enumFound)
	return true
}

func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}

func powerAction(action string) {
	switch action {
	case "shutdown":
		cmd := exec.Command(filepath.Join(os.Getenv("WINDIR"), "System32", "shutdown.exe"), "/s", "/t", "60", "/c",
			"ADM finished the download queue. Windows will shut down in 60 seconds (run 'shutdown /a' to cancel).")
		hideWindow(cmd)
		cmd.Start()
	case "sleep":
		if pSetSuspendState.Find() == nil {
			pSetSuspendState.Call(0, 0, 0)
		}
	}
}

// ---------------------------------------------------------------------------
// tray icon + message loop
// ---------------------------------------------------------------------------
var (
	trayMu         sync.Mutex
	trayHwnd       uintptr
	trayIcon       uintptr
	taskbarCreated uintptr
	balloonAction  func()
	lastOpen       time.Time
)

func baseNID() notifyIconData {
	var n notifyIconData
	n.CbSize = uint32(unsafe.Sizeof(n))
	n.HWnd = trayHwnd
	n.UID = 1
	return n
}

func addTrayIcon() {
	n := baseNID()
	n.UFlags = nifMessage | nifIcon | nifTip
	n.UCallbackMessage = wmTray
	n.HIcon = trayIcon
	copyU16(n.SzTip[:], AppFullName)
	pShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&n)))
}

func notify(title, text string, onClick func()) {
	trayMu.Lock()
	defer trayMu.Unlock()
	if trayHwnd == 0 {
		return
	}
	balloonAction = onClick
	n := baseNID()
	n.UFlags = nifInfo
	copyU16(n.SzInfoTitle[:], title)
	copyU16(n.SzInfo[:], text)
	n.DwInfoFlags = niifInfo
	if strings.Contains(strings.ToLower(title), "fail") {
		n.DwInfoFlags = niifError
	}
	pShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&n)))
}

func showTrayMenu(hwnd uintptr) {
	m, _, _ := pCreatePopupMenu.Call()
	if m == 0 {
		return
	}
	defer pDestroyMenu.Call(m)
	add := func(id int, text string) {
		pAppendMenuW.Call(m, mfString, uintptr(id), uintptr(unsafe.Pointer(u16(text))))
	}
	add(menuOpen, "Open Art Download Manager")
	add(menuAdd, "Add URL...")
	pAppendMenuW.Call(m, mfSeparator, 0, 0)
	add(menuStartQ, "Start queue")
	add(menuStopAll, "Stop all downloads")
	pAppendMenuW.Call(m, mfSeparator, 0, 0)
	add(menuExtension, "Install browser extension...")
	pAppendMenuW.Call(m, mfSeparator, 0, 0)
	add(menuExit, "Exit")
	var pt point
	pGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	pSetForegroundWindow.Call(hwnd)
	cmd, _, _ := pTrackPopupMenu.Call(m, tpmRightButton|tpmReturnCmd|tpmNoNotify, uintptr(pt.X), uintptr(pt.Y), 0, hwnd, 0)
	pPostMessageW.Call(hwnd, wmNull, 0, 0)
	app := theApp
	switch cmd {
	case menuOpen:
		go app.ShowMain()
	case menuAdd:
		go openAppWindow(app.uiURL("#add"), 1180, 720)
	case menuStartQ:
		go app.mgr.StartQueue()
	case menuStopAll:
		go app.mgr.StopAll()
	case menuExtension:
		go func() {
			if p, err := exportExtension(); err == nil {
				revealInFolder(p)
				go openAppWindow(app.uiURL("#extension"), 1180, 720)
			}
		}()
	case menuExit:
		quitApp()
	}
}

var wndProc = syscall.NewCallback(func(hwnd, umsg, wparam, lparam uintptr) uintptr {
	switch {
	case umsg == wmTray:
		switch lparam & 0xFFFF {
		case wmLButtonUp, wmLDblClk, ninSelect, ninKeySel:
			if time.Since(lastOpen) > 700*time.Millisecond {
				lastOpen = time.Now()
				if theApp != nil {
					go theApp.ShowMain()
				}
			}
		case wmRButtonUp, wmContext:
			if theApp != nil {
				showTrayMenu(hwnd)
			}
		case ninBalloonClick:
			trayMu.Lock()
			act := balloonAction
			trayMu.Unlock()
			if act != nil {
				go act()
			}
		}
		return 0
	case umsg == wmQuit:
		n := baseNID()
		pShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&n)))
		pDestroyWindow.Call(hwnd)
		return 0
	case umsg == wmDestroy:
		pPostQuitMessage.Call(0)
		return 0
	case umsg == wmQueryEndSess:
		return 1 // fine to sign out; we save on WM_ENDSESSION
	case umsg == wmEndSession:
		if wparam != 0 && onEndSession != nil {
			onEndSession()
		}
		return 0
	case taskbarCreated != 0 && umsg == taskbarCreated:
		addTrayIcon() // Explorer restarted
		return 0
	}
	r, _, _ := pDefWindowProcW.Call(hwnd, umsg, wparam, lparam)
	return r
})

func runMainLoop(app *App) {
	// lets the installer and uninstaller see that ADM is running
	pCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(u16("ArtDownloadManager.Running"))))
	hinst, _, _ := pGetModuleHandleW.Call(0)
	cls := u16("ADMTrayWindow")
	wc := wndClassEx{LpfnWndProc: wndProc, HInstance: hinst, LpszClassName: cls}
	wc.CbSize = uint32(unsafe.Sizeof(wc))
	if r, _, err := pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		log.Printf("RegisterClassEx failed: %v", err)
	}
	hwnd, _, err := pCreateWindowExW.Call(0, uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(u16("ADM"))),
		0, 0, 0, 0, 0, 0, 0, hinst, 0)
	if hwnd == 0 {
		log.Printf("CreateWindowEx failed: %v", err)
		select {} // keep serving without a tray icon
	}
	taskbarCreated, _, _ = pRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(u16("TaskbarCreated"))))
	cx, _, _ := pGetSystemMetrics.Call(49) // SM_CXSMICON
	cy, _, _ := pGetSystemMetrics.Call(50)
	trayIcon, _, _ = pLoadImageW.Call(hinst, 1, 1, cx, cy, 0) // icon resource #1
	trayMu.Lock()
	trayHwnd = hwnd
	trayMu.Unlock()
	addTrayIcon()

	var m msg
	for {
		r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		pDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	trayMu.Lock()
	trayHwnd = 0
	trayMu.Unlock()
}

func quitApp() {
	trayMu.Lock()
	h := trayHwnd
	trayMu.Unlock()
	if h == 0 {
		os.Exit(0)
	}
	pPostMessageW.Call(h, wmQuit, 0, 0)
}

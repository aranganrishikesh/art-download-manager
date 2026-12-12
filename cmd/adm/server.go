package main

// Local HTTP server on 127.0.0.1 only. It serves three things:
//   1. the browser-extension API (/ping /config /hello /add /batch /probe /show),
//      the same API the extension already speaks;
//   2. the app window's API (/api/...), protected by a random per-run token;
//   3. the app window's files (/ui/...), embedded in the exe.
//
// Web pages cannot drive it: the Host header must be 127.0.0.1/localhost
// (blocks DNS rebinding), extension calls must come from an approved
// chrome-extension:// origin, and UI calls need the secret token.

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"

	adm "github.com/aranganrishikesh/art-download-manager"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var extSchemes = []string{"chrome-extension://", "moz-extension://", "extension://", "safari-web-extension://"}

type pendingItem struct {
	it      *Item
	created time.Time
}

type pendingBatch struct {
	items   []*Item
	created time.Time
}

type App struct {
	cfg   *Config
	mgr   *Manager
	token string
	port  int
	srv   *http.Server

	mu      sync.Mutex
	pending map[string]*pendingItem
	batches map[string]*pendingBatch

	approveMu   sync.Mutex
	lastUIPoll  atomic.Int64
	noWindow    bool
	autoApprove bool
}

func NewApp(cfg *Config, mgr *Manager, token string) *App {
	a := &App{cfg: cfg, mgr: mgr, token: token, port: cfg.Get().BridgePort,
		pending: map[string]*pendingItem{}, batches: map[string]*pendingBatch{},
		noWindow: os.Getenv("ADM_NO_WINDOW") == "1", autoApprove: os.Getenv("ADM_AUTO_APPROVE") == "1"}
	mgr.OnComplete = func(v ItemView) {
		if a.cfg.Get().ShowCompleteNotice {
			path := v.Path
			notify("Download complete", v.Filename, func() { revealInFolder(path) })
		}
	}
	mgr.OnError = func(v ItemView) {
		notify("Download failed", v.Filename+": "+v.Error, func() { a.ShowMain() })
	}
	go a.gc()
	return a
}

func (a *App) Listen() (net.Listener, error) {
	return net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", a.port))
}

func (a *App) Serve(l net.Listener) {
	mux := http.NewServeMux()
	// extension API
	mux.HandleFunc("/ping", a.hPing)
	mux.HandleFunc("/config", a.hConfig)
	mux.HandleFunc("/hello", a.ext(a.hHello, false))
	mux.HandleFunc("/add", a.ext(a.hAdd, true))
	mux.HandleFunc("/batch", a.ext(a.hBatch, true))
	mux.HandleFunc("/probe", a.ext(a.hExtProbe, true))
	mux.HandleFunc("/show", a.hShow)
	mux.HandleFunc("/quit", a.hQuit)
	// UI API
	mux.HandleFunc("/api/", a.hAPI)
	// UI files
	sub, _ := fs.Sub(adm.UI, "ui")
	fileServer := http.StripPrefix("/ui/", http.FileServer(http.FS(sub)))
	mux.Handle("/ui/", noCache(fileServer))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/ui/", http.StatusFound)
			return
		}
		http.NotFound(w, r)
	})
	a.srv = &http.Server{Handler: a.guard(mux), ReadHeaderTimeout: 10 * time.Second}
	go a.srv.Serve(l)
}

func (a *App) Close() {
	if a.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		a.srv.Shutdown(ctx)
	}
}

func noCache(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; connect-src 'self'")
		h.ServeHTTP(w, r)
	})
}

// guard rejects requests whose Host is not us (DNS rebinding).
func (a *App) guard(h http.Handler) http.Handler {
	allowed := map[string]bool{fmt.Sprintf("127.0.0.1:%d", a.port): true, fmt.Sprintf("localhost:%d", a.port): true}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowed[r.Host] {
			writeJSON(w, 403, map[string]any{"error": "bad host"})
			return
		}
		h.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func extOrigin(r *http.Request) string {
	o := r.Header.Get("Origin")
	for _, s := range extSchemes {
		if strings.HasPrefix(o, s) {
			return o
		}
	}
	return ""
}

func readBody(r *http.Request, v any) error {
	if !strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		return errors.New("json only")
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return err
	}
	if len(b) == 0 {
		b = []byte("{}")
	}
	return json.Unmarshal(b, v)
}

// ---------------------------------------------------------------------------
// extension API
// ---------------------------------------------------------------------------
func (a *App) hPing(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"app": AppName, "version": AppVersion, "ok": true})
}

func (a *App) hConfig(w http.ResponseWriter, r *http.Request) {
	s := a.cfg.Get()
	o := extOrigin(r)
	if o != "" {
		w.Header().Set("Access-Control-Allow-Origin", o)
	}
	writeJSON(w, 200, map[string]any{"capture_exts": s.CaptureExts, "capture_min_kb": s.CaptureMinKB,
		"approved": o != "" && s.IsApproved(o)})
}

func (a *App) hShow(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		writeJSON(w, 405, map[string]any{"error": "POST only"})
		return
	}
	o := r.Header.Get("Origin")
	if o != "" && !(extOrigin(r) != "" && a.cfg.Get().IsApproved(o)) {
		writeJSON(w, 403, map[string]any{"error": "not allowed"})
		return
	}
	go a.ShowMain()
	writeJSON(w, 200, map[string]any{"ok": true})
}

// hQuit lets "ADM.exe --quit" (the installer) close a running copy. Web pages and
// extensions always send an Origin header with a POST, so only local programs get here.
func (a *App) hQuit(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" || r.Header.Get("Origin") != "" {
		writeJSON(w, 403, map[string]any{"error": "not allowed"})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
	go quitApp()
}

type extHandler func(w http.ResponseWriter, r *http.Request, origin string, body map[string]any)

func (a *App) ext(h extHandler, needApproval bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		origin := extOrigin(r)
		if r.Method == "OPTIONS" {
			if origin == "" {
				w.WriteHeader(403)
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			w.WriteHeader(204)
			return
		}
		if r.Method != "POST" {
			writeJSON(w, 405, map[string]any{"error": "POST only"})
			return
		}
		if origin == "" {
			writeJSON(w, 403, map[string]any{"error": "only the ADM browser extension may call this"})
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		var body map[string]any
		if err := readBody(r, &body); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		if needApproval && !a.cfg.Get().IsApproved(origin) {
			writeJSON(w, 401, map[string]any{"error": "extension not approved in ADM yet", "approved": false})
			return
		}
		h(w, r, origin, body)
	}
}

func (a *App) hHello(w http.ResponseWriter, r *http.Request, origin string, body map[string]any) {
	ok := a.approve(origin, str(body, "name"))
	writeJSON(w, 200, map[string]any{"approved": ok, "app": AppName, "version": AppVersion})
}

func (a *App) approve(origin, name string) bool {
	if a.cfg.Get().IsApproved(origin) {
		return true
	}
	a.approveMu.Lock()
	defer a.approveMu.Unlock()
	if a.cfg.Get().IsApproved(origin) {
		return true
	}
	if name == "" {
		name = "browser extension"
	}
	ok := a.autoApprove
	if !ok {
		ok = askYesNo("Art Download Manager - connect browser extension",
			fmt.Sprintf("A browser extension wants to send downloads to ADM:\n\n%s\n%s\n\nAllow it? Only answer Yes if you just installed the ADM extension.", name, origin))
	}
	if ok {
		a.cfg.Update(func(s *Settings) {
			if !s.IsApproved(origin) {
				s.ApprovedOrigins = append(s.ApprovedOrigins, origin)
			}
		})
	}
	return ok
}

func str(m map[string]any, k string) string {
	if v, ok := m[k]; ok {
		switch x := v.(type) {
		case string:
			return x
		case float64:
			return strconv.FormatFloat(x, 'f', -1, 64)
		}
	}
	return ""
}

func boolv(m map[string]any, k string) bool {
	v, _ := m[k].(bool)
	return v
}

func strMap(m map[string]any, k string) map[string]string {
	out := map[string]string{}
	if mm, ok := m[k].(map[string]any); ok {
		for kk, vv := range mm {
			if s, ok := vv.(string); ok {
				out[kk] = s
			}
		}
	}
	return out
}

func (a *App) itemFromPayload(p map[string]any) (*Item, error) {
	raw := strings.TrimSpace(str(p, "url"))
	if isTorrentURL(raw) || str(p, "kind") == "torrent" {
		ref := str(p, "referrer")
		h := buildHeaders(str(p, "userAgent"), ref, str(p, "cookies"), strMap(p, "headers"), "", "")
		it, err := a.mgr.NewTorrentItem(raw, h)
		if err != nil {
			return nil, err
		}
		it.d.PageURL = str(p, "pageUrl")
		it.d.Referrer = ref
		return it, nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("only http(s) and magnet links can be downloaded")
	}
	kind := str(p, "kind")
	if kind != "http" && kind != "hls" && kind != "dash" {
		kind = ""
	}
	if kind == "" {
		kind = detectKind(raw, "", "")
	}
	filename := str(p, "filename")
	title := str(p, "title")
	if filename == "" && title != "" && (kind == "hls" || kind == "dash" || boolv(p, "isMedia")) {
		ext := ".mp4"
		if kind == "http" {
			if e := filepath.Ext(u.Path); e != "" {
				ext = e
			}
		}
		t := []rune(safeFilename(title, "video"))
		if len(t) > 120 {
			t = t[:120]
		}
		filename = string(t) + ext
	}
	ref := str(p, "referrer")
	if ref == "" {
		ref = str(p, "pageUrl")
	}
	headers := buildHeaders(str(p, "userAgent"), ref, str(p, "cookies"), strMap(p, "headers"), "", "")
	it := a.mgr.NewItem(raw, NewItemOpts{Filename: filename, Kind: kind, Headers: headers, Referrer: str(p, "referrer"),
		PageURL: str(p, "pageUrl"), Description: title, Variant: str(p, "variant")})
	it.d.AutoName = str(p, "filename") == "" && !(kind == "http" && boolv(p, "isMedia") && title != "")
	return it, nil
}

func (a *App) hAdd(w http.ResponseWriter, r *http.Request, origin string, body map[string]any) {
	it, err := a.itemFromPayload(body)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	a.newDownload(it)
	writeJSON(w, 200, map[string]any{"ok": true, "id": it.ID()})
}

// newDownload shows the "Download file info" window, or starts at once.
func (a *App) newDownload(it *Item) {
	if !a.cfg.Get().ShowStartDialog || a.noWindow {
		a.mgr.Add(it, true)
		return
	}
	a.mu.Lock()
	a.pending[it.ID()] = &pendingItem{it: it, created: time.Now()}
	a.mu.Unlock()
	go openAppWindow(a.uiURL("#new/"+it.ID()), 660, 500)
}

func (a *App) hBatch(w http.ResponseWriter, r *http.Request, origin string, body map[string]any) {
	links, _ := body["links"].([]any)
	var items []*Item
	for i, l := range links {
		if i >= 2000 {
			break
		}
		q := map[string]any{}
		for k, v := range body {
			if k != "links" {
				q[k] = v
			}
		}
		switch x := l.(type) {
		case string:
			q["url"] = x
		case map[string]any:
			for k, v := range x {
				q[k] = v
			}
		}
		q["isMedia"] = false
		if it, err := a.itemFromPayload(q); err == nil {
			items = append(items, it)
		}
	}
	bid := a.addBatch(items)
	writeJSON(w, 200, map[string]any{"ok": true, "count": len(items), "batch": bid})
}

func (a *App) addBatch(items []*Item) string {
	bid := newID()
	a.mu.Lock()
	a.batches[bid] = &pendingBatch{items: items, created: time.Now()}
	a.mu.Unlock()
	if len(items) > 0 && !a.noWindow {
		go openAppWindow(a.uiURL("#batch/"+bid), 900, 600)
	}
	return bid
}

func (a *App) hExtProbe(w http.ResponseWriter, r *http.Request, origin string, body map[string]any) {
	ref := str(body, "referrer")
	headers := buildHeaders(str(body, "userAgent"), ref, str(body, "cookies"), strMap(body, "headers"), "", "")
	s := a.cfg.Get()
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res, err := probeStream(ctx, NewNet(s.Proxy, s.Timeout), str(body, "url"), headers, str(body, "kind"))
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, res)
}

// ---------------------------------------------------------------------------
// app window
// ---------------------------------------------------------------------------
func (a *App) uiURL(hash string) string {
	return fmt.Sprintf("http://127.0.0.1:%d/ui/?t=%s%s", a.port, a.token, hash)
}

func (a *App) ShowMain() {
	if a.noWindow {
		return
	}
	if time.Now().UnixMilli()-a.lastUIPoll.Load() < 3000 && focusAppWindow("Art Download Manager") {
		return
	}
	openAppWindow(a.uiURL(""), 1180, 720)
}

func (a *App) gc() {
	for range time.Tick(time.Minute) {
		a.mu.Lock()
		for id, p := range a.pending {
			if time.Since(p.created) > 30*time.Minute {
				delete(a.pending, id)
			}
		}
		for id, b := range a.batches {
			if time.Since(b.created) > 30*time.Minute {
				delete(a.batches, id)
			}
		}
		a.mu.Unlock()
	}
}

// ---------------------------------------------------------------------------
// UI API
// ---------------------------------------------------------------------------
func (a *App) hAPI(w http.ResponseWriter, r *http.Request) {
	tok := r.Header.Get("X-ADM-Token")
	if subtle.ConstantTimeCompare([]byte(tok), []byte(a.token)) != 1 {
		writeJSON(w, 401, map[string]any{"error": "bad token"})
		return
	}
	if o := r.Header.Get("Origin"); o != "" && o != fmt.Sprintf("http://127.0.0.1:%d", a.port) && o != fmt.Sprintf("http://localhost:%d", a.port) {
		writeJSON(w, 403, map[string]any{"error": "bad origin"})
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/")
	var body map[string]any
	if r.Method == "POST" {
		if err := readBody(r, &body); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
	}
	defer func() {
		if rec := recover(); rec != nil {
			writeJSON(w, 500, map[string]any{"error": fmt.Sprint(rec)})
		}
	}()
	switch {
	case path == "state":
		a.lastUIPoll.Store(time.Now().UnixMilli())
		// The window polls often; when nothing changed it gets a tiny "same" answer
		// and skips redrawing.
		b, _ := json.Marshal(a.state())
		h := fnv.New64a()
		h.Write(b)
		tag := strconv.FormatUint(h.Sum64(), 36)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Query().Get("tag") == tag {
			io.WriteString(w, `{"same":true,"tag":"`+tag+`"}`)
			return
		}
		b = append(b[:len(b)-1], []byte(`,"tag":"`+tag+`"}`)...)
		w.Write(b)
	case strings.HasPrefix(path, "item/"):
		it, pending := a.lookup(strings.TrimPrefix(path, "item/"))
		if it == nil {
			writeJSON(w, 404, map[string]any{"error": "this download is no longer pending"})
			return
		}
		v := it.View()
		writeJSON(w, 200, map[string]any{"item": v, "pending": pending, "categories": categoryOrder,
			"folders": a.categoryFolders(), "ffmpeg": findFFmpeg(a.cfg.Get().FFmpegPath) != "",
			"preferred_quality": a.cfg.Get().PreferredQuality})
	case path == "probe":
		a.apiProbe(w, r, body)
	case path == "confirm":
		a.apiConfirm(w, body)
	case path == "discard":
		a.mu.Lock()
		delete(a.pending, str(body, "id"))
		a.mu.Unlock()
		writeJSON(w, 200, map[string]any{"ok": true})
	case strings.HasPrefix(path, "batch/"):
		a.mu.Lock()
		b := a.batches[strings.TrimPrefix(path, "batch/")]
		a.mu.Unlock()
		if b == nil {
			writeJSON(w, 404, map[string]any{"error": "this list is no longer available"})
			return
		}
		views := make([]ItemView, len(b.items))
		for i, it := range b.items {
			views[i] = it.View()
		}
		writeJSON(w, 200, map[string]any{"items": views})
	case path == "batch-confirm":
		a.apiBatchConfirm(w, body)
	case path == "add-url":
		raw := strings.TrimSpace(str(body, "url"))
		ref := strings.TrimSpace(str(body, "referrer"))
		h := buildHeaders("", ref, "", nil, str(body, "user"), str(body, "password"))
		var it *Item
		if isTorrentURL(raw) {
			var err error
			if it, err = a.mgr.NewTorrentItem(raw, h); err != nil {
				writeJSON(w, 400, map[string]any{"error": err.Error()})
				return
			}
		} else {
			u, err := url.Parse(raw)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				writeJSON(w, 400, map[string]any{"error": "Enter an http(s):// address or a magnet: link."})
				return
			}
			it = a.mgr.NewItem(raw, NewItemOpts{Headers: h, Referrer: ref})
		}
		a.mu.Lock()
		a.pending[it.ID()] = &pendingItem{it: it, created: time.Now()}
		a.mu.Unlock()
		writeJSON(w, 200, map[string]any{"id": it.ID()})
	case path == "add-torrent":
		data, err := base64.StdEncoding.DecodeString(str(body, "data"))
		if err != nil || len(data) == 0 || len(data) > 16<<20 {
			writeJSON(w, 400, map[string]any{"error": "could not read the .torrent file"})
			return
		}
		it, err := a.mgr.NewTorrentItemFromData(data)
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		a.mu.Lock()
		a.pending[it.ID()] = &pendingItem{it: it, created: time.Now()}
		a.mu.Unlock()
		writeJSON(w, 200, map[string]any{"id": it.ID()})
	case path == "share":
		it, err := a.mgr.NewShareItem(str(body, "path"))
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		a.mgr.Add(it, false)
		a.mgr.Seed(it.ID())
		writeJSON(w, 200, map[string]any{"id": it.ID()})
	case path == "pick-file":
		writeJSON(w, 200, map[string]any{"path": pickFile(str(body, "title"))})
	case path == "add-urls":
		var items []*Item
		if arr, ok := body["urls"].([]any); ok {
			for _, x := range arr {
				s, _ := x.(string)
				s = strings.TrimSpace(s)
				if u, err := url.Parse(s); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
					items = append(items, a.mgr.NewItem(s, NewItemOpts{}))
				}
			}
		}
		bid := newID()
		a.mu.Lock()
		a.batches[bid] = &pendingBatch{items: items, created: time.Now()}
		a.mu.Unlock()
		writeJSON(w, 200, map[string]any{"batch": bid, "count": len(items)})
	case path == "action":
		a.apiAction(w, body)
	case path == "queue":
		if str(body, "action") == "start" {
			a.mgr.StartQueue()
		} else {
			a.mgr.StopAll()
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	case path == "speed":
		kb, _ := strconv.Atoi(str(body, "kbps"))
		if kb < 0 {
			kb = 0
		}
		a.mgr.SetGlobalSpeed(kb)
		writeJSON(w, 200, map[string]any{"ok": true})
	case path == "settings":
		a.apiSettings(w, r, body)
	case path == "pick-folder":
		writeJSON(w, 200, map[string]any{"path": pickFolder(str(body, "initial"))})
	case path == "install-extension":
		p, err := exportExtension()
		if err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		if !a.noWindow {
			revealInFolder(p)
		}
		writeJSON(w, 200, map[string]any{"path": p})
	case path == "quit":
		writeJSON(w, 200, map[string]any{"ok": true})
		go quitApp()
	default:
		writeJSON(w, 404, map[string]any{"error": "not found"})
	}
}

func (a *App) lookup(id string) (*Item, bool) {
	a.mu.Lock()
	p := a.pending[id]
	a.mu.Unlock()
	if p != nil {
		return p.it, true
	}
	return a.mgr.Get(id), false
}

func (a *App) categoryFolders() map[string]string {
	s := a.cfg.Get()
	out := map[string]string{}
	for _, c := range categoryOrder {
		out[c] = s.FolderFor(c)
	}
	return out
}

func (a *App) state() map[string]any {
	views := a.mgr.Views()
	var speed, upSpeed float64
	active, queued, seeding := 0, 0, 0
	for _, v := range views {
		upSpeed += v.UpSpeed
		if v.Status == StSeeding {
			seeding++
			speed += v.Speed
		}
		if isActive(v.Status) {
			active++
			speed += v.Speed
		}
		if v.Status == StQueued {
			queued++
		}
	}
	s := a.cfg.Get()
	s.ApprovedOrigins = append([]string{}, s.ApprovedOrigins...)
	return map[string]any{
		"items":    views,
		"settings": s,
		"status": map[string]any{"queue_running": a.mgr.QueueRunning(), "active": active, "queued": queued,
			"speed": speed, "up_speed": upSpeed, "seeding": seeding, "port": a.port, "ffmpeg": findFFmpeg(s.FFmpegPath),
			"version": AppVersion, "p2p": a.mgr.P2PStatus()},
		"categories": categoryOrder,
	}
}

func (a *App) apiProbe(w http.ResponseWriter, r *http.Request, body map[string]any) {
	it, _ := a.lookup(str(body, "id"))
	if it == nil {
		writeJSON(w, 404, map[string]any{"error": "unknown download"})
		return
	}
	d := it.Data()
	s := a.cfg.Get()
	n := NewNet(s.Proxy, s.Timeout)
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if d.Kind == "torrent" {
		res, err := probeTorrent(ctx, n, it)
		if err != nil {
			writeJSON(w, 200, map[string]any{"error": err.Error()})
			return
		}
		v := it.View()
		writeJSON(w, 200, map[string]any{"torrent": res, "filename": v.Filename, "category": v.Category,
			"p2p_enabled": s.P2PEnabled})
		return
	}
	if d.Kind == "hls" || d.Kind == "dash" {
		res, err := probeStream(ctx, n, d.URL, d.Headers, d.Kind)
		if err != nil {
			writeJSON(w, 200, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"stream": res})
		return
	}
	info, err := httpProbe(ctx, n, d.URL, d.Headers)
	if err != nil {
		writeJSON(w, 200, map[string]any{"error": err.Error()})
		return
	}
	// a link that turns out to be a playlist becomes a stream download
	if k := detectKind(info.FinalURL, info.ContentType, ""); k != "http" {
		it.Lock()
		it.d.Kind = k
		it.Unlock()
		res, err := probeStream(ctx, n, d.URL, d.Headers, k)
		if err == nil {
			writeJSON(w, 200, map[string]any{"stream": res})
			return
		}
	}
	writeJSON(w, 200, map[string]any{"http": info})
}

func (a *App) apiConfirm(w http.ResponseWriter, body map[string]any) {
	id := str(body, "id")
	a.mu.Lock()
	p := a.pending[id]
	delete(a.pending, id)
	a.mu.Unlock()
	if p == nil {
		writeJSON(w, 404, map[string]any{"error": "this download is no longer pending"})
		return
	}
	it := p.it
	it.Lock()
	if name := safeFilename(str(body, "filename"), ""); name != "" && it.d.Kind != "torrent" {
		if name != it.d.Filename {
			it.d.AutoName = false
		}
		it.d.Filename = name
	}
	if (it.d.Kind == "hls" || it.d.Kind == "dash") && !hasAnySuffix(strings.ToLower(it.d.Filename), ".mp4", ".ts", ".m4a") {
		it.d.Filename += ".mp4"
	}
	if f := strings.TrimSpace(str(body, "folder")); f != "" {
		it.d.SaveDir = f
	}
	if c := str(body, "category"); c != "" {
		it.d.Category = c
	}
	it.d.Description = str(body, "description")
	if v, ok := body["variant"]; ok && v != nil {
		it.d.Variant = str(body, "variant")
	}
	it.Unlock()
	a.mgr.Add(it, boolv(body, "start"))
	writeJSON(w, 200, map[string]any{"ok": true, "id": it.ID()})
}

func (a *App) apiBatchConfirm(w http.ResponseWriter, body map[string]any) {
	bid := str(body, "bid")
	a.mu.Lock()
	b := a.batches[bid]
	delete(a.batches, bid)
	a.mu.Unlock()
	if b == nil {
		writeJSON(w, 404, map[string]any{"error": "this list is no longer available"})
		return
	}
	want := map[string]bool{}
	if arr, ok := body["ids"].([]any); ok {
		for _, x := range arr {
			if s, ok := x.(string); ok {
				want[s] = true
			}
		}
	}
	n := 0
	for _, it := range b.items {
		if want[it.ID()] {
			a.mgr.Add(it, boolv(body, "start"))
			n++
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true, "count": n})
}

func (a *App) apiAction(w http.ResponseWriter, body map[string]any) {
	var ids []string
	if arr, ok := body["ids"].([]any); ok {
		for _, x := range arr {
			if s, ok := x.(string); ok {
				ids = append(ids, s)
			}
		}
	}
	act := str(body, "action")
	switch act {
	case "delete-completed":
		for _, it := range a.mgr.List() {
			if it.Data().Status == StComplete {
				a.mgr.Remove(it.ID(), false)
			}
		}
	}
	for _, id := range ids {
		it := a.mgr.Get(id)
		if it == nil {
			continue
		}
		switch act {
		case "resume":
			a.mgr.Start(id)
		case "seed":
			a.mgr.Seed(id)
		case "torrent-file":
			if tf := it.Data().TorrentFile; tf != "" {
				revealInFolder(tf)
			}
		case "pause":
			a.mgr.Pause(id)
		case "delete":
			a.mgr.Remove(id, false)
		case "delete-file":
			a.mgr.Remove(id, true)
		case "open":
			if err := openPath(it.Path()); err != nil {
				writeJSON(w, 200, map[string]any{"error": err.Error()})
				return
			}
		case "folder":
			revealInFolder(it.Path())
		case "speed":
			kb, _ := strconv.Atoi(str(body, "value"))
			if kb < 0 {
				kb = 0
			}
			a.mgr.SetItemSpeed(id, kb)
		case "redownload":
			d := it.Data()
			n := a.mgr.NewItem(d.URL, NewItemOpts{Filename: d.Filename, Kind: d.Kind, Headers: d.Headers, Referrer: d.Referrer,
				PageURL: d.PageURL, Description: d.Description, Variant: d.Variant, SaveDir: d.SaveDir, Category: d.Category})
			n.d.AutoName = false
			a.mu.Lock()
			a.pending[n.ID()] = &pendingItem{it: n, created: time.Now()}
			a.mu.Unlock()
			writeJSON(w, 200, map[string]any{"ok": true, "pending": n.ID()})
			return
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) apiSettings(w http.ResponseWriter, r *http.Request, body map[string]any) {
	raw, _ := json.Marshal(body)
	var newKB = -1
	err := a.cfg.Update(func(s *Settings) {
		before := s.SpeedLimitKBps
		json.Unmarshal(raw, s)
		if s.SpeedLimitKBps != before {
			newKB = s.SpeedLimitKBps
		}
		exts := map[string]bool{}
		var clean []string
		for _, e := range s.CaptureExts {
			e = strings.ToLower(strings.Trim(strings.TrimSpace(e), "."))
			if e != "" && !exts[e] {
				exts[e] = true
				clean = append(clean, e)
			}
		}
		sort.Strings(clean)
		s.CaptureExts = clean
	})
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	if newKB >= 0 {
		a.mgr.limiter.SetRate(newKB * 1024)
	}
	a.mgr.applyP2PLimits()
	writeJSON(w, 200, map[string]any{"ok": true, "settings": a.cfg.Get()})
}

// exportExtension writes the embedded browser extension to a folder the user can "Load unpacked".
func exportExtension() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		base = appDir()
	}
	dst := filepath.Join(base, AppName, "browser-extension")
	err = fs.WalkDir(adm.Extension, "extension", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(p, "extension"), "/")
		target := filepath.Join(dst, filepath.FromSlash(rel))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := adm.Extension.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
	return dst, err
}

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Manager struct {
	cfg       *Config
	storePath string

	mu      sync.Mutex
	items   map[string]*Item
	order   []string
	tasks   map[string]Task
	limiter *RateLimiter

	queueRunning bool
	resumeSeed   []string
	schedStarted bool
	firedStart   string
	firedStop    string
	dirty        bool
	quit         chan struct{}
	shutOnce     sync.Once

	p2p p2p

	OnComplete  func(ItemView)
	OnError     func(ItemView)
	OnQueueDone func()
}

func NewManager(cfg *Config, storePath string) *Manager {
	m := &Manager{cfg: cfg, storePath: storePath, items: map[string]*Item{}, tasks: map[string]Task{},
		limiter: NewRateLimiter(cfg.Get().SpeedLimitKBps * 1024), queueRunning: true, quit: make(chan struct{})}
	m.load()
	go m.loop()
	if cfg.Get().SeedAfterDownload && cfg.Get().P2PEnabled {
		for _, id := range m.resumeSeed {
			go m.Seed(id)
		}
	}
	return m
}

// ---------------------------------------------------------------------------
// persistence
// ---------------------------------------------------------------------------
func (m *Manager) load() {
	b, err := os.ReadFile(m.storePath)
	if err != nil {
		return
	}
	var data struct {
		Items []ItemData `json:"items"`
	}
	if json.Unmarshal(b, &data) != nil {
		return
	}
	for _, d := range data.Items {
		if d.ID == "" || d.URL == "" {
			continue
		}
		if d.Status == StSeeding {
			d.Status = StComplete
			m.resumeSeed = append(m.resumeSeed, d.ID)
		} else if isActive(d.Status) {
			d.Status = StPaused
		}
		if d.Headers == nil {
			d.Headers = map[string]string{}
		}
		it := &Item{d: d, rt: Runtime{ETA: -1}}
		m.items[d.ID] = it
		m.order = append(m.order, d.ID)
	}
}

func (m *Manager) Save() {
	m.mu.Lock()
	list := make([]ItemData, 0, len(m.order))
	for _, id := range m.order {
		if it := m.items[id]; it != nil {
			list = append(list, it.Data())
		}
	}
	m.dirty = false
	m.mu.Unlock()
	b, _ := json.Marshal(map[string]any{"items": list})
	tmp := m.storePath + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, m.storePath)
	}
}

func (m *Manager) touch(*Item) {
	m.mu.Lock()
	m.dirty = true
	m.mu.Unlock()
}

// ---------------------------------------------------------------------------
// creating items
// ---------------------------------------------------------------------------
type NewItemOpts struct {
	Filename, Kind, Referrer, PageURL, Description, Variant, SaveDir, Category string
	Headers                                                                    map[string]string
}

func (m *Manager) NewItem(rawurl string, o NewItemOpts) *Item {
	kind := o.Kind
	if kind == "" {
		kind = detectKind(rawurl, "", "")
	}
	name := o.Filename
	if name == "" {
		name = filenameFromURL(rawurl)
		if kind == "hls" || kind == "dash" {
			name = strings.TrimSuffix(name, filepath.Ext(name)) + ".mp4"
		}
	}
	name = safeFilename(name, "download")
	if (kind == "hls" || kind == "dash") && !hasAnySuffix(strings.ToLower(name), ".mp4", ".ts", ".m4a") {
		name += ".mp4"
	}
	cat := o.Category
	if cat == "" {
		cat = categoryFor(name)
	}
	s := m.cfg.Get()
	it := NewItem(rawurl)
	it.d.Filename = name
	it.d.Kind = kind
	it.d.Referrer = o.Referrer
	it.d.PageURL = o.PageURL
	it.d.Description = o.Description
	it.d.Variant = o.Variant
	it.d.Category = cat
	it.d.SaveDir = o.SaveDir
	if it.d.SaveDir == "" {
		it.d.SaveDir = s.FolderFor(cat)
	}
	for k, v := range o.Headers {
		it.d.Headers[k] = v
	}
	if it.d.Headers["Referer"] == "" && o.Referrer != "" {
		it.d.Headers["Referer"] = o.Referrer
	}
	return it
}

func hasAnySuffix(s string, suf ...string) bool {
	for _, x := range suf {
		if strings.HasSuffix(s, x) {
			return true
		}
	}
	return false
}

// Add registers an item under a unique file name and optionally starts it.
func (m *Manager) Add(it *Item, start bool) {
	it.Lock()
	if it.d.Kind != "torrent" { // a torrent's files are named by the torrent (existing data is resumed)
		it.d.Filename = m.freeName(it.d.SaveDir, it.d.Filename, it.d.ID)
	}
	if start {
		it.d.Status = StQueued
	} else {
		it.d.Status = StPaused
	}
	it.Unlock()
	m.mu.Lock()
	m.items[it.d.ID] = it
	m.order = append(m.order, it.d.ID)
	m.mu.Unlock()
	m.Save()
	if start {
		m.Start(it.d.ID)
	}
}

// freeName picks a file name that is free on disk and not taken by another download in the list.
func (m *Manager) freeName(dir, name, self string) string {
	taken := map[string]bool{}
	for _, it := range m.List() {
		if it.ID() == self {
			continue
		}
		d := it.Data()
		if filepath.Clean(d.SaveDir) == filepath.Clean(dir) && d.Status != StComplete {
			taken[strings.ToLower(d.Filename)] = true
		}
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	cand := name
	for i := 1; ; i++ {
		if !taken[strings.ToLower(cand)] {
			if p := uniquePath(dir, cand); filepath.Base(p) == cand {
				return cand
			}
		}
		cand = fmt.Sprintf("%s (%d)%s", stem, i, ext)
	}
}

func (m *Manager) Get(id string) *Item {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.items[id]
}

func (m *Manager) List() []*Item {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Item, 0, len(m.order))
	for _, id := range m.order {
		if it := m.items[id]; it != nil {
			out = append(out, it)
		}
	}
	return out
}

func (m *Manager) Views() []ItemView {
	items := m.List()
	out := make([]ItemView, len(items))
	for i, it := range items {
		out[i] = it.View()
	}
	return out
}

// ---------------------------------------------------------------------------
// control
// ---------------------------------------------------------------------------
func (m *Manager) Start(id string) { m.start(id, false) }

// Seed starts sharing a finished torrent download again.
func (m *Manager) Seed(id string) { m.start(id, true) }

func (m *Manager) start(id string, seed bool) {
	m.mu.Lock()
	it := m.items[id]
	if it == nil || m.tasks[id] != nil {
		m.mu.Unlock()
		return
	}
	it.Lock()
	if it.d.Status == StComplete && !(seed && it.d.Kind == "torrent") {
		it.Unlock()
		m.mu.Unlock()
		return
	}
	s := m.cfg.Get()
	if !seed && m.downloadingLocked() >= s.MaxConcurrent {
		it.d.Status = StQueued
		it.Unlock()
		m.dirty = true
		m.mu.Unlock()
		return
	}
	it.d.Error = ""
	it.rt.Info = ""
	it.d.LastTry = nowSec()
	kind := it.d.Kind
	it.Unlock()
	n := NewNet(s.Proxy, s.Timeout)
	var task Task
	if kind == "torrent" {
		if seed {
			s.SeedAfterDownload = true
		}
		task = NewTorrentTask(m, it, s, n, m.touch)
	} else if kind == "hls" || kind == "dash" {
		task = NewStreamTask(it, s, n, m.limiter, m.touch)
	} else {
		task = NewHttpTask(it, s, n, m.limiter, m.touch)
	}
	m.tasks[id] = task
	m.mu.Unlock()
	go m.run(it, task)
}

// downloadingLocked counts running tasks that are not just seeding.
func (m *Manager) downloadingLocked() int {
	n := 0
	for id := range m.tasks {
		if it := m.items[id]; it != nil {
			it.Lock()
			if it.d.Status != StSeeding {
				n++
			}
			it.Unlock()
		}
	}
	return n
}

func (m *Manager) run(it *Item, task Task) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("download %s crashed: %v", it.ID(), r)
			it.Lock()
			it.d.Status, it.d.Error = StError, "internal error"
			it.Unlock()
		}
		m.mu.Lock()
		delete(m.tasks, it.ID())
		m.mu.Unlock()
		it.Lock()
		it.rt.Speed = 0
		it.Unlock()
		m.Save()
	}()
	err := task.Run()
	var drm *DrmError
	switch {
	case err == nil:
		if _, isTorrent := task.(*TorrentTask); isTorrent {
			break // the torrent task reports completion itself (it may keep seeding)
		}
		if m.OnComplete != nil {
			m.OnComplete(it.View())
		}
	case errors.Is(err, ErrStopped):
		it.Lock()
		if it.d.Status != StComplete {
			it.d.Status = StPaused
		}
		it.Unlock()
	default:
		it.Lock()
		it.d.Status = StError
		it.d.Error = err.Error()
		if errors.As(err, &drm) {
			it.d.Error = drm.Error()
		}
		it.Unlock()
		if m.OnError != nil {
			m.OnError(it.View())
		}
	}
}

func (m *Manager) Pause(id string) {
	m.mu.Lock()
	task := m.tasks[id]
	it := m.items[id]
	m.mu.Unlock()
	if task != nil {
		task.Stop(false)
	} else if it != nil {
		it.Lock()
		if it.d.Status == StQueued {
			it.d.Status = StPaused
		}
		it.Unlock()
	}
}

func (m *Manager) Remove(id string, deleteFile bool) {
	m.mu.Lock()
	task := m.tasks[id]
	it := m.items[id]
	delete(m.items, id)
	for i, x := range m.order {
		if x == id {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
	m.mu.Unlock()
	if task != nil {
		task.Stop(true)
	}
	if it != nil {
		go func() {
			for i := 0; i < 50; i++ {
				m.mu.Lock()
				_, running := m.tasks[id]
				m.mu.Unlock()
				if !running {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			d := it.Data()
			p := filepath.Join(d.SaveDir, d.Filename)
			os.Remove(p + ".admpart")
			if deleteFile && d.ShareSource == "" {
				if d.Kind == "torrent" {
					if d.Filename != "" && d.Filename != "." && d.Filename != ".." && !strings.ContainsAny(d.Filename, `/\`) {
						os.RemoveAll(p)
					}
				} else {
					os.Remove(p)
				}
			}
			if d.TorrentFile != "" && strings.HasPrefix(d.TorrentFile, torrentsDir()) {
				os.Remove(d.TorrentFile)
			}
			os.RemoveAll(filepath.Join(d.SaveDir, ".adm_"+d.ID))
		}()
	}
	m.Save()
}

func (m *Manager) SetItemSpeed(id string, kbps int) {
	m.mu.Lock()
	it, task := m.items[id], m.tasks[id]
	m.mu.Unlock()
	if it != nil {
		it.Lock()
		it.d.SpeedLimitKBps = kbps
		it.Unlock()
	}
	if task != nil {
		task.SetSpeed(kbps)
	}
}

func (m *Manager) SetGlobalSpeed(kbps int) {
	m.cfg.Update(func(s *Settings) { s.SpeedLimitKBps = kbps })
	m.limiter.SetRate(kbps * 1024)
}

func (m *Manager) StopAll() {
	m.mu.Lock()
	m.queueRunning = false
	ids := make([]string, 0, len(m.tasks))
	for id := range m.tasks {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.Pause(id)
	}
	for _, it := range m.List() {
		it.Lock()
		if it.d.Status == StQueued {
			it.d.Status = StPaused
		}
		it.Unlock()
	}
	m.Save()
}

func (m *Manager) StartQueue() {
	m.mu.Lock()
	m.queueRunning = true
	m.mu.Unlock()
	for _, it := range m.List() {
		it.Lock()
		if it.d.Status == StPaused || it.d.Status == StError {
			it.d.Status = StQueued
		}
		it.Unlock()
	}
}

func (m *Manager) QueueRunning() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.queueRunning
}

func (m *Manager) ActiveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.downloadingLocked()
}

func (m *Manager) Shutdown() { m.shutOnce.Do(m.shutdown) }

func (m *Manager) shutdown() {
	close(m.quit)
	m.mu.Lock()
	tasks := make([]Task, 0, len(m.tasks))
	for _, t := range m.tasks {
		tasks = append(tasks, t)
	}
	m.mu.Unlock()
	for _, t := range tasks {
		t.Stop(false)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		n := len(m.tasks)
		m.mu.Unlock()
		if n == 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	m.Save()
	m.closeP2P()
}

// ---------------------------------------------------------------------------
// queue + scheduler
// ---------------------------------------------------------------------------
func (m *Manager) loop() {
	tk := time.NewTicker(time.Second)
	defer tk.Stop()
	wasBusy := false
	lastSave := time.Now()
	for {
		select {
		case <-m.quit:
			return
		case <-tk.C:
		}
		m.scheduleTick()
		var queued []string
		for _, it := range m.List() {
			it.Lock()
			if it.d.Status == StQueued {
				queued = append(queued, it.d.ID)
			}
			it.Unlock()
		}
		if m.QueueRunning() {
			max := m.cfg.Get().MaxConcurrent
			for _, id := range queued {
				if m.ActiveCount() >= max {
					break
				}
				m.Start(id)
			}
		}
		busy := m.ActiveCount() > 0 || len(queued) > 0
		if wasBusy && !busy {
			m.queueDone()
		}
		wasBusy = busy
		m.mu.Lock()
		dirty := m.dirty
		m.mu.Unlock()
		// progress marks the list dirty twice a second; writing it every few seconds is
		// plenty (finished, paused and failed downloads are saved straight away)
		if dirty && time.Since(lastSave) >= 3*time.Second {
			lastSave = time.Now()
			m.Save()
		}
	}
}

func (m *Manager) scheduleTick() {
	sch := m.cfg.Get().Schedule
	if !sch.Enabled {
		return
	}
	now := time.Now()
	hm, day := now.Format("15:04"), now.Format("2006-01-02")
	if sch.Start == hm && m.firedStart != day {
		m.firedStart = day
		m.mu.Lock()
		m.schedStarted = true
		m.mu.Unlock()
		m.StartQueue()
	}
	if sch.Stop != "" && sch.Stop == hm && m.firedStop != day {
		m.firedStop = day
		m.StopAll()
	}
}

func (m *Manager) queueDone() {
	m.mu.Lock()
	started := m.schedStarted
	m.schedStarted = false
	m.mu.Unlock()
	if m.OnQueueDone != nil {
		m.OnQueueDone()
	}
	if started {
		powerAction(m.cfg.Get().Schedule.OnFinish)
	}
}

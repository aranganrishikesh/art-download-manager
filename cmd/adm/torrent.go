package main

// Peer-to-peer downloads and sharing, on top of internal/bt (BitTorrent).

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/aranganrishikesh/art-download-manager/internal/bt"
)

func torrentsDir() string {
	d := filepath.Join(appDir(), "torrents")
	os.MkdirAll(d, 0o755)
	return d
}

func saveTorrentFile(ih bt.InfoHash, data []byte) (string, error) {
	p := filepath.Join(torrentsDir(), ih.Hex()+".torrent")
	return p, os.WriteFile(p, data, 0o644)
}

// ---------------------------------------------------------------------------
// the shared BitTorrent client (started on first use, so ADM opens no port until needed)
// ---------------------------------------------------------------------------
type p2p struct {
	mu     sync.Mutex
	client *bt.Client
}

func (m *Manager) btClient() (*bt.Client, error) {
	m.p2p.mu.Lock()
	defer m.p2p.mu.Unlock()
	s := m.cfg.Get()
	if !s.P2PEnabled {
		return nil, errors.New("peer-to-peer is turned off (Options → P2P)")
	}
	if m.p2p.client != nil {
		m.p2p.client.SetLimits(s.P2PUploadKBps, s.P2PDownloadKBps)
		return m.p2p.client, nil
	}
	c, err := bt.NewClient(bt.Config{ListenPort: s.P2PPort, EnableDHT: s.P2PDHT, MaxPeers: s.P2PMaxPeers,
		UploadKBps: s.P2PUploadKBps, DownloadKBps: s.P2PDownloadKBps,
		Logf: func(f string, a ...any) { log.Printf("bt: "+f, a...) }})
	if err != nil {
		return nil, err
	}
	m.p2p.client = c
	log.Printf("BitTorrent listening on port %d", c.Port())
	return c, nil
}

func (m *Manager) P2PStatus() map[string]any {
	m.p2p.mu.Lock()
	defer m.p2p.mu.Unlock()
	if m.p2p.client == nil {
		return map[string]any{"running": false}
	}
	return map[string]any{"running": true, "port": m.p2p.client.Port(), "dht_nodes": m.p2p.client.DHTNodes()}
}

func (m *Manager) closeP2P() {
	m.p2p.mu.Lock()
	c := m.p2p.client
	m.p2p.client = nil
	m.p2p.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

func (m *Manager) applyP2PLimits() {
	m.p2p.mu.Lock()
	defer m.p2p.mu.Unlock()
	if m.p2p.client != nil {
		s := m.cfg.Get()
		m.p2p.client.SetLimits(s.P2PUploadKBps, s.P2PDownloadKBps)
	}
}

// ---------------------------------------------------------------------------
// probing (for the "new download" window)
// ---------------------------------------------------------------------------
type TorrentProbe struct {
	Name     string   `json:"name"`
	Size     int64    `json:"size"`
	Files    []string `json:"files"`
	NumFiles int      `json:"num_files"`
	Private  bool     `json:"private"`
	Magnet   bool     `json:"magnet"` // file list comes from peers later
	InfoHash string   `json:"info_hash"`
}

func probeTorrent(ctx context.Context, n *Net, it *Item) (*TorrentProbe, error) {
	d := it.Data()
	mi, mg, err := loadTorrentSource(ctx, n, d)
	if err != nil {
		return nil, err
	}
	if mi == nil {
		it.Lock()
		it.d.InfoHash = mg.InfoHash.Hex()
		it.Unlock()
		return &TorrentProbe{Name: mg.Name, Magnet: true, InfoHash: mg.InfoHash.Hex()}, nil
	}
	p := &TorrentProbe{Name: mi.Info.Name, Size: mi.Info.Length, NumFiles: len(mi.Info.Files), Private: mi.Info.Private,
		InfoHash: mi.InfoHash.Hex()}
	for i, f := range mi.Info.Files {
		if i >= 200 {
			break
		}
		name := mi.Info.Name
		if mi.Info.Multi {
			name = strings.Join(f.Path, "/")
		}
		p.Files = append(p.Files, fmt.Sprintf("%s  (%s)", name, humanSize(f.Length)))
	}
	it.Lock()
	it.d.InfoHash = mi.InfoHash.Hex()
	if it.d.AutoName {
		it.d.Filename = bt.SafeComponent(mi.Info.Name)
		it.d.Category = categoryFor(mi.Info.Name)
	}
	it.Unlock()
	return p, nil
}

func humanSize(n int64) string {
	f := float64(n)
	for _, u := range []string{"B", "KB", "MB", "GB"} {
		if f < 1024 {
			return fmt.Sprintf("%.1f %s", f, u)
		}
		f /= 1024
	}
	return fmt.Sprintf("%.1f TB", f)
}

// loadTorrentSource reads the item's .torrent (saved file, or fetched over HTTP) or its magnet link.
func loadTorrentSource(ctx context.Context, n *Net, d ItemData) (*bt.MetaInfo, *bt.Magnet, error) {
	if d.TorrentFile != "" {
		b, err := os.ReadFile(d.TorrentFile)
		if err == nil {
			mi, err := bt.ParseMetaInfo(b)
			return mi, nil, err
		}
	}
	if strings.HasPrefix(d.URL, "magnet:") {
		mg, err := bt.ParseMagnet(d.URL)
		return nil, mg, err
	}
	u, err := url.Parse(d.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, nil, errors.New("not a torrent link")
	}
	b, _, _, err := n.Fetch(ctx, d.URL, d.Headers, -1, -1)
	if err != nil {
		return nil, nil, err
	}
	if len(b) > 16<<20 {
		return nil, nil, errors.New(".torrent file too large")
	}
	mi, err := bt.ParseMetaInfo(b)
	if err != nil {
		return nil, nil, fmt.Errorf("not a valid .torrent file: %v", err)
	}
	return mi, nil, nil
}

// ---------------------------------------------------------------------------
// the task
// ---------------------------------------------------------------------------
type TorrentTask struct {
	taskBase
	m *Manager
}

func NewTorrentTask(m *Manager, it *Item, cfg Settings, n *Net, notify func(*Item)) *TorrentTask {
	return &TorrentTask{taskBase: newTaskBase(it, cfg, n, nil, notify), m: m}
}

func (t *TorrentTask) SetSpeed(kbps int) {} // P2P speed limits are global (Options → P2P)

func (t *TorrentTask) Run() error {
	it := t.it
	it.Lock()
	it.d.Status = StConnecting
	it.rt.Info = "Starting peer-to-peer…"
	d := it.copyData()
	it.Unlock()
	t.notify(it)

	client, err := t.m.btClient()
	if err != nil {
		return err
	}
	spec := bt.Spec{Dir: d.SaveDir, Seed: t.cfg.SeedAfterDownload}
	sharing := d.ShareSource != ""
	if sharing && d.TorrentFile == "" {
		mi, err := t.createShare(d.ShareSource)
		if err != nil {
			return err
		}
		spec.Info, spec.Trackers = mi.Info, mi.Trackers
	} else {
		mi, mg, err := loadTorrentSource(t.ctx, t.net, d)
		if err != nil {
			if t.stopped.Load() {
				return ErrStopped
			}
			return err
		}
		if mi != nil {
			spec.Info, spec.Trackers, spec.Name = mi.Info, mi.Trackers, mi.Info.Name
			if d.TorrentFile == "" {
				if p, err := saveTorrentFile(mi.InfoHash, mi.Bytes()); err == nil {
					it.Lock()
					it.d.TorrentFile = p
					it.Unlock()
				}
			}
		} else {
			spec.InfoHash, spec.Trackers, spec.Name, spec.Peers = mg.InfoHash, mg.Trackers, mg.Name, mg.Peers
		}
	}
	if sharing {
		spec.Dir = filepath.Dir(d.ShareSource)
		spec.Seed = true
	}
	tor, err := client.Add(spec)
	if err != nil {
		return err
	}
	ih := tor.InfoHash()
	defer client.Remove(ih)
	it.Lock()
	it.d.InfoHash = ih.Hex()
	it.d.Magnet = tor.Magnet()
	it.d.Resumable = true
	it.Unlock()

	baseUp := d.Uploaded
	notified := d.Status == StComplete || d.Status == StSeeding || sharing
	tk := time.NewTicker(500 * time.Millisecond)
	defer tk.Stop()
	for {
		select {
		case <-tk.C:
		case <-t.ctx.Done():
		}
		s := tor.Stats()
		it.Lock()
		if s.HasInfo {
			it.d.Size = s.Total
			it.d.Downloaded = s.Have
			if it.d.TorrentFile == "" {
				if p, err := saveTorrentFile(ih, tor.MetaInfo()); err == nil {
					it.d.TorrentFile = p
				}
				it.d.Magnet = tor.Magnet()
			}
			if s.Root != "" && !sharing {
				it.d.Filename = filepath.Base(s.Root)
			}
		}
		it.d.Uploaded = baseUp + s.Uploaded
		it.rt.Speed, it.rt.UpSpeed, it.rt.Peers, it.rt.Seeds = s.DownRate, s.UpRate, s.Peers, s.Seeds
		it.rt.ETA = -1
		if s.HasInfo && s.DownRate > 1 && !s.Complete {
			it.rt.ETA = float64(s.Total-s.Have) / s.DownRate
		}
		switch s.State {
		case bt.StateMetadata:
			it.d.Status = StConnecting
			it.rt.Info = fmt.Sprintf("Getting the file list from peers · %d connected, %d known", s.Peers, s.Known)
		case bt.StateChecking:
			it.d.Status = StConnecting
			it.rt.Info = fmt.Sprintf("Checking existing data %.0f%%", s.Checking*100)
		case bt.StateDownloading:
			it.d.Status = StDownloading
			it.rt.Info = fmt.Sprintf("%s (%s) · %d known", plural(s.Peers, "peer"), plural(s.Seeds, "seed"), s.Known)
		case bt.StateSeeding:
			it.d.Status = StSeeding
			ratio := 0.0
			if s.Total > 0 {
				ratio = float64(it.d.Uploaded) / float64(s.Total)
			}
			it.rt.Info = fmt.Sprintf("Sharing with %s · uploaded %s · ratio %.2f", plural(s.Peers, "peer"), humanSize(it.d.Uploaded), ratio)
		case bt.StateComplete:
			it.d.Status = StComplete
		}
		if s.Complete && it.d.Finished == 0 {
			it.d.Finished = nowSec()
		}
		ratioDone := !sharing && t.cfg.SeedRatio > 0 && s.Total > 0 && float64(it.d.Uploaded)/float64(s.Total) >= t.cfg.SeedRatio
		it.Unlock()
		t.notify(it)

		if s.State == bt.StateError {
			return errors.New(s.Err)
		}
		if s.Complete && !notified {
			notified = true
			if t.m.OnComplete != nil {
				t.m.OnComplete(it.View())
			}
		}
		if s.Complete && (s.State == bt.StateComplete || ratioDone) {
			t.finish()
			return nil
		}
		if t.stopped.Load() {
			if s.Complete {
				t.finish()
				return nil
			}
			return ErrStopped
		}
	}
}

func (t *TorrentTask) finish() {
	t.it.Lock()
	t.it.d.Status = StComplete
	t.it.rt.Info = ""
	t.it.rt.Speed, t.it.rt.UpSpeed, t.it.rt.Peers, t.it.rt.Seeds = 0, 0, 0, 0
	t.it.Unlock()
	t.notify(t.it)
}

func (t *TorrentTask) createShare(path string) (*bt.MetaInfo, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("cannot share %s: %v", path, err)
	}
	_ = st
	type res struct {
		mi  *bt.MetaInfo
		err error
	}
	ch := make(chan res, 1)
	go func() {
		mi, err := bt.CreateTorrent(path, t.cfg.ShareTrackers, "", func(done, total int64) {
			t.it.Lock()
			t.it.d.Size = total
			t.it.rt.Info = fmt.Sprintf("Preparing to share: checking the file %.0f%%", float64(done)*100/float64(total))
			t.it.Unlock()
		})
		ch <- res{mi, err}
	}()
	var r res
	for {
		select {
		case r = <-ch:
		case <-time.After(500 * time.Millisecond):
			t.notify(t.it)
			continue
		}
		break
	}
	if r.err != nil {
		return nil, r.err
	}
	p, err := saveTorrentFile(r.mi.InfoHash, r.mi.Bytes())
	if err != nil {
		return nil, err
	}
	t.it.Lock()
	t.it.d.TorrentFile = p
	t.it.d.InfoHash = r.mi.InfoHash.Hex()
	t.it.Unlock()
	return r.mi, nil
}

// ---------------------------------------------------------------------------
// creating items
// ---------------------------------------------------------------------------
func isTorrentURL(raw string) bool {
	if strings.HasPrefix(strings.ToLower(raw), "magnet:") {
		return true
	}
	u, err := url.Parse(raw)
	return err == nil && strings.HasSuffix(strings.ToLower(u.Path), ".torrent")
}

func (m *Manager) NewTorrentItem(raw string, headers map[string]string) (*Item, error) {
	it := NewItem(raw)
	it.d.Kind = "torrent"
	it.d.Headers = headers
	if it.d.Headers == nil {
		it.d.Headers = map[string]string{}
	}
	name := ""
	if strings.HasPrefix(strings.ToLower(raw), "magnet:") {
		mg, err := bt.ParseMagnet(raw)
		if err != nil {
			return nil, err
		}
		it.d.InfoHash = mg.InfoHash.Hex()
		name = mg.Name
		if name == "" {
			name = "torrent-" + mg.InfoHash.Hex()[:8]
		}
	} else {
		name = strings.TrimSuffix(filenameFromURL(raw), ".torrent")
	}
	it.d.Filename = bt.SafeComponent(name)
	it.d.Category = categoryFor(it.d.Filename)
	it.d.SaveDir = m.cfg.Get().FolderFor(it.d.Category)
	return it, nil
}

func (m *Manager) NewTorrentItemFromData(data []byte) (*Item, error) {
	mi, err := bt.ParseMetaInfo(data)
	if err != nil {
		return nil, fmt.Errorf("not a valid .torrent file: %v", err)
	}
	p, err := saveTorrentFile(mi.InfoHash, data)
	if err != nil {
		return nil, err
	}
	it := NewItem(bt.MagnetURI(mi.InfoHash, mi.Info.Name, mi.Trackers))
	it.d.Kind = "torrent"
	it.d.TorrentFile = p
	it.d.InfoHash = mi.InfoHash.Hex()
	it.d.Filename = bt.SafeComponent(mi.Info.Name)
	it.d.Size = mi.Info.Length
	it.d.Category = categoryFor(mi.Info.Name)
	it.d.SaveDir = m.cfg.Get().FolderFor(it.d.Category)
	return it, nil
}

func (m *Manager) NewShareItem(path string) (*Item, error) {
	path = filepath.Clean(strings.TrimSpace(path))
	st, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("cannot find %s", path)
	}
	if !st.IsDir() && st.Size() == 0 {
		return nil, errors.New("the file is empty")
	}
	it := NewItem("share:" + path)
	it.d.Kind = "torrent"
	it.d.ShareSource = path
	it.d.Filename = filepath.Base(path)
	it.d.SaveDir = filepath.Dir(path)
	it.d.Category = categoryFor(path)
	it.d.Description = "Shared by you"
	it.d.AutoName = false
	return it, nil
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

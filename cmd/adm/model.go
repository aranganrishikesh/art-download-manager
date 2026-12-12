package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"path/filepath"
	"sync"
	"time"
)

const (
	StQueued      = "queued"
	StConnecting  = "connecting"
	StDownloading = "downloading"
	StPaused      = "paused"
	StMerging     = "merging"
	StComplete    = "complete"
	StError       = "error"
	StSeeding     = "seeding"
)

var ErrStopped = errors.New("stopped")

func isActive(st string) bool {
	return st == StConnecting || st == StDownloading || st == StMerging
}

// ItemData is what gets saved to downloads.json.
type ItemData struct {
	ID             string            `json:"id"`
	URL            string            `json:"url"`
	Filename       string            `json:"filename"`
	SaveDir        string            `json:"save_dir"`
	Kind           string            `json:"kind"` // http | hls | dash | torrent
	FinalURL       string            `json:"final_url"`
	Size           int64             `json:"size"`
	Downloaded     int64             `json:"downloaded"`
	Status         string            `json:"status"`
	Error          string            `json:"error"`
	Category       string            `json:"category"`
	Description    string            `json:"description"`
	Referrer       string            `json:"referrer"`
	PageURL        string            `json:"page_url"`
	Headers        map[string]string `json:"headers"`
	Resumable      bool              `json:"resumable"`
	Segments       [][2]int64        `json:"segments"`
	Variant        string            `json:"variant"`
	SpeedLimitKBps int               `json:"speed_limit_kbps"`
	AutoName       bool              `json:"auto_name"`
	Created        float64           `json:"created"`
	LastTry        float64           `json:"last_try"`
	Finished       float64           `json:"finished"`
	// BitTorrent
	InfoHash    string `json:"info_hash,omitempty"`
	TorrentFile string `json:"torrent_file,omitempty"` // saved .torrent (in the app folder)
	ShareSource string `json:"share_source,omitempty"` // file/folder the user shares (never deleted by ADM)
	Uploaded    int64  `json:"uploaded,omitempty"`
	Magnet      string `json:"magnet,omitempty"`
}

type Conn struct {
	Start  int64 `json:"start"`
	Pos    int64 `json:"pos"`
	End    int64 `json:"end"` // -1 = unknown
	Active bool  `json:"active"`
}

type Runtime struct {
	Speed   float64 `json:"speed"`
	UpSpeed float64 `json:"up_speed"`
	Peers   int     `json:"peers"`
	Seeds   int     `json:"seeds"`
	ETA     float64 `json:"eta"`
	Info    string  `json:"info"`
	Conns   []Conn  `json:"conns"`
}

type Item struct {
	mu sync.Mutex
	d  ItemData
	rt Runtime
}

// ItemView is what the UI receives.
type ItemView struct {
	ItemData
	Runtime
	Progress float64 `json:"progress"`
	Path     string  `json:"path"`
}

func newID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func nowSec() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func NewItem(url string) *Item {
	return &Item{d: ItemData{ID: newID(), URL: url, Kind: "http", Size: -1, Status: StQueued,
		Category: "General", Headers: map[string]string{}, AutoName: true, Created: nowSec()}, rt: Runtime{ETA: -1}}
}

func (it *Item) Lock()   { it.mu.Lock() }
func (it *Item) Unlock() { it.mu.Unlock() }

func (it *Item) Data() ItemData {
	it.mu.Lock()
	defer it.mu.Unlock()
	return it.copyData()
}

func (it *Item) copyData() ItemData {
	d := it.d
	d.Headers = make(map[string]string, len(it.d.Headers))
	for k, v := range it.d.Headers {
		d.Headers[k] = v
	}
	d.Segments = append([][2]int64(nil), it.d.Segments...)
	return d
}

func (it *Item) View() ItemView {
	it.mu.Lock()
	defer it.mu.Unlock()
	d := it.d
	d.Headers = nil  // keep cookies out of the UI
	d.Segments = nil // resume data: big, and the UI draws from Conns instead
	v := ItemView{ItemData: d, Runtime: it.rt}
	if isActive(it.d.Status) {
		v.Runtime.Conns = append([]Conn(nil), it.rt.Conns...)
	} else {
		v.Runtime.Conns = nil
	}
	if v.Size > 0 {
		v.Progress = float64(v.Downloaded) / float64(v.Size)
		if v.Progress > 1 {
			v.Progress = 1
		}
	} else if v.Status == StComplete {
		v.Progress = 1
	}
	v.Path = filepath.Join(v.SaveDir, v.Filename)
	return v
}

func (it *Item) Path() string {
	it.mu.Lock()
	defer it.mu.Unlock()
	return filepath.Join(it.d.SaveDir, it.d.Filename)
}

func (it *Item) ID() string { return it.d.ID } // immutable

func (it *Item) setInfo(s string) {
	it.mu.Lock()
	it.rt.Info = s
	it.mu.Unlock()
}

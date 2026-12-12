package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

const (
	AppName     = "ADM" // short name: folders, API and file names
	AppFullName = "Art Download Manager"
	AppVersion  = "2.2.0"
)

var categories = map[string][]string{
	"Compressed": {"zip", "rar", "7z", "gz", "gzip", "tar", "bz2", "xz", "z", "lzh", "arj", "cab", "iso", "img", "zst"},
	"Documents":  {"pdf", "doc", "docx", "xls", "xlsx", "ppt", "pptx", "pps", "txt", "rtf", "odt", "ods", "odp", "epub", "csv"},
	"Music":      {"mp3", "m4a", "aac", "wav", "wma", "ogg", "oga", "flac", "opus", "aif", "aiff", "ra", "mpa"},
	"Programs":   {"exe", "msi", "msu", "msix", "appx", "apk", "dmg", "pkg", "deb", "rpm", "bin", "jar"},
	"Video":      {"mp4", "m4v", "mkv", "avi", "mov", "wmv", "flv", "webm", "mpg", "mpeg", "mpe", "3gp", "ogv", "ts", "rm", "rmvb", "asf", "qt"},
}

var categoryOrder = []string{"Compressed", "Documents", "Music", "Programs", "Video", "General"}

func categoryFor(name string) string {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), ".")
	for cat, exts := range categories {
		for _, e := range exts {
			if e == ext {
				return cat
			}
		}
	}
	return "General"
}

func defaultCaptureExts() []string {
	set := map[string]bool{}
	for _, exts := range categories {
		for _, e := range exts {
			if e != "txt" && e != "csv" && e != "ts" {
				set[e] = true
			}
		}
	}
	set["torrent"] = true
	out := make([]string, 0, len(set))
	for e := range set {
		out = append(out, e)
	}
	sort.Strings(out)
	return out
}

type Schedule struct {
	Enabled  bool   `json:"enabled"`
	Start    string `json:"start"`
	Stop     string `json:"stop"`
	OnFinish string `json:"on_finish"` // nothing | shutdown | sleep
}

type Settings struct {
	DownloadDir        string   `json:"download_dir"`
	UseCategoryFolders bool     `json:"use_category_folders"`
	Connections        int      `json:"connections"`
	MaxConcurrent      int      `json:"max_concurrent"`
	SpeedLimitKBps     int      `json:"speed_limit_kbps"`
	MinSplitKB         int      `json:"min_split_kb"`
	Retries            int      `json:"retries"`
	Timeout            int      `json:"timeout"`
	Proxy              string   `json:"proxy"`
	BridgePort         int      `json:"bridge_port"`
	ApprovedOrigins    []string `json:"approved_origins"`
	CaptureExts        []string `json:"capture_exts"`
	CaptureMinKB       int      `json:"capture_min_kb"`
	ShowStartDialog    bool     `json:"show_start_dialog"`
	ShowCompleteNotice bool     `json:"show_complete_dialog"`
	FFmpegPath         string   `json:"ffmpeg_path"`
	PreferredQuality   string   `json:"preferred_quality"`
	StreamConnections  int      `json:"stream_connections"`
	Theme              string   `json:"theme"`
	Schedule           Schedule `json:"schedule"`

	// peer-to-peer (BitTorrent)
	P2PEnabled        bool     `json:"p2p_enabled"`
	P2PPort           int      `json:"p2p_port"`
	P2PDHT            bool     `json:"p2p_dht"`
	P2PMaxPeers       int      `json:"p2p_max_peers"`
	P2PUploadKBps     int      `json:"p2p_upload_kbps"`
	P2PDownloadKBps   int      `json:"p2p_download_kbps"`
	SeedAfterDownload bool     `json:"seed_after_download"`
	SeedRatio         float64  `json:"seed_ratio"` // stop seeding a download at this upload/size ratio (0 = never)
	ShareTrackers     []string `json:"share_trackers"`
}

func defaultSettings() Settings {
	return Settings{
		UseCategoryFolders: true,
		Connections:        8,
		MaxConcurrent:      3,
		MinSplitKB:         512,
		Retries:            8,
		Timeout:            30,
		BridgePort:         6801,
		ApprovedOrigins:    []string{},
		CaptureExts:        defaultCaptureExts(),
		ShowStartDialog:    true,
		ShowCompleteNotice: true,
		PreferredQuality:   "best",
		StreamConnections:  6,
		Theme:              "system",
		Schedule:           Schedule{Start: "02:00", OnFinish: "nothing"},
		P2PEnabled:         true,
		P2PPort:            6881,
		P2PDHT:             true,
		P2PMaxPeers:        50,
		SeedAfterDownload:  true,
		SeedRatio:          1.0,
		ShareTrackers: []string{"udp://tracker.opentrackr.org:1337/announce", "udp://open.stealth.si:80/announce",
			"udp://tracker.torrent.eu.org:451/announce"},
	}
}

func appDir() string {
	if d := os.Getenv("ADM_HOME"); d != "" {
		os.MkdirAll(d, 0o755)
		return d
	}
	base, err := os.UserConfigDir()
	if err != nil {
		base = os.TempDir()
	}
	d := filepath.Join(base, AppName)
	os.MkdirAll(d, 0o755)
	return d
}

func defaultDownloadDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = os.TempDir()
	}
	return filepath.Join(home, "Downloads", AppName)
}

type Config struct {
	mu   sync.RWMutex
	path string
	s    Settings
}

func NewConfig(path string) *Config {
	c := &Config{path: path, s: defaultSettings()}
	if b, err := os.ReadFile(path); err == nil {
		s := defaultSettings()
		if json.Unmarshal(b, &s) == nil {
			c.s = s
		}
	}
	c.sanitize()
	return c
}

func (c *Config) sanitize() {
	s := &c.s
	clamp := func(v *int, lo, hi, def int) {
		if *v < lo || *v > hi {
			*v = def
		}
	}
	clamp(&s.Connections, 1, 32, 8)
	clamp(&s.MaxConcurrent, 1, 20, 3)
	clamp(&s.StreamConnections, 1, 32, 6)
	clamp(&s.Retries, 0, 100, 8)
	clamp(&s.Timeout, 5, 600, 30)
	clamp(&s.BridgePort, 1024, 65535, 6801)
	clamp(&s.MinSplitKB, 64, 1<<20, 512)
	if s.SpeedLimitKBps < 0 {
		s.SpeedLimitKBps = 0
	}
	if s.ApprovedOrigins == nil {
		s.ApprovedOrigins = []string{}
	}
	if len(s.CaptureExts) == 0 {
		s.CaptureExts = defaultCaptureExts()
	}
	clamp(&s.P2PPort, 1024, 65535, 6881)
	clamp(&s.P2PMaxPeers, 5, 500, 50)
	if s.P2PUploadKBps < 0 {
		s.P2PUploadKBps = 0
	}
	if s.P2PDownloadKBps < 0 {
		s.P2PDownloadKBps = 0
	}
	if s.SeedRatio < 0 {
		s.SeedRatio = 0
	}
	if s.ShareTrackers == nil {
		s.ShareTrackers = []string{}
	}
	if s.Theme != "dark" && s.Theme != "light" {
		s.Theme = "system" // follow Windows' light/dark setting
	}
}

func (c *Config) Get() Settings {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s := c.s
	s.ApprovedOrigins = append([]string(nil), c.s.ApprovedOrigins...)
	s.CaptureExts = append([]string(nil), c.s.CaptureExts...)
	s.ShareTrackers = append([]string(nil), c.s.ShareTrackers...)
	if s.DownloadDir == "" {
		s.DownloadDir = defaultDownloadDir()
	}
	return s
}

func (c *Config) Update(fn func(s *Settings)) error {
	c.mu.Lock()
	fn(&c.s)
	c.sanitize()
	b, _ := json.MarshalIndent(c.s, "", "  ")
	c.mu.Unlock()
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, c.path)
}

func (s Settings) FolderFor(category string) string {
	if s.UseCategoryFolders && category != "" && category != "General" {
		return filepath.Join(s.DownloadDir, category)
	}
	return s.DownloadDir
}

func (s Settings) IsApproved(origin string) bool {
	for _, o := range s.ApprovedOrigins {
		if o == origin {
			return true
		}
	}
	return false
}

package main

import (
	"bytes"
	"crypto/md5"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// test server with Range support, throttling and a no-range mode
// ---------------------------------------------------------------------------
var (
	www       string
	base      string
	noRange   sync.Map
	slowDelay atomic.Int64 // microseconds per 32 KB
	curConns  atomic.Int32
	maxConns  atomic.Int32
)

func TestMain(m *testing.M) {
	tmp, _ := os.MkdirTemp("", "admgo")
	os.Setenv("ADM_HOME", filepath.Join(tmp, "home"))
	www = filepath.Join(tmp, "www")
	os.MkdirAll(www, 0o755)
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	base = "http://" + l.Addr().String()
	go http.Serve(l, http.HandlerFunc(serveRange))
	code := m.Run()
	os.RemoveAll(tmp)
	os.Exit(code)
}

func serveRange(w http.ResponseWriter, r *http.Request) {
	p := filepath.Join(www, filepath.FromSlash(strings.TrimPrefix(r.URL.Path, "/")))
	b, err := os.ReadFile(p)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	n := curConns.Add(1)
	defer curConns.Add(-1)
	for {
		m := maxConns.Load()
		if n <= m || maxConns.CompareAndSwap(m, n) {
			break
		}
	}
	name := filepath.Base(p)
	size := int64(len(b))
	start, end := int64(0), size-1
	_, nr := noRange.Load(name)
	if strings.HasSuffix(name, ".bin") {
		w.Header().Set("Content-Disposition", `attachment; filename="report final.bin"`)
	}
	if rg := r.Header.Get("Range"); rg != "" && !nr {
		parts := strings.SplitN(strings.TrimPrefix(rg, "bytes="), "-", 2)
		start, _ = strconv.ParseInt(parts[0], 10, 64)
		if parts[1] != "" {
			end, _ = strconv.ParseInt(parts[1], 10, 64)
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(206)
	} else {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		w.WriteHeader(200)
	}
	data := b[start : end+1]
	for len(data) > 0 {
		k := min(32768, len(data))
		if _, err := w.Write(data[:k]); err != nil {
			return
		}
		data = data[k:]
		if d := slowDelay.Load(); d > 0 {
			time.Sleep(time.Duration(d) * time.Microsecond)
		}
	}
}

func writeRand(t *testing.T, name string, n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	os.MkdirAll(filepath.Dir(filepath.Join(www, name)), 0o755)
	if err := os.WriteFile(filepath.Join(www, name), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return b
}

func newMgr(t *testing.T) (*Manager, *Config) {
	dir := t.TempDir()
	cfg := NewConfig(filepath.Join(dir, "settings.json"))
	cfg.Update(func(s *Settings) {
		s.DownloadDir = filepath.Join(dir, "dl")
		s.Connections = 8
		s.MinSplitKB = 64
		s.MaxConcurrent = 4
		s.Retries = 2
	})
	return NewManager(cfg, filepath.Join(dir, "store.json")), cfg
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) bool {
	end := time.Now().Add(timeout)
	for time.Now().Before(end) {
		if cond() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

func status(it *Item) string { return it.Data().Status }

func done(it *Item) func() bool {
	return func() bool { s := status(it); return s == StComplete || s == StError }
}

func sum(b []byte) [16]byte { return md5.Sum(b) }

func fileSum(t *testing.T, p string) [16]byte {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return md5.Sum(b)
}

// ---------------------------------------------------------------------------
func TestSegmentedDownload(t *testing.T) {
	m, _ := newMgr(t)
	blob := writeRand(t, "big.bin", 6*1024*1024+123)
	maxConns.Store(0)
	slowDelay.Store(2000)
	defer slowDelay.Store(0)
	it := m.NewItem(base+"/big.bin", NewItemOpts{})
	m.Add(it, true)
	if !waitFor(t, 60*time.Second, done(it)) {
		t.Fatal("timeout")
	}
	d := it.Data()
	if d.Status != StComplete {
		t.Fatalf("status %s: %s", d.Status, d.Error)
	}
	if d.Filename != "report final.bin" {
		t.Errorf("Content-Disposition name not used: %q", d.Filename)
	}
	if fileSum(t, it.Path()) != sum(blob) {
		t.Fatal("checksum mismatch")
	}
	if maxConns.Load() < 3 {
		t.Errorf("expected several parallel connections, got %d", maxConns.Load())
	}
}

// Many connections on a fast server: writes run outside the task lock, so this
// checks that splits never let two connections corrupt or double-count bytes.
func TestSegmentedFastIntegrity(t *testing.T) {
	m, cfg := newMgr(t)
	cfg.Update(func(s *Settings) { s.Connections = 16 })
	for round := 0; round < 3; round++ {
		name := fmt.Sprintf("fast%d.dat", round)
		blob := writeRand(t, name, 24*1024*1024+round*7777)
		it := m.NewItem(base+"/"+name, NewItemOpts{})
		m.Add(it, true)
		if !waitFor(t, 60*time.Second, done(it)) {
			t.Fatal("timeout")
		}
		d := it.Data()
		if d.Status != StComplete {
			t.Fatalf("status %s: %s", d.Status, d.Error)
		}
		if d.Downloaded != int64(len(blob)) {
			t.Errorf("downloaded counter %d, want %d", d.Downloaded, len(blob))
		}
		if fileSum(t, it.Path()) != sum(blob) {
			t.Fatal("checksum mismatch")
		}
	}
}

func TestPauseResumeAcrossRestart(t *testing.T) {
	m, cfg := newMgr(t)
	blob := writeRand(t, "movie.mp4", 8*1024*1024)
	slowDelay.Store(10000)
	it := m.NewItem(base+"/movie.mp4", NewItemOpts{})
	m.Add(it, true)
	if !waitFor(t, 30*time.Second, func() bool { return it.Data().Downloaded > 1024*1024 }) {
		t.Fatal("no progress")
	}
	m.Pause(it.ID())
	if !waitFor(t, 10*time.Second, func() bool { return status(it) == StPaused }) {
		t.Fatal("did not pause")
	}
	if len(it.Data().Segments) == 0 {
		t.Fatal("segments not saved")
	}
	slowDelay.Store(0)
	m.Shutdown()
	m2 := NewManager(cfg, m.storePath) // "restart"
	it2 := m2.Get(it.ID())
	if it2 == nil || status(it2) != StPaused {
		t.Fatal("item not restored as paused")
	}
	m2.Start(it2.ID())
	if !waitFor(t, 60*time.Second, done(it2)) || status(it2) != StComplete {
		t.Fatalf("resume failed: %s", it2.Data().Error)
	}
	if fileSum(t, it2.Path()) != sum(blob) {
		t.Fatal("checksum mismatch after resume")
	}
	if it2.Data().Category != "Video" {
		t.Error("category")
	}
}

func TestNoRangeServer(t *testing.T) {
	m, _ := newMgr(t)
	blob := writeRand(t, "plain.zip", 300_000)
	noRange.Store("plain.zip", true)
	it := m.NewItem(base+"/plain.zip", NewItemOpts{})
	m.Add(it, true)
	if !waitFor(t, 30*time.Second, done(it)) || status(it) != StComplete {
		t.Fatalf("failed: %s", it.Data().Error)
	}
	if it.Data().Resumable {
		t.Error("should not be resumable")
	}
	if fileSum(t, it.Path()) != sum(blob) {
		t.Fatal("checksum")
	}
}

func Test404IsError(t *testing.T) {
	m, _ := newMgr(t)
	it := m.NewItem(base+"/missing.zip", NewItemOpts{})
	m.Add(it, true)
	if !waitFor(t, 30*time.Second, done(it)) || status(it) != StError {
		t.Fatal("expected error")
	}
}

func TestSpeedLimit(t *testing.T) {
	m, _ := newMgr(t)
	writeRand(t, "limited.zip", 600_000)
	it := m.NewItem(base+"/limited.zip", NewItemOpts{})
	it.d.SpeedLimitKBps = 200
	start := time.Now()
	m.Add(it, true)
	if !waitFor(t, 30*time.Second, done(it)) || status(it) != StComplete {
		t.Fatalf("failed: %s", it.Data().Error)
	}
	if el := time.Since(start); el < 2*time.Second {
		t.Errorf("200 KB/s limit not applied: 600 KB took %v", el)
	}
}

// ---------------------------------------------------------------------------
// streams
// ---------------------------------------------------------------------------
var streamOnce sync.Once
var ff string

func buildStreams(t *testing.T) {
	ff = findFFmpeg("")
	if ff == "" {
		t.Skip("ffmpeg not installed")
	}
	streamOnce.Do(func() {
		run := func(args ...string) {
			if out, err := exec.Command(ff, append([]string{"-loglevel", "error", "-y"}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("ffmpeg: %v %s", err, out)
			}
		}
		src := filepath.Join(www, "src.mp4")
		run("-f", "lavfi", "-i", "testsrc=size=320x240:rate=25", "-f", "lavfi", "-i", "sine=frequency=440", "-t", "8",
			"-c:v", "libx264", "-g", "25", "-c:a", "aac", "-shortest", src)
		os.MkdirAll(filepath.Join(www, "hls"), 0o755)
		run("-i", src, "-c", "copy", "-hls_time", "2", "-hls_playlist_type", "vod", filepath.Join(www, "hls", "index.m3u8"))
		os.WriteFile(filepath.Join(www, "hls", "master.m3u8"), []byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=200000,RESOLUTION=160x120\nindex.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=800000,RESOLUTION=320x240\nindex.m3u8\n"), 0o644)
		ad := filepath.Join(www, "aes")
		os.MkdirAll(ad, 0o755)
		key := make([]byte, 16)
		rand.Read(key)
		os.WriteFile(filepath.Join(ad, "enc.key"), key, 0o644)
		os.WriteFile(filepath.Join(ad, "keyinfo"), []byte(base+"/aes/enc.key\n"+filepath.Join(ad, "enc.key")+"\n"), 0o644)
		run("-i", src, "-c", "copy", "-hls_time", "2", "-hls_key_info_file", filepath.Join(ad, "keyinfo"),
			"-hls_playlist_type", "vod", filepath.Join(ad, "index.m3u8"))
		os.MkdirAll(filepath.Join(www, "fmp4"), 0o755)
		run("-i", src, "-c", "copy", "-hls_time", "2", "-hls_segment_type", "fmp4", "-hls_playlist_type", "vod",
			filepath.Join(www, "fmp4", "index.m3u8"))
		os.MkdirAll(filepath.Join(www, "dash"), 0o755)
		run("-i", src, "-map", "0:v", "-map", "0:a", "-c", "copy", "-seg_duration", "2", "-f", "dash",
			filepath.Join(www, "dash", "manifest.mpd"))
	})
}

var durRe = regexp.MustCompile(`Duration: (\d+):(\d+):([\d.]+)`)

func mediaInfo(t *testing.T, p string) (float64, int) {
	out, _ := exec.Command(ff, "-i", p).CombinedOutput()
	m := durRe.FindStringSubmatch(string(out))
	if m == nil {
		t.Fatalf("not a media file: %s", out)
	}
	h, _ := strconv.ParseFloat(m[1], 64)
	mi, _ := strconv.ParseFloat(m[2], 64)
	s, _ := strconv.ParseFloat(m[3], 64)
	return h*3600 + mi*60 + s, strings.Count(string(out), "Stream #")
}

func runStream(t *testing.T, url string) *Item {
	buildStreams(t)
	m, _ := newMgr(t)
	it := m.NewItem(url, NewItemOpts{Filename: "clip.mp4"})
	m.Add(it, true)
	if !waitFor(t, 120*time.Second, done(it)) || status(it) != StComplete {
		t.Fatalf("stream failed: %s", it.Data().Error)
	}
	dur, streams := mediaInfo(t, it.Path())
	if dur < 7.4 || dur > 8.6 {
		t.Errorf("duration %.2f, want ~8", dur)
	}
	if streams < 2 {
		t.Errorf("want audio+video, got %d streams", streams)
	}
	return it
}

func TestHLSMaster(t *testing.T) {
	it := runStream(t, base+"/hls/master.m3u8")
	if it.Data().Variant != "1" {
		t.Errorf("best variant not chosen: %q", it.Data().Variant)
	}
}

func TestHLSAES128(t *testing.T) {
	buildStreams(t)
	b, _ := os.ReadFile(filepath.Join(www, "aes", "index.m3u8"))
	pl, err := parseM3U8(string(b), base+"/aes/index.m3u8")
	if err != nil || pl.Segments[0].Key == nil {
		t.Fatal("AES key not parsed")
	}
	runStream(t, base+"/aes/index.m3u8")
}

func TestHLSfMP4(t *testing.T) { runStream(t, base+"/fmp4/index.m3u8") }

func TestDASH(t *testing.T) {
	buildStreams(t)
	b, _ := os.ReadFile(filepath.Join(www, "dash", "manifest.mpd"))
	mpd, err := parseMPD(string(b), base+"/dash/manifest.mpd")
	if err != nil {
		t.Fatal(err)
	}
	types := map[string]bool{}
	for _, r := range mpd.Periods[0] {
		types[r.Type] = true
	}
	if !types["video"] || !types["audio"] {
		t.Fatalf("types %v", types)
	}
	runStream(t, base+"/dash/manifest.mpd")
}

func TestHLSLiveRecordUntilStop(t *testing.T) {
	buildStreams(t)
	b, _ := os.ReadFile(filepath.Join(www, "hls", "index.m3u8"))
	live := strings.ReplaceAll(strings.ReplaceAll(string(b), "#EXT-X-ENDLIST", ""), "#EXT-X-PLAYLIST-TYPE:VOD\n", "")
	ld := filepath.Join(www, "live")
	os.MkdirAll(ld, 0o755)
	files, _ := filepath.Glob(filepath.Join(www, "hls", "*.ts"))
	for _, f := range files {
		data, _ := os.ReadFile(f)
		os.WriteFile(filepath.Join(ld, filepath.Base(f)), data, 0o644)
	}
	os.WriteFile(filepath.Join(ld, "index.m3u8"), []byte(live), 0o644)
	m, _ := newMgr(t)
	it := m.NewItem(base+"/live/index.m3u8", NewItemOpts{Filename: "live.mp4"})
	m.Add(it, true)
	if !waitFor(t, 30*time.Second, func() bool { return it.Data().Downloaded > 0 }) {
		t.Fatal("nothing recorded")
	}
	time.Sleep(time.Second)
	m.Pause(it.ID()) // Stop = finish the recording
	if !waitFor(t, 60*time.Second, done(it)) || status(it) != StComplete {
		t.Fatalf("live: %s %s", status(it), it.Data().Error)
	}
	if st, err := os.Stat(it.Path()); err != nil || st.Size() == 0 {
		t.Fatal("no output")
	}
}

func TestDRMRefused(t *testing.T) {
	os.MkdirAll(filepath.Join(www, "drm"), 0o755)
	os.WriteFile(filepath.Join(www, "drm", "index.m3u8"), []byte("#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://x\",KEYFORMAT=\"com.apple.streamingkeydelivery\"\n#EXTINF:2,\na.ts\n#EXT-X-ENDLIST\n"), 0o644)
	m, _ := newMgr(t)
	it := m.NewItem(base+"/drm/index.m3u8", NewItemOpts{})
	m.Add(it, true)
	if !waitFor(t, 30*time.Second, done(it)) || status(it) != StError || !strings.Contains(it.Data().Error, "DRM") {
		t.Fatalf("want DRM error, got %s %q", status(it), it.Data().Error)
	}
	mpd := `<?xml version="1.0"?><MPD xmlns="urn:mpeg:dash:schema:mpd:2011" type="static" mediaPresentationDuration="PT10S"><Period><AdaptationSet contentType="video"><ContentProtection schemeIdUri="urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed"/><Representation id="v" bandwidth="1000" height="720"><BaseURL>v.mp4</BaseURL></Representation></AdaptationSet></Period></MPD>`
	parsed, err := parseMPD(mpd, "http://x/")
	if err != nil || parsed.Periods[0][0].Drm != "Widevine" {
		t.Fatal("Widevine not detected")
	}
}

func TestDecryptCBC(t *testing.T) {
	key, _ := hexDecode("000102030405060708090a0b0c0d0e0f")
	iv := make([]byte, 16)
	// FIPS-197 vector through CBC with zero IV
	ct, _ := hexDecode("69c4e0d86a7b0430d8cdb78070b4c55a")
	out, err := decryptCBC(key, iv, ct)
	if err != nil || fmt.Sprintf("%x", out) != "00112233445566778899aabbccddeeff" {
		t.Fatalf("got %x %v", out, err)
	}
}

func hexDecode(s string) ([]byte, error) {
	b := make([]byte, len(s)/2)
	_, err := fmt.Sscanf(s, "%x", &b)
	return b, err
}

// ---------------------------------------------------------------------------
// local server security + API
// ---------------------------------------------------------------------------
func startApp(t *testing.T) (*App, string) {
	m, cfg := newMgr(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	cfg.Update(func(s *Settings) {
		s.BridgePort = port
		s.ApprovedOrigins = []string{"chrome-extension://good"}
		s.ShowStartDialog = false
	})
	os.Setenv("ADM_NO_WINDOW", "1")
	a := NewApp(cfg, m, "secret-token")
	a.Serve(l)
	t.Cleanup(a.Close)
	return a, fmt.Sprintf("http://127.0.0.1:%d", port)
}

func post(t *testing.T, url string, body any, hdr map[string]string) (int, map[string]any) {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", url, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	raw, _ := io.ReadAll(resp.Body)
	json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func TestBridgeSecurity(t *testing.T) {
	a, u := startApp(t)
	writeRand(t, "doc.pdf", 50_000)
	good := map[string]string{"Origin": "chrome-extension://good"}
	if c, _ := post(t, u+"/add", map[string]any{"url": base + "/doc.pdf"}, map[string]string{"Origin": "https://evil.example"}); c != 403 {
		t.Errorf("web page origin: %d", c)
	}
	if c, _ := post(t, u+"/add", map[string]any{"url": base + "/doc.pdf"}, map[string]string{"Origin": "chrome-extension://other"}); c != 401 {
		t.Errorf("unapproved extension: %d", c)
	}
	if c, b := post(t, u+"/hello", map[string]any{}, map[string]string{"Origin": "chrome-extension://other"}); c != 200 || b["approved"] != false {
		t.Errorf("hello other: %d %v", c, b)
	}
	host := strings.TrimPrefix(u, "http://")
	_, port, _ := net.SplitHostPort(host)
	if c, _ := post(t, u+"/add", map[string]any{"url": base + "/doc.pdf"}, map[string]string{"Origin": "chrome-extension://good", "Host": "evil.example:" + port}); c != 403 {
		t.Errorf("DNS rebinding: %d", c)
	}
	if c, _ := post(t, u+"/add", map[string]any{"url": "file:///etc/passwd"}, good); c != 400 {
		t.Errorf("file url: %d", c)
	}
	if c, _ := post(t, u+"/api/state", map[string]any{}, nil); c != 401 {
		t.Errorf("UI API without token: %d", c)
	}
	c, b := post(t, u+"/add", map[string]any{"url": base + "/doc.pdf", "referrer": "https://site/", "cookies": "a=1", "userAgent": "UA-test"}, good)
	if c != 200 {
		t.Fatalf("add: %d %v", c, b)
	}
	it := a.mgr.Get(b["id"].(string))
	if it == nil || !waitFor(t, 30*time.Second, done(it)) || status(it) != StComplete {
		t.Fatal("download from extension failed")
	}
	d := it.Data()
	if d.Headers["Cookie"] != "a=1" || d.Headers["User-Agent"] != "UA-test" || d.Category != "Documents" {
		t.Errorf("headers/category wrong: %+v", d.Headers)
	}
	// UI API with token
	req, _ := http.NewRequest("GET", u+"/api/state", nil)
	req.Header.Set("X-ADM-Token", "secret-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("state: %v %v", err, resp.StatusCode)
	}
	var st map[string]any
	json.NewDecoder(resp.Body).Decode(&st)
	resp.Body.Close()
	items := st["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items %d", len(items))
	}
	if _, has := items[0].(map[string]any)["headers"]; has && items[0].(map[string]any)["headers"] != nil {
		t.Error("cookies must not be sent to the UI")
	}
}

func TestProbeAndPendingFlow(t *testing.T) {
	a, u := startApp(t)
	os.MkdirAll(filepath.Join(www, "probe"), 0o755)
	os.WriteFile(filepath.Join(www, "probe", "master.m3u8"), []byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=200000,RESOLUTION=160x120\nlow.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=800000,RESOLUTION=320x240\nhigh.m3u8\n"), 0o644)
	good := map[string]string{"Origin": "chrome-extension://good"}
	c, b := post(t, u+"/probe", map[string]any{"url": base + "/probe/master.m3u8"}, good)
	if c != 200 {
		t.Fatalf("probe %d %v", c, b)
	}
	vs := b["variants"].([]any)
	if len(vs) != 2 || vs[0].(map[string]any)["height"].(float64) != 240 {
		t.Fatalf("variants %v", vs)
	}
	tok := map[string]string{"X-ADM-Token": "secret-token"}
	writeRand(t, "setup.exe", 120_000)
	c, b = post(t, u+"/api/add-url", map[string]any{"url": base + "/setup.exe"}, tok)
	if c != 200 {
		t.Fatalf("add-url %d %v", c, b)
	}
	id := b["id"].(string)
	c, b = post(t, u+"/api/probe", map[string]any{"id": id}, tok)
	if c != 200 || b["http"] == nil {
		t.Fatalf("probe pending %v", b)
	}
	c, b = post(t, u+"/api/confirm", map[string]any{"id": id, "filename": "installer.exe", "category": "Programs", "start": true}, tok)
	if c != 200 {
		t.Fatalf("confirm %v", b)
	}
	it := a.mgr.Get(id)
	if !waitFor(t, 30*time.Second, done(it)) || status(it) != StComplete || it.Data().Filename != "installer.exe" {
		t.Fatalf("pending flow: %+v", it.Data())
	}
	// batch
	c, b = post(t, u+"/batch", map[string]any{"links": []any{base + "/doc.pdf", map[string]any{"url": base + "/setup.exe"}, "javascript:x"}}, good)
	if c != 200 || b["count"].(float64) != 2 {
		t.Fatalf("batch %v", b)
	}
	// settings round trip
	c, b = post(t, u+"/api/settings", map[string]any{"connections": 12, "capture_exts": []string{".ZIP", "pdf", "zip"}}, tok)
	if c != 200 || a.cfg.Get().Connections != 12 || strings.Join(a.cfg.Get().CaptureExts, ",") != "pdf,zip" {
		t.Fatalf("settings %v %v", b, a.cfg.Get().CaptureExts)
	}
}

func TestSafeFilename(t *testing.T) {
	cases := map[string]string{`a/b:c*?.zip`: "a_b_c__.zip", "CON.txt": "_CON.txt", "  . ": "x", "video.mp4": "video.mp4"}
	for in, want := range cases {
		if got := safeFilename(in, "x"); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

// ---------------------------------------------------------------------------
// peer-to-peer through the app API: one ADM shares a file, another downloads it by magnet link
// ---------------------------------------------------------------------------
type miniTracker struct {
	mu    sync.Mutex
	peers map[string]map[string]bool
}

func (mt *miniTracker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	me := net.JoinHostPort(host, q.Get("port"))
	ih := q.Get("info_hash")
	mt.mu.Lock()
	if mt.peers[ih] == nil {
		mt.peers[ih] = map[string]bool{}
	}
	var compact []byte
	for p := range mt.peers[ih] {
		if p != me {
			h, ps, _ := net.SplitHostPort(p)
			port, _ := strconv.Atoi(ps)
			compact = append(compact, net.ParseIP(h).To4()...)
			compact = append(compact, byte(port>>8), byte(port))
		}
	}
	mt.peers[ih][me] = true
	mt.mu.Unlock()
	fmt.Fprintf(w, "d8:intervali60e5:peers%d:%se", len(compact), compact)
}

func TestP2PShareAndDownloadViaAPI(t *testing.T) {
	trk := &miniTracker{peers: map[string]map[string]bool{}}
	tl, _ := net.Listen("tcp", "127.0.0.1:0")
	go http.Serve(tl, trk)
	tracker := "http://" + tl.Addr().String() + "/announce"
	setup := func(a *App) {
		a.cfg.Update(func(s *Settings) {
			s.P2PDHT = false
			s.P2PPort = 20000 + int(time.Now().UnixNano()%20000)
			s.ShareTrackers = []string{tracker}
			s.SeedRatio = 0
		})
	}
	appA, uA := startApp(t)
	appB, uB := startApp(t)
	setup(appA)
	setup(appB)
	tok := map[string]string{"X-ADM-Token": "secret-token"}

	shared := filepath.Join(t.TempDir(), "holiday.mp4")
	data := make([]byte, 2_500_000)
	rand.Read(data)
	os.WriteFile(shared, data, 0o644)
	c, b := post(t, uA+"/api/share", map[string]any{"path": shared}, tok)
	if c != 200 {
		t.Fatalf("share: %d %v", c, b)
	}
	sh := appA.mgr.Get(b["id"].(string))
	if !waitFor(t, 30*time.Second, func() bool { return sh.Data().Magnet != "" && status(sh) == StSeeding }) {
		t.Fatalf("not seeding: %+v %s", sh.Data(), sh.View().Info)
	}
	magnet := sh.Data().Magnet
	if !strings.Contains(magnet, "xt=urn:btih:") {
		t.Fatalf("bad magnet %q", magnet)
	}

	c, b = post(t, uB+"/api/add-url", map[string]any{"url": magnet}, tok)
	if c != 200 {
		t.Fatalf("add magnet: %v", b)
	}
	id := b["id"].(string)
	c, b = post(t, uB+"/api/probe", map[string]any{"id": id}, tok)
	if c != 200 || b["torrent"] == nil {
		t.Fatalf("probe magnet: %v", b)
	}
	c, b = post(t, uB+"/api/confirm", map[string]any{"id": id, "start": true}, tok)
	if c != 200 {
		t.Fatalf("confirm: %v", b)
	}
	it := appB.mgr.Get(id)
	if !waitFor(t, 60*time.Second, func() bool { s := status(it); return s == StSeeding || s == StComplete || s == StError }) {
		t.Fatalf("download stuck: %+v %s", it.Data(), it.View().Info)
	}
	if status(it) == StError {
		t.Fatalf("p2p download failed: %s", it.Data().Error)
	}
	got, err := os.ReadFile(it.Path())
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("downloaded file differs (%v)", err)
	}
	if it.Data().Filename != "holiday.mp4" || it.Data().TorrentFile == "" {
		t.Errorf("name/torrent file: %+v", it.Data())
	}
	// stopping the share never deletes the user's original file
	appA.mgr.Remove(sh.ID(), true)
	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(shared); err != nil {
		t.Fatal("the shared original was deleted")
	}
	appA.mgr.closeP2P()
	appB.mgr.closeP2P()
}

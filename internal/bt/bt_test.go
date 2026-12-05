package bt

import (
	"bytes"
	"crypto/rand"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBencodeRoundTrip(t *testing.T) {
	v := map[string]any{"a": int64(-3), "b": "x\x00y", "c": []any{int64(1), "two", map[string]any{"k": "v"}}}
	got, err := Decode(Encode(v))
	if err != nil {
		t.Fatal(err)
	}
	if string(Encode(got)) != string(Encode(v)) {
		t.Fatalf("round trip mismatch: %q", Encode(got))
	}
	for _, bad := range []string{"i01e", "i-0e", "5:abc", "l", "d1:ae", "i12", "3x:abc", "d3:keyi1e", ""} {
		if _, err := Decode([]byte(bad)); err == nil {
			t.Errorf("accepted malformed %q", bad)
		}
	}
	deep := strings.Repeat("l", 100) + strings.Repeat("e", 100)
	if _, err := Decode([]byte(deep)); err == nil {
		t.Error("accepted 100-deep nesting")
	}
}

func makeTree(t *testing.T, root string) map[string][]byte {
	files := map[string][]byte{
		"a.bin":            randBytes(1_300_000),
		"sub/b.bin":        randBytes(700_123),
		"sub/deeper/c.txt": []byte("hello torrent\n"),
		"empty.dat":        {},
	}
	for name, data := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func TestCreateParseMagnet(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "My Share")
	makeTree(t, src)
	mi, err := CreateTorrent(src, []string{"http://tracker.example/announce"}, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseMetaInfo(mi.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if back.InfoHash != mi.InfoHash || back.Info.Name != "My Share" || len(back.Info.Files) != 4 || back.Trackers[0] != "http://tracker.example/announce" {
		t.Fatalf("parsed back wrong: %+v", back)
	}
	if back.Info.Length != 1_300_000+700_123+14 {
		t.Fatalf("length %d", back.Info.Length)
	}
	m := MagnetURI(mi.InfoHash, "My Share", mi.Trackers)
	mg, err := ParseMagnet(m)
	if err != nil || mg.InfoHash != mi.InfoHash || mg.Name != "My Share" || len(mg.Trackers) != 1 {
		t.Fatalf("magnet: %v %+v", err, mg)
	}
	b32 := base32.StdEncoding.EncodeToString(mi.InfoHash[:])
	mg2, err := ParseMagnet("magnet:?xt=urn:btih:" + b32)
	if err != nil || mg2.InfoHash != mi.InfoHash {
		t.Fatal("base32 magnet")
	}
	if _, err := ParseMagnet("magnet:?dn=x"); err == nil {
		t.Fatal("magnet without hash accepted")
	}
}

func TestUnsafePathsStayInside(t *testing.T) {
	info := map[string]any{"name": "../../evil", "piece length": int64(16384), "pieces": strings.Repeat("x", 20),
		"files": []any{
			map[string]any{"length": int64(10), "path": []any{"..", "..", "x.exe"}},
			map[string]any{"length": int64(10), "path": []any{"C:", "Windows", "y.dll"}},
			map[string]any{"length": int64(10), "path": []any{"/etc", "passwd"}},
			map[string]any{"length": int64(10), "path": []any{"CON"}},
		}}
	pi, err := ParseInfo(Encode(info))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	st, err := newStorage(dir, pi)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range st.Paths() {
		rel, err := filepath.Rel(dir, p)
		if err != nil || strings.HasPrefix(rel, "..") {
			t.Errorf("escaped the download folder: %s", p)
		}
		if strings.Contains(filepath.Base(p), "CON") && !strings.HasPrefix(filepath.Base(p), "_") {
			t.Errorf("reserved name kept: %s", p)
		}
	}
}

// ---------------------------------------------------------------------------
// a tiny tracker for tests (HTTP and UDP)
// ---------------------------------------------------------------------------
type testTracker struct {
	mu    sync.Mutex
	peers map[string]map[string]bool
}

func newTestTracker() *testTracker { return &testTracker{peers: map[string]map[string]bool{}} }

func (tt *testTracker) register(ih, addr string) []byte {
	tt.mu.Lock()
	defer tt.mu.Unlock()
	if tt.peers[ih] == nil {
		tt.peers[ih] = map[string]bool{}
	}
	var out []byte
	for p := range tt.peers[ih] {
		if p == addr {
			continue
		}
		h, ps, _ := net.SplitHostPort(p)
		port, _ := strconv.Atoi(ps)
		out = append(out, net.ParseIP(h).To4()...)
		out = append(out, byte(port>>8), byte(port))
	}
	tt.peers[ih][addr] = true
	return out
}

func (tt *testTracker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	addr := net.JoinHostPort(host, q.Get("port"))
	peers := tt.register(q.Get("info_hash"), addr)
	w.Write(Encode(map[string]any{"interval": int64(60), "peers": string(peers)}))
}

func (tt *testTracker) serveUDP(conn *net.UDPConn) {
	buf := make([]byte, 2048)
	for {
		n, addr, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if n >= 16 && binary.BigEndian.Uint32(buf[8:12]) == 0 {
			resp := make([]byte, 16)
			copy(resp[4:8], buf[12:16])
			binary.BigEndian.PutUint64(resp[8:], 0xC0FFEE)
			conn.WriteToUDP(resp, addr)
		} else if n >= 98 && binary.BigEndian.Uint32(buf[8:12]) == 1 {
			port := binary.BigEndian.Uint16(buf[96:98])
			peers := tt.register(string(buf[16:36]), net.JoinHostPort(addr.IP.String(), strconv.Itoa(int(port))))
			resp := make([]byte, 20)
			binary.BigEndian.PutUint32(resp[0:], 1)
			copy(resp[4:8], buf[12:16])
			binary.BigEndian.PutUint32(resp[8:], 60)
			conn.WriteToUDP(append(resp, peers...), addr)
		}
	}
}

func newClient(t *testing.T, dht bool, boot []string) *Client {
	c, err := NewClient(Config{EnableDHT: dht, DHTBootstrap: boot, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func waitDone(t *testing.T, tor *Torrent, d time.Duration) {
	select {
	case <-tor.Done():
	case <-time.After(d):
		t.Fatalf("not complete after %v: %+v", d, tor.Stats())
	}
}

func sameTree(t *testing.T, files map[string][]byte, root string) {
	for name, data := range files {
		got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !bytes.Equal(got, data) {
			t.Fatalf("%s differs", name)
		}
	}
}

func TestSwarmHTTPTrackerTorrentAndMagnet(t *testing.T) {
	tt := newTestTracker()
	srv := httptest.NewServer(tt)
	defer srv.Close()
	tracker := srv.URL + "/announce"

	dir := t.TempDir()
	src := filepath.Join(dir, "seed", "Show")
	files := makeTree(t, src)
	mi, err := CreateTorrent(src, []string{tracker}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	seeder := newClient(t, false, nil)
	st, _ := seeder.Add(Spec{Info: mi.Info, Trackers: mi.Trackers, Dir: filepath.Join(dir, "seed"), Seed: true})
	waitDone(t, st, 10*time.Second) // already complete after checking
	if s := st.Stats(); s.State != StateSeeding {
		t.Fatalf("seeder state %s", s.State)
	}

	// leecher 1 has the .torrent; leecher 2 only the magnet link (metadata comes from peers)
	l1 := newClient(t, false, nil)
	mi2, _ := ParseMetaInfo(mi.Bytes())
	t1, _ := l1.Add(Spec{Info: mi2.Info, Trackers: mi2.Trackers, Dir: filepath.Join(dir, "l1"), Seed: true})
	l2 := newClient(t, false, nil)
	mg, _ := ParseMagnet(MagnetURI(mi.InfoHash, "", []string{tracker}))
	t2, _ := l2.Add(Spec{InfoHash: mg.InfoHash, Trackers: mg.Trackers, Dir: filepath.Join(dir, "l2"), Seed: true})

	waitDone(t, t1, 60*time.Second)
	waitDone(t, t2, 60*time.Second)
	sameTree(t, files, filepath.Join(dir, "l1", "Show"))
	sameTree(t, files, filepath.Join(dir, "l2", "Show"))
	if st.Stats().Uploaded == 0 {
		t.Error("seeder uploaded nothing")
	}
	if t2.Info() == nil || string(t2.MetaInfo()) == "" {
		t.Error("magnet torrent has no metadata")
	}
}

func TestSwarmUDPTracker(t *testing.T) {
	tt := newTestTracker()
	uc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer uc.Close()
	go tt.serveUDP(uc)
	tracker := "udp://" + uc.LocalAddr().String()
	dir := t.TempDir()
	data := randBytes(3_000_000)
	os.MkdirAll(filepath.Join(dir, "s"), 0o755)
	os.WriteFile(filepath.Join(dir, "s", "movie.mkv"), data, 0o644)
	mi, err := CreateTorrent(filepath.Join(dir, "s", "movie.mkv"), []string{tracker}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	seeder := newClient(t, false, nil)
	seeder.Add(Spec{Info: mi.Info, Trackers: mi.Trackers, Dir: filepath.Join(dir, "s"), Seed: true})
	time.Sleep(300 * time.Millisecond)
	leech := newClient(t, false, nil)
	tor, _ := leech.Add(Spec{InfoHash: mi.InfoHash, Trackers: mi.Trackers, Dir: filepath.Join(dir, "l")})
	waitDone(t, tor, 60*time.Second)
	got, _ := os.ReadFile(filepath.Join(dir, "l", "movie.mkv"))
	if !bytes.Equal(got, data) {
		t.Fatal("file differs")
	}
	if s := tor.Stats(); s.State != StateComplete {
		t.Errorf("non-seeding leecher should be %q, is %q", StateComplete, s.State)
	}
}

func TestSwarmDHTOnly(t *testing.T) {
	boot := newClient(t, true, []string{})
	bootAddr := fmt.Sprintf("127.0.0.1:%d", boot.Port())
	dir := t.TempDir()
	data := randBytes(2_000_000)
	os.MkdirAll(filepath.Join(dir, "s"), 0o755)
	os.WriteFile(filepath.Join(dir, "s", "talk.mp4"), data, 0o644)
	mi, err := CreateTorrent(filepath.Join(dir, "s", "talk.mp4"), nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	seeder := newClient(t, true, []string{bootAddr})
	time.Sleep(500 * time.Millisecond) // join the DHT
	seeder.Add(Spec{Info: mi.Info, Dir: filepath.Join(dir, "s"), Seed: true})
	time.Sleep(1500 * time.Millisecond) // the announce reaches the bootstrap node
	leech := newClient(t, true, []string{bootAddr})
	time.Sleep(500 * time.Millisecond)
	tor, _ := leech.Add(Spec{InfoHash: mi.InfoHash, Dir: filepath.Join(dir, "l")}) // trackerless magnet
	waitDone(t, tor, 60*time.Second)
	got, _ := os.ReadFile(filepath.Join(dir, "l", "talk.mp4"))
	if !bytes.Equal(got, data) {
		t.Fatal("file differs")
	}
}

func TestResumeChecksExistingData(t *testing.T) {
	dir := t.TempDir()
	data := randBytes(1_000_000)
	os.MkdirAll(filepath.Join(dir, "x"), 0o755)
	os.WriteFile(filepath.Join(dir, "x", "f.bin"), data, 0o644)
	mi, _ := CreateTorrent(filepath.Join(dir, "x", "f.bin"), nil, "", nil)
	// corrupt one byte in the middle: that piece must be found missing
	bad := append([]byte(nil), data...)
	bad[500_000] ^= 0xff
	os.MkdirAll(filepath.Join(dir, "y"), 0o755)
	os.WriteFile(filepath.Join(dir, "y", "f.bin"), bad, 0o644)
	c := newClient(t, false, nil)
	tor, _ := c.Add(Spec{Info: mi.Info, Dir: filepath.Join(dir, "y")})
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && tor.Stats().State == StateChecking {
		time.Sleep(20 * time.Millisecond)
	}
	s := tor.Stats()
	if s.Complete || s.Have != s.Total-mi.Info.PieceLength {
		t.Fatalf("want all but one piece, have %d of %d (piece %d)", s.Have, s.Total, mi.Info.PieceLength)
	}
}

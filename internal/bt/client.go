package bt

import (
	"bufio"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"
)

const Version = "2.1.1"

type Config struct {
	ListenPort   int // TCP for peers + UDP for the DHT; 0 = pick one
	EnableDHT    bool
	DHTBootstrap []string // nil = DefaultBootstrap
	MaxPeers     int      // per torrent (default 50)
	UploadKBps   int      // 0 = unlimited
	DownloadKBps int
	Logf         func(format string, args ...any)
}

type Client struct {
	cfg    Config
	peerID [20]byte
	ln     net.Listener
	udp    *net.UDPConn
	dht    *DHT
	port   int
	up     *limiter
	down   *limiter

	mu       sync.Mutex
	torrents map[InfoHash]*Torrent
	closed   chan struct{}
}

func NewClient(cfg Config) (*Client, error) {
	if cfg.MaxPeers <= 0 {
		cfg.MaxPeers = 50
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	c := &Client{cfg: cfg, torrents: map[InfoHash]*Torrent{}, closed: make(chan struct{}),
		up: newLimiter(cfg.UploadKBps * 1024), down: newLimiter(cfg.DownloadKBps * 1024)}
	copy(c.peerID[:], "-AM2100-")
	rand.Read(c.peerID[8:])
	for i := 8; i < 20; i++ {
		c.peerID[i] = "0123456789abcdefghijklmnopqrstuvwxyz"[int(c.peerID[i])%36]
	}
	ports := []int{}
	if cfg.ListenPort > 0 {
		for p := cfg.ListenPort; p < cfg.ListenPort+10 && p < 65536; p++ {
			ports = append(ports, p)
		}
	}
	ports = append(ports, 0)
	var err error
	for _, p := range ports {
		c.ln, err = net.Listen("tcp", ":"+strconv.Itoa(p))
		if err != nil {
			continue
		}
		c.port = c.ln.Addr().(*net.TCPAddr).Port
		if cfg.EnableDHT {
			c.udp, err = net.ListenUDP("udp4", &net.UDPAddr{Port: c.port})
			if err != nil {
				c.ln.Close()
				continue
			}
		}
		break
	}
	if err != nil {
		return nil, fmt.Errorf("cannot open a port for BitTorrent: %w", err)
	}
	if cfg.EnableDHT {
		b := cfg.DHTBootstrap
		if b == nil {
			b = DefaultBootstrap
		}
		c.dht = NewDHT(c.udp, b, cfg.Logf)
	}
	go c.acceptLoop()
	return c, nil
}

func (c *Client) Port() int      { return c.port }
func (c *Client) PeerID() string { return string(c.peerID[:]) }

func (c *Client) DHTNodes() int {
	if c.dht == nil {
		return 0
	}
	return c.dht.NumNodes()
}

func (c *Client) SetLimits(upKBps, downKBps int) {
	c.up.SetRate(upKBps * 1024)
	c.down.SetRate(downKBps * 1024)
}

func (c *Client) Close() {
	select {
	case <-c.closed:
		return
	default:
		close(c.closed)
	}
	c.mu.Lock()
	ts := make([]*Torrent, 0, len(c.torrents))
	for _, t := range c.torrents {
		ts = append(ts, t)
	}
	c.mu.Unlock()
	var wg sync.WaitGroup
	for _, t := range ts {
		wg.Add(1)
		go func(t *Torrent) { defer wg.Done(); t.Stop() }(t)
	}
	wg.Wait()
	c.ln.Close()
	if c.dht != nil {
		c.dht.Close()
	}
	if c.udp != nil {
		c.udp.Close()
	}
}

// Spec describes a torrent to add. Either Info or just InfoHash (magnet) is needed.
type Spec struct {
	InfoHash InfoHash
	Info     *Info
	Name     string
	Trackers []string
	Peers    []string
	Dir      string // download folder (the torrent's file or top folder is created inside)
	Seed     bool   // keep uploading after the download completes
}

func (c *Client) Add(s Spec) (*Torrent, error) {
	if s.Info != nil {
		s.InfoHash = sha1Sum(s.Info.Raw)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if t := c.torrents[s.InfoHash]; t != nil {
		return t, nil
	}
	t := newTorrent(c, s)
	c.torrents[s.InfoHash] = t
	go t.run()
	return t, nil
}

func (c *Client) Get(ih InfoHash) *Torrent {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.torrents[ih]
}

func (c *Client) Remove(ih InfoHash) {
	c.mu.Lock()
	t := c.torrents[ih]
	delete(c.torrents, ih)
	c.mu.Unlock()
	if t != nil {
		t.Stop()
	}
}

func (c *Client) acceptLoop() {
	for {
		conn, err := c.ln.Accept()
		if err != nil {
			select {
			case <-c.closed:
				return
			default:
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		go c.handleIncoming(conn)
	}
}

func (c *Client) handleIncoming(conn net.Conn) {
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	br := bufio.NewReaderSize(conn, 64<<10)
	h, err := readHandshakeStart(br)
	if err != nil {
		conn.Close()
		return
	}
	t := c.Get(h.infoHash)
	if t == nil || t.isStopped() {
		conn.Close()
		return
	}
	if err := writeHandshake(conn, h.infoHash, c.peerID); err != nil {
		conn.Close()
		return
	}
	id, err := readPeerID(br)
	if err != nil {
		conn.Close()
		return
	}
	conn.SetDeadline(time.Time{})
	t.addConn(conn, br, h.reserved, id, true)
}

func (c *Client) dial(t *Torrent, addr string) error {
	conn, err := net.DialTimeout("tcp", addr, 10*time.Second)
	if err != nil {
		return err
	}
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	if err := writeHandshake(conn, t.ih, c.peerID); err != nil {
		conn.Close()
		return err
	}
	br := bufio.NewReaderSize(conn, 64<<10)
	h, err := readHandshakeStart(br)
	if err != nil {
		conn.Close()
		return err
	}
	if h.infoHash != t.ih {
		conn.Close()
		return errors.New("peer answered for a different torrent")
	}
	id, err := readPeerID(br)
	if err != nil {
		conn.Close()
		return err
	}
	conn.SetDeadline(time.Time{})
	if !t.addConn(conn, br, h.reserved, id, false) {
		return errors.New("peer not accepted")
	}
	return nil
}

// ---------------------------------------------------------------------------
type limiter struct {
	mu    sync.Mutex
	rate  float64
	allow float64
	last  time.Time
}

func newLimiter(bps int) *limiter {
	return &limiter{rate: float64(bps), allow: float64(bps), last: time.Now()}
}

func (l *limiter) SetRate(bps int) {
	l.mu.Lock()
	l.rate, l.allow = float64(bps), float64(bps)
	l.mu.Unlock()
}

func (l *limiter) Wait(n int, stop <-chan struct{}) bool {
	for {
		l.mu.Lock()
		if l.rate <= 0 {
			l.mu.Unlock()
			return true
		}
		now := time.Now()
		l.allow += now.Sub(l.last).Seconds() * l.rate
		if l.allow > l.rate {
			l.allow = l.rate
		}
		l.last = now
		if l.allow >= float64(n) || l.allow >= l.rate {
			l.allow -= float64(n)
			l.mu.Unlock()
			return true
		}
		wait := time.Duration((float64(n) - l.allow) / l.rate * float64(time.Second))
		l.mu.Unlock()
		if wait > 250*time.Millisecond {
			wait = 250 * time.Millisecond
		}
		select {
		case <-stop:
			return false
		case <-time.After(wait):
		}
	}
}

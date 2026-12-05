package bt

import (
	"bufio"
	"context"
	"crypto/sha1"
	"errors"
	"math/rand"
	"net"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

func sha1Sum(b []byte) InfoHash { return sha1.Sum(b) }

const (
	StateMetadata    = "metadata"
	StateChecking    = "checking"
	StateDownloading = "downloading"
	StateSeeding     = "seeding"
	StateComplete    = "complete"
	StateStopped     = "stopped"
	StateError       = "error"
)

type blockKey struct{ piece, begin int }

type upReq struct{ piece, begin, length int }

type pieceState struct {
	index     int
	size      int
	nblocks   int
	got       []bool
	req       []int8
	gotCount  int
	buf       []byte
	verifying bool
}

type addrInfo struct {
	connected bool
	lastTry   time.Time
	fails     int
	source    string
}

type rate struct {
	acc float64
	cur float64
}

func (r *rate) add(n int) { r.acc += float64(n) }
func (r *rate) tick() {
	r.cur = r.cur*0.6 + r.acc*0.4
	r.acc = 0
}

type peer struct {
	t        *Torrent
	conn     net.Conn
	br       *bufio.Reader
	addr     string
	id       [20]byte
	incoming bool
	sendq    chan []byte
	upq      chan upReq
	closed   chan struct{}
	once     sync.Once

	// guarded by t.mu
	amChoking, amInterested     bool
	peerChoking, peerInterested bool
	has                         bitfield
	rawBits                     []byte
	haveCount                   int
	ext                         map[string]int
	metaSize                    int
	reqs                        map[blockKey]time.Time
	cancelled                   map[upReq]bool
	chokeGen                    int
	down, up                    rate
	metaOut                     int
	lastUseful                  time.Time
	gone                        bool
}

type Torrent struct {
	c        *Client
	ih       InfoHash
	dir      string
	trackers []string
	seed     bool

	mu         sync.Mutex
	name       string
	info       *Info
	st         *storage
	pieces     []*pieceState
	have       bitfield
	haveCount  int
	haveBytes  int64
	avail      []int
	inProgress map[int]*pieceState
	peers      map[*peer]bool
	addrs      map[string]*addrInfo
	metaSize   int
	meta       []byte
	metaGot    []bool
	metaReq    map[int]time.Time
	state      string
	err        error
	checking   float64
	downloaded int64
	uploaded   int64
	downRate   rate
	upRate     rate
	optimistic *peer
	chokeRound int
	hashFails  int
	announced  atomic.Bool
	dialing    int

	done     chan struct{}
	doneOnce sync.Once
	stop     chan struct{}
	stopOnce sync.Once
	wakeAnn  chan struct{}
}

func newTorrent(c *Client, s Spec) *Torrent {
	t := &Torrent{c: c, ih: s.InfoHash, dir: s.Dir, trackers: s.Trackers, seed: s.Seed, name: s.Name,
		inProgress: map[int]*pieceState{}, peers: map[*peer]bool{}, addrs: map[string]*addrInfo{},
		metaReq: map[int]time.Time{}, state: StateMetadata, done: make(chan struct{}), stop: make(chan struct{}),
		wakeAnn: make(chan struct{}, 1)}
	if t.name == "" {
		t.name = s.InfoHash.Hex()
	}
	for _, p := range s.Peers {
		t.addrs[p] = &addrInfo{source: "magnet"}
	}
	if s.Info != nil {
		t.mu.Lock()
		t.setInfoLocked(s.Info)
		t.mu.Unlock()
	}
	return t
}

// ---------------------------------------------------------------------------
// public API
// ---------------------------------------------------------------------------
func (t *Torrent) InfoHash() InfoHash    { return t.ih }
func (t *Torrent) Done() <-chan struct{} { return t.done }

func (t *Torrent) Info() *Info {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.info
}

func (t *Torrent) SetSeeding(on bool) {
	t.mu.Lock()
	t.seed = on
	if t.info != nil && t.haveCount == len(t.pieces) {
		if on {
			t.state = StateSeeding
		} else {
			t.state = StateComplete
		}
	}
	t.mu.Unlock()
}

// MetaInfo returns the .torrent bytes once the metadata is known.
func (t *Torrent) MetaInfo() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.info == nil {
		return nil
	}
	return (&MetaInfo{Info: t.info, InfoHash: t.ih, Trackers: t.trackers, CreatedBy: "Art Download Manager"}).Bytes()
}

func (t *Torrent) Magnet() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return MagnetURI(t.ih, t.name, t.trackers)
}

type Stats struct {
	State      string   `json:"state"`
	Name       string   `json:"name"`
	Total      int64    `json:"total"`
	Have       int64    `json:"have"`
	Downloaded int64    `json:"downloaded"`
	Uploaded   int64    `json:"uploaded"`
	DownRate   float64  `json:"down_rate"`
	UpRate     float64  `json:"up_rate"`
	Peers      int      `json:"peers"`
	Seeds      int      `json:"seeds"`
	Known      int      `json:"known"`
	Checking   float64  `json:"checking"`
	Err        string   `json:"error"`
	HasInfo    bool     `json:"has_info"`
	Complete   bool     `json:"complete"`
	Root       string   `json:"root"`
	Files      []string `json:"files"`
}

func (t *Torrent) Stats() Stats {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := Stats{State: t.state, Name: t.name, Have: t.haveBytes, Downloaded: t.downloaded, Uploaded: t.uploaded,
		DownRate: t.downRate.cur, UpRate: t.upRate.cur, Peers: len(t.peers), Known: len(t.addrs), Checking: t.checking,
		HasInfo: t.info != nil}
	if t.err != nil {
		s.Err = t.err.Error()
	}
	if t.info != nil {
		s.Total = t.info.Length
		s.Complete = t.haveCount == len(t.pieces)
		for p := range t.peers {
			if p.has != nil && p.haveCount == len(t.pieces) {
				s.Seeds++
			}
		}
		if t.st != nil {
			s.Root = t.st.Root()
			s.Files = t.st.Paths()
		}
	}
	return s
}

func (t *Torrent) isStopped() bool {
	select {
	case <-t.stop:
		return true
	default:
		return false
	}
}

// Stop closes all connections and tells trackers we left.
func (t *Torrent) Stop() {
	t.stopOnce.Do(func() {
		close(t.stop)
		t.mu.Lock()
		ps := make([]*peer, 0, len(t.peers))
		for p := range t.peers {
			ps = append(ps, p)
		}
		if t.state != StateError {
			t.state = StateStopped
		}
		t.mu.Unlock()
		for _, p := range ps {
			p.close()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		t.announceAll(ctx, "stopped")
		cancel()
		t.mu.Lock()
		if t.st != nil {
			t.st.Sync()
			t.st.Close()
		}
		t.mu.Unlock()
	})
}

// ---------------------------------------------------------------------------
// metadata + checking
// ---------------------------------------------------------------------------
func (t *Torrent) setInfoLocked(info *Info) {
	st, err := newStorage(t.dir, info)
	if err != nil {
		t.state, t.err = StateError, err
		return
	}
	t.info, t.st, t.name = info, st, info.Name
	n := info.NumPieces()
	t.pieces = make([]*pieceState, n)
	for i := range t.pieces {
		sz := int(info.PieceSize(i))
		nb := (sz + blockSize - 1) / blockSize
		t.pieces[i] = &pieceState{index: i, size: sz, nblocks: nb}
	}
	t.have = newBitfield(n)
	t.avail = make([]int, n)
	t.state = StateChecking
	for p := range t.peers {
		if p.rawBits != nil {
			t.applyBitfieldLocked(p, p.rawBits)
			p.rawBits = nil
		}
	}
	go t.checkExisting()
}

func (t *Torrent) checkExisting() {
	t.mu.Lock()
	info, st := t.info, t.st
	t.mu.Unlock()
	st.createEmpty()
	n := info.NumPieces()
	buf := make([]byte, info.PieceLength)
	var have []int
	for i := 0; i < n; i++ {
		if t.isStopped() {
			return
		}
		sz := info.PieceSize(i)
		if err := st.ReadAt(buf[:sz], int64(i)*info.PieceLength); err == nil && sha1.Sum(buf[:sz]) == info.Pieces[i] {
			have = append(have, i)
		}
		if i%16 == 0 {
			t.mu.Lock()
			t.checking = float64(i+1) / float64(n)
			t.mu.Unlock()
		}
	}
	t.mu.Lock()
	t.checking = 1
	for _, i := range have {
		t.markHaveLocked(i)
	}
	if t.state == StateChecking {
		t.state = StateDownloading
	}
	t.finishIfCompleteLocked()
	for p := range t.peers {
		for _, i := range have {
			p.send(encodeMsg(msgHave, u32(uint32(i))))
		}
		t.updateInterestLocked(p)
		t.fillLocked(p)
	}
	t.mu.Unlock()
	t.wakeAnnounce()
}

func (t *Torrent) markHaveLocked(i int) {
	if t.have.has(i) {
		return
	}
	t.have.set(i)
	t.haveCount++
	t.haveBytes += int64(t.pieces[i].size)
	t.pieces[i].buf = nil
	delete(t.inProgress, i)
}

func (t *Torrent) finishIfCompleteLocked() {
	if t.info == nil || t.haveCount != len(t.pieces) {
		return
	}
	if t.seed {
		t.state = StateSeeding
	} else {
		t.state = StateComplete
	}
	t.doneOnce.Do(func() {
		close(t.done)
		go func() {
			t.mu.Lock()
			st := t.st
			t.mu.Unlock()
			if st != nil {
				st.Sync()
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if t.announced.Load() {
				t.announceAll(ctx, "completed")
			}
		}()
	})
	for p := range t.peers {
		t.updateInterestLocked(p)
	}
}

// ---------------------------------------------------------------------------
// main loop: trackers, DHT, connections, choking
// ---------------------------------------------------------------------------
func (t *Torrent) wakeAnnounce() {
	select {
	case t.wakeAnn <- struct{}{}:
	default:
	}
}

func (t *Torrent) run() {
	go t.announceLoop()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	sec := 0
	for {
		select {
		case <-t.stop:
			return
		case <-tick.C:
		}
		sec++
		t.mu.Lock()
		t.downRate.tick()
		t.upRate.tick()
		for p := range t.peers {
			p.down.tick()
			p.up.tick()
		}
		if sec%5 == 0 {
			t.expireRequestsLocked()
		}
		if sec%10 == 0 {
			t.chokeLocked()
			t.dropUselessLocked()
		}
		if sec%120 == 0 {
			for p := range t.peers {
				p.send(u32(0)) // keep-alive
			}
		}
		toDial := t.pickDialsLocked()
		t.mu.Unlock()
		for _, a := range toDial {
			go func(a string) {
				err := t.c.dial(t, a)
				t.mu.Lock()
				t.dialing--
				if ai := t.addrs[a]; ai != nil && err != nil {
					ai.fails++
				}
				t.mu.Unlock()
			}(a)
		}
	}
}

func (t *Torrent) pickDialsLocked() []string {
	if t.state == StateError || t.state == StateStopped {
		return nil
	}
	complete := t.info != nil && t.haveCount == len(t.pieces)
	if complete && !t.seed {
		return nil
	}
	want := t.c.cfg.MaxPeers - len(t.peers) - t.dialing
	if complete {
		want = 15 - len(t.peers) - t.dialing // seeders wait mostly for others to connect
	}
	if want <= 0 || t.dialing >= 8 {
		return nil
	}
	if want > 8-t.dialing {
		want = 8 - t.dialing
	}
	var out []string
	now := time.Now()
	for a, ai := range t.addrs {
		if len(out) >= want {
			break
		}
		if ai.connected || ai.fails > 5 || now.Sub(ai.lastTry) < time.Duration(ai.fails*30+10)*time.Second {
			continue
		}
		ai.lastTry = now
		out = append(out, a)
	}
	t.dialing += len(out)
	return out
}

func (t *Torrent) AddPeers(addrs []string, source string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, a := range addrs {
		if _, ok := t.addrs[a]; !ok && len(t.addrs) < 2000 {
			t.addrs[a] = &addrInfo{source: source}
		}
	}
}

func (t *Torrent) announceReq(event string) announceReq {
	t.mu.Lock()
	defer t.mu.Unlock()
	left := int64(16384)
	if t.info != nil {
		left = t.info.Length - t.haveBytes
	}
	return announceReq{InfoHash: t.ih, PeerID: t.c.peerID, Port: t.c.port, Uploaded: t.uploaded,
		Downloaded: t.downloaded, Left: left, Event: event}
}

func (t *Torrent) announceAll(ctx context.Context, event string) time.Duration {
	next := 30 * time.Minute
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, tr := range t.trackers {
		wg.Add(1)
		go func(tr string) {
			defer wg.Done()
			resp, err := announce(ctx, tr, t.announceReq(event))
			if err != nil {
				t.c.cfg.Logf("tracker %s: %v", tr, err)
				return
			}
			t.AddPeers(resp.Peers, "tracker")
			mu.Lock()
			if resp.Interval < next {
				next = resp.Interval
			}
			mu.Unlock()
		}(tr)
	}
	wg.Wait()
	return next
}

func (t *Torrent) announceLoop() {
	trackerNext := time.Now()
	dhtNext := time.Now()
	for {
		t.mu.Lock()
		private := t.info != nil && t.info.Private
		few := len(t.peers) < 5
		complete := t.info != nil && t.haveCount == len(t.pieces)
		active := !(complete && !t.seed) && t.state != StateError
		t.mu.Unlock()
		now := time.Now()
		if active && !now.Before(trackerNext) && len(t.trackers) > 0 {
			ev := ""
			if !t.announced.Load() {
				ev = "started"
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			iv := t.announceAll(ctx, ev)
			cancel()
			t.announced.Store(true)
			if iv < time.Minute {
				iv = time.Minute
			}
			if few && iv > 2*time.Minute {
				iv = 2 * time.Minute
			}
			trackerNext = time.Now().Add(iv)
		}
		if active && !private && t.c.dht != nil && !now.Before(dhtNext) {
			peers := t.c.dht.GetPeers(t.ih, t.c.port)
			t.AddPeers(peers, "dht")
			if few {
				dhtNext = time.Now().Add(time.Minute)
			} else {
				dhtNext = time.Now().Add(10 * time.Minute)
			}
		}
		wait := time.Until(trackerNext)
		if len(t.trackers) == 0 || (t.c.dht != nil && time.Until(dhtNext) < wait) {
			wait = time.Until(dhtNext)
		}
		if wait < 5*time.Second {
			wait = 5 * time.Second
		}
		select {
		case <-t.stop:
			return
		case <-t.wakeAnn:
			trackerNext, dhtNext = time.Now(), time.Now()
			time.Sleep(time.Second)
		case <-time.After(wait):
		}
	}
}

// chokeLocked keeps up to 4 interested peers unchoked (fastest first) plus one optimistic slot.
func (t *Torrent) chokeLocked() {
	t.chokeRound++
	seeding := t.info != nil && t.haveCount == len(t.pieces)
	var interested []*peer
	for p := range t.peers {
		if p.peerInterested {
			interested = append(interested, p)
		}
	}
	sort.Slice(interested, func(i, j int) bool {
		if seeding {
			return interested[i].up.cur > interested[j].up.cur
		}
		return interested[i].down.cur > interested[j].down.cur
	})
	keep := map[*peer]bool{}
	for i, p := range interested {
		if i >= 4 {
			break
		}
		keep[p] = true
	}
	if t.chokeRound%3 == 0 || t.optimistic == nil || !t.peers[t.optimistic] {
		var choked []*peer
		for _, p := range interested {
			if !keep[p] {
				choked = append(choked, p)
			}
		}
		t.optimistic = nil
		if len(choked) > 0 {
			t.optimistic = choked[rand.Intn(len(choked))]
		}
	}
	if t.optimistic != nil {
		keep[t.optimistic] = true
	}
	if seeding && !t.seed {
		keep = map[*peer]bool{}
	}
	for p := range t.peers {
		t.setChokeLocked(p, !keep[p])
	}
}

func (t *Torrent) setChokeLocked(p *peer, choke bool) {
	if p.amChoking == choke {
		return
	}
	p.amChoking = choke
	if choke {
		p.chokeGen++
		p.send(encodeMsg(msgChoke))
	} else {
		p.send(encodeMsg(msgUnchoke))
	}
}

func (t *Torrent) unchokedCountLocked() int {
	n := 0
	for p := range t.peers {
		if !p.amChoking {
			n++
		}
	}
	return n
}

func (t *Torrent) dropUselessLocked() {
	complete := t.info != nil && t.haveCount == len(t.pieces)
	for p := range t.peers {
		// two seeders have nothing to say to each other
		if complete && p.has != nil && p.haveCount == len(t.pieces) {
			go p.close()
			continue
		}
		if time.Since(p.lastUseful) > 5*time.Minute && !p.peerInterested && !p.amInterested {
			go p.close()
		}
	}
}

// ---------------------------------------------------------------------------
// peers
// ---------------------------------------------------------------------------
func (t *Torrent) addConn(conn net.Conn, br *bufio.Reader, reserved [8]byte, id [20]byte, incoming bool) bool {
	addr := conn.RemoteAddr().String()
	t.mu.Lock()
	if t.isStopped() || id == t.c.peerID || len(t.peers) >= t.c.cfg.MaxPeers+10 || t.state == StateError {
		t.mu.Unlock()
		conn.Close()
		return false
	}
	for p := range t.peers {
		if p.id == id {
			t.mu.Unlock()
			conn.Close()
			return false
		}
	}
	p := &peer{t: t, conn: conn, br: br, addr: addr, id: id, incoming: incoming, sendq: make(chan []byte, 1024),
		upq: make(chan upReq, 256), closed: make(chan struct{}), amChoking: true, peerChoking: true,
		reqs: map[blockKey]time.Time{}, cancelled: map[upReq]bool{}, lastUseful: time.Now()}
	t.peers[p] = true
	if !incoming {
		if ai := t.addrs[addr]; ai != nil {
			ai.connected, ai.fails = true, 0
		}
	}
	if reserved[5]&0x10 != 0 {
		hs := map[string]any{"m": map[string]any{"ut_metadata": int64(extUtMetadata)}, "v": "ADM " + Version,
			"p": int64(t.c.port), "reqq": int64(250)}
		if t.info != nil {
			hs["metadata_size"] = int64(len(t.info.Raw))
		}
		p.send(encodeMsg(msgExtended, []byte{0}, Encode(hs)))
	}
	if t.info != nil && t.haveCount > 0 && t.state != StateChecking {
		p.send(encodeMsg(msgBitfield, t.have))
	}
	if reserved[7]&0x01 != 0 && t.c.dht != nil {
		p.send(encodeMsg(msgPort, []byte{byte(t.c.port >> 8), byte(t.c.port)}))
	}
	if t.unchokedCountLocked() < 4 && t.state != StateComplete {
		t.setChokeLocked(p, false)
	}
	t.mu.Unlock()
	go p.writeLoop()
	go p.uploadLoop()
	go p.readLoop()
	return true
}

func (p *peer) send(b []byte) {
	select {
	case p.sendq <- b:
	default:
		go p.close() // the peer is not keeping up
	}
}

func (p *peer) close() {
	p.once.Do(func() {
		close(p.closed)
		p.conn.Close()
		p.t.removePeer(p)
	})
}

func (p *peer) writeLoop() {
	w := bufio.NewWriterSize(p.conn, 64<<10)
	for {
		select {
		case <-p.closed:
			return
		case b := <-p.sendq:
			p.conn.SetWriteDeadline(time.Now().Add(2 * time.Minute))
			if _, err := w.Write(b); err != nil {
				p.close()
				return
			}
			if len(p.sendq) == 0 {
				if err := w.Flush(); err != nil {
					p.close()
					return
				}
			}
		}
	}
}

func (p *peer) uploadLoop() {
	t := p.t
	for {
		var r upReq
		select {
		case <-p.closed:
			return
		case r = <-p.upq:
		}
		t.mu.Lock()
		ok := !p.amChoking && !p.cancelled[r] && t.st != nil && t.have.has(r.piece)
		delete(p.cancelled, r)
		gen := p.chokeGen
		st := t.st
		var plen int64
		if t.info != nil {
			plen = t.info.PieceLength
		}
		t.mu.Unlock()
		if !ok {
			continue
		}
		data := make([]byte, r.length)
		if err := st.ReadAt(data, int64(r.piece)*plen+int64(r.begin)); err != nil {
			continue
		}
		if !t.c.up.Wait(r.length, p.closed) {
			return
		}
		t.mu.Lock()
		if p.chokeGen != gen || p.gone {
			t.mu.Unlock()
			continue
		}
		t.uploaded += int64(r.length)
		t.upRate.add(r.length)
		p.up.add(r.length)
		p.lastUseful = time.Now()
		t.mu.Unlock()
		p.send(encodeMsg(msgPiece, u32(uint32(r.piece), uint32(r.begin)), data))
	}
}

func decReq(ps *pieceState, begin int) {
	if ps != nil && ps.req != nil {
		if b := begin / blockSize; b < len(ps.req) && ps.req[b] > 0 {
			ps.req[b]--
		}
	}
}

func (t *Torrent) removePeer(p *peer) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.peers[p] {
		return
	}
	delete(t.peers, p)
	p.gone = true
	for k := range p.reqs {
		decReq(t.pieces[k.piece], k.begin)
	}
	p.reqs = nil
	if p.has != nil {
		for i := range t.avail {
			if p.has.has(i) {
				t.avail[i]--
			}
		}
	}
	if ai := t.addrs[p.addr]; ai != nil {
		ai.connected = false
	}
	if t.optimistic == p {
		t.optimistic = nil
	}
	// hand the freed blocks to others
	for q := range t.peers {
		t.fillLocked(q)
	}
}

func (p *peer) readLoop() {
	defer p.close()
	t := p.t
	for {
		m, err := readMessage(p.br, p.conn)
		if err != nil {
			return
		}
		if m.keep {
			continue
		}
		if m.id == msgPiece {
			if !t.c.down.Wait(len(m.payload), p.closed) {
				return
			}
		}
		if err := t.handle(p, m); err != nil {
			t.c.cfg.Logf("peer %s: %v", p.addr, err)
			return
		}
	}
}

var errProto = errors.New("protocol error")

func (t *Torrent) handle(p *peer, m message) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if p.gone {
		return errors.New("gone")
	}
	pl := m.payload
	switch m.id {
	case msgChoke:
		p.peerChoking = true
		for k := range p.reqs {
			decReq(t.pieces[k.piece], k.begin)
			delete(p.reqs, k)
		}
	case msgUnchoke:
		p.peerChoking = false
		t.fillLocked(p)
	case msgInterested:
		p.peerInterested = true
		if p.amChoking && t.unchokedCountLocked() < 4 {
			t.setChokeLocked(p, false)
		}
	case msgNotInterested:
		p.peerInterested = false
	case msgHave:
		if len(pl) != 4 {
			return errProto
		}
		i := int(uint32(pl[0])<<24 | uint32(pl[1])<<16 | uint32(pl[2])<<8 | uint32(pl[3]))
		if t.info == nil {
			if p.rawBits == nil {
				p.rawBits = []byte{}
			}
			for len(p.rawBits) <= i/8 && len(p.rawBits) < 1<<20 {
				p.rawBits = append(p.rawBits, 0)
			}
			if i/8 < len(p.rawBits) {
				bitfield(p.rawBits).set(i)
			}
			return nil
		}
		if i < 0 || i >= len(t.pieces) {
			return errProto
		}
		if p.has == nil {
			p.has = newBitfield(len(t.pieces))
		}
		if !p.has.has(i) {
			p.has.set(i)
			p.haveCount++
			t.avail[i]++
		}
		if !t.have.has(i) && !p.amInterested {
			p.amInterested = true
			p.send(encodeMsg(msgInterested))
		}
		t.fillLocked(p)
	case msgBitfield:
		if t.info == nil {
			p.rawBits = append([]byte(nil), pl...)
			return nil
		}
		if len(pl) != (len(t.pieces)+7)/8 {
			return errProto
		}
		t.applyBitfieldLocked(p, pl)
	case msgRequest:
		if len(pl) != 12 {
			return errProto
		}
		i, begin, length := be32(pl), be32(pl[4:]), be32(pl[8:])
		if t.info == nil || i >= len(t.pieces) || length <= 0 || length > maxBlock || begin < 0 ||
			int64(begin)+int64(length) > int64(t.pieces[i].size) {
			return errProto
		}
		if p.amChoking || !t.have.has(i) {
			return nil
		}
		select {
		case p.upq <- upReq{i, begin, length}:
		default:
		}
	case msgCancel:
		if len(pl) == 12 {
			if len(p.cancelled) < 1024 {
				p.cancelled[upReq{be32(pl), be32(pl[4:]), be32(pl[8:])}] = true
			}
		}
	case msgPiece:
		if len(pl) < 8 {
			return errProto
		}
		return t.gotBlockLocked(p, be32(pl), be32(pl[4:]), pl[8:])
	case msgPort:
		if len(pl) == 2 && t.c.dht != nil {
			host, _, _ := net.SplitHostPort(p.addr)
			go t.c.dht.AddNode(host, int(pl[0])<<8|int(pl[1]))
		}
	case msgExtended:
		if len(pl) < 1 {
			return errProto
		}
		return t.handleExtendedLocked(p, pl[0], pl[1:])
	}
	return nil
}

func be32(b []byte) int {
	return int(uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3]))
}

func (t *Torrent) applyBitfieldLocked(p *peer, raw []byte) {
	if len(raw) != (len(t.pieces)+7)/8 {
		return
	}
	if p.has != nil {
		for i := range t.pieces {
			if p.has.has(i) {
				t.avail[i]--
			}
		}
	}
	p.has = append(bitfield(nil), raw...)
	p.haveCount = 0
	for i := range t.pieces {
		if p.has.has(i) {
			p.haveCount++
			t.avail[i]++
		}
	}
	t.updateInterestLocked(p)
	t.fillLocked(p)
}

func (t *Torrent) updateInterestLocked(p *peer) {
	want := false
	if t.info != nil && t.haveCount < len(t.pieces) && p.has != nil {
		for i := range t.pieces {
			if p.has.has(i) && !t.have.has(i) {
				want = true
				break
			}
		}
	}
	if want != p.amInterested {
		p.amInterested = want
		if want {
			p.send(encodeMsg(msgInterested))
		} else {
			p.send(encodeMsg(msgNotInterested))
		}
	}
}

// ---------------------------------------------------------------------------
// requesting
// ---------------------------------------------------------------------------
func (t *Torrent) fillLocked(p *peer) {
	if t.info == nil || p.peerChoking || !p.amInterested || p.has == nil || t.state == StateChecking || p.gone {
		return
	}
	max := 32 + int(p.down.cur/float64(blockSize))
	if max > 250 {
		max = 250
	}
	for len(p.reqs) < max {
		ps, b, ok := t.pickBlockLocked(p)
		if !ok {
			return
		}
		begin := b * blockSize
		length := blockSize
		if begin+length > ps.size {
			length = ps.size - begin
		}
		p.reqs[blockKey{ps.index, begin}] = time.Now()
		ps.req[b]++
		p.send(encodeMsg(msgRequest, u32(uint32(ps.index), uint32(begin), uint32(length))))
	}
}

func (t *Torrent) startPieceLocked(i int) *pieceState {
	ps := t.pieces[i]
	ps.got = make([]bool, ps.nblocks)
	ps.req = make([]int8, ps.nblocks)
	ps.gotCount = 0
	ps.buf = make([]byte, ps.size)
	t.inProgress[i] = ps
	return ps
}

func (t *Torrent) pickBlockLocked(p *peer) (*pieceState, int, bool) {
	// 1. finish pieces already started
	for i, ps := range t.inProgress {
		if ps.verifying || !p.has.has(i) {
			continue
		}
		for b := 0; b < ps.nblocks; b++ {
			if !ps.got[b] && ps.req[b] == 0 {
				return ps, b, true
			}
		}
	}
	// 2. start the rarest piece this peer has
	best, bestAvail := -1, 1<<30
	n := len(t.pieces)
	off := rand.Intn(n)
	for k := 0; k < n; k++ {
		i := (k + off) % n
		if t.have.has(i) || !p.has.has(i) {
			continue
		}
		if _, busy := t.inProgress[i]; busy {
			continue
		}
		if t.avail[i] < bestAvail {
			best, bestAvail = i, t.avail[i]
		}
	}
	if best >= 0 {
		return t.startPieceLocked(best), 0, true
	}
	// 3. end game: ask a second peer for blocks still outstanding elsewhere
	for i, ps := range t.inProgress {
		if ps.verifying || !p.has.has(i) {
			continue
		}
		for b := 0; b < ps.nblocks; b++ {
			if !ps.got[b] && ps.req[b] < 2 {
				if _, mine := p.reqs[blockKey{i, b * blockSize}]; !mine {
					return ps, b, true
				}
			}
		}
	}
	return nil, 0, false
}

func (t *Torrent) expireRequestsLocked() {
	for p := range t.peers {
		stale := 0
		for k, at := range p.reqs {
			if time.Since(at) > 45*time.Second {
				decReq(t.pieces[k.piece], k.begin)
				delete(p.reqs, k)
				stale++
			}
		}
		if stale > 0 {
			for q := range t.peers {
				t.fillLocked(q)
			}
		}
	}
}

func (t *Torrent) gotBlockLocked(p *peer, i, begin int, data []byte) error {
	if t.info == nil || i >= len(t.pieces) || begin%blockSize != 0 {
		return errProto
	}
	ps := t.pieces[i]
	b := begin / blockSize
	if b >= ps.nblocks {
		return errProto
	}
	k := blockKey{i, begin}
	if _, ok := p.reqs[k]; ok {
		delete(p.reqs, k)
		decReq(ps, begin)
	}
	if t.inProgress[i] != ps || ps.got[b] || ps.verifying {
		t.fillLocked(p)
		return nil // duplicate from end game, or piece already done
	}
	want := blockSize
	if begin+want > ps.size {
		want = ps.size - begin
	}
	if len(data) != want {
		return errProto
	}
	copy(ps.buf[begin:], data)
	ps.got[b] = true
	ps.gotCount++
	t.downloaded += int64(len(data))
	t.downRate.add(len(data))
	p.down.add(len(data))
	p.lastUseful = time.Now()
	// end game: cancel the same block at other peers
	for q := range t.peers {
		if q != p {
			if _, ok := q.reqs[k]; ok {
				delete(q.reqs, k)
				decReq(ps, begin)
				q.send(encodeMsg(msgCancel, u32(uint32(i), uint32(begin), uint32(len(data)))))
			}
		}
	}
	if ps.gotCount == ps.nblocks {
		ps.verifying = true
		go t.verifyPiece(ps)
	}
	t.fillLocked(p)
	return nil
}

func (t *Torrent) verifyPiece(ps *pieceState) {
	t.mu.Lock()
	info, st, buf := t.info, t.st, ps.buf
	t.mu.Unlock()
	ok := sha1.Sum(buf) == info.Pieces[ps.index]
	var werr error
	if ok {
		werr = st.WriteAt(buf, int64(ps.index)*info.PieceLength)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	ps.verifying = false
	if werr != nil {
		t.state, t.err = StateError, werr
		go t.Stop()
		return
	}
	if !ok {
		t.hashFails++
		t.startPieceLocked(ps.index) // throw it away and fetch again
		for p := range t.peers {
			t.fillLocked(p)
		}
		return
	}
	t.markHaveLocked(ps.index)
	for p := range t.peers {
		p.send(encodeMsg(msgHave, u32(uint32(ps.index))))
	}
	t.finishIfCompleteLocked()
	if t.haveCount < len(t.pieces) {
		for p := range t.peers {
			t.fillLocked(p)
		}
	}
}

// ---------------------------------------------------------------------------
// extension protocol + metadata (BEP 9 / 10)
// ---------------------------------------------------------------------------
func (t *Torrent) handleExtendedLocked(p *peer, id byte, body []byte) error {
	if id == 0 {
		v, err := Decode(body)
		if err != nil {
			return errProto
		}
		hs, _ := v.(map[string]any)
		if hs == nil {
			return errProto
		}
		p.ext = map[string]int{}
		for name, x := range ddict(hs, "m") {
			if n, ok := x.(int64); ok && n > 0 && n < 256 {
				p.ext[name] = int(n)
			}
		}
		if ms, ok := dint(hs, "metadata_size"); ok && ms > 0 && ms <= maxMetadataSize {
			p.metaSize = int(ms)
		}
		if port, ok := dint(hs, "p"); ok && port > 0 && port < 65536 && p.incoming {
			host, _, _ := net.SplitHostPort(p.addr)
			a := net.JoinHostPort(host, strconv.Itoa(int(port)))
			if _, ok := t.addrs[a]; !ok {
				t.addrs[a] = &addrInfo{source: "incoming", connected: true}
			}
		}
		t.requestMetaLocked(p)
		return nil
	}
	if id != extUtMetadata {
		return nil
	}
	v, n, err := DecodePrefix(body)
	if err != nil {
		return errProto
	}
	d, _ := v.(map[string]any)
	if d == nil {
		return errProto
	}
	mt, _ := dint(d, "msg_type")
	piece, _ := dint(d, "piece")
	switch mt {
	case 0: // request
		theirID := p.ext["ut_metadata"]
		if theirID == 0 {
			return nil
		}
		if t.info == nil || piece < 0 || int(piece)*blockSize >= len(t.info.Raw) {
			p.send(encodeMsg(msgExtended, []byte{byte(theirID)}, Encode(map[string]any{"msg_type": int64(2), "piece": piece})))
			return nil
		}
		start := int(piece) * blockSize
		end := start + blockSize
		if end > len(t.info.Raw) {
			end = len(t.info.Raw)
		}
		hdr := Encode(map[string]any{"msg_type": int64(1), "piece": piece, "total_size": int64(len(t.info.Raw))})
		p.send(encodeMsg(msgExtended, []byte{byte(theirID)}, hdr, t.info.Raw[start:end]))
	case 1: // data
		if p.metaOut > 0 {
			p.metaOut--
		}
		if t.info != nil || t.metaSize == 0 {
			return nil
		}
		np := (t.metaSize + blockSize - 1) / blockSize
		if piece < 0 || int(piece) >= np {
			return errProto
		}
		data := body[n:]
		want := blockSize
		if int(piece) == np-1 {
			want = t.metaSize - int(piece)*blockSize
		}
		if len(data) != want {
			return errProto
		}
		copy(t.meta[int(piece)*blockSize:], data)
		t.metaGot[piece] = true
		delete(t.metaReq, int(piece))
		for _, g := range t.metaGot {
			if !g {
				t.requestMetaLocked(p)
				return nil
			}
		}
		if sha1Sum(t.meta) != t.ih {
			t.c.cfg.Logf("metadata hash mismatch, retrying")
			t.metaSize = 0
			return errProto
		}
		info, err := ParseInfo(t.meta)
		if err != nil {
			t.state, t.err = StateError, err
			return nil
		}
		t.setInfoLocked(info)
	case 2: // reject
		if p.metaOut > 0 {
			p.metaOut--
		}
		delete(t.metaReq, int(piece))
	}
	return nil
}

func (t *Torrent) requestMetaLocked(p *peer) {
	if t.info != nil || p.metaSize == 0 || p.ext["ut_metadata"] == 0 {
		return
	}
	if t.metaSize == 0 {
		t.metaSize = p.metaSize
		np := (t.metaSize + blockSize - 1) / blockSize
		t.meta = make([]byte, t.metaSize)
		t.metaGot = make([]bool, np)
		t.metaReq = map[int]time.Time{}
	}
	if p.metaSize != t.metaSize {
		return
	}
	for i, g := range t.metaGot {
		if p.metaOut >= 2 {
			return
		}
		if g {
			continue
		}
		if at, ok := t.metaReq[i]; ok && time.Since(at) < 15*time.Second {
			continue
		}
		t.metaReq[i] = time.Now()
		p.metaOut++
		p.send(encodeMsg(msgExtended, []byte{byte(p.ext["ut_metadata"])}, Encode(map[string]any{"msg_type": int64(0), "piece": int64(i)})))
	}
}

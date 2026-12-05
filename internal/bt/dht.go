package bt

// A compact Mainline DHT node (BEP 5): answers ping / find_node / get_peers /
// announce_peer, and runs iterative get_peers lookups so magnet links work
// without trackers.

import (
	"bytes"
	"crypto/rand"
	"crypto/sha1"
	"encoding/binary"
	"errors"
	"net"
	"sort"
	"strconv"
	"sync"
	"time"
)

var DefaultBootstrap = []string{
	"router.bittorrent.com:6881",
	"dht.transmissionbt.com:6881",
	"router.utorrent.com:6881",
	"dht.libtorrent.org:25401",
}

type nodeID [20]byte

type dhtNode struct {
	id       nodeID
	addr     *net.UDPAddr
	lastSeen time.Time
	fails    int
}

type DHT struct {
	conn      *net.UDPConn
	id        nodeID
	bootstrap []string
	logf      func(string, ...any)

	mu       sync.Mutex
	nodes    map[string]*dhtNode // by addr
	pending  map[string]chan map[string]any
	peers    map[InfoHash]map[string]time.Time // peers announced to us
	secret   [2][8]byte
	rotated  time.Time
	tidSeq   uint16
	qBudget  int
	closed   chan struct{}
	allowLAN bool
}

func NewDHT(conn *net.UDPConn, bootstrap []string, logf func(string, ...any)) *DHT {
	d := &DHT{conn: conn, bootstrap: bootstrap, logf: logf, nodes: map[string]*dhtNode{},
		pending: map[string]chan map[string]any{}, peers: map[InfoHash]map[string]time.Time{}, closed: make(chan struct{}), qBudget: 200}
	rand.Read(d.id[:])
	rand.Read(d.secret[0][:])
	d.secret[1] = d.secret[0]
	d.rotated = time.Now()
	go d.readLoop()
	go d.maintain()
	return d
}

func (d *DHT) Close() {
	select {
	case <-d.closed:
	default:
		close(d.closed)
	}
}

func (d *DHT) Addr() *net.UDPAddr { return d.conn.LocalAddr().(*net.UDPAddr) }

func (d *DHT) NumNodes() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.nodes)
}

func xorLess(target, a, b nodeID) bool {
	for i := 0; i < 20; i++ {
		x, y := a[i]^target[i], b[i]^target[i]
		if x != y {
			return x < y
		}
	}
	return false
}

func (d *DHT) addNode(id nodeID, addr *net.UDPAddr) {
	if id == d.id || addr.Port == 0 {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	k := addr.String()
	if n, ok := d.nodes[k]; ok {
		n.id, n.lastSeen, n.fails = id, time.Now(), 0
		return
	}
	if len(d.nodes) >= 2000 {
		return
	}
	d.nodes[k] = &dhtNode{id: id, addr: addr, lastSeen: time.Now()}
}

func (d *DHT) closest(target nodeID, n int) []*dhtNode {
	d.mu.Lock()
	all := make([]*dhtNode, 0, len(d.nodes))
	for _, x := range d.nodes {
		if x.fails < 3 {
			c := *x // copy: the original changes under d.mu
			all = append(all, &c)
		}
	}
	d.mu.Unlock()
	sort.Slice(all, func(i, j int) bool { return xorLess(target, all[i].id, all[j].id) })
	if len(all) > n {
		all = all[:n]
	}
	return all
}

func compactNodes(ns []*dhtNode) string {
	var b bytes.Buffer
	for _, n := range ns {
		ip4 := n.addr.IP.To4()
		if ip4 == nil {
			continue
		}
		b.Write(n.id[:])
		b.Write(ip4)
		binary.Write(&b, binary.BigEndian, uint16(n.addr.Port))
	}
	return b.String()
}

func parseNodes(s string) []*dhtNode {
	var out []*dhtNode
	for i := 0; i+26 <= len(s); i += 26 {
		var id nodeID
		copy(id[:], s[i:i+20])
		ip := net.IP([]byte(s[i+20 : i+24]))
		port := binary.BigEndian.Uint16([]byte(s[i+24 : i+26]))
		if port > 0 {
			out = append(out, &dhtNode{id: id, addr: &net.UDPAddr{IP: ip, Port: int(port)}})
		}
	}
	return out
}

func compactAddr(a *net.UDPAddr) string {
	ip := a.IP.To4()
	if ip == nil {
		return ""
	}
	var b [6]byte
	copy(b[:], ip)
	binary.BigEndian.PutUint16(b[4:], uint16(a.Port))
	return string(b[:])
}

func (d *DHT) token(ip net.IP, gen int) string {
	h := sha1.New()
	h.Write(d.secret[gen][:])
	h.Write(ip.To16())
	return string(h.Sum(nil)[:8])
}

// ---------------------------------------------------------------------------
func (d *DHT) readLoop() {
	buf := make([]byte, 8192)
	for {
		n, addr, err := d.conn.ReadFromUDP(buf)
		if err != nil {
			select {
			case <-d.closed:
				return
			default:
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			time.Sleep(10 * time.Millisecond)
			continue
		}
		v, err := Decode(buf[:n])
		if err != nil {
			continue
		}
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		switch dstr(m, "y") {
		case "q":
			d.handleQuery(m, addr)
		case "r", "e":
			key := addr.String() + "|" + dstr(m, "t")
			d.mu.Lock()
			ch := d.pending[key]
			delete(d.pending, key)
			d.mu.Unlock()
			if ch != nil {
				ch <- m
			}
		}
	}
}

func (d *DHT) send(addr *net.UDPAddr, msg map[string]any) {
	d.conn.WriteToUDP(Encode(msg), addr)
}

func (d *DHT) handleQuery(m map[string]any, addr *net.UDPAddr) {
	d.mu.Lock()
	if d.qBudget <= 0 {
		d.mu.Unlock()
		return // over budget: drop (cheap protection against floods)
	}
	d.qBudget--
	d.mu.Unlock()
	a := ddict(m, "a")
	if a == nil {
		return
	}
	idStr := dstr(a, "id")
	if len(idStr) != 20 {
		return
	}
	var id nodeID
	copy(id[:], idStr)
	t := dstr(m, "t")
	reply := map[string]any{"id": string(d.id[:])}
	switch dstr(m, "q") {
	case "ping":
	case "find_node":
		var target nodeID
		copy(target[:], dstr(a, "target"))
		reply["nodes"] = compactNodes(d.closest(target, 8))
	case "get_peers":
		var ih InfoHash
		copy(ih[:], dstr(a, "info_hash"))
		reply["token"] = d.token(addr.IP, 0)
		d.mu.Lock()
		var vals []any
		for p, seen := range d.peers[ih] {
			if time.Since(seen) < 30*time.Minute {
				vals = append(vals, p)
			}
			if len(vals) >= 50 {
				break
			}
		}
		d.mu.Unlock()
		if len(vals) > 0 {
			reply["values"] = vals
		} else {
			reply["nodes"] = compactNodes(d.closest(nodeID(ih), 8))
		}
	case "announce_peer":
		tok := dstr(a, "token")
		if tok != d.token(addr.IP, 0) && tok != d.token(addr.IP, 1) {
			d.send(addr, map[string]any{"t": t, "y": "e", "e": []any{int64(203), "bad token"}})
			return
		}
		var ih InfoHash
		copy(ih[:], dstr(a, "info_hash"))
		port, _ := dint(a, "port")
		if ip, _ := dint(a, "implied_port"); ip == 1 {
			port = int64(addr.Port)
		}
		if port <= 0 || port > 65535 {
			return
		}
		cp := compactAddr(&net.UDPAddr{IP: addr.IP, Port: int(port)})
		if cp == "" {
			return
		}
		d.mu.Lock()
		if d.peers[ih] == nil {
			if len(d.peers) > 5000 {
				d.mu.Unlock()
				return
			}
			d.peers[ih] = map[string]time.Time{}
		}
		if len(d.peers[ih]) < 500 {
			d.peers[ih][cp] = time.Now()
		}
		d.mu.Unlock()
	default:
		d.send(addr, map[string]any{"t": t, "y": "e", "e": []any{int64(204), "method unknown"}})
		return
	}
	d.addNode(id, addr)
	d.send(addr, map[string]any{"t": t, "y": "r", "r": reply})
}

// query sends one KRPC query and waits for the answer.
func (d *DHT) query(addr *net.UDPAddr, q string, args map[string]any, timeout time.Duration) (map[string]any, error) {
	d.mu.Lock()
	d.tidSeq++
	t := string([]byte{byte(d.tidSeq >> 8), byte(d.tidSeq)})
	key := addr.String() + "|" + t
	ch := make(chan map[string]any, 1)
	d.pending[key] = ch
	d.mu.Unlock()
	args["id"] = string(d.id[:])
	d.send(addr, map[string]any{"t": t, "y": "q", "q": q, "a": args})
	select {
	case m := <-ch:
		if dstr(m, "y") == "e" {
			return nil, errors.New("dht error reply")
		}
		r := ddict(m, "r")
		if r == nil {
			return nil, errors.New("dht: bad reply")
		}
		if id := dstr(r, "id"); len(id) == 20 {
			var nid nodeID
			copy(nid[:], id)
			d.addNode(nid, addr)
		}
		return r, nil
	case <-time.After(timeout):
		d.mu.Lock()
		delete(d.pending, key)
		if n := d.nodes[addr.String()]; n != nil {
			n.fails++
		}
		d.mu.Unlock()
		return nil, errors.New("dht timeout")
	case <-d.closed:
		return nil, errors.New("dht closed")
	}
}

func (d *DHT) maintain() {
	d.bootstrapNow()
	tk := time.NewTicker(time.Second)
	defer tk.Stop()
	n := 0
	for {
		select {
		case <-d.closed:
			return
		case <-tk.C:
		}
		n++
		d.mu.Lock()
		d.qBudget = 200 // queries answered per second
		if time.Since(d.rotated) > 5*time.Minute {
			d.secret[1] = d.secret[0]
			rand.Read(d.secret[0][:])
			d.rotated = time.Now()
		}
		for k, x := range d.nodes {
			if x.fails >= 3 || time.Since(x.lastSeen) > 2*time.Hour {
				delete(d.nodes, k)
			}
		}
		for ih, ps := range d.peers {
			for p, seen := range ps {
				if time.Since(seen) > 30*time.Minute {
					delete(ps, p)
				}
			}
			if len(ps) == 0 {
				delete(d.peers, ih)
			}
		}
		few := len(d.nodes) < 8
		d.mu.Unlock()
		if few && n%15 == 0 {
			d.bootstrapNow()
		} else if n%300 == 0 {
			go d.findNode(d.id)
		}
	}
}

func (d *DHT) bootstrapNow() {
	for _, b := range d.bootstrap {
		go func(b string) {
			addr, err := net.ResolveUDPAddr("udp4", b)
			if err != nil {
				return
			}
			if r, err := d.query(addr, "find_node", map[string]any{"target": string(d.id[:])}, 5*time.Second); err == nil {
				for _, n := range parseNodes(dstr(r, "nodes")) {
					d.addNode(n.id, n.addr)
				}
				go d.findNode(d.id)
			}
		}(b)
	}
}

func (d *DHT) findNode(target nodeID) {
	seen := map[string]bool{}
	for round := 0; round < 4; round++ {
		var wg sync.WaitGroup
		for _, n := range d.closest(target, 8) {
			if seen[n.addr.String()] {
				continue
			}
			seen[n.addr.String()] = true
			wg.Add(1)
			go func(n *dhtNode) {
				defer wg.Done()
				if r, err := d.query(n.addr, "find_node", map[string]any{"target": string(target[:])}, 3*time.Second); err == nil {
					for _, x := range parseNodes(dstr(r, "nodes")) {
						d.addNode(x.id, x.addr)
					}
				}
			}(n)
		}
		wg.Wait()
	}
}

// GetPeers runs an iterative lookup and, if port > 0, announces us to the closest nodes.
func (d *DHT) GetPeers(ih InfoHash, port int) []string {
	target := nodeID(ih)
	type cand struct {
		n     *dhtNode
		token string
	}
	queried := map[string]bool{}
	var mu sync.Mutex
	peers := map[string]bool{}
	cands := map[string]*dhtNode{}
	responded := map[string]*cand{}
	for _, n := range d.closest(target, 16) {
		cands[n.addr.String()] = n
	}
	if len(cands) == 0 {
		d.bootstrapNow()
		time.Sleep(3 * time.Second)
		for _, n := range d.closest(target, 16) {
			cands[n.addr.String()] = n
		}
	}
	for round := 0; round < 8; round++ {
		mu.Lock()
		list := make([]*dhtNode, 0, len(cands))
		for k, n := range cands {
			if !queried[k] {
				list = append(list, n)
			}
		}
		mu.Unlock()
		if len(list) == 0 {
			break
		}
		sort.Slice(list, func(i, j int) bool { return xorLess(target, list[i].id, list[j].id) })
		if len(list) > 8 {
			list = list[:8]
		}
		var wg sync.WaitGroup
		for _, n := range list {
			queried[n.addr.String()] = true
			wg.Add(1)
			go func(n *dhtNode) {
				defer wg.Done()
				r, err := d.query(n.addr, "get_peers", map[string]any{"info_hash": string(ih[:])}, 3*time.Second)
				if err != nil {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				if tok := dstr(r, "token"); tok != "" {
					responded[n.addr.String()] = &cand{n, tok}
				}
				for _, v := range dlist(r, "values") {
					if s, ok := v.(string); ok && len(s) == 6 {
						for _, p := range parseCompact4(s) {
							peers[p] = true
						}
					}
				}
				for _, x := range parseNodes(dstr(r, "nodes")) {
					d.addNode(x.id, x.addr)
					if _, ok := cands[x.addr.String()]; !ok && len(cands) < 300 {
						cands[x.addr.String()] = x
					}
				}
			}(n)
		}
		wg.Wait()
	}
	if port > 0 {
		var rs []*cand
		for _, c := range responded {
			rs = append(rs, c)
		}
		sort.Slice(rs, func(i, j int) bool { return xorLess(target, rs[i].n.id, rs[j].n.id) })
		if len(rs) > 8 {
			rs = rs[:8]
		}
		for _, c := range rs {
			go d.query(c.n.addr, "announce_peer", map[string]any{"info_hash": string(ih[:]), "port": int64(port),
				"token": c.token, "implied_port": int64(0)}, 3*time.Second)
		}
	}
	out := make([]string, 0, len(peers))
	for p := range peers {
		out = append(out, p)
	}
	return out
}

// AddNode lets peers that told us their DHT port (wire message 9) join our table.
func (d *DHT) AddNode(host string, port int) {
	addr, err := net.ResolveUDPAddr("udp4", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return
	}
	go d.query(addr, "ping", map[string]any{}, 3*time.Second)
}

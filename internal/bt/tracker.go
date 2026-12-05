package bt

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type announceReq struct {
	InfoHash   InfoHash
	PeerID     [20]byte
	Port       int
	Uploaded   int64
	Downloaded int64
	Left       int64
	Event      string // "", started, completed, stopped
}

type announceResp struct {
	Interval time.Duration
	Peers    []string // host:port
}

func announce(ctx context.Context, tracker string, r announceReq) (*announceResp, error) {
	u, err := url.Parse(tracker)
	if err != nil {
		return nil, err
	}
	switch u.Scheme {
	case "http", "https":
		return announceHTTP(ctx, u, r)
	case "udp":
		return announceUDP(ctx, u.Host, r)
	}
	return nil, fmt.Errorf("unsupported tracker %q", u.Scheme)
}

var trackerClient = &http.Client{Timeout: 20 * time.Second}

func announceHTTP(ctx context.Context, u *url.URL, r announceReq) (*announceResp, error) {
	q := url.Values{}
	q.Set("peer_id", string(r.PeerID[:]))
	q.Set("port", strconv.Itoa(r.Port))
	q.Set("uploaded", strconv.FormatInt(r.Uploaded, 10))
	q.Set("downloaded", strconv.FormatInt(r.Downloaded, 10))
	q.Set("left", strconv.FormatInt(r.Left, 10))
	q.Set("compact", "1")
	q.Set("numwant", "80")
	if r.Event != "" {
		q.Set("event", r.Event)
	}
	// info_hash is raw bytes: url.Values would escape it fine, but some trackers are picky about order
	raw := "info_hash=" + url.QueryEscape(string(r.InfoHash[:])) + "&" + q.Encode()
	if u.RawQuery != "" {
		raw = u.RawQuery + "&" + raw
	}
	uu := *u
	uu.RawQuery = raw
	req, err := http.NewRequestWithContext(ctx, "GET", uu.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "ADM/"+Version)
	resp, err := trackerClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	v, err := Decode(body)
	if err != nil {
		return nil, fmt.Errorf("tracker sent an invalid reply (HTTP %d)", resp.StatusCode)
	}
	m, _ := v.(map[string]any)
	if m == nil {
		return nil, errors.New("tracker reply is not a dictionary")
	}
	if fr := dstr(m, "failure reason"); fr != "" {
		return nil, errors.New("tracker: " + fr)
	}
	out := &announceResp{Interval: 30 * time.Minute}
	if iv, ok := dint(m, "interval"); ok && iv > 0 {
		out.Interval = time.Duration(iv) * time.Second
	}
	switch p := m["peers"].(type) {
	case string:
		out.Peers = append(out.Peers, parseCompact4(p)...)
	case []any:
		for _, e := range p {
			if d, ok := e.(map[string]any); ok {
				port, _ := dint(d, "port")
				if ip := net.ParseIP(dstr(d, "ip")); ip != nil && port > 0 && port < 65536 {
					out.Peers = append(out.Peers, net.JoinHostPort(ip.String(), strconv.Itoa(int(port))))
				}
			}
		}
	}
	if p6 := dstr(m, "peers6"); p6 != "" {
		out.Peers = append(out.Peers, parseCompact6(p6)...)
	}
	return out, nil
}

func parseCompact4(s string) []string {
	var out []string
	for i := 0; i+6 <= len(s); i += 6 {
		ip := net.IP([]byte(s[i : i+4]))
		port := binary.BigEndian.Uint16([]byte(s[i+4 : i+6]))
		if port != 0 {
			out = append(out, net.JoinHostPort(ip.String(), strconv.Itoa(int(port))))
		}
	}
	return out
}

func parseCompact6(s string) []string {
	var out []string
	for i := 0; i+18 <= len(s); i += 18 {
		ip := net.IP([]byte(s[i : i+16]))
		port := binary.BigEndian.Uint16([]byte(s[i+16 : i+18]))
		if port != 0 {
			out = append(out, net.JoinHostPort(ip.String(), strconv.Itoa(int(port))))
		}
	}
	return out
}

// BEP 15
func announceUDP(ctx context.Context, host string, r announceReq) (*announceResp, error) {
	d := net.Dialer{}
	conn, err := d.DialContext(ctx, "udp", host)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	tid := func() uint32 {
		var b [4]byte
		rand.Read(b[:])
		return binary.BigEndian.Uint32(b[:])
	}
	roundTrip := func(req []byte, wantAction uint32, t uint32, minLen int) ([]byte, error) {
		buf := make([]byte, 4096)
		for attempt := 0; attempt < 3; attempt++ {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if _, err := conn.Write(req); err != nil {
				return nil, err
			}
			conn.SetReadDeadline(time.Now().Add(time.Duration(4<<attempt) * time.Second))
			for {
				n, err := conn.Read(buf)
				if err != nil {
					break
				}
				if n < 8 || binary.BigEndian.Uint32(buf[4:8]) != t {
					continue
				}
				action := binary.BigEndian.Uint32(buf[0:4])
				if action == 3 {
					return nil, errors.New("tracker: " + string(buf[8:n]))
				}
				if action != wantAction || n < minLen {
					return nil, errors.New("tracker sent a bad reply")
				}
				return buf[:n], nil
			}
		}
		return nil, errors.New("tracker did not answer")
	}
	t := tid()
	req := make([]byte, 16)
	binary.BigEndian.PutUint64(req[0:], 0x41727101980)
	binary.BigEndian.PutUint32(req[8:], 0)
	binary.BigEndian.PutUint32(req[12:], t)
	resp, err := roundTrip(req, 0, t, 16)
	if err != nil {
		return nil, err
	}
	connID := binary.BigEndian.Uint64(resp[8:16])
	t = tid()
	a := make([]byte, 98)
	binary.BigEndian.PutUint64(a[0:], connID)
	binary.BigEndian.PutUint32(a[8:], 1)
	binary.BigEndian.PutUint32(a[12:], t)
	copy(a[16:36], r.InfoHash[:])
	copy(a[36:56], r.PeerID[:])
	binary.BigEndian.PutUint64(a[56:], uint64(r.Downloaded))
	binary.BigEndian.PutUint64(a[64:], uint64(r.Left))
	binary.BigEndian.PutUint64(a[72:], uint64(r.Uploaded))
	ev := map[string]uint32{"": 0, "completed": 1, "started": 2, "stopped": 3}[r.Event]
	binary.BigEndian.PutUint32(a[80:], ev)
	binary.BigEndian.PutUint32(a[84:], 0) // ip
	binary.BigEndian.PutUint32(a[88:], tid())
	binary.BigEndian.PutUint32(a[92:], 80) // num_want (int32 -1 = default; 80 is fine)
	binary.BigEndian.PutUint16(a[96:], uint16(r.Port))
	resp, err = roundTrip(a, 1, t, 20)
	if err != nil {
		return nil, err
	}
	out := &announceResp{Interval: time.Duration(binary.BigEndian.Uint32(resp[8:12])) * time.Second}
	if out.Interval < time.Minute {
		out.Interval = 30 * time.Minute
	}
	if strings.Count(conn.RemoteAddr().String(), ":") > 1 { // IPv6 tracker → 18-byte peers
		out.Peers = parseCompact6(string(resp[20:]))
	} else {
		out.Peers = parseCompact4(string(resp[20:]))
	}
	return out, nil
}

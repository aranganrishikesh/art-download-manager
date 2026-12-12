package main

// Multi-connection HTTP(S) downloader with dynamic segmentation and resume.
//
// The file starts as one segment. Whenever a connection slot is free, the
// segment with the most bytes left is cut in half and a new connection takes
// the second half. Segment positions are saved on the item, so a paused or
// crashed download resumes where every connection stopped.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// chunk is the largest single read+write a connection does. Writes happen
// outside the task lock, so split() keeps at least one chunk in front of a
// running connection: a write in flight can never cross into a new segment.
const (
	chunk   = 256 * 1024
	minFill = 32 * 1024 // gather at least this much before touching the disk
)

var bufPool = sync.Pool{New: func() any { b := make([]byte, chunk); return &b }}

type Task interface {
	Run() error
	Stop(cancel bool)
	SetSpeed(kbps int)
}

type taskBase struct {
	it        *Item
	cfg       Settings
	net       *Net
	global    *RateLimiter
	lim       *RateLimiter
	ctx       context.Context
	cancelFn  context.CancelFunc
	stopped   atomic.Bool
	cancelled atomic.Bool
	notify    func(*Item)
}

func newTaskBase(it *Item, cfg Settings, n *Net, global *RateLimiter, notify func(*Item)) taskBase {
	ctx, cancel := context.WithCancel(context.Background())
	d := it.Data()
	return taskBase{it: it, cfg: cfg, net: n, global: global, lim: NewRateLimiter(d.SpeedLimitKBps * 1024),
		ctx: ctx, cancelFn: cancel, notify: notify}
}

func (b *taskBase) Stop(cancel bool) {
	if cancel {
		b.cancelled.Store(true)
	}
	b.stopped.Store(true)
	b.cancelFn()
}

func (b *taskBase) SetSpeed(kbps int) { b.lim.SetRate(kbps * 1024) }

func (b *taskBase) throttle(n int) error {
	if err := b.global.Wait(b.ctx, n); err != nil {
		return ErrStopped
	}
	if err := b.lim.Wait(b.ctx, n); err != nil {
		return ErrStopped
	}
	return nil
}

func retry[T any](b *taskBase, fn func() (T, error)) (T, error) {
	var zero T
	for attempt := 0; ; attempt++ {
		if b.stopped.Load() {
			return zero, ErrStopped
		}
		v, err := fn()
		if err == nil {
			return v, nil
		}
		if b.stopped.Load() {
			return zero, ErrStopped
		}
		if attempt >= b.cfg.Retries || !isRetryable(err) {
			return zero, err
		}
		b.it.setInfo(fmt.Sprintf("Retry %d: %v", attempt+1, err))
		d := time.Duration(1500*(1<<min(attempt, 4))) * time.Millisecond
		if sleepCtx(b.ctx, d) != nil {
			return zero, ErrStopped
		}
	}
}

// ---------------------------------------------------------------------------
type ProbeInfo struct {
	FinalURL    string `json:"final_url"`
	Size        int64  `json:"size"`
	Ranges      bool   `json:"ranges"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
}

func httpProbe(ctx context.Context, n *Net, rawurl string, headers map[string]string) (ProbeInfo, error) {
	info, resp, err := httpProbeKeep(ctx, n, rawurl, headers)
	if resp != nil {
		resp.Body.Close()
	}
	return info, err
}

// httpProbeKeep checks a link and also returns the open response (bytes 0-),
// so the download can carry on reading it instead of connecting again.
func httpProbeKeep(ctx context.Context, n *Net, rawurl string, headers map[string]string) (ProbeInfo, *http.Response, error) {
	resp, err := n.Open(ctx, rawurl, headers, 0, -1)
	if err != nil {
		return ProbeInfo{}, nil, err
	}
	info := ProbeInfo{FinalURL: resp.Request.URL.String(), Size: -1}
	if resp.StatusCode == 206 {
		cr := resp.Header.Get("Content-Range")
		if i := strings.LastIndex(cr, "/"); i >= 0 {
			if v, err := strconv.ParseInt(strings.TrimSpace(cr[i+1:]), 10, 64); err == nil {
				info.Size = v
				info.Ranges = true
			}
		}
	}
	if info.Size < 0 && resp.ContentLength >= 0 {
		info.Size = resp.ContentLength
	}
	info.Filename = filenameFromHeaders(resp.Header, info.FinalURL)
	ct := resp.Header.Get("Content-Type")
	if i := strings.Index(ct, ";"); i >= 0 {
		ct = ct[:i]
	}
	info.ContentType = strings.ToLower(strings.TrimSpace(ct))
	return info, resp, nil
}

// ---------------------------------------------------------------------------
type seg struct {
	start, pos, end int64 // end -1 = unknown size
	active          bool
}

func (s *seg) remaining() int64 {
	if s.end < 0 {
		return -1
	}
	return s.end - s.pos + 1
}

type HttpTask struct {
	taskBase
	mu     sync.Mutex
	segs   []*seg
	fatal  error
	wg     sync.WaitGroup
	url    string
	ranged bool
	part   string
	first  *http.Response // response of the link check (bytes 0-), handed to the first connection
}

// takeFirst returns the link-check response if a connection starts at byte 0.
func (t *HttpTask) takeFirst(start int64) *http.Response {
	t.mu.Lock()
	defer t.mu.Unlock()
	r := t.first
	if r == nil || start != 0 {
		return nil
	}
	t.first = nil
	return r
}

func (t *HttpTask) dropFirst() {
	t.mu.Lock()
	r := t.first
	t.first = nil
	t.mu.Unlock()
	if r != nil {
		r.Body.Close()
	}
}

func NewHttpTask(it *Item, cfg Settings, n *Net, global *RateLimiter, notify func(*Item)) *HttpTask {
	return &HttpTask{taskBase: newTaskBase(it, cfg, n, global, notify)}
}

func (t *HttpTask) Run() error {
	it := t.it
	it.Lock()
	it.d.Status = StConnecting
	it.rt.Info = ""
	startURL := it.d.FinalURL
	if startURL == "" {
		startURL = it.d.URL
	}
	headers := it.copyData().Headers
	it.Unlock()
	t.notify(it)

	var firstResp *http.Response
	info, err := retry(&t.taskBase, func() (ProbeInfo, error) {
		i, r, err := httpProbeKeep(t.ctx, t.net, startURL, headers)
		firstResp = r
		return i, err
	})
	if err != nil {
		return err
	}
	t.first = firstResp
	defer t.dropFirst()

	it.Lock()
	if strings.HasPrefix(info.ContentType, "text/html") && info.Size < 200_000 && len(it.d.Segments) == 0 {
		it.Unlock()
		return errors.New("server returned a web page instead of a file (link expired or needs a login?)")
	}
	if it.d.Size > 0 && info.Size > 0 && info.Size != it.d.Size {
		it.d.Segments = nil // the file changed on the server: start over
		it.d.Downloaded = 0
	}
	if it.d.AutoName && len(it.d.Segments) == 0 && info.Filename != "" && info.Filename != "download" {
		name := info.Filename
		if filepath.Ext(name) == "" && filepath.Ext(it.d.Filename) != "" {
			name += filepath.Ext(it.d.Filename)
		}
		if name != it.d.Filename {
			it.d.Filename = filepath.Base(uniquePath(it.d.SaveDir, name))
		}
	}
	it.d.AutoName = false
	it.d.FinalURL = info.FinalURL
	it.d.Size = info.Size
	it.d.Resumable = info.Ranges
	t.url, t.ranged = info.FinalURL, info.Ranges
	t.part = filepath.Join(it.d.SaveDir, it.d.Filename) + ".admpart"
	saved := append([][2]int64(nil), it.d.Segments...)
	size := it.d.Size
	saveDir := it.d.SaveDir
	it.Unlock()

	if err := os.MkdirAll(saveDir, 0o755); err != nil {
		return err
	}
	var downloaded int64
	if _, statErr := os.Stat(t.part); len(saved) > 0 && t.ranged && statErr == nil {
		var left int64
		for _, s := range saved {
			if s[0] <= s[1] {
				t.segs = append(t.segs, &seg{start: s[0], pos: s[0], end: s[1]})
				left += s[1] - s[0] + 1
			}
		}
		downloaded = size - left
		t.dropFirst() // resuming in the middle: the 0- response is no use
	} else {
		f, err := os.Create(t.part)
		if err != nil {
			return err
		}
		if size > 0 {
			if err := f.Truncate(size); err != nil {
				f.Close()
				return err
			}
		}
		f.Close()
		end := int64(-1)
		if size > 0 {
			end = size - 1
		}
		t.segs = []*seg{{start: 0, pos: 0, end: end}}
	}
	it.Lock()
	it.d.Downloaded = downloaded
	it.d.Status = StDownloading
	it.Unlock()
	t.notify(it)

	maxConn := 1
	if t.ranged {
		maxConn = t.cfg.Connections
	}
	minSplit := int64(t.cfg.MinSplitKB) * 1024

	lastT, lastB, lastSave := time.Now(), downloaded, time.Now()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		t.mu.Lock()
		if t.fatal != nil {
			t.mu.Unlock()
			break
		}
		var pending, active []*seg
		for _, s := range t.segs {
			if s.active {
				active = append(active, s)
			} else if s.end < 0 || s.pos <= s.end {
				pending = append(pending, s)
			}
		}
		if len(pending) == 0 && len(active) == 0 {
			t.mu.Unlock()
			break
		}
		if t.stopped.Load() {
			t.mu.Unlock()
			if len(active) == 0 {
				break
			}
		} else {
			slots := maxConn - len(active)
			for _, s := range pending {
				if slots <= 0 {
					break
				}
				t.spawn(s)
				slots--
			}
			for slots > 0 && t.ranged && t.split(minSplit) {
				slots--
			}
			t.mu.Unlock()
		}
		now := time.Now()
		if now.Sub(lastT) >= 500*time.Millisecond {
			it.Lock()
			inst := float64(it.d.Downloaded-lastB) / now.Sub(lastT).Seconds()
			if it.rt.Speed == 0 {
				it.rt.Speed = inst
			} else {
				it.rt.Speed = it.rt.Speed*0.6 + inst*0.4
			}
			lastT, lastB = now, it.d.Downloaded
			it.rt.ETA = -1
			if it.d.Size > 0 && it.rt.Speed > 1 {
				it.rt.ETA = float64(it.d.Size-it.d.Downloaded) / it.rt.Speed
			}
			it.Unlock()
			t.snapshot(false)
			t.notify(it)
		}
		if now.Sub(lastSave) >= 2*time.Second {
			lastSave = now
			t.snapshot(true)
		}
		<-tick.C
	}
	t.wg.Wait()
	t.snapshot(true)
	it.Lock()
	it.rt.Speed = 0
	it.Unlock()
	if t.fatal != nil {
		return t.fatal
	}
	if t.stopped.Load() {
		return ErrStopped
	}
	st, err := os.Stat(t.part)
	if err != nil {
		return err
	}
	it.Lock()
	if it.d.Size > 0 && st.Size() != it.d.Size {
		it.Unlock()
		return fmt.Errorf("size mismatch after download (%d of %d bytes)", st.Size(), it.d.Size)
	}
	final := filepath.Join(it.d.SaveDir, it.d.Filename)
	if _, err := os.Stat(final); err == nil { // something else took the name meanwhile: never overwrite it
		final = uniqueFinal(it.d.SaveDir, it.d.Filename)
		it.d.Filename = filepath.Base(final)
	}
	it.Unlock()
	if err := os.Rename(t.part, final); err != nil {
		return err
	}
	it.Lock()
	if it.d.Size < 0 {
		it.d.Size = it.d.Downloaded
	}
	it.d.Segments = nil
	it.d.Status = StComplete
	it.d.Finished = nowSec()
	it.Unlock()
	t.notify(it)
	return nil
}

// split must be called with t.mu held.
func (t *HttpTask) split(minSplit int64) bool {
	var best *seg
	for _, s := range t.segs {
		if s.active && s.end >= 0 && (best == nil || s.remaining() > best.remaining()) {
			best = s
		}
	}
	if best == nil || best.remaining() < 2*minSplit+2*chunk {
		return false
	}
	mid := best.pos + chunk + (best.remaining()-chunk)/2
	n := &seg{start: mid, pos: mid, end: best.end}
	best.end = mid - 1
	t.segs = append(t.segs, n)
	t.spawn(n)
	return true
}

// spawn must be called with t.mu held.
func (t *HttpTask) spawn(s *seg) {
	s.active = true
	t.wg.Add(1)
	go t.worker(s)
}

func (t *HttpTask) snapshot(persist bool) {
	t.mu.Lock()
	conns := make([]Conn, 0, len(t.segs))
	var segs [][2]int64
	for _, s := range t.segs {
		conns = append(conns, Conn{Start: s.start, Pos: s.pos, End: s.end, Active: s.active})
		if s.end >= 0 && s.pos <= s.end {
			segs = append(segs, [2]int64{s.pos, s.end})
		}
	}
	t.mu.Unlock()
	t.it.Lock()
	t.it.rt.Conns = conns
	if persist && t.ranged {
		t.it.d.Segments = segs
	}
	t.it.Unlock()
}

func (t *HttpTask) worker(s *seg) {
	defer t.wg.Done()
	defer func() {
		t.mu.Lock()
		s.active = false
		t.mu.Unlock()
	}()
	it := t.it
	headers := it.Data().Headers
	f, err := os.OpenFile(t.part, os.O_WRONLY, 0o644)
	if err != nil {
		t.mu.Lock()
		t.fatal = err
		t.mu.Unlock()
		return
	}
	defer f.Close()
	bp := bufPool.Get().(*[]byte)
	defer bufPool.Put(bp)
	buf := *bp
	attempt := 0
	for !t.stopped.Load() {
		t.mu.Lock()
		if s.end >= 0 && s.pos > s.end {
			t.mu.Unlock()
			return
		}
		start, end := s.pos, s.end
		t.mu.Unlock()

		err := func() error {
			ctx, cancel := context.WithCancel(t.ctx)
			defer cancel()
			resp := t.takeFirst(start)
			if resp == nil {
				rs, re := int64(-1), int64(-1)
				if t.ranged {
					rs, re = start, end
				}
				var err error
				resp, err = t.net.Open(ctx, t.url, headers, rs, re)
				if err != nil {
					return err
				}
			} else {
				context.AfterFunc(ctx, func() { resp.Body.Close() }) // stall watchdog / stop
			}
			defer resp.Body.Close()
			if t.ranged && resp.StatusCode != 206 {
				return errors.New("server stopped honouring ranges")
			}
			if !t.ranged && start > 0 {
				return errors.New("connection dropped and the server cannot resume")
			}
			sr := watchStall(resp.Body, cancel, t.net.timeout)
			defer sr.Stop()
			for {
				n, rerr := io.ReadAtLeast(sr, buf, minFill)
				if rerr == io.ErrUnexpectedEOF {
					rerr = io.EOF // short last piece
				}
				if n > 0 {
					if t.throttle(n) != nil {
						return ErrStopped
					}
					// how much of it is ours (a split may have shortened this segment)
					t.mu.Lock()
					pos := s.pos
					data := buf[:n]
					if s.end >= 0 {
						if left := s.end - s.pos + 1; left < int64(len(data)) {
							data = data[:max(left, 0)]
						}
					}
					t.mu.Unlock()
					if len(data) > 0 {
						// the disk write happens without the lock, so other connections keep going
						if _, werr := f.WriteAt(data, pos); werr != nil {
							return &fatalErr{werr}
						}
						it.Lock()
						it.d.Downloaded += int64(len(data))
						it.Unlock()
					}
					t.mu.Lock()
					s.pos = pos + int64(len(data))
					done := s.end >= 0 && s.pos > s.end
					t.mu.Unlock()
					attempt = 0
					if done {
						return nil
					}
				}
				if rerr == io.EOF {
					t.mu.Lock()
					defer t.mu.Unlock()
					if s.end < 0 {
						s.end = s.pos - 1 // unknown size: EOF means done
						return nil
					}
					if s.pos > s.end {
						return nil
					}
					return io.ErrUnexpectedEOF
				}
				if rerr != nil {
					if t.stopped.Load() {
						return ErrStopped
					}
					return rerr
				}
			}
		}()
		if err == nil {
			t.mu.Lock()
			done := s.end >= 0 && s.pos > s.end
			t.mu.Unlock()
			if done {
				return
			}
			continue
		}
		if errors.Is(err, ErrStopped) || t.stopped.Load() {
			return
		}
		var fe *fatalErr
		attempt++
		if errors.As(err, &fe) || attempt > t.cfg.Retries || !isRetryable(err) || (!t.ranged && s.pos > 0) {
			var he *HTTPError
			if errors.As(err, &he) && (he.Code == 403 || he.Code == 404 || he.Code == 410) {
				err = fmt.Errorf("HTTP %d: the link expired or is not allowed. Capture it again from the browser", he.Code)
			}
			t.mu.Lock()
			if t.fatal == nil {
				t.fatal = err
			}
			t.mu.Unlock()
			return
		}
		it.setInfo(fmt.Sprintf("Connection retry %d: %v", attempt, err))
		if sleepCtx(t.ctx, time.Duration(min(attempt*2, 20))*time.Second) != nil {
			return
		}
	}
}

type fatalErr struct{ err error }

func (f *fatalErr) Error() string { return f.err.Error() }

// uniqueFinal returns a free "name (n).ext" path (ignoring our own .admpart file).
func uniqueFinal(dir, name string) string {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; ; i++ {
		p := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Stat(p); os.IsNotExist(err) {
			return p
		}
	}
}

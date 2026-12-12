package main

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const defaultUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"

var replayHeaders = map[string]string{
	"user-agent": "User-Agent", "referer": "Referer", "cookie": "Cookie", "origin": "Origin",
	"authorization": "Authorization", "accept-language": "Accept-Language", "x-requested-with": "X-Requested-With",
}

type HTTPError struct {
	Code int
	URL  string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("HTTP %d", e.Code) }

func isRetryable(err error) bool {
	if err == nil || errors.Is(err, ErrStopped) || errors.Is(err, context.Canceled) {
		return false
	}
	var he *HTTPError
	if errors.As(err, &he) {
		switch he.Code {
		case 408, 425, 429, 500, 502, 503, 504:
			return true
		}
		return false
	}
	return true
}

// ---------------------------------------------------------------------------
// rate limiter (token bucket, shared between goroutines)
// ---------------------------------------------------------------------------
type RateLimiter struct {
	mu    sync.Mutex
	rate  float64
	allow float64
	last  time.Time
}

func NewRateLimiter(bytesPerSec int) *RateLimiter {
	return &RateLimiter{rate: float64(bytesPerSec), allow: float64(bytesPerSec), last: time.Now()}
}

func (r *RateLimiter) SetRate(bytesPerSec int) {
	r.mu.Lock()
	r.rate = float64(bytesPerSec)
	r.allow = r.rate
	r.mu.Unlock()
}

func (r *RateLimiter) Wait(ctx context.Context, n int) error {
	for {
		r.mu.Lock()
		if r.rate <= 0 {
			r.mu.Unlock()
			return nil
		}
		now := time.Now()
		r.allow += now.Sub(r.last).Seconds() * r.rate
		if r.allow > r.rate {
			r.allow = r.rate
		}
		r.last = now
		if r.allow >= float64(n) || r.allow >= r.rate {
			r.allow -= float64(n)
			r.mu.Unlock()
			return nil
		}
		wait := time.Duration((float64(n) - r.allow) / r.rate * float64(time.Second))
		r.mu.Unlock()
		if wait > 250*time.Millisecond {
			wait = 250 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// ---------------------------------------------------------------------------
// HTTP client
// ---------------------------------------------------------------------------
type Net struct {
	client  *http.Client
	timeout time.Duration
}

var (
	netMu    sync.Mutex
	netCache = map[string]*Net{}
)

// NewNet returns the HTTP client for these settings. Clients are shared, so the
// connection opened while checking a link (or by an earlier download from the
// same server) is reused instead of paying for a new TCP and TLS handshake.
func NewNet(proxy string, timeoutSec int) *Net {
	key := fmt.Sprintf("%s|%d", proxy, timeoutSec)
	netMu.Lock()
	defer netMu.Unlock()
	if n := netCache[key]; n != nil {
		return n
	}
	n := newNet(proxy, timeoutSec)
	if len(netCache) > 8 { // settings changed many times: drop old clients
		for k, old := range netCache {
			old.client.CloseIdleConnections()
			delete(netCache, k)
		}
	}
	netCache[key] = n
	return n
}

func newNet(proxy string, timeoutSec int) *Net {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 20 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   20 * time.Second,
		ResponseHeaderTimeout: time.Duration(timeoutSec) * time.Second,
		MaxIdleConns:          128,
		MaxIdleConnsPerHost:   32,
		ForceAttemptHTTP2:     false,
		ReadBufferSize:        256 << 10,
		WriteBufferSize:       16 << 10,
		IdleConnTimeout:       60 * time.Second,
		DisableCompression:    true,
		// one TCP connection per segment (HTTP/2 would squeeze them into one)
		TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{},
	}
	if proxy != "" {
		if u, err := url.Parse(proxy); err == nil {
			tr.Proxy = http.ProxyURL(u)
		}
	}
	return &Net{client: &http.Client{Transport: tr}, timeout: time.Duration(timeoutSec) * time.Second}
}

// Open starts a GET. start/end < 0 mean "no range" / "to the end".
func (n *Net) Open(ctx context.Context, rawurl string, headers map[string]string, start, end int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", rawurl, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", defaultUA)
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Accept-Encoding", "identity")
	for k, v := range headers {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	if start >= 0 {
		if end >= 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
		} else {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", start))
		}
	}
	resp, err := n.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		resp.Body.Close()
		return nil, &HTTPError{Code: resp.StatusCode, URL: rawurl}
	}
	return resp, nil
}

// stallReader cancels the request if no byte arrives for `timeout`.
type stallReader struct {
	r      io.Reader
	timer  *time.Timer
	period time.Duration
}

func watchStall(body io.Reader, cancel context.CancelFunc, period time.Duration) *stallReader {
	return &stallReader{r: body, timer: time.AfterFunc(period, cancel), period: period}
}

func (s *stallReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if n > 0 {
		s.timer.Reset(s.period)
	}
	return n, err
}

func (s *stallReader) Stop() { s.timer.Stop() }

// Fetch reads a whole small resource.
func (n *Net) Fetch(ctx context.Context, rawurl string, headers map[string]string, start, end int64, lim ...*RateLimiter) ([]byte, string, http.Header, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	resp, err := n.Open(ctx, rawurl, headers, start, end)
	if err != nil {
		return nil, "", nil, err
	}
	defer resp.Body.Close()
	sr := watchStall(resp.Body, cancel, n.timeout)
	defer sr.Stop()
	var out []byte
	buf := make([]byte, 64*1024)
	for {
		k, rerr := sr.Read(buf)
		if k > 0 {
			for _, l := range lim {
				if l != nil {
					if werr := l.Wait(ctx, k); werr != nil {
						return nil, "", nil, werr
					}
				}
			}
			out = append(out, buf[:k]...)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, "", nil, rerr
		}
	}
	return out, resp.Request.URL.String(), resp.Header, nil
}

func (n *Net) FetchText(ctx context.Context, rawurl string, headers map[string]string) (string, string, http.Header, error) {
	b, final, h, err := n.Fetch(ctx, rawurl, headers, -1, -1)
	return string(b), final, h, err
}

// ---------------------------------------------------------------------------
// headers and filenames
// ---------------------------------------------------------------------------
func buildHeaders(userAgent, referrer, cookies string, extra map[string]string, user, password string) map[string]string {
	h := map[string]string{}
	for k, v := range extra {
		if canon, ok := replayHeaders[strings.ToLower(k)]; ok && v != "" {
			h[canon] = v
		}
	}
	if userAgent != "" {
		h["User-Agent"] = userAgent
	}
	if referrer != "" {
		h["Referer"] = referrer
	}
	if cookies != "" {
		h["Cookie"] = cookies
	}
	if user != "" {
		h["Authorization"] = "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
	}
	return h
}

var badChars = regexp.MustCompile(`[\\/:*?"<>|\x00-\x1f]`)
var reserved = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com\d|lpt\d)$`)

func safeFilename(name, fallback string) string {
	name = badChars.ReplaceAllString(strings.TrimSpace(name), "_")
	name = strings.Trim(name, ". ")
	if name == "" {
		name = fallback
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	if reserved.MatchString(stem) {
		stem = "_" + stem
	}
	if len([]rune(stem)) > 180 {
		stem = string([]rune(stem)[:180])
	}
	if len(ext) > 20 {
		ext = ext[:20]
	}
	if stem+ext == "" {
		return fallback
	}
	return stem + ext
}

func filenameFromURL(rawurl string) string {
	u, err := url.Parse(rawurl)
	if err != nil {
		return "download"
	}
	base := path.Base(strings.TrimRight(u.Path, "/"))
	if base == "." || base == "/" {
		base = ""
	}
	if un, err := url.PathUnescape(base); err == nil {
		base = un
	}
	return safeFilename(base, "download")
}

func filenameFromHeaders(h http.Header, rawurl string) string {
	if cd := h.Get("Content-Disposition"); cd != "" {
		if _, params, err := mime.ParseMediaType(cd); err == nil {
			if fn := params["filename"]; fn != "" {
				fn = strings.ReplaceAll(fn, "\\", "/")
				return safeFilename(path.Base(fn), "download")
			}
		}
	}
	return filenameFromURL(rawurl)
}

func uniquePath(folder, filename string) string {
	os.MkdirAll(folder, 0o755)
	ext := filepath.Ext(filename)
	stem := strings.TrimSuffix(filename, ext)
	p := filepath.Join(folder, filename)
	for i := 1; ; i++ {
		_, e1 := os.Stat(p)
		_, e2 := os.Stat(p + ".admpart")
		if os.IsNotExist(e1) && os.IsNotExist(e2) {
			return p
		}
		p = filepath.Join(folder, fmt.Sprintf("%s (%d)%s", stem, i, ext))
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ErrStopped
	case <-time.After(d):
		return nil
	}
}

package main

// HLS (.m3u8) and MPEG-DASH (.mpd) downloading.
//
// Supported: HLS master/media playlists, MPEG-TS and fMP4 (EXT-X-MAP) segments,
// byte ranges, AES-128 encrypted segments (key served by the site to its own
// player), alternate audio renditions, live playlists (recorded until Stop).
// DASH SegmentTemplate ($Number$/$Time$, SegmentTimeline), SegmentList and
// single-file SegmentBase, separate audio and video tracks, multi-period.
//
// Not supported on purpose: DRM (SAMPLE-AES, Widevine, PlayReady, FairPlay).

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type DrmError struct{ What string }

func (e *DrmError) Error() string {
	return fmt.Sprintf("This video is DRM-protected (%s). ADM does not download DRM-protected streams: decrypting them is not allowed.", e.What)
}

const (
	widevine  = "edef8ba9-79d6-4ace-a3c8-27dcd51d21ed"
	playready = "9a04f079-9840-4286-ab92-e65be0885f95"
	fairplay  = "94ce86fb-07ff-4f43-adb8-93d2fa968ca2"
)

func resolveURL(base, ref string) string {
	b, err := url.Parse(base)
	if err != nil {
		return ref
	}
	r, err := url.Parse(strings.TrimSpace(ref))
	if err != nil {
		return ref
	}
	return b.ResolveReference(r).String()
}

// ---------------------------------------------------------------------------
// HLS
// ---------------------------------------------------------------------------
var attrRe = regexp.MustCompile(`([A-Z0-9-]+)=("[^"]*"|[^,]*)`)

func hlsAttrs(s string) map[string]string {
	out := map[string]string{}
	for _, m := range attrRe.FindAllStringSubmatch(s, -1) {
		out[m[1]] = strings.Trim(m[2], `"`)
	}
	return out
}

func hlsDrm(a map[string]string) string {
	method := strings.ToUpper(a["METHOD"])
	if method == "" {
		method = "NONE"
	}
	format := strings.ToLower(a["KEYFORMAT"])
	if format == "" {
		format = "identity"
	}
	if strings.HasPrefix(method, "SAMPLE-AES") {
		return "SAMPLE-AES / " + format
	}
	if format != "identity" && method != "NONE" {
		return format
	}
	return ""
}

type HlsKey struct {
	URI string
	IV  string
}

type ByteRange struct{ Len, Off int64 }

type HlsSeg struct {
	URI      string
	Duration float64
	Seq      int64
	Key      *HlsKey
	Map      *HlsMap
	Range    *ByteRange
}

type HlsMap struct {
	URI   string
	Range *ByteRange
}

type HlsVariant struct {
	ID        string
	URI       string
	Bandwidth int64
	Height    int
	Audio     string
}

type Playlist struct {
	Master   bool
	Variants []HlsVariant
	Media    []map[string]string
	Segments []HlsSeg
	EndList  bool
	Target   float64
	Drm      string
}

func atoi64(s string) int64 { v, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64); return v }

func parseByteRange(s string, nextOff int64) ByteRange {
	n, o, has := strings.Cut(s, "@")
	off := nextOff
	if has {
		off = atoi64(o)
	}
	return ByteRange{Len: atoi64(n), Off: off}
}

func parseM3U8(text, base string) (*Playlist, error) {
	var lines []string
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "#EXTM3U") {
		return nil, errors.New("not an HLS playlist")
	}
	pl := &Playlist{Target: 6}
	for _, l := range lines {
		if strings.HasPrefix(l, "#EXT-X-STREAM-INF") {
			pl.Master = true
		}
	}
	if pl.Master {
		for i, l := range lines {
			switch {
			case strings.HasPrefix(l, "#EXT-X-STREAM-INF"):
				a := hlsAttrs(strings.SplitN(l, ":", 2)[1])
				var uri string
				for _, x := range lines[i+1:] {
					if !strings.HasPrefix(x, "#") {
						uri = x
						break
					}
				}
				if uri == "" {
					continue
				}
				h := 0
				if res := a["RESOLUTION"]; strings.Contains(res, "x") {
					h, _ = strconv.Atoi(strings.SplitN(res, "x", 2)[1])
				}
				bw := atoi64(a["AVERAGE-BANDWIDTH"])
				if bw == 0 {
					bw = atoi64(a["BANDWIDTH"])
				}
				pl.Variants = append(pl.Variants, HlsVariant{ID: strconv.Itoa(len(pl.Variants)), URI: resolveURL(base, uri),
					Bandwidth: bw, Height: h, Audio: a["AUDIO"]})
			case strings.HasPrefix(l, "#EXT-X-MEDIA:"):
				a := hlsAttrs(strings.SplitN(l, ":", 2)[1])
				if a["URI"] != "" {
					a["URI"] = resolveURL(base, a["URI"])
				}
				pl.Media = append(pl.Media, a)
			case strings.HasPrefix(l, "#EXT-X-SESSION-KEY:"):
				if d := hlsDrm(hlsAttrs(strings.SplitN(l, ":", 2)[1])); d != "" && pl.Drm == "" {
					pl.Drm = d
				}
			}
		}
		return pl, nil
	}
	var key *HlsKey
	var imap *HlsMap
	var seq, nextOff int64
	var dur float64
	var br *ByteRange
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "#EXT-X-MEDIA-SEQUENCE:"):
			seq = atoi64(l[len("#EXT-X-MEDIA-SEQUENCE:"):])
		case strings.HasPrefix(l, "#EXT-X-TARGETDURATION:"):
			pl.Target, _ = strconv.ParseFloat(strings.TrimSpace(l[len("#EXT-X-TARGETDURATION:"):]), 64)
		case strings.HasPrefix(l, "#EXT-X-KEY:"):
			a := hlsAttrs(l[len("#EXT-X-KEY:"):])
			if d := hlsDrm(a); d != "" && pl.Drm == "" {
				pl.Drm = d
			}
			if strings.ToUpper(a["METHOD"]) == "AES-128" {
				key = &HlsKey{URI: resolveURL(base, a["URI"]), IV: a["IV"]}
			} else {
				key = nil
			}
		case strings.HasPrefix(l, "#EXT-X-MAP:"):
			a := hlsAttrs(l[len("#EXT-X-MAP:"):])
			imap = &HlsMap{URI: resolveURL(base, a["URI"])}
			if a["BYTERANGE"] != "" {
				r := parseByteRange(a["BYTERANGE"], 0)
				imap.Range = &r
			}
		case strings.HasPrefix(l, "#EXTINF:"):
			dur, _ = strconv.ParseFloat(strings.SplitN(l[len("#EXTINF:"):], ",", 2)[0], 64)
		case strings.HasPrefix(l, "#EXT-X-BYTERANGE:"):
			r := parseByteRange(l[len("#EXT-X-BYTERANGE:"):], nextOff)
			br = &r
			nextOff = r.Off + r.Len
		case strings.HasPrefix(l, "#EXT-X-ENDLIST"):
			pl.EndList = true
		case !strings.HasPrefix(l, "#"):
			pl.Segments = append(pl.Segments, HlsSeg{URI: resolveURL(base, l), Duration: dur, Seq: seq, Key: key, Map: imap, Range: br})
			seq++
			dur, br = 0, nil
		}
	}
	return pl, nil
}

// ---------------------------------------------------------------------------
// DASH
// ---------------------------------------------------------------------------
type xnode struct {
	Name string
	Attr map[string]string
	Kids []*xnode
	Text string
}

func parseXML(data string) (*xnode, error) {
	dec := xml.NewDecoder(strings.NewReader(data))
	dec.Strict = false
	var stack []*xnode
	var root *xnode
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			n := &xnode{Name: t.Name.Local, Attr: map[string]string{}}
			for _, a := range t.Attr {
				n.Attr[a.Name.Local] = a.Value
			}
			if len(stack) > 0 {
				p := stack[len(stack)-1]
				p.Kids = append(p.Kids, n)
			} else {
				root = n
			}
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].Text += string(t)
			}
		}
	}
	if root == nil {
		return nil, errors.New("empty XML")
	}
	return root, nil
}

func (n *xnode) child(name string) *xnode {
	if n == nil {
		return nil
	}
	for _, k := range n.Kids {
		if k.Name == name {
			return k
		}
	}
	return nil
}

func (n *xnode) children(name string) []*xnode {
	var out []*xnode
	if n == nil {
		return out
	}
	for _, k := range n.Kids {
		if k.Name == name {
			out = append(out, k)
		}
	}
	return out
}

func firstNode(ns ...*xnode) *xnode {
	for _, n := range ns {
		if n != nil {
			return n
		}
	}
	return nil
}

var isoRe = regexp.MustCompile(`P(?:(\d+)D)?T?(?:(\d+)H)?(?:(\d+)M)?(?:([\d.]+)S)?`)

func isoDur(s string) float64 {
	m := isoRe.FindStringSubmatch(s)
	if s == "" || m == nil {
		return 0
	}
	f := func(x string) float64 { v, _ := strconv.ParseFloat(x, 64); return v }
	return f(m[1])*86400 + f(m[2])*3600 + f(m[3])*60 + f(m[4])
}

func baseOf(n *xnode, base string) string {
	if b := n.child("BaseURL"); b != nil && strings.TrimSpace(b.Text) != "" {
		return resolveURL(base, strings.TrimSpace(b.Text))
	}
	return base
}

var tplRe = regexp.MustCompile(`\$(RepresentationID|Bandwidth|Number|Time)(%0\d+d)?\$`)

func fillTpl(tpl, repID string, bw int64, number, tm int64, hasNum, hasTime bool) string {
	out := tplRe.ReplaceAllStringFunc(tpl, func(m string) string {
		p := tplRe.FindStringSubmatch(m)
		name, format := p[1], p[2]
		var v int64
		switch name {
		case "RepresentationID":
			return repID
		case "Bandwidth":
			v = bw
		case "Number":
			if !hasNum {
				return m
			}
			v = number
		case "Time":
			if !hasTime {
				return m
			}
			v = tm
		}
		if format != "" {
			return fmt.Sprintf("%"+strings.TrimPrefix(format, "%"), v)
		}
		return strconv.FormatInt(v, 10)
	})
	return strings.ReplaceAll(out, "$$", "$")
}

func drmIn(nodes ...*xnode) string {
	for _, n := range nodes {
		for _, cp := range n.children("ContentProtection") {
			sid := strings.ToLower(cp.Attr["schemeIdUri"])
			switch {
			case strings.Contains(sid, widevine):
				return "Widevine"
			case strings.Contains(sid, playready):
				return "PlayReady"
			case strings.Contains(sid, fairplay):
				return "FairPlay"
			case strings.Contains(sid, "mp4protection"):
				return "CENC"
			}
		}
	}
	return ""
}

type SegRef struct {
	URI   string
	Range *ByteRange
	Key   *HlsKey
	Seq   int64
}

type DashRep struct {
	ID        string
	Type      string
	Bandwidth int64
	Height    int
	Init      *SegRef
	Segments  []SegRef
	Drm       string
}

type MPD struct {
	Dynamic  bool
	Duration float64
	Periods  [][]DashRep
}

func parseMPD(text, base string) (*MPD, error) {
	root, err := parseXML(text)
	if err != nil {
		return nil, err
	}
	if root.Name != "MPD" {
		return nil, errors.New("not a DASH manifest")
	}
	m := &MPD{Dynamic: root.Attr["type"] == "dynamic", Duration: isoDur(root.Attr["mediaPresentationDuration"])}
	mbase := baseOf(root, base)
	for _, period := range root.children("Period") {
		pbase := baseOf(period, mbase)
		pdur := isoDur(period.Attr["duration"])
		if pdur == 0 {
			pdur = m.Duration
		}
		var reps []DashRep
		for _, aset := range period.children("AdaptationSet") {
			abase := baseOf(aset, pbase)
			ctype := aset.Attr["contentType"]
			if ctype == "" {
				ctype = strings.SplitN(aset.Attr["mimeType"], "/", 2)[0]
			}
			for _, rep := range aset.children("Representation") {
				rtype := ctype
				if rtype == "" {
					rtype = strings.SplitN(rep.Attr["mimeType"], "/", 2)[0]
				}
				if rtype == "" {
					codecs := rep.Attr["codecs"] + aset.Attr["codecs"]
					rtype = "video"
					for _, p := range []string{"mp4a", "ac-3", "ec-3", "opus"} {
						if strings.HasPrefix(codecs, p) {
							rtype = "audio"
						}
					}
				}
				if rtype != "video" && rtype != "audio" {
					continue
				}
				rbase := baseOf(rep, abase)
				id := rep.Attr["id"]
				bw := atoi64(rep.Attr["bandwidth"])
				h, _ := strconv.Atoi(rep.Attr["height"])
				if h == 0 {
					h, _ = strconv.Atoi(aset.Attr["height"])
				}
				init, segs := dashSegments(period, aset, rep, rbase, id, bw, pdur)
				reps = append(reps, DashRep{ID: id, Type: rtype, Bandwidth: bw, Height: h, Init: init, Segments: segs, Drm: drmIn(aset, rep)})
			}
		}
		m.Periods = append(m.Periods, reps)
	}
	return m, nil
}

func dashSegments(period, aset, rep *xnode, base, id string, bw int64, pdur float64) (*SegRef, []SegRef) {
	if firstNode(rep.child("SegmentTemplate"), aset.child("SegmentTemplate"), period.child("SegmentTemplate")) != nil {
		attrs := map[string]string{}
		var timeline *xnode
		for _, holder := range []*xnode{period, aset, rep} {
			if t := holder.child("SegmentTemplate"); t != nil {
				for k, v := range t.Attr {
					attrs[k] = v
				}
				if tl := t.child("SegmentTimeline"); tl != nil {
					timeline = tl
				}
			}
		}
		ts := atoi64(attrs["timescale"])
		if ts == 0 {
			ts = 1
		}
		start := int64(1)
		if v, ok := attrs["startNumber"]; ok {
			start = atoi64(v)
		}
		media := attrs["media"]
		var init *SegRef
		if attrs["initialization"] != "" {
			init = &SegRef{URI: resolveURL(base, fillTpl(attrs["initialization"], id, bw, 0, 0, false, false))}
		}
		var segs []SegRef
		if timeline != nil {
			var t int64
			n := start
			for _, s := range timeline.children("S") {
				if v, ok := s.Attr["t"]; ok {
					t = atoi64(v)
				}
				d := atoi64(s.Attr["d"])
				r := atoi64(s.Attr["r"])
				if r < 0 && d > 0 {
					r = int64(math.Ceil((pdur*float64(ts)-float64(t))/float64(d))) - 1
					if r < 0 {
						r = 0
					}
				}
				for i := int64(0); i <= r; i++ {
					segs = append(segs, SegRef{URI: resolveURL(base, fillTpl(media, id, bw, n, t, true, true))})
					t += d
					n++
				}
			}
		} else {
			d := atoi64(attrs["duration"])
			if d > 0 && pdur > 0 {
				count := int64(math.Ceil(pdur * float64(ts) / float64(d)))
				for i := int64(0); i < count; i++ {
					segs = append(segs, SegRef{URI: resolveURL(base, fillTpl(media, id, bw, start+i, i*d, true, true))})
				}
			}
		}
		return init, segs
	}
	if sl := firstNode(rep.child("SegmentList"), aset.child("SegmentList")); sl != nil {
		var init *SegRef
		if ini := sl.child("Initialization"); ini != nil {
			init = &SegRef{URI: resolveURL(base, ini.Attr["sourceURL"]), Range: dashRange(ini.Attr["range"])}
		}
		var segs []SegRef
		for _, s := range sl.children("SegmentURL") {
			segs = append(segs, SegRef{URI: resolveURL(base, s.Attr["media"]), Range: dashRange(s.Attr["mediaRange"])})
		}
		return init, segs
	}
	return nil, []SegRef{{URI: base}} // SegmentBase / BaseURL only: one file
}

func dashRange(s string) *ByteRange {
	a, b, ok := strings.Cut(s, "-")
	if !ok {
		return nil
	}
	return &ByteRange{Len: atoi64(b) - atoi64(a) + 1, Off: atoi64(a)}
}

// ---------------------------------------------------------------------------
// probe
// ---------------------------------------------------------------------------
type Variant struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Height    int    `json:"height"`
	Bandwidth int64  `json:"bandwidth"`
}

type StreamProbe struct {
	Kind     string    `json:"kind"`
	Drm      string    `json:"drm"`
	Live     bool      `json:"live"`
	Duration float64   `json:"duration"`
	Variants []Variant `json:"variants"`
	// for a master playlist: the variant playlists it points to, so the browser
	// extension can hide those when the player also requested them directly
	Master bool     `json:"master,omitempty"`
	Parts  []string `json:"parts,omitempty"`
}

func qualityLabel(h int, bw int64) string {
	q := "Auto"
	if h > 0 {
		q = fmt.Sprintf("%dp", h)
	}
	if bw > 0 {
		return fmt.Sprintf("%s  (%.1f Mbps)", q, float64(bw)/1e6)
	}
	return q
}

func detectKind(rawurl, contentType, text string) string {
	if isTorrentURL(rawurl) || strings.Contains(strings.ToLower(contentType), "bittorrent") {
		return "torrent"
	}
	p := ""
	if u, err := url.Parse(rawurl); err == nil {
		p = strings.ToLower(u.Path)
	}
	ct := strings.ToLower(contentType)
	if strings.HasSuffix(p, ".m3u8") || strings.Contains(ct, "mpegurl") || strings.HasPrefix(strings.TrimSpace(text), "#EXTM3U") {
		return "hls"
	}
	head := text
	if len(head) > 2000 {
		head = head[:2000]
	}
	if strings.HasSuffix(p, ".mpd") || strings.Contains(ct, "dash+xml") || strings.Contains(head, "<MPD") {
		return "dash"
	}
	return "http"
}

func probeStream(ctx context.Context, n *Net, rawurl string, headers map[string]string, kind string) (*StreamProbe, error) {
	text, final, h, err := n.FetchText(ctx, rawurl, headers)
	if err != nil {
		return nil, err
	}
	if kind != "hls" && kind != "dash" {
		kind = detectKind(final, h.Get("Content-Type"), text)
	}
	out := &StreamProbe{Kind: kind, Variants: []Variant{}}
	switch kind {
	case "hls":
		pl, err := parseM3U8(text, final)
		if err != nil {
			return nil, err
		}
		if pl.Drm != "" {
			out.Drm = pl.Drm
			return out, nil
		}
		if pl.Master {
			vs := append([]HlsVariant(nil), pl.Variants...)
			sort.SliceStable(vs, func(i, j int) bool {
				if vs[i].Height != vs[j].Height {
					return vs[i].Height > vs[j].Height
				}
				return vs[i].Bandwidth > vs[j].Bandwidth
			})
			out.Master = true
			for _, v := range vs {
				out.Variants = append(out.Variants, Variant{ID: v.ID, Label: qualityLabel(v.Height, v.Bandwidth), Height: v.Height, Bandwidth: v.Bandwidth})
				out.Parts = append(out.Parts, v.URI)
			}
			for _, m := range pl.Media {
				if u := m["URI"]; u != "" {
					out.Parts = append(out.Parts, u)
				}
			}
			return out, nil
		}
		for _, s := range pl.Segments {
			out.Duration += s.Duration
		}
		out.Live = !pl.EndList
		out.Variants = append(out.Variants, Variant{ID: "", Label: "Default"})
		return out, nil
	case "dash":
		m, err := parseMPD(text, final)
		if err != nil {
			return nil, err
		}
		out.Live, out.Duration = m.Dynamic, m.Duration
		if len(m.Periods) == 0 {
			return nil, errors.New("manifest has no periods")
		}
		var vids, auds []DashRep
		for _, r := range m.Periods[0] {
			if r.Drm != "" {
				out.Drm = r.Drm
				return out, nil
			}
			if r.Type == "video" {
				vids = append(vids, r)
			} else {
				auds = append(auds, r)
			}
		}
		if len(vids) == 0 {
			vids = auds
		}
		sort.SliceStable(vids, func(i, j int) bool {
			if vids[i].Height != vids[j].Height {
				return vids[i].Height > vids[j].Height
			}
			return vids[i].Bandwidth > vids[j].Bandwidth
		})
		for _, r := range vids {
			out.Variants = append(out.Variants, Variant{ID: r.ID, Label: qualityLabel(r.Height, r.Bandwidth), Height: r.Height, Bandwidth: r.Bandwidth})
		}
		return out, nil
	}
	return nil, errors.New("not a stream manifest")
}

type pickable struct {
	ID        string
	Height    int
	Bandwidth int64
	idx       int
}

func pickVariant(vs []pickable, id, preferred string) int {
	if len(vs) == 0 {
		return -1
	}
	if id != "" {
		for _, v := range vs {
			if v.ID == id {
				return v.idx
			}
		}
	}
	sorted := append([]pickable(nil), vs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Height != sorted[j].Height {
			return sorted[i].Height < sorted[j].Height
		}
		return sorted[i].Bandwidth < sorted[j].Bandwidth
	})
	if preferred == "worst" {
		return sorted[0].idx
	}
	if target, err := strconv.Atoi(preferred); err == nil {
		best := -1
		for _, v := range sorted {
			if v.Height <= target {
				best = v.idx
			}
		}
		if best >= 0 {
			return best
		}
	}
	return sorted[len(sorted)-1].idx
}

// findFFmpeg is called on every UI refresh, so the (slow, PATH-walking) lookup is cached for a while.
var ffCache struct {
	sync.Mutex
	key, path string
	at        time.Time
}

func findFFmpeg(cfgPath string) string {
	ffCache.Lock()
	defer ffCache.Unlock()
	if ffCache.key == cfgPath && !ffCache.at.IsZero() && time.Since(ffCache.at) < 20*time.Second {
		return ffCache.path
	}
	ffCache.key, ffCache.path, ffCache.at = cfgPath, lookFFmpeg(cfgPath), time.Now()
	return ffCache.path
}

func lookFFmpeg(cfgPath string) string {
	if cfgPath != "" {
		if st, err := os.Stat(cfgPath); err == nil && !st.IsDir() {
			return cfgPath
		}
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		for _, n := range []string{"ffmpeg.exe", "ffmpeg"} {
			for _, d := range []string{dir, filepath.Join(dir, "bin"), filepath.Join(dir, "ffmpeg", "bin")} {
				p := filepath.Join(d, n)
				if st, err := os.Stat(p); err == nil && !st.IsDir() {
					return p
				}
			}
		}
	}
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return p
	}
	return ""
}

// ---------------------------------------------------------------------------
// the task
// ---------------------------------------------------------------------------
type track struct {
	typ   string // video | audio
	ext   string
	init  *SegRef
	segs  []SegRef
	paths []string
}

type StreamTask struct {
	taskBase
	keyMu sync.Mutex
	keys  map[string][]byte
}

func NewStreamTask(it *Item, cfg Settings, n *Net, global *RateLimiter, notify func(*Item)) *StreamTask {
	return &StreamTask{taskBase: newTaskBase(it, cfg, n, global, notify), keys: map[string][]byte{}}
}

func (t *StreamTask) Run() error {
	it := t.it
	it.Lock()
	it.d.Status = StConnecting
	it.rt.Info = ""
	d := it.copyData()
	it.Unlock()
	t.notify(it)

	tracks, liveURL, err := t.resolve(d)
	if err != nil {
		return err
	}
	tmp := filepath.Join(d.SaveDir, ".adm_"+d.ID)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	if liveURL != "" {
		tr, err := t.recordLive(liveURL, tmp, d.Headers)
		if err != nil {
			return err
		}
		tracks = []*track{tr}
	} else if err := t.downloadTracks(tracks, tmp, d.Headers); err != nil {
		return err
	}

	it.Lock()
	it.d.Status = StMerging
	it.rt.Info = "Joining segments"
	it.Unlock()
	t.notify(it)
	var files []string
	for i, tr := range tracks {
		out := filepath.Join(tmp, fmt.Sprintf("track%d%s", i, tr.ext))
		if err := concatFiles(out, tr.paths); err != nil {
			return err
		}
		files = append(files, out)
	}
	stem := strings.TrimSuffix(d.Filename, filepath.Ext(d.Filename))
	final, info, err := t.mux(files, tracks, d.SaveDir, stem)
	if err != nil {
		return err
	}
	st, _ := os.Stat(final)
	os.RemoveAll(tmp)
	it.Lock()
	it.d.Filename = filepath.Base(final)
	if st != nil {
		it.d.Size = st.Size()
		it.d.Downloaded = st.Size()
	}
	it.d.Status = StComplete
	it.d.Finished = nowSec()
	it.rt.Speed = 0
	it.rt.Info = info
	it.Unlock()
	t.notify(it)
	return nil
}

func concatFiles(out string, parts []string) error {
	w, err := os.Create(out)
	if err != nil {
		return err
	}
	defer w.Close()
	for _, p := range parts {
		r, err := os.Open(p)
		if err != nil {
			return err
		}
		_, err = io.Copy(w, r)
		r.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func (t *StreamTask) fetchText(u string, h map[string]string) (string, string, string, error) {
	type res struct{ text, final, ct string }
	r, err := retry(&t.taskBase, func() (res, error) {
		text, final, hd, err := t.net.FetchText(t.ctx, u, h)
		if err != nil {
			return res{}, err
		}
		return res{text, final, hd.Get("Content-Type")}, nil
	})
	return r.text, r.final, r.ct, err
}

func (t *StreamTask) resolve(d ItemData) ([]*track, string, error) {
	text, final, ct, err := t.fetchText(d.URL, d.Headers)
	if err != nil {
		return nil, "", err
	}
	kind := d.Kind
	if kind != "hls" && kind != "dash" {
		kind = detectKind(final, ct, text)
	}
	pref := t.cfg.PreferredQuality
	if kind == "hls" {
		pl, err := parseM3U8(text, final)
		if err != nil {
			return nil, "", err
		}
		if pl.Drm != "" {
			return nil, "", &DrmError{pl.Drm}
		}
		audioURI := ""
		if pl.Master {
			if len(pl.Variants) == 0 {
				return nil, "", errors.New("playlist has no playable variants")
			}
			var ps []pickable
			for i, v := range pl.Variants {
				ps = append(ps, pickable{ID: v.ID, Height: v.Height, Bandwidth: v.Bandwidth, idx: i})
			}
			v := pl.Variants[pickVariant(ps, d.Variant, pref)]
			t.it.Lock()
			t.it.d.Variant = v.ID
			t.it.Unlock()
			if v.Audio != "" {
				var group []map[string]string
				for _, m := range pl.Media {
					if m["TYPE"] == "AUDIO" && m["GROUP-ID"] == v.Audio && m["URI"] != "" {
						group = append(group, m)
					}
				}
				if len(group) > 0 {
					pick := group[0]
					for _, m := range group {
						if m["DEFAULT"] == "YES" {
							pick = m
							break
						}
					}
					audioURI = pick["URI"]
				}
			}
			text, final, _, err = t.fetchText(v.URI, d.Headers)
			if err != nil {
				return nil, "", err
			}
			if pl, err = parseM3U8(text, final); err != nil {
				return nil, "", err
			}
			if pl.Drm != "" {
				return nil, "", &DrmError{pl.Drm}
			}
		}
		if !pl.EndList {
			return nil, final, nil
		}
		tracks := []*track{hlsTrack(pl, "video")}
		if audioURI != "" {
			at, af, _, err := t.fetchText(audioURI, d.Headers)
			if err != nil {
				return nil, "", err
			}
			apl, err := parseM3U8(at, af)
			if err != nil {
				return nil, "", err
			}
			if apl.Drm != "" {
				return nil, "", &DrmError{apl.Drm}
			}
			tracks = append(tracks, hlsTrack(apl, "audio"))
		}
		return tracks, "", nil
	}
	if kind != "dash" {
		return nil, "", errors.New("this link is not a video stream")
	}
	m, err := parseMPD(text, final)
	if err != nil {
		return nil, "", err
	}
	if m.Dynamic {
		return nil, "", errors.New("live DASH streams are not supported yet (live HLS is)")
	}
	video := &track{typ: "video", ext: ".mp4"}
	audio := &track{typ: "audio", ext: ".m4a"}
	chosenH := -1
	for pi, reps := range m.Periods {
		var vids, auds []DashRep
		for _, r := range reps {
			if r.Drm != "" {
				return nil, "", &DrmError{r.Drm}
			}
			if r.Type == "video" {
				vids = append(vids, r)
			} else {
				auds = append(auds, r)
			}
		}
		if len(vids) > 0 {
			var ps []pickable
			for i, r := range vids {
				ps = append(ps, pickable{ID: r.ID, Height: r.Height, Bandwidth: r.Bandwidth, idx: i})
			}
			var idx int
			if pi == 0 {
				idx = pickVariant(ps, d.Variant, pref)
				chosenH = vids[idx].Height
				t.it.Lock()
				t.it.d.Variant = vids[idx].ID
				t.it.Unlock()
			} else {
				p := "best"
				if chosenH > 0 {
					p = strconv.Itoa(chosenH)
				}
				idx = pickVariant(ps, "", p)
			}
			addDash(video, vids[idx])
		}
		if len(auds) > 0 {
			best := auds[0]
			for _, a := range auds {
				if a.Bandwidth > best.Bandwidth {
					best = a
				}
			}
			addDash(audio, best)
		}
	}
	var out []*track
	for _, tr := range []*track{video, audio} {
		if len(tr.segs) > 0 {
			out = append(out, tr)
		}
	}
	if len(out) == 0 {
		return nil, "", errors.New("no audio or video found in the manifest")
	}
	return out, "", nil
}

func addDash(tr *track, r DashRep) {
	if tr.init == nil && r.Init != nil {
		tr.init = r.Init
	}
	tr.segs = append(tr.segs, r.Segments...)
}

func hlsTrack(pl *Playlist, typ string) *track {
	tr := &track{typ: typ, ext: ".ts"}
	if len(pl.Segments) > 0 && pl.Segments[0].Map != nil {
		tr.init = &SegRef{URI: pl.Segments[0].Map.URI, Range: pl.Segments[0].Map.Range}
		tr.ext = ".mp4"
		if typ == "audio" {
			tr.ext = ".m4a"
		}
	} else if typ == "audio" {
		tr.ext = ".aac.ts"
	}
	for _, s := range pl.Segments {
		tr.segs = append(tr.segs, SegRef{URI: s.URI, Range: s.Range, Key: s.Key, Seq: s.Seq})
	}
	return tr
}

type segJob struct {
	ref  SegRef
	path string
}

func (t *StreamTask) downloadTracks(tracks []*track, tmp string, headers map[string]string) error {
	it := t.it
	var jobs []segJob
	for ti, tr := range tracks {
		dir := filepath.Join(tmp, fmt.Sprintf("t%d", ti))
		os.MkdirAll(dir, 0o755)
		tr.paths = nil
		if tr.init != nil {
			p := filepath.Join(dir, "init.seg")
			jobs = append(jobs, segJob{SegRef{URI: tr.init.URI, Range: tr.init.Range}, p})
			tr.paths = append(tr.paths, p)
		}
		for si, s := range tr.segs {
			p := filepath.Join(dir, fmt.Sprintf("%06d.seg", si))
			jobs = append(jobs, segJob{s, p})
			tr.paths = append(tr.paths, p)
		}
	}
	total := len(jobs)
	var done int
	var doneBytes int64
	var todo []segJob
	for _, j := range jobs {
		if st, err := os.Stat(j.path); err == nil {
			done++
			doneBytes += st.Size()
		} else {
			todo = append(todo, j)
		}
	}
	it.Lock()
	it.d.Downloaded = doneBytes
	it.d.Status = StDownloading
	it.d.Resumable = true
	it.Unlock()
	t.notify(it)

	workers := t.cfg.StreamConnections
	jobCh := make(chan segJob)
	errCh := make(chan error, workers)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobCh {
				if err := t.fetchSegment(j.ref, j.path, headers); err != nil {
					if !errors.Is(err, ErrStopped) {
						errCh <- err
					}
					t.Stop(false)
					return
				}
				mu.Lock()
				done++
				mu.Unlock()
			}
		}()
	}
	stopTick := make(chan struct{})
	go func() {
		lastT := time.Now()
		it.Lock()
		lastB := it.d.Downloaded
		it.Unlock()
		tk := time.NewTicker(500 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-stopTick:
				return
			case now := <-tk.C:
				mu.Lock()
				dn := done
				mu.Unlock()
				it.Lock()
				inst := float64(it.d.Downloaded-lastB) / now.Sub(lastT).Seconds()
				if it.rt.Speed == 0 {
					it.rt.Speed = inst
				} else {
					it.rt.Speed = it.rt.Speed*0.6 + inst*0.4
				}
				lastT, lastB = now, it.d.Downloaded
				if dn > 0 {
					avg := float64(it.d.Downloaded) / float64(dn)
					it.d.Size = int64(avg * float64(total))
					it.rt.ETA = -1
					if it.rt.Speed > 1 {
						it.rt.ETA = float64(total-dn) * avg / it.rt.Speed
					}
				}
				it.rt.Info = fmt.Sprintf("%d / %d segments", dn, total)
				it.rt.Conns = []Conn{{Start: 0, Pos: int64(dn), End: int64(total), Active: true}}
				it.Unlock()
				t.notify(it)
			}
		}
	}()
feed:
	for _, j := range todo {
		select {
		case jobCh <- j:
		case <-t.ctx.Done():
			break feed
		}
	}
	close(jobCh)
	wg.Wait()
	close(stopTick)
	select {
	case err := <-errCh:
		return err
	default:
	}
	if t.stopped.Load() {
		return ErrStopped
	}
	return nil
}

func (t *StreamTask) fetchSegment(ref SegRef, path string, headers map[string]string) error {
	if t.stopped.Load() {
		return ErrStopped
	}
	start, end := int64(-1), int64(-1)
	if ref.Range != nil {
		start, end = ref.Range.Off, ref.Range.Off+ref.Range.Len-1
	}
	data, err := retry(&t.taskBase, func() ([]byte, error) {
		b, _, _, err := t.net.Fetch(t.ctx, ref.URI, headers, start, end, t.global, t.lim)
		return b, err
	})
	if err != nil {
		return err
	}
	if ref.Key != nil {
		key, err := t.key(ref.Key.URI, headers)
		if err != nil {
			return err
		}
		iv := make([]byte, 16)
		rawIV := strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(ref.Key.IV), "0x"), "0X")
		if rawIV != "" {
			b, err := hex.DecodeString(fmt.Sprintf("%032s", rawIV))
			if err != nil || len(b) != 16 {
				return fmt.Errorf("bad IV %q", ref.Key.IV)
			}
			iv = b
		} else {
			for i := 0; i < 8; i++ {
				iv[15-i] = byte(ref.Seq >> (8 * i))
			}
		}
		if data, err = decryptCBC(key, iv, data); err != nil {
			return err
		}
	}
	tmp := path + ".part"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	t.it.Lock()
	t.it.d.Downloaded += int64(len(data))
	t.it.Unlock()
	return nil
}

func decryptCBC(key, iv, data []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	data = data[:len(data)-len(data)%16]
	out := make([]byte, len(data))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, data)
	if n := len(out); n > 0 {
		p := int(out[n-1])
		if p >= 1 && p <= 16 && p <= n && bytes.Equal(out[n-p:], bytes.Repeat([]byte{byte(p)}, p)) {
			out = out[:n-p]
		}
	}
	return out, nil
}

func (t *StreamTask) key(uri string, headers map[string]string) ([]byte, error) {
	t.keyMu.Lock()
	if k, ok := t.keys[uri]; ok {
		t.keyMu.Unlock()
		return k, nil
	}
	t.keyMu.Unlock()
	var key []byte
	if strings.HasPrefix(uri, "data:") {
		_, b64, _ := strings.Cut(uri, ",")
		k, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return nil, err
		}
		key = k
	} else {
		k, err := retry(&t.taskBase, func() ([]byte, error) {
			b, _, _, err := t.net.Fetch(t.ctx, uri, headers, -1, -1)
			return b, err
		})
		if err != nil {
			return nil, err
		}
		key = k
	}
	if len(key) != 16 {
		return nil, fmt.Errorf("unexpected AES key length %d (key server refused?)", len(key))
	}
	t.keyMu.Lock()
	t.keys[uri] = key
	t.keyMu.Unlock()
	return key, nil
}

func (t *StreamTask) recordLive(playlist, tmp string, headers map[string]string) (*track, error) {
	it := t.it
	dir := filepath.Join(tmp, "t0")
	os.MkdirAll(dir, 0o755)
	seen := map[int64]bool{}
	tr := &track{typ: "video", ext: ".ts"}
	initDone := false
	it.Lock()
	it.d.Status = StDownloading
	it.rt.Info = "Recording live stream - press Stop to finish and save"
	it.Unlock()
	t.notify(it)
	started := time.Now()
	for !t.stopped.Load() {
		text, final, _, err := t.fetchText(playlist, headers)
		if err != nil {
			if errors.Is(err, ErrStopped) {
				break
			}
			return nil, err
		}
		pl, err := parseM3U8(text, final)
		if err != nil {
			return nil, err
		}
		if pl.Drm != "" {
			return nil, &DrmError{pl.Drm}
		}
		for _, s := range pl.Segments {
			if seen[s.Seq] || t.stopped.Load() {
				continue
			}
			if !initDone && s.Map != nil {
				p := filepath.Join(dir, "init.seg")
				if err := t.fetchSegment(SegRef{URI: s.Map.URI, Range: s.Map.Range}, p, headers); err != nil {
					break
				}
				tr.paths = append(tr.paths, p)
				tr.ext = ".mp4"
			}
			initDone = true
			p := filepath.Join(dir, fmt.Sprintf("%012d.seg", s.Seq))
			if err := t.fetchSegment(SegRef{URI: s.URI, Range: s.Range, Key: s.Key, Seq: s.Seq}, p, headers); err != nil {
				if errors.Is(err, ErrStopped) {
					break
				}
				return nil, err
			}
			tr.paths = append(tr.paths, p)
			seen[s.Seq] = true
			it.Lock()
			if el := time.Since(started).Seconds(); el > 0 {
				it.rt.Speed = float64(it.d.Downloaded) / el
			}
			it.d.Size = it.d.Downloaded
			it.Unlock()
			t.notify(it)
		}
		if pl.EndList {
			break
		}
		wait := time.Duration(math.Max(1, pl.Target/2) * float64(time.Second))
		if sleepCtx(t.ctx, wait) != nil {
			break
		}
	}
	if len(tr.paths) == 0 || t.cancelled.Load() {
		return nil, ErrStopped
	}
	return tr, nil // Stop on a live recording means "finish and save"
}

func (t *StreamTask) mux(files []string, tracks []*track, folder, stem string) (string, string, error) {
	stem = safeFilename(stem, "video")
	ff := findFFmpeg(t.cfg.FFmpegPath)
	if ff != "" {
		out := uniquePath(folder, stem+".mp4")
		base := []string{"-hide_banner", "-loglevel", "error", "-y"}
		for _, f := range files {
			base = append(base, "-i", f)
		}
		if len(files) == 2 {
			base = append(base, "-map", "0:v?", "-map", "0:a?", "-map", "1:a?")
		}
		base = append(base, "-c", "copy")
		attempts := [][]string{append(append([]string{}, base...), "-movflags", "+faststart", out)}
		for _, f := range files {
			if strings.HasSuffix(f, ".ts") {
				withBsf := append(append([]string{}, base...), "-bsf:a", "aac_adtstoasc", "-movflags", "+faststart", out)
				attempts = append([][]string{withBsf}, attempts...)
				break
			}
		}
		for _, args := range attempts {
			cmd := exec.Command(ff, args...)
			hideWindow(cmd)
			if err := cmd.Run(); err == nil {
				if st, err := os.Stat(out); err == nil && st.Size() > 0 {
					return out, "", nil
				}
			}
		}
		os.Remove(out)
	}
	// no ffmpeg (or it failed): keep the tracks as they are
	info := ""
	ext := tracks[0].ext
	if ext == ".aac.ts" {
		ext = ".ts"
	}
	main := uniquePath(folder, stem+ext)
	if err := moveFile(files[0], main); err != nil {
		return "", "", err
	}
	for i, f := range files[1:] {
		if err := moveFile(f, uniquePath(folder, stem+".audio"+tracks[i+1].ext)); err != nil {
			return "", "", err
		}
		info = "Video and audio were saved as separate files. Put ffmpeg.exe next to ADM.exe to merge them automatically."
	}
	if ff == "" && info == "" && strings.HasSuffix(main, ".ts") {
		info = "Saved as .ts (plays in VLC). Put ffmpeg.exe next to ADM.exe to get .mp4 files."
	}
	return main, info, nil
}

func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	if err := concatFiles(dst, []string{src}); err != nil {
		return err
	}
	return os.Remove(src)
}

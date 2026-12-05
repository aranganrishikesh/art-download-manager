package bt

import (
	"crypto/sha1"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type InfoHash [20]byte

func (h InfoHash) Hex() string { return hex.EncodeToString(h[:]) }

type File struct {
	Path   []string // components inside the torrent's top folder (empty for single-file torrents)
	Length int64
	Offset int64 // position in the torrent's byte stream
}

type Info struct {
	Name        string
	PieceLength int64
	Pieces      [][20]byte
	Files       []File
	Length      int64 // total
	Private     bool
	Multi       bool
	Raw         []byte // the exact bencoded info dict (its SHA-1 is the info hash)
}

func (i *Info) NumPieces() int { return len(i.Pieces) }

func (i *Info) PieceSize(idx int) int64 {
	if idx == len(i.Pieces)-1 {
		if r := i.Length - int64(idx)*i.PieceLength; r > 0 {
			return r
		}
	}
	return i.PieceLength
}

type MetaInfo struct {
	Info      *Info
	InfoHash  InfoHash
	Trackers  []string
	Comment   string
	CreatedBy string
	Created   int64
}

const maxMetadataSize = 16 << 20

// ParseInfo validates a bencoded info dictionary.
func ParseInfo(raw []byte) (*Info, error) {
	if len(raw) > maxMetadataSize {
		return nil, errors.New("torrent info is too large")
	}
	v, err := Decode(raw)
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("info is not a dictionary")
	}
	info := &Info{Raw: append([]byte(nil), raw...)}
	info.Name = dstr(m, "name.utf-8")
	if info.Name == "" {
		info.Name = dstr(m, "name")
	}
	pl, _ := dint(m, "piece length")
	if pl <= 0 || pl > 128<<20 {
		return nil, fmt.Errorf("bad piece length %d", pl)
	}
	info.PieceLength = pl
	pieces := dstr(m, "pieces")
	if len(pieces) == 0 || len(pieces)%20 != 0 {
		return nil, errors.New("bad pieces field")
	}
	for i := 0; i < len(pieces); i += 20 {
		var h [20]byte
		copy(h[:], pieces[i:i+20])
		info.Pieces = append(info.Pieces, h)
	}
	if p, _ := dint(m, "private"); p == 1 {
		info.Private = true
	}
	if files := dlist(m, "files"); files != nil {
		info.Multi = true
		var off int64
		for _, f := range files {
			fd, ok := f.(map[string]any)
			if !ok {
				return nil, errors.New("bad file entry")
			}
			n, ok := dint(fd, "length")
			if !ok || n < 0 {
				return nil, errors.New("bad file length")
			}
			pl := dlist(fd, "path.utf-8")
			if pl == nil {
				pl = dlist(fd, "path")
			}
			var parts []string
			for _, p := range pl {
				s, _ := p.(string)
				parts = append(parts, s)
			}
			if len(parts) == 0 {
				return nil, errors.New("file without a path")
			}
			info.Files = append(info.Files, File{Path: parts, Length: n, Offset: off})
			off += n
		}
		info.Length = off
	} else {
		n, ok := dint(m, "length")
		if !ok || n < 0 {
			return nil, errors.New("missing length")
		}
		info.Length = n
		info.Files = []File{{Length: n}}
	}
	if info.Length <= 0 {
		return nil, errors.New("torrent is empty")
	}
	want := (info.Length + info.PieceLength - 1) / info.PieceLength
	if int64(len(info.Pieces)) != want {
		return nil, fmt.Errorf("piece count %d does not match size (want %d)", len(info.Pieces), want)
	}
	if info.Name == "" {
		info.Name = "torrent"
	}
	return info, nil
}

// ParseMetaInfo reads a .torrent file.
func ParseMetaInfo(data []byte) (*MetaInfo, error) {
	m, raw, err := decodeTorrent(data)
	if err != nil {
		return nil, err
	}
	info, err := ParseInfo(raw)
	if err != nil {
		return nil, err
	}
	mi := &MetaInfo{Info: info, InfoHash: sha1.Sum(raw), Comment: dstr(m, "comment"), CreatedBy: dstr(m, "created by")}
	mi.Created, _ = dint(m, "creation date")
	seen := map[string]bool{}
	add := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
			mi.Trackers = append(mi.Trackers, s)
		}
	}
	add(dstr(m, "announce"))
	for _, tier := range dlist(m, "announce-list") {
		if l, ok := tier.([]any); ok {
			for _, t := range l {
				s, _ := t.(string)
				add(s)
			}
		}
	}
	return mi, nil
}

// Bytes returns the .torrent file contents.
func (mi *MetaInfo) Bytes() []byte {
	m := map[string]any{"info": Raw(mi.Info.Raw)}
	if len(mi.Trackers) > 0 {
		m["announce"] = mi.Trackers[0]
		var tiers []any
		for _, t := range mi.Trackers {
			tiers = append(tiers, []any{t})
		}
		m["announce-list"] = tiers
	}
	if mi.Comment != "" {
		m["comment"] = mi.Comment
	}
	if mi.CreatedBy != "" {
		m["created by"] = mi.CreatedBy
	}
	if mi.Created > 0 {
		m["creation date"] = mi.Created
	}
	return Encode(m)
}

// ---------------------------------------------------------------------------
// magnet links
// ---------------------------------------------------------------------------
type Magnet struct {
	InfoHash InfoHash
	Name     string
	Trackers []string
	Peers    []string
}

func ParseMagnet(uri string) (*Magnet, error) {
	u, err := url.Parse(strings.TrimSpace(uri))
	if err != nil || u.Scheme != "magnet" {
		return nil, errors.New("not a magnet link")
	}
	q := u.Query()
	mg := &Magnet{Name: q.Get("dn"), Trackers: q["tr"], Peers: q["x.pe"]}
	found := false
	for _, xt := range q["xt"] {
		if !strings.HasPrefix(xt, "urn:btih:") {
			continue
		}
		h := strings.TrimPrefix(xt, "urn:btih:")
		var b []byte
		switch len(h) {
		case 40:
			b, err = hex.DecodeString(h)
		case 32:
			b, err = base32.StdEncoding.DecodeString(strings.ToUpper(h))
		default:
			err = errors.New("bad info hash length")
		}
		if err == nil && len(b) == 20 {
			copy(mg.InfoHash[:], b)
			found = true
			break
		}
	}
	if !found {
		return nil, errors.New("magnet link has no BitTorrent v1 info hash (xt=urn:btih:...)")
	}
	return mg, nil
}

func MagnetURI(ih InfoHash, name string, trackers []string) string {
	v := url.Values{}
	if name != "" {
		v.Set("dn", name)
	}
	for _, t := range trackers {
		v.Add("tr", t)
	}
	s := "magnet:?xt=urn:btih:" + ih.Hex()
	if e := v.Encode(); e != "" {
		s += "&" + e
	}
	return s
}

// ---------------------------------------------------------------------------
// creating torrents
// ---------------------------------------------------------------------------
func choosePieceLength(total int64) int64 {
	pl := int64(16 << 10)
	for pl < 16<<20 && total/pl > 1500 {
		pl *= 2
	}
	return pl
}

// CreateTorrent builds a torrent for a file or a folder. progress (may be nil) gets bytes hashed.
func CreateTorrent(path string, trackers []string, comment string, progress func(done, total int64)) (*MetaInfo, error) {
	path = filepath.Clean(path)
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	type entry struct {
		abs   string
		parts []string
		size  int64
	}
	var files []entry
	if st.IsDir() {
		err = filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !d.Type().IsRegular() {
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(path, p)
			files = append(files, entry{p, strings.Split(filepath.ToSlash(rel), "/"), fi.Size()})
			return nil
		})
		if err != nil {
			return nil, err
		}
		sort.Slice(files, func(i, j int) bool { return strings.Join(files[i].parts, "/") < strings.Join(files[j].parts, "/") })
	} else {
		files = []entry{{path, nil, st.Size()}}
	}
	var total int64
	for _, f := range files {
		total += f.size
	}
	if total == 0 {
		return nil, errors.New("nothing to share: the file or folder is empty")
	}
	pl := choosePieceLength(total)
	var pieces []byte
	h := sha1.New()
	var inPiece, done int64
	buf := make([]byte, 256<<10)
	for _, f := range files {
		r, err := os.Open(f.abs)
		if err != nil {
			return nil, err
		}
		for {
			want := int64(len(buf))
			if left := pl - inPiece; left < want {
				want = left
			}
			n, rerr := io.ReadFull(r, buf[:want])
			if n > 0 {
				h.Write(buf[:n])
				inPiece += int64(n)
				done += int64(n)
				if inPiece == pl {
					pieces = h.Sum(pieces)
					h.Reset()
					inPiece = 0
				}
				if progress != nil {
					progress(done, total)
				}
			}
			if rerr == io.EOF || rerr == io.ErrUnexpectedEOF {
				break
			}
			if rerr != nil {
				r.Close()
				return nil, rerr
			}
		}
		r.Close()
	}
	if inPiece > 0 {
		pieces = h.Sum(pieces)
	}
	if done != total {
		return nil, errors.New("files changed while hashing")
	}
	info := map[string]any{"name": filepath.Base(path), "piece length": pl, "pieces": string(pieces)}
	if st.IsDir() {
		var fl []any
		for _, f := range files {
			parts := make([]any, len(f.parts))
			for i, p := range f.parts {
				parts[i] = p
			}
			fl = append(fl, map[string]any{"length": f.size, "path": parts})
		}
		info["files"] = fl
	} else {
		info["length"] = total
	}
	raw := Encode(info)
	pi, err := ParseInfo(raw)
	if err != nil {
		return nil, err
	}
	return &MetaInfo{Info: pi, InfoHash: sha1.Sum(raw), Trackers: trackers, Comment: comment,
		CreatedBy: "Art Download Manager", Created: time.Now().Unix()}, nil
}

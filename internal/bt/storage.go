package bt

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

var unsafeChars = regexp.MustCompile(`[\\/:*?"<>|\x00-\x1f]`)
var reservedName = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com\d|lpt\d)(\..*)?$`)

// SafeComponent makes one path element safe on every OS. Torrents come from
// strangers, so "..", absolute paths, drive letters and device names must never
// reach the file system.
func SafeComponent(s string) string {
	s = unsafeChars.ReplaceAllString(s, "_")
	s = strings.Trim(s, " .")
	if s == "" {
		return "_"
	}
	if reservedName.MatchString(s) {
		s = "_" + s
	}
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200])
	}
	return s
}

type storFile struct {
	path   string
	length int64
	offset int64
}

type storage struct {
	mu    sync.Mutex
	files []storFile
	open  map[int]*os.File
	root  string // file or top folder inside dir
}

func newStorage(dir string, info *Info) (*storage, error) {
	if dir == "" {
		return nil, errors.New("no download folder")
	}
	dir, _ = filepath.Abs(dir)
	s := &storage{open: map[int]*os.File{}}
	top := filepath.Join(dir, SafeComponent(info.Name))
	s.root = top
	for _, f := range info.Files {
		p := top
		if info.Multi {
			parts := []string{top}
			for _, c := range f.Path {
				parts = append(parts, SafeComponent(c))
			}
			p = filepath.Join(parts...)
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
			return nil, errors.New("torrent contains an unsafe file path")
		}
		s.files = append(s.files, storFile{path: p, length: f.Length, offset: f.Offset})
	}
	return s, nil
}

func (s *storage) Root() string { return s.root }

func (s *storage) Paths() []string {
	out := make([]string, len(s.files))
	for i, f := range s.files {
		out[i] = f.path
	}
	return out
}

func (s *storage) file(i int, write bool) (*os.File, error) {
	if f := s.open[i]; f != nil {
		return f, nil
	}
	if len(s.open) >= 64 {
		for k, f := range s.open {
			f.Close()
			delete(s.open, k)
		}
	}
	p := s.files[i].path
	var f *os.File
	var err error
	if write {
		if err = os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return nil, err
		}
		f, err = os.OpenFile(p, os.O_RDWR|os.O_CREATE, 0o644)
	} else {
		f, err = os.OpenFile(p, os.O_RDWR, 0)
		if err != nil {
			f, err = os.Open(p) // read-only files can still be seeded
		}
	}
	if err != nil {
		return nil, err
	}
	s.open[i] = f
	return f, nil
}

func (s *storage) io(p []byte, off int64, write bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, f := range s.files {
		if len(p) == 0 {
			break
		}
		if off >= f.offset+f.length || f.length == 0 {
			continue
		}
		if off < f.offset {
			return errors.New("storage: bad offset")
		}
		within := off - f.offset
		n := f.length - within
		if n > int64(len(p)) {
			n = int64(len(p))
		}
		fh, err := s.file(i, write)
		if err != nil {
			return err
		}
		if write {
			_, err = fh.WriteAt(p[:n], within)
		} else {
			var k int
			k, err = fh.ReadAt(p[:n], within)
			if err == io.EOF && int64(k) == n {
				err = nil
			}
		}
		if err != nil {
			return err
		}
		p = p[n:]
		off += n
	}
	if len(p) > 0 {
		return errors.New("storage: out of range")
	}
	return nil
}

func (s *storage) ReadAt(p []byte, off int64) error  { return s.io(p, off, false) }
func (s *storage) WriteAt(p []byte, off int64) error { return s.io(p, off, true) }

// createEmpty makes zero-length files, which never receive a write.
func (s *storage) createEmpty() {
	for _, f := range s.files {
		if f.length == 0 {
			os.MkdirAll(filepath.Dir(f.path), 0o755)
			if fh, err := os.OpenFile(f.path, os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
				fh.Close()
			}
		}
	}
}

func (s *storage) Sync() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.open {
		f.Sync()
	}
}

func (s *storage) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, f := range s.open {
		f.Close()
		delete(s.open, k)
	}
}

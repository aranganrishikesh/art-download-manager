// Package bt is the BitTorrent engine of Art Download Manager: a small implementation (BEP 3, 5, 9, 10, 15, 23)
// written with the Go standard library only: .torrent and magnet parsing,
// torrent creation, HTTP and UDP trackers, the DHT, the peer wire protocol
// with metadata exchange, piece verification, and seeding.
package bt

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strconv"
)

// Bencoded values decode to: int64, string (raw bytes), []any, map[string]any.

var errBencode = errors.New("bencode: malformed data")

type decoder struct {
	data      []byte
	pos       int
	depth     int
	infoStart int
	infoEnd   int
}

// Decode parses one bencoded value and rejects trailing garbage.
func Decode(data []byte) (any, error) {
	d := &decoder{data: data, infoStart: -1}
	v, err := d.value()
	if err != nil {
		return nil, err
	}
	if d.pos != len(data) {
		return nil, fmt.Errorf("bencode: %d trailing bytes", len(data)-d.pos)
	}
	return v, nil
}

// DecodePrefix parses one value at the start of data and returns how many bytes it used.
func DecodePrefix(data []byte) (any, int, error) {
	d := &decoder{data: data, infoStart: -1}
	v, err := d.value()
	return v, d.pos, err
}

// decodeTorrent also returns the exact bytes of the top-level "info" dictionary.
func decodeTorrent(data []byte) (map[string]any, []byte, error) {
	d := &decoder{data: data, infoStart: -1}
	v, err := d.value()
	if err != nil {
		return nil, nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, nil, errors.New("torrent file is not a dictionary")
	}
	if d.infoStart < 0 {
		return nil, nil, errors.New("torrent file has no info dictionary")
	}
	return m, data[d.infoStart:d.infoEnd], nil
}

func (d *decoder) value() (any, error) {
	if d.pos >= len(d.data) {
		return nil, errBencode
	}
	d.depth++
	defer func() { d.depth-- }()
	if d.depth > 64 {
		return nil, errors.New("bencode: nested too deeply")
	}
	switch c := d.data[d.pos]; {
	case c == 'i':
		d.pos++
		end := bytes.IndexByte(d.data[d.pos:], 'e')
		if end < 1 {
			return nil, errBencode
		}
		s := string(d.data[d.pos : d.pos+end])
		if (len(s) > 1 && s[0] == '0') || s == "-0" || (len(s) > 2 && s[:2] == "-0") {
			return nil, errBencode
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, errBencode
		}
		d.pos += end + 1
		return n, nil
	case c >= '0' && c <= '9':
		return d.str()
	case c == 'l':
		d.pos++
		list := []any{}
		for {
			if d.pos >= len(d.data) {
				return nil, errBencode
			}
			if d.data[d.pos] == 'e' {
				d.pos++
				return list, nil
			}
			v, err := d.value()
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
	case c == 'd':
		d.pos++
		m := map[string]any{}
		for {
			if d.pos >= len(d.data) {
				return nil, errBencode
			}
			if d.data[d.pos] == 'e' {
				d.pos++
				return m, nil
			}
			k, err := d.str()
			if err != nil {
				return nil, err
			}
			start := d.pos
			v, err := d.value()
			if err != nil {
				return nil, err
			}
			if d.depth == 1 && k == "info" {
				d.infoStart, d.infoEnd = start, d.pos
			}
			m[k] = v
		}
	}
	return nil, errBencode
}

func (d *decoder) str() (string, error) {
	colon := bytes.IndexByte(d.data[d.pos:], ':')
	if colon < 1 || colon > 10 {
		return "", errBencode
	}
	n, err := strconv.Atoi(string(d.data[d.pos : d.pos+colon]))
	if err != nil || n < 0 {
		return "", errBencode
	}
	start := d.pos + colon + 1
	if n > len(d.data)-start {
		return "", errBencode
	}
	d.pos = start + n
	return string(d.data[start:d.pos]), nil
}

// Encode bencodes v. Dictionary keys are sorted, as the spec requires.
func Encode(v any) []byte {
	var b bytes.Buffer
	encode(&b, v)
	return b.Bytes()
}

// Raw is already-bencoded data inserted verbatim (used for the info dictionary).
type Raw []byte

func encode(b *bytes.Buffer, v any) {
	switch x := v.(type) {
	case Raw:
		b.Write(x)
	case int:
		fmt.Fprintf(b, "i%de", x)
	case int64:
		fmt.Fprintf(b, "i%de", x)
	case uint16:
		fmt.Fprintf(b, "i%de", x)
	case bool:
		if x {
			b.WriteString("i1e")
		} else {
			b.WriteString("i0e")
		}
	case string:
		fmt.Fprintf(b, "%d:%s", len(x), x)
	case []byte:
		fmt.Fprintf(b, "%d:", len(x))
		b.Write(x)
	case []string:
		b.WriteByte('l')
		for _, s := range x {
			encode(b, s)
		}
		b.WriteByte('e')
	case []any:
		b.WriteByte('l')
		for _, e := range x {
			encode(b, e)
		}
		b.WriteByte('e')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('d')
		for _, k := range keys {
			encode(b, k)
			encode(b, x[k])
		}
		b.WriteByte('e')
	default:
		panic(fmt.Sprintf("bencode: cannot encode %T", v))
	}
}

// small typed accessors
func dstr(m map[string]any, k string) string { s, _ := m[k].(string); return s }
func dint(m map[string]any, k string) (int64, bool) {
	n, ok := m[k].(int64)
	return n, ok
}
func ddict(m map[string]any, k string) map[string]any { d, _ := m[k].(map[string]any); return d }
func dlist(m map[string]any, k string) []any          { l, _ := m[k].([]any); return l }

package bt

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

const (
	msgChoke         = 0
	msgUnchoke       = 1
	msgInterested    = 2
	msgNotInterested = 3
	msgHave          = 4
	msgBitfield      = 5
	msgRequest       = 6
	msgPiece         = 7
	msgCancel        = 8
	msgPort          = 9
	msgExtended      = 20

	blockSize     = 16 << 10
	maxBlock      = 128 << 10
	maxMessage    = 2 << 20
	extUtMetadata = 1 // the id we tell peers to use for ut_metadata messages to us
)

var protoHeader = []byte("\x13BitTorrent protocol")

type handshake struct {
	reserved [8]byte
	infoHash InfoHash
	peerID   [20]byte
}

func writeHandshake(w io.Writer, ih InfoHash, peerID [20]byte) error {
	var b bytes.Buffer
	b.Write(protoHeader)
	var res [8]byte
	res[5] |= 0x10 // extension protocol (BEP 10)
	res[7] |= 0x01 // DHT (BEP 5)
	b.Write(res[:])
	b.Write(ih[:])
	b.Write(peerID[:])
	_, err := w.Write(b.Bytes())
	return err
}

// readHandshakeStart reads the protocol header, reserved bytes and info hash.
func readHandshakeStart(r io.Reader) (handshake, error) {
	var h handshake
	buf := make([]byte, 48)
	if _, err := io.ReadFull(r, buf); err != nil {
		return h, err
	}
	if !bytes.Equal(buf[:20], protoHeader) {
		return h, errors.New("not a BitTorrent connection")
	}
	copy(h.reserved[:], buf[20:28])
	copy(h.infoHash[:], buf[28:48])
	return h, nil
}

func readPeerID(r io.Reader) ([20]byte, error) {
	var id [20]byte
	_, err := io.ReadFull(r, id[:])
	return id, err
}

type message struct {
	id      byte
	payload []byte
	keep    bool
}

func readMessage(r *bufio.Reader, conn net.Conn) (message, error) {
	conn.SetReadDeadline(time.Now().Add(3 * time.Minute))
	var lb [4]byte
	if _, err := io.ReadFull(r, lb[:]); err != nil {
		return message{}, err
	}
	n := binary.BigEndian.Uint32(lb[:])
	if n == 0 {
		return message{keep: true}, nil
	}
	if n > maxMessage {
		return message{}, fmt.Errorf("message too large (%d bytes)", n)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return message{}, err
	}
	return message{id: buf[0], payload: buf[1:]}, nil
}

func encodeMsg(id byte, payload ...[]byte) []byte {
	n := 1
	for _, p := range payload {
		n += len(p)
	}
	out := make([]byte, 4, 4+n)
	binary.BigEndian.PutUint32(out, uint32(n))
	out = append(out, id)
	for _, p := range payload {
		out = append(out, p...)
	}
	return out
}

func u32(vs ...uint32) []byte {
	b := make([]byte, 4*len(vs))
	for i, v := range vs {
		binary.BigEndian.PutUint32(b[4*i:], v)
	}
	return b
}

// bitfield helpers
type bitfield []byte

func newBitfield(n int) bitfield { return make(bitfield, (n+7)/8) }
func (b bitfield) has(i int) bool {
	if i < 0 || i/8 >= len(b) {
		return false
	}
	return b[i/8]&(0x80>>uint(i%8)) != 0
}
func (b bitfield) set(i int) {
	if i >= 0 && i/8 < len(b) {
		b[i/8] |= 0x80 >> uint(i%8)
	}
}

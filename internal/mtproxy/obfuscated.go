package mtproxy

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"time"
)

// The obfuscated transport opens with 64 bytes: 8 of noise, a key and IV for
// one direction (reversed, they serve the other), a tag naming the packet
// format, and the data centre wanted.
// https://core.telegram.org/mtproto/mtproto-transports#transport-obfuscation
const (
	frameLen = 64
	keyAt    = 8
	ivAt     = 40
	tagAt    = 56
	dcAt     = 60
)

type obfConn struct {
	net.Conn
	in, out cipher.Stream
	buf     []byte
}

func (c *obfConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.in.XORKeyStream(p[:n], p[:n])
	return n, err
}

func (c *obfConn) Write(p []byte) (int, error) {
	c.buf = append(c.buf[:0], p...)
	c.out.XORKeyStream(c.buf, c.buf)
	return c.Conn.Write(c.buf)
}

func (c *obfConn) CloseWrite() error { return closeWrite(c.Conn) }

// streams derives both directions from a frame: the one its sender encrypts
// with, and the one it decrypts with. secret is nil towards Telegram itself.
func streams(frame *[frameLen]byte, secret []byte) (send, recv cipher.Stream) {
	one := func(b []byte) cipher.Stream {
		key := b[:32]
		if secret != nil {
			sum := sha256.Sum256(append(slices.Clone(key), secret...))
			key = sum[:]
		}
		block, _ := aes.NewCipher(key)
		return cipher.NewCTR(block, b[32:])
	}
	kiv := slices.Clone(frame[keyAt:tagAt])
	send = one(kiv)
	slices.Reverse(kiv)
	return send, one(kiv)
}

// Accept finishes a proxy connection whose hello was signed with key: it
// answers the hello and reads what the app wants. The returned conn is the
// app's packets in the clear of the proxy layers; tag is their format, and dc
// the data centre, negative for its media servers.
func Accept(c net.Conn, h *Hello, key []byte, timeout time.Duration) (conn net.Conn, tag uint32, dc int, err error) {
	ans, err := h.Answer(key)
	if err != nil {
		return nil, 0, 0, err
	}
	_ = c.SetDeadline(time.Now().Add(timeout))
	defer c.SetDeadline(time.Time{})
	if _, err := c.Write(ans); err != nil {
		return nil, 0, 0, err
	}
	return acceptObfuscated(&tlsConn{Conn: c}, key)
}

func acceptObfuscated(c net.Conn, key []byte) (net.Conn, uint32, int, error) {
	var f [frameLen]byte
	if _, err := io.ReadFull(c, f[:]); err != nil {
		return nil, 0, 0, err
	}
	in, out := streams(&f, key)
	in.XORKeyStream(f[:], f[:])
	tag := binary.LittleEndian.Uint32(f[tagAt:])
	switch tag {
	case 0xdddddddd, 0xeeeeeeee, 0xefefefef: // padded, intermediate, abridged
	default:
		return nil, 0, 0, fmt.Errorf("unknown packet format %08x", tag)
	}
	dc := int(int16(binary.LittleEndian.Uint16(f[dcAt:])))
	if dc == 0 { // no preference
		dc = 2
	}
	return &obfConn{Conn: c, in: in, out: out}, tag, dc, nil
}

// Connect opens the obfuscated transport on a connection to data centre dc.
func Connect(c net.Conn, tag uint32, dc int) (net.Conn, error) { return connect(c, nil, tag, dc) }

func connect(c net.Conn, key []byte, tag uint32, dc int) (net.Conn, error) {
	var f [frameLen]byte
	for {
		if _, err := rand.Read(f[:]); err != nil {
			return nil, err
		}
		// Starts that mean another transport.
		first := binary.LittleEndian.Uint32(f[:])
		if f[0] == 0xef || binary.LittleEndian.Uint32(f[4:]) == 0 ||
			slices.Contains([]uint32{0x44414548, 0x54534f50, 0x20544547, 0x4954504f, 0x02010316, 0xdddddddd, 0xeeeeeeee}, first) {
			continue
		}
		break
	}
	binary.LittleEndian.PutUint32(f[tagAt:], tag)
	binary.LittleEndian.PutUint16(f[dcAt:], uint16(int16(dc)))
	out, in := streams(&f, key)
	enc := f
	out.XORKeyStream(enc[:], enc[:])
	copy(f[tagAt:], enc[tagAt:])
	if _, err := c.Write(f[:]); err != nil {
		return nil, err
	}
	return &obfConn{Conn: c, in: in, out: out}, nil
}

// Ping asks the data centre on c for a fresh handshake number, the first thing
// any Telegram app asks, and checks that the answer is to this question. It
// needs no account.
func Ping(c net.Conn, dc int) error {
	const padded = 0xdddddddd
	oc, err := Connect(c, padded, dc)
	if err != nil {
		return err
	}
	var nonce [16]byte
	_, _ = rand.Read(nonce[:])
	msg := binary.LittleEndian.AppendUint32(nil, 40)
	msg = binary.LittleEndian.AppendUint64(msg, 0) // not encrypted
	now := time.Now()
	msg = binary.LittleEndian.AppendUint64(msg, uint64(now.Unix())<<32|uint64(now.Nanosecond())&^3)
	msg = binary.LittleEndian.AppendUint32(msg, 20)
	msg = binary.LittleEndian.AppendUint32(msg, 0xbe7e8ef1) // req_pq_multi
	msg = append(msg, nonce[:]...)
	if _, err := oc.Write(msg); err != nil {
		return err
	}
	var head [4 + 20 + 4 + 16]byte // length, header, resPQ, our nonce
	if _, err := io.ReadFull(oc, head[:]); err != nil {
		return fmt.Errorf("no answer: %w", err)
	}
	if binary.LittleEndian.Uint32(head[24:]) != 0x05162463 || [16]byte(head[28:]) != nonce {
		return errors.New("the answer is not from Telegram")
	}
	return nil
}

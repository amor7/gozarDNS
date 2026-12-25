// Package mtproxy speaks the two layers a Telegram app puts around its own
// encrypted traffic when it is given an MTProto proxy: a handshake shaped like
// TLS 1.3, and inside it Telegram's obfuscated transport. Neither lets the
// proxy read messages: what it carries is still encrypted between the app and
// Telegram.
package mtproxy

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"io"
	mrand "math/rand/v2"
	"net"
	"time"
)

const (
	KeyLen = 16

	recHandshake   = 0x16
	recChangeSpec  = 0x14
	recApplication = 0x17

	randomAt  = 11 // record header, handshake header, version
	randomLen = 32

	// maxRecord is the most TLS allows in one record's plaintext.
	maxRecord = 16384

	groupX25519   = 0x001d
	groupMLKEM768 = 0x11ec // X25519MLKEM768, what current browsers offer first
)

// Some apps send the time since boot instead of the date; those are
// recognised by being absurdly small.
const (
	maxBoot  = 1000 * 24 * 60 * 60
	helloMax = 64 * 1024
)

var errHello = errors.New("not a usable ClientHello")

// Hello is a ClientHello that may have come from a Telegram app.
type Hello struct {
	raw    []byte // as one record, with the random zeroed
	random [randomLen]byte

	session []byte
	suite   uint16
	mlkem   []byte // the client's encapsulation key, when it offered one
}

// ParseHello reads the ClientHello at the start of what a client sent, which
// may be split over several records.
func ParseHello(sent []byte) (*Hello, error) {
	var hs []byte
	for len(sent) > 0 {
		if len(sent) < 5 || sent[0] != recHandshake {
			return nil, errHello
		}
		n := int(binary.BigEndian.Uint16(sent[3:]))
		if len(sent) < 5+n || len(hs)+n > helloMax {
			return nil, errHello
		}
		hs = append(hs, sent[5:5+n]...)
		sent = sent[5+n:]
	}
	if len(hs) < 4+2+randomLen || hs[0] != 1 || len(hs) > 0xffff ||
		len(hs) != 4+int(hs[1])<<16+int(hs[2])<<8+int(hs[3]) {
		return nil, errHello
	}
	h := &Hello{raw: make([]byte, 0, 5+len(hs))}
	h.raw = append(h.raw, recHandshake, 3, 1)
	h.raw = binary.BigEndian.AppendUint16(h.raw, uint16(len(hs)))
	h.raw = append(h.raw, hs...)
	copy(h.random[:], h.raw[randomAt:])
	clear(h.raw[randomAt : randomAt+randomLen])

	b := hs[4+2+randomLen:]
	vec := func(lenBytes int) []byte {
		if b == nil || len(b) < lenBytes {
			b = nil
			return nil
		}
		n := int(b[0])
		if lenBytes == 2 {
			n = int(binary.BigEndian.Uint16(b))
		}
		if len(b) < lenBytes+n {
			b = nil
			return nil
		}
		v := b[lenBytes : lenBytes+n]
		b = b[lenBytes+n:]
		return v
	}
	h.session = vec(1)
	for s := vec(2); len(s) >= 2; s = s[2:] {
		// The first TLS 1.3 suite; the others would not fit the rest of the
		// answer, and the GREASE values among them are never chosen.
		if c := binary.BigEndian.Uint16(s); h.suite == 0 && c>>8 == 0x13 {
			h.suite = c
		}
	}
	vec(1) // compression
	exts := vec(2)
	if b == nil || h.suite == 0 || len(h.session) > 32 {
		return nil, errHello
	}
	for len(exts) >= 4 {
		typ, n := binary.BigEndian.Uint16(exts), int(binary.BigEndian.Uint16(exts[2:]))
		if len(exts) < 4+n {
			return nil, errHello
		}
		if typ == 0x33 && n >= 2 {
			h.shares(exts[6 : 4+n])
		}
		exts = exts[4+n:]
	}
	return h, nil
}

func (h *Hello) shares(l []byte) {
	for len(l) >= 4 {
		group, n := binary.BigEndian.Uint16(l), int(binary.BigEndian.Uint16(l[2:]))
		if len(l) < 4+n {
			return
		}
		if group == groupMLKEM768 && n == mlkem.EncapsulationKeySize768+32 {
			h.mlkem = l[4 : 4+mlkem.EncapsulationKeySize768]
		}
		l = l[4+n:]
	}
}

// ID identifies this hello, to notice it being sent again.
func (h *Hello) ID() [16]byte { return [16]byte(h.random[:16]) }

// Signed reports whether the hello was made with key, and how far the app's
// clock is from now. The random of a hello from a Telegram app is an HMAC of
// the rest of it, with the time folded into its last four bytes.
func (h *Hello) Signed(key []byte, now time.Time) (off time.Duration, ok bool) {
	m := hmac.New(sha256.New, key)
	m.Write(h.raw)
	sum := m.Sum(nil)
	subtle.XORBytes(sum, sum, h.random[:])
	var zero [randomLen - 4]byte
	if subtle.ConstantTimeCompare(sum[:randomLen-4], zero[:]) != 1 {
		return 0, false
	}
	at := int64(binary.LittleEndian.Uint32(sum[randomLen-4:]))
	if at < maxBoot {
		return 0, true
	}
	return now.Sub(time.Unix(at, 0)), true
}

// Answer is the server's half of the handshake: a ServerHello, a
// ChangeCipherSpec and one record standing in for the encrypted certificate,
// signed with key so that the app knows it reached its proxy. The app checks
// the signature over exactly these three records.
func (h *Hello) Answer(key []byte) ([]byte, error) {
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	// Choose the group a current server would, with a share that is genuinely
	// of that group: random bytes there can be told from a real one.
	group, share := uint16(groupX25519), priv.PublicKey().Bytes()
	if h.mlkem != nil {
		if ek, err := mlkem.NewEncapsulationKey768(h.mlkem); err == nil {
			_, ct := ek.Encapsulate()
			group, share = groupMLKEM768, append(ct, share...)
		}
	}

	ext := []byte{0, 0x2b, 0, 2, 3, 4, 0, 0x33}
	ext = binary.BigEndian.AppendUint16(ext, uint16(4+len(share)))
	ext = binary.BigEndian.AppendUint16(ext, group)
	ext = binary.BigEndian.AppendUint16(ext, uint16(len(share)))
	ext = append(ext, share...)

	body := []byte{3, 3}
	body = append(body, make([]byte, randomLen)...)
	body = append(body, byte(len(h.session)))
	body = append(body, h.session...)
	body = binary.BigEndian.AppendUint16(body, h.suite)
	body = append(body, 0)
	body = binary.BigEndian.AppendUint16(body, uint16(len(ext)))
	body = append(body, ext...)

	out := []byte{recHandshake, 3, 3}
	out = binary.BigEndian.AppendUint16(out, uint16(4+len(body)))
	out = append(out, 2, 0, byte(len(body)>>8), byte(len(body)))
	out = append(out, body...)
	out = append(out, recChangeSpec, 3, 3, 0, 1, 1)

	cert := make([]byte, 2500+mrand.IntN(2000))
	_, _ = rand.Read(cert)
	out = append(out, recApplication, 3, 3)
	out = binary.BigEndian.AppendUint16(out, uint16(len(cert)))
	out = append(out, cert...)

	m := hmac.New(sha256.New, key)
	m.Write(h.random[:])
	m.Write(out)
	copy(out[randomAt:], m.Sum(nil))
	return out, nil
}

// tlsConn carries bytes as TLS application-data records.
type tlsConn struct {
	net.Conn
	left int // of the record being read
	out  []byte
}

func (c *tlsConn) Read(p []byte) (int, error) {
	for c.left == 0 {
		var hdr [5]byte
		if _, err := io.ReadFull(c.Conn, hdr[:]); err != nil {
			return 0, err
		}
		n := int(binary.BigEndian.Uint16(hdr[3:]))
		if !bytes.Equal(hdr[1:3], []byte{3, 3}) || n > maxRecord+256 {
			return 0, errors.New("not a TLS record")
		}
		switch hdr[0] {
		case recApplication:
			c.left = n
		case recChangeSpec:
			if _, err := io.CopyN(io.Discard, c.Conn, int64(n)); err != nil {
				return 0, err
			}
		default:
			return 0, errors.New("unexpected TLS record")
		}
	}
	n, err := c.Conn.Read(p[:min(len(p), c.left)])
	c.left -= n
	return n, err
}

func (c *tlsConn) Write(p []byte) (int, error) {
	c.out = c.out[:0]
	for rest := p; len(rest) > 0; {
		n := min(len(rest), maxRecord)
		c.out = append(c.out, recApplication, 3, 3, byte(n>>8), byte(n))
		c.out = append(c.out, rest[:n]...)
		rest = rest[n:]
	}
	if _, err := c.Conn.Write(c.out); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *tlsConn) CloseWrite() error { return closeWrite(c.Conn) }

func closeWrite(c net.Conn) error {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Close()
}

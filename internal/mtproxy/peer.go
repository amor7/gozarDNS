package mtproxy

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"time"
)

// The other two parties, the app and Telegram, as far as tests need them.
// Nothing in the running service calls these.

// ClientHandshake connects as the app would: name is announced, and the hello
// signed with key.
func ClientHandshake(c net.Conn, name string, key []byte, tag uint32, dc int) (net.Conn, error) {
	hello, err := SignedHello(name, key, time.Now())
	if err != nil {
		return nil, err
	}
	if _, err := c.Write(hello); err != nil {
		return nil, err
	}
	var ans []byte
	for range 3 {
		var hdr [5]byte
		if _, err := io.ReadFull(c, hdr[:]); err != nil {
			return nil, err
		}
		body := make([]byte, binary.BigEndian.Uint16(hdr[3:]))
		if _, err := io.ReadFull(c, body); err != nil {
			return nil, err
		}
		ans = append(append(ans, hdr[:]...), body...)
	}
	got := bytes.Clone(ans[randomAt : randomAt+randomLen])
	clear(ans[randomAt : randomAt+randomLen])
	m := hmac.New(sha256.New, key)
	m.Write(hello[randomAt : randomAt+randomLen])
	m.Write(ans)
	if !hmac.Equal(got, m.Sum(nil)) {
		return nil, errors.New("the answer is not signed with the key")
	}
	if _, err := c.Write([]byte{recChangeSpec, 3, 3, 0, 1, 1}); err != nil {
		return nil, err
	}
	return connect(&tlsConn{Conn: c}, key, tag, dc)
}

// SignedHello is the first thing an app sends.
func SignedHello(name string, key []byte, at time.Time) ([]byte, error) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	go func() { _ = tls.Client(a, &tls.Config{ServerName: name}).Handshake() }()
	buf := make([]byte, 16*1024)
	n, err := b.Read(buf)
	if err != nil {
		return nil, err
	}
	hello := buf[:n]
	clear(hello[randomAt : randomAt+randomLen])
	m := hmac.New(sha256.New, key)
	m.Write(hello)
	sum := m.Sum(nil)
	t := binary.LittleEndian.Uint32(sum[randomLen-4:]) ^ uint32(at.Unix())
	binary.LittleEndian.PutUint32(sum[randomLen-4:], t)
	copy(hello[randomAt:], sum)
	return hello, nil
}

// ServeFakeDC answers one Ping and then echoes.
func ServeFakeDC(c net.Conn) {
	defer c.Close()
	oc, _, _, err := acceptObfuscated(c, nil)
	if err != nil {
		return
	}
	var q [4 + 40]byte
	if _, err := io.ReadFull(oc, q[:]); err != nil {
		return
	}
	if binary.LittleEndian.Uint32(q[24:]) == 0xbe7e8ef1 {
		binary.LittleEndian.PutUint32(q[24:], 0x05162463)
	}
	_, _ = oc.Write(q[:])
	_, _ = io.Copy(oc, oc)
}

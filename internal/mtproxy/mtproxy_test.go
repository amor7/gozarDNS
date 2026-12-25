package mtproxy

import (
	"bytes"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"
)

// Recordings of a real Telegram app, from the tests of github.com/9seconds/mtg
// (MIT License, Copyright (c) 2018 Sergey Arkhipov).
const (
	realKey   = "NnoYmu4Y+jHBkAVO/UqOlQ"
	realHello = "FgMBAgABAAH8AwNe8I9zdoBsduFEu/SRSbLoF89k4a+y6x53n8c2wpcQ+yBK3YFna4cwWfcHa2sPWN922mOgk46DokF4uEVzIIwKrgA0EwMTARMCwCzAK8AkwCPACsAJzKnAMMAvwCjAJ8AUwBPMqACdAJwAPQA8ADUAL8AIwBIACgEAAX//AQABAAAAABsAGQAAFnN0b3JhZ2UuZ29vZ2xlYXBpcy5jb20AFwAAAA0AGAAWBAMIBAQBBQMCAwgFCAUFAQgGBgECAQAFAAUBAAAAADN0AAAAEgAAABAAMAAuAmgyBWgyLTE2BWgyLTE1BWgyLTE0CHNwZHkvMy4xBnNwZHkvMwhodHRwLzEuMQALAAIBAAAzACYAJAAdACAH/ugvH0kSUgAuwslL3UfZA3JTUfSiwrAhR6VWd2wvIgAtAAIBAQArAAkIAwQDAwMCAwEACgAKAAgAHQAXABgAGQAVAKEAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=="
	realTime  = 1617181365
	realFrame = "gDcXwaMY4RwlR+nJw+ILDr123UJHHjjE/U5pF4m/Y04AmH7lEpEL6UYRnIYDbDlOHSDxc1ToziPvNlJJh8RMow"
)

func b64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawStdEncoding.DecodeString(string(bytes.TrimRight([]byte(s), "=")))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRealAppIsRecognised(t *testing.T) {
	key, hello := b64(t, realKey), b64(t, realHello)
	split := func(b []byte, at int) []byte { // over two records, as some apps now do
		body := b[5:]
		out := []byte{0x16, 3, 1}
		out = binary.BigEndian.AppendUint16(out, uint16(at))
		out = append(append(out, body[:at]...), 0x16, 3, 1)
		out = binary.BigEndian.AppendUint16(out, uint16(len(body)-at))
		return append(out, body[at:]...)
	}
	for name, sent := range map[string][]byte{"whole": hello, "split": split(hello, 3)} {
		h, err := ParseHello(sent)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if off, ok := h.Signed(key, time.Unix(realTime+5, 0)); !ok || off != 5*time.Second {
			t.Fatalf("%s: signed %v, clock off by %v", name, ok, off)
		}
		if _, ok := h.Signed(make([]byte, KeyLen), time.Now()); ok {
			t.Fatalf("%s: accepted with the wrong key", name)
		}
	}
	for i := range hello { // never panics on a cut or damaged hello
		_, _ = ParseHello(hello[:i])
		bad := bytes.Clone(hello)
		bad[i] ^= 0xff
		_, _ = ParseHello(bad)
	}
}

func TestRealFrame(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	go func() {
		_, _ = a.Write(b64(t, realFrame))
		_, _ = a.Write([]byte("abcdefg"))
	}()
	c, tag, dc, err := acceptObfuscated(b, b64(t, realKey))
	if err != nil || tag != 0xdddddddd || dc != 2 {
		t.Fatalf("tag %x dc %d: %v", tag, dc, err)
	}
	got := make([]byte, 7)
	if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, b64(t, "4wZj6mUUew")) {
		t.Fatalf("decrypted %x: %v", got, err)
	}
	go func() { _, _ = c.Write([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}) }()
	got = make([]byte, 10)
	if _, err := io.ReadFull(a, got); err != nil || !bytes.Equal(got, b64(t, "wZV3TR39l9nRoQ")) {
		t.Fatalf("encrypted %x: %v", got, err)
	}
}

// The answer has to pass for a TLS 1.3 one: Go's own client must take it for a
// valid ServerHello and only fail later, on the certificate it cannot decrypt.
func TestAnswerIsAValidServerHello(t *testing.T) {
	for name, curves := range map[string][]tls.CurveID{"x25519": {tls.X25519}, "post-quantum": {tls.X25519MLKEM768}} {
		a, b := net.Pipe()
		res := make(chan error, 1)
		go func() {
			res <- tls.Client(a, &tls.Config{ServerName: "example.com", CurvePreferences: curves}).Handshake()
			a.Close()
		}()
		buf := make([]byte, 8192)
		n, _ := b.Read(buf)
		h, err := ParseHello(buf[:n])
		if err != nil {
			t.Fatal(err)
		}
		ans, err := h.Answer(make([]byte, KeyLen))
		if err != nil {
			t.Fatal(err)
		}
		go io.Copy(io.Discard, b)
		_, _ = b.Write(ans)
		if err := <-res; err == nil || err.Error() != "local error: tls: bad record MAC" {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestRoundTripAndPing(t *testing.T) {
	key := []byte("0123456789abcdef")
	a, b := tcpPair(t)
	big := bytes.Repeat([]byte("telegram"), 20000) // many records
	go func() {
		app, err := ClientHandshake(a, "example.com", key, 0xdddddddd, -4)
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = app.Write(big)
		_, _ = io.Copy(app, app)
	}()
	buf := make([]byte, 8192)
	n, _ := b.Read(buf)
	h, err := ParseHello(buf[:n])
	if err != nil {
		t.Fatal(err)
	}
	if off, ok := h.Signed(key, time.Now()); !ok || off.Abs() > 5*time.Second {
		t.Fatalf("signed %v, off %v", ok, off)
	}
	c, _, dc, err := Accept(b, h, key, 5*time.Second)
	if err != nil || dc != -4 {
		t.Fatalf("dc %d: %v", dc, err)
	}
	got := make([]byte, len(big))
	if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, big) {
		t.Fatalf("app to server: %v", err)
	}
	go func() { _, _ = c.Write(big) }()
	clear(got)
	if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, big) {
		t.Fatalf("server to app and back: %v", err)
	}

	a, b = tcpPair(t)
	go ServeFakeDC(b)
	if err := Ping(a, 2); err != nil {
		t.Fatal(err)
	}
}

func tcpPair(t *testing.T) (net.Conn, net.Conn) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	a, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	b, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close(); b.Close() })
	return a, b
}

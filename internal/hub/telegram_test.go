package hub

import (
	"bytes"
	"crypto/tls"
	"encoding/hex"
	"io"
	"net"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amor7/gozarDNS/internal/ctl"
	"github.com/amor7/gozarDNS/internal/gate"
	"github.com/amor7/gozarDNS/internal/mtproxy"
	"github.com/amor7/gozarDNS/internal/store"
)

// testTelegram is the Telegram part of TestEndToEnd: from the customer's link,
// through gate and hub, to a stand-in for Telegram, with the tunnel setting off.
func testTelegram(t *testing.T, st *store.Store, gw *gate.Gate, plan *store.Plan, addr string, lastDC *atomic.Value,
	call func(method, path string, body any) (int, map[string]any)) {
	t.Helper()
	links := func() []any {
		_, me := call("GET", "/api/me", nil)
		return me["telegram"].([]any)
	}
	if l := links(); len(l) != 0 {
		t.Fatalf("a link without Telegram in the plan: %v", l)
	}
	plan.Groups = append(plan.Groups, TelegramGroup, "steam/main")
	if err := st.SavePlan(plan); err != nil {
		t.Fatal(err)
	}
	users := func() int { gw.SyncNow(); return gw.Snapshot().TelegramUsers }
	waitFor(t, func() bool { return users() == 1 && len(links()) == 1 })

	link := func() (key []byte, name string) {
		u, err := url.Parse(links()[0].(map[string]any)["url"].(string))
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		s, err := hex.DecodeString(q.Get("secret"))
		if u.Scheme != "tg" || u.Host != "proxy" || net.JoinHostPort(q.Get("server"), q.Get("port")) != addr || err != nil || s[0] != 0xee {
			t.Fatalf("link %v", u)
		}
		return s[1:17], string(s[17:])
	}
	key, name := link()

	dialFrom := func(ip string) net.Conn {
		t.Helper()
		d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(ip)}}
		c, err := d.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		return c
	}
	open := func(ip string) net.Conn {
		t.Helper()
		app, err := mtproxy.ClientHandshake(dialFrom(ip), name, key, 0xdddddddd, -4)
		if err != nil {
			t.Fatal(err)
		}
		return app
	}
	echo := func(app net.Conn, n int) {
		t.Helper()
		data := bytes.Repeat([]byte("t"), n)
		go app.Write(data)
		if _, err := io.ReadFull(app, make([]byte, n)); err != nil {
			t.Fatalf("no echo: %v", err)
		}
	}
	closed := func(what string, c net.Conn) {
		t.Helper()
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		if n, err := c.Read(make([]byte, 1)); err == nil {
			t.Fatalf("%s: got %d bytes, want it closed", what, n)
		} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
			t.Fatalf("%s: still open", what)
		}
	}

	// Data goes both ways, reaches the data centre asked for, and is counted -
	// from an address that was never registered.
	before, _ := st.UserByName("sara")
	first := open("127.0.0.11")
	echo(first, 300_000)
	if dc := lastDC.Load(); dc != "4" {
		t.Fatalf("reached data centre %v, want 4", dc)
	}
	waitFor(t, func() bool {
		gw.SyncNow()
		now, _ := st.UserByName("sara")
		return now.UsedBytes >= before.UsedBytes+600_000
	})

	var res []gate.TelegramTest
	if err := ctl.Get("/telegram", &res); err != nil || len(res) != 6 {
		t.Fatalf("gozar telegram: %v %v", res, err)
	}
	for _, r := range res {
		if r.Error != "" {
			t.Fatalf("gozar telegram: %+v", r)
		}
	}

	// A wrong key and a replayed hello are treated as any other visitor.
	hello, _ := mtproxy.SignedHello(name, make([]byte, 16), time.Now())
	c := dialFrom("127.0.0.9")
	_, _ = c.Write(hello)
	closed("wrong key", c)
	hello, _ = mtproxy.SignedHello(name, key, time.Now())
	c = dialFrom("127.0.0.11")
	_, _ = c.Write(hello)
	if _, err := io.ReadFull(c, make([]byte, 100)); err != nil {
		t.Fatalf("first use of a hello: %v", err)
	}
	c.Close()
	// The same name is a real service too, for those who mean that.
	sc, err := tls.Dial("tcp", addr, &tls.Config{ServerName: name, InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("the announced name itself: %v", err)
	}
	sc.Close()
	c = dialFrom("127.0.0.11")
	_, _ = c.Write(hello)
	b := make([]byte, 5)
	if _, err := io.ReadFull(c, b); err == nil {
		t.Fatalf("a replayed hello was answered: %x", b)
	}

	// Two devices allowed and two to spare: a fifth address pushes out the one
	// quiet longest.
	var more []net.Conn
	for _, ip := range []string{"127.0.0.12", "127.0.0.13", "127.0.0.14"} {
		app := open(ip)
		echo(app, 1000)
		more = append(more, app)
	}
	echo(first, 1000)
	fifth := open("127.0.0.15")
	echo(fifth, 1000)
	closed("quietest address", more[0])
	echo(first, 1000)
	echo(more[1], 1000)

	// A new link ends the old one, open connections included.
	if code, out := call("POST", "/api/telegram/reset", nil); code != 200 {
		t.Fatalf("reset: %d %v", code, out)
	}
	gw.SyncNow()
	closed("after a reset", first)
	old := key
	if key, _ = link(); bytes.Equal(key, old) {
		t.Fatal("reset kept the key")
	}

	// Running out of data cuts the proxy off.
	app := open("127.0.0.11")
	echo(app, 1000)
	u, _ := st.UserByName("sara")
	quota, all := u.QuotaBytes, u.UsedBytes+1<<40
	_ = st.UpdateUser(u.ID, store.UserPatch{UsedBytes: &all})
	gw.SyncNow()
	closed("out of data", app)
	if l := links(); len(l) != 0 {
		t.Fatalf("a link with no data left: %v", l)
	}
	_ = st.UpdateUser(u.ID, store.UserPatch{UsedBytes: &u.UsedBytes, QuotaBytes: &quota})
	waitFor(t, func() bool { return users() == 1 })
}

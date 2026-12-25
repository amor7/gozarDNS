package gate

import (
	"encoding/hex"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/amor7/gozarDNS/internal/auth"
	"github.com/amor7/gozarDNS/internal/mtproxy"
	"github.com/amor7/gozarDNS/internal/netx"
	"github.com/amor7/gozarDNS/internal/proto"
)

// Telegram apps connect to addresses, not names, so DNS never sees them. They
// do accept a proxy, and this is one: it shares port 443 with everything else,
// each customer has their own key, and what passes counts against their plan
// like any other traffic. Connections always travel to the hub in the tunnel,
// whatever the tunnel setting: outside it they would be recognisable.

// telegramName is announced by the app when the gate has no portal domain of
// its own, which would be better: this one is not really at this address. It
// is a name gates see from customers all day.
const telegramName = "store.steampowered.com"

const (
	clockSkew  = 20 * time.Minute // how far off a phone's clock may be
	replayKeep = 45 * time.Minute // outlasts every hello clockSkew admits
)

type telegram struct {
	gt         *Gate
	name, port string

	mu    sync.Mutex
	users []*tgUser
	last  map[netip.Addr]int64 // whose key an address used last
	seen  map[[16]byte]time.Time
	swept time.Time
	conns map[*tgConn]struct{}

	misses *auth.Throttle
}

type tgUser struct {
	proto.TelegramUser
	key []byte
}

type tgConn struct {
	user   *tgUser
	ip     netip.Addr
	client net.Conn
	active atomic.Int64 // unix nanoseconds of the last byte
}

func newTelegram(gt *Gate) *telegram {
	t := &telegram{gt: gt, name: gt.g.PortalDomain, last: map[netip.Addr]int64{}, seen: map[[16]byte]time.Time{},
		conns: map[*tgConn]struct{}{}, misses: auth.NewThrottle(60, time.Minute)}
	if t.name == "" {
		t.name = telegramName
	}
	_, t.port, _ = net.SplitHostPort(gt.g.HTTPSListen)
	return t
}

// apply takes the list of customers from a new config and cuts off those no
// longer on it. An app keeps its connections open for days, so waiting for
// them to end would let an expired plan carry on.
func (t *telegram) apply(list []proto.TelegramUser) {
	users := make([]*tgUser, 0, len(list))
	keys := make(map[string]*tgUser, len(list))
	for _, u := range list {
		k, err := hex.DecodeString(u.Key)
		if err != nil || len(k) != mtproxy.KeyLen {
			continue
		}
		tu := &tgUser{u, k}
		users = append(users, tu)
		keys[u.Key] = tu
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.users = users
	for c := range t.conns {
		if u := keys[c.user.Key]; u != nil {
			c.user = u
		} else {
			c.client.Close()
		}
	}
}

func (t *telegram) count() (users, conns int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.users), len(t.conns)
}

// serve takes the connection if it is a Telegram app with a customer's key.
// Otherwise it is left untouched, to be answered as if there were no proxy.
func (t *telegram) serve(pc *netx.Conn, name string) bool {
	if name != t.name {
		return false
	}
	ip := netx.RemoteAddr(pc)
	h, err := mtproxy.ParseHello(pc.Peeked())
	if err != nil {
		return false
	}
	u := t.find(h, ip)
	if u == nil {
		return false
	}
	// The hello has been read already; what follows comes from the socket.
	t.carry(pc.Conn, h, u, ip)
	return true
}

// find returns the customer whose key signed h. Every key has to be tried, so
// the one last used from this address goes first, and an address that keeps
// sending hellos nobody signed gets only that one tried for a while.
func (t *telegram) find(h *mtproxy.Hello, ip netip.Addr) *tgUser {
	now := time.Now()
	t.mu.Lock()
	users, last := t.users, t.last[ip]
	t.mu.Unlock()
	if len(users) == 0 {
		return nil
	}
	var u *tgUser
	var off time.Duration
	signed := func(u *tgUser) (ok bool) { off, ok = h.Signed(u.key, now); return }
	if i := slices.IndexFunc(users, func(u *tgUser) bool { return u.User == last }); i >= 0 && signed(users[i]) {
		u = users[i]
	} else if !t.misses.Blocked(ip.String()) {
		if i := slices.IndexFunc(users, signed); i >= 0 {
			u = users[i]
		} else {
			t.misses.Fail(ip.String())
		}
	}
	if u == nil {
		return nil
	}
	if off.Abs() > clockSkew {
		t.gt.log.Warn("telegram: refused, the customer's clock or this server's is wrong", "user", u.Name, "off", off.Round(time.Second))
		return nil
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if now.Sub(t.swept) > time.Minute {
		t.swept = now
		for id, at := range t.seen {
			if now.Sub(at) > replayKeep {
				delete(t.seen, id)
			}
		}
		if len(t.last) > 50000 {
			clear(t.last)
		}
	}
	// A hello seen before is someone replaying a recording to find out what
	// this server is.
	if _, again := t.seen[h.ID()]; again {
		return nil
	}
	t.seen[h.ID()] = now
	t.last[ip] = u.User
	return u
}

func (t *telegram) carry(c net.Conn, h *mtproxy.Hello, u *tgUser, ip netip.Addr) {
	defer c.Close()
	app, tag, dc, err := mtproxy.Accept(c, h, u.key, peekTimeout)
	if err != nil {
		t.gt.log.Debug("telegram: handshake failed", "err", err)
		return
	}
	tc := &tgConn{user: u, ip: ip, client: c}
	if !t.add(tc) {
		return
	}
	defer t.remove(tc)

	up, err := t.dial(tag, dc)
	if err != nil {
		t.gt.log.Warn("telegram: cannot reach it through the hub", "dc", dc, "err", err)
		return
	}
	t.gt.state.touch(ip)
	m := t.gt.state.meter(u.User)
	cnt := netx.Counter{
		Up:   func(n int) { m.up.Add(int64(n)); tc.active.Store(time.Now().UnixNano()) },
		Down: func(n int) { m.down.Add(int64(n)); tc.active.Store(time.Now().UnixNano()) },
	}
	t.gt.openConns.Add(1)
	defer t.gt.openConns.Add(-1)
	netx.Pipe(app, up, cnt, t.gt.state.limiter(u.User), idleTimeout)
}

func (t *telegram) dial(tag uint32, dc int) (net.Conn, error) {
	up, err := t.gt.tun.open(proto.TelegramTarget + strconv.Itoa(max(dc, -dc)))
	if err != nil {
		return nil, err
	}
	c, err := mtproxy.Connect(up, tag, dc)
	if err != nil {
		up.Close()
	}
	return c, err
}

// add registers a connection. At the customer's limit of addresses, the one
// that has been quiet longest gives way: a shared link then cuts its users off
// in turn, while a phone that changed networks is never locked out.
func (t *telegram) add(tc *tgConn) bool {
	tc.active.Store(time.Now().UnixNano())
	t.mu.Lock()
	defer t.mu.Unlock()
	i := slices.IndexFunc(t.users, func(u *tgUser) bool { return u.Key == tc.user.Key })
	if i < 0 {
		return false // cut off while the handshake ran
	}
	tc.user = t.users[i]
	active := map[netip.Addr]int64{}
	for c := range t.conns {
		if c.user.User == tc.user.User && c.ip != tc.ip {
			active[c.ip] = max(active[c.ip], c.active.Load())
		}
	}
	for len(active) >= max(tc.user.MaxIPs, 1) {
		var quiet netip.Addr
		for ip, at := range active {
			if !quiet.IsValid() || at < active[quiet] {
				quiet = ip
			}
		}
		delete(active, quiet)
		for c := range t.conns {
			if c.user.User == tc.user.User && c.ip == quiet {
				c.client.Close()
				delete(t.conns, c)
			}
		}
	}
	t.conns[tc] = struct{}{}
	return true
}

func (t *telegram) remove(tc *tgConn) {
	t.mu.Lock()
	delete(t.conns, tc)
	t.mu.Unlock()
}

// TelegramTest is one line of `gozar telegram`.
type TelegramTest struct {
	DC     int    `json:"dc"`
	Millis int64  `json:"millis"`
	Error  string `json:"error,omitempty"`
}

// TestTelegram asks every data centre a question through the hub.
func (gt *Gate) TestTelegram() []TelegramTest {
	out := make([]TelegramTest, len(proto.TelegramDCs))
	var wg sync.WaitGroup
	for i, dc := range proto.TelegramDCs {
		wg.Go(func() {
			out[i].DC = dc
			start := time.Now()
			c, err := gt.tun.open(proto.TelegramTarget + strconv.Itoa(dc))
			if err == nil {
				stop := time.AfterFunc(dialTimeout, func() { c.Close() })
				err = mtproxy.Ping(c, dc)
				stop.Stop()
				c.Close()
			}
			if err != nil {
				out[i].Error = err.Error()
			}
			out[i].Millis = time.Since(start).Milliseconds()
		})
	}
	wg.Wait()
	return out
}

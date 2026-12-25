package hub

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/amor7/gozarDNS/internal/proto"
	"github.com/amor7/gozarDNS/internal/store"
)

// telegramSpareIPs is how many addresses beyond their device limit a customer
// may have connected to the proxy at once. A phone moving between Wi-Fi and
// mobile data, or on a carrier that spreads one phone over several addresses,
// would otherwise keep cutting itself off.
const telegramSpareIPs = 2

// telegramDCs are Telegram's data centres, as the official apps have them
// built in. They have not moved in years.
var telegramDCs = map[int][]string{
	1:   {"149.154.175.50", "2001:b28:f23d:f001::a"},
	2:   {"149.154.167.51", "95.161.76.100", "2001:67c:4e8:f002::a"},
	3:   {"149.154.175.100", "2001:b28:f23d:f003::a"},
	4:   {"149.154.167.91", "2001:67c:4e8:f004::a"},
	5:   {"149.154.171.5", "2001:b28:f23f:f005::a"},
	203: {"91.105.192.100", "2a0a:f280:203:a:5000::100"},
}

func (s *Hub) dialTelegram(ctx context.Context, dc string) (net.Conn, error) {
	n, _ := strconv.Atoi(dc)
	if !slices.Contains(proto.TelegramDCs, n) {
		return nil, errRefusedTarget
	}
	if s.dialHook != nil {
		return s.dialHook(ctx, "telegram", dc)
	}
	d := net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	var c net.Conn
	var err error
	for _, a := range telegramDCs[n] {
		if c, err = d.DialContext(ctx, "tcp", net.JoinHostPort(a, "443")); err == nil {
			return c, nil
		}
	}
	return nil, err
}

type telegramLink struct {
	Gate string `json:"gate"`
	URL  string `json:"url"`
}

// telegramLinks are the customer's proxy links, one for each online gate that
// can serve them. Empty when they do not have Telegram or their plan is not
// active.
func (s *Hub) telegramLinks(u *store.User) []telegramLink {
	out := []telegramLink{}
	if u.State != store.StateActive {
		return out
	}
	if p, err := s.store.Plan(*u.PlanID); err != nil || !slices.Contains(u.Adjust(p).Groups, TelegramGroup) {
		return out
	}
	gates, _ := s.store.Gates()
	for _, g := range gates {
		var st store.GateStatus
		_ = json.Unmarshal(g.Stats, &st)
		name, port, err := net.SplitHostPort(st.Stats.Telegram)
		ip := g.PublicIP
		if ip == "" {
			ip = g.SeenIP
		}
		if err != nil || !g.Online || ip == "" {
			continue
		}
		// ee: the handshake shaped like TLS, then the key, then the name the
		// app is to announce.
		out = append(out, telegramLink{g.Name, fmt.Sprintf("tg://proxy?server=%s&port=%s&secret=ee%s%s",
			url.QueryEscape(ip), port, u.TelegramKey(), hex.EncodeToString([]byte(name)))})
	}
	return out
}

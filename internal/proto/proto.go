// Package proto is the conversation between a gate and its hub.
//
// The gate always dials the hub, never the other way round: the gate sits in
// the harder network position and should never need an inbound port opened
// for the hub's sake.
package proto

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"

	"github.com/amor7/gozarDNS/internal/rules"
	"github.com/amor7/gozarDNS/internal/sysmetrics"
)

// Paths on the hub's control port.
const (
	PathSync   = "/v1/sync"
	PathPortal = "/v1/portal/" // + the portal API path
	PathHello  = "/v1/hello"
)

// ExtraPorts are carried besides 80 and 443. 2053 to 2096 are alternative
// HTTPS ports: Discord's voice servers, for one, use 2053 and 2083. 1119 is
// Battle.net's: the desktop app signs in over TLS there and asks for game
// versions over plain HTTP on the same port. Both gate and hub listen on
// them. Nothing else ever is, so neither can be used to reach arbitrary ports.
var ExtraPorts = []int{1119, 2053, 2083, 2087, 2096}

// ServicePort reports whether p is a port the proxy may carry.
func ServicePort(p int) bool {
	if p == 80 || p == 443 {
		return true
	}
	for _, x := range ExtraPorts {
		if x == p {
			return true
		}
	}
	return false
}

// Headers the gate sets on portal calls it forwards. The hub trusts them only
// on a request that carries a valid gate credential.
const (
	HeaderClientIP = "X-Gozar-Client-Ip"
	HeaderGateHost = "X-Gozar-Portal-Host"
	HeaderGateIP   = "X-Gozar-Gate-Ip"
	HeaderTarget   = "X-Gozar-Target" // host:port a tunnel stream is for
)

// TelegramTarget before a data centre's number, in place of host:port, asks
// for a tunnel stream to that Telegram data centre.
const TelegramTarget = "telegram:"

// TelegramDCs are the numbers a Telegram app may ask for; it negates one to
// mean that data centre's media servers. 203 serves popular channels' files.
var TelegramDCs = []int{1, 2, 3, 4, 5, 203}

type SyncRequest struct {
	// Batch makes usage idempotent: a batch the hub has already folded in is
	// acknowledged without being counted twice, so a reply lost on the way
	// back cannot double-bill anyone.
	Batch    string            `json:"batch"`
	Usage    map[int64]Usage   `json:"usage"`
	Seen     map[string]int64  `json:"seen,omitempty"` // client ip -> unix time of last activity
	Host     sysmetrics.Sample `json:"host"`
	Version  string            `json:"version"`
	PublicIP string            `json:"public_ip"`
	Have     string            `json:"have"` // config revision the gate already holds
	Stats    GateStats         `json:"stats"`
}

type Usage struct {
	Up   int64 `json:"up"`
	Down int64 `json:"down"`
}

type GateStats struct {
	Queries   int64  `json:"queries"` // since the previous sync
	Routed    int64  `json:"routed"`
	Refused   int64  `json:"refused"`
	OpenConns int64  `json:"open_conns"`
	Tunnel    string `json:"tunnel,omitempty"` // "", "up" or "down"
	// Telegram is the name:port under which this gate answers Telegram apps;
	// empty from gates too old to.
	Telegram string `json:"telegram,omitempty"`
}

type SyncResponse struct {
	Revision string      `json:"revision"`
	Config   *GateConfig `json:"config,omitempty"` // only when Revision differs from Have
	Interval int         `json:"interval"`         // seconds until the next sync
}

// GateConfig is everything a gate needs to serve customers on its own.
type GateConfig struct {
	// Enforce limits DNS and proxying to registered addresses. When false,
	// everybody is served with the default plan - how a fresh install works
	// before the first customer exists.
	Enforce bool `json:"enforce"`
	// Tunnel carries customer connections to the hub inside one HTTP/2
	// connection on port 443 instead of one plain TCP connection each.
	Tunnel      bool                 `json:"tunnel,omitempty"`
	DefaultPlan int64                `json:"default_plan"`
	Clients     []Client             `json:"clients"`
	Plans       map[int64]rules.Spec `json:"plans"`
	Brand       string               `json:"brand"`
	// Telegram lists who may use the Telegram proxy. Unlike Clients it does
	// not depend on their address: the key in their link says who they are.
	Telegram []TelegramUser `json:"telegram,omitempty"`
}

type TelegramUser struct {
	User   int64  `json:"user"`
	Name   string `json:"name"`
	Key    string `json:"key"` // hex
	Kbps   int    `json:"kbps"`
	MaxIPs int    `json:"max_ips"` // addresses connected at the same time
}

type Client struct {
	IP   string `json:"ip"`
	User int64  `json:"user"`
	Name string `json:"name"`
	Plan int64  `json:"plan"`
	Kbps int    `json:"kbps"`
}

// ---------------------------------------------------------------- join token

// JoinToken is what the hub prints for a new gate: everything the gate needs
// to find the hub, recognise it, and prove who it is.
type JoinToken struct {
	Hub         string `json:"h"`
	ControlPort int    `json:"c"`
	HTTPSPort   int    `json:"s,omitempty"`
	HTTPPort    int    `json:"p,omitempty"`
	Fingerprint string `json:"f"`
	SNI         string `json:"n,omitempty"`
	GateID      string `json:"g"`
	Secret      string `json:"k"`
}

const tokenPrefix = "gz1_"

func (t JoinToken) Encode() string {
	b, _ := json.Marshal(t)
	return tokenPrefix + base64.RawURLEncoding.EncodeToString(b)
}

func ParseJoinToken(s string) (JoinToken, error) {
	var t JoinToken
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, tokenPrefix) {
		return t, errors.New("this is not a Gozar join token (it should start with gz1_)")
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, tokenPrefix))
	if err != nil {
		return t, errors.New("the join token is damaged - copy it again, all of it")
	}
	if err := json.Unmarshal(b, &t); err != nil || t.Hub == "" || t.GateID == "" || t.Secret == "" || t.Fingerprint == "" {
		return t, errors.New("the join token is incomplete - copy it again, all of it")
	}
	return t, nil
}

// PayOrder is what the hub tells a gate about an online payment. It carries
// the gateway credential, so it only ever moves over the gate's
// authenticated channel.
type PayOrder struct {
	OrderID    string `json:"order_id"`
	Gateway    string `json:"gateway"`
	AmountRial int64  `json:"amount_rial"`
	Name       string `json:"name,omitempty"`
	Phone      string `json:"phone,omitempty"`
	Desc       string `json:"desc,omitempty"`
	Key        string `json:"key"`
	Sandbox    bool   `json:"sandbox"`
	Ref        string `json:"ref,omitempty"`
	Status     string `json:"status,omitempty"`
}

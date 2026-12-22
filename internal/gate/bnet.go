package gate

import (
	"net/netip"
	"strings"
	"sync"
	"time"
)

// The Battle.net desktop app opens its sign-in connection on port 1119 with a
// ClientHello that carries no server name, so the gate cannot read there where
// it is going. The app has just looked that name up through this gate, though:
// the last sign-in server an address asked for is the one it is connecting to.
const (
	bnetPort    = 1119
	bnetSuffix  = ".actual.battle.net"
	bnetDefault = "us.actual.battle.net" // no lookup seen, say after a restart
	bnetMax     = 50000
	bnetKeep    = 24 * time.Hour
)

type bnetSeen struct {
	name string
	at   time.Time
}

// bnetNames remembers the last Battle.net sign-in server each address asked for.
type bnetNames struct {
	mu   sync.Mutex
	last map[netip.Addr]bnetSeen
}

func newBnetNames() *bnetNames { return &bnetNames{last: map[netip.Addr]bnetSeen{}} }

func (b *bnetNames) record(ip netip.Addr, name string) {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if !strings.HasSuffix(name, bnetSuffix) {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, known := b.last[ip]; !known && len(b.last) >= bnetMax {
		for k, v := range b.last {
			if time.Since(v.at) > bnetKeep {
				delete(b.last, k)
			}
		}
		if len(b.last) >= bnetMax {
			return
		}
	}
	b.last[ip] = bnetSeen{name, time.Now()}
}

func (b *bnetNames) lookup(ip netip.Addr) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if v, ok := b.last[ip]; ok {
		return v.name
	}
	return bnetDefault
}

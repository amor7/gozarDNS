package gate

import (
	"net/netip"
	"testing"
)

func TestBnetNames(t *testing.T) {
	b := newBnetNames()
	a, c := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2")
	b.record(a, "EU.actual.battle.net.")
	b.record(a, "oauth.battle.net.")
	b.record(a, "actual.battle.net.example.org.")
	if got := b.lookup(a); got != "eu.actual.battle.net" {
		t.Errorf("got %q", got)
	}
	if got := b.lookup(c); got != bnetDefault {
		t.Errorf("an address that asked for nothing: got %q", got)
	}
}

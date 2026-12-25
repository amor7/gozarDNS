package hub

import (
	"net"
	"slices"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/amor7/gozarDNS/internal/catalog"
	"github.com/amor7/gozarDNS/internal/gate"
	"github.com/amor7/gozarDNS/internal/store"
)

// testServices is the part of TestEndToEnd about services switched on or off
// for one customer: sara, at 127.0.0.1, against another on the same plan.
func testServices(t *testing.T, st *store.Store, gw *gate.Gate, plan *store.Plan, dnsAddr string,
	call func(method, path string, body any) (int, map[string]any)) {
	t.Helper()
	other, err := st.CreateUser(store.NewUser{Username: "other", PlanID: plan.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddDeviceAdmin(other.ID, "127.0.0.21", ""); err != nil {
		t.Fatal(err)
	}
	routed := func(ip, name string) bool {
		t.Helper()
		q := new(dns.Msg)
		q.SetQuestion(name+".", dns.TypeA)
		c := dns.Client{Timeout: 5 * time.Second, Dialer: &net.Dialer{LocalAddr: &net.UDPAddr{IP: net.ParseIP(ip)}}}
		r, _, err := c.Exchange(q, dnsAddr)
		if err != nil {
			t.Fatal(err)
		}
		return len(r.Answer) == 1 && r.Answer[0].(*dns.A).A.String() == "127.0.0.1"
	}
	services := func() (out []string) {
		_, me := call("GET", "/api/me", nil)
		for _, s := range me["plan"].(map[string]any)["services"].([]any) {
			out = append(out, s.(map[string]any)["id"].(string))
		}
		return
	}
	links := func() int {
		_, me := call("GET", "/api/me", nil)
		return len(me["telegram"].([]any))
	}
	const psn, discord = "store.playstation.com", "cdn.discord.com"
	waitFor(t, func() bool { gw.SyncNow(); return routed("127.0.0.21", psn) })
	if routed("127.0.0.1", discord) || links() != 1 {
		t.Fatal("before any change: want no Discord and one Telegram link")
	}

	sara, _ := st.UserByName("sara")
	set := map[string]bool{"discord/main": true, "playstation/online": false, "playstation/download": false, TelegramGroup: false}
	if err := st.UpdateUser(sara.ID, store.UserPatch{Services: &set}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { gw.SyncNow(); return routed("127.0.0.1", discord) })
	if routed("127.0.0.1", psn) {
		t.Error("a service switched off for the customer is still routed")
	}
	if !routed("127.0.0.21", psn) || routed("127.0.0.21", discord) {
		t.Error("one customer's services changed another's")
	}
	if l := services(); !slices.Contains(l, "discord") || slices.Contains(l, "playstation") {
		t.Errorf("the portal shows %v", l)
	}
	if links() != 0 || gw.Snapshot().TelegramUsers != 1 {
		t.Error("Telegram switched off for one customer: want no link, and the other still served")
	}

	// A hidden plan is not listed or sold. Exceptions survive the move to it.
	hidden := &store.Plan{Name: "Special", Price: 1000, MaxDevices: 2, DurationDays: 30, Groups: []string{"steam/main"}}
	if err := st.SavePlan(hidden); err != nil {
		t.Fatal(err)
	}
	_, info := call("GET", "/api/info", nil)
	if n := len(info["plans"].([]any)); n != 1 {
		t.Errorf("%d plans on sale, want 1", n)
	}
	before, _ := st.User(sara.ID)
	_ = st.ApplyPlan(sara.ID, hidden.ID)
	if l := services(); !slices.Equal(l, []string{"steam", "discord"}) && !slices.Equal(l, []string{"discord", "steam"}) {
		t.Errorf("on the hidden plan the portal shows %v", l)
	}

	// Back to how it was.
	set = map[string]bool{}
	if err := st.UpdateUser(sara.ID, store.UserPatch{Services: &set, PlanID: &plan.ID, QuotaBytes: &before.QuotaBytes,
		UsedBytes: &before.UsedBytes, ExpiresAt: before.ExpiresAt}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { gw.SyncNow(); return routed("127.0.0.1", psn) })
	if routed("127.0.0.1", discord) || links() != 1 {
		t.Error("cleared exceptions still apply")
	}
	_ = st.DeleteUser(other.ID)
}

// Customers whose services come out the same share one routing table, and
// exceptions that change nothing need none.
func TestOwnTables(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/gozar.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	plan := &store.Plan{Name: "A", MaxDevices: 2, Groups: []string{"steam/main"}}
	_ = st.SavePlan(plan)
	for i, set := range []map[string]bool{
		{"discord/main": true}, {"discord/main": true, "steam/main": true}, {"steam/main": true}, {"steam/main": false}, nil,
	} {
		u, err := st.CreateUser(store.NewUser{Username: string(rune('a'+i)) + "xx", PlanID: plan.ID})
		if err != nil {
			t.Fatal(err)
		}
		_ = st.AddDeviceAdmin(u.ID, "5.0.0."+string(rune('1'+i)), "")
		_ = st.UpdateUser(u.ID, store.UserPatch{Services: &set})
	}
	h := &Hub{store: st, cat: catalog.Builtin()}
	cfg, rev, err := h.gateConfig(&store.Gate{})
	if err != nil {
		t.Fatal(err)
	}
	table := map[string]int64{}
	for _, c := range cfg.Clients {
		table[c.Name] = c.Plan
	}
	if table["axx"] >= 0 || table["axx"] != table["bxx"] || table["dxx"] >= 0 || table["dxx"] == table["axx"] ||
		table["cxx"] != plan.ID || table["exx"] != plan.ID || len(cfg.Plans) != 3 {
		t.Fatalf("tables %v, %d in all", table, len(cfg.Plans))
	}
	if len(cfg.Plans[table["dxx"]].Route) != 0 || len(cfg.Plans[table["axx"]].Route) <= len(cfg.Plans[plan.ID].Route) {
		t.Fatal("wrong contents")
	}
	if _, again, _ := h.gateConfig(&store.Gate{}); again != rev {
		t.Fatal("the revision changed by itself")
	}
}

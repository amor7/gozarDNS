package catalog

import (
	"slices"
	"testing"

	"github.com/amor7/gozarDNS/internal/rules"
)

func TestCatalog(t *testing.T) {
	c := Builtin()
	cats := map[string]bool{}
	for _, x := range c.Categories {
		cats[x.ID] = true
	}
	ids := map[string]bool{}
	for _, s := range c.Services {
		if ids[s.ID] || !cats[s.Category] {
			t.Errorf("%s: repeated, or in unknown category %q", s.ID, s.Category)
		}
		ids[s.ID] = true
		for _, g := range s.Groups {
			for i, d := range g.Domains {
				if d != rules.Normalize(d) || !rules.ValidDomain(d) || slices.Contains(g.Domains[:i], d) {
					t.Errorf("%s/%s: bad or repeated domain %q", s.ID, g.ID, d)
				}
			}
		}
	}
}

// Meta's apps lean on each other's names; ticking one has to be enough.
func TestSocialServicesStandAlone(t *testing.T) {
	for group, names := range map[string][]string{
		"whatsapp/main":  {"g.whatsapp.net", "mmg.whatsapp.net", "media-mia3-1.cdn.whatsapp.net", "web.whatsapp.com"},
		"instagram/main": {"i.instagram.com", "static.cdninstagram.com", "edge-mqtt.facebook.com", "scontent.xx.fbcdn.net", "x-marketing.fbthirdpartypixel.com"},
		"facebook/main":  {"b-graph.facebook.com", "video.xx.fbcdn.net", "www.messenger.com"},
		"metaai/main":    {"auth.muse.ai", "www.meta.ai"},
	} {
		set := rules.Compile(rules.Spec{Route: Builtin().Domains([]string{group}, nil)})
		for _, n := range names {
			if a, _ := set.Match(n); a != rules.Route {
				t.Errorf("%s does not route %s", group, n)
			}
		}
	}
}

package hub

import (
	"slices"
	"testing"
)

func TestSplitDNS(t *testing.T) {
	for in, want := range map[string][]string{
		"1.2.3.4":                 {"1.2.3.4"},
		"1.2.3.4 5.6.7.8":         {"1.2.3.4", "5.6.7.8"},
		" 1.2.3.4 ,5.6.7.8 ":      {"1.2.3.4", "5.6.7.8"},
		"1.2.3.4،5.6.7.8":         {"1.2.3.4", "5.6.7.8"},
		"1.1.1.1 2.2.2.2 3.3.3.3": {"1.1.1.1", "2.2.2.2"},
	} {
		if got := splitDNS(in); !slices.Equal(got, want) {
			t.Errorf("splitDNS(%q) = %v, want %v", in, got, want)
		}
	}
}

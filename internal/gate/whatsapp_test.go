package gate

import "testing"

func TestIsWhatsApp(t *testing.T) {
	for in, want := range map[string]bool{
		"WA\x05\x02": true, "WA\x06\x03\x00": true, "ED\x00\x01\x00\x00\x08": true,
		"WA": false, "WAIT": false, "EDIT": false, "GET ": false, "\x16\x03\x01\x02": false, "": false,
	} {
		if got := isWhatsApp([]byte(in)); got != want {
			t.Errorf("%q: got %v", in, got)
		}
	}
}

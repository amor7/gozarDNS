package gate

import (
	"net"
	"strings"

	"github.com/amor7/gozarDNS/internal/netx"
)

// The WhatsApp phone apps look their chat server up in DNS but then speak
// their own encrypted protocol to it, not TLS: no server name to read, on port
// 443 as much as on 5222 and 80, which they try when 443 fails. It opens with
// fixed bytes, though, and all of it is for one server, which answers the same
// on every one of those ports. Photos, files and WhatsApp Web are ordinary
// HTTPS. Calls are UDP to addresses the app is given in chat; DNS never sees
// them and they do not pass through here.
const (
	whatsappPort = 5222
	whatsappName = "g.whatsapp.net"
	whatsappPeek = 4
)

// isWhatsApp recognises the start of a chat connection: "WA" and a version,
// or, from an app that has connected before, "ED" and a version in front of
// its routing data.
func isWhatsApp(b []byte) bool {
	if len(b) < whatsappPeek {
		return false
	}
	s := string(b[:whatsappPeek])
	return strings.HasPrefix(s, "WA") && s[2] < 0x20 || s == "ED\x00\x01"
}

func (gt *Gate) handleWhatsApp(c net.Conn) {
	first, pc, err := netx.PeekBytes(c, whatsappPeek, peekTimeout)
	if err != nil || !isWhatsApp(first) {
		c.Close()
		return
	}
	gt.carryWhatsApp(pc)
}

// carryWhatsApp always uses the tunnel, which says where a connection is for;
// the hub could not tell from its bytes. carry checks the customer's plan.
func (gt *Gate) carryWhatsApp(c net.Conn) { gt.carry(c, whatsappName, 0, 443) }

package audit

import (
	"net"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// RegisteredDomain is host's eTLD+1, "" for an IP address or a host that has
// none. store.RootDomain derives the same, but store imports traffic, which
// writes this on every record.
func RegisteredDomain(host string) string {
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	if h == "" || net.ParseIP(h) != nil {
		return ""
	}
	d, err := publicsuffix.EffectiveTLDPlusOne(h)
	if err != nil {
		return ""
	}
	return d
}

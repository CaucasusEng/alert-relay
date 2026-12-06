package ratelimit

import "net/netip"

// ClientKey returns the limiter key of a client address. IPv4 (and v4-mapped
// IPv6) addresses are used as they are; a native IPv6 address is aggregated to
// its /64 prefix, because one subscriber normally owns a whole /64 and could
// otherwise mint a fresh per-address budget for every request. A value that is
// not an IP address is returned unchanged.
func ClientKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	a = a.Unmap().WithZone("")
	if a.Is4() {
		return a.String()
	}
	p, err := a.Prefix(64)
	if err != nil {
		return ip
	}
	return p.String()
}

package middleware

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

// ClientIPResolver determines the client address of a request. The peer
// address (RemoteAddr) is used unless the peer is a trusted proxy, in which
// case the right-most X-Forwarded-For entry that is not itself a trusted proxy
// wins. With no trusted proxies the header is never consulted.
type ClientIPResolver struct {
	trusted []netip.Prefix
}

// NewClientIPResolver parses server.trusted_proxies: each item is a CIDR or a
// single IP address.
func NewClientIPResolver(trusted []string) (*ClientIPResolver, error) {
	res := &ClientIPResolver{}
	for _, item := range trusted {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if p, err := netip.ParsePrefix(item); err == nil {
			res.trusted = append(res.trusted, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(item)
		if err != nil {
			return nil, fmt.Errorf("trusted proxy %q: not an IP address or CIDR", item)
		}
		a = a.Unmap()
		res.trusted = append(res.trusted, netip.PrefixFrom(a, a.BitLen()))
	}
	return res, nil
}

func (c *ClientIPResolver) isTrusted(a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range c.trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// ClientIP returns the client address as a string (never empty).
func (c *ClientIPResolver) ClientIP(r *http.Request) string {
	peer := r.RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		peer = host
	}
	peerAddr, err := netip.ParseAddr(peer)
	if c == nil || len(c.trusted) == 0 || err != nil || !c.isTrusted(peerAddr) {
		return normalizeIP(peer)
	}
	xff := r.Header.Values("X-Forwarded-For")
	if len(xff) == 0 {
		return normalizeIP(peer)
	}
	var hops []string
	for _, v := range xff {
		for part := range strings.SplitSeq(v, ",") {
			if part = strings.TrimSpace(part); part != "" {
				hops = append(hops, part)
			}
		}
	}
	// Walk from the right (closest to us). The first untrusted hop is the client.
	prev := peer
	for _, hop := range slices.Backward(hops) {
		a, err := netip.ParseAddr(hop)
		if err != nil {
			// A garbage entry: do not trust anything to its left.
			return normalizeIP(prev)
		}
		if !c.isTrusted(a) {
			return normalizeIP(a.String())
		}
		prev = a.String()
	}
	return normalizeIP(prev)
}

func normalizeIP(s string) string {
	if a, err := netip.ParseAddr(s); err == nil {
		return a.Unmap().String()
	}
	return s
}

// PeerIP returns the host part of RemoteAddr without any forwarding logic.
func PeerIP(r *http.Request) string {
	var c *ClientIPResolver
	return c.ClientIP(r)
}

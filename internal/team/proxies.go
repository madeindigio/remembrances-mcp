package team

import (
	"fmt"
	"net"
	"net/http"
	"strings"
)

// ProxyTrust is the trusted-proxies setting: the networks whose
// X-Forwarded-For header is believed.
//
// A forwarding header is whatever the client sent unless a proxy we control
// rewrote it, so it is read only when the direct peer is one of those
// proxies, and then only as far back as the chain stays inside them. The
// zero value and nil trust no one, which is the default: the client address
// is the connection's.
type ProxyTrust struct {
	nets []*net.IPNet
}

// ParseTrustedProxies reads a list of CIDRs; a bare address is a /32 or /128.
// Empty entries are ignored, so an unset GOMEM_TRUSTED_PROXIES is no list.
func ParseTrustedProxies(entries []string) (*ProxyTrust, error) {
	t := &ProxyTrust{}
	for _, raw := range entries {
		for _, e := range strings.Split(raw, ",") {
			e = strings.TrimSpace(e)
			if e == "" {
				continue
			}
			if !strings.Contains(e, "/") {
				ip := parseIP(e)
				if ip == nil {
					return nil, fmt.Errorf("trusted-proxies: %q is not an address or CIDR", e)
				}
				bits := 128
				if ip.To4() != nil {
					ip, bits = ip.To4(), 32
				}
				t.nets = append(t.nets, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
				continue
			}
			_, n, err := net.ParseCIDR(e)
			if err != nil {
				return nil, fmt.Errorf("trusted-proxies: %q: %w", e, err)
			}
			t.nets = append(t.nets, n)
		}
	}
	return t, nil
}

// Len reports how many networks are trusted.
func (t *ProxyTrust) Len() int {
	if t == nil {
		return 0
	}
	return len(t.nets)
}

func (t *ProxyTrust) trusted(ip net.IP) bool {
	if t == nil || ip == nil {
		return false
	}
	for _, n := range t.nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// ClientIP returns the address a request is rate limited under.
//
// When the direct peer is a trusted proxy, X-Forwarded-For is walked from
// right to left (each proxy appends the address it received the request
// from) and the first address that is not itself a trusted proxy is the
// client. Entries to its left were written by that client and are never
// read. If every entry is trusted, or the chain holds something that is not
// an address, the last trusted hop is used. Otherwise the headers are
// ignored and the connection address is the client.
func (t *ProxyTrust) ClientIP(r *http.Request) string {
	peer := peerIP(r)
	if t.Len() == 0 || !t.trusted(parseIP(peer)) {
		return peer
	}
	var hops []string
	for _, h := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(h, ",")...)
	}
	client := peer
	for i := len(hops) - 1; i >= 0; i-- {
		ip := parseIP(strings.TrimSpace(hops[i]))
		if ip == nil {
			break
		}
		client = ip.String()
		if !t.trusted(ip) {
			return client
		}
	}
	return client
}

// parseIP accepts an address with or without IPv6 brackets or a port.
func parseIP(s string) net.IP {
	s = strings.TrimSpace(s)
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	if i := strings.IndexByte(s, '%'); i >= 0 {
		s = s[:i] // drop an IPv6 zone
	}
	return net.ParseIP(s)
}

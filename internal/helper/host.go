package helper

import (
	"net"
	"strings"
)

// MatchHost detect hosts is match address
func MatchHost(address string, hosts []string) bool {
	hostname, port := splitHostPort(address)
	for _, host := range hosts {
		h, p := splitHostPort(host)
		if matchHostname(hostname, h) && (p == "" || p == port) {
			return true
		}
	}
	return false
}

func matchHostname(hostname string, h string) bool {
	if h == "*" {
		return true
	}
	if strings.HasPrefix(h, "*.") {
		return hostname == h[2:] || strings.HasSuffix(hostname, h[1:])
	}
	return h == hostname
}

// splitHostPort splits an address or host pattern into a lower-cased
// hostname and a port, which is empty when the input has none. Hostnames are
// case-insensitive, and an IPv6 literal may be written bare (::1) or in
// brackets, with or without a port ([::1], [::1]:443).
func splitHostPort(address string) (string, string) {
	if host, port, err := net.SplitHostPort(address); err == nil {
		return strings.ToLower(host), port
	}
	// No port. A bare IPv6 literal (::1) has several colons, so it must not
	// be split at its last colon.
	return strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(address, "["), "]")), ""
}

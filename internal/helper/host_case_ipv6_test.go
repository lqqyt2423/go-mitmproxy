package helper

import "testing"

func TestMatchHostIgnoresCase(t *testing.T) {
	tests := []struct {
		address string
		hosts   []string
		want    bool
	}{
		{"WWW.Example.COM:443", []string{"www.example.com"}, true},
		{"www.example.com:443", []string{"WWW.EXAMPLE.COM:443"}, true},
		{"API.Example.com:443", []string{"*.example.com"}, true},
		{"api.example.com:443", []string{"*.EXAMPLE.com"}, true},
		{"www.example.org:443", []string{"www.example.com"}, false},
	}
	for _, tt := range tests {
		if got := MatchHost(tt.address, tt.hosts); got != tt.want {
			t.Errorf("MatchHost(%q, %q) = %t, want %t", tt.address, tt.hosts, got, tt.want)
		}
	}
}

func TestMatchHostIPv6(t *testing.T) {
	tests := []struct {
		address string
		hosts   []string
		want    bool
	}{
		{"[::1]:443", []string{"::1"}, true},
		{"[::1]:443", []string{"[::1]"}, true},
		{"[::1]:443", []string{"[::1]:443"}, true},
		{"[::1]:443", []string{"[::1]:80"}, false},
		{"[2001:db8::1]:8443", []string{"2001:DB8::1"}, true},
		{"[2001:db8::1]:8443", []string{"2001:db8::2"}, false},
		{"[2001:db8::1]:8443", []string{"*"}, true},
		{"127.0.0.1:8080", []string{"::1"}, false},
	}
	for _, tt := range tests {
		if got := MatchHost(tt.address, tt.hosts); got != tt.want {
			t.Errorf("MatchHost(%q, %q) = %t, want %t", tt.address, tt.hosts, got, tt.want)
		}
	}
}

func TestSplitHostPort(t *testing.T) {
	tests := []struct{ in, host, port string }{
		{"www.example.com:443", "www.example.com", "443"},
		{"www.example.com", "www.example.com", ""},
		{"[::1]:443", "::1", "443"},
		{"[::1]", "::1", ""},
		{"::1", "::1", ""},
		{"*.example.com", "*.example.com", ""},
	}
	for _, tt := range tests {
		host, port := splitHostPort(tt.in)
		if host != tt.host || port != tt.port {
			t.Errorf("splitHostPort(%q) = (%q, %q), want (%q, %q)", tt.in, host, port, tt.host, tt.port)
		}
	}
}

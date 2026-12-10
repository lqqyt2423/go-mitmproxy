package helper

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestMatchHost(t *testing.T) {
	// Test case 1: Exact match
	address := "www.baidu.com:443"
	hosts := []string{
		"www.baidu.com:443",
		"www.baidu.com",
		"www.google.com",
	}
	expected := true
	result := MatchHost(address, hosts)
	if result != expected {
		t.Errorf("Expected %t but got %t", expected, result)
	}

	// Test case 2: Exact match with port
	address = "www.google.com:80"
	hosts = []string{
		"www.baidu.com:443",
		"www.baidu.com",
		"www.google.com",
	}
	expected = true
	result = MatchHost(address, hosts)
	if result != expected {
		t.Errorf("Expected %t but got %t", expected, result)
	}

	// Test case 3: No match
	address = "www.test.com:80"
	hosts = []string{
		"www.baidu.com:443",
		"www.baidu.com",
		"www.google.com",
	}
	expected = false
	result = MatchHost(address, hosts)
	if result != expected {
		t.Errorf("Expected %t but got %t", expected, result)
	}

	// Test case 4: Wildcard match
	address = "test.baidu.com:443"
	hosts = []string{
		"*.baidu.com",
		"www.baidu.com:443",
		"www.baidu.com",
		"www.google.com",
	}
	expected = true
	result = MatchHost(address, hosts)
	if result != expected {
		t.Errorf("Expected %t but got %t", expected, result)
	}

	// Test case 5: Wildcard match with port
	address = "test.baidu.com:443"
	hosts = []string{
		"*.baidu.com:443",
		"www.baidu.com:443",
		"www.baidu.com",
		"www.google.com",
	}
	expected = true
	result = MatchHost(address, hosts)
	if result != expected {
		t.Errorf("Expected %t but got %t", expected, result)
	}

	// Test case 6: Wildcard mismatch
	address = "test.baidu.com:80"
	hosts = []string{
		"*.baidu.com:443",
		"www.baidu.com:443",
		"www.baidu.com",
		"www.google.com",
	}
	expected = false
	result = MatchHost(address, hosts)
	if result != expected {
		t.Errorf("Expected %t but got %t", expected, result)
	}

	// Test case 7: Wildcard mismatch
	address = "test.google.com:80"
	hosts = []string{
		"*.baidu.com",
		"www.baidu.com:443",
		"www.baidu.com",
		"www.google.com",
	}
	expected = false
	result = MatchHost(address, hosts)
	if result != expected {
		t.Errorf("Expected %t but got %t", expected, result)
	}
}

func TestGetProxyConnSocks5DialFailure(t *testing.T) {
	ctx := context.Background()
	proxyUrl, err := url.Parse("socks5://127.0.0.1:1")
	if err != nil {
		t.Fatalf("Failed to parse proxy url: %v", err)
	}
	// Attempting to connect to an invalid port should fail without panicking
	_, err = GetProxyConn(ctx, proxyUrl, "127.0.0.1:80", false)
	if err == nil {
		t.Error("Expected error when dialing through closed/invalid port, got nil")
	}
}

func TestGetProxyConnProxyAuthorization(t *testing.T) {
	tests := []struct {
		name     string
		user     *url.Userinfo
		expected string
	}{
		{"plain", url.UserPassword("user", "pass"), "user:pass"},
		{"special characters", url.UserPassword("user@example.com", "p@ss:w0rd!"), "user@example.com:p@ss:w0rd!"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := make(chan string, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got <- r.Header.Get("Proxy-Authorization")
			}))
			defer server.Close()

			proxyUrl := &url.URL{Scheme: "http", Host: server.Listener.Addr().String(), User: tt.user}
			conn, err := GetProxyConn(context.Background(), proxyUrl, "example.com:443", false)
			if err != nil {
				t.Fatalf("GetProxyConn failed: %v", err)
			}
			conn.Close()

			expected := "Basic " + base64.StdEncoding.EncodeToString([]byte(tt.expected))
			if auth := <-got; auth != expected {
				t.Errorf("Expected Proxy-Authorization %q but got %q", expected, auth)
			}
		})
	}
}

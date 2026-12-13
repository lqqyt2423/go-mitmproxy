package addon

import (
	"net/url"
	"testing"

	"github.com/lqqyt2423/go-mitmproxy/proxy"
)

func TestMapRemoteReplaceKeepsTrailingSlash(t *testing.T) {
	cases := []struct {
		name     string
		fromPath string
		toPath   string
		reqPath  string
		want     string
	}{
		{"wildcard sub dir", "/hello/*", "/world", "/hello/abc/", "/world/abc/"},
		{"wildcard root slash", "/hello/*", "/world", "/hello/", "/world/"},
		{"wildcard file", "/hello/*", "/world", "/hello/abc", "/world/abc"},
		{"wildcard dir root uses to path", "/hello/*", "/world/", "/hello", "/world/"},
		{"wildcard dir root no slash", "/hello/*", "/world", "/hello", "/world"},
		{"exact to dir", "/hello", "/world/", "/hello", "/world/"},
		{"exact to file", "/hello", "/world", "/hello", "/world"},
		{"to root", "/hello/*", "/", "/hello/", "/"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			item := &mapRemoteItem{
				From:   &mapFrom{Path: tc.fromPath},
				To:     &mapRemoteTo{Path: tc.toPath},
				Enable: true,
			}
			req := &proxy.Request{Method: "GET", URL: &url.URL{Scheme: "https", Host: "example.com", Path: tc.reqPath}}
			if !item.match(req) {
				t.Fatalf("expected %q to match %q", tc.reqPath, tc.fromPath)
			}
			got := item.replace(req).URL.Path
			if got != tc.want {
				t.Fatalf("replace(%q) = %q, want %q", tc.reqPath, got, tc.want)
			}
		})
	}
}

package addon

import (
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/lqqyt2423/go-mitmproxy/proxy"
)

func TestMapLocalDirStaysInsideDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "static")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "secret.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	item := &mapLocalItem{
		From:   &mapFrom{Host: "example.com", Path: "/static/*"},
		To:     &mapLocalTo{Path: dir},
		Enable: true,
	}

	cases := map[string]struct {
		path   string
		file   string
		status int
	}{
		"file in dir":    {"/static/index.html", filepath.Join(dir, "index.html"), 200},
		"dot dot escape": {"/static/../secret.txt", filepath.Join(dir, "secret.txt"), 404},
		"deep escape":    {"/static/a/../../../secret.txt", filepath.Join(dir, "secret.txt"), 404},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			req := &proxy.Request{Method: "GET", URL: &url.URL{Scheme: "http", Host: "example.com", Path: tc.path}}
			if !item.match(req) {
				t.Fatalf("expected %s to match", tc.path)
			}
			file, resp := item.response(req)
			if resp.BodyReader != nil {
				if c, ok := resp.BodyReader.(interface{ Close() error }); ok {
					defer c.Close()
				}
			}
			if file != tc.file {
				t.Fatalf("file: got %q, want %q", file, tc.file)
			}
			if resp.StatusCode != tc.status {
				t.Fatalf("status: got %d, want %d", resp.StatusCode, tc.status)
			}
		})
	}
}

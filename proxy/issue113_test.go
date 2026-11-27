package proxy

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestIssue113CloseAfterResponse(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	testProxy, err := NewProxy(&Options{
		Addr:        ":29113",
		SslInsecure: true,
	})
	handleError(t, err)
	go testProxy.Start()
	defer testProxy.Close()
	time.Sleep(10 * time.Millisecond) // wait for test proxy startup

	client := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: true,
			},
			Proxy: func(*http.Request) (*url.URL, error) {
				return url.Parse("http://127.0.0.1:29113")
			},
		},
	}

	const total = 20
	for i := 1; i <= total; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		req, err := http.NewRequestWithContext(ctx, "GET", upstream.URL, nil)
		handleError(t, err)
		resp, err := client.Do(req)
		cancel()
		if err != nil {
			t.Fatalf("request %d/%d: client got error instead of response: %v", i, total, err)
		}
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("request %d/%d: expected status 204, got %d", i, total, resp.StatusCode)
		}
		resp.Body.Close()
	}
}

package proxy

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

type requestErrorAddon struct {
	BaseAddon
	mu   sync.Mutex
	errs []string
}

func (a *requestErrorAddon) RequestError(f *Flow, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.errs = append(a.errs, err.Error())
}

func (a *requestErrorAddon) messages() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.errs...)
}

func TestServerTlsHandshakeIPTargetHasServerName(t *testing.T) {
	cases := []struct {
		name      string
		dialFirst bool
	}{
		{"dial first", true},
		{"dial lazy", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte("ok"))
			}))
			defer upstream.Close()

			hook := logtest.NewGlobal()
			defer hook.Reset()
			prevLevel := logrus.GetLevel()
			logrus.SetLevel(logrus.DebugLevel)
			defer logrus.SetLevel(prevLevel)

			p, err := NewProxy(&Options{})
			handleError(t, err)
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			handleError(t, err)
			errAddon := &requestErrorAddon{}
			p.AddAddon(errAddon)
			p.AddAddon(NewUpstreamCertAddon(tc.dialFirst))
			go func() { _ = p.Serve(ln) }()
			defer ln.Close()

			proxyURL, err := url.Parse("http://" + ln.Addr().String())
			handleError(t, err)
			client := &http.Client{
				Timeout: 5 * time.Second,
				Transport: &http.Transport{
					Proxy:           http.ProxyURL(proxyURL),
					TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
				},
			}
			resp, err := client.Get(upstream.URL)
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode != http.StatusBadGateway {
					t.Fatalf("expected the untrusted upstream certificate to be rejected, got status %d", resp.StatusCode)
				}
			}

			deadline := time.Now().Add(3 * time.Second)
			var sawVerifyError bool
			for !sawVerifyError && time.Now().Before(deadline) {
				messages := errAddon.messages()
				for _, e := range hook.AllEntries() {
					messages = append(messages, e.Message)
				}
				for _, m := range messages {
					if strings.Contains(m, "either ServerName or InsecureSkipVerify") {
						t.Fatalf("IP target handshake had no server name: %s", m)
					}
					if strings.Contains(m, "x509: certificate signed by unknown authority") {
						sawVerifyError = true
					}
				}
				time.Sleep(10 * time.Millisecond)
			}
			if !sawVerifyError {
				t.Fatal("expected the upstream certificate verification error to be logged")
			}
		})
	}
}

func TestInterceptionNameFallsBackToAuthorityHost(t *testing.T) {
	cases := []struct{ serverName, authority, want string }{
		{"example.com", "1.2.3.4:443", "example.com"},
		{"", "1.2.3.4:443", "1.2.3.4"},
		{"", "[::1]:443", "::1"},
		{"", "example.com", "example.com"},
	}
	for _, tc := range cases {
		if got := interceptionName(tc.serverName, tc.authority); got != tc.want {
			t.Errorf("interceptionName(%q, %q) = %q, want %q", tc.serverName, tc.authority, got, tc.want)
		}
	}
}

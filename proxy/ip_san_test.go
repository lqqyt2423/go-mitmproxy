package proxy

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/lqqyt2423/go-mitmproxy/cert"
)

// A TLS client sends no SNI when the host it connects to is an IP address, so
// the interception certificate for an IP-literal target cannot come from the
// ClientHello name: it has to carry the address itself as an IP SAN. A client
// that trusts the proxy CA and verifies normally must reach the target.
func TestInterceptIPTargetCertificate(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstream.Close()

	var ca cert.CA
	p, err := NewProxy(&Options{
		SslInsecure: true,
		NewCaFunc: func() (cert.CA, error) {
			var err error
			ca, err = cert.NewSelfSignCAMemory()
			return ca, err
		},
	})
	handleError(t, err)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	handleError(t, err)
	go func() {
		if err := p.Serve(ln); err != nil {
			t.Log(err)
		}
	}()
	defer ln.Close()

	pool := x509.NewCertPool()
	pool.AddCert(ca.GetRootCA())
	proxyURL, err := url.Parse("http://" + ln.Addr().String())
	handleError(t, err)
	client := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			Proxy:           http.ProxyURL(proxyURL),
			TLSClientConfig: &tls.Config{RootCAs: pool},
		},
	}

	// httptest.NewTLSServer listens on 127.0.0.1, so this is an IP-literal target.
	resp, err := client.Get(upstream.URL + "/ip")
	if err != nil {
		t.Fatalf("GET an IP-literal target through the proxy: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	handleError(t, err)
	if string(body) != "ok" {
		t.Fatalf("expected ok, but got %s", body)
	}

	if resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 {
		t.Fatal("no leaf certificate in the connection state")
	}
	leaf := resp.TLS.PeerCertificates[0]
	want := net.ParseIP("127.0.0.1")
	var found bool
	for _, ip := range leaf.IPAddresses {
		if ip.Equal(want) {
			found = true
		}
	}
	if !found {
		t.Errorf("leaf IP SANs = %v, want %v", leaf.IPAddresses, want)
	}
	for _, name := range leaf.DNSNames {
		if name == "" {
			t.Errorf("leaf DNS SANs = %q, want no empty name", leaf.DNSNames)
		}
	}
}

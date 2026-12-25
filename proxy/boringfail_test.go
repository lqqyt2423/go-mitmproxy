package proxy

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lqqyt2423/go-mitmproxy/cert"
)

func TestProxyBoringFailWiringAndToggle(t *testing.T) {
	stdCA, err := cert.NewSelfSignCAMemory()
	if err != nil {
		t.Fatalf("NewSelfSignCAMemory: %v", err)
	}

	// Start a mock upstream TLS server with a 2-cert chain.
	rootKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rootTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Mock Upstream Root"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, rootTmpl, rootTmpl, &rootKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	rootParsed, err := x509.ParseCertificate(rootDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(2),
		Subject:               pkix.Name{CommonName: "example.test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"example.test"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, rootParsed, &leafKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}

	var observedUpstream atomic.Pointer[url.URL]
	var upstreamPtr atomic.Pointer[url.URL]

	p, err := NewProxy(&Options{
		Addr:     "127.0.0.1:0",
		CustomCA: stdCA,
		BoringFailUpstream: func() *url.URL {
			return upstreamPtr.Load()
		},
	})
	if err != nil {
		t.Fatalf("NewProxy: %v", err)
	}

	// Default disabled: GetCertificate returns standard root, GetCertificateByCN returns 1 valid cert.
	if p.BoringFailEnabled() {
		t.Fatal("BoringFailEnabled should default to false")
	}
	if root := p.GetCertificate(); !bytes.Equal(root.Raw, stdCA.GetRootCA().Raw) {
		t.Fatal("GetCertificate mismatch")
	}
	cStd, err := p.GetCertificateByCN("example.test")
	if err != nil {
		t.Fatalf("GetCertificateByCN(disabled): %v", err)
	}
	if len(cStd.Certificate) != 1 {
		t.Fatalf("expected 1 cert when disabled, got %d", len(cStd.Certificate))
	}

	// Verify SetBoringFail toggles immediately.
	p.SetBoringFail(true)
	if !p.BoringFailEnabled() {
		t.Fatal("BoringFailEnabled should be true after SetBoringFail(true)")
	}
	if root := p.GetCertificate(); !bytes.Equal(root.Raw, stdCA.GetRootCA().Raw) {
		t.Fatal("GetCertificate must always return standard root")
	}

	// Replace BoringFailCA with a SwitchableCA backed by a mock fetch to test upstream resolution and hot toggle.
	bfCA, err := cert.NewBoringFailCA(cert.BoringFailOptions{
		UpstreamErrFunc: p.resolveBoringFailUpstream,
		FetchFunc: func(_ context.Context, _ string, _ int, up *url.URL) ([][]byte, error) {
			observedUpstream.Store(up)
			return [][]byte{leafDER, rootDER}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	swCA, err := cert.NewSwitchableCA(stdCA, bfCA)
	if err != nil {
		t.Fatal(err)
	}

	u, _ := url.Parse("socks5://127.0.0.1:1080")
	upstreamPtr.Store(u)

	p2, err := NewProxy(&Options{
		Addr:       "127.0.0.1:0",
		CustomCA:   swCA,
		BoringFail: true,
		BoringFailUpstream: func() *url.URL {
			return upstreamPtr.Load()
		},
	})
	if err != nil {
		t.Fatalf("NewProxy with prebuilt SwitchableCA: %v", err)
	}
	if !p2.BoringFailEnabled() {
		t.Fatal("expected prebuilt SwitchableCA to honor Options.BoringFail=true")
	}

	cBF, err := p2.GetCertificateByCN("example.test")
	if err != nil {
		t.Fatalf("GetCertificateByCN(enabled): %v", err)
	}
	if len(cBF.Certificate) != 3 || cBF.Leaf == nil {
		t.Fatalf("expected [malformed, leaf, root] + parsed Leaf, got len=%d leaf=%v", len(cBF.Certificate), cBF.Leaf)
	}
	if _, err := x509.ParseCertificate(cBF.Certificate[0]); err == nil {
		t.Fatal("expected Certificate[0] to be malformed")
	}
	if got := observedUpstream.Load(); got == nil || got.String() != u.String() {
		t.Fatalf("observedUpstream = %v, want %v", got, u)
	}

	// Verify resolveBoringFailUpstream propagates proxy.SetUpstreamProxy and Opts.Upstream errors fail-closed.
	p3, err := NewProxy(&Options{
		Addr:     "127.0.0.1:0",
		CustomCA: stdCA,
		Upstream: "http://127.0.0.1:8888",
	})
	if err != nil {
		t.Fatal(err)
	}
	gotU, err := p3.resolveBoringFailUpstream()
	if err != nil || gotU == nil || gotU.String() != "http://127.0.0.1:8888" {
		t.Fatalf("resolveBoringFailUpstream(Opts.Upstream) = (%v, %v)", gotU, err)
	}

	p3.SetUpstreamProxy(func(_ *http.Request) (*url.URL, error) {
		return nil, errors.New("upstream error")
	})
	if _, err := p3.resolveBoringFailUpstream(); err == nil {
		t.Fatal("expected error from SetUpstreamProxy to propagate fail-closed")
	}

	dynamicProxy, _ := url.Parse("https://proxy.example:8443")
	p3.SetUpstreamProxy(func(_ *http.Request) (*url.URL, error) {
		return dynamicProxy, nil
	})
	gotDyn, err := p3.resolveBoringFailUpstream()
	if err != nil || gotDyn == nil || gotDyn.String() != dynamicProxy.String() {
		t.Fatalf("resolveBoringFailUpstream(SetUpstreamProxy) = (%v, %v)", gotDyn, err)
	}

	// Confirm nil-safe methods on nil Proxy.
	var nilProxy *Proxy
	nilProxy.SetBoringFail(true)
	if nilProxy.BoringFailEnabled() {
		t.Fatal("nil Proxy BoringFailEnabled should be false")
	}
	_ = tls.VersionTLS13
}

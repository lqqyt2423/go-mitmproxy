package cert

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func mustTestECDSAKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-256 key: %v", err)
	}
	return key
}

func buildTestUpstreamChain(t *testing.T, dnsName string, ip net.IP) (leafCert *tls.Certificate, rootDER []byte) {
	t.Helper()

	rootKey := mustTestECDSAKey(t)
	rootTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1001),
		Subject:               pkix.Name{CommonName: "Test Public Root CA", Organization: []string{"TestRoot"}},
		NotBefore:             time.Now().Add(-24 * time.Hour),
		NotAfter:              time.Now().Add(3650 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		SignatureAlgorithm:    x509.ECDSAWithSHA256,
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, rootTmpl, rootTmpl, &rootKey.PublicKey, rootKey)
	if err != nil {
		t.Fatalf("create test root: %v", err)
	}
	rootParsed, err := x509.ParseCertificate(rootDER)
	if err != nil {
		t.Fatalf("parse test root: %v", err)
	}

	leafKey := mustTestECDSAKey(t)
	leafTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(2002),
		Subject:               pkix.Name{CommonName: dnsName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(90 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  false,
		SignatureAlgorithm:    x509.ECDSAWithSHA256,
	}
	if dnsName != "" {
		leafTmpl.DNSNames = []string{dnsName}
	}
	if ip != nil {
		leafTmpl.IPAddresses = []net.IP{ip}
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, rootParsed, &leafKey.PublicKey, rootKey)
	if err != nil {
		t.Fatalf("create test upstream leaf: %v", err)
	}
	leafParsed, err := x509.ParseCertificate(leafDER)
	if err != nil {
		t.Fatalf("parse test upstream leaf: %v", err)
	}

	return &tls.Certificate{
		Certificate: [][]byte{leafDER, rootDER},
		PrivateKey:  leafKey,
		Leaf:        leafParsed,
	}, rootDER
}

func startMockUpstreamTLSServer(t *testing.T, serverCert tls.Certificate) (addr string, port int, hitCount *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{serverCert},
	})
	if err != nil {
		t.Fatalf("listen mock upstream TLS: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			hits.Add(1)
			go func(conn net.Conn) {
				defer conn.Close()
				if tc, ok := conn.(*tls.Conn); ok {
					_ = tc.Handshake()
				}
			}(c)
		}
	}()

	tcpAddr := ln.Addr().(*net.TCPAddr)
	return ln.Addr().String(), tcpAddr.Port, &hits
}

func TestCorruptValidityTimes(t *testing.T) {
	key := mustTestECDSAKey(t)

	tmplUTC := &x509.Certificate{
		SerialNumber:          big.NewInt(12345),
		Subject:               pkix.Name{CommonName: "utc.example.com"},
		NotBefore:             time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:              time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"utc.example.com"},
	}
	rawUTC, err := x509.CreateCertificate(rand.Reader, tmplUTC, tmplUTC, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate UTC: %v", err)
	}
	origSnapshot := bytes.Clone(rawUTC)

	parsedBefore, err := x509.ParseCertificate(rawUTC)
	if err != nil {
		t.Fatalf("ParseCertificate before corruption: %v", err)
	}
	if parsedBefore == nil {
		t.Fatal("parsedBefore is nil")
	}

	malformedUTC, err := CorruptValidityTimes(rawUTC)
	if err != nil {
		t.Fatalf("CorruptValidityTimes(UTC): %v", err)
	}
	if !bytes.Equal(rawUTC, origSnapshot) {
		t.Fatal("CorruptValidityTimes mutated caller input slice")
	}
	if len(malformedUTC) != len(rawUTC) {
		t.Fatalf("DER length changed: got %d, want %d", len(malformedUTC), len(rawUTC))
	}
	if _, err := x509.ParseCertificate(malformedUTC); err == nil {
		t.Fatal("expected x509.ParseCertificate to reject validity-corrupted DER, got nil")
	}

	outer, err := readTLV(rawUTC, 0, len(rawUTC))
	if err != nil {
		t.Fatalf("readTLV outer: %v", err)
	}
	tbs, err := readTLV(rawUTC, outer.contentStart, outer.contentEnd)
	if err != nil {
		t.Fatalf("readTLV tbs: %v", err)
	}
	kids, err := parseTLVChildren(rawUTC, tbs.contentStart, tbs.contentEnd)
	if err != nil {
		t.Fatalf("parseTLVChildren tbs: %v", err)
	}
	if kids[0].tag != 0xA0 {
		t.Fatalf("expected v3 explicit version tag 0xA0, got 0x%02x", kids[0].tag)
	}
	valSpan := kids[4]
	timeKids, err := parseTLVChildren(rawUTC, valSpan.contentStart, valSpan.contentEnd)
	if err != nil {
		t.Fatalf("parseTLVChildren validity: %v", err)
	}
	if len(timeKids) != 2 {
		t.Fatalf("expected 2 time children, got %d", len(timeKids))
	}
	for i := range rawUTC {
		inTime0 := i >= timeKids[0].contentStart && i < timeKids[0].contentEnd
		inTime1 := i >= timeKids[1].contentStart && i < timeKids[1].contentEnd
		if inTime0 || inTime1 {
			if malformedUTC[i] != 'X' {
				t.Fatalf("byte %d inside Validity time was 0x%02x, want 'X'", i, malformedUTC[i])
			}
		} else if malformedUTC[i] != rawUTC[i] {
			t.Fatalf("byte %d outside Validity time mutated: got 0x%02x, want 0x%02x", i, malformedUTC[i], rawUTC[i])
		}
	}

	tmplGen := &x509.Certificate{
		SerialNumber:          big.NewInt(67890),
		Subject:               pkix.Name{CommonName: "gen.example.com"},
		NotBefore:             time.Date(2051, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:              time.Date(2055, 1, 1, 0, 0, 0, 0, time.UTC),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		DNSNames:              []string{"gen.example.com"},
	}
	rawGen, err := x509.CreateCertificate(rand.Reader, tmplGen, tmplGen, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate GeneralizedTime: %v", err)
	}
	malformedGen, err := CorruptValidityTimes(rawGen)
	if err != nil {
		t.Fatalf("CorruptValidityTimes(GeneralizedTime): %v", err)
	}
	if len(malformedGen) != len(rawGen) {
		t.Fatalf("GeneralizedTime DER length changed: %d vs %d", len(malformedGen), len(rawGen))
	}
	if _, err := x509.ParseCertificate(malformedGen); err == nil {
		t.Fatal("expected ParseCertificate to reject corrupted GeneralizedTime DER")
	}

	v1TBS := buildTestDER(0x30,
		buildTestDER(0x02, []byte{0x01}),
		buildTestDER(0x30, []byte{0x06, 0x01, 0x00}),
		buildTestDER(0x30, []byte{}),
		buildTestDER(0x30,
			buildTestDER(0x17, []byte("260101000000Z")),
			buildTestDER(0x17, []byte("270101000000Z")),
		),
	)
	v1Cert := buildTestDER(0x30, v1TBS, buildTestDER(0x30, nil), buildTestDER(0x03, []byte{0x00}))
	v1Corrupted, err := CorruptValidityTimes(v1Cert)
	if err != nil {
		t.Fatalf("CorruptValidityTimes(v1): %v", err)
	}
	if !bytes.Contains(v1Corrupted, []byte("XXXXXXXXXXXXX")) {
		t.Fatal("v1 certificate validity was not overwritten with 'X'")
	}

	badInputs := [][]byte{
		nil,
		{},
		{0x31, 0x00},
		{0x30, 0x80, 0x00, 0x00},
		rawUTC[:len(rawUTC)/2],
		append(bytes.Clone(rawUTC), 0x00),
		buildTestDER(0x30, buildTestDER(0x30,
			buildTestDER(0x02, []byte{1}),
			buildTestDER(0x30, nil),
			buildTestDER(0x30, nil),
			buildTestDER(0x30,
				buildTestDER(0x04, []byte("not-a-time")),
				buildTestDER(0x17, []byte("270101000000Z")),
			),
		)),
	}
	for i, bad := range badInputs {
		if _, err := CorruptValidityTimes(bad); err == nil {
			t.Errorf("badInputs[%d]: expected error, got nil", i)
		}
	}
}

func buildTestDER(tag byte, parts ...[]byte) []byte {
	var body []byte
	for _, p := range parts {
		body = append(body, p...)
	}
	var out []byte
	out = append(out, tag)
	n := len(body)
	switch {
	case n < 0x80:
		out = append(out, byte(n))
	case n <= 0xff:
		out = append(out, 0x81, byte(n))
	default:
		out = append(out, 0x82, byte(n>>8), byte(n))
	}
	out = append(out, body...)
	return out
}

func TestBuildMalformedLeaf(t *testing.T) {
	key := mustTestECDSAKey(t)

	malformed, parsed, err := BuildMalformedLeaf("API.Example.COM.", key)
	if err != nil {
		t.Fatalf("BuildMalformedLeaf(DNS): %v", err)
	}
	if parsed == nil {
		t.Fatal("parsedLeaf is nil")
	}
	if parsed.IsCA || !parsed.BasicConstraintsValid {
		t.Fatalf("unexpected BasicConstraints: IsCA=%v BasicConstraintsValid=%v", parsed.IsCA, parsed.BasicConstraintsValid)
	}
	if parsed.KeyUsage != x509.KeyUsageDigitalSignature {
		t.Fatalf("unexpected KeyUsage: %v", parsed.KeyUsage)
	}
	if len(parsed.ExtKeyUsage) != 1 || parsed.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
		t.Fatalf("unexpected ExtKeyUsage: %v", parsed.ExtKeyUsage)
	}
	if parsed.SignatureAlgorithm != x509.ECDSAWithSHA256 {
		t.Fatalf("unexpected SignatureAlgorithm: %v", parsed.SignatureAlgorithm)
	}
	if len(parsed.DNSNames) != 1 || parsed.DNSNames[0] != "api.example.com" || len(parsed.IPAddresses) != 0 {
		t.Fatalf("unexpected SANs for DNS: dns=%v ip=%v", parsed.DNSNames, parsed.IPAddresses)
	}
	if _, err := x509.ParseCertificate(malformed); err == nil {
		t.Fatal("expected ParseCertificate to reject malformed leaf")
	}

	malformedIP4, parsedIP4, err := BuildMalformedLeaf("192.0.2.42", key)
	if err != nil {
		t.Fatalf("BuildMalformedLeaf(IPv4): %v", err)
	}
	if len(parsedIP4.IPAddresses) != 1 || !parsedIP4.IPAddresses[0].Equal(net.ParseIP("192.0.2.42")) || len(parsedIP4.DNSNames) != 0 {
		t.Fatalf("unexpected SANs for IPv4: dns=%v ip=%v", parsedIP4.DNSNames, parsedIP4.IPAddresses)
	}
	if _, err := x509.ParseCertificate(malformedIP4); err == nil {
		t.Fatal("expected ParseCertificate to reject malformed IPv4 leaf")
	}

	_, parsedIP6, err := BuildMalformedLeaf("[2001:0db8::0001]", key)
	if err != nil {
		t.Fatalf("BuildMalformedLeaf(IPv6): %v", err)
	}
	if len(parsedIP6.IPAddresses) != 1 || !parsedIP6.IPAddresses[0].Equal(net.ParseIP("2001:db8::1")) || len(parsedIP6.DNSNames) != 0 {
		t.Fatalf("unexpected SANs for IPv6: dns=%v ip=%v", parsedIP6.DNSNames, parsedIP6.IPAddresses)
	}

	if _, _, err := BuildMalformedLeaf("example.com", nil); err == nil {
		t.Fatal("expected error for nil private key")
	}
	if _, _, err := BuildMalformedLeaf("   ", key); !errors.Is(err, ErrEmptyCommonName) {
		t.Fatalf("expected ErrEmptyCommonName, got %v", err)
	}
}

func TestNormalizeHost(t *testing.T) {
	cases := []struct {
		in       string
		wantHost string
		wantPort int
		wantIP   bool
		wantErr  bool
	}{
		{"example.com", "example.com", 443, false, false},
		{"  Example.COM. ", "example.com", 443, false, false},
		{"example.com:8443", "example.com", 8443, false, false},
		{"127.0.0.1", "127.0.0.1", 443, true, false},
		{"127.0.0.1:9443", "127.0.0.1", 9443, true, false},
		{"[2001:0db8::0001]", "2001:db8::1", 443, true, false},
		{"2001:0db8::0001", "2001:db8::1", 443, true, false},
		{"[2001:db8::1]:8443", "2001:db8::1", 8443, true, false},
		{"fe80::1%en0", "fe80::1", 443, true, false},
		{"", "", 0, false, true},
		{"   ", "", 0, false, true},
		{"bad host.com", "", 0, false, true},
		{"user@example.com", "", 0, false, true},
		{"example.com/path", "", 0, false, true},
		{"example.com:99999", "", 0, false, true},
		{"example.com:", "", 0, false, true},
	}
	for _, tc := range cases {
		h, p, isIP, err := NormalizeHost(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("NormalizeHost(%q): expected error, got (%q, %d, %v)", tc.in, h, p, isIP)
			}
			continue
		}
		if err != nil {
			t.Errorf("NormalizeHost(%q): unexpected error: %v", tc.in, err)
			continue
		}
		if h != tc.wantHost || p != tc.wantPort || isIP != tc.wantIP {
			t.Errorf("NormalizeHost(%q) = (%q, %d, %v), want (%q, %d, %v)", tc.in, h, p, isIP, tc.wantHost, tc.wantPort, tc.wantIP)
		}
	}
}

func TestBoringFailRealTLSServerHandshake(t *testing.T) {
	upCert, upRootDER := buildTestUpstreamChain(t, "upstream.example.test", net.ParseIP("127.0.0.1"))
	upLeafDER := upCert.Certificate[0]
	_, upPort, upHits := startMockUpstreamTLSServer(t, *upCert)

	ca, err := NewBoringFailCA(BoringFailOptions{})
	if err != nil {
		t.Fatalf("NewBoringFailCA: %v", err)
	}

	tlsCert, err := ca.GetCert(fmt.Sprintf("127.0.0.1:%d", upPort))
	if err != nil {
		t.Fatalf("BoringFailCA.GetCert: %v", err)
	}
	if upHits.Load() != 1 {
		t.Fatalf("expected 1 upstream handshake, got %d", upHits.Load())
	}
	if len(tlsCert.Certificate) != 3 {
		t.Fatalf("expected 3 certificates [malformed, upLeaf, upRoot], got %d", len(tlsCert.Certificate))
	}
	if tlsCert.Leaf == nil {
		t.Fatal("tlsCert.Leaf must be non-nil")
	}
	if _, err := x509.ParseCertificate(tlsCert.Certificate[0]); err == nil {
		t.Fatal("Certificate[0] should fail x509.ParseCertificate")
	}
	if !bytes.Equal(tlsCert.Certificate[1], upLeafDER) || !bytes.Equal(tlsCert.Certificate[2], upRootDER) {
		t.Fatal("Certificate[1:] did not preserve exact upstream [upLeaf, upRoot] DER bytes")
	}

	t.Run("TLS12_WireChainAndEncryptedSession", func(t *testing.T) {
		cConn, sConn := net.Pipe()
		defer cConn.Close()
		defer sConn.Close()

		srvErrCh := make(chan error, 1)
		srvMsgCh := make(chan string, 1)
		go func() {
			srv := tls.Server(sConn, &tls.Config{
				MinVersion:             tls.VersionTLS12,
				MaxVersion:             tls.VersionTLS12,
				SessionTicketsDisabled: true,
				CipherSuites:           []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
				GetConfigForClient: func(_ *tls.ClientHelloInfo) (*tls.Config, error) {
					return &tls.Config{
						MinVersion:             tls.VersionTLS12,
						MaxVersion:             tls.VersionTLS12,
						SessionTicketsDisabled: true,
						CipherSuites:           []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
						Certificates:           []tls.Certificate{*tlsCert},
					}, nil
				},
			})
			if err := srv.Handshake(); err != nil {
				srvErrCh <- err
				return
			}
			buf := make([]byte, 64)
			n, err := srv.Read(buf)
			if err != nil {
				srvErrCh <- err
				return
			}
			srvMsgCh <- string(buf[:n])
			_, err = srv.Write([]byte("pong-boringfail"))
			srvErrCh <- err
		}()

		sentChain, reply, err := runMinimalTLS12Client(cConn, tlsCert.Leaf, "ping-boringfail")
		if err != nil {
			t.Fatalf("minimal TLS 1.2 client failed: %v", err)
		}
		if len(sentChain) != 3 {
			t.Fatalf("wire Certificate count = %d, want 3", len(sentChain))
		}
		if !bytes.Equal(sentChain[0], tlsCert.Certificate[0]) ||
			!bytes.Equal(sentChain[1], upLeafDER) ||
			!bytes.Equal(sentChain[2], upRootDER) {
			t.Fatal("wire TLS 1.2 Certificate message did not match [malformed, upLeaf, upRoot]")
		}
		if reply != "pong-boringfail" {
			t.Fatalf("encrypted server reply = %q, want %q", reply, "pong-boringfail")
		}
		if err := <-srvErrCh; err != nil {
			t.Fatalf("tls.Server TLS 1.2 returned error: %v", err)
		}
		if got := <-srvMsgCh; got != "ping-boringfail" {
			t.Fatalf("server decrypted = %q, want %q", got, "ping-boringfail")
		}
	})

	t.Run("TLS12_StandardClientRejectsMalformedWireLeaf", func(t *testing.T) {
		ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
			MinVersion:             tls.VersionTLS12,
			MaxVersion:             tls.VersionTLS12,
			SessionTicketsDisabled: true,
			GetConfigForClient: func(_ *tls.ClientHelloInfo) (*tls.Config, error) {
				return &tls.Config{
					MinVersion:             tls.VersionTLS12,
					MaxVersion:             tls.VersionTLS12,
					SessionTicketsDisabled: true,
					Certificates:           []tls.Certificate{*tlsCert},
				}, nil
			},
		})
		if err != nil {
			t.Fatalf("tls.Listen TLS 1.2: %v", err)
		}
		defer ln.Close()

		srvErrCh := make(chan error, 1)
		go func() {
			c, err := ln.Accept()
			if err != nil {
				srvErrCh <- err
				return
			}
			defer c.Close()
			srvErrCh <- c.(*tls.Conn).Handshake()
		}()

		clientConn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{
			MinVersion:         tls.VersionTLS12,
			MaxVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true,
		})
		if err == nil {
			clientConn.Close()
			t.Fatal("expected standard Go tls.Dial to reject malformed leaf")
		}
		srvErr := <-srvErrCh
		if srvErr == nil {
			t.Fatal("expected server error from client disconnect/alert")
		}
	})

	t.Run("TLS13_ServerSignsAndEmitsChain", func(t *testing.T) {
		ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
			MinVersion:             tls.VersionTLS13,
			MaxVersion:             tls.VersionTLS13,
			SessionTicketsDisabled: true,
			GetConfigForClient: func(_ *tls.ClientHelloInfo) (*tls.Config, error) {
				return &tls.Config{
					MinVersion:             tls.VersionTLS13,
					MaxVersion:             tls.VersionTLS13,
					SessionTicketsDisabled: true,
					Certificates:           []tls.Certificate{*tlsCert},
				}, nil
			},
		})
		if err != nil {
			t.Fatalf("tls.Listen TLS 1.3: %v", err)
		}
		defer ln.Close()

		srvErrCh := make(chan error, 1)
		go func() {
			c, err := ln.Accept()
			if err != nil {
				srvErrCh <- err
				return
			}
			defer c.Close()
			srvErrCh <- c.(*tls.Conn).Handshake()
		}()

		clientConn, clientErr := tls.Dial("tcp", ln.Addr().String(), &tls.Config{
			MinVersion:         tls.VersionTLS13,
			MaxVersion:         tls.VersionTLS13,
			InsecureSkipVerify: true,
		})
		if clientErr == nil {
			clientConn.Close()
			t.Fatal("expected Go TLS 1.3 client to reject malformed leaf")
		}
		if !strings.Contains(clientErr.Error(), "malformed") && !strings.Contains(clientErr.Error(), "x509") && !strings.Contains(clientErr.Error(), "asn1") {
			t.Fatalf("expected x509/malformed error from TLS 1.3 client, got: %v", clientErr)
		}
		srvErr := <-srvErrCh
		if srvErr == nil {
			t.Fatal("expected server to observe client bad_certificate alert/close")
		}
		if strings.Contains(srvErr.Error(), "malformed") {
			t.Fatalf("server itself must not fail parsing malformed leaf; got: %v", srvErr)
		}
	})
}

func runMinimalTLS12Client(conn net.Conn, expectedLeaf *x509.Certificate, msg string) (chain [][]byte, reply string, err error) {
	const cipherSuite = uint16(0xc02b)
	clientRandom := make([]byte, 32)
	if _, err := rand.Read(clientRandom); err != nil {
		return nil, "", err
	}

	var ch []byte
	ch = binary.BigEndian.AppendUint16(ch, tls.VersionTLS12)
	ch = append(ch, clientRandom...)
	ch = append(ch, 0)
	ch = binary.BigEndian.AppendUint16(ch, 2)
	ch = binary.BigEndian.AppendUint16(ch, cipherSuite)
	ch = append(ch, 1, 0)
	var exts []byte
	exts = binary.BigEndian.AppendUint16(exts, 0x000a)
	exts = binary.BigEndian.AppendUint16(exts, 4)
	exts = binary.BigEndian.AppendUint16(exts, 2)
	exts = binary.BigEndian.AppendUint16(exts, 0x0017)
	exts = binary.BigEndian.AppendUint16(exts, 0x000b)
	exts = binary.BigEndian.AppendUint16(exts, 2)
	exts = append(exts, 1, 0)
	exts = binary.BigEndian.AppendUint16(exts, 0x000d)
	exts = binary.BigEndian.AppendUint16(exts, 4)
	exts = binary.BigEndian.AppendUint16(exts, 2)
	exts = binary.BigEndian.AppendUint16(exts, 0x0403)
	ch = binary.BigEndian.AppendUint16(ch, uint16(len(exts)))
	ch = append(ch, exts...)

	transcript := sha256.New()
	writeHS := func(hsType byte, body []byte) error {
		msgBytes := make([]byte, 4+len(body))
		msgBytes[0] = hsType
		msgBytes[1] = byte(len(body) >> 16)
		msgBytes[2] = byte(len(body) >> 8)
		msgBytes[3] = byte(len(body))
		copy(msgBytes[4:], body)
		transcript.Write(msgBytes)
		rec := make([]byte, 5+len(msgBytes))
		rec[0] = 0x16
		binary.BigEndian.PutUint16(rec[1:3], tls.VersionTLS12)
		binary.BigEndian.PutUint16(rec[3:5], uint16(len(msgBytes)))
		copy(rec[5:], msgBytes)
		_, wErr := conn.Write(rec)
		return wErr
	}
	if err := writeHS(1, ch); err != nil {
		return nil, "", err
	}

	readRecord := func() (byte, []byte, error) {
		hdr := make([]byte, 5)
		if _, rErr := io.ReadFull(conn, hdr); rErr != nil {
			return 0, nil, rErr
		}
		n := int(binary.BigEndian.Uint16(hdr[3:5]))
		payload := make([]byte, n)
		if _, rErr := io.ReadFull(conn, payload); rErr != nil {
			return 0, nil, rErr
		}
		return hdr[0], payload, nil
	}

	var hsBuf []byte
	readHS := func() (byte, []byte, error) {
		for len(hsBuf) < 4 {
			rt, p, rErr := readRecord()
			if rErr != nil {
				return 0, nil, rErr
			}
			if rt != 0x16 {
				return 0, nil, fmt.Errorf("unexpected record type 0x%02x", rt)
			}
			hsBuf = append(hsBuf, p...)
		}
		l := int(hsBuf[1])<<16 | int(hsBuf[2])<<8 | int(hsBuf[3])
		for len(hsBuf) < 4+l {
			rt, p, rErr := readRecord()
			if rErr != nil {
				return 0, nil, rErr
			}
			if rt != 0x16 {
				return 0, nil, fmt.Errorf("unexpected record type 0x%02x", rt)
			}
			hsBuf = append(hsBuf, p...)
		}
		rawMsg := hsBuf[:4+l]
		transcript.Write(rawMsg)
		hsType := rawMsg[0]
		body := bytes.Clone(rawMsg[4:])
		hsBuf = hsBuf[4+l:]
		return hsType, body, nil
	}

	ht, sh, err := readHS()
	if err != nil || ht != 2 || len(sh) < 34 {
		return nil, "", fmt.Errorf("ServerHello error (type=%d): %w", ht, err)
	}
	serverRandom := bytes.Clone(sh[2:34])

	ht, certMsg, err := readHS()
	if err != nil || ht != 11 || len(certMsg) < 3 {
		return nil, "", fmt.Errorf("Certificate error (type=%d): %w", ht, err)
	}
	listLen := int(certMsg[0])<<16 | int(certMsg[1])<<8 | int(certMsg[2])
	pos := 3
	for pos < 3+listLen {
		cLen := int(certMsg[pos])<<16 | int(certMsg[pos+1])<<8 | int(certMsg[pos+2])
		pos += 3
		chain = append(chain, bytes.Clone(certMsg[pos:pos+cLen]))
		pos += cLen
	}

	ht, ske, err := readHS()
	if err != nil || ht != 12 {
		return nil, "", fmt.Errorf("ServerKeyExchange error (type=%d): %w", ht, err)
	}
	pubLen := int(ske[3])
	paramsEnd := 4 + pubLen
	serverPubBytes := ske[4:paramsEnd]
	sigAlg := binary.BigEndian.Uint16(ske[paramsEnd : paramsEnd+2])
	if sigAlg != 0x0403 {
		return nil, "", fmt.Errorf("unexpected SKE sigAlg 0x%04x", sigAlg)
	}
	sigLen := int(binary.BigEndian.Uint16(ske[paramsEnd+2 : paramsEnd+4]))
	sig := ske[paramsEnd+4 : paramsEnd+4+sigLen]
	signedDigest := sha256.New()
	signedDigest.Write(clientRandom)
	signedDigest.Write(serverRandom)
	signedDigest.Write(ske[:paramsEnd])
	ecPub, ok := expectedLeaf.PublicKey.(*ecdsa.PublicKey)
	if !ok || !ecdsa.VerifyASN1(ecPub, signedDigest.Sum(nil), sig) {
		return nil, "", errors.New("ServerKeyExchange signature failed against expectedLeaf.PublicKey")
	}

	ht, _, err = readHS()
	if err != nil || ht != 14 {
		return nil, "", fmt.Errorf("ServerHelloDone error (type=%d): %w", ht, err)
	}

	clientPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, "", err
	}
	srvPub, err := ecdh.P256().NewPublicKey(serverPubBytes)
	if err != nil {
		return nil, "", err
	}
	preMaster, err := clientPriv.ECDH(srvPub)
	if err != nil {
		return nil, "", err
	}
	clientPubRaw := clientPriv.PublicKey().Bytes()
	cke := append([]byte{byte(len(clientPubRaw))}, clientPubRaw...)
	if err := writeHS(16, cke); err != nil {
		return nil, "", err
	}

	masterSecret := tls12PRF(preMaster, "master secret", append(bytes.Clone(clientRandom), serverRandom...), 48)
	keyBlock := tls12PRF(masterSecret, "key expansion", append(bytes.Clone(serverRandom), clientRandom...), 40)
	clientKey := keyBlock[0:16]
	serverKey := keyBlock[16:32]
	clientIV := keyBlock[32:36]
	serverIV := keyBlock[36:40]

	clientAEAD, err := newAESGCM(clientKey)
	if err != nil {
		return nil, "", err
	}
	serverAEAD, err := newAESGCM(serverKey)
	if err != nil {
		return nil, "", err
	}

	if _, err := conn.Write([]byte{0x14, 0x03, 0x03, 0x00, 0x01, 0x01}); err != nil {
		return nil, "", err
	}

	verifyData := tls12PRF(masterSecret, "client finished", transcript.Sum(nil), 12)
	finMsg := append([]byte{20, 0, 0, 12}, verifyData...)
	transcript.Write(finMsg)
	if err := writeEncryptedTLS12Record(conn, clientAEAD, clientIV, 0, 0x16, finMsg); err != nil {
		return nil, "", err
	}

	rt, _, err := readRecord()
	if err != nil || rt != 0x14 {
		return nil, "", fmt.Errorf("expected server ChangeCipherSpec, got 0x%02x (%v)", rt, err)
	}
	rt, encFin, err := readRecord()
	if err != nil || rt != 0x16 {
		return nil, "", fmt.Errorf("expected server Finished, got 0x%02x (%v)", rt, err)
	}
	srvFinPlain, err := openEncryptedTLS12Record(serverAEAD, serverIV, 0, 0x16, encFin)
	if err != nil {
		return nil, "", fmt.Errorf("decrypt server Finished: %w", err)
	}
	expectedSrvFin := tls12PRF(masterSecret, "server finished", transcript.Sum(nil), 12)
	if len(srvFinPlain) != 16 || !bytes.Equal(srvFinPlain[4:], expectedSrvFin) {
		return nil, "", errors.New("server Finished verify_data mismatch")
	}

	if err := writeEncryptedTLS12Record(conn, clientAEAD, clientIV, 1, 0x17, []byte(msg)); err != nil {
		return nil, "", err
	}
	rt, encApp, err := readRecord()
	if err != nil || rt != 0x17 {
		return nil, "", fmt.Errorf("expected server app data, got 0x%02x (%v)", rt, err)
	}
	appPlain, err := openEncryptedTLS12Record(serverAEAD, serverIV, 1, 0x17, encApp)
	if err != nil {
		return nil, "", fmt.Errorf("decrypt server app data: %w", err)
	}
	return chain, string(appPlain), nil
}

func newAESGCM(key []byte) (cipher.AEAD, error) {
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

func tls12PRF(secret []byte, label string, seed []byte, outLen int) []byte {
	fullSeed := append([]byte(label), seed...)
	var out []byte
	hmacSum := func(data []byte) []byte {
		m := hmac.New(sha256.New, secret)
		m.Write(data)
		return m.Sum(nil)
	}
	a := hmacSum(fullSeed)
	for len(out) < outLen {
		m := hmac.New(sha256.New, secret)
		m.Write(a)
		m.Write(fullSeed)
		out = append(out, m.Sum(nil)...)
		a = hmacSum(a)
	}
	return out[:outLen]
}

func writeEncryptedTLS12Record(conn net.Conn, aead cipher.AEAD, implicitIV []byte, seq uint64, recType byte, plain []byte) error {
	explicitNonce := make([]byte, 8)
	binary.BigEndian.PutUint64(explicitNonce, seq)
	nonce := append(bytes.Clone(implicitIV), explicitNonce...)
	aad := make([]byte, 13)
	binary.BigEndian.PutUint64(aad[:8], seq)
	aad[8] = recType
	binary.BigEndian.PutUint16(aad[9:11], tls.VersionTLS12)
	binary.BigEndian.PutUint16(aad[11:13], uint16(len(plain)))
	ct := aead.Seal(nil, nonce, plain, aad)
	payload := append(explicitNonce, ct...)
	rec := make([]byte, 5+len(payload))
	rec[0] = recType
	binary.BigEndian.PutUint16(rec[1:3], tls.VersionTLS12)
	binary.BigEndian.PutUint16(rec[3:5], uint16(len(payload)))
	copy(rec[5:], payload)
	_, err := conn.Write(rec)
	return err
}

func openEncryptedTLS12Record(aead cipher.AEAD, implicitIV []byte, seq uint64, recType byte, payload []byte) ([]byte, error) {
	if len(payload) < 8+aead.Overhead() {
		return nil, errors.New("short encrypted record")
	}
	explicitNonce := payload[:8]
	ct := payload[8:]
	nonce := append(bytes.Clone(implicitIV), explicitNonce...)
	plainLen := len(ct) - aead.Overhead()
	aad := make([]byte, 13)
	binary.BigEndian.PutUint64(aad[:8], seq)
	aad[8] = recType
	binary.BigEndian.PutUint16(aad[9:11], tls.VersionTLS12)
	binary.BigEndian.PutUint16(aad[11:13], uint16(plainLen))
	return aead.Open(nil, nonce, ct, aad)
}

func TestFetchGenuineChainViaHTTPAndHTTPSConnectAndSOCKS5(t *testing.T) {
	upCert, upRootDER := buildTestUpstreamChain(t, "target.internal.test", net.ParseIP("127.0.0.1"))
	upLeafDER := upCert.Certificate[0]
	targetAddr, targetPort, _ := startMockUpstreamTLSServer(t, *upCert)

	t.Run("HTTP_CONNECT_WithAuth", func(t *testing.T) {
		var sawTarget string
		var sawAuth string
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		go serveConnectProxy(ln, &sawTarget, &sawAuth, "alice:s3cr3t")

		proxyURL, _ := url.Parse("http://alice:s3cr3t@" + ln.Addr().String())
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		chain, err := FetchGenuineChain(ctx, "127.0.0.1", targetPort, proxyURL)
		if err != nil {
			t.Fatalf("FetchGenuineChain via HTTP CONNECT: %v", err)
		}
		if sawTarget != targetAddr {
			t.Fatalf("proxy saw CONNECT target %q, want %q", sawTarget, targetAddr)
		}
		if sawAuth == "" {
			t.Fatal("proxy did not receive Proxy-Authorization header")
		}
		if len(chain) != 2 || !bytes.Equal(chain[0], upLeafDER) || !bytes.Equal(chain[1], upRootDER) {
			t.Fatalf("chain mismatch via HTTP CONNECT: got len=%d", len(chain))
		}
	})

	t.Run("HTTPS_CONNECT", func(t *testing.T) {
		proxyCert, _ := buildTestUpstreamChain(t, "proxy.local", net.ParseIP("127.0.0.1"))
		ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
			Certificates: []tls.Certificate{*proxyCert},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		var sawTarget string
		var sawAuth string
		go serveConnectProxy(ln, &sawTarget, &sawAuth, "")

		proxyURL, _ := url.Parse("https://" + ln.Addr().String())
		chain, err := FetchGenuineChain(context.Background(), "127.0.0.1", targetPort, proxyURL)
		if err != nil {
			t.Fatalf("FetchGenuineChain via HTTPS CONNECT: %v", err)
		}
		if sawTarget != targetAddr {
			t.Fatalf("HTTPS proxy saw target %q, want %q", sawTarget, targetAddr)
		}
		if len(chain) != 2 || !bytes.Equal(chain[0], upLeafDER) || !bytes.Equal(chain[1], upRootDER) {
			t.Fatal("chain mismatch via HTTPS CONNECT")
		}
	})

	t.Run("SOCKS5_WithAuth_DomainPreserved", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()

		var sawDomain string
		var sawPort uint16
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go handleMockSOCKS5(c, "bob", "p@ss", targetAddr, &sawDomain, &sawPort)
			}
		}()

		proxyURL, _ := url.Parse("socks5://bob:p%40ss@" + ln.Addr().String())
		chain, err := FetchGenuineChain(context.Background(), "target.internal.test", targetPort, proxyURL)
		if err != nil {
			t.Fatalf("FetchGenuineChain via SOCKS5: %v", err)
		}
		if sawDomain != "target.internal.test" || int(sawPort) != targetPort {
			t.Fatalf("SOCKS5 saw (%q, %d), want (%q, %d)", sawDomain, sawPort, "target.internal.test", targetPort)
		}
		if len(chain) != 2 || !bytes.Equal(chain[0], upLeafDER) || !bytes.Equal(chain[1], upRootDER) {
			t.Fatal("chain mismatch via SOCKS5")
		}
	})

	t.Run("MustNotBypassUnreachableUpstream", func(t *testing.T) {
		deadLn, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		deadAddr := deadLn.Addr().String()
		deadLn.Close()

		upCert2, _ := buildTestUpstreamChain(t, "noleak.test", net.ParseIP("127.0.0.1"))
		_, port2, hits2 := startMockUpstreamTLSServer(t, *upCert2)

		badProxy, _ := url.Parse("http://" + deadAddr)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		if _, err := FetchGenuineChain(ctx, "127.0.0.1", port2, badProxy); err == nil {
			t.Fatal("expected error when upstream proxy is unreachable")
		}
		if hits2.Load() != 0 {
			t.Fatalf("leaked direct connection to target (%d hits) when upstream failed", hits2.Load())
		}

		ftpProxy, _ := url.Parse("ftp://" + deadAddr)
		if _, err := FetchGenuineChain(ctx, "127.0.0.1", port2, ftpProxy); !errors.Is(err, ErrUnsupportedProxyScheme) {
			t.Fatalf("expected ErrUnsupportedProxyScheme, got %v", err)
		}
		if hits2.Load() != 0 {
			t.Fatalf("leaked direct connection on unsupported scheme (%d hits)", hits2.Load())
		}
	})
}

func serveConnectProxy(ln net.Listener, sawTarget, sawAuth *string, expectedUserPass string) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func(client net.Conn) {
			defer client.Close()
			br := bufio.NewReader(client)
			req, err := http.ReadRequest(br)
			if err != nil {
				return
			}
			*sawTarget = req.Host
			*sawAuth = req.Header.Get("Proxy-Authorization")
			if req.Method != http.MethodConnect {
				_, _ = io.WriteString(client, "HTTP/1.1 405 Method Not Allowed\r\n\r\n")
				return
			}
			if expectedUserPass != "" {
				want := "Basic " + base64.StdEncoding.EncodeToString([]byte(expectedUserPass))
				if *sawAuth != want {
					_, _ = io.WriteString(client, "HTTP/1.1 407 Proxy Authentication Required\r\n\r\n")
					return
				}
			}
			up, err := net.Dial("tcp", req.Host)
			if err != nil {
				_, _ = io.WriteString(client, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
				return
			}
			defer up.Close()
			_, _ = io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n")
			go func() {
				_, _ = io.Copy(up, br)
			}()
			_, _ = io.Copy(client, up)
		}(c)
	}
}

func handleMockSOCKS5(client net.Conn, wantUser, wantPass, redirectTarget string, sawDomain *string, sawPort *uint16) {
	defer client.Close()
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(client, hdr); err != nil || hdr[0] != 0x05 {
		return
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(client, methods); err != nil {
		return
	}
	if _, err := client.Write([]byte{0x05, 0x02}); err != nil {
		return
	}
	authVer := make([]byte, 2)
	if _, err := io.ReadFull(client, authVer); err != nil || authVer[0] != 0x01 {
		return
	}
	uBytes := make([]byte, authVer[1])
	if _, err := io.ReadFull(client, uBytes); err != nil {
		return
	}
	pLen := make([]byte, 1)
	if _, err := io.ReadFull(client, pLen); err != nil {
		return
	}
	pBytes := make([]byte, pLen[0])
	if _, err := io.ReadFull(client, pBytes); err != nil {
		return
	}
	if string(uBytes) != wantUser || string(pBytes) != wantPass {
		_, _ = client.Write([]byte{0x01, 0x01})
		return
	}
	_, _ = client.Write([]byte{0x01, 0x00})

	reqHdr := make([]byte, 4)
	if _, err := io.ReadFull(client, reqHdr); err != nil || reqHdr[0] != 0x05 || reqHdr[1] != 0x01 {
		return
	}
	switch reqHdr[3] {
	case 0x03:
		dLen := make([]byte, 1)
		if _, err := io.ReadFull(client, dLen); err != nil {
			return
		}
		dBytes := make([]byte, dLen[0])
		if _, err := io.ReadFull(client, dBytes); err != nil {
			return
		}
		*sawDomain = string(dBytes)
	case 0x01:
		ip := make([]byte, 4)
		if _, err := io.ReadFull(client, ip); err != nil {
			return
		}
		*sawDomain = net.IP(ip).String()
	default:
		return
	}
	portBuf := make([]byte, 2)
	if _, err := io.ReadFull(client, portBuf); err != nil {
		return
	}
	*sawPort = binary.BigEndian.Uint16(portBuf)

	up, err := net.Dial("tcp", redirectTarget)
	if err != nil {
		_, _ = client.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer up.Close()
	_, _ = client.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})
	go func() {
		_, _ = io.Copy(up, client)
	}()
	_, _ = io.Copy(client, up)
}

func TestSwitchableCAHotToggleAndConcurrency(t *testing.T) {
	stdCA, err := NewSelfSignCAMemory()
	if err != nil {
		t.Fatalf("NewSelfSignCAMemory: %v", err)
	}

	upCert, upRootDER := buildTestUpstreamChain(t, "api.service.test", nil)
	upLeafDER := upCert.Certificate[0]

	var fetchCalls atomic.Int32
	var failFetch atomic.Bool
	var upstreamPtr atomic.Pointer[url.URL]

	bfCA, err := NewBoringFailCA(BoringFailOptions{
		UpstreamFunc: func() *url.URL {
			return upstreamPtr.Load()
		},
		FetchFunc: func(_ context.Context, _ string, _ int, _ *url.URL) ([][]byte, error) {
			fetchCalls.Add(1)
			if failFetch.Load() {
				return nil, errors.New("simulated upstream failure")
			}
			time.Sleep(15 * time.Millisecond)
			return [][]byte{upLeafDER, upRootDER}, nil
		},
		ChainTTL: 200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewBoringFailCA: %v", err)
	}

	sw, err := NewSwitchableCA(stdCA, bfCA)
	if err != nil {
		t.Fatalf("NewSwitchableCA: %v", err)
	}

	if sw.BoringFailEnabled() {
		t.Fatal("SwitchableCA should start disabled")
	}
	if sw.GetRootCA() != stdCA.GetRootCA() {
		t.Fatal("GetRootCA mismatch when disabled")
	}
	cStd, err := sw.GetCert("api.service.test")
	if err != nil {
		t.Fatalf("GetCert(disabled): %v", err)
	}
	if len(cStd.Certificate) != 1 {
		t.Fatalf("expected 1 cert in standard mode, got %d", len(cStd.Certificate))
	}
	leafStd, err := x509.ParseCertificate(cStd.Certificate[0])
	if err != nil {
		t.Fatalf("standard cert must parse: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(stdCA.GetRootCA())
	if _, err := leafStd.Verify(x509.VerifyOptions{Roots: pool, DNSName: "api.service.test"}); err != nil {
		t.Fatalf("standard cert failed verify against standard root: %v", err)
	}

	if _, err := sw.GetCert(""); !errors.Is(err, ErrEmptyCommonName) {
		t.Fatalf("expected ErrEmptyCommonName when disabled, got %v", err)
	}

	sw.SetBoringFail(true)
	if !sw.BoringFailEnabled() {
		t.Fatal("BoringFailEnabled should be true")
	}
	if sw.GetRootCA() != stdCA.GetRootCA() {
		t.Fatal("GetRootCA must always return standard root")
	}
	if _, err := sw.GetCert("   "); !errors.Is(err, ErrEmptyCommonName) {
		t.Fatalf("expected ErrEmptyCommonName when enabled, got %v", err)
	}

	const workers = 30
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			c, gErr := sw.GetCert("API.Service.Test.")
			if gErr != nil {
				t.Errorf("concurrent GetCert error: %v", gErr)
				return
			}
			if len(c.Certificate) != 3 || c.Leaf == nil {
				t.Errorf("unexpected BoringFail cert: len=%d leaf=%v", len(c.Certificate), c.Leaf)
				return
			}
			if _, pErr := x509.ParseCertificate(c.Certificate[0]); pErr == nil {
				t.Error("expected Certificate[0] to be malformed")
			}
		}()
	}
	wg.Wait()
	if got := fetchCalls.Load(); got != 1 {
		t.Fatalf("expected singleflight to coalesce 30 calls into 1 fetch, got %d", got)
	}

	u, _ := url.Parse("socks5://127.0.0.1:1080")
	upstreamPtr.Store(u)
	if _, err := sw.GetCert("api.service.test"); err != nil {
		t.Fatalf("GetCert with new upstream: %v", err)
	}
	if got := fetchCalls.Load(); got != 2 {
		t.Fatalf("expected fetch on upstream change, got %d calls", got)
	}

	time.Sleep(250 * time.Millisecond)
	failFetch.Store(true)
	if _, err := sw.GetCert("api.service.test"); err == nil {
		t.Fatal("expected error when upstream fetch fails (fail-closed)")
	}
	failFetch.Store(false)
	if _, err := sw.GetCert("api.service.test"); err != nil {
		t.Fatalf("expected recovery after failed fetch was not cached: %v", err)
	}
	if got := fetchCalls.Load(); got != 4 {
		t.Fatalf("expected 4 total fetch calls, got %d", got)
	}

	sw.SetBoringFail(false)
	cBack, err := sw.GetCert("api.service.test")
	if err != nil {
		t.Fatalf("GetCert after hot disable: %v", err)
	}
	if len(cBack.Certificate) != 1 {
		t.Fatalf("expected standard 1-cert return after disable, got %d", len(cBack.Certificate))
	}

	var stressWG sync.WaitGroup
	for i := 0; i < 16; i++ {
		stressWG.Add(1)
		go func(id int) {
			defer stressWG.Done()
			for j := 0; j < 20; j++ {
				sw.SetBoringFail((id+j)%2 == 0)
				_ = sw.BoringFailEnabled()
				_ = sw.GetRootCA()
				_, _ = sw.GetCert("api.service.test")
				if j%7 == 0 {
					bfCA.ClearCache()
				}
			}
		}(i)
	}
	stressWG.Wait()
}

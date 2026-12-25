package cert

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"golang.org/x/net/proxy"
)

const (
	// DefaultBoringFailFetchTimeout bounds a single upstream TLS chain fetch.
	DefaultBoringFailFetchTimeout = 12 * time.Second
	// DefaultBoringFailChainTTL controls how long upstream certificate chains are cached.
	DefaultBoringFailChainTTL = 30 * time.Minute
	// DefaultBoringFailLeafTTL controls how long generated malformed leaf certs are cached.
	DefaultBoringFailLeafTTL = 12 * time.Hour
	// defaultBoringFailMaxEntries caps in-memory cache entries per cache table.
	defaultBoringFailMaxEntries = 1024
)

var (
	// ErrEmptyCommonName is returned when GetCert or NormalizeHost receives an empty host.
	ErrEmptyCommonName = errors.New("boringfail: empty common name")
	// ErrInvalidHost is returned when a host string cannot be normalized safely.
	ErrInvalidHost = errors.New("boringfail: invalid host")
	// ErrUnsupportedProxyScheme is returned for proxy schemes other than http, https, or socks5.
	ErrUnsupportedProxyScheme = errors.New("boringfail: unsupported proxy scheme")
)

var (
	_ CA = (*BoringFailCA)(nil)
	_ CA = (*SwitchableCA)(nil)
)

// SwitchableCA wraps a standard CA and a BoringFailCA, allowing lock-free
// runtime switching between standard MITM certificate issuance and CVE-2026-114015
// (--boringfail) mode.
type SwitchableCA struct {
	standard   CA
	boringFail *BoringFailCA
	enabled    atomic.Bool
}

// NewSwitchableCA creates a SwitchableCA wrapping standard and boringFail.
// Both standard and boringFail must be non-nil.
func NewSwitchableCA(standard CA, boringFail *BoringFailCA) (*SwitchableCA, error) {
	if standard == nil {
		return nil, errors.New("boringfail: standard CA is nil")
	}
	if boringFail == nil {
		return nil, errors.New("boringfail: boringFail CA is nil")
	}
	return &SwitchableCA{
		standard:   standard,
		boringFail: boringFail,
	}, nil
}

// SetBoringFail enables or disables BoringFail mode atomically.
// Changes take effect immediately on the next GetCert call.
func (s *SwitchableCA) SetBoringFail(enabled bool) {
	s.enabled.Store(enabled)
}

// BoringFailEnabled reports whether BoringFail mode is currently active.
func (s *SwitchableCA) BoringFailEnabled() bool {
	return s.enabled.Load()
}

// Standard returns the underlying standard CA.
func (s *SwitchableCA) Standard() CA {
	return s.standard
}

// BoringFail returns the underlying BoringFailCA.
func (s *SwitchableCA) BoringFail() *BoringFailCA {
	return s.boringFail
}

// GetRootCA always returns the standard CA's root certificate.
func (s *SwitchableCA) GetRootCA() *x509.Certificate {
	if s.standard == nil {
		return nil
	}
	return s.standard.GetRootCA()
}

// GetCert routes certificate issuance to BoringFailCA when enabled, or standard
// CA otherwise. Empty commonName and upstream fetch failures fail closed.
func (s *SwitchableCA) GetCert(commonName string) (*tls.Certificate, error) {
	if strings.TrimSpace(commonName) == "" {
		return nil, ErrEmptyCommonName
	}
	if s.enabled.Load() {
		return s.boringFail.GetCert(commonName)
	}
	return s.standard.GetCert(commonName)
}

// BoringFailOptions configures a BoringFailCA instance.
type BoringFailOptions struct {
	// UpstreamFunc returns the active global egress proxy URL (nil means direct).
	UpstreamFunc func() *url.URL
	// UpstreamErrFunc returns the active egress proxy URL or an error. When set,
	// it takes precedence over UpstreamFunc and errors fail closed without direct dialing.
	UpstreamErrFunc func() (*url.URL, error)
	// FetchFunc overrides FetchGenuineChain when non-nil (useful for tests).
	FetchFunc func(ctx context.Context, host string, port int, upstream *url.URL) ([][]byte, error)
	// LeafKey overrides the generated ECDSA P-256 leaf signing key when non-nil.
	LeafKey *ecdsa.PrivateKey
	// ChainTTL sets the cache TTL for upstream genuine certificate chains (default 30m).
	ChainTTL time.Duration
	// LeafTTL sets the cache TTL for generated malformed leaf certificates (default 12h).
	LeafTTL time.Duration
	// FetchTimeout bounds each upstream chain fetch (default 12s).
	FetchTimeout time.Duration
	// MaxEntries caps cached entries per cache map (default 1024).
	MaxEntries int
}

type chainCacheKey struct {
	host     string
	port     int
	upstream string
}

type chainCacheEntry struct {
	chain     [][]byte
	expiresAt time.Time
}

type leafCacheEntry struct {
	malformedDER []byte
	parsedLeaf   *x509.Certificate
	expiresAt    time.Time
}

// BoringFailCA synthesizes TLS certificates pairing a validity-corrupted
// self-signed ECDSA P-256 leaf with the target host's genuine upstream public
// certificate chain (CVE-2026-114015 / mitmproxy#8731 compatibility mode).
type BoringFailCA struct {
	leafKey         *ecdsa.PrivateKey
	upstreamFunc    func() *url.URL
	upstreamErrFunc func() (*url.URL, error)
	fetchFunc       func(ctx context.Context, host string, port int, upstream *url.URL) ([][]byte, error)
	chainTTL        time.Duration
	leafTTL         time.Duration
	fetchTimeout    time.Duration
	maxEntries      int
	nowFunc         func() time.Time

	chainMu    sync.RWMutex
	chainCache map[chainCacheKey]chainCacheEntry
	chainSF    flightGroup[[][]byte]

	leafMu    sync.RWMutex
	leafCache map[string]leafCacheEntry
	leafSF    flightGroup[leafCacheEntry]
}

// NewBoringFailCA constructs a BoringFailCA with the given options.
func NewBoringFailCA(opts BoringFailOptions) (*BoringFailCA, error) {
	key := opts.LeafKey
	if key == nil {
		var err error
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, fmt.Errorf("boringfail: generate leaf key: %w", err)
		}
	} else if key.Curve != elliptic.P256() {
		return nil, errors.New("boringfail: leaf key must use ECDSA P-256")
	}

	chainTTL := opts.ChainTTL
	if chainTTL <= 0 {
		chainTTL = DefaultBoringFailChainTTL
	}
	leafTTL := opts.LeafTTL
	if leafTTL <= 0 {
		leafTTL = DefaultBoringFailLeafTTL
	}
	fetchTimeout := opts.FetchTimeout
	if fetchTimeout <= 0 {
		fetchTimeout = DefaultBoringFailFetchTimeout
	}
	maxEntries := opts.MaxEntries
	if maxEntries <= 0 {
		maxEntries = defaultBoringFailMaxEntries
	}
	fetchFn := opts.FetchFunc
	if fetchFn == nil {
		fetchFn = FetchGenuineChain
	}

	return &BoringFailCA{
		leafKey:         key,
		upstreamFunc:    opts.UpstreamFunc,
		upstreamErrFunc: opts.UpstreamErrFunc,
		fetchFunc:       fetchFn,
		chainTTL:        chainTTL,
		leafTTL:         leafTTL,
		fetchTimeout:    fetchTimeout,
		maxEntries:      maxEntries,
		nowFunc:         time.Now,
		chainCache:      make(map[chainCacheKey]chainCacheEntry),
		leafCache:       make(map[string]leafCacheEntry),
	}, nil
}

// GetRootCA returns nil because BoringFailCA issues self-signed malformed leaves
// rather than signing under a trusted root CA.
func (c *BoringFailCA) GetRootCA() *x509.Certificate {
	return nil
}

// ClearCache clears all cached genuine chains and malformed leaf certificates.
func (c *BoringFailCA) ClearCache() {
	c.chainMu.Lock()
	clear(c.chainCache)
	c.chainMu.Unlock()

	c.leafMu.Lock()
	clear(c.leafCache)
	c.leafMu.Unlock()
}

// GetCert returns a *tls.Certificate whose Certificate[0] is a validity-corrupted
// self-signed P-256 leaf, Certificate[1:] is the genuine upstream chain for
// commonName, PrivateKey is the P-256 key, and Leaf is the pre-corruption parsed
// *x509.Certificate so Go's crypto/tls server signs and transmits the chain
// without re-parsing Certificate[0].
func (c *BoringFailCA) GetCert(commonName string) (*tls.Certificate, error) {
	host, port, _, err := NormalizeHost(commonName)
	if err != nil {
		return nil, err
	}

	leaf, err := c.getOrBuildLeaf(host)
	if err != nil {
		return nil, err
	}

	var upstream *url.URL
	if c.upstreamErrFunc != nil {
		upstream, err = c.upstreamErrFunc()
		if err != nil {
			return nil, fmt.Errorf("boringfail: resolve upstream proxy: %w", err)
		}
	} else if c.upstreamFunc != nil {
		upstream = c.upstreamFunc()
	}

	chain, err := c.getOrFetchChain(host, port, upstream)
	if err != nil {
		return nil, err
	}

	certs := make([][]byte, 1+len(chain))
	certs[0] = bytes.Clone(leaf.malformedDER)
	for i, der := range chain {
		certs[i+1] = bytes.Clone(der)
	}

	return &tls.Certificate{
		Certificate: certs,
		PrivateKey:  c.leafKey,
		Leaf:        leaf.parsedLeaf,
	}, nil
}

func (c *BoringFailCA) getOrBuildLeaf(host string) (leafCacheEntry, error) {
	now := c.nowFunc()
	c.leafMu.RLock()
	if entry, ok := c.leafCache[host]; ok && now.Before(entry.expiresAt) {
		c.leafMu.RUnlock()
		return entry, nil
	}
	c.leafMu.RUnlock()

	return c.leafSF.Do(host, func() (leafCacheEntry, error) {
		now := c.nowFunc()
		c.leafMu.RLock()
		if entry, ok := c.leafCache[host]; ok && now.Before(entry.expiresAt) {
			c.leafMu.RUnlock()
			return entry, nil
		}
		c.leafMu.RUnlock()

		malformed, parsed, err := BuildMalformedLeaf(host, c.leafKey)
		if err != nil {
			return leafCacheEntry{}, err
		}
		entry := leafCacheEntry{
			malformedDER: malformed,
			parsedLeaf:   parsed,
			expiresAt:    c.nowFunc().Add(c.leafTTL),
		}

		c.leafMu.Lock()
		evictExpiredOrOldest(c.leafCache, c.maxEntries, c.nowFunc(), func(e leafCacheEntry) time.Time {
			return e.expiresAt
		})
		c.leafCache[host] = entry
		c.leafMu.Unlock()

		return entry, nil
	})
}

func (c *BoringFailCA) getOrFetchChain(host string, port int, upstream *url.URL) ([][]byte, error) {
	var upstreamStr string
	if upstream != nil {
		upstreamStr = upstream.String()
	}
	key := chainCacheKey{host: host, port: port, upstream: upstreamStr}

	now := c.nowFunc()
	c.chainMu.RLock()
	if entry, ok := c.chainCache[key]; ok && now.Before(entry.expiresAt) {
		c.chainMu.RUnlock()
		return entry.chain, nil
	}
	c.chainMu.RUnlock()

	sfKey := fmt.Sprintf("%s:%d|%s", host, port, upstreamStr)
	return c.chainSF.Do(sfKey, func() ([][]byte, error) {
		now := c.nowFunc()
		c.chainMu.RLock()
		if entry, ok := c.chainCache[key]; ok && now.Before(entry.expiresAt) {
			c.chainMu.RUnlock()
			return entry.chain, nil
		}
		c.chainMu.RUnlock()

		ctx, cancel := context.WithTimeout(context.Background(), c.fetchTimeout)
		defer cancel()

		chain, err := c.fetchFunc(ctx, host, port, upstream)
		if err != nil {
			return nil, err
		}
		if len(chain) == 0 {
			return nil, errors.New("boringfail: upstream returned empty certificate chain")
		}

		cloned := cloneDERChain(chain)
		c.chainMu.Lock()
		evictExpiredOrOldest(c.chainCache, c.maxEntries, c.nowFunc(), func(e chainCacheEntry) time.Time {
			return e.expiresAt
		})
		c.chainCache[key] = chainCacheEntry{
			chain:     cloned,
			expiresAt: c.nowFunc().Add(c.chainTTL),
		}
		c.chainMu.Unlock()

		return cloned, nil
	})
}

func evictExpiredOrOldest[K comparable, V any](m map[K]V, maxEntries int, now time.Time, expiry func(V) time.Time) {
	if len(m) < maxEntries {
		return
	}
	for k, v := range m {
		if !now.Before(expiry(v)) {
			delete(m, k)
		}
	}
	for len(m) >= maxEntries {
		var oldestKey K
		var oldestTime time.Time
		first := true
		for k, v := range m {
			exp := expiry(v)
			if first || exp.Before(oldestTime) {
				oldestKey = k
				oldestTime = exp
				first = false
			}
		}
		if first {
			break
		}
		delete(m, oldestKey)
	}
}

func cloneDERChain(in [][]byte) [][]byte {
	out := make([][]byte, len(in))
	for i, der := range in {
		out[i] = bytes.Clone(der)
	}
	return out
}

// NormalizeHost validates and normalizes a hostname, IP address, or host:port.
// Port defaults to 443 when omitted. IPv6 zones are stripped and addresses are
// returned in canonical compressed form without brackets.
func NormalizeHost(raw string) (host string, port int, isIP bool, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", 0, false, ErrEmptyCommonName
	}

	port = 443
	if h, p, splitErr := net.SplitHostPort(s); splitErr == nil {
		if p == "" {
			return "", 0, false, fmt.Errorf("%w: empty port in %q", ErrInvalidHost, raw)
		}
		parsedPort, pErr := strconv.Atoi(p)
		if pErr != nil || parsedPort < 1 || parsedPort > 65535 {
			return "", 0, false, fmt.Errorf("%w: invalid port %q", ErrInvalidHost, p)
		}
		s = h
		port = parsedPort
	}

	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		s = s[1 : len(s)-1]
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return "", 0, false, ErrEmptyCommonName
	}

	if addr, ipErr := netip.ParseAddr(s); ipErr == nil {
		return addr.WithZone("").String(), port, true, nil
	}

	s = strings.TrimSuffix(s, ".")
	if s == "" {
		return "", 0, false, ErrEmptyCommonName
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return "", 0, false, fmt.Errorf("%w: control or whitespace in %q", ErrInvalidHost, raw)
		}
		switch r {
		case '/', '\\', '@', '?', '#', '[', ']':
			return "", 0, false, fmt.Errorf("%w: unexpected character %q in %q", ErrInvalidHost, r, raw)
		}
	}
	return strings.ToLower(s), port, false, nil
}

// BuildMalformedLeaf generates a self-signed ECDSA P-256 leaf certificate for
// host, parses it into parsedLeaf before corruption, and then overwrites its
// Validity NotBefore and NotAfter time bytes via CorruptValidityTimes.
func BuildMalformedLeaf(host string, key *ecdsa.PrivateKey) (malformedDER []byte, parsedLeaf *x509.Certificate, err error) {
	if key == nil {
		return nil, nil, errors.New("boringfail: leaf private key is nil")
	}
	normHost, _, isIP, err := NormalizeHost(host)
	if err != nil {
		return nil, nil, err
	}

	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return nil, nil, fmt.Errorf("boringfail: generate serial: %w", err)
	}
	if serial.Sign() <= 0 {
		serial = big.NewInt(1)
	}

	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName: normHost,
		},
		NotBefore:             now.Add(-24 * time.Hour),
		NotAfter:              now.Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  false,
		SignatureAlgorithm:    x509.ECDSAWithSHA256,
	}

	if isIP {
		ip := net.ParseIP(normHost)
		if ip == nil {
			return nil, nil, fmt.Errorf("%w: failed to parse IP %q", ErrInvalidHost, normHost)
		}
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{normHost}
	}

	rawDER, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, nil, fmt.Errorf("boringfail: create leaf certificate: %w", err)
	}
	parsedLeaf, err = x509.ParseCertificate(rawDER)
	if err != nil {
		return nil, nil, fmt.Errorf("boringfail: parse generated leaf: %w", err)
	}
	malformedDER, err = CorruptValidityTimes(rawDER)
	if err != nil {
		return nil, nil, fmt.Errorf("boringfail: corrupt leaf validity: %w", err)
	}
	return malformedDER, parsedLeaf, nil
}

type tlvSpan struct {
	tag          byte
	start        int
	contentStart int
	contentEnd   int
}

// CorruptValidityTimes mutates a DER-encoded X.509 certificate copy by
// overwriting the content octets of Validity.notBefore and Validity.notAfter
// (UTCTime 0x17 or GeneralizedTime 0x18) with 'X' (0x58), keeping all TLV
// lengths unchanged and without re-signing.
func CorruptValidityTimes(der []byte) ([]byte, error) {
	if len(der) == 0 {
		return nil, errors.New("boringfail: empty DER certificate")
	}
	out := bytes.Clone(der)

	outer, err := readTLV(out, 0, len(out))
	if err != nil {
		return nil, fmt.Errorf("boringfail: parse outer certificate TLV: %w", err)
	}
	if outer.tag != 0x30 {
		return nil, fmt.Errorf("boringfail: expected outer SEQUENCE (0x30), got 0x%02x", outer.tag)
	}
	if outer.contentEnd != len(out) {
		return nil, fmt.Errorf("boringfail: trailing bytes after outer SEQUENCE (%d != %d)", outer.contentEnd, len(out))
	}

	tbs, err := readTLV(out, outer.contentStart, outer.contentEnd)
	if err != nil {
		return nil, fmt.Errorf("boringfail: parse TBSCertificate TLV: %w", err)
	}
	if tbs.tag != 0x30 {
		return nil, fmt.Errorf("boringfail: expected TBSCertificate SEQUENCE (0x30), got 0x%02x", tbs.tag)
	}

	kids, err := parseTLVChildren(out, tbs.contentStart, tbs.contentEnd)
	if err != nil {
		return nil, fmt.Errorf("boringfail: parse TBSCertificate children: %w", err)
	}
	if len(kids) == 0 {
		return nil, errors.New("boringfail: TBSCertificate has no fields")
	}

	idx := 0
	if kids[0].tag == 0xA0 {
		idx = 1
	}
	if len(kids) <= idx+3 {
		return nil, errors.New("boringfail: TBSCertificate too short to contain Validity")
	}

	validity := kids[idx+3]
	if validity.tag != 0x30 {
		return nil, fmt.Errorf("boringfail: expected Validity SEQUENCE (0x30), got 0x%02x", validity.tag)
	}

	timeKids, err := parseTLVChildren(out, validity.contentStart, validity.contentEnd)
	if err != nil {
		return nil, fmt.Errorf("boringfail: parse Validity children: %w", err)
	}
	if len(timeKids) < 2 {
		return nil, fmt.Errorf("boringfail: Validity expected at least 2 time fields, got %d", len(timeKids))
	}

	for i := 0; i < 2; i++ {
		tk := timeKids[i]
		if tk.tag != 0x17 && tk.tag != 0x18 {
			return nil, fmt.Errorf("boringfail: Validity field %d expected UTCTime(0x17)/GeneralizedTime(0x18), got 0x%02x", i, tk.tag)
		}
		if tk.contentEnd <= tk.contentStart {
			return nil, fmt.Errorf("boringfail: Validity field %d has empty content", i)
		}
		for pos := tk.contentStart; pos < tk.contentEnd; pos++ {
			out[pos] = 'X'
		}
	}

	return out, nil
}

func parseTLVChildren(buf []byte, start, end int) ([]tlvSpan, error) {
	var children []tlvSpan
	off := start
	for off < end {
		sp, err := readTLV(buf, off, end)
		if err != nil {
			return nil, err
		}
		children = append(children, sp)
		off = sp.contentEnd
	}
	return children, nil
}

func readTLV(buf []byte, offset, limit int) (tlvSpan, error) {
	if offset < 0 || offset >= limit || limit > len(buf) {
		return tlvSpan{}, errors.New("asn1: offset out of bounds")
	}
	tag := buf[offset]
	if tag&0x1f == 0x1f {
		return tlvSpan{}, fmt.Errorf("asn1: unsupported high-tag-number 0x%02x", tag)
	}
	if offset+1 >= limit {
		return tlvSpan{}, errors.New("asn1: truncated length")
	}
	lenByte := buf[offset+1]
	var length int
	headerLen := 2
	switch {
	case lenByte < 0x80:
		length = int(lenByte)
	case lenByte == 0x80:
		return tlvSpan{}, errors.New("asn1: indefinite length not valid in DER")
	default:
		numOctets := int(lenByte & 0x7f)
		if numOctets < 1 || numOctets > 4 {
			return tlvSpan{}, fmt.Errorf("asn1: unsupported length octets %d", numOctets)
		}
		if offset+2+numOctets > limit {
			return tlvSpan{}, errors.New("asn1: truncated long length")
		}
		if buf[offset+2] == 0 {
			return tlvSpan{}, errors.New("asn1: non-minimal DER length")
		}
		for i := 0; i < numOctets; i++ {
			length = (length << 8) | int(buf[offset+2+i])
		}
		if length < 0x80 {
			return tlvSpan{}, errors.New("asn1: non-canonical long-form DER length")
		}
		headerLen += numOctets
	}

	contentStart := offset + headerLen
	if length < 0 || contentStart > limit || length > limit-contentStart {
		return tlvSpan{}, errors.New("asn1: TLV length exceeds bounds")
	}
	return tlvSpan{
		tag:          tag,
		start:        offset,
		contentStart: contentStart,
		contentEnd:   contentStart + length,
	}, nil
}

// FetchGenuineChain connects to host:port (defaulting to 443 when port <= 0),
// performs an InsecureSkipVerify TLS handshake, and returns the server's
// presented PeerCertificates as raw DER byte slices.
//
// When upstream is non-nil, the connection must traverse the specified proxy
// (http/https CONNECT or socks5); it never falls back to direct dialing.
func FetchGenuineChain(ctx context.Context, host string, port int, upstream *url.URL) ([][]byte, error) {
	normHost, parsedPort, isIP, err := NormalizeHost(host)
	if err != nil {
		return nil, err
	}
	if port <= 0 {
		port = parsedPort
	}
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("%w: invalid port %d", ErrInvalidHost, port)
	}

	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultBoringFailFetchTimeout)
		defer cancel()
	}

	targetAddr := net.JoinHostPort(normHost, strconv.Itoa(port))
	rawConn, err := dialTargetThroughUpstream(ctx, targetAddr, upstream)
	if err != nil {
		return nil, fmt.Errorf("boringfail: dial %s: %w", targetAddr, err)
	}
	defer rawConn.Close()

	tlsCfg := &tls.Config{
		InsecureSkipVerify: true,
	}
	if !isIP {
		tlsCfg.ServerName = normHost
	}

	tlsConn := tls.Client(rawConn, tlsCfg)
	defer tlsConn.Close()

	if err := tlsConn.HandshakeContext(ctx); err != nil {
		return nil, fmt.Errorf("boringfail: tls handshake with %s: %w", targetAddr, err)
	}

	state := tlsConn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		return nil, fmt.Errorf("boringfail: %s presented no certificates", targetAddr)
	}

	chain := make([][]byte, len(state.PeerCertificates))
	for i, c := range state.PeerCertificates {
		chain[i] = bytes.Clone(c.Raw)
	}
	return chain, nil
}

func dialTargetThroughUpstream(ctx context.Context, targetAddr string, upstream *url.URL) (net.Conn, error) {
	if upstream == nil {
		return (&net.Dialer{}).DialContext(ctx, "tcp", targetAddr)
	}

	switch upstream.Scheme {
	case "socks5":
		return dialViaSOCKS5(ctx, targetAddr, upstream)
	case "http", "https":
		return dialViaHTTPConnect(ctx, targetAddr, upstream)
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedProxyScheme, upstream.Scheme)
	}
}

func dialViaSOCKS5(ctx context.Context, targetAddr string, upstream *url.URL) (net.Conn, error) {
	var auth *proxy.Auth
	if upstream.User != nil {
		pass, _ := upstream.User.Password()
		auth = &proxy.Auth{
			User:     upstream.User.Username(),
			Password: pass,
		}
	}

	baseDialer := &net.Dialer{}
	if dl, ok := ctx.Deadline(); ok {
		baseDialer.Deadline = dl
	}

	dialer, err := proxy.SOCKS5("tcp", proxyHostPort(upstream), auth, baseDialer)
	if err != nil {
		return nil, fmt.Errorf("create socks5 dialer: %w", err)
	}

	if cd, ok := dialer.(proxy.ContextDialer); ok {
		return cd.DialContext(ctx, "tcp", targetAddr)
	}

	type dialResult struct {
		conn net.Conn
		err  error
	}
	ch := make(chan dialResult, 1)
	go func() {
		c, derr := dialer.Dial("tcp", targetAddr)
		ch <- dialResult{conn: c, err: derr}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		return res.conn, res.err
	}
}

func dialViaHTTPConnect(ctx context.Context, targetAddr string, upstream *url.URL) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", proxyHostPort(upstream))
	if err != nil {
		return nil, err
	}

	if upstream.Scheme == "https" {
		tlsConn := tls.Client(conn, &tls.Config{
			ServerName:         upstream.Hostname(),
			InsecureSkipVerify: true,
		})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			conn.Close()
			return nil, fmt.Errorf("https proxy handshake: %w", err)
		}
		conn = tlsConn
	}

	connectReq := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: targetAddr},
		Host:   targetAddr,
		Header: make(http.Header),
	}
	if upstream.User != nil {
		pass, _ := upstream.User.Password()
		creds := upstream.User.Username() + ":" + pass
		connectReq.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(creds)))
	}

	type connectResult struct {
		resp *http.Response
		br   *bufio.Reader
		err  error
	}
	ch := make(chan connectResult, 1)
	go func() {
		if wErr := connectReq.Write(conn); wErr != nil {
			ch <- connectResult{err: wErr}
			return
		}
		br := bufio.NewReader(conn)
		resp, rErr := http.ReadResponse(br, connectReq)
		ch <- connectResult{resp: resp, br: br, err: rErr}
	}()

	var res connectResult
	select {
	case <-ctx.Done():
		conn.Close()
		<-ch
		return nil, ctx.Err()
	case res = <-ch:
	}

	if res.err != nil {
		conn.Close()
		return nil, res.err
	}
	if res.resp.Body != nil {
		res.resp.Body.Close()
	}
	if res.resp.StatusCode != http.StatusOK {
		conn.Close()
		return nil, fmt.Errorf("http connect proxy status: %s", res.resp.Status)
	}
	if res.br.Buffered() > 0 {
		return &bufferedConn{Conn: conn, br: res.br}, nil
	}
	return conn, nil
}

func proxyHostPort(u *url.URL) string {
	if u.Port() != "" {
		return u.Host
	}
	switch u.Scheme {
	case "http":
		return net.JoinHostPort(u.Hostname(), "80")
	case "https":
		return net.JoinHostPort(u.Hostname(), "443")
	case "socks5":
		return net.JoinHostPort(u.Hostname(), "1080")
	default:
		return u.Host
	}
}

type bufferedConn struct {
	net.Conn
	br *bufio.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) {
	if b.br != nil {
		if b.br.Buffered() > 0 {
			return b.br.Read(p)
		}
		b.br = nil
	}
	return b.Conn.Read(p)
}

type flightGroup[V any] struct {
	mu    sync.Mutex
	calls map[string]*flightCall[V]
}

type flightCall[V any] struct {
	wg  sync.WaitGroup
	val V
	err error
}

func (g *flightGroup[V]) Do(key string, fn func() (V, error)) (V, error) {
	g.mu.Lock()
	if g.calls == nil {
		g.calls = make(map[string]*flightCall[V])
	}
	if c, ok := g.calls[key]; ok {
		g.mu.Unlock()
		c.wg.Wait()
		return c.val, c.err
	}
	c := &flightCall[V]{}
	c.wg.Add(1)
	g.calls[key] = c
	g.mu.Unlock()

	func() {
		defer func() {
			if r := recover(); r != nil {
				c.err = fmt.Errorf("boringfail: singleflight panic: %v", r)
			}
			g.mu.Lock()
			delete(g.calls, key)
			g.mu.Unlock()
			c.wg.Done()
		}()
		c.val, c.err = fn()
	}()

	return c.val, c.err
}

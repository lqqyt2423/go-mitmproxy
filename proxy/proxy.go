package proxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/url"
	"sync"

	"github.com/lqqyt2423/go-mitmproxy/cert"
	"github.com/lqqyt2423/go-mitmproxy/internal/helper"
	log "github.com/sirupsen/logrus"
)

type Options struct {
	Debug             int
	Addr              string
	StreamLargeBodies int64 // 当请求或响应体大于此字节时，转为 stream 模式
	SslInsecure       bool
	CaRootPath        string
	NewCaFunc         func() (cert.CA, error) //创建 Ca 的函数
	Upstream          string
	LogFilePath       string // Path to write logs to file
	// CustomCA: if non-nil, use this CA instead of SelfSignCA.
	// Enables loading an existing intermediate CA (RSA or EC) from PEM files.
	CustomCA cert.CA
	// BoringFail enables CVE-2026-114015 compatibility mode on startup
	// (malformed self-signed leaf + genuine upstream certificate chain).
	BoringFail bool
	// BoringFailUpstream resolves the active upstream proxy URL when fetching
	// genuine chains in BoringFail mode (nil falls back to Proxy.SetUpstreamProxy
	// and Options.Upstream).
	BoringFailUpstream func() *url.URL
}

type Proxy struct {
	Opts    *Options
	Version string
	Addons  []Addon

	entry            *entry
	attacker         *attacker
	webSocketHandler *webSocketHandler
	shouldIntercept  func(req *http.Request) bool              // req is received by proxy.server
	upstreamProxyMu  sync.RWMutex
	upstreamProxy    func(req *http.Request) (*url.URL, error) // req is received by proxy.server, not client request
	authProxy        func(res http.ResponseWriter, req *http.Request) (bool, error)
}

// proxy.server req context key
var proxyReqCtxKey = new(struct{})

// Version is the release version of the proxy library.
var Version = "1.9.4"

func NewProxy(opts *Options) (*Proxy, error) {
	if opts.StreamLargeBodies <= 0 {
		opts.StreamLargeBodies = 1024 * 1024 * 5 // default: 5mb
	}

	proxy := &Proxy{
		Opts:    opts,
		Version: Version,
		Addons:  make([]Addon, 0),
	}

	proxy.entry = newEntry(proxy)

	attacker, err := newAttacker(proxy)
	if err != nil {
		return nil, err
	}
	proxy.attacker = attacker

	proxy.webSocketHandler = newWebSocketHandler(proxy)

	return proxy, nil
}

func (proxy *Proxy) AddAddon(addon Addon) {
	proxy.Addons = append(proxy.Addons, addon)
}

func (proxy *Proxy) Start() error {
	go func() {
		if err := proxy.attacker.start(); err != nil {
			log.Error(err)
		}
	}()
	return proxy.entry.start()
}

func (proxy *Proxy) Close() error {
	return proxy.entry.close()
}

func (proxy *Proxy) Shutdown(ctx context.Context) error {
	return proxy.entry.shutdown(ctx)
}

func (proxy *Proxy) GetCertificate() x509.Certificate {
	return *proxy.attacker.ca.GetRootCA()
}

func (proxy *Proxy) GetCertificateByCN(commonName string) (*tls.Certificate, error) {
	return proxy.attacker.ca.GetCert(commonName)
}

func (proxy *Proxy) SetBoringFail(enabled bool) {
	if proxy == nil || proxy.attacker == nil {
		return
	}
	if sw, ok := proxy.attacker.ca.(*cert.SwitchableCA); ok {
		sw.SetBoringFail(enabled)
	}
}

func (proxy *Proxy) BoringFailEnabled() bool {
	if proxy == nil || proxy.attacker == nil {
		return false
	}
	if sw, ok := proxy.attacker.ca.(*cert.SwitchableCA); ok {
		return sw.BoringFailEnabled()
	}
	return false
}

func (proxy *Proxy) SetShouldInterceptRule(rule func(req *http.Request) bool) {
	proxy.shouldIntercept = rule
}

func (proxy *Proxy) SetUpstreamProxy(fn func(req *http.Request) (*url.URL, error)) {
	proxy.upstreamProxyMu.Lock()
	proxy.upstreamProxy = fn
	proxy.upstreamProxyMu.Unlock()
}

func (proxy *Proxy) realUpstreamProxy() func(*http.Request) (*url.URL, error) {
	return func(cReq *http.Request) (*url.URL, error) {
		req := cReq.Context().Value(proxyReqCtxKey).(*http.Request)
		return proxy.getUpstreamProxyUrl(req)
	}
}

func (proxy *Proxy) getUpstreamProxyUrl(req *http.Request) (*url.URL, error) {
	proxy.upstreamProxyMu.RLock()
	upstreamFn := proxy.upstreamProxy
	proxy.upstreamProxyMu.RUnlock()
	if upstreamFn != nil {
		return upstreamFn(req)
	}
	if len(proxy.Opts.Upstream) > 0 {
		return url.Parse(proxy.Opts.Upstream)
	}
	cReq := &http.Request{URL: &url.URL{Scheme: "https", Host: req.Host}}
	return http.ProxyFromEnvironment(cReq)
}

func (proxy *Proxy) resolveBoringFailUpstream() (*url.URL, error) {
	if proxy.Opts != nil && proxy.Opts.BoringFailUpstream != nil {
		return proxy.Opts.BoringFailUpstream(), nil
	}
	proxy.upstreamProxyMu.RLock()
	upstreamFn := proxy.upstreamProxy
	proxy.upstreamProxyMu.RUnlock()
	if upstreamFn != nil {
		return upstreamFn(&http.Request{URL: &url.URL{Scheme: "https"}})
	}
	if proxy.Opts != nil && len(proxy.Opts.Upstream) > 0 {
		return url.Parse(proxy.Opts.Upstream)
	}
	return nil, nil
}

func (proxy *Proxy) getUpstreamConn(ctx context.Context, req *http.Request) (net.Conn, error) {
	proxyUrl, err := proxy.getUpstreamProxyUrl(req)
	if err != nil {
		return nil, err
	}
	var conn net.Conn
	address := helper.CanonicalAddr(req.URL)
	if proxyUrl != nil {
		conn, err = helper.GetProxyConn(ctx, proxyUrl, address, proxy.Opts.SslInsecure)
	} else {
		conn, err = (&net.Dialer{}).DialContext(ctx, "tcp", address)
	}
	return conn, err
}

func (proxy *Proxy) SetAuthProxy(fn func(res http.ResponseWriter, req *http.Request) (bool, error)) {
	proxy.authProxy = fn
}

package proxy

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"sync"
	"sync/atomic"

	uuid "github.com/google/uuid"
)

// client connection
type ClientConn struct {
	Id                 uuid.UUID
	Conn               net.Conn
	Tls                bool
	NegotiatedProtocol string
	UpstreamCert       bool // Connect to upstream server to look up certificate details. Default: True
	clientHello        *tls.ClientHelloInfo
	headerCase         *headerCaseRecorder // captures original request header name casing
}

func newClientConn(c net.Conn) *ClientConn {
	return &ClientConn{
		Id:           uuid.New(),
		Conn:         c,
		Tls:          false,
		UpstreamCert: true,
	}
}

func (c *ClientConn) MarshalJSON() ([]byte, error) {
	m := make(map[string]interface{})
	m["id"] = c.Id
	m["tls"] = c.Tls
	m["address"] = c.Conn.RemoteAddr().String()
	return json.Marshal(m)
}

// server connection
type ServerConn struct {
	Id      uuid.UUID
	Address string
	Conn    net.Conn

	client   *http.Client
	tlsConn  *tls.Conn
	tlsState *tls.ConnectionState
}

func newServerConn() *ServerConn {
	return &ServerConn{
		Id: uuid.New(),
	}
}

func (c *ServerConn) MarshalJSON() ([]byte, error) {
	m := make(map[string]interface{})
	m["id"] = c.Id
	m["address"] = c.Address
	peername := ""
	if c.Conn != nil {
		peername = c.Conn.RemoteAddr().String()
	}
	m["peername"] = peername
	return json.Marshal(m)
}

func (c *ServerConn) TlsState() *tls.ConnectionState {
	return c.tlsState
}

// connection context ctx key
var connContextKey = new(struct{})

// connection context
type ConnContext struct {
	ClientConn *ClientConn   `json:"clientConn"`
	ServerConn *ServerConn   `json:"serverConn"`
	Intercept  bool          `json:"intercept"` // Indicates whether to parse HTTPS
	FlowCount  atomic.Uint32 `json:"-"`         // Number of HTTP requests made on the same connection

	proxy              *Proxy
	reqMu              sync.Mutex
	closeAfterResponse bool                        // after http response, http server will close the connection
	inflight           int                         // requests being handled by attacker on this connection
	serverClosed       bool                        // upstream conn closed while a request was in flight
	dialFn             func(context.Context) error // when begin request, if there no ServerConn, use this func to dial
}

func (connCtx *ConnContext) beginRequest() {
	connCtx.reqMu.Lock()
	connCtx.inflight++
	connCtx.reqMu.Unlock()
}

func (connCtx *ConnContext) endRequest() {
	connCtx.reqMu.Lock()
	connCtx.inflight--
	connCtx.reqMu.Unlock()
}

func (connCtx *ConnContext) closeClientAfterResponse(targetClose bool) bool {
	connCtx.reqMu.Lock()
	defer connCtx.reqMu.Unlock()
	if targetClose || connCtx.serverClosed {
		connCtx.closeAfterResponse = true
	}
	return connCtx.closeAfterResponse
}

func (connCtx *ConnContext) serverConnClosed() bool {
	connCtx.reqMu.Lock()
	defer connCtx.reqMu.Unlock()
	if connCtx.inflight > 0 {
		connCtx.serverClosed = true
		return false
	}
	return !connCtx.closeAfterResponse
}

func (connCtx *ConnContext) upstreamClosedDuringRequest() bool {
	connCtx.reqMu.Lock()
	defer connCtx.reqMu.Unlock()
	return connCtx.serverClosed
}

func newConnContext(c net.Conn, proxy *Proxy) *ConnContext {
	clientConn := newClientConn(c)
	return &ConnContext{
		ClientConn: clientConn,
		proxy:      proxy,
	}
}

func (connCtx *ConnContext) Id() uuid.UUID {
	return connCtx.ClientConn.Id
}

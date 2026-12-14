package proxy

import (
	"io"
	"net/http"
	"time"

	log "github.com/sirupsen/logrus"
)

type Addon interface {
	// A client has connected to mitmproxy. Note that a connection can correspond to multiple HTTP requests.
	ClientConnected(*ClientConn)

	// A client connection has been closed (either by us or the client).
	ClientDisconnected(*ClientConn)

	// Mitmproxy has connected to a server.
	ServerConnected(*ConnContext)

	// A server connection has been closed (either by us or the server).
	ServerDisconnected(*ConnContext)

	// The TLS handshake with the server has been completed successfully.
	TlsEstablishedServer(*ConnContext)

	// HTTP request headers were successfully read. At this point, the body is empty.
	Requestheaders(*Flow)

	// The full HTTP request has been read.
	Request(*Flow)

	// HTTP response headers were successfully read. At this point, the body is empty.
	Responseheaders(*Flow)

	// The full HTTP response has been read.
	Response(*Flow)

	// Stream request body modifier
	StreamRequestModifier(*Flow, io.Reader) io.Reader

	// Stream response body modifier
	StreamResponseModifier(*Flow, io.Reader) io.Reader

	// onAccessProxyServer
	AccessProxyServer(req *http.Request, res http.ResponseWriter)

	WebSocketStart(*Flow)
	// Each WebSocket message, after it is recorded and after any
	// WebSocketMessageModifier has changed it; it is the last entry in
	// f.WebSocket.Messages. Hooks for the two directions of a connection run
	// one at a time, so a slow hook delays messages in both directions.
	WebSocketMessage(*Flow)
	// When the WebSocket connection has ended. Both directions have stopped,
	// so f.WebSocket.Messages holds every message the connection recorded.
	WebSocketEnd(*Flow)

	// Server-Sent Events hooks
	// SSE stream started (detected text/event-stream content type)
	SSEStart(*Flow)
	// Each SSE event received (access via f.SSE.Events[len(f.SSE.Events)-1])
	SSEMessage(*Flow)
	// SSE stream ended
	SSEEnd(*Flow)

	// HTTP request failed with error
	RequestError(*Flow, error)

	// HTTP CONNECT request failed with error
	HTTPConnectError(*Flow, error)
}

// WebSocketMessageModifier is an optional interface an Addon can implement to
// rewrite or drop a WebSocket message before it is forwarded. For each
// message, the relay first runs RewriteWebSocketMessage on every addon that
// implements it, in addon order, and then runs the WebSocketMessage hooks.
//
// The message passed is the one recorded in f.WebSocket.Messages. Assign a
// new Content (of any length) to change what is forwarded, or call Drop to
// stop it being forwarded. The message type cannot be changed. Each modifier
// sees the changes made by the ones before it, and the WebSocketMessage hooks
// see the final result. Changes made in a WebSocketMessage hook are not
// forwarded.
//
// Hooks for the two directions of a connection run one at a time, so a slow
// modifier delays messages in both directions.
type WebSocketMessageModifier interface {
	RewriteWebSocketMessage(*Flow, *WebSocketMessage)
}

// BaseAddon do nothing
type BaseAddon struct{}

func (addon *BaseAddon) ClientConnected(*ClientConn)                                  {}
func (addon *BaseAddon) ClientDisconnected(*ClientConn)                               {}
func (addon *BaseAddon) ServerConnected(*ConnContext)                                 {}
func (addon *BaseAddon) ServerDisconnected(*ConnContext)                              {}
func (addon *BaseAddon) TlsEstablishedServer(*ConnContext)                            {}
func (addon *BaseAddon) Requestheaders(*Flow)                                         {}
func (addon *BaseAddon) Request(*Flow)                                                {}
func (addon *BaseAddon) Responseheaders(*Flow)                                        {}
func (addon *BaseAddon) Response(*Flow)                                               {}
func (addon *BaseAddon) StreamRequestModifier(f *Flow, in io.Reader) io.Reader        { return in }
func (addon *BaseAddon) StreamResponseModifier(f *Flow, in io.Reader) io.Reader       { return in }
func (addon *BaseAddon) AccessProxyServer(req *http.Request, res http.ResponseWriter) {}
func (addon *BaseAddon) WebSocketStart(*Flow)                                         {}
func (addon *BaseAddon) WebSocketMessage(*Flow)                                       {}
func (addon *BaseAddon) WebSocketEnd(*Flow)                                           {}
func (addon *BaseAddon) SSEStart(*Flow)    {}
func (addon *BaseAddon) SSEMessage(*Flow)  {}
func (addon *BaseAddon) SSEEnd(*Flow)      {}
func (addon *BaseAddon) RequestError(*Flow, error)                                    {}
func (addon *BaseAddon) HTTPConnectError(*Flow, error)                                {}

// LogAddon log connection and flow
type LogAddon struct {
	BaseAddon
}

func (addon *LogAddon) ClientConnected(client *ClientConn) {
	log.Infof("%v client connect\n", client.Conn.RemoteAddr())
}

func (addon *LogAddon) ClientDisconnected(client *ClientConn) {
	log.Infof("%v client disconnect\n", client.Conn.RemoteAddr())
}

func (addon *LogAddon) ServerConnected(connCtx *ConnContext) {
	log.Infof("%v server connect %v (%v->%v)\n", connCtx.ClientConn.Conn.RemoteAddr(), connCtx.ServerConn.Address, connCtx.ServerConn.Conn.LocalAddr(), connCtx.ServerConn.Conn.RemoteAddr())
}

func (addon *LogAddon) ServerDisconnected(connCtx *ConnContext) {
	log.Infof("%v server disconnect %v (%v->%v) - %v\n", connCtx.ClientConn.Conn.RemoteAddr(), connCtx.ServerConn.Address, connCtx.ServerConn.Conn.LocalAddr(), connCtx.ServerConn.Conn.RemoteAddr(), connCtx.FlowCount.Load())
}

func (addon *LogAddon) Requestheaders(f *Flow) {
	log.Debugf("%v Requestheaders %v %v\n", f.ConnContext.ClientConn.Conn.RemoteAddr(), f.Request.Method, f.Request.URL.String())
}

func (addon *LogAddon) Response(f *Flow) {
	var StatusCode int
	if f.Response != nil {
		StatusCode = f.Response.StatusCode
	}
	var contentLen int
	if f.Response != nil && f.Response.Body != nil {
		contentLen = len(f.Response.Body)
	}
	log.Infof("%v %v %v %v %v - %v ms\n", f.ConnContext.ClientConn.Conn.RemoteAddr(), f.Request.Method, f.Request.URL.String(), StatusCode, contentLen, time.Since(f.StartTime).Milliseconds())
}

func (addon *LogAddon) RequestError(f *Flow, err error) {
	var StatusCode int
	if f.Response != nil {
		StatusCode = f.Response.StatusCode
	}
	log.Errorf("%v %v %v %v - ERROR: %v - %v ms\n", f.ConnContext.ClientConn.Conn.RemoteAddr(), f.Request.Method, f.Request.URL.String(), StatusCode, err, time.Since(f.StartTime).Milliseconds())
}

func (addon *LogAddon) HTTPConnectError(f *Flow, err error) {
	log.Errorf("%v CONNECT ERROR %v - %v\n", f.ConnContext.ClientConn.Conn.RemoteAddr(), f.Request.URL.Host, err)
}

// WebSocketStart 记录 WebSocket 连接建立
func (addon *LogAddon) WebSocketStart(f *Flow) {
	log.Infof("%v WebSocket START %s - %s\n",
		f.ConnContext.ClientConn.Conn.RemoteAddr(),
		f.Request.URL.String(),
		f.ConnContext.ServerConn.Address)
}

// WebSocketMessage 记录 WebSocket 消息
func (addon *LogAddon) WebSocketMessage(f *Flow) {
	lastMsg := f.WebSocket.Messages[len(f.WebSocket.Messages)-1]
	direction := "C->S"
	if !lastMsg.FromClient {
		direction = "S->C"
	}
	msgType := "TEXT"
	if lastMsg.Type == 2 {
		msgType = "BINARY"
	}

	// 只记录消息长度，不记录内容
	log.Infof("%v WebSocket MSG %s %s [%s] len=%d\n",
		f.ConnContext.ClientConn.Conn.RemoteAddr(),
		f.Request.URL.String(),
		direction,
		msgType,
		len(lastMsg.Content))
}

// WebSocketEnd 记录 WebSocket 连接结束
func (addon *LogAddon) WebSocketEnd(f *Flow) {
	log.Infof("%v WebSocket END %s - %d messages\n",
		f.ConnContext.ClientConn.Conn.RemoteAddr(),
		f.Request.URL.String(),
		len(f.WebSocket.Messages))
}

// SSEStart 记录 SSE 流开始
func (addon *LogAddon) SSEStart(f *Flow) {
	log.Infof("%v SSE START %s - %s\n",
		f.ConnContext.ClientConn.Conn.RemoteAddr(),
		f.Request.URL.String(),
		f.ConnContext.ServerConn.Address)
}

// SSEMessage 记录 SSE 事件
func (addon *LogAddon) SSEMessage(f *Flow) {
	// 获取最新的 SSE 事件
	events := f.SSE.Events
	if len(events) == 0 {
		return
	}
	event := events[len(events)-1]

	// 只记录事件长度，不记录内容
	log.Infof("%v SSE EVENT %s [%s] id=%s data_len=%d\n",
		f.ConnContext.ClientConn.Conn.RemoteAddr(),
		f.Request.URL.String(),
		event.Event,
		event.ID,
		len(event.Data))
}

// SSEEnd 记录 SSE 流结束
func (addon *LogAddon) SSEEnd(f *Flow) {
	var StatusCode int
	if f.Response != nil {
		StatusCode = f.Response.StatusCode
	}
	eventCount := 0
	if f.SSE != nil {
		eventCount = len(f.SSE.Events)
	}

	// 记录格式与 Response 保持一致，但标注为 SSE
	log.Infof("%v %v %v %v %d [SSE] - %v ms\n",
		f.ConnContext.ClientConn.Conn.RemoteAddr(),
		f.Request.Method,
		f.Request.URL.String(),
		StatusCode,
		eventCount,
		time.Since(f.StartTime).Milliseconds())
}


type UpstreamCertAddon struct {
	BaseAddon
	UpstreamCert bool // Connect to upstream server to look up certificate details.
}

func NewUpstreamCertAddon(upstreamCert bool) *UpstreamCertAddon {
	return &UpstreamCertAddon{UpstreamCert: upstreamCert}
}

func (addon *UpstreamCertAddon) ClientConnected(conn *ClientConn) {
	conn.UpstreamCert = addon.UpstreamCert
}

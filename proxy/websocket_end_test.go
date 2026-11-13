package proxy

import (
	"net"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	log "github.com/sirupsen/logrus"
)

// endAddon records how many messages the flow held when WebSocketEnd ran,
// and whether any WebSocketMessage hook was still running when it ran or
// started after it. Once closing is closed, a hook for a server message waits
// for WebSocketEnd (or 100ms), so the server -> client direction is in the
// middle of a hook when the client's close message arrives.
type endAddon struct {
	BaseAddon
	closing   chan struct{}
	ended     chan struct{}
	endedFlag atomic.Bool
	running   atomic.Int32
	hooks     atomic.Int64
	late      atomic.Bool
	flow      *Flow
	count     int
}

func (a *endAddon) WebSocketMessage(f *Flow) {
	a.running.Add(1)
	defer a.running.Add(-1)
	a.hooks.Add(1)
	if a.endedFlag.Load() {
		a.late.Store(true)
	}
	if f.WebSocket.Messages[len(f.WebSocket.Messages)-1].FromClient {
		return
	}
	select {
	case <-a.closing:
		select {
		case <-a.ended:
		case <-time.After(100 * time.Millisecond):
		}
	default:
	}
}

func (a *endAddon) WebSocketEnd(f *Flow) {
	if a.running.Load() > 0 {
		a.late.Store(true)
	}
	a.flow = f
	a.count = len(f.WebSocket.Messages)
	a.endedFlag.Store(true)
	close(a.ended)
}

func startEndTestProxy(t *testing.T, a Addon) *websocket.Dialer {
	t.Helper()
	proxy, err := NewProxy(&Options{})
	if err != nil {
		t.Fatal(err)
	}
	proxy.AddAddon(a)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go proxy.Serve(ln)
	t.Cleanup(func() { proxy.Close() })
	proxyURL := &url.URL{Scheme: "http", Host: ln.Addr().String()}
	return &websocket.Dialer{Proxy: http.ProxyURL(proxyURL), HandshakeTimeout: 5 * time.Second}
}

func waitForEnd(t *testing.T, a *endAddon, timeout time.Duration) {
	t.Helper()
	select {
	case <-a.ended:
	case <-time.After(timeout):
		t.Fatalf("WebSocketEnd did not run within %v", timeout)
	}
}

// TestWebSocketEndSeesEveryMessage has the server send continuously and the
// client send a few messages, then has the client send a close message while
// it keeps reading. That stops the
// client -> server direction while the server -> client direction is still
// relaying. WebSocketEnd must run only after both directions have stopped, so
// no message hook may be running during or after it, and the list it sees is
// final.
func TestWebSocketEndSeesEveryMessage(t *testing.T) {
	log.SetLevel(log.ErrorLevel)

	wsServer := testWebSocketServer(t, func(conn *websocket.Conn) {
		defer conn.Close()
		go func() {
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}()
		for {
			if err := conn.WriteMessage(websocket.TextMessage, []byte("server message")); err != nil {
				return
			}
		}
	})
	defer wsServer.Close()
	wsURL, err := url.Parse(wsServer.URL)
	if err != nil {
		t.Fatal(err)
	}

	end := &endAddon{closing: make(chan struct{}), ended: make(chan struct{})}
	dialer := startEndTestProxy(t, end)
	conn, _, err := dialer.Dial("ws://"+wsURL.Host+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}

	var reader sync.WaitGroup
	reader.Add(1)
	go func() {
		defer reader.Done()
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()
	for i := 0; i < 20; i++ {
		if err := conn.WriteMessage(websocket.TextMessage, []byte("client message")); err != nil {
			t.Fatal(err)
		}
	}

	time.Sleep(200 * time.Millisecond)
	close(end.closing)
	if err := conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "")); err != nil {
		t.Fatal(err)
	}

	waitForEnd(t, end, 10*time.Second)
	// Give the relay time to record anything it was still handling.
	time.Sleep(200 * time.Millisecond)
	conn.Close()
	reader.Wait()
	if end.late.Load() {
		t.Fatal("a WebSocketMessage hook was running during or after WebSocketEnd")
	}
	if got := len(end.flow.WebSocket.Messages); got != end.count {
		t.Fatalf("WebSocketEnd saw %d messages, but the flow ended up with %d", end.count, got)
	}
}

// TestWebSocketEndWhenPeerStopsReading fills the connection to a client that
// stops reading, then has the client send a close message. The proxy's
// server -> client direction is then stuck writing to the client. WebSocketEnd
// must still run, after webSocketEndWait.
func TestWebSocketEndWhenPeerStopsReading(t *testing.T) {
	log.SetLevel(log.ErrorLevel)
	defer func(d time.Duration) { webSocketEndWait = d }(webSocketEndWait)
	webSocketEndWait = 200 * time.Millisecond

	big := make([]byte, 1<<20)
	wsServer := testWebSocketServer(t, func(conn *websocket.Conn) {
		defer conn.Close()
		go func() {
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}()
		for {
			if err := conn.WriteMessage(websocket.BinaryMessage, big); err != nil {
				return
			}
		}
	})
	defer wsServer.Close()
	wsURL, err := url.Parse(wsServer.URL)
	if err != nil {
		t.Fatal(err)
	}

	end := &endAddon{ended: make(chan struct{})}
	dialer := startEndTestProxy(t, end)
	conn, _, err := dialer.Dial("ws://"+wsURL.Host+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	// Never read, so the buffers toward the client fill and the proxy's
	// write to the client blocks. Hooks run before each message is
	// forwarded, so once they stop running, that write is stuck. Then end
	// the client -> server direction.
	deadline := time.Now().Add(5 * time.Second)
	for last := int64(-1); ; {
		time.Sleep(200 * time.Millisecond)
		n := end.hooks.Load()
		if n > 0 && n == last {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the proxy kept forwarding to a client that does not read")
		}
		last = n
	}
	if err := conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "")); err != nil {
		t.Fatal(err)
	}

	waitForEnd(t, end, 5*time.Second)
}

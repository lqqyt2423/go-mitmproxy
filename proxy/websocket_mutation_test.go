package proxy

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	log "github.com/sirupsen/logrus"
)

// dialMutationTest starts a WebSocket server that runs handler and a proxy
// with the given addons, then connects a client to the server through the
// proxy.
func dialMutationTest(t *testing.T, handler func(*websocket.Conn), addons ...Addon) *websocket.Conn {
	t.Helper()
	log.SetLevel(log.ErrorLevel)

	wsServer := testWebSocketServer(t, handler)
	t.Cleanup(wsServer.Close)
	wsURL, err := url.Parse(wsServer.URL)
	if err != nil {
		t.Fatal(err)
	}

	proxy, err := NewProxy(&Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addons {
		proxy.AddAddon(a)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go proxy.Serve(ln)
	t.Cleanup(func() { proxy.Close() })

	proxyURL := &url.URL{Scheme: "http", Host: ln.Addr().String()}
	dialer := &websocket.Dialer{Proxy: http.ProxyURL(proxyURL), HandshakeTimeout: 5 * time.Second}
	conn, _, err := dialer.Dial("ws://"+wsURL.Host+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// readText reads the next message, failing the test if none arrives in time.
func readText(t *testing.T, conn *websocket.Conn) string {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, msg, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("no message received: %v", err)
	}
	return string(msg)
}

// expectNothing fails the test if another message arrives soon.
func expectNothing(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if _, msg, err := conn.ReadMessage(); err == nil {
		t.Fatalf("unexpected message %q", msg)
	}
}

// pushThenRead sends the given messages to the client, then reads from it
// until the connection closes.
func pushThenRead(payloads ...string) func(*websocket.Conn) {
	return func(conn *websocket.Conn) {
		defer conn.Close()
		for _, p := range payloads {
			if err := conn.WriteMessage(websocket.TextMessage, []byte(p)); err != nil {
				return
			}
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}
}

// rewriteAddon rewrites or drops messages in one direction.
type rewriteAddon struct {
	BaseAddon
	fromClient   bool
	rewrite      map[string]string // content -> replacement
	dropContains string            // drop messages that contain this
}

func (a *rewriteAddon) RewriteWebSocketMessage(f *Flow, msg *WebSocketMessage) {
	if msg.FromClient != a.fromClient {
		return
	}
	if a.dropContains != "" && strings.Contains(string(msg.Content), a.dropContains) {
		msg.Drop()
		return
	}
	if to, ok := a.rewrite[string(msg.Content)]; ok {
		msg.Content = []byte(to)
	}
}

// TestWebSocketRewriteClientMessage checks that the server receives a client
// message as a modifier rewrote it, whether the new content is longer,
// shorter or the same length. The echo server sends back what it received.
func TestWebSocketRewriteClientMessage(t *testing.T) {
	for _, tc := range []struct{ name, from, to string }{
		{"longer", "hello", "a much longer world"},
		{"same length", "foo", "bar"},
		{"shorter", "hello", "hi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := dialMutationTest(t, testEchoWebSocketHandler(t),
				&rewriteAddon{fromClient: true, rewrite: map[string]string{tc.from: tc.to}})
			if err := conn.WriteMessage(websocket.TextMessage, []byte(tc.from)); err != nil {
				t.Fatal(err)
			}
			if got := readText(t, conn); got != tc.to {
				t.Fatalf("server received %q, want %q", got, tc.to)
			}
		})
	}
}

// TestWebSocketDropClientMessage checks that a dropped client message never
// reaches the server, and that later messages still do.
func TestWebSocketDropClientMessage(t *testing.T) {
	conn := dialMutationTest(t, testEchoWebSocketHandler(t),
		&rewriteAddon{fromClient: true, dropContains: "SECRET"})
	for _, m := range []string{"SECRET payload", "normal"} {
		if err := conn.WriteMessage(websocket.TextMessage, []byte(m)); err != nil {
			t.Fatal(err)
		}
	}
	if got := readText(t, conn); got != "normal" {
		t.Fatalf("server received %q first, want %q", got, "normal")
	}
	expectNothing(t, conn)
}

// TestWebSocketRewriteAndDropServerMessages checks the same for messages from
// the server: one is dropped and the next is rewritten.
func TestWebSocketRewriteAndDropServerMessages(t *testing.T) {
	conn := dialMutationTest(t, pushThenRead("DROP_ME", "SERVER_SECRET"),
		&rewriteAddon{dropContains: "DROP_ME", rewrite: map[string]string{"SERVER_SECRET": "REDACTED"}})
	if got := readText(t, conn); got != "REDACTED" {
		t.Fatalf("client received %q, want %q", got, "REDACTED")
	}
	expectNothing(t, conn)
}

// prefixAddon prefixes the content of client messages.
type prefixAddon struct {
	BaseAddon
	prefix string
}

func (a *prefixAddon) RewriteWebSocketMessage(f *Flow, msg *WebSocketMessage) {
	if msg.FromClient {
		msg.Content = append([]byte(a.prefix), msg.Content...)
	}
}

// TestWebSocketModifiersRunInAddonOrder checks that each modifier sees the
// changes made by the modifiers added before it.
func TestWebSocketModifiersRunInAddonOrder(t *testing.T) {
	conn := dialMutationTest(t, testEchoWebSocketHandler(t),
		&rewriteAddon{fromClient: true, rewrite: map[string]string{"start": "A"}},
		&prefixAddon{prefix: "B:"})
	if err := conn.WriteMessage(websocket.TextMessage, []byte("start")); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, conn); got != "B:A" {
		t.Fatalf("server received %q, want %q", got, "B:A")
	}
}

// observedMessage is what a WebSocketMessage hook saw.
type observedMessage struct {
	content string
	dropped bool
}

// observerAddon records what its WebSocketMessage hook sees for each client
// message, and what the flow holds when it ends.
type observerAddon struct {
	BaseAddon
	mu       sync.Mutex
	observed []observedMessage
	ended    chan *Flow
}

func (a *observerAddon) WebSocketMessage(f *Flow) {
	last := f.WebSocket.Messages[len(f.WebSocket.Messages)-1]
	if !last.FromClient {
		return
	}
	a.mu.Lock()
	a.observed = append(a.observed, observedMessage{string(last.Content), last.IsDropped()})
	a.mu.Unlock()
}

func (a *observerAddon) WebSocketEnd(f *Flow) {
	a.ended <- f
}

// TestWebSocketObserversSeeModifiedMessages checks that WebSocketMessage hooks
// run after the modifiers, even for an addon added before the modifier, so
// that observers such as the web UI see the content that was forwarded, and
// see dropped messages as dropped. The recorded flow must agree.
func TestWebSocketObserversSeeModifiedMessages(t *testing.T) {
	observer := &observerAddon{ended: make(chan *Flow, 1)}
	conn := dialMutationTest(t, testEchoWebSocketHandler(t),
		observer,
		&rewriteAddon{fromClient: true, rewrite: map[string]string{"orig": "REWRITTEN"}, dropContains: "drop me"})
	for _, m := range []string{"drop me", "orig"} {
		if err := conn.WriteMessage(websocket.TextMessage, []byte(m)); err != nil {
			t.Fatal(err)
		}
	}
	if got := readText(t, conn); got != "REWRITTEN" {
		t.Fatalf("server received %q, want %q", got, "REWRITTEN")
	}
	conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))

	var f *Flow
	select {
	case f = <-observer.ended:
	case <-time.After(5 * time.Second):
		t.Fatal("WebSocketEnd did not run")
	}

	want := []observedMessage{{"drop me", true}, {"REWRITTEN", false}}
	observer.mu.Lock()
	observed := observer.observed
	observer.mu.Unlock()
	if len(observed) != len(want) || observed[0] != want[0] || observed[1] != want[1] {
		t.Fatalf("observer saw %v, want %v", observed, want)
	}
	var recorded []observedMessage
	for _, m := range f.WebSocket.Messages {
		if m.FromClient {
			recorded = append(recorded, observedMessage{string(m.Content), m.IsDropped()})
		}
	}
	if len(recorded) != len(want) || recorded[0] != want[0] || recorded[1] != want[1] {
		t.Fatalf("flow recorded %v, want %v", recorded, want)
	}
}

// hookChanger is not a modifier, but its WebSocketMessage hook reassigns the
// content of client messages and drops them.
type hookChanger struct {
	BaseAddon
}

func (*hookChanger) WebSocketMessage(f *Flow) {
	m := f.WebSocket.Messages[len(f.WebSocket.Messages)-1]
	if m.FromClient {
		m.Content = []byte("changed by a hook")
		m.Drop()
	}
}

// TestWebSocketHooksCannotChangeTraffic checks that only modifiers decide
// what is forwarded: changes a WebSocketMessage hook makes to the message
// are not.
func TestWebSocketHooksCannotChangeTraffic(t *testing.T) {
	conn := dialMutationTest(t, testEchoWebSocketHandler(t),
		&rewriteAddon{fromClient: true, rewrite: map[string]string{"orig": "modified"}},
		&hookChanger{})
	if err := conn.WriteMessage(websocket.TextMessage, []byte("orig")); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, conn); got != "modified" {
		t.Fatalf("server received %q, want %q", got, "modified")
	}
}

// echoAndPush echoes client messages and, at the same time, sends its own
// "SERVER_PUSH" messages, so both directions of the relay are busy at once.
func echoAndPush(conn *websocket.Conn) {
	defer conn.Close()
	var writeMu sync.Mutex
	write := func(mt int, data []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return conn.WriteMessage(mt, data)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			mt, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if err := write(mt, msg); err != nil {
				return
			}
		}
	}()
	for {
		select {
		case <-done:
			return
		default:
		}
		if err := write(websocket.TextMessage, []byte("SERVER_PUSH")); err != nil {
			return
		}
	}
}

// contentReader reads the content of every message in its WebSocketMessage
// hook, as LogAddon and the web UI do.
type contentReader struct {
	BaseAddon
}

func (*contentReader) WebSocketMessage(f *Flow) {
	_ = len(f.WebSocket.Messages[len(f.WebSocket.Messages)-1].Content)
}

// TestWebSocketModifierUnderLoadInBothDirections has both directions busy at
// once: the client sends 200 messages while the server sends its own nonstop.
// The modifier must rewrite exactly the client messages, so the client
// receives only "C:ping" and unchanged "SERVER_PUSH" messages. Run with -race,
// it also checks that a modifier changing Content does not race a hook for
// the other direction reading it.
func TestWebSocketModifierUnderLoadInBothDirections(t *testing.T) {
	conn := dialMutationTest(t, echoAndPush, &contentReader{}, &prefixAddon{prefix: "C:"})

	const n = 200
	go func() {
		for i := 0; i < n; i++ {
			if err := conn.WriteMessage(websocket.TextMessage, []byte("ping")); err != nil {
				return
			}
		}
	}()

	var gotClient, gotServer int
	deadline := time.Now().Add(10 * time.Second)
	for gotClient < n {
		if time.Now().After(deadline) {
			t.Fatalf("timed out with %d of %d client messages back", gotClient, n)
		}
		switch msg := readText(t, conn); msg {
		case "C:ping":
			gotClient++
		case "SERVER_PUSH":
			gotServer++
		default:
			t.Fatalf("unexpected message %q", msg)
		}
	}
	if gotServer == 0 {
		t.Fatal("no server messages arrived while the client messages were relayed")
	}
}

// TestWebSocketMessageMarshalJSONDropped checks that the JSON form includes
// "dropped" only for dropped messages, so other messages serialize as before.
func TestWebSocketMessageMarshalJSONDropped(t *testing.T) {
	m := newWebSocketMessage(websocket.TextMessage, []byte("hi"), true)
	b, err := m.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "dropped") {
		t.Fatalf("got %s, want no dropped field", b)
	}

	m.Drop()
	if b, err = m.MarshalJSON(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"dropped":true`) {
		t.Fatalf("got %s, want \"dropped\":true", b)
	}
}

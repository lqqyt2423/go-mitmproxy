package proxy

import (
	"bufio"
	"crypto/tls"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lqqyt2423/go-mitmproxy/cert"
)

type wireHeader struct {
	key, value string
}

func readWireHeaders(t *testing.T, conn net.Conn, want chan<- []wireHeader) {
	t.Helper()
	go func() {
		var buf []byte
		tmp := make([]byte, 4096)
		for {
			n, err := conn.Read(tmp)
			if n > 0 {
				buf = append(buf, tmp[:n]...)
				if strings.Contains(string(buf), "\r\n\r\n") {
					break
				}
			}
			if err != nil {
				return
			}
		}
		var hs []wireHeader
		lines := strings.Split(string(buf), "\r\n")
		for _, l := range lines[1:] {
			if l == "" {
				break
			}
			if k, v, ok := strings.Cut(l, ":"); ok {
				hs = append(hs, wireHeader{strings.TrimSpace(k), strings.TrimSpace(v)})
			}
		}
		want <- hs
		_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"))
		conn.Close()
	}()
}

func assertWireHeaders(t *testing.T, hs []wireHeader, want map[string]string) {
	t.Helper()
	found := map[string]bool{}
	for _, h := range hs {
		if v, ok := want[h.key]; ok && v == h.value {
			found[h.key] = true
		}
	}
	for k := range want {
		if !found[k] {
			t.Errorf("upstream did not receive original header casing for %q; got %+v", k, hs)
		}
	}
}

func TestPreserveRequestHeaderCase(t *testing.T) {
	ca, err := cert.NewSelfSignCAMemory()
	if err != nil {
		t.Fatal(err)
	}

	p, err := NewProxy(&Options{Addr: "127.0.0.1:0", SslInsecure: true, NewCaFunc: cert.NewSelfSignCAMemory})
	if err != nil {
		t.Fatal(err)
	}
	pln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go p.Serve(pln)
	defer p.Close()
	defer pln.Close()

	t.Run("http", func(t *testing.T) {
		rawLn, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer rawLn.Close()
		got := make(chan []wireHeader, 1)
		connCh := make(chan net.Conn, 1)
		go func() {
			c, err := rawLn.Accept()
			if err != nil {
				return
			}
			connCh <- c
			readWireHeaders(t, c, got)
		}()

		target := "http://" + rawLn.Addr().String() + "/test"
		conn, err := net.Dial("tcp", pln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		rawReq := "GET " + target + " HTTP/1.1\r\nHost: " + rawLn.Addr().String() +
			"\r\nopenIdCipher: C1\r\nmpSource: wechat\r\nplatformVersion: 16.5\r\nConnection: close\r\n\r\n"
		if _, err := conn.Write([]byte(rawReq)); err != nil {
			t.Fatal(err)
		}
		select {
		case hs := <-got:
			assertWireHeaders(t, hs, map[string]string{
				"openIdCipher":    "C1",
				"mpSource":        "wechat",
				"platformVersion": "16.5",
			})
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for upstream request")
		}
		<-connCh
		_, _ = io.ReadAll(conn)
	})

	t.Run("https", func(t *testing.T) {
		rawLn, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer rawLn.Close()
		certTLSCert, err := ca.GetCert("localhost")
		if err != nil {
			t.Fatal(err)
		}
		tlsCfg := &tls.Config{Certificates: []tls.Certificate{*certTLSCert}}
		got := make(chan []wireHeader, 1)
		go func() {
			rawConn, err := rawLn.Accept()
			if err != nil {
				return
			}
			tlsConn := tls.Server(rawConn, tlsCfg)
			if err := tlsConn.Handshake(); err != nil {
				return
			}
			readWireHeaders(t, tlsConn, got)
		}()

		conn, err := net.Dial("tcp", pln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		port := rawLn.Addr().(*net.TCPAddr).Port
		connect := "CONNECT localhost:" + itoa(port) + " HTTP/1.1\r\nHost: localhost:" + itoa(port) + "\r\n\r\n"
		if _, err := conn.Write([]byte(connect)); err != nil {
			t.Fatal(err)
		}
		br := bufio.NewReader(conn)
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(line, "200") {
			t.Fatalf("CONNECT failed: %s", line)
		}
		for {
			l, err := br.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			if l == "\r\n" {
				break
			}
		}
		clientTLS := tls.Client(conn, &tls.Config{InsecureSkipVerify: true, ServerName: "localhost"})
		if err := clientTLS.Handshake(); err != nil {
			t.Fatal(err)
		}
		req := "GET /test HTTP/1.1\r\nHost: localhost:" + itoa(port) +
			"\r\nopenIdCipher: C1\r\nmpSource: wechat\r\nplatformVersion: 16.5\r\nConnection: close\r\n\r\n"
		if _, err := clientTLS.Write([]byte(req)); err != nil {
			t.Fatal(err)
		}
		select {
		case hs := <-got:
			assertWireHeaders(t, hs, map[string]string{
				"openIdCipher":    "C1",
				"mpSource":        "wechat",
				"platformVersion": "16.5",
			})
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for upstream request")
		}
		_, _ = io.ReadAll(clientTLS)
	})
}

func itoa(n int) string { return strconv.Itoa(n) }

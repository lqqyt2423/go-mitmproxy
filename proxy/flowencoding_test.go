package proxy

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"net/http"
	"testing"
)

// Content-Encoding "deflate" is zlib-wrapped data (RFC 9110 8.4.1.2), but some
// servers send raw DEFLATE instead. Both forms must decode.
func TestDecodedBodyDeflate(t *testing.T) {
	want := []byte("hello, deflate content-encoding")

	var zlibBody bytes.Buffer
	zw := zlib.NewWriter(&zlibBody)
	if _, err := zw.Write(want); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	var rawBody bytes.Buffer
	fw, err := flate.NewWriter(&rawBody, flate.DefaultCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(want); err != nil {
		t.Fatal(err)
	}
	if err := fw.Close(); err != nil {
		t.Fatal(err)
	}

	cases := map[string][]byte{
		"zlib": zlibBody.Bytes(),
		"raw":  rawBody.Bytes(),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			header := http.Header{}
			header.Set("Content-Encoding", "deflate")

			req := &Request{Header: header, Body: body}
			got, err := req.DecodedBody()
			if err != nil {
				t.Fatalf("request: unexpected error: %v", err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("request: got %q, want %q", got, want)
			}

			resp := &Response{Header: header, Body: body}
			got, err = resp.DecodedBody()
			if err != nil {
				t.Fatalf("response: unexpected error: %v", err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("response: got %q, want %q", got, want)
			}
		})
	}
}

// Content codings are case-insensitive and x-gzip is an alias of gzip (RFC 9110 8.4.1).
func TestDecodedBodyContentEncodingCase(t *testing.T) {
	want := []byte("hello, gzip content-encoding")

	var gzBody bytes.Buffer
	gw := gzip.NewWriter(&gzBody)
	if _, err := gw.Write(want); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}

	for _, enc := range []string{"gzip", "GZIP", "Gzip", "x-gzip", " gzip "} {
		t.Run(enc, func(t *testing.T) {
			header := http.Header{}
			header.Set("Content-Encoding", enc)

			resp := &Response{Header: header, Body: gzBody.Bytes()}
			got, err := resp.DecodedBody()
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}

	header := http.Header{}
	header.Set("Content-Encoding", "Identity")
	resp := &Response{Header: header, Body: want}
	got, err := resp.DecodedBody()
	if err != nil {
		t.Fatalf("identity: unexpected error: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("identity: got %q, want %q", got, want)
	}
}

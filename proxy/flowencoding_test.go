package proxy

import (
	"bytes"
	"compress/flate"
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

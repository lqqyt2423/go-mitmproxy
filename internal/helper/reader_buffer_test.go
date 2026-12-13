package helper

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestReaderToBufferLimit(t *testing.T) {
	const limit = 5
	tests := []struct {
		name     string
		body     string
		buffered bool
	}{
		{"empty", "", true},
		{"below limit", "abcd", true},
		{"exactly limit", "abcde", true},
		{"one byte over limit", "abcdef", false},
		{"well over limit", strings.Repeat("x", 64), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			buf, r, err := ReaderToBuffer(strings.NewReader(tt.body), limit)
			if err != nil {
				t.Fatal(err)
			}
			if tt.buffered {
				if r != nil || !bytes.Equal(buf, []byte(tt.body)) {
					t.Fatalf("ReaderToBuffer(%q) = (%q, reader %v), want the body buffered", tt.body, buf, r != nil)
				}
				return
			}
			if buf != nil || r == nil {
				t.Fatalf("ReaderToBuffer(%q) = (%q, reader %v), want a stream", tt.body, buf, r != nil)
			}
			// The returned reader must still yield the whole body.
			all, err := io.ReadAll(r)
			if err != nil {
				t.Fatal(err)
			}
			if string(all) != tt.body {
				t.Fatalf("stream read %q, want %q", all, tt.body)
			}
		})
	}
}

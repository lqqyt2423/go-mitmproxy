package proxy

import (
	"io"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"
)

// sseEventRecorder records the events passed to SSEMessage.
type sseEventRecorder struct {
	BaseAddon
	events []SSEEvent
}

func (a *sseEventRecorder) SSEMessage(f *Flow) {
	a.events = append(a.events, *f.SSE.Events[len(f.SSE.Events)-1])
}

func newTestSSEReader(r io.Reader) (io.Reader, *sseEventRecorder) {
	rec := &sseEventRecorder{}
	f := &Flow{
		Request:     &Request{URL: &url.URL{Scheme: "https", Host: "example.test"}},
		ConnContext: &ConnContext{proxy: &Proxy{Addons: []Addon{rec}}},
		SSE:         newSSEData(),
	}
	return newSSEReader(f, r), rec
}

// TestSSELineEndings checks that events are found whether the stream ends
// its lines with LF, CRLF or CR, as the SSE format allows, including when
// the stream arrives one byte at a time, so that a CR and the LF after it
// arrive in different reads.
func TestSSELineEndings(t *testing.T) {
	stream := "event: greeting\nid: 1\ndata: first\ndata: line\n\n: comment\ndata: second\n\n"
	for _, eol := range []struct{ name, sep string }{{"LF", "\n"}, {"CRLF", "\r\n"}, {"CR", "\r"}} {
		body := strings.ReplaceAll(stream, "\n", eol.sep)
		for _, read := range []struct {
			name string
			wrap func(io.Reader) io.Reader
		}{{"whole", func(r io.Reader) io.Reader { return r }}, {"one byte at a time", iotest.OneByteReader}} {
			t.Run(eol.name+"/"+read.name, func(t *testing.T) {
				r, rec := newTestSSEReader(read.wrap(strings.NewReader(body)))
				got, err := io.ReadAll(r)
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != body {
					t.Fatalf("forwarded %q, want %q", got, body)
				}
				if len(rec.events) != 2 {
					t.Fatalf("got %d events, want 2: %+v", len(rec.events), rec.events)
				}
				first, second := rec.events[0], rec.events[1]
				if first.Event != "greeting" || first.ID != "1" || first.Data != "first\nline" {
					t.Errorf("first event = %+v", first)
				}
				if second.Event != "message" || second.Data != "second" {
					t.Errorf("second event = %+v", second)
				}
			})
		}
	}
}

// TestSSEEventBeforeStreamEnds checks that an event is reported as soon as
// its blank line arrives, not when the stream ends, for each line ending.
func TestSSEEventBeforeStreamEnds(t *testing.T) {
	for _, eol := range []struct{ name, sep string }{{"LF", "\n"}, {"CRLF", "\r\n"}, {"CR", "\r"}} {
		t.Run(eol.name, func(t *testing.T) {
			pr, pw := io.Pipe()
			defer pw.Close()
			r, rec := newTestSSEReader(pr)
			go pw.Write([]byte("data: early" + eol.sep + eol.sep))
			buf := make([]byte, 4096)
			if _, err := r.Read(buf); err != nil {
				t.Fatal(err)
			}
			if len(rec.events) != 1 || rec.events[0].Data != "early" {
				t.Fatalf("after the first event's bytes, got events %+v, want one with data \"early\"", rec.events)
			}
		})
	}
}

// TestSSELastEventWithoutBlankLine checks that an event the stream ends
// without a blank line is still reported when the stream ends, as before.
func TestSSELastEventWithoutBlankLine(t *testing.T) {
	r, rec := newTestSSEReader(strings.NewReader("data: one\n\ndata: two"))
	if _, err := io.ReadAll(r); err != nil {
		t.Fatal(err)
	}
	if len(rec.events) != 2 || rec.events[1].Data != "two" {
		t.Fatalf("got events %+v, want \"one\" then \"two\"", rec.events)
	}
}

package sse_test

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

func readAll(t *testing.T, s string) []sse.Event {
	t.Helper()
	r := sse.NewReader(strings.NewReader(s))
	var out []sse.Event
	for {
		ev, err := r.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, ev)
	}
}

func TestReader(t *testing.T) {
	t.Parallel()
	in := "event: message_start\ndata: {\"a\":1}\n\n" +
		": keep-alive\n\n" +
		"data: line1\r\ndata: line2\r\n\r\n" +
		"data: [DONE]" // unterminated at EOF
	evs := readAll(t, in)
	if len(evs) != 4 {
		t.Fatalf("got %d events: %+v", len(evs), evs)
	}
	if evs[0].Name != "message_start" || evs[0].Data != `{"a":1}` {
		t.Errorf("event 0: %+v", evs[0])
	}
	if evs[1].Name != "" || evs[1].Data != "" || string(evs[1].Raw) != ": keep-alive\n\n" {
		t.Errorf("comment event: %+v", evs[1])
	}
	if evs[2].Data != "line1\nline2" {
		t.Errorf("multi-line data: %q", evs[2].Data)
	}
	if evs[3].Data != "[DONE]" {
		t.Errorf("last: %+v", evs[3])
	}
	var raw bytes.Buffer
	for _, ev := range evs {
		raw.Write(ev.Raw)
	}
	if raw.String() != in {
		t.Errorf("raw bytes do not round-trip:\n%q\n%q", raw.String(), in)
	}
}

func TestEncode(t *testing.T) {
	t.Parallel()
	if got := string(sse.Encode("ping", []byte(`{"type":"ping"}`))); got != "event: ping\ndata: {\"type\":\"ping\"}\n\n" {
		t.Errorf("Encode = %q", got)
	}
	if got := string(sse.Encode("", []byte("a\nb"))); got != "data: a\ndata: b\n\n" {
		t.Errorf("Encode without a name = %q", got)
	}
}

// TestReaderReads: an event says where it stood in the read of the transport that brought it.
func TestReaderReads(t *testing.T) {
	t.Parallel()
	r := sse.NewReader(io.MultiReader(strings.NewReader("data: 1\n\n"), strings.NewReader("data: 2\n\n: 3\n\n"),
		strings.NewReader("data:"), strings.NewReader(" 4\n\n"), strings.NewReader("data: 5")))
	for i, want := range [][2]bool{{true, true}, {true, false}, {false, true}, {true, true}, {true, true}} {
		ev, err := r.Next()
		if err != nil {
			t.Fatal(err)
		}
		if got := [2]bool{ev.OpensRead, ev.EndsRead}; got != want {
			t.Errorf("event %d: opens, ends its read %v, want %v", i+1, got, want)
		}
	}
}

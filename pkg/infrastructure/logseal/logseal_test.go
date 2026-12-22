package logseal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
)

const said = "the \"secret\" <plan>\n\u009b31m \\ 計画"

func opener(t *testing.T, secrets ...string) *Opener {
	t.Helper()
	o, err := NewOpener(secrets...)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestSeal(t *testing.T) {
	t.Parallel()
	s := New("old")
	first, second := s.Seal(said), s.Seal(said)
	if first == second {
		t.Error("two values are encrypted alike")
	}
	s.SetSecret("new")
	third := s.Seal("")
	o := opener(t, "", "new", "old")
	for value, want := range map[string]string{first: said, second: said, third: ""} {
		if !strings.HasPrefix(value, "enc:v1:") || strings.Contains(value, "secret") {
			t.Errorf("encrypted as %s", value)
		}
		if got, err := o.Open(value); err != nil || got != want {
			t.Errorf("opened %q, %v", got, err)
		}
	}
	changed := []byte(first)
	changed[len(changed)-5] ^= 1
	for _, value := range []string{string(changed), third + "A", "enc:v1:", "enc:v1:0011223344556677:AAAA", "", said} {
		if got, err := o.Open(value); err == nil {
			t.Errorf("%q opened: %q", value, got)
		}
	}
	if got, err := opener(t, "new").Open(first); err == nil {
		t.Errorf("another key opened %q", got)
	}
	if _, err := NewOpener(""); err == nil {
		t.Error("an opener without a key")
	}
}

// No text is written for want of a key.
func TestSealWithoutAKey(t *testing.T) {
	t.Parallel()
	for _, s := range []*Sealer{{}, New("")} {
		if got := s.Seal(said); got != Unsealed {
			t.Errorf("%q", got)
		}
	}
}

// A key is not used for more values than its random nonces are safe for.
func TestSealChangesItsKey(t *testing.T) {
	t.Parallel()
	s := New("k")
	before := s.current.Load()
	before.used.Store(valuesPerSalt - 1)
	last, next := s.Seal("a"), s.Seal("b")
	if s.current.Load() == before {
		t.Error("the key is not another one")
	}
	o := opener(t, "k")
	if a, _ := o.Open(last); a != "a" {
		t.Errorf("before: %q", a)
	}
	if b, _ := o.Open(next); b != "b" {
		t.Errorf("after: %q", b)
	}
	if len(o.aeads) != 2 {
		t.Errorf("%d keys, want 2", len(o.aeads))
	}
}

func TestLines(t *testing.T) {
	t.Parallel()
	s := New("k")
	inner, _ := json.Marshal(map[string]any{"text": s.Seal(said), "n": 1})
	middle, _ := json.Marshal(map[string]any{"attributes": string(inner)})
	outer, _ := json.Marshal(map[string]any{"log": string(middle) + "\n"})
	other := New("other").Seal(said)

	var out bytes.Buffer
	unopened, err := opener(t, "k").Lines(&out, strings.NewReader(fmt.Sprintf("%s\n%s\n%s\nplain %s and %s", inner, middle, outer, s.Seal(said), other)))
	if err != nil || unopened != 1 {
		t.Fatalf("%d left, %v", unopened, err)
	}
	lines := strings.Split(out.String(), "\n")
	if len(lines) != 4 {
		t.Fatalf("%d lines: %s", len(lines), out.String())
	}
	text := lines[2]
	for _, field := range []string{"log", "attributes", "text"} {
		var fields map[string]any
		if err := json.Unmarshal([]byte(text), &fields); err != nil {
			t.Fatalf("%s: %v in %s", field, err, text)
		}
		text, _ = fields[field].(string)
	}
	if text != said {
		t.Errorf("three levels deep: %q", text)
	}
	var fields map[string]string
	if err := json.Unmarshal([]byte(lines[1]), &fields); err != nil || !strings.Contains(fields["attributes"], `<plan>`) {
		t.Errorf("two levels deep: %s, %v", lines[1], err)
	}
	if want := `plain "the \"secret\" <plan>\n\u009b31m \\ 計画" and ` + other; lines[3] != want {
		t.Errorf("in no string: %s\nwant %s", lines[3], want)
	}
}

type secretive struct{}

func (secretive) LogValue() slog.Value {
	return slog.GroupValue(slog.String("status", "x"), slog.String("inner", said))
}

func TestHandler(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	s := New("k")
	logger := slog.New(NewHandler(slog.NewJSONHandler(&out, nil), s))
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}}
	var none *net.OpError
	logger.With("callback", "otel", "prompt", said).WithGroup("g").Error("failed", "status", 500, "count", 3,
		"error", fmt.Errorf("%s: %w", said, errors.Join(refused, context.DeadlineExceeded, errors.New(said))), "panic", errors.New(said),
		"value", secretive{}, slog.Group("sub", "text", said), "nil", none, "list", []string{said})
	logger.Debug(said)

	if strings.Contains(out.String(), "secret") || strings.Contains(out.String(), "計画") {
		t.Errorf("written: %s", out.String())
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	g, _ := got["g"].(map[string]any)
	if got["msg"] != "failed" || got["callback"] != "otel" || g["status"] != 500.0 {
		t.Errorf("not in plain: %s", out.String())
	}
	if want := "syscall.Errno (connection refused), context.deadlineExceededError (context deadline exceeded), *errors.errorString"; g["error_type"] != want {
		t.Errorf("error_type %q\nwant %q", g["error_type"], want)
	}
	o := opener(t, "k")
	open := func(v any) string {
		value, _ := v.(string)
		text, err := o.Open(value)
		if err != nil {
			t.Errorf("%v is not encrypted", v)
		}
		return text
	}
	value, _ := g["value"].(map[string]any)
	sub, _ := g["sub"].(map[string]any)
	for name, v := range map[string]any{"prompt": got["prompt"], "panic": g["panic"], "value": value["inner"], "sub": sub["text"]} {
		if open(v) != said {
			t.Errorf("%s: %q", name, open(v))
		}
	}
	if open(g["count"]) != "3" || !strings.Contains(open(g["error"]), said) || !strings.Contains(open(g["list"]), said) {
		t.Errorf("encrypted: %s", out.String())
	}
}

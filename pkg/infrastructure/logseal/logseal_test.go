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
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/aws/smithy-go"
	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
)

const said = "the \"secret\" <plan>\n\u009b31m \\ 計画\u202e\u2028\u200d\U000e0041"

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
	for _, value := range []string{string(changed), third + "A", "enc:v1:", "enc:v1:0011223344556677:AAAA", "enc:v1:AAAAAAAAAAAAAAAAAAAAAA:AAAA", first[:9] + "x" + first[10:], "", said} {
		if got, err := o.Open(value); err == nil {
			t.Errorf("%q opened: %q", value, got)
		}
	}
	if got, err := opener(t, "new").Open(first); err == nil {
		t.Errorf("another key opened %q", got)
	}
	// scrypt's salt, the second part, is random: none can be guessed for in advance
	if parts := strings.Split(first, ":"); len(parts) != 4 || len(parts[2]) != 22 || !strings.HasPrefix(third, strings.Join(parts[:3], ":")+":") {
		t.Errorf("%s and %s do not say one random salt of the process", first, third)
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
	if want := `plain "the \"secret\" <plan>\n\u009b31m \\ 計画\u202e\u2028\u200d\udb40\udc41" and ` + other; lines[3] != want {
		t.Errorf("in no string: %s\nwant %s", lines[3], want)
	}
}

type secretive struct{}

func (secretive) LogValue() slog.Value {
	return slog.GroupValue(slog.String("callback", said), slog.String("inner", said))
}

// logTo is a log to a buffer, whose lines it reads.
func logTo(s *Sealer) (*slog.Logger, func(*testing.T) map[string]any) {
	var out bytes.Buffer
	return slog.New(NewHandler(slog.NewJSONHandler(&out, nil), s)), func(t *testing.T) map[string]any {
		t.Helper()
		if strings.Contains(out.String(), "secret") || strings.Contains(out.String(), "計画") {
			t.Errorf("written: %s", out.String())
		}
		var got map[string]any
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatalf("%v: %s", err, out.String())
		}
		out.Reset()
		return got
	}
}

func opened(t *testing.T, o *Opener, v any) string {
	t.Helper()
	value, _ := v.(string)
	text, err := o.Open(value)
	if err != nil {
		t.Errorf("%v is not encrypted", v)
	}
	return text
}

func TestHandler(t *testing.T) {
	t.Parallel()
	o := opener(t, "k")
	logger, read := logTo(New("k"))
	var none *net.OpError
	logger.With("callback", "otel", "prompt", said).Error("callback failed", "error", fmt.Errorf("%s: %w", said, errors.Join(errors.New(said), context.DeadlineExceeded)),
		"panic", errors.New(said), "value", secretive{}, "nil", none, "list", []string{said}, "count", 3, slog.Group("callback", "callback", said))
	logger.Debug(said)
	got := read(t)
	if got["msg"] != "callback failed" {
		t.Errorf("message %v", got["msg"])
	}
	if want := "*errors.errorString, context.deadlineExceededError (context deadline exceeded)"; got["error_type"] != want {
		t.Errorf("error_type %q\nwant %q", got["error_type"], want)
	}
	value, _ := got["value"].(map[string]any)
	for name, v := range map[string]any{"prompt": got["prompt"], "panic": got["panic"], "value": value["inner"], "plain key in a value": value["callback"]} {
		if text := opened(t, o, v); text != said {
			t.Errorf("%s: %q", name, text)
		}
	}
	if opened(t, o, got["count"]) != "3" || !strings.Contains(opened(t, o, got["error"]), said) || !strings.Contains(opened(t, o, got["list"]), said) {
		t.Errorf("encrypted: %v", got)
	}
}

// An attribute is in plain in the line it is listed for, not wherever its key is used.
func TestHandlerPlain(t *testing.T) {
	t.Parallel()
	logger, read := logTo(New("k"))
	logger.With("callback", "otel").Error("callback failed")
	if got := read(t); got["callback"] != "otel" {
		t.Errorf("not in plain: %v", got)
	}
	const id, line = "0af76519-16cd-43dd-8448-eb211c80319c", "the text of a blocked call is not stored"
	logger.Error(line, "call_id", id, "guardrail", "pii")
	if got := read(t); got["call_id"] != id || got["guardrail"] != "pii" {
		t.Errorf("not in plain: %v", got)
	}
	// a client can choose the id of its call
	for _, given := range []string{said, "call-1", id + " " + said} {
		logger.Error(line, "call_id", given)
		if got := read(t); opened(t, opener(t, "k"), got["call_id"]) != given {
			t.Errorf("the id is written as %v", got["call_id"])
		}
	}
	logger.With("callback", said).Info("another line", "type", said, "status", said, "endpoint", said)
	read(t)
	logger.With("callback", said).WithGroup("g").Error("callback failed", "callback", said)
	read(t)
	logger.WithGroup("g").With("callback", said).Error("callback failed")
	read(t)
	logger.Info("listening", slog.Group("g", "addr", said), slog.Group("", "addr", said))
	read(t)
}

type awsError struct{ code string }

func (e awsError) Error() string               { return said }
func (e awsError) ErrorCode() string           { return e.code }
func (e awsError) ErrorMessage() string        { return said }
func (awsError) ErrorFault() smithy.ErrorFault { return smithy.FaultServer }

// Where the proxy's own connections failed, and with which code, is in plain; of a call, whose addresses the
// client may have written, only the kind is.
func TestHandlerFailures(t *testing.T) {
	t.Parallel()
	refused := &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 5), Port: 6379},
		Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}}
	for _, c := range []struct {
		err            error
		kind, at, code any
	}{
		{fmt.Errorf("%s: %w", said, refused), "syscall.Errno (connection refused)", "dial tcp 10.0.0.5:6379", nil},
		{&net.DNSError{Err: said, Name: "db.internal"}, "*net.DNSError", "lookup db.internal", nil},
		{&mysql.MySQLError{Number: 1045, Message: said}, "*mysql.MySQLError", nil, "MySQL 1045"},
		{&pgconn.PgError{Code: "28P01", Message: said}, "*pgconn.PgError", nil, "SQLSTATE 28P01"},
		{&pgconn.PgError{Code: said}, "*pgconn.PgError", nil, nil},
		{awsError{"AccessDenied"}, "logseal.awsError", nil, "AWS AccessDenied"},
		{awsError{said}, "logseal.awsError", nil, nil},
	} {
		logger, read := logTo(New("k"))
		logger.Warn("redis keeps failing: the router keeps its state in this process for a while", "err", c.err)
		if got := read(t); got["err_type"] != c.kind || got["err_at"] != c.at || got["err_code"] != c.code {
			t.Errorf("%T: %v at %v, code %v", c.err, got["err_type"], got["err_at"], got["err_code"])
		}
		logger.Error("request failed", "error", c.err)
		if got := read(t); got["error_type"] != c.kind || got["error_at"] != nil || got["error_code"] != nil {
			t.Errorf("of a call: %v", got)
		}
	}
}

// The lines that are listed are lines of the code: one whose message changed would be encrypted whole.
func TestLinesAreLogged(t *testing.T) {
	t.Parallel()
	var code strings.Builder
	err := filepath.WalkDir("../..", func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.Contains(path, "logseal") {
			return err
		}
		b, err := os.ReadFile(path)
		code.Write(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for message, is := range lines {
		if !strings.Contains(code.String(), `"`+message+`"`) {
			t.Errorf("no line %q is logged", message)
		}
		for _, key := range is.plain {
			if !strings.Contains(code.String(), `"`+key+`"`) {
				t.Errorf("no attribute %q is logged", key)
			}
		}
	}
}

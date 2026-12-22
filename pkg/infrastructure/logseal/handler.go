package logseal

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

// name is a value that is a name or an id by its shape: one word, without what a sentence is written with.
var name = regexp.MustCompile(`^[A-Za-z0-9*\[\]._:/@+=-]{1,128}$`)

// IsName reports whether s has the shape of a name or an id. It says so of any single word, so it is for a
// value that is a name to begin with, to catch the one that is not.
func IsName(s string) bool { return name.MatchString(s) }

// plainKeys are the attributes of the proxy's log that are written as they are: what the config, the code or
// the proxy's own counting gives. An attribute that is not here is encrypted.
var plainKeys = map[string]bool{
	// from the config
	"addr": true, "endpoint": true, "guardrail": true, "keys": true, "topic": true, "type": true, "consumed here": true,
	// from the code
	"callback": true, "library": true,
	// ids the proxy makes
	"batch": true, "call_id": true,
	// counts, statuses and times
	"attempt": true, "attempts": true, "deleted": true, "dropped": true, "entries": true, "events": true, "index": true,
	"partition": true, "retry": true, "retry_in": true, "status": true,
}

// Handler is a slog.Handler that encrypts the attributes that may hold a text of a client or a model, and
// hands the rest to another. A record's message is written as it is: it is a constant of the code, or a warning
// about the config.
type Handler struct {
	next   slog.Handler
	sealer *Sealer
}

// NewHandler returns a Handler that writes to next with the values sealer encrypts.
func NewHandler(next slog.Handler, sealer *Sealer) *Handler {
	return &Handler{next: next, sealer: sealer}
}

// Enabled reports what next does.
func (h *Handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle writes r with its attributes encrypted.
func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	out := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(h.sealed(a)...)
		return true
	})
	return h.next.Handle(ctx, out)
}

// WithAttrs is h with attrs, encrypted, on every record.
func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	var out []slog.Attr
	for _, a := range attrs {
		out = append(out, h.sealed(a)...)
	}
	return &Handler{next: h.next.WithAttrs(out), sealer: h.sealer}
}

// WithGroup is h with its later attributes in a group.
func (h *Handler) WithGroup(name string) slog.Handler {
	return &Handler{next: h.next.WithGroup(name), sealer: h.sealer}
}

// sealed is a as it is written: with its value encrypted unless plainKeys has it, and then, for an error or a
// panic, with the kind of the failure beside it ("error_type"), which says what is wrong without its text.
func (h *Handler) sealed(a slog.Attr) []slog.Attr {
	v := a.Value.Resolve()
	if v.Kind() == slog.KindGroup {
		var in []slog.Attr
		for _, member := range v.Group() {
			in = append(in, h.sealed(member)...)
		}
		return []slog.Attr{{Key: a.Key, Value: slog.GroupValue(in...)}}
	}
	if plainKeys[a.Key] {
		return []slog.Attr{{Key: a.Key, Value: v}}
	}
	out := []slog.Attr{slog.String(a.Key, h.sealer.Seal(v.String()))}
	if v.Kind() != slog.KindAny || v.Any() == nil {
		return out
	}
	kind := reflect.TypeOf(v.Any()).String()
	if err, ok := v.Any().(error); ok {
		kind = failure(err)
	}
	return append(out, slog.String(a.Key+"_type", kind))
}

// failure is the kind of err: the types of the errors it wraps last, with the text of those whose text is one
// of a fixed list.
func failure(err error) (kind string) {
	defer func() {
		// an error that is a nil pointer, say: the log is no place to panic
		if recover() != nil {
			kind = fmt.Sprintf("%T", err)
		}
	}()
	var kinds []string
	var visit func(error)
	visit = func(err error) {
		var inner []error
		switch w := err.(type) {
		case interface{ Unwrap() error }:
			inner = []error{w.Unwrap()}
		case interface{ Unwrap() []error }:
			inner = w.Unwrap()
		}
		inner = slices.DeleteFunc(slices.Clone(inner), func(e error) bool { return e == nil })
		if len(inner) == 0 {
			if kind := kindOf(err); !slices.Contains(kinds, kind) {
				kinds = append(kinds, kind)
			}
		}
		for _, e := range inner {
			visit(e)
		}
	}
	visit(err)
	return strings.Join(kinds, ", ")
}

// fixed are errors whose text is a constant.
var fixed = []error{context.Canceled, context.DeadlineExceeded, io.EOF, io.ErrUnexpectedEOF, net.ErrClosed, os.ErrDeadlineExceeded}

func kindOf(err error) string {
	kind := fmt.Sprintf("%T", err)
	if _, errno := err.(syscall.Errno); errno || slices.Contains(fixed, err) {
		return kind + " (" + err.Error() + ")"
	}
	return kind
}

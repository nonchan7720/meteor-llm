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
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/aws/smithy-go"
	"github.com/go-sql-driver/mysql"
	"google.golang.org/grpc/status"
)

// name is a value that is a name or an id by its shape: one word, without what a sentence is written with.
var name = regexp.MustCompile(`^[A-Za-z0-9*\[\]._:/@+=-]{1,128}$`)

// IsName reports whether s has the shape of a name or an id. It says so of any single word, and so of a token or
// of a text in base64: it is for a value whose writer is trusted, to catch the one that is no name.
func IsName(s string) bool { return name.MatchString(s) }

// uuid is the form of a call's id that is written as it is: a client can choose another, and write a text in it.
var uuid = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// line is what is written as it is of a line of the log.
type line struct {
	// plain are the keys of its attributes that hold what the config, the code or the proxy's own counting gives.
	plain []string
	// own is whether its error is of a connection of the proxy's own, which the config names, and so of no call:
	// where it went and the code it failed with are written beside it.
	own bool
}

func of(plain string) line    { return line{plain: strings.Fields(plain)} }
func ownOf(plain string) line { return line{plain: strings.Fields(plain), own: true} }

// lines are the lines of the log by their message. An attribute counts as plain in the line it is listed for
// only, not wherever its key is used: all is encrypted of a line that is not here, and of a group.
var lines = map[string]line{
	"listening": of("addr"),
	"config settings this proxy does not support are ignored": of("count"),
	"spends go through a queue":                               {plain: []string{"type", "consumed here"}},
	"writing the spend queue's batches to the database":       of("type"),
	"a library reports":                                       of("library"),
	"a library failed":                                        ownOf("library"),

	"a goroutine panicked: the process ends": of("stack"),
	"callback panicked":                      of("callback"),
	"callback failed":                        of("callback"),

	"the text of a blocked call is not stored":                          ownOf("call_id guardrail"),
	"deleted the blocked texts past their retention period":             of("deleted"),
	"the blocked texts past their retention period are not all deleted": ownOf("retry_in"),

	"dropping entries that cannot be serialized":           of("callback"),
	"sending batch failed, will retry":                     ownOf("callback entries"),
	"dropping an entry larger than the intake takes (413)": of("callback"),
	"intake error, will retry":                             of("callback status entries"),
	"sending log failed":                                   ownOf("callback index"),
	"sending batch failed":                                 ownOf("callback events"),
	"retrying":                                             ownOf("callback endpoint attempt attempts"),
	"upload failed":                                        ownOf("callback retry"),
	"s3_use_team_prefix is not supported: the object keys have no team alias, as teams are not stored (keys carry a team id only)": of("callback"),

	"reading the response cache": ownOf(""),
	"writing the response cache": ownOf(""),
	"the REDIS_* variables name a Redis this proxy cannot use: the router keeps its state in this process": ownOf(""),
	"closing the Redis connections":                                               ownOf(""),
	"redis keeps failing: the router keeps its state in this process for a while": ownOf(""),

	"spend: writing a batch failed; it is written again later":                            ownOf("batch"),
	"spend: reading the budgets failed; the call is let through":                          ownOf(""),
	"spend: calls not published were dropped past the pending bound; their spend is lost": of("dropped"),
	"spend: publishing the spend failed; it is published again later":                     ownOf(""),
	"spend: writing a batch from the queue failed; it will be delivered again":            ownOf("batch"),
	"the spend queue's consumption stopped: spends are not written to the database":       ownOf(""),
	"spend queue: reading Kafka failed":                                                   ownOf("topic partition"),
	"spend queue: committing Kafka offsets failed; the batches will be delivered again":   ownOf(""),
	"spend queue: creating the Redis consumer group failed":                               ownOf(""),
	"spend queue: claiming the Redis stream's pending batches failed":                     ownOf(""),
	"spend queue: reading the Redis stream failed":                                        ownOf(""),
	"spend queue: acknowledging batches failed; they will be delivered again":             ownOf(""),
	"spend queue: receiving from SQS failed":                                              ownOf(""),
	"spend queue: deleting an SQS message failed; it will be delivered again":             ownOf(""),
}

// Handler is a slog.Handler that encrypts the attributes that may hold a text of a client or a model, which are
// all but those of lines, and hands the rest to another. A record's message is written as it is: it is a constant
// of the code, or a warning about the config.
type Handler struct {
	next   slog.Handler
	sealer *Sealer
	// with are the attributes of every record, which a record's message decides about
	with []slog.Attr
	// grouped is whether the attributes are in a group
	grouped bool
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
	var is line
	if !h.grouped {
		is = lines[r.Message]
	}
	out := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	out.AddAttrs(h.sealed(is, h.with)...)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(h.sealed(is, []slog.Attr{a})...)
		return true
	})
	return h.next.Handle(ctx, out)
}

// WithAttrs is h with attrs on every record.
func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := *h
	if h.grouped {
		out.next = h.next.WithAttrs(h.sealed(line{}, attrs))
	} else {
		out.with = slices.Concat(h.with, attrs)
	}
	return &out
}

// WithGroup is h with its later attributes in a group.
func (h *Handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	next := h.next
	if len(h.with) > 0 {
		next = next.WithAttrs(h.sealed(line{}, h.with))
	}
	return &Handler{next: next.WithGroup(name), sealer: h.sealer, grouped: true}
}

// sealed are attrs as they are written in the line is: encrypted but for its plain ones, and, for an error or a
// panic, with the kind of the failure beside it ("error_type"), which says what is wrong without its text.
func (h *Handler) sealed(is line, attrs []slog.Attr) []slog.Attr {
	var out []slog.Attr
	for _, a := range attrs {
		v := a.Value.Resolve()
		if v.Kind() == slog.KindGroup {
			out = append(out, slog.Attr{Key: a.Key, Value: slog.GroupValue(h.sealed(line{}, v.Group())...)})
			continue
		}
		if slices.Contains(is.plain, a.Key) && (a.Key != "call_id" || uuid.MatchString(v.String())) {
			out = append(out, slog.Attr{Key: a.Key, Value: v})
			continue
		}
		out = append(out, slog.String(a.Key, h.sealer.Seal(v.String())))
		if v.Kind() != slog.KindAny || v.Any() == nil {
			continue
		}
		err, ok := v.Any().(error)
		if !ok {
			out = append(out, slog.String(a.Key+"_type", reflect.TypeOf(v.Any()).String()))
			continue
		}
		f := failureOf(err)
		out = append(out, slog.String(a.Key+"_type", strings.Join(f.kinds, ", ")))
		if is.own && len(f.at) > 0 {
			out = append(out, slog.String(a.Key+"_at", strings.Join(f.at, ", ")))
		}
		if is.own && len(f.codes) > 0 {
			out = append(out, slog.String(a.Key+"_code", strings.Join(f.codes, ", ")))
		}
	}
	return out
}

// failure is what is known of an error without its text.
type failure struct {
	// kinds are the types of the errors it wraps last, with the text of those whose text is one of a fixed list.
	kinds []string
	// at are the addresses that failed.
	at []string
	// codes are those of a database, of AWS, of gRPC and of HTTP.
	codes []string
}

func failureOf(err error) (f failure) {
	defer func() {
		// an error that is a nil pointer, say: the log is no place to panic
		if recover() != nil {
			f = failure{kinds: []string{fmt.Sprintf("%T", err)}}
		}
	}()
	add := func(list *[]string, s string) {
		if s != "" && !slices.Contains(*list, s) {
			*list = append(*list, s)
		}
	}
	var visit func(error)
	visit = func(err error) {
		add(&f.at, addressOf(err))
		add(&f.codes, codeOf(err))
		var inner []error
		switch w := err.(type) {
		case interface{ Unwrap() error }:
			inner = []error{w.Unwrap()}
		case interface{ Unwrap() []error }:
			inner = w.Unwrap()
		}
		inner = slices.DeleteFunc(slices.Clone(inner), func(e error) bool { return e == nil })
		if len(inner) == 0 {
			add(&f.kinds, kindOf(err))
		}
		for _, e := range inner {
			visit(e)
		}
	}
	visit(err)
	return f
}

// addressOf is where err, itself, says that a connection or a lookup failed.
func addressOf(err error) string {
	switch e := err.(type) {
	case *net.OpError:
		if e.Addr != nil {
			return e.Op + " " + e.Net + " " + e.Addr.String()
		}
	case *net.DNSError:
		return "lookup " + e.Name
	}
	return ""
}

var (
	sqlState = regexp.MustCompile(`^[0-9A-Z]{5}$`)
	awsCode  = regexp.MustCompile(`^[A-Za-z0-9.]{1,64}$`)
)

// codeOf is the code that err, itself, failed with.
func codeOf(err error) string {
	switch e := err.(type) {
	case *mysql.MySQLError:
		return "MySQL " + strconv.Itoa(int(e.Number))
	case interface{ SQLState() string }:
		if s := e.SQLState(); sqlState.MatchString(s) {
			return "SQLSTATE " + s
		}
	case smithy.APIError:
		if c := e.ErrorCode(); awsCode.MatchString(c) {
			return "AWS " + c
		}
	case interface{ GRPCStatus() *status.Status }:
		return "gRPC " + e.GRPCStatus().Code().String()
	case interface{ HTTPStatusCode() int }:
		return "HTTP " + strconv.Itoa(e.HTTPStatusCode())
	}
	return ""
}

// fixed are errors whose text is a constant.
var fixed = []error{context.Canceled, context.DeadlineExceeded, io.EOF, io.ErrUnexpectedEOF, net.ErrClosed, os.ErrDeadlineExceeded}

func kindOf(err error) string {
	kind := fmt.Sprintf("%T", err)
	_, errno := err.(syscall.Errno)
	// the runtime's own say an index, a length or a type
	_, ofRuntime := err.(runtime.Error)
	if errno || ofRuntime && strings.HasPrefix(strings.TrimPrefix(kind, "*"), "runtime.") || slices.Contains(fixed, err) {
		return kind + " (" + err.Error() + ")"
	}
	return kind
}

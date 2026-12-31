// Package safego starts goroutines whose panic is written to the log rather than by the Go runtime. The runtime
// prints the value a panic is about, which may quote a text of a call, to standard error as it is.
package safego

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"time"
)

// exitCode is that of a process the Go runtime ends for a panic.
const exitCode = 2

// Go runs f in a goroutine of its own.
func Go(f func()) { go Guarded(f)() }

// Guarded is f with its panic guarded, for what starts the goroutine itself (sync.WaitGroup, time.AfterFunc).
func Guarded(f func()) func() {
	return func() {
		defer Guard()
		f()
	}
}

// Guard, deferred first of all in a goroutine, logs its panic and ends the process, as an unrecovered panic does:
// what the goroutine was to do is not done, and whoever waits for it would wait forever.
func Guard() {
	r := recover()
	if r == nil {
		return
	}
	report(os.Stderr, r)
	os.Exit(exitCode)
}

// report logs the panic r of the goroutine it runs in; if that panics as well, w is told so without a text.
func report(w io.Writer, r any) {
	defer func() {
		if again := recover(); again != nil {
			_, _ = fmt.Fprintf(w, "a goroutine panicked (%T), and logging it did too (%T)\n", r, again)
		}
	}()
	line := slog.NewRecord(time.Now(), slog.LevelError, "a goroutine panicked: the process ends", 0)
	line.Add("panic", r, "stack", stack())
	// not through the logger, whose level may leave out errors: the process would end without a word
	if err := slog.Default().Handler().Handle(context.Background(), line); err != nil {
		_, _ = fmt.Fprintf(w, "a goroutine panicked (%T), and logging it failed (%T)\n", r, err)
	}
}

// stack is where the goroutine that Guard reports is: its functions and lines, without the arguments debug.Stack prints.
func stack() []string {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(4, pcs)])
	var out []string
	for {
		f, more := frames.Next()
		if !strings.HasPrefix(f.Function, "runtime.") && f.Function != "" {
			out = append(out, fmt.Sprintf("%s %s:%d", f.Function, f.File, f.Line))
		}
		if !more {
			return out
		}
	}
}

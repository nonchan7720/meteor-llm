package logseal

import (
	"log/slog"
	"strings"
)

// LibraryWriter writes what a library prints for itself to the default log, encrypted: such a text can quote
// anything the library was given.
type LibraryWriter string

// Write logs b, one print of the library.
func (w LibraryWriter) Write(b []byte) (int, error) {
	w.Log(string(b))
	return len(b), nil
}

// Log logs text, one print of the library.
func (w LibraryWriter) Log(text string) {
	slog.Warn("a library reports", "library", string(w), "text", strings.TrimRight(text, "\n"))
}

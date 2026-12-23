// Package sse reads and writes server-sent events (text/event-stream), keeping each event's raw bytes
// so a proxy can pass them through unchanged.
package sse

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
)

// Event is one event of a stream. Comments and fields other than event and data are kept only in Raw.
type Event struct {
	Name string
	Data string
	// Raw is the event as it was read, including the blank line that ends it.
	Raw []byte
	// OpensRead is whether the event is the first of the transport's read that began it, EndsRead
	// whether nothing after it had arrived with it: an event with both came alone.
	OpensRead, EndsRead bool
}

// Reader reads events from a stream.
type Reader struct {
	r *bufio.Reader
}

// NewReader returns a Reader of r.
func NewReader(r io.Reader) *Reader {
	return &Reader{r: bufio.NewReaderSize(r, 64*1024)}
}

// Next returns the next event. At the end of the stream it returns an event that was not ended by a
// blank line, if any, and then io.EOF.
func (r *Reader) Next() (Event, error) {
	ev := Event{OpensRead: r.r.Buffered() == 0}
	var raw bytes.Buffer
	var data []string
	for {
		line, err := r.r.ReadString('\n')
		raw.WriteString(line)
		if err != nil && !errors.Is(err, io.EOF) {
			return Event{}, err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" && strings.HasSuffix(line, "\n") {
			// a blank line ends the event
			ev.Raw = raw.Bytes()
			ev.Data = strings.Join(data, "\n")
			ev.EndsRead = r.r.Buffered() == 0
			return ev, nil
		}
		if trimmed != "" {
			field, value, _ := strings.Cut(trimmed, ":")
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "event":
				ev.Name = value
			case "data":
				data = append(data, value)
			}
		}
		if errors.Is(err, io.EOF) {
			if raw.Len() == 0 {
				return Event{}, io.EOF
			}
			ev.Raw = raw.Bytes()
			ev.Data = strings.Join(data, "\n")
			ev.EndsRead = r.r.Buffered() == 0
			return ev, nil
		}
	}
}

// Encode returns an event with the given name (none if empty) and data.
func Encode(name string, data []byte) []byte {
	var b bytes.Buffer
	if name != "" {
		b.WriteString("event: " + name + "\n")
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		b.WriteString("data: " + line + "\n")
	}
	b.WriteString("\n")
	return b.Bytes()
}

package logseal

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"unicode"
)

// sealedValue is an encrypted value with the backslashes and the quote that open the JSON string it is, if any.
var sealedValue = regexp.MustCompile(`(\\*")?` + prefix + `[0-9a-f]{16}:[A-Za-z0-9_-]+`)

// Lines copies the log r to w line by line, each as soon as it is read, with the values o opens replaced by
// their texts; the ones it does not open stay, and are counted. A line of JSON stays one: a text is escaped for
// the string it stands in, also when the line is quoted in the JSON of another log.
func (o *Opener) Lines(w io.Writer, r io.Reader) (unopened int, err error) {
	in := bufio.NewReader(r)
	for {
		line, readErr := in.ReadBytes('\n')
		if len(line) > 0 {
			line = sealedValue.ReplaceAllFunc(line, func(match []byte) []byte {
				start := bytes.Index(match, []byte(prefix))
				text, err := o.Open(string(match[start:]))
				if err != nil {
					unopened++
					return match
				}
				return quoted(match[:start], text)
			})
			if _, err := w.Write(line); err != nil {
				return unopened, err
			}
		}
		if errors.Is(readErr, io.EOF) {
			return unopened, nil
		}
		if readErr != nil {
			return unopened, readErr
		}
	}
}

// quoted is text as it stands after open, what opens its string: a quote after 2^n-1 backslashes, for a string
// n levels of JSON deep. A value that is in no string becomes one, so that no text writes to a terminal as it is.
func quoted(open []byte, text string) []byte {
	if len(open) == 0 {
		return escaped(text)
	}
	s := []byte(text)
	for left := len(open); left > 0; left /= 2 {
		b := escaped(string(s))
		s = b[1 : len(b)-1]
	}
	return append(bytes.Clone(open), s...)
}

// escaped is s as a JSON string, readable: without the escapes HTML would need, and with every control
// character escaped (JSON lets those from U+007F to U+009F stand, which some terminals obey).
func escaped(s string) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string is always JSON
	out := bytes.TrimSuffix(b.Bytes(), []byte("\n"))
	if !bytes.ContainsFunc(out, unicode.IsControl) {
		return out
	}
	b = bytes.Buffer{}
	for _, r := range string(out) {
		if unicode.IsControl(r) {
			fmt.Fprintf(&b, `\u%04x`, r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.Bytes()
}

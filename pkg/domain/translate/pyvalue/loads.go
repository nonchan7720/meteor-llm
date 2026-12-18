package pyvalue

import (
	"fmt"
	"strings"
)

// JSONDecodeError is Python's json.JSONDecodeError: its message, and the position (in characters) it
// names in the document.
type JSONDecodeError struct {
	Msg          string
	Pos          int
	Line, Column int
}

// Error is str() of the error.
func (e *JSONDecodeError) Error() string {
	return fmt.Sprintf("%s: line %d column %d (char %d)", e.Msg, e.Line, e.Column, e.Pos)
}

// LoadsError is the error CPython's json.loads raises for the document s (its C scanner, as of 3.13),
// nil for a document it decodes. Python takes NaN, Infinity and -Infinity, which JSON has not.
// Nesting deep enough to exhaust Python's recursion limit is not reproduced.
func LoadsError(s string) *JSONDecodeError {
	doc := []rune(s)
	if len(doc) > 0 && doc[0] == '\ufeff' {
		return newDecodeError(doc, "Unexpected UTF-8 BOM (decode using utf-8-sig)", 0)
	}
	sc := scanner{doc: doc}
	end, err := sc.scanOnce(skipSpace(doc, 0))
	if err != nil {
		return err
	}
	if end = skipSpace(doc, end); end != len(doc) {
		return newDecodeError(doc, "Extra data", end)
	}
	return nil
}

func newDecodeError(doc []rune, msg string, pos int) *JSONDecodeError {
	before := doc[:pos]
	line := 1
	last := -1
	for i, r := range before {
		if r == '\n' {
			line++
			last = i
		}
	}
	return &JSONDecodeError{Msg: msg, Pos: pos, Line: line, Column: pos - last}
}

func isSpace(r rune) bool { return r == ' ' || r == '\t' || r == '\n' || r == '\r' }

func skipSpace(doc []rune, i int) int {
	for i < len(doc) && isSpace(doc[i]) {
		i++
	}
	return i
}

func isDigit(r rune) bool { return r >= '0' && r <= '9' }

// scanner is _json.c's scanner: each method returns the index after what it read.
type scanner struct{ doc []rune }

func (s *scanner) fail(msg string, pos int) (int, *JSONDecodeError) {
	return 0, newDecodeError(s.doc, msg, pos)
}

// has reports whether the document holds lit at i.
func (s *scanner) has(i int, lit string) bool {
	return strings.HasPrefix(string(s.doc[min(i, len(s.doc)):]), lit)
}

// scanOnce is scan_once_unicode; StopIteration becomes raw_decode's "Expecting value".
func (s *scanner) scanOnce(idx int) (int, *JSONDecodeError) {
	if idx >= len(s.doc) {
		return s.fail("Expecting value", idx)
	}
	n := len(s.doc)
	switch s.doc[idx] {
	case '"':
		return s.scanString(idx + 1)
	case '{':
		return s.parseObject(idx + 1)
	case '[':
		return s.parseArray(idx + 1)
	case 'n':
		if idx+3 < n && s.has(idx, "null") {
			return idx + 4, nil
		}
	case 't':
		if idx+3 < n && s.has(idx, "true") {
			return idx + 4, nil
		}
	case 'f':
		if idx+4 < n && s.has(idx, "false") {
			return idx + 5, nil
		}
	case 'N':
		if idx+2 < n && s.has(idx, "NaN") {
			return idx + 3, nil
		}
	case 'I':
		if idx+7 < n && s.has(idx, "Infinity") {
			return idx + 8, nil
		}
	case '-':
		if idx+8 < n && s.has(idx, "-Infinity") {
			return idx + 9, nil
		}
	}
	return s.matchNumber(idx)
}

// matchNumber is _match_number_unicode.
func (s *scanner) matchNumber(start int) (int, *JSONDecodeError) {
	doc, end := s.doc, len(s.doc)-1
	idx := start
	if doc[idx] == '-' {
		idx++
		if idx > end {
			return s.fail("Expecting value", start)
		}
	}
	switch c := doc[idx]; {
	case c >= '1' && c <= '9':
		idx++
		for idx <= end && isDigit(doc[idx]) {
			idx++
		}
	case c == '0':
		idx++
	default:
		return s.fail("Expecting value", start)
	}
	if idx < end && doc[idx] == '.' && isDigit(doc[idx+1]) {
		idx += 2
		for idx <= end && isDigit(doc[idx]) {
			idx++
		}
	}
	if idx < end && (doc[idx] == 'e' || doc[idx] == 'E') {
		eStart := idx
		idx++
		if idx < end && (doc[idx] == '-' || doc[idx] == '+') {
			idx++
		}
		for idx <= end && isDigit(doc[idx]) {
			idx++
		}
		if !isDigit(doc[idx-1]) {
			idx = eStart
		}
	}
	return idx, nil
}

// scanString is scanstring_unicode (strict): end is the index after the opening quote.
func (s *scanner) scanString(end int) (int, *JSONDecodeError) {
	doc, n := s.doc, len(s.doc)
	begin := end - 1
	for {
		var c rune
		next := end
		for ; next < n; next++ {
			c = doc[next]
			if c == '"' || c == '\\' {
				break
			}
			if c <= 0x1f {
				return s.fail("Invalid control character at", next)
			}
		}
		if next >= n || (c != '"' && c != '\\') {
			return s.fail("Unterminated string starting at", begin)
		}
		next++
		if c == '"' {
			return next, nil
		}
		if next == n {
			return s.fail("Unterminated string starting at", begin)
		}
		c = doc[next]
		if c != 'u' {
			end = next + 1
			if !strings.ContainsRune(`"\/bfnrt`, c) {
				return s.fail(`Invalid \escape`, end-2)
			}
			continue
		}
		next++
		end = next + 4
		if end > n {
			return s.fail(`Invalid \uXXXX escape`, next-1)
		}
		var u rune
		for ; next < end; next++ {
			d, ok := hexDigit(doc[next])
			if !ok {
				return s.fail(`Invalid \uXXXX escape`, end-5)
			}
			u = u<<4 | d
		}
		// a high surrogate followed by an escaped low one is a pair
		if u >= 0xd800 && u <= 0xdbff && end+6 < n && doc[next] == '\\' && doc[next+1] == 'u' {
			next += 2
			end += 6
			for ; next < end; next++ {
				if _, ok := hexDigit(doc[next]); !ok {
					return s.fail(`Invalid \uXXXX escape`, end-5)
				}
			}
		}
	}
}

func hexDigit(r rune) (rune, bool) {
	switch {
	case r >= '0' && r <= '9':
		return r - '0', true
	case r >= 'a' && r <= 'f':
		return r - 'a' + 10, true
	case r >= 'A' && r <= 'F':
		return r - 'A' + 10, true
	}
	return 0, false
}

// parseObject is _parse_object_unicode: idx is the index after '{'.
func (s *scanner) parseObject(idx int) (int, *JSONDecodeError) {
	doc, end := s.doc, len(s.doc)-1
	idx = skipSpace(doc, idx)
	if idx > end || doc[idx] != '}' {
		for {
			if idx > end || doc[idx] != '"' {
				return s.fail("Expecting property name enclosed in double quotes", idx)
			}
			next, err := s.scanString(idx + 1)
			if err != nil {
				return 0, err
			}
			idx = skipSpace(doc, next)
			if idx > end || doc[idx] != ':' {
				return s.fail("Expecting ':' delimiter", idx)
			}
			if idx, err = s.scanOnce(skipSpace(doc, idx+1)); err != nil {
				return 0, err
			}
			idx = skipSpace(doc, idx)
			if idx <= end && doc[idx] == '}' {
				break
			}
			if idx > end || doc[idx] != ',' {
				return s.fail("Expecting ',' delimiter", idx)
			}
			comma := idx
			idx = skipSpace(doc, idx+1)
			if idx <= end && doc[idx] == '}' {
				return s.fail("Illegal trailing comma before end of object", comma)
			}
		}
	}
	return idx + 1, nil
}

// parseArray is _parse_array_unicode: idx is the index after '['.
func (s *scanner) parseArray(idx int) (int, *JSONDecodeError) {
	doc, end := s.doc, len(s.doc)-1
	idx = skipSpace(doc, idx)
	if idx > end || doc[idx] != ']' {
		for {
			var err *JSONDecodeError
			if idx, err = s.scanOnce(idx); err != nil {
				return 0, err
			}
			idx = skipSpace(doc, idx)
			if idx <= end && doc[idx] == ']' {
				break
			}
			if idx > end || doc[idx] != ',' {
				return s.fail("Expecting ',' delimiter", idx)
			}
			comma := idx
			idx = skipSpace(doc, idx+1)
			if idx <= end && doc[idx] == ']' {
				return s.fail("Illegal trailing comma before end of array", comma)
			}
		}
	}
	return idx + 1, nil
}

// LoadsType is the Python type of the value json.loads makes of a document it decodes (LoadsError is
// nil): dict, list, str, int, float, bool or NoneType.
func LoadsType(doc string) string {
	doc = strings.Trim(doc, " \t\n\r")
	if doc == "" {
		return ""
	}
	switch doc[0] {
	case '{':
		return "dict"
	case '[':
		return "list"
	case '"':
		return "str"
	case 'n':
		return "NoneType"
	case 't', 'f':
		return "bool"
	case 'N', 'I':
		return "float"
	}
	if strings.ContainsAny(doc, ".eEI") {
		return "float"
	}
	return "int"
}

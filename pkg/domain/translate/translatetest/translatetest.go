// Package translatetest helps the translations' tests check the errors they fail with: LiteLLM's
// golden cases fix the status and class, and meteor-llm's own wording is kept in a golden file of
// its own.
package translatetest

import (
	"encoding/json"
	"errors"
	"flag"
	"maps"
	"os"
	"regexp"
	"slices"
	"sync"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

var update = flag.Bool("update", false, "rewrite the golden files of meteor-llm's error messages")

// pythonisms are what an error message must not say: the wording of Python's or LiteLLM's
// exceptions, which means nothing to a client of meteor-llm.
var pythonisms = regexp.MustCompile(`litellm\.|LiteLLM|NoneType|'(dict|list|str|int|float|bool)'|` +
	`object has no attribute|is not iterable|not subscriptable|has no len\(\)|must be a mapping|` +
	`invalid literal for int|validation error for|errors\.pydantic\.dev|Traceback|JSONDecodeError|` +
	`Expecting (value|property name)|got None|= ?(True|False)\b|modify_params|BedrockException`)

// Pythonisms reports the Python or LiteLLM wording msg holds, if any.
func Pythonisms(msg string) []string { return pythonisms.FindAllString(msg, -1) }

// Messages is a golden file of error messages by case name.
type Messages struct {
	path string
	mu   sync.Mutex
	want map[string]string
	got  map[string]string
}

// LoadMessages reads the golden file at path (testdata/messages.golden.json, say). With -update,
// the messages the test saw are written back to it once the test ends.
func LoadMessages(t *testing.T, path string) *Messages {
	t.Helper()
	m := &Messages{path: path, want: map[string]string{}, got: map[string]string{}}
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &m.want); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	case !errors.Is(err, os.ErrNotExist) || !*update:
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if !*update || t.Failed() {
			return
		}
		out := maps.Clone(m.want)
		maps.Copy(out, m.got)
		b, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	return m
}

// Check requires msg, the message of the error of case name, to be the golden one and to hold
// none of Python's or LiteLLM's wording.
func (m *Messages) Check(t *testing.T, name, msg string) {
	t.Helper()
	if p := Pythonisms(msg); len(p) > 0 {
		t.Errorf("%s: the message says %q: %s", name, p, msg)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.got[name] = msg
	if *update {
		return
	}
	want, ok := m.want[name]
	if !ok {
		t.Errorf("%s: no golden message (run go test -update): %s", name, msg)
		return
	}
	if msg != want {
		t.Errorf("%s: message\n got %s\nwant %s", name, msg, want)
	}
}

// Names are the cases of the golden file, sorted.
func (m *Messages) Names() []string { return slices.Sorted(maps.Keys(m.want)) }

// LiteLLMError is the failure of a golden case as LiteLLM answered it.
type LiteLLMError struct {
	Status  int
	Class   string // the class of LiteLLM's exception, "" if unknown
	Message string
}

// CheckError requires err to be a *hook.HTTPError that answers as LiteLLM's: the same status, the
// same class when LiteLLM's is one of its own, and the same stable code in the logs. It returns the
// message, for Messages.Check.
func CheckError(t *testing.T, err error, want LiteLLMError) string {
	t.Helper()
	he, ok := errors.AsType[*hook.HTTPError](err)
	if !ok {
		t.Fatalf("want an HTTP error %d (%s), got %v", want.Status, want.Class, err)
	}
	msg, _ := he.MessageAndFields()
	if he.StatusCode != want.Status {
		t.Errorf("status %d, want %d (%s)", he.StatusCode, want.Status, msg)
	}
	if he.Class != "" && want.Class != "" && he.Class != want.Class {
		t.Errorf("class %s, want %s (%s)", he.Class, want.Class, msg)
	}
	if g, w := callback.NormalizedError(he.StatusCode, he.Class, msg), callback.NormalizedError(want.Status, want.Class, want.Message); g != w {
		t.Errorf("logged as %s, LiteLLM's as %s\n ours %s\n LiteLLM's %s", g, w, msg, want.Message)
	}
	return msg
}

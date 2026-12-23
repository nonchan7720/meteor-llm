package pyyaml_test

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/pyyaml"
)

// refused are the documents PyYAML reads and Load does not.
var refused = []string{
	// half a surrogate pair is no text in UTF-8
	`a: "\ud83d\u0041"` + "\n",
	// go.yaml.in/yaml takes no indentation indicator above 9, which a block scalar that starts with a tab needs
	"k:\n  |\n              \tx\n",
}

// TestLoad compares Load with PyYAML itself (testdata/gen/documents.py).
func TestLoad(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("testdata/documents.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Cases []struct {
			Document, Base64, Error string
			Value                   any
		}
	}
	if err := json.Unmarshal(b, &golden); err != nil || len(golden.Cases) < 200 {
		t.Fatal(len(golden.Cases), err)
	}
	for _, c := range golden.Cases {
		doc := []byte(c.Document)
		if c.Base64 != "" {
			if doc, err = base64.StdEncoding.DecodeString(c.Base64); err != nil {
				t.Fatal(err)
			}
		}
		n, err := pyyaml.Load(doc)
		if c.Error != "" {
			if err == nil {
				t.Errorf("%q: %v, PyYAML: %s", doc, err, c.Error)
			}
			continue
		}
		if slices.Contains(refused, c.Document) {
			if err == nil {
				t.Errorf("%q: read", doc)
			}
			continue
		}
		want, _ := json.Marshal(c.Value)
		got, _ := json.Marshal(typed(n))
		if err != nil || string(got) != string(want) {
			t.Errorf("%q: %v\ngot  %s\nwant %s", doc, err, got, want)
		}
	}
}

// typed is n as documents.py writes a value.
func typed(n *yaml.Node) any {
	if n == nil {
		return []any{"null", "null"}
	}
	tag := strings.TrimPrefix(strings.TrimPrefix(n.Tag, "!!"), "python/")
	items := []any{}
	switch n.Kind {
	case yaml.SequenceNode:
		for _, c := range n.Content {
			items = append(items, typed(c))
		}
	case yaml.MappingNode:
		for i := 0; i < len(n.Content); i += 2 {
			if tag == "set" {
				items = append(items, typed(n.Content[i]))
			} else {
				items = append(items, []any{typed(n.Content[i]), typed(n.Content[i+1])})
			}
		}
	default:
		return []any{tag, n.Value}
	}
	return []any{tag, items}
}

// A small document whose aliases stand for a large one is refused.
func TestLoadBoundsAliases(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	b.WriteString("a0: &a0 [x, x, x, x, x, x, x, x, x, x]\n")
	for i := '1'; i <= '9'; i++ {
		p := "*a" + string(i-1)
		b.WriteString("a" + string(i) + ": &a" + string(i) + " [" + strings.Repeat(p+", ", 9) + p + "]\n")
	}
	if _, err := pyyaml.Load([]byte(b.String())); err == nil {
		t.Error("read")
	}
	for _, doc := range []string{"a: &a [*a]\n", "a: &a {b: *a}\n", "a: &a {<<: *a}\n"} {
		if _, err := pyyaml.Load([]byte(doc)); err == nil {
			t.Errorf("%q: read", doc)
		}
	}
}

// An error tells where a value is, and not what it is: it may be a secret written without its quotes.
func TestErrorsDoNotShowTheText(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"!!int sk-918273", "!!float sk-918273", "!!bool sk-918273", "!!timestamp sk-918273", "!!binary sk-9182733", "!sk-918273 x", "!!sk-918273 x",
		"*sk-918273", "&sk-918273 [&sk-918273 x]", `"sk-918273\q"`, "'sk-918273", "[sk-918273", "sk-918273: x", "@sk-918273", "%sk-918273", "\tsk-918273: x", "{sk-918273: x]", "!<sk-918273 x",
		"2024-13-91T10:91:82", "!!null [sk-918273]", "!!set sk-918273", "!!omap sk-918273", "{? [sk-918273] : x}", "{<<: sk-918273}", "sk-918273\n---\nb: 1", "\"sk-918273\x01\""} {
		_, err := pyyaml.Load([]byte("a: 1\nkey: " + value + "\n"))
		if err == nil || strings.Contains(err.Error(), "918273") || strings.Contains(err.Error(), "91") || !strings.Contains(err.Error(), "line ") {
			t.Errorf("%q: err = %v", value, err)
		}
	}
}

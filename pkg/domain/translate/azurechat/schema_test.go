package azurechat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyregex"
)

type schemaGolden struct {
	Regex []struct {
		Pattern string `json:"pattern"`
		Python  bool   `json:"python"`
	} `json:"regex"`
	Schemas []struct {
		Name   string         `json:"name"`
		Schema map[string]any `json:"schema"`
		Want   map[string]any `json:"want"`
	} `json:"schemas"`
}

// regexDeviations are the regexes pyregex answers otherwise than Python's re, and why.
var regexDeviations = map[string]string{
	`\N{NO SUCH NAME}`: "Go has no table of Unicode character names: any name spelled as one is taken",
}

func loadSchemaGolden(t *testing.T) schemaGolden {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "schemas.json"))
	if err != nil {
		t.Fatal(err)
	}
	var g schemaGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

// TestPythonRegexCorpus holds pyregex to Python's re on the corpus of testdata/gen/schemas.py.
func TestPythonRegexCorpus(t *testing.T) {
	for _, c := range loadSchemaGolden(t).Regex {
		got := pyregex.Compiles(c.Pattern)
		if reason, ok := regexDeviations[c.Pattern]; ok {
			if got == c.Python {
				t.Errorf("%q now matches Python: remove it from regexDeviations", c.Pattern)
			}
			t.Logf("known deviation for %q: %s", c.Pattern, reason)
			continue
		}
		if got != c.Python {
			t.Errorf("Compiles(%q) = %v, Python's re says %v", c.Pattern, got, c.Python)
		}
	}
}

func TestGoldenSchemas(t *testing.T) {
	for _, c := range loadSchemaGolden(t).Schemas {
		t.Run(c.Name, func(t *testing.T) {
			got := sanitizeSchema(c.Schema)
			if !reflect.DeepEqual(normalizeJSON(t, got), normalizeJSON(t, c.Want)) {
				g, _ := json.Marshal(got)
				w, _ := json.Marshal(c.Want)
				t.Errorf("mismatch\n got: %s\nwant: %s", g, w)
			}
		})
	}
}

// normalizeJSON is v as encoding/json decodes it.
func normalizeJSON(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

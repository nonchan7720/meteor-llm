package mask_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/mask"
)

func TestText(t *testing.T) {
	t.Parallel()
	const out = mask.Redacted
	for name, c := range map[string]struct {
		words      []string
		text, want string
	}{
		"case":              {[]string{"John Smith"}, "JOHN SMITH and john smith", out + " and " + out},
		"case, not ASCII":   {[]string{"Émile Zola"}, "ÉMILE ZOLA", out},
		"spaces":            {[]string{"John Smith"}, "John  Smith", out},
		"spaces, of it":     {[]string{"John  \n Smith"}, "John Smith", out},
		"line break":        {[]string{"John Smith"}, "a John\nSmith b", "a " + out + " b"},
		"no-break space":    {[]string{"John Smith"}, "John\u00a0Smith", out},
		"in a name":         {[]string{"John Smith"}, "user_John Smith_1", "user_" + out + "_1"},
		"in a word":         {[]string{"John Smith"}, "xJohn Smithson", "x" + out + "son"},
		"in an address":     {[]string{"John Smith"}, "John.Smith@example.com", out + "@example.com"},
		"no space":          {[]string{"John Smith"}, "JohnSmith John, then Smith", "JohnSmith John, then Smith"},
		"unspaced, space":   {[]string{"山田太郎"}, "私は山田 太郎です", "私は" + out + "です"},
		"unspaced, none":    {[]string{"山田　太郎"}, "山田太郎と山田 太郎", out + "と" + out},
		"unspaced, length":  {[]string{"ヤマダ ハナコ"}, "ヤマダハナコー", out + "ー"},
		"JSON escape":       {[]string{"John Smith"}, `{"q":"John\u0020Smith"}`, `{"q":"` + out + `"}`},
		"JSON line break":   {[]string{"John Smith"}, `{"q":"John\nSmith"}`, `{"q":"` + out + `"}`},
		"JSON in JSON":      {[]string{"John Smith"}, `{"q":"{\"n\":\"John\\u0020Smith\"}"}`, `{"q":"{\"n\":\"` + out + `\"}"}`},
		"JSON letters":      {[]string{"山田太郎"}, `"\u5c71\u7530\u592a\u90ce"`, `"` + out + `"`},
		"JSON pair":         {[]string{"𠮷野家"}, `"\ud842\udfb7\u91ce\u5bb6"`, `"` + out + `"`},
		"short after break": {[]string{"Zoe"}, `"\nZoe"`, `"\n` + out + `"`},
		"no escape":         {[]string{"nick"}, `C:\nick`, `C:\` + out},
		"URL":               {[]string{"John Smith"}, "https://a.b/John%20Smith?q=john+smith", "https://a.b/" + out + "?q=" + out},
		"URL letters":       {[]string{"山田"}, "https://a.b/%E5%B1%B1%E7%94%B0/", "https://a.b/" + out + "/"},
		"short":             {[]string{"Zoe", "42"}, "Zoey is 1420, zoe_1 is 42.", "Zoey is 1420, " + out + "_1 is " + out + "."},
		"overlapping":       {[]string{"John Smith", "Smith Jones Ltd"}, "John Smith Jones Ltd", out},
		"a broken escape":   {[]string{"John Smith"}, `100% \ud842 \u12 %zz %E5 \`, `100% \ud842 \u12 %zz %E5 \`},
		"nothing to find":   {[]string{" ", ""}, "a b", "a b"},
	} {
		if got := mask.New(c.words).Text(c.text); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}

// Only the fields that name things of an API are left as they are, at their places in it.
func TestValue(t *testing.T) {
	t.Parallel()
	m := mask.New([]string{"John Smith", "Zoe", "4", "user"})
	for in, want := range map[string]string{
		`{"model":"gpt-4","messages":[{"role":"user","content":[{"type":"text","text":"Zoe"}]}],"max_tokens":4}`:                             `{"model":"gpt-4","messages":[{"role":"user","content":[{"type":"text","text":"[REDACTED]"}]}],"max_tokens":4}`,
		`{"content":[{"type":"tool_use","id":"Zoe","name":"mail","input":{"action":"email John Smith","type":"Zoe","Zoe":4}}]}`:              `{"content":[{"type":"tool_use","id":"Zoe","name":"mail","input":{"action":"email [REDACTED]","type":"[REDACTED]","[REDACTED]":"[REDACTED]"}}]}`,
		`{"messages":[{"role":"tool","tool_call_id":"John Smith","content":"4"}],"metadata":{"id":"Zoe","role":"John Smith"}}`:               `{"messages":[{"role":"tool","tool_call_id":"[REDACTED]","content":"[REDACTED]"}],"metadata":{"id":"[REDACTED]","role":"[REDACTED]"}}`,
		`{"output":[{"type":"function_call","call_id":"c","arguments":"{\"age\":4,\"n\":\"Zoe\"}"}]}`:                                        `{"output":[{"type":"function_call","call_id":"c","arguments":"{\"age\":\"[REDACTED]\",\"n\":\"[REDACTED]\"}"}]}`,
		`{"choices":[{"finish_reason":"stop","message":{"tool_calls":[{"id":"4","function":{"name":"f","arguments":"{\"q\":\"Zoe\"}"}}]}}]}`: `{"choices":[{"finish_reason":"stop","message":{"tool_calls":[{"id":"4","function":{"name":"f","arguments":"{\"q\":\"[REDACTED]\"}"}}]}}]}`,
		`{"usage":{"input_tokens":4,"details":{"cached_tokens":4}},"John Smith":true}`:                                                       `{"usage":{"input_tokens":4,"details":{"cached_tokens":4}},"[REDACTED]":true}`,
	} {
		var v, wanted any
		if err := json.Unmarshal([]byte(in), &v); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(want), &wanted); err != nil {
			t.Fatal(err)
		}
		if got := m.Value(v); !reflect.DeepEqual(got, wanted) {
			b, _ := json.Marshal(got)
			t.Errorf("%s:\ngot  %s\nwant %s", in, b, want)
		}
	}
	finding := map[string]any{"action": "Zoe", "assessments": []any{map[string]any{"type": "NAME", "action": "Zoe", "count": 4.0, "text": "Zoe"}}}
	want := map[string]any{"action": "Zoe", "assessments": []any{map[string]any{"type": "NAME", "action": "Zoe", "count": 4.0, "text": mask.Redacted}}}
	if got := m.Finding(finding); !reflect.DeepEqual(got, want) {
		t.Errorf("finding: %v", got)
	}
	typed := []string{"fine"}
	if got, ok := m.Value(typed).([]string); !ok || got[0] != "fine" {
		t.Error("a value of another type without the words changed")
	}
	if got := m.Value(map[string]string{"a": "Zoe"}); !reflect.DeepEqual(got, map[string]any{"a": mask.Redacted}) {
		t.Errorf("a value of another type: %v", got)
	}
}

package mask_test

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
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
		"no space":          {[]string{"John Smith"}, "JohnSmith John, then Smith", out + " John, then Smith"},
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

// The spellings of a word are the word, in any form Unicode has for its characters and whatever parts it.
func TestSpellings(t *testing.T) {
	t.Parallel()
	const out = mask.Redacted
	for word, texts := range map[string][]string{
		"José García":             {"Jose\u0301 Garci\u0301a", "JOSÉ\u00a0GARCÍA", "José_García", "Jose Garcia", "JOSE GARCIA"},
		"Jose\u0301 Garci\u0301a": {"José García"},
		"John Smith": {
			"Ｊｏｈｎ　Ｓｍｉｔｈ", "John/Smith", "john:smith", "John'Smith", "John(Smith", "John=Smith", "JohnSmith", "John&nbsp;Smith",
			"John&#32;Smith", "John, Smith", "John\u200bSmith", "Jo\u00adhn Smith", "John -- Smith",
		},
		"Jose Garcia":           {"José García", "Jose\u0301 Garci\u0301a"},
		"Nguyen Van Thi":        {"Nguyễn Văn Thị"},
		"ヤマダ タロウ":               {"ﾔﾏﾀﾞ ﾀﾛｳ", "ﾔﾏﾀﾞﾀﾛｳ", "ヤマタ\u3099 タロウ", "ヤマダ・タロウ"},
		"42":                    {"４２", "42"},
		"O'Brien-Jones":         {"O'Brien Jones", "O’Brien‐Jones", "OBrien Jones", `O\'Brien-Jones`, "O&#39;Brien-Jones"},
		"Zoe-7f3a":              {"ZOE 7F3A", "zoe_7f3a", "Zoe7f3a"},
		`DOMAIN\jsmith`:         {`DOMAIN\jsmith`, `DOMAIN\\jsmith`, `domain\\\\JSMITH`},
		`a\jsmith@b.io`:         {`a\jsmith@b.io`, `a\\jsmith@b.io`, `a\\\\jsmith%40b.io`},
		"0123456@789":           {"0123456@789"},
		"+1 555 123 4567":       {"15551234567", "1-555-123-4567", "1 (555) 123 4567", "１５５５１２３４５６７", "1.555.123.4567"},
		"4111111111111111":      {"4111 1111 1111 1111", "4111-1111-1111-1111"},
		"Straße 7":              {"STRASSE 7", "strasse 7", "STRAẞE 7"},
		"İstanbul Ofisi":        {"istanbul ofisi", "i\u0307stanbul ofisi", "ISTANBUL OFISI", "İSTANBUL OFİSİ"},
		"ΣΊΣΥΦΟΣ ΑΒ":            {"Σίσυφος αβ"},
		"김철수":                   {"김철수", "\u1100\u1175\u11b7\u110e\u1165\u11af\u1109\u116e", "김 철수"},
		"ﬁona ﬁtzgerald":        {"Fiona Fitzgerald"},
		"Vi\u1ec7t Nguy\u1ec5n": {"Vie\u0323\u0302t Nguye\u0302\u0303n", "Vie\u0302\u0323t Nguye\u0302\u0303n"},
	} {
		m := mask.New([]string{word})
		for _, text := range texts {
			if got := m.Text("“" + text + "”, é"); got != "“"+out+"”, é" {
				t.Errorf("%q: got %q for %q", word, got, text)
			}
		}
	}
	for word, text := range map[string]string{
		"john.smith@example.com": "john.smith+tag@example.com johnsmith@example.com",
		"ヤマタ":                    "ヤマダ",
		"가나":                     "가난",
		"12345":                  "1 2 345",
	} {
		if got := mask.New([]string{word}).Text(text); got != text {
			t.Errorf("%q: got %q for %q", word, got, text)
		}
	}
	if got := mask.Client([]string{"Jose Garcia"}).Text("José García"); got != "José García" {
		t.Errorf("a client got %q", got)
	}
}

// A text twice as long takes twice as long, however its words and those that are masked repeat.
func TestLongTexts(t *testing.T) {
	t.Parallel()
	var alike []string
	for i := range 200 {
		alike = append(alike, fmt.Sprintf("a%03d aaaaaaa", i))
	}
	for name, c := range map[string]struct {
		words []string
		text  string
		most  int // steps of a character
	}{
		"a repeated word":            {[]string{strings.Repeat("a ", 500)}, "a ", 20},
		"a repeated word, not whole": {[]string{strings.Repeat("a ", 500) + "b"}, "a ", 20},
		"words that start alike":     {alike, "a", 100},
		"backslashes":                {[]string{"John Smith", `a\b@c.d`}, `\`, 0},
	} {
		m := mask.New(c.words)
		steps := func(n int) int { return m.Steps(strings.Repeat(c.text, n)) }
		few, many := steps(4000), steps(8000)
		if many > 2*few+few/10+100 || many > c.most*8000*len(c.text)+100 {
			t.Errorf("%s: %d steps, and %d of a text twice as long", name, few, many)
		}
	}
}

// The words are found as they are one by one, whatever they have in common.
func TestManyWords(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // the same texts each time
	text := func(n int) string {
		var b strings.Builder
		for range n {
			b.WriteString([]string{"a", "b", "A", "é", "1", "2", "山", "田", " ", "-", "@", "x", `\`}[random.IntN(13)])
		}
		return b.String()
	}
	for range 3000 {
		var words []string
		for range 1 + random.IntN(30) {
			words = append(words, text(1+random.IntN(12)))
		}
		in := text(60)
		for _, of := range []func([]string) *mask.Mask{mask.New, mask.Client} {
			got := of(words).Places(in)
			var want [][2]int
			for _, w := range words {
				want = append(want, of([]string{w}).Places(in)...)
			}
			for i := range in {
				covered := func(at [][2]int) bool {
					return slices.ContainsFunc(at, func(p [2]int) bool { return p[0] <= i && i < p[1] })
				}
				if covered(got) != covered(want) {
					t.Fatalf("%q in %q: %v, one by one %v", words, in, got, want)
				}
			}
		}
	}
}

// A client gets the common words that a short word is in, or is but for its case; a log does not.
func TestClient(t *testing.T) {
	t.Parallel()
	const out = mask.Redacted
	words := []string{"Will", "林", "山田", "John Smith", "Ann-Li", "9f3"}
	for text, want := range map[string][2]string{
		"goodwill, it will rain, says Will": {"goodwill, it will rain, says " + out, "goodwill, it " + out + " rain, says " + out},
		"森林と林":                              {"森林と林", "森" + out + "と" + out},
		"「林」 林.":                            {"「" + out + "」 " + out + ".", "「" + out + "」 " + out + "."},
		"私は山田です":                            {"私は" + out + "です", "私は" + out + "です"},
		"JOHN SMITH":                        {out, out},
		"Ann Li, ann-li, AnnLi":             {out + ", " + out + ", " + out, out + ", " + out + ", " + out},
	} {
		if got := mask.Client(words).Text(text); got != want[0] {
			t.Errorf("client: %q: got %q, want %q", text, got, want[0])
		}
		if got := mask.New(words).Text(text); got != want[1] {
			t.Errorf("log: %q: got %q, want %q", text, got, want[1])
		}
	}
	in := map[string]any{
		"type": "web_search_result", "encrypted_content": "a/Will+9f3", "encrypted_index": "Will", "signature": "Will", "title": "Will",
		"source":     map[string]any{"type": "base64", "data": "Will"},
		"document":   map[string]any{"source": map[string]any{"type": "text", "data": "Will"}, "score": 9.0},
		"attributes": map[string]any{"id": "Will", "signature": "Will", "data": "Will"},
		"results":    []any{map[string]any{"file_id": "Will", "text": "Will"}},
	}
	want := map[string]any{
		"type": "web_search_result", "encrypted_content": "a/Will+9f3", "encrypted_index": "Will", "signature": "Will", "title": out,
		"source":     map[string]any{"type": "base64", "data": "Will"},
		"document":   map[string]any{"source": map[string]any{"type": "text", "data": out}, "score": 9.0},
		"attributes": map[string]any{"id": out, "signature": out, "data": out},
		"results":    []any{map[string]any{"file_id": "Will", "text": out}},
	}
	if got := mask.Client(words).Value(in); !reflect.DeepEqual(got, want) {
		t.Errorf("client: got %v", got)
	}
	logged, _ := mask.New(words).Value(in).(map[string]any)
	if logged["encrypted_content"] != "a/"+out+"+"+out || logged["encrypted_index"] != out || logged["signature"] != out {
		t.Errorf("log: got %v", logged)
	}
	if mask.Client(nil) != nil {
		t.Error("a mask of nothing")
	}
}

// Two fields whose names are one once they are masked are both kept.
func TestEqualNames(t *testing.T) {
	t.Parallel()
	m := mask.New([]string{"John Smith", "Jane Miller", "77"})
	want := map[string]any{"[REDACTED]": 1.0, "[REDACTED] 2": 2.0, "[REDACTED] 3": 3.0}
	if got := m.Free(map[string]any{"Jane Miller": 2.0, "John Smith": 3.0, "[REDACTED]": 1.0}); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	for in, want := range map[string]string{
		`{"John Smith": {"a": 1}, "b": [1, 77, null], "Jane Miller": "<x>"}`: `{"[REDACTED]": {"a": 1}, "b": [1, "[REDACTED]", null], "[REDACTED] 2": "<x>"}`,
		`{"John Smith": 1.50, "b": 77}`:                                      `{"[REDACTED]": 1.50, "b": "[REDACTED]"}`,
		`{"John Smith": 1.50}`:                                               `{"[REDACTED]": 1.50}`,
		`{"a": 1, "a": "John Smith"}`:                                        `{"a": 1, "a": "[REDACTED]"}`,
	} {
		if got := m.Free(in); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}

// What a tool is called with stays JSON, with the names that the tool declares and the rest as it is written.
func TestArguments(t *testing.T) {
	t.Parallel()
	m, declared := mask.Client([]string{"John Smith", "Jane Miller", "77"}), map[string]bool{"John Smith": true}
	for in, want := range map[string]string{
		`{"Jane Miller":1, "77":{"John Smith":2}, "[REDACTED]":3, "a":4, "a":5}`: `{"[REDACTED]":1, "[REDACTED] 2":{"John Smith":2}, "[REDACTED] 3":3, "a":4, "a":5}`,
		`{"John Smith": {"to":"John\u0020Smith", "n": [77, 1.50, null, true]}}`:  `{"John Smith": {"to":"[REDACTED]", "n": ["[REDACTED]", 1.50, null, true]}}`,
		`{"a":"\u00e9 <b>","q":"JOHN SMITH & \"Jane\\nMiller\""}`:                `{"a":"\u00e9 <b>","q":"[REDACTED] & \"[REDACTED]\""}`,
		`{"body":"{\"John Smith\":\"to Jane Miller\"}"}`:                         `{"body":"{\"[REDACTED]\":\"to [REDACTED]\"}"}`,
		`{"names":["x John", "Smith y"],"John":"Smith"}`:                         `{"names":["[REDACTED]", "[REDACTED]"],"John":"[REDACTED]"}`,
		` {"n":77}`:           ` {"n":"[REDACTED]"}`,
		`77`:                  `"[REDACTED]"`,
		` {"to":"John Smith`:  ` {"to":"[REDACTED]`,
		`print("John Smith")`: `print("[REDACTED]")`,
		`{"to":"John"}`:       `{"to":"John"}`,
	} {
		got, _ := m.Arguments(in, declared).(string)
		if got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
		if json.Valid([]byte(in)) && !json.Valid([]byte(got)) {
			t.Errorf("no JSON: %s", got)
		}
	}
	if got := m.Arguments(map[string]any{"John Smith": 1.0, "Jane Miller": 2.0}, nil); !reflect.DeepEqual(got, map[string]any{"[REDACTED]": json.Number("2"), "[REDACTED] 2": json.Number("1")}) {
		t.Errorf("got %v", got)
	}
	in := map[string]any{"John Smith": []any{"to John Smith", 77.0, 2.0}}
	want := map[string]any{"John Smith": []any{"to [REDACTED]", "[REDACTED]", json.Number("2")}}
	if got := m.Arguments(in, declared); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	if got := m.Arguments(map[string]any{"a": 2.0}, nil); !reflect.DeepEqual(got, map[string]any{"a": 2.0}) {
		t.Errorf("got %v", got)
	}
	if got := m.Arguments(77.0, nil); got != mask.Redacted {
		t.Errorf("got %v", got)
	}
	var none *mask.Mask
	if got := none.Arguments("77", nil); got != "77" {
		t.Errorf("got %v", got)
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

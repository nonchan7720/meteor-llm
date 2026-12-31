package decisions_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/decisions"
	"github.com/nonchan7720/meteor-llm/pkg/domain/decisions/localjev"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

func prepare(t *testing.T, body string, opts decisions.Options) (*decisions.Call, error) {
	t.Helper()
	b, err := decisions.ParseBody([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.CheckBeforeRouting(); err != nil {
		t.Fatal(err)
	}
	req, err := b.Validate(opts)
	if err != nil {
		return nil, err
	}
	return req.Prepare()
}

func httpError(t *testing.T, err error) *hook.HTTPError {
	t.Helper()
	he, ok := errors.AsType[*hook.HTTPError](err)
	if !ok {
		t.Fatalf("want an HTTP error, got %v", err)
	}
	return he
}

var localJev = decisions.Deployment{Provider: decisions.ProviderLocalJev, Model: "localjev/gpt", UpstreamModel: "gpt"}

func TestLocalJevStateAndQuestions(t *testing.T) {
	call, err := prepare(t, `{"model":"m","state":{"b":1.50,"a":"é"},"questions":{
		"z":{"type":"choice","instructions":"which?","criteria":{"x":null,"y":{"k":"v"}},"extra":1},
		"a":{"type":"noul","instructions":null,"criteria":{"true":"yes"}},
		"s":{"type":"score","criteria":["lo","hi"]}}}`, decisions.Options{Deployment: localJev})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(call.State()), `{"b":1.5,"a":"é"}`; got != want {
		t.Errorf("state %s, want %s", got, want)
	}
	// \u escapes up to \uffff, and surrogate pairs, read as the characters they name
	escaped, err := prepare(t, `{"model":"m","state":"\uffff\u00e9\ud83d\ude00","questions":{
		"a":{"type":"noul","instructions":"ok?"}}}`, decisions.Options{Deployment: localJev})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(escaped.State()), "\"\uffffé😀\""; got != want {
		t.Errorf("state %q, want %q", got, want)
	}
	// a number too large for a float stays one, in JSON LocalJev reads
	overflow, err := prepare(t, `{"model":"m","state":{"big":1e400,"small":-1e400,"list":[1E+999]},"questions":{
		"a":{"type":"noul","instructions":"ok?"}}}`, decisions.Options{Deployment: localJev})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(overflow.State()), `{"big":1e999,"small":-1e999,"list":[1e999]}`; got != want {
		t.Errorf("state %s, want %s", got, want)
	}
	if msg, err := localjev.StateMessage(overflow.State()); err != nil || msg != "<document>\n"+`{"big":null,"small":null,"list":[null]}`+"\n</document>" {
		t.Errorf("LocalJev's state message %q, %v; want JSON.stringify's nulls", msg, err)
	}
	// and so in a question
	bigQuestion, err := prepare(t, `{"model":"m","state":"x","questions":{
		"a":{"type":"noul","instructions":{"limit":1e400},"criteria":{"true":[-1e400]}}}}`, decisions.Options{Deployment: localJev})
	if err != nil {
		t.Fatal(err)
	}
	if q := bigQuestion.Questions(); len(q) != 1 || string(q[0].Instructions) != `{"limit":1e999}` || string(q[0].Criteria) != `{"true":[-1e999]}` {
		t.Errorf("questions %s", q)
	}
	got := call.Questions()
	want := []struct{ name, typ, instructions, criteria string }{
		{"z", "choice", `"which?"`, `{"x":null,"y":{"k":"v"}}`},
		{"a", "noul", "", `{"true":"yes"}`},
		{"s", "score", "", `["lo","hi"]`},
	}
	if len(got) != len(want) {
		t.Fatalf("questions %+v", got)
	}
	for i, w := range want {
		g := got[i]
		if g.Name != w.name || g.Type != w.typ || string(g.Instructions) != w.instructions || string(g.Criteria) != w.criteria {
			t.Errorf("question %d: %s %s %s %s, want %+v", i, g.Name, g.Type, g.Instructions, g.Criteria, w)
		}
		if w.instructions == "" && g.Instructions != nil || w.criteria == "" && g.Criteria != nil {
			t.Errorf("question %d: want nil members, got %+v", i, g)
		}
	}
}

func TestLocalJevRefusesOptIns(t *testing.T) {
	const asset = `{"format":"png","data_base64":"iVBORw0KGgo="}`
	box := `"b":{"type":"box","instructions":"the mug"}`
	noul := `"n":{"type":"noul","instructions":"yes?"}`
	images := map[string][]string{decisions.DangerZonePrefix + "images": {"true"}}
	for _, c := range []struct {
		name, body string
		want       string // the parameters the error names
	}{
		{"box", `{"state":"s","questions":{` + box + `,` + noul + `}}`, "['box questions']"},
		{"assets", `{"state":"s","questions":{` + noul + `},"assets":{"photo":` + asset + `}}`, "['assets']"},
		{"images", `{"state":"s","questions":{` + noul + `},"images":["https://example.com/a.png"]}`, "['images']"},
		{"audio", `{"state":"s","questions":{` + noul + `},"audio":["data:audio/mpeg;base64,AAAA"]}`, "['audio']"},
		{"videos", `{"state":"s","questions":{` + noul + `},"videos":["data:video/mp4;base64,AAAA"]}`, "['videos']"},
		{"safety_identifier", `{"state":"s","questions":{` + noul + `},"safety_identifier":"u"}`, "['safety_identifier']"},
		{"all", `{"state":"s","questions":{` + box + `},"safety_identifier":"u","assets":{"photo":` + asset +
			`},"audio":["data:audio/mpeg;base64,AAAA"]}`, "['safety_identifier', 'assets', 'box questions', 'audio']"},
	} {
		t.Run(c.name, func(t *testing.T) {
			// the danger-zone header opts in on TypeSafe only
			_, err := prepare(t, c.body, decisions.Options{Deployment: localJev, ClientHeaders: http.Header(images)})
			he := httpError(t, err)
			msg, _ := he.MessageAndFields()
			if he.StatusCode != 400 || he.Class != "UnsupportedParamsError" ||
				!strings.HasPrefix(msg, "localjev does not support parameters: "+c.want+", for model=localjev/gpt.") {
				t.Errorf("%d %s %s", he.StatusCode, he.Class, msg)
			}
		})
	}
}

func TestLocalJevDropsOptIns(t *testing.T) {
	call, err := prepare(t, `{"state":"s","questions":{"b":{"type":"box","instructions":"the mug"},
		"n":{"type":"noul","instructions":"yes?"}},"safety_identifier":"u",
		"assets":{"photo":{"format":"png","data_base64":"iVBORw0KGgo="}},"audio":["data:audio/mpeg;base64,AAAA"]}`,
		decisions.Options{Deployment: localJev, DropParams: true})
	if err != nil {
		t.Fatal(err)
	}
	if q := call.Questions(); len(q) != 1 || q[0].Name != "n" {
		t.Errorf("questions %+v", q)
	}
	if got, err := call.UpstreamBody(); err != nil || string(got) != `{"model":"gpt","state":"s","questions":{"n":{"type":"noul","instructions":"yes?"}}}` {
		t.Errorf("body %s, %v", got, err)
	}
	resp, err := call.ParseResponse([]byte(`{"answers":{"n":{"type":"noul","noul":0.5},"b":{"type":"box","box":{"top":0,"bottom":1,"left":0,"right":1},"confidence":1}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(resp.Body), `{"model":null,"answers":{"n":{"type":"noul","noul":0.5}},"usage":null}`; got != want {
		t.Errorf("response %s, want %s", got, want)
	}

	_, err = prepare(t, `{"state":"s","questions":{"b":{"type":"box","instructions":"the mug"}}}`,
		decisions.Options{Deployment: localJev, DropParams: true})
	he := httpError(t, err)
	if msg, _ := he.MessageAndFields(); he.StatusCode != 400 || !strings.HasSuffix(msg, "dropping them leaves no questions to answer") {
		t.Errorf("%d %s", he.StatusCode, msg)
	}
}

func TestUsage(t *testing.T) {
	var none *decisions.Usage
	if p, c, total := none.Tokens(); p != 0 || c != 0 || total != 0 {
		t.Errorf("no usage: %d %d %d", p, c, total)
	}
	call, err := prepare(t, `{"state":"s","questions":{"n":{"type":"noul","instructions":"q"}}}`, decisions.Options{Deployment: localJev})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		reply string
		cost  *float64
	}{
		{`{"answers":{},"usage":{"input_tokens":3,"output_tokens":4,"cost":0.25}}`, new(0.25)},
		{`{"answers":{},"usage":{"input_tokens":3,"output_tokens":4,"cost":true}}`, new(1.0)},
		{`{"answers":{},"usage":{"input_tokens":3,"output_tokens":4,"cost":"0.25"}}`, nil},
		{`{"answers":{},"usage":{"input_tokens":3,"output_tokens":4,"cost":1e400}}`, new(math.Inf(1))},
		{`{"answers":{},"usage":{"input_tokens":3,"output_tokens":4,"cost":Infinity}}`, new(math.Inf(1))},
		{`{"answers":{},"usage":{"input_tokens":"3.0","output_tokens":"4.00"}}`, nil},
	} {
		resp, err := call.ParseResponse([]byte(c.reply))
		if err != nil {
			t.Fatal(err)
		}
		if p, comp, total := resp.Usage.Tokens(); p != 3 || comp != 4 || total != 7 {
			t.Errorf("%s: tokens %d %d %d", c.reply, p, comp, total)
		}
		if (c.cost == nil) != (resp.Usage.Cost == nil) || c.cost != nil && *c.cost != *resp.Usage.Cost {
			t.Errorf("%s: cost %v", c.reply, resp.Usage.Cost)
		}
	}
}

// orjson writes no integer beyond 64 bits (signed or not), wherever the client's body has it; one that
// LiteLLM leaves out does not matter.
func TestUnwritable(t *testing.T) {
	call, err := prepare(t, `{"state":"s","questions":{"n":{"type":"noul","instructions":"q"}}}`, decisions.Options{Deployment: localJev})
	if err != nil {
		t.Fatal(err)
	}
	for reply, want := range map[string]bool{
		`{"answers":{},"x":18446744073709551615}`:                             false,
		`{"answers":{},"x":-9223372036854775808}`:                             false,
		`{"answers":{},"x":1e30}`:                                             false,
		`{"answers":{},"x":18446744073709551616}`:                             true,
		`{"answers":{},"x":[{"y":-9223372036854775809}]}`:                     true,
		`{"answers":{"n":{"type":"noul","noul":18446744073709551616}}}`:       false,
		`{"answers":{"n":{"type":"noul","noul":1,"y":18446744073709551616}}}`: true,
		`{"answers":{"o":{"type":"noul","noul":1,"y":18446744073709551616}}}`: false,
		`{"answers":{},"usage":{"cached_tokens":18446744073709551616}}`:       false,
		`{"answers":{},"usage":{"input_tokens":1,"y":18446744073709551616}}`:  true,
	} {
		resp, err := call.ParseResponse([]byte(reply))
		if err != nil {
			t.Errorf("%s: %v", reply, err)
			continue
		}
		var body map[string]any
		dec := json.NewDecoder(bytes.NewReader(resp.Body))
		dec.UseNumber()
		if err := dec.Decode(&body); err != nil {
			t.Fatal(err)
		}
		if got := decisions.Unwritable(body); got != want {
			t.Errorf("%s: unwritable %v", reply, got)
		}
	}
}

// LiteLLM's cost calculator counts each kind of billed token in 64 bits, a negative count adding to the
// text it bills: beyond them the call has no price. What each count does was read off completion_cost.
func TestUnpriced(t *testing.T) {
	call, err := prepare(t, `{"state":"s","questions":{"n":{"type":"noul","instructions":"q"}}}`, decisions.Options{Deployment: localJev})
	if err != nil {
		t.Fatal(err)
	}
	const (
		p    = "18446744073709551616" // 2**64
		less = "18446744073709551615"
	)
	for _, tc := range []struct {
		input         int
		cached, write string
		want          bool
	}{
		{1000, "0", "0", false}, {1000, "-5", "5", false},
		{1000, p, "0", true}, {1000, "0", p, true}, {1000, less, "0", false},
		{1000, "-1180591620717411303424", "0", true}, {1000, "0", "-1180591620717411303424", true},
		{1000, "-" + p, "0", true}, {1000, "-" + less, "0", false}, {1000, "-" + less, "-1", false},
		{1000, "-" + p, "1000", true}, {1000, "-" + p, "1001", false}, {0, "-" + p, "5", false}, {1000, "-" + p, "5", true},
		{1000, "0", "-" + less, true}, {0, "0", "-" + less, false}, {0, "0", "-" + p, true},
		{1000, "5000", "-" + p, false}, {0, "5", "-" + p, false}, {1000, "5", "-" + p, true},
		{1000, "-9223372036854775808", "-9223372036854775808", false},
		{0, "-" + less, "-" + less, false}, {1000, "-" + less, "-" + less, true},
		{1000, "-" + p, less, false}, {1000, "-36893488147419103232", less, true},
	} {
		resp, err := call.ParseResponse(fmt.Appendf(nil, `{"answers":{},"usage":{"input_tokens":%d,"cached_tokens":%s,"cache_write_tokens":%s}}`, tc.input, tc.cached, tc.write))
		if err != nil {
			t.Errorf("%+v: %v", tc, err)
		} else if resp.Usage.Unpriced != tc.want {
			t.Errorf("%+v: unpriced %v", tc, resp.Usage.Unpriced)
		}
	}
}

// A usage pydantic refuses, or whose total is beyond an int64, is an unexpected response.
func TestUsageRefused(t *testing.T) {
	call, err := prepare(t, `{"state":"s","questions":{"n":{"type":"noul","instructions":"q"}}}`, decisions.Options{Deployment: localJev})
	if err != nil {
		t.Fatal(err)
	}
	for _, reply := range []string{
		`{"answers":{},"usage":{"input_tokens":"3."}}`,
		`{"answers":{},"usage":{"output_tokens":" 3. "}}`,
		`{"answers":{},"usage":{"input_tokens":9223372036854775807,"output_tokens":1}}`,
		`{"answers":{},"usage":{"input_tokens":-9223372036854775808,"output_tokens":-1}}`,
	} {
		if _, err := call.ParseResponse([]byte(reply)); err == nil {
			t.Errorf("%s: want an error", reply)
		} else if he := httpError(t, err); he.StatusCode != 500 {
			t.Errorf("%s: status %d", reply, he.StatusCode)
		}
	}
	resp, err := call.ParseResponse([]byte(`{"answers":{},"usage":{"input_tokens":9223372036854775807,"output_tokens":0}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, total := resp.Usage.Tokens(); total != math.MaxInt64 {
		t.Errorf("total %d", total)
	}
}

// At most 10000 containers may be open: a scalar inside the 10000th is read.
func TestParseBodyDepth(t *testing.T) {
	nested := func(containers int) string {
		inner := strings.Repeat("[", containers-1) + "1" + strings.Repeat("]", containers-1)
		return `{"a":` + inner + `}`
	}
	if _, err := decisions.ParseBody([]byte(nested(10000))); err != nil {
		t.Errorf("10000 containers: %v", err)
	}
	for _, body := range []string{nested(10001), `{"a":` + strings.Repeat("[", 10000) + strings.Repeat("]", 10000) + `}`} {
		if _, err := decisions.ParseBody([]byte(body)); err == nil {
			t.Errorf("%d bytes: want an error", len(body))
		}
	}
}

func TestParseBodyJSON(t *testing.T) {
	for _, body := range []string{`{"state":"\ud800","questions":{}}`, `{"a":NaN}`, "{\"a\":\"\xff\"}", `{"a":01}`,
		`{"a":1.}`, `{"a":1} x`, `[]`, `"x"`, ``} {
		if _, err := decisions.ParseBody([]byte(body)); err == nil {
			t.Errorf("%q: want an error", body)
		} else if he := httpError(t, err); he.StatusCode != 400 {
			t.Errorf("%q: status %d", body, he.StatusCode)
		}
	}
	b, err := decisions.ParseBody([]byte(` {"model":"a","model":"b","state":"\ud83d\ude00\u00e9"} `))
	if err != nil {
		t.Fatal(err)
	}
	if m, ok := b.Model(); !ok || m != "b" {
		t.Errorf("model %q", m)
	}
	if got, want := b.LogContent(), `{"state": "\ud83d\ude00\u00e9"}`; got != want {
		t.Errorf("log content %s, want %s", got, want)
	}
}

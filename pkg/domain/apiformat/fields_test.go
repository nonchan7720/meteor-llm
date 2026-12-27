package apiformat_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// asked is what each API's request says to the model, beside the fields under test.
var asked = map[hook.CallType]string{
	hook.CallTypeResponses:         `"instructions":"sys","input":"hi"`,
	hook.CallTypeCompletion:        `"messages":[{"role":"system","content":"sys"},{"role":"user","content":"hi"}]`,
	hook.CallTypeAnthropicMessages: `"system":"sys","messages":[{"role":"user","content":"hi"}]`,
}

// The fields beside the messages that hold words for the model are read and masked on every API, each text once.
func TestFieldsBesideMessages(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ fields, texts, masked string }{
		"prediction":       {`"prediction":{"type":"content","content":"old code"}`, "old code", `"content":"OLD CODE"`},
		"prediction parts": {`"prediction":{"type":"content","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}`, "a|b", `[{"text":"A","type":"text"},{"text":"B","type":"text"}]`},
		"prediction text":  {`"prediction":"old code"`, "old code", `"prediction":"OLD CODE"`},
		"response_format": {`"response_format":{"type":"json_schema","json_schema":{"name":"person","description":"who it is","strict":true,"schema":` +
			`{"type":"object","title":"t","required":["city"],"properties":{"city":{"type":"string","description":"where","enum":["x"],"default":"y"}}}}}`,
			"who it is|y|where|x|t", `"properties":{"city":{"default":"Y","description":"WHERE","enum":["X"],"type":"string"}},"required":["city"]`},
		"text.format":          {`"text":{"verbosity":"low","format":{"type":"json_schema","name":"n","schema":{"$defs":{"description":{"description":"d"}}}}}`, "d", `"$defs":{"description":{"description":"D"}}`},
		"output_format":        {`"output_format":{"type":"json_schema","schema":{"description":"d"}}`, "d", `"description":"D"`},
		"output_config.format": {`"output_config":{"effort":"low","format":{"type":"json_schema","schema":{"description":"d"}}}`, "d", `"description":"D"`},
		"a property's name":    {`"response_format":{"schema":{"properties":{"of john doe":{"type":"string"}},"required":["of john doe"]}}`, "of john doe|of john doe", `{"properties":{"OF JOHN DOE":{"type":"string"}},"required":["OF JOHN DOE"]}`},
		"web_search_options":   {`"web_search_options":{"search_context_size":"low","user_location":{"type":"approximate","approximate":{"city":"tokyo"}}}`, "tokyo", `"city":"TOKYO"`},
		"compaction":           {`"compaction":{"type":"auto","instructions":"sum up"}`, "sum up", `"instructions":"SUM UP"`},
		"an unknown field":     {`"my_note":{"to john":"say it","api_key":"sk-1","n":1}`, "to john|say it", `{"TO JOHN":"SAY IT","api_key":"sk-1","n":1}`},
		"a phone number":       {`"text":{"format":{"schema":{"pattern":"090-1234-5678"}}}`, "090-1234-5678", ""},
		"nothing to read": {`"user":"u 1","safety_identifier":"s 1","metadata":{"a":"b c"},"stop":["x y"],"logit_bias":{"50256":-100},"service_tier":"auto",` +
			`"tool_choice":"auto","reasoning_effort":"low","prompt_cache_key":"k 1","modalities":["text"],"response_format":{"type":"json_object"},"conversation":"c 1"`, "", ""},
	} {
		for api, said := range asked {
			t.Run(name+"/"+string(api), func(t *testing.T) {
				t.Parallel()
				body := decode(t, `{"model":"m",`+said+`,`+c.fields+`}`)
				slots, _ := apiformat.RequestSlots(api, body)
				want := "sys|hi"
				if c.texts != "" {
					want += "|" + c.texts
				}
				if got := strings.Join(texts(slots), "|"); got != want {
					t.Fatalf("texts = %s, want %s", got, want)
				}
				upper(slots)
				if got := canonical(t, body); !strings.Contains(got, c.masked) {
					t.Errorf("masked %s, want %s", got, c.masked)
				}
			})
		}
	}
}

// Instructions given as messages are read as the input is.
func TestInstructionsAsMessages(t *testing.T) {
	t.Parallel()
	body := decode(t, `{"instructions":[{"role":"developer","content":[{"type":"input_text","text":"a"}]},{"role":"user","content":"b"}],"input":"hi"}`)
	slots, _ := apiformat.RequestSlots(hook.CallTypeResponses, body)
	if got := strings.Join(texts(slots), "|"); got != "hi|a|b" {
		t.Errorf("texts = %s", got)
	}
}

// Two names masked alike stay two fields, and the values under a masked name are masked too, by a second guardrail as
// well.
func TestMaskedFieldNames(t *testing.T) {
	t.Parallel()
	body := decode(t, `{"input":"hi","note":{"john smith":"john smith","jane smith":"jane smith"}}`)
	slots, _ := apiformat.RequestSlots(hook.CallTypeResponses, body)
	for _, to := range []string{"[NAME]", "[X]"} {
		for _, s := range slots {
			s.Set(to)
		}
	}
	got, err := json.Marshal(body["note"])
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"[X]":"[X]","[X]_2":"[X]"}` {
		t.Errorf("note = %s", got)
	}
}

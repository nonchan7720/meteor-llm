//go:build compat

package compat_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// TestResponseItems: a key takes the items of its own answers by their ids, however it got them, and sends any
// item back with its content.
func TestResponseItems(t *testing.T) {
	inLane(t, &keysLane)
	const alice = "sk-compat-items-0001"
	renamed := func(r string) string { return strings.ReplaceAll(r, "msg_up_", "msg_items_") }
	takes := func(name, input string) keyStep {
		return asKey(name, http.MethodPost, alice, "/v1/responses", fmt.Sprintf(`{"model":%q,"input":[%s,{"role":"user","content":"And now?"}]}`, ownedGroup, input), jsonReply(openAIText))
	}
	image := `{"id":"ig_items_1","type":"image_generation_call","status":"completed","result":"aGk="}`
	runKeyScenarios(t, []keyScenario{
		scenario("own", []keyStep{
			ownerKey(alice, "", ""),
			creates("alice", alice, ownedGroup, "", jsonReply(renamed(openAIText))),
			takes("takes a message", `{"type":"item_reference","id":"msg_items_1"}`),
			creates("alice", alice, ownedGroup, "", jsonReply(strings.Replace(openAIText, `"output":[`, `"output":[`+image+`,`, 1))),
			takes("takes an image", `{"type":"image_generation_call","id":"ig_items_1"}`),
			takes("sends content back", `{"type":"message","id":"msg_unknown","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Hello","annotations":[]}]},`+
				`{"type":"reasoning","id":"rs_unknown","summary":[],"encrypted_content":"abc"}`),
		}),
	})
}

// TestItemsOfOthers: a reference to an item another key was given, or to one there is no record of, is refused by
// meteor-llm, as its owner decided: a provider takes the content of an item from its id alone. An item another key
// was given goes without its id when it has its content. LiteLLM passes all of them on.
func TestItemsOfOthers(t *testing.T) {
	inLane(t, &keysLane)
	const maker, other, id = "sk-compat-items-0002", "sk-compat-items-0003", "msg_others_3"
	for _, p := range []*proxy{litellmDB, meteorDB} {
		send := func(key, body string, replies ...reply) (clientResponse, int) {
			p.upstream.script(replies...)
			resp, err := p.do(t.Context(), asKey("", http.MethodPost, key, "/v1/responses", body).req)
			if err != nil {
				t.Fatalf("%s: %v", p.name, err)
			}
			return resp, len(p.upstream.requests())
		}
		for _, key := range []string{maker, other} {
			if resp, err := p.do(t.Context(), ownerKey(key, "", "").req); err != nil || resp.Status != http.StatusOK {
				t.Fatalf("%s: key: %v %d %s", p.name, err, resp.Status, resp.Body)
			}
		}
		// the maker got its item in a stream
		stream := streamReply(strings.ReplaceAll(openAIStream, "msg_up_3", id))
		if resp, _ := send(maker, fmt.Sprintf(`{"model":%q,"input":"Say hello","stream":true}`, ownedGroup), stream); !strings.Contains(string(resp.Body), id) {
			t.Fatalf("%s: %d %s", p.name, resp.Status, resp.Body)
		}
		for _, tt := range []struct {
			key, item string
			status    int
		}{
			{maker, `{"type":"item_reference","id":"` + id + `"}`, http.StatusOK},
			{other, `{"type":"item_reference","id":"` + id + `"}`, http.StatusForbidden},
			{other, `{"id":"` + id + `"}`, http.StatusForbidden},
			{other, `{"type":"item_reference","id":"msg_nobodys"}`, http.StatusForbidden},
			{other, `{"type":"image_generation_call","id":"ig_nobodys"}`, http.StatusForbidden},
			// its content does not say what the provider makes of the id: it goes without
			{other, `{"type":"message","id":"` + id + `","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Mine","annotations":[]}]}`, http.StatusOK},
			{other, `{"type":"message","id":"msg_nobodys","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Mine","annotations":[]}]}`, http.StatusOK},
		} {
			want, sent := tt.status, 0
			if p == litellmDB {
				want = http.StatusOK
			}
			if want == http.StatusOK {
				sent = 1
			}
			resp, n := send(tt.key, fmt.Sprintf(`{"model":%q,"input":[%s]}`, ownedGroup, tt.item), jsonReply(openAIText))
			if resp.Status != want || n != sent {
				t.Errorf("%s: %s takes %s: %d after %d calls, want %d: %s", p.name, tt.key, tt.item, resp.Status, n, want, resp.Body)
			}
			if reqs := p.upstream.requests(); p == meteorDB && tt.key == other && len(reqs) == 1 && strings.Contains(string(reqs[0].Body), id) {
				t.Errorf("%s: %s takes %s: the provider gets its id: %s", p.name, tt.key, tt.item, reqs[0].Body)
			}
		}
	}
}

// TestContainersOfOthers: a container another key was given, or one there is no record of, is refused by meteor-llm,
// as its owner decided, and so is a file a call of another key made: whoever knows its id reads it. LiteLLM passes
// all of them on. The container of a call in the input, which the next one would run in, goes out as an id the
// provider does not have.
func TestContainersOfOthers(t *testing.T) {
	inLane(t, &keysLane)
	const maker, other = "sk-compat-objects-0001", "sk-compat-objects-0002"
	interpreted := strings.Replace(openAIText, `"output":[`, `"output":[{"type":"code_interpreter_call","id":"ci_1","status":"completed","code":"1","container_id":"cntr_made","outputs":null},`, 1)
	executed := strings.Replace(strings.Replace(anthropicText, `"content":[`, `"content":[{"type":"bash_code_execution_tool_result","tool_use_id":"srvtoolu_1","content":{"type":"bash_code_execution_result",`+
		`"stdout":"","stderr":"","return_code":0,"content":[{"type":"bash_code_execution_output","file_id":"file_made"}]}},`, 1), `"type":"message"`, `"type":"message","container":{"id":"container_made","expires_at":"2030-01-01T00:00:00Z"}`, 1)
	responses := func(fields string) string {
		return fmt.Sprintf(`{"model":%q,"input":"Say hello"%s}`, ownedGroup, fields)
	}
	messages := func(fields, content string) string {
		return fmt.Sprintf(`{"model":"claude-native","max_tokens":64%s,"messages":[{"role":"user","content":%s}]}`, fields, content)
	}
	for _, p := range []*proxy{litellmDB, meteorDB} {
		send := func(key, path, body string, r reply) (clientResponse, []received) {
			p.upstream.script(r)
			resp, err := p.do(t.Context(), asKey("", http.MethodPost, key, path, body).req)
			if err != nil {
				t.Fatalf("%s: %v", p.name, err)
			}
			return resp, p.upstream.requests()
		}
		for _, key := range []string{maker, other} {
			if resp, err := p.do(t.Context(), ownerKey(key, "", "").req); err != nil || resp.Status != http.StatusOK {
				t.Fatalf("%s: key: %v %d %s", p.name, err, resp.Status, resp.Body)
			}
		}
		for path, made := range map[string][2]string{"/v1/responses": {responses(""), interpreted}, "/v1/messages": {messages("", `"Say hello"`), executed}} {
			// LiteLLM wraps the id of a code interpreter's container for its containers API, and sends one it is given on as it is
			resp, _ := send(maker, path, made[0], jsonReply(made[1]))
			if resp.Status != http.StatusOK || p == meteorDB && !strings.Contains(string(resp.Body), "_made") {
				t.Fatalf("%s: %d %s", p.name, resp.Status, resp.Body)
			}
		}
		for _, tt := range []struct {
			key, path, body string
			status          int
		}{
			{maker, "/v1/responses", responses(`,"tools":[{"type":"code_interpreter","container":"cntr_made"}]`), http.StatusOK},
			{other, "/v1/responses", responses(`,"tools":[{"type":"code_interpreter","container":"cntr_made"}]`), http.StatusForbidden},
			{other, "/v1/responses", responses(`,"tools":[{"type":"code_interpreter","container":"cntr_nobodys"}]`), http.StatusForbidden},
			{other, "/v1/responses", responses(`,"tools":[{"type":"code_interpreter","container":{"type":"auto"}}]`), http.StatusOK},
			{other, "/v1/responses", strings.Replace(responses(""), `"Say hello"`, `[{"type":"code_interpreter_call","id":"ci_9","status":"completed","code":"1","container_id":"cntr_made","outputs":null},{"role":"user","content":"And now?"}]`, 1), http.StatusOK},
			{maker, "/v1/messages", messages(`,"container":"container_made"`, `"Say hello"`), http.StatusOK},
			{other, "/v1/messages", messages(`,"container":"container_made"`, `"Say hello"`), http.StatusForbidden},
			{other, "/v1/messages", messages(`,"container":{"id":"container_nobodys"}`, `"Say hello"`), http.StatusForbidden},
			{maker, "/v1/messages", messages("", `[{"type":"container_upload","file_id":"file_made"}]`), http.StatusOK},
			{other, "/v1/messages", messages("", `[{"type":"container_upload","file_id":"file_made"}]`), http.StatusForbidden},
			{other, "/v1/messages", messages("", `[{"type":"container_upload","file_id":"file_uploaded"}]`), http.StatusOK},
		} {
			want, sent, answer := tt.status, 1, openAIText
			if p == litellmDB {
				want = http.StatusOK
			}
			if want != http.StatusOK {
				sent = 0
			}
			if tt.path == "/v1/messages" {
				answer = anthropicText
			}
			resp, reqs := send(tt.key, tt.path, tt.body, jsonReply(answer))
			if resp.Status != want || len(reqs) != sent {
				t.Errorf("%s: %s sends %s: %d after %d calls, want %d: %s", p.name, tt.key, tt.body, resp.Status, len(reqs), want, resp.Body)
				continue
			}
			if named := strings.Contains(tt.body, "_made"); sent == 1 && strings.Contains(string(reqs[0].Body), "_made") != (named && (tt.key == maker || p == litellmDB)) {
				t.Errorf("%s: %s sends %s: the provider gets %s", p.name, tt.key, tt.body, reqs[0].Body)
			}
		}
	}
}

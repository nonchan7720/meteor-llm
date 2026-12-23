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

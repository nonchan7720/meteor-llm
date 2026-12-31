//go:build compat

package compat_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// keyStep is one request of a key scenario. $NAME in its path, headers and body is the key the
// scenario's step that captured NAME made on the same proxy.
type keyStep struct {
	name string
	req  clientRequest
	// capture names the key (body.key) the step makes, for later steps.
	capture string
	// captureID names the id (body.id) of the step's answer, for later steps.
	captureID string
	// wait is how long to wait before the step (for a key to expire).
	wait    time.Duration
	replies []reply
	allow   []string
	// logs is how many generic_api payloads the step logs (0: none are compared).
	logs int
	// owners compares whom the response ids the step answers with and logs were made for.
	owners bool
	// unproven is whether meteor-llm notes in the ids it answers with and logs that the response goes on from what is
	// not known to be its caller's (see takeNotes).
	unproven bool
}

// keyScenario is steps run in order on each proxy, on a database with no keys.
type keyScenario struct {
	name  string
	steps []keyStep
}

// runKeyScenarios runs each scenario on litellmDB and meteorDB and compares them step by step.
func runKeyScenarios(t *testing.T, scenarios []keyScenario) {
	runKeyScenariosOn(t, litellmDB, meteorDB, scenarios)
}

func runKeyScenariosOn(t *testing.T, litellmDB, meteorDB *proxy, scenarios []keyScenario) {
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			vars := map[*proxy]map[string]string{litellmDB: {}, meteorDB: {}}
			for _, p := range []*proxy{litellmDB, meteorDB} {
				deleteAllKeys(t, p)
			}
			for i, st := range sc.steps {
				time.Sleep(st.wait)
				want, got := onBoth(litellmDB, meteorDB, func(p *proxy) map[string]any {
					c := compatCase{req: expand(st.req, vars[p]), replies: st.replies, logs: st.logs, placeholders: placeholders(vars[p]), owners: st.owners}
					if st.captureID != "" {
						c.answered = func(r clientResponse) {
							var b struct{ ID string }
							_ = json.Unmarshal(r.Body, &b)
							vars[p][st.captureID] = b.ID
						}
					}
					snap := snapshot(t, p, c)
					if snap == nil {
						return nil
					}
					// a key a step makes is named by the step: what it is differs by proxy
					if key, _ := lookup(snap, "body", "key").(string); strings.HasPrefix(key, "sk-") && key != gjsonKey(st.req.Body) {
						name := st.capture
						if name == "" {
							name = fmt.Sprintf("made %d", i)
						}
						vars[p][name] = key
						snap = replaceValues(snap, placeholders(vars[p]))
					}
					return maskTimes(snap)
				})
				if want == nil || got == nil {
					return
				}
				if st.owners {
					for _, wrong := range takeNotes(got, st.unproven) {
						t.Errorf("%s: %s", st.name, wrong)
					}
				}
				if os.Getenv("COMPAT_DUMP") != "" {
					w, _ := json.Marshal(want["log"])
					g, _ := json.Marshal(got["log"])
					t.Logf("%s\nlitellm log %s\nmeteor  log %s", st.name, w, g)
					w, _ = json.Marshal(want["body"])
					g, _ = json.Marshal(got["body"])
					t.Logf("litellm body %s\nmeteor  body %s", w, g)
				}
				diffs := allowed(diffJSON("$", want, got), st.allow)
				diffs = allowedKnown(t.Name(), diffs)
				if len(diffs) > 0 {
					t.Errorf("%s: %d differences (litellm vs meteor-llm):\n%s", st.name, len(diffs), strings.Join(diffs, "\n"))
				}
			}
		})
	}
}

// takeNotes takes out of the ids of meteor-llm's snapshot what LiteLLM's do not say, and skips when it reads one: that
// the response is unproven. It returns the ids answered with and logged that say so against what is wanted, whose note
// it leaves for the comparison to find, and where none does though one should.
func takeNotes(snap map[string]any, unproven bool) (wrong []string) {
	const plain, noted = "<litellm_proxy:responses_api:response_id:", "<litellm_proxy:responses_api:unproven:response_id:"
	for _, where := range []string{"answered", "logged"} {
		ids, _ := lookup(snap, "owners", where).([]any)
		found := false
		for i, v := range ids {
			id, _ := v.(string)
			switch has := strings.Contains(id, noted); {
			case !has && !strings.Contains(id, plain):
			case has != unproven:
				wrong = append(wrong, fmt.Sprintf("the id %s says unproven: %v, want %v: %s", where, has, unproven, id))
			case has:
				found = true
				ids[i] = strings.ReplaceAll(id, noted, plain)
			}
		}
		if unproven && !found {
			wrong = append(wrong, "no id "+where+" says that the response is unproven")
		}
	}
	return wrong
}

// TestTakeNotes: a note is taken where one is wanted alone.
func TestTakeNotes(t *testing.T) {
	t.Parallel()
	const plain = "1 sealed with master<litellm_proxy:responses_api:response_id:x;user_id:u;team_id:>"
	noted := strings.Replace(plain, ":response_id:", ":unproven:response_id:", 1)
	for _, c := range []struct {
		answered, logged string
		unproven         bool
		wrong            int
	}{
		{plain, plain, false, 0}, {noted, noted, true, 0}, {noted, plain, false, 1}, {noted, noted, false, 2}, {noted, plain, true, 2}, {plain, plain, true, 4},
		{"1 resp_up_1", "", false, 0}, {"1 resp_up_1", "", true, 2},
	} {
		snap := map[string]any{"owners": map[string]any{"answered": []any{c.answered}, "logged": []any{c.logged}}}
		wrong := takeNotes(snap, c.unproven)
		text := fmt.Sprint(snap)
		if len(wrong) != c.wrong || c.wrong == 0 && strings.Contains(text, ":unproven:") || !c.unproven && strings.Contains(c.answered, ":unproven:") != strings.Contains(text, ":unproven:") {
			t.Errorf("%+v: %q, left %s", c, wrong, text)
		}
	}
}

// timeInText is a time in a message, such as an expired key's.
var timeInText = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?Z`)

// maskTimes is a snapshot with the times in its messages written with zeros and the fraction, whose
// digits follow the time, as "f".
func maskTimes(snap map[string]any) map[string]any {
	b, _ := json.Marshal(snap)
	b = timeInText.ReplaceAllFunc(b, func(t []byte) []byte {
		t = regexp.MustCompile(`\.\d+`).ReplaceAll(t, []byte(".f"))
		return regexp.MustCompile(`\d`).ReplaceAll(t, []byte("0"))
	})
	v, _ := decode(b)
	return v.(map[string]any)
}

// gjsonKey is the key a request body chooses.
func gjsonKey(body string) string {
	var b struct{ Key string }
	_ = json.Unmarshal([]byte(body), &b)
	return b.Key
}

// expand puts the scenario's keys into a request.
func expand(req clientRequest, vars map[string]string) clientRequest {
	r := strings.NewReplacer(replacerPairs(vars)...)
	req.Path, req.Body = r.Replace(req.Path), r.Replace(req.Body)
	h := map[string]string{}
	for k, v := range req.Header {
		h[k] = r.Replace(v)
	}
	req.Header = h
	return req
}

func replacerPairs(vars map[string]string) []string {
	var pairs []string
	for name, key := range vars {
		pairs = append(pairs, "$"+name, key)
	}
	return pairs
}

// placeholders name a proxy's keys, their hashes and abbreviations the same on both proxies.
func placeholders(vars map[string]string) map[string]string {
	out := map[string]string{}
	for name, key := range vars {
		sum := sha256.Sum256([]byte(key))
		out[key] = "<" + name + ">"
		out[hex.EncodeToString(sum[:])] = "<" + name + " hash>"
		out["sk-..."+key[len(key)-4:]] = "<" + name + " name>"
	}
	return out
}

// replaceValues is a snapshot with the values replaced.
func replaceValues(snap map[string]any, repl map[string]string) map[string]any {
	b, _ := json.Marshal(snap)
	for value, placeholder := range repl {
		b = bytes.ReplaceAll(b, []byte(value), []byte(placeholder))
	}
	v, _ := decode(b)
	return v.(map[string]any)
}

func lookup(v any, path ...string) any {
	for _, k := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

// deleteAllKeys empties a proxy's database of keys.
func deleteAllKeys(t *testing.T, p *proxy) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for {
		resp, err := p.do(ctx, clientRequest{Method: http.MethodGet, Path: "/key/list?size=100"})
		if err != nil || resp.Status != http.StatusOK {
			t.Fatalf("%s: list keys: %v %d %s", p.name, err, resp.Status, resp.Body)
		}
		var page struct{ Keys []string }
		if err := json.Unmarshal(resp.Body, &page); err != nil {
			t.Fatalf("%s: list keys: %v", p.name, err)
		}
		if len(page.Keys) == 0 {
			return
		}
		b, _ := json.Marshal(map[string]any{"keys": page.Keys})
		resp, err = p.do(ctx, clientRequest{Path: "/key/delete", Body: string(b)})
		if err != nil || resp.Status != http.StatusOK {
			t.Fatalf("%s: delete keys: %v %d %s", p.name, err, resp.Status, resp.Body)
		}
	}
}

// custom keys the scenarios choose, the same on both proxies
const (
	keyAlice = "sk-compat-alice-0000000001"
	keyBob   = "sk-compat-bob-00000000002"
)

func generate(body string) keyStep {
	return keyStep{name: "generate " + body, req: clientRequest{Path: "/key/generate", Body: body}}
}

func step(method, path, body string) keyStep {
	return keyStep{name: method + " " + path + " " + body, req: clientRequest{Method: method, Path: path, Body: body}}
}

// as is a request authenticated with a virtual key, in the given header.
func as(header, value, path string) keyStep {
	return keyStep{
		name:    header + ": " + value + " " + path,
		req:     clientRequest{Method: http.MethodGet, Path: path, NoAuth: true, Header: map[string]string{header: value}},
		replies: nil,
	}
}

// refused is a step whose answer differs from LiteLLM's by decision: the reason is at the step.
func refused(s keyStep) keyStep {
	s.allow = []string{"$.status", "$.body*"}
	return s
}

func TestKeys(t *testing.T) {
	inLane(t, &keysLane)
	// LiteLLM refuses a key whose team it does not have (meteor-llm has no teams; known_test.go):
	// only generate/team has one
	alice := fmt.Sprintf(`{"key":%q,"key_alias":"alice","user_id":"u-alice","metadata":{"env":"prod","n":1}}`, keyAlice)
	runKeyScenarios(t, []keyScenario{
		{name: "generate/custom-key", steps: []keyStep{
			generate(alice),
			step(http.MethodGet, "/key/info?key="+keyAlice, ""),
			step(http.MethodGet, "/key/list", ""),
			step(http.MethodGet, "/key/list?return_full_object=true", ""),
		}},
		{name: "generate/team", steps: []keyStep{
			generate(fmt.Sprintf(`{"key":%q,"team_id":"t-1"}`, keyAlice)),
			// meteor-llm has no teams to check a key's team against: LiteLLM refuses one it does not have
			refused(as("Authorization", "Bearer "+keyAlice, "/v1/models")),
			refused(step(http.MethodPost, "/key/update", fmt.Sprintf(`{"key":%q,"team_id":"t-2"}`, keyAlice))),
		}},
		{name: "generate/made-key", steps: []keyStep{
			{name: "generate", req: clientRequest{Path: "/key/generate", Body: `{"key_alias":"made"}`}, capture: "K"},
			step(http.MethodGet, "/key/info?key=$K", ""),
		}},
		{name: "generate/invalid", steps: []keyStep{
			generate(`{"key":"sk-short"}`),
			generate(`{"key":"not-an-sk-key-0000000"}`),
			generate(alice),
			generate(alice),
			generate(fmt.Sprintf(`{"key":%q,"key_alias":"alice"}`, keyBob)),
			generate(`{"key_alias":"bad\u0001alias"}`),
			generate(`{"key_alias":"../alias"}`),
			generate(`{"metadata":"x"}`),
			generate(`{"key_alias":"x"} trailing`),
			generate(`{"key_alias":`),
			generate(`[]`),
			generate(`{"key_alias":5}`),
			generate(`{"blocked":"yes"}`),
			generate(`{"key_alias":"strbool","blocked":"true"}`),
			generate(`{"key":5}`),
			// keys here refuse what they cannot carry (models, budgets, limits) where LiteLLM keeps it
			refused(generate(`{"key_alias":"m1","models":["gpt-native"]}`)),
			refused(generate(`{"key_alias":"m2","max_budget":1}`)),
			refused(generate(`{"key_alias":"m3","key_type":"management"}`)),
		}},
		{name: "generate/duration", steps: []keyStep{
			generate(`{"key_alias":"d1","duration":"30d"}`),
			generate(`{"key_alias":"d2","duration":"45"}`),
			generate(`{"key_alias":"d3","duration":""}`),
			generate(`{"key_alias":"d4","duration":"-1"}`),
			generate(`{"key_alias":"d5","duration":"110000d"}`),
			generate(`{"key_alias":"d6","duration":"daily"}`),
			generate(`{"key_alias":"d7","duration":"1mo"}`),
			generate(`{"key_alias":"d8","duration":null}`),
			step(http.MethodGet, "/key/list?key_alias=d1", ""),
		}},
		{name: "object-permission", steps: []keyStep{
			generate(fmt.Sprintf(`{"key":%q,"object_permission":{"vector_stores":["vs_a","vs_b"]}}`, keyAlice)),
			step(http.MethodGet, "/key/info?key="+keyAlice, ""),
			step(http.MethodGet, "/key/list?return_full_object=true", ""),
			step(http.MethodPost, "/key/update", fmt.Sprintf(`{"key":%q,"object_permission":{"vector_stores":["vs_c"]}}`, keyAlice)),
			step(http.MethodPost, "/key/update", fmt.Sprintf(`{"key":%q,"object_permission":{}}`, keyAlice)),
			step(http.MethodPost, "/key/update", fmt.Sprintf(`{"key":%q,"object_permission":null,"key_alias":"alice"}`, keyAlice)),
			step(http.MethodPost, "/key/block", fmt.Sprintf(`{"key":%q}`, keyAlice)),
			step(http.MethodPost, "/key/update", fmt.Sprintf(`{"key":%q,"object_permission":{"vector_stores":[]}}`, keyAlice)),
			step(http.MethodPost, "/key/update", fmt.Sprintf(`{"key":%q,"object_permission":{"vector_stores":"vs_a"}}`, keyAlice)),
			step(http.MethodGet, "/key/info?key="+keyAlice, ""),
			generate(fmt.Sprintf(`{"key":%q,"object_permission":{"vector_stores":null}}`, keyBob)),
			step(http.MethodGet, "/key/info?key="+keyBob, ""),
			step(http.MethodPost, "/key/update", fmt.Sprintf(`{"key":%q,"object_permission":{"vector_stores":["vs_d"]}}`, keyBob)),
			generate(`{"object_permission":{"vector_stores":["vs_a",1]}}`),
			generate(`{"object_permission":["vs_a"]}`),
			// keys here refuse the lists they have nothing for, where LiteLLM keeps them
			refused(generate(`{"object_permission":{"mcp_servers":["x"]}}`)),
		}},
		{name: "update", steps: []keyStep{
			generate(fmt.Sprintf(`{"key":%q,"key_alias":"alice","duration":"30d"}`, keyAlice)),
			step(http.MethodPost, "/key/update", fmt.Sprintf(`{"key":%q,"duration":""}`, keyAlice)),
			step(http.MethodGet, "/key/info?key="+keyAlice, ""),
			step(http.MethodPost, "/key/update", fmt.Sprintf(`{"key":%q,"duration":"-1"}`, keyAlice)),
			step(http.MethodPost, "/key/update", fmt.Sprintf(`{"key":%q,"key_alias":"alice2","user_id":"u2","metadata":{"a":"b"}}`, keyAlice)),
			step(http.MethodPost, "/key/update", `{"key_alias":"alice2","user_id":"u3"}`),
			step(http.MethodPost, "/key/update", `{"key":"sk-compat-missing-000000000"}`),
			step(http.MethodPost, "/key/update", `{"team_id":"t-2"}`),
			step(http.MethodGet, "/key/info?key="+keyAlice, ""),
		}},
		{name: "delete", steps: []keyStep{
			generate(alice),
			generate(fmt.Sprintf(`{"key":%q,"key_alias":"bob"}`, keyBob)),
			step(http.MethodPost, "/key/delete", `{"key_aliases":[""]}`),
			step(http.MethodPost, "/key/delete", `{"key_aliases":["nobody"]}`),
			step(http.MethodPost, "/key/delete", `{"keys":["sk-compat-missing-000000000"]}`),
			step(http.MethodPost, "/key/delete", `{"keys":[],"key_aliases":[]}`),
			step(http.MethodPost, "/key/delete", fmt.Sprintf(`{"keys":[%q],"key_aliases":["bob"]}`, keyAlice)),
			step(http.MethodGet, "/key/list", ""),
			step(http.MethodPost, "/key/delete", `{"key_aliases":["bob","bob","nobody"]}`),
			step(http.MethodGet, "/key/list", ""),
		}},
		{name: "info-and-list", steps: []keyStep{
			generate(alice),
			generate(fmt.Sprintf(`{"key":%q,"key_alias":"bob","user_id":"u-bob"}`, keyBob)),
			step(http.MethodGet, "/key/info?key=sk-compat-missing-000000000", ""),
			step(http.MethodGet, "/key/info", ""),
			{name: "info as the key", req: clientRequest{Method: http.MethodGet, Path: "/key/info", NoAuth: true, Header: map[string]string{"Authorization": "Bearer " + keyBob}}},
			step(http.MethodGet, "/key/list?user_id=u-bob", ""),
			step(http.MethodGet, "/key/list?key_alias=alice", ""),
			step(http.MethodGet, "/key/list?page=1&size=1", ""),
			step(http.MethodGet, "/key/list?page=5&size=1", ""),
			step(http.MethodGet, "/key/list?size=0", ""),
			step(http.MethodGet, "/key/list?size=101", ""),
			step(http.MethodGet, "/key/list?page=0", ""),
			step(http.MethodGet, "/key/list?page=x&size=y", ""),
			step(http.MethodGet, "/key/list?return_full_object=maybe", ""),
			{name: "info of another key as a key", req: clientRequest{Method: http.MethodGet, Path: "/key/info?key=" + keyAlice, NoAuth: true,
				Header: map[string]string{"Authorization": "Bearer " + keyBob}}},
			{name: "own info by name as a key", req: clientRequest{Method: http.MethodGet, Path: "/key/info?key=" + keyBob, NoAuth: true,
				Header: map[string]string{"Authorization": "Bearer " + keyBob}}},
		}},
		{name: "list-filters", steps: []keyStep{
			generate(alice),
			generate(fmt.Sprintf(`{"key":%q,"key_alias":"Bob-Team","user_id":"u-bob","duration":"1s"}`, keyBob)),
			generate(`{"key":"sk-compat-carol-0000000003","key_alias":"carol","blocked":true}`),
			func() keyStep {
				s := step(http.MethodGet, "/key/list?status=expired", "")
				s.wait = 2 * time.Second
				return s
			}(),
			step(http.MethodGet, "/key/list?status=active", ""),
			step(http.MethodGet, "/key/list?status=revoked", ""),
			// LiteLLM lists its archive of deleted keys, which meteor-llm does not keep
			refused(step(http.MethodGet, "/key/list?status=deleted", "")),
			step(http.MethodGet, "/key/list?status=gone", ""),
			step(http.MethodGet, "/key/list?expires=active", ""),
			step(http.MethodGet, "/key/list?expires=expired", ""),
			step(http.MethodGet, "/key/list?expires=soon", ""),
			step(http.MethodGet, "/key/list?key_alias=team&substring_matching=true", ""),
			step(http.MethodGet, "/key/list?key_alias=team", ""),
			step(http.MethodGet, "/key/list?user_id=U-B&substring_matching=true", ""),
			step(http.MethodGet, "/key/list?search=BOB", ""),
			step(http.MethodGet, "/key/list?key_hash=e5a188fc268a999438f42fef9c7a834733d6e304034e46c2c323b2a695297883", ""),
			step(http.MethodGet, "/key/list?sort_by=key_alias&sort_order=asc", ""),
			step(http.MethodGet, "/key/list?sort_by=key_alias", ""),
			step(http.MethodGet, "/key/list?sort_by=expires&sort_order=asc", ""),
			step(http.MethodGet, "/key/list?sort_by=expires&sort_order=desc", ""),
			step(http.MethodGet, "/key/list?sort_by=nope", ""),
			step(http.MethodGet, "/key/list?sort_by=key_alias&sort_order=up", ""),
			step(http.MethodGet, "/key/list?organization_id=o-1", ""),
		}},
		{name: "block", steps: []keyStep{
			generate(alice),
			step(http.MethodPost, "/key/block", fmt.Sprintf(`{"key":%q}`, keyAlice)),
			as("Authorization", "Bearer "+keyAlice, "/v1/models"),
			step(http.MethodPost, "/key/unblock", fmt.Sprintf(`{"key":%q}`, keyAlice)),
			as("Authorization", "Bearer "+keyAlice, "/v1/models"),
			step(http.MethodPost, "/key/block", `{"key":"sk-compat-missing-000000000"}`),
			step(http.MethodPost, "/key/block", `{}`),
			step(http.MethodPost, "/key/block", `{"key":""}`),
			step(http.MethodPost, "/key/unblock", `{"key":null}`),
		}},
		{name: "auth", steps: []keyStep{
			generate(alice),
			as("Authorization", "Bearer "+keyAlice, "/v1/models"),
			as("Authorization", keyAlice, "/v1/models"),
			as("x-api-key", keyAlice, "/v1/models"),
			as("API-Key", keyAlice, "/v1/models"),
			as("Authorization", "Basic "+keyAlice, "/v1/models"),
			as("Authorization", "Bearer sk-compat-missing-000000000", "/v1/models"),
			as("Authorization", "Bearer not-a-key", "/v1/models"),
			as("Authorization", "Bearer ", "/v1/models"),
			as("Authorization", "bearer "+keyAlice, "/v1/models"),
			as("Authorization", "BEARER "+keyAlice, "/v1/models"),
			as("Authorization", "Bearer a.b.c", "/v1/models"),
			as("Authorization", "Bearer short", "/v1/models"),
			as("x-litellm-api-key", keyAlice, "/v1/models"),
			as("x-litellm-api-key", "Bearer "+keyAlice, "/v1/models"),
			as("x-goog-api-key", keyAlice, "/v1/models"),
			as("Ocp-Apim-Subscription-Key", keyAlice, "/v1/models"),
			as("x-api-key", "", "/v1/models"),
			{name: "no key", req: clientRequest{Method: http.MethodGet, Path: "/v1/models", NoAuth: true}},
			{name: "x-litellm-api-key over Authorization", req: clientRequest{Method: http.MethodGet, Path: "/v1/models", NoAuth: true,
				Header: map[string]string{"x-litellm-api-key": "sk-compat-missing-000000000", "Authorization": "Bearer " + keyAlice}}},
			{name: "API-Key over x-api-key", req: clientRequest{Method: http.MethodGet, Path: "/v1/models", NoAuth: true,
				Header: map[string]string{"API-Key": keyAlice, "x-api-key": "sk-compat-missing-000000000"}}},
			{name: "both headers", req: clientRequest{Method: http.MethodGet, Path: "/v1/models", NoAuth: true, Header: map[string]string{"Authorization": "Bearer " + keyAlice, "x-api-key": "sk-compat-missing-000000000"}}},
			as("Authorization", "Bearer "+keyAlice, "/key/list"),
			{name: "generate as the key", req: clientRequest{Path: "/key/generate", Body: `{}`, NoAuth: true, Header: map[string]string{"Authorization": "Bearer " + keyAlice}}},
		}},
		{name: "auth/expired", steps: []keyStep{
			generate(fmt.Sprintf(`{"key":%q,"duration":"1s"}`, keyAlice)),
			func() keyStep {
				s := as("Authorization", "Bearer "+keyAlice, "/v1/models")
				s.wait = 2 * time.Second
				return s
			}(),
		}},
	})
}

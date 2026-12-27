//go:build compat

package compat_test

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/nacl/secretbox"
)

// responseID is a response id as a proxy hands it out, or as a provider does.
var responseID = regexp.MustCompile(`resp_(v2:gcm:)?[A-Za-z0-9_=+/-]+`)

// saltKey is what the proxies of the ids-are-salted settings encrypt their ids with.
const saltKey = "compat-salt-0000000001"

// unseal is what an id the proxies encrypted says (LiteLLM's encrypt_value_helper), and how.
func unseal(id string) (plain, how string, ok bool) {
	for name, secret := range map[string]string{"master": masterKey, "salt": saltKey} {
		key := sha256.Sum256([]byte(secret))
		if sealed, isGCM := strings.CutPrefix(id, "resp_v2:gcm:"); isGCM {
			raw, err := base64.URLEncoding.DecodeString(sealed)
			block, _ := aes.NewCipher(key[:])
			aead, _ := cipher.NewGCM(block)
			if err != nil || len(raw) < aead.NonceSize() {
				return "", "", false
			}
			if out, err := aead.Open(nil, raw[:aead.NonceSize()], raw[aead.NonceSize():], nil); err == nil {
				return string(out), name + " gcm", true
			}
			continue
		}
		raw, err := base64.URLEncoding.DecodeString(strings.TrimPrefix(id, "resp_"))
		if err != nil || len(raw) < 24 {
			return "", "", false
		}
		if out, ok := secretbox.Open(nil, raw[24:], (*[24]byte)(raw), &key); ok {
			return string(out), name, true
		}
	}
	return "", "", false
}

// seal is an id encrypted with secret that says owner.
func seal(secret, owner string) string {
	key := sha256.Sum256([]byte(secret))
	nonce := [24]byte{1}
	return "resp_" + base64.URLEncoding.EncodeToString(secretbox.Seal(nonce[:], []byte("litellm_proxy:responses_api:response_id:"+routed+owner), &nonce, &key))
}

// routed is the id the router makes for openAIText of ownedGroup.
var routed = "resp_" + base64.StdEncoding.EncodeToString([]byte("litellm:custom_llm_provider:openai;model_id:"+ownedGroup+";response_id:resp_up_1"))

// hashedModel is the model_id of a deployment without one in the config: LiteLLM's is a hash,
// meteor-llm's the model's name (known_test.go).
var hashedModel = regexp.MustCompile(`model_id:([0-9a-f]{64}|gpt-mini-chat|gpt-azure|claude-sonnet|claude-bedrock|nova-bedrock);`)

// translatedID is the id of an answer translated from another API: LiteLLM makes one up, meteor-llm
// keeps the provider's.
var translatedID = regexp.MustCompile(`response_id:(chatcmpl-|msg_)[A-Za-z0-9_-]+`)

// reveal is text with its response ids opened: what is sealed in one, and what the router encoded in that.
func reveal(text string) string {
	return responseID.ReplaceAllStringFunc(text, func(id string) string {
		if plain, how, ok := unseal(id); ok {
			return "sealed with " + how + "<" + reveal(plain) + ">"
		}
		if plain, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(id, "resp_")); err == nil && strings.HasPrefix(string(plain), "litellm:") {
			return "encoded<" + translatedID.ReplaceAllString(hashedModel.ReplaceAllString(string(plain), "model_id:<unnamed>;"), "response_id:<translated>") + ">"
		}
		return id
	})
}

// sealedIDs are the response ids answered and those logged, opened. Those alike in the request and
// the answer have the same number: a caller that addresses a response is answered with the id it has,
// and a stream has one id.
func sealedIDs(req clientRequest, answer []byte, logs any) map[string]any {
	var seen []string
	number := func(text string) []string {
		var out []string
		for _, id := range responseID.FindAllString(text, -1) {
			if !slices.Contains(seen, id) {
				seen = append(seen, id)
			}
			out = append(out, fmt.Sprintf("%d %s", slices.Index(seen, id), reveal(id)))
		}
		return out
	}
	out := map[string]any{"asked": number(req.Path + " " + req.Body), "answered": number(string(answer))}
	var logged []any
	list, _ := logs.([]any)
	for _, l := range list {
		id, _ := lookup(l, "response", "id").(string)
		logged = append(logged, reveal(id))
	}
	out["logged"] = logged
	return out
}

// deletedReply is the upstream's answer to the deletion of openAIText.
var deletedReply = jsonReply(`{"id":"resp_up_1","object":"response","deleted":true}`)

var inputItemsReply = jsonReply(`{"object":"list","data":[{"id":"msg_in_1","type":"message","role":"user","content":[{"type":"input_text","text":"Say hello"}]}],` +
	`"first_id":"msg_in_1","last_id":"msg_in_1","has_more":false}`)

// ownedGroup is a group of one OpenAI deployment, whose id the config names.
const ownedGroup = "router-shared-latency-a"

func asKey(name, method, key, path, body string, replies ...reply) keyStep {
	return keyStep{name: name, logs: 1, owners: true, replies: replies,
		req: clientRequest{Method: method, Path: path, Body: body, NoAuth: true, Header: map[string]string{"Authorization": "Bearer " + key}}}
}

func creates(who, key, model, fields string, replies ...reply) keyStep {
	return asKey(who+" creates", http.MethodPost, key, "/v1/responses", fmt.Sprintf(`{"model":%q,"input":"Say hello"%s}`, model, fields), replies...)
}

func continuesResponse(who, key, model, id string, replies ...reply) keyStep {
	return asKey(who+" continues "+id, http.MethodPost, key, "/v1/responses", fmt.Sprintf(`{"model":%q,"input":"Say hello","previous_response_id":%q}`, model, id), replies...)
}

func captured(name string, s keyStep) keyStep {
	s.captureID = name
	return s
}

// storedCallGaps are what a call on a stored response that is answered differs in whoever makes it: the
// headers of the router's attempts and of the cost, the parameters LiteLLM sends the provider by
// default, and where and how fast the log says it was sent. Who owns the response, the status, the
// answer and the rest of the log are compared; a refusal is compared whole.
var storedCallGaps = []string{
	"$.header.x-litellm-attempted-retries", "$.header.x-litellm-attempted-fallbacks", "$.header.x-litellm-response-cost*",
	"$.upstream[0].header.content-type", "$.log[0].api_base", "$.log[0].hidden_params.litellm_overhead_time_ms",
}

// answersStored is a call on a stored response that the provider answers.
func answersStored(s keyStep, gaps ...string) keyStep {
	s.allow = slices.Concat(s.allow, storedCallGaps, gaps)
	return s
}

// addresses are the calls on the stored response id, which the provider answers.
func addresses(who, key, id string) []keyStep {
	return []keyStep{
		answersStored(asKey(who+" gets "+id, http.MethodGet, key, "/v1/responses/"+id, "", jsonReply(openAIText))),
		// LiteLLM asks for limit=20&order=desc, and logs a usage of zeros
		answersStored(asKey(who+" lists the input of "+id, http.MethodGet, key, "/v1/responses/"+id+"/input_items", "", inputItemsReply),
			"$.upstream[0].query", "$.log[0].metadata.usage_object"),
		// LiteLLM sends an empty object
		answersStored(asKey(who+" cancels "+id, http.MethodPost, key, "/v1/responses/"+id+"/cancel", "", jsonReply(openAIText)), "$.upstream[0].body"),
		continuesResponse(who, key, ownedGroup, id, jsonReply(openAIText)),
		// LiteLLM's log of a deletion is null
		answersStored(asKey(who+" deletes "+id, http.MethodDelete, key, "/v1/responses/"+id, "", deletedReply), "$.log[0]", "$.owners.logged[0]"),
	}
}

// unprovenOn is addresses for an id the proxy did not encrypt: the ids of the answers that name the response say that it
// is not known whose it is.
func unprovenOn(who, key, id string) []keyStep {
	steps := addresses(who, key, id)
	for i, s := range steps {
		steps[i].unproven = !strings.Contains(s.name, " lists ") && !strings.Contains(s.name, " deletes ")
	}
	return steps
}

func unprovenAt(s keyStep) keyStep {
	s.unproven = true
	return s
}

// refusedOn is addresses without replies: a proxy that sends one gets no answer.
func refusedOn(who, key, id string) []keyStep {
	steps := addresses(who, key, id)
	for i := range steps {
		steps[i].replies, steps[i].allow = nil, nil
	}
	return steps
}

func scenario(name string, steps ...[]keyStep) keyScenario {
	return keyScenario{name: name, steps: slices.Concat(steps...)}
}

// ownerKey makes key for the user and team, either "" for none.
func ownerKey(key, user, team string) keyStep {
	body, _ := json.Marshal(map[string]any{"key": key, "key_alias": key[3:]})
	if user != "" {
		body = append(body[:len(body)-1], fmt.Sprintf(`,"user_id":%q}`, user)...)
	}
	if team != "" {
		body = append(body[:len(body)-1], fmt.Sprintf(`,"team_id":%q}`, team)...)
	}
	s := generate(string(body))
	s.allow = []string{"$.body*"} // TestKeys' to compare, as keyOf's
	return s
}

// newTeams makes the teams LiteLLM's keys belong to; meteor-llm keeps no teams, only their ids.
func newTeams(t *testing.T, ids ...string) {
	t.Helper()
	for _, id := range ids {
		resp, err := litellmDB.do(t.Context(), clientRequest{Path: "/team/new", Body: fmt.Sprintf(`{"team_id":%q}`, id)})
		if err != nil || resp.Status != http.StatusOK {
			t.Fatalf("team %s: %v %d %s", id, err, resp.Status, resp.Body)
		}
	}
}

var openAIStreamReply = streamReply(openAIStream)

// TestNullLogs checks that a payload of null is the deletion's that logged it, however late it comes.
func TestNullLogs(t *testing.T) {
	t.Parallel()
	p := newProxy("test", "")
	defer p.close()
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n++
		w.Header().Set("x-litellm-call-id", fmt.Sprintf("call-%d", n))
	}))
	defer srv.Close()
	p.url = srv.URL
	begin := func(method string) {
		p.logs.reset()
		if _, err := p.do(t.Context(), clientRequest{Method: method, Path: "/v1/responses/resp_1"}); err != nil {
			t.Fatal(err)
		}
	}
	logs := func(want int) {
		t.Helper()
		got := p.logs.own()
		if len(got) != want {
			t.Errorf("the case got %d payloads, want %d", len(got), want)
		}
		for _, l := range got {
			if l != nil {
				t.Errorf("the case got %v, want null", l)
			}
		}
	}
	null := func() {
		resp, err := http.Post(p.logs.srv.URL, "application/json", strings.NewReader("[null]"))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	begin(http.MethodDelete)
	logs(0)
	begin(http.MethodDelete)
	null() // the first deletion's
	logs(0)
	null()
	logs(1)
	begin(http.MethodGet)
	null()
	logs(0)
}

// TestResponseOwners: a stored response is its maker's (LiteLLM's ResponsesIDSecurity).
func TestResponseOwners(t *testing.T) {
	inLane(t, &keysLane)
	alice, bob := keyOf(keyAlice, "alice"), keyOf(keyBob, "bob")
	both := []keyStep{alice, bob}
	made := captured("ALICES", creates("alice", keyAlice, ownedGroup, "", jsonReply(openAIText)))
	const (
		one, oneToo, two         = "sk-compat-owner-one-00000001", "sk-compat-owner-one-00000002", "sk-compat-owner-two-00000003"
		oneRed, twoRed, oneBlue  = "sk-compat-owner-one-red-0004", "sk-compat-owner-two-red-0005", "sk-compat-owner-one-blue-006"
		red, redToo, blue, alone = "sk-compat-owner-red-00000007", "sk-compat-owner-red-00000008", "sk-compat-owner-blue-0000009", "sk-compat-owner-alone-000010"
	)
	newTeams(t, "owners-red", "owners-blue")
	keys := []keyStep{
		ownerKey(one, "owner-1", ""), ownerKey(oneToo, "owner-1", ""), ownerKey(two, "owner-2", ""),
		ownerKey(oneRed, "owner-1", "owners-red"), ownerKey(twoRed, "owner-2", "owners-red"), ownerKey(oneBlue, "owner-1", "owners-blue"),
		ownerKey(red, "", "owners-red"), ownerKey(redToo, "", "owners-red"), ownerKey(blue, "", "owners-blue"), ownerKey(alone, "", ""),
	}
	// who may read what each of them made
	matrix := slices.Clone(keys)
	for _, maker := range []struct {
		name, key string
		readers   []string
	}{
		{"USERS", one, []string{oneToo, oneRed, oneBlue}},
		{"TEAMUSERS", oneRed, []string{oneRed}},
		{"TEAMS", red, []string{redToo, oneRed, twoRed}},
		{"KEYS", alone, []string{alone}},
	} {
		matrix = append(matrix, captured(maker.name, creates(maker.key, maker.key, ownedGroup, "", jsonReply(openAIText))))
		for _, k := range []string{one, oneToo, two, oneRed, twoRed, oneBlue, red, redToo, blue, alone} {
			get := asKey(k+" gets $"+maker.name, http.MethodGet, k, "/v1/responses/$"+maker.name, "")
			if slices.Contains(maker.readers, k) || k == maker.key {
				get.replies = []reply{jsonReply(openAIText)}
				get = answersStored(get)
			}
			matrix = append(matrix, get)
		}
	}
	const compare = `,"prompt_cache_options":{"comparison_response_id":%s}`
	const compareExtra = `,"extra_body":{"prompt_cache_options":{"comparison_response_id":%s}}`
	comparing := func(who, key, fields string, replies ...reply) keyStep {
		s := creates(who, key, ownedGroup, fields, replies...)
		s.name = who + " creates with " + fields
		return s
	}
	cached := func(who, key, fields string, replies ...reply) keyStep {
		s := creates(who, key, "gpt-mini-chat", fields+`,"cache":{"use-cache":true}`, replies...)
		s.name = who + " creates cached" + fields
		s.allow = cachedAs(key, "", "", 1).allow
		return s
	}
	tampered := []byte(seal(masterKey, ";user_id:key:x;team_id:"))
	tampered[60] ^= 3
	unmanaged := []keyStep{alice}
	for _, id := range []string{"resp_up_1", routed, string(tampered), seal("another key", ";user_id:;team_id:"), seal(masterKey, ";user_id:;team_id:")} {
		unmanaged = append(unmanaged, refusedOn("alice", keyAlice, id)...)
	}
	bridged := func(model string, answer reply) keyScenario {
		create := captured("ALICES", creates("alice", keyAlice, model, "", answer))
		// LiteLLM logs the id it made up for the translated answer, which no client gets
		create.allow = []string{"$.owners.logged[0]"}
		if model == "claude-bedrock" {
			// where the call was sent, which is not logged for Bedrock (known_test.go)
			create.allow = append(create.allow, "$.log[0].api_base")
		}
		stream := creates("alice", keyAlice, model, `,"stream":true`, map[string]reply{
			"claude-sonnet": streamReply(anthropicStream), "claude-bedrock": {Status: http.StatusOK, ContentType: converseStreamType, Body: converseStream},
		}[model])
		// LiteLLM logs the parameters of the translated request (known_test.go, for the tests of the translations)
		stream.allow = append([]string{"$.log[0].model_parameters.*"}, create.allow[1:]...)
		return scenario("bridged/"+model, both, []keyStep{create,
			asKey("bob gets it", http.MethodGet, keyBob, "/v1/responses/$ALICES", ""),
			asKey("bob deletes it", http.MethodDelete, keyBob, "/v1/responses/$ALICES", ""),
			continuesResponse("bob", keyBob, model, "$ALICES"), stream,
		})
	}
	runKeyScenarios(t, []keyScenario{
		scenario("other-key", both, []keyStep{made}, addresses("bob", keyBob, "$ALICES")),
		scenario("owner", []keyStep{alice, made}, addresses("alice", keyAlice, "$ALICES")),
		scenario("master", both, []keyStep{made}, addresses("the admin", masterKey, "$ALICES"),
			[]keyStep{captured("ADMINS", creates("the admin", masterKey, ownedGroup, "", jsonReply(openAIText)))},
			refusedOn("bob", keyBob, "$ADMINS"), addresses("the admin", masterKey, "$ADMINS"), unprovenOn("the admin", masterKey, routed)),
		scenario("unmanaged", unmanaged),
		scenario("users-and-teams", matrix),
		scenario("streams", both, []keyStep{
			creates("alice", keyAlice, ownedGroup, `,"stream":true`, openAIStreamReply), made,
			answersStored(asKey("alice streams it", http.MethodGet, keyAlice, "/v1/responses/$ALICES?stream=true", "", openAIStreamReply)),
			asKey("bob streams it", http.MethodGet, keyBob, "/v1/responses/$ALICES?stream=true", ""),
			creates("bob", keyBob, ownedGroup, `,"stream":true,"previous_response_id":"$ALICES"`),
			creates("alice", keyAlice, ownedGroup, `,"stream":true,"previous_response_id":"$ALICES"`, openAIStreamReply),
		}),
		scenario("comparisons", both, []keyStep{
			made,
			comparing("alice", keyAlice, fmt.Sprintf(compare, `"$ALICES"`), jsonReply(openAIText)),
			comparing("bob", keyBob, fmt.Sprintf(compare, `"$ALICES"`)),
			comparing("bob", keyBob, fmt.Sprintf(compareExtra, `"$ALICES"`)),
			comparing("bob", keyBob, fmt.Sprintf(compare, `"resp_up_1"`)),
			comparing("bob", keyBob, fmt.Sprintf(compare, `""`)),
		}),
		scenario("cache", []keyStep{alice,
			cached("alice", keyAlice, "", jsonReply(openAIText)), cached("alice", keyAlice, ""),
			cached("alice", keyAlice, `,"stream":true`, openAIStreamReply), cached("alice", keyAlice, `,"stream":true`),
		}),
		// answered with the provider's id of the one it continues, whose id alice is given again
		scenario("another-deployment", []keyStep{alice, made,
			continuesResponse("alice", keyAlice, "router-shared-latency-b", "$ALICES", jsonReply(openAIText)),
		}),
		scenario("unknown-model", both, []keyStep{made, continuesResponse("bob", keyBob, "nope", "$ALICES")}),
		scenario("azure", both, []keyStep{captured("ALICES", creates("alice", keyAlice, "gpt-azure", "", jsonReply(openAIText))),
			// the group logged is the deployment's id: LiteLLM's is a hash for one the config does not name
			answersStored(asKey("alice gets it", http.MethodGet, keyAlice, "/v1/responses/$ALICES", "", jsonReply(openAIText)), "$.log[0].model_group"),
			asKey("bob gets it", http.MethodGet, keyBob, "/v1/responses/$ALICES", ""),
			continuesResponse("bob", keyBob, "gpt-azure", "$ALICES"),
			continuesResponse("alice", keyAlice, "gpt-azure", "$ALICES", jsonReply(openAIText)),
		}),
		bridged("claude-sonnet", jsonReply(anthropicText)),
		bridged("claude-bedrock", jsonReply(converseText)),
	})
}

// TestResponseOwnersAcross: a user or team id that looks like another's in the id of a response lets nobody
// else at it, whichever proxy made it, and an ordinary one lets its owner at it from both.
func TestResponseOwnersAcross(t *testing.T) {
	inLane(t, &keysLane)
	owners := []struct {
		key, user, team string
		// interchangeable is whether the other proxy knows the owner
		interchangeable bool
	}{
		{"sk-compat-across-0001", "across-alice", "", true},
		{"sk-compat-across-0002", "escaped:across-alice", "", true},
		{"sk-compat-across-0003", "across;alice", "", false},
		{"sk-compat-across-0004", "escaped:across%3Balice", "", true},
		{"sk-compat-across-0005", "across", "", true},
		{"sk-compat-across-0006", "", "across-red", true},
		{"sk-compat-across-0007", "", "escaped:across-red", true},
		{"sk-compat-across-0008", "", "across-red;west", false},
		{"sk-compat-across-0009", "", "escaped:across-red%3Bwest", true},
	}
	for _, o := range owners {
		if o.team != "" {
			newTeams(t, o.team)
		}
		for _, p := range []*proxy{litellmDB, meteorDB} {
			if resp, err := p.do(t.Context(), ownerKey(o.key, o.user, o.team).req); err != nil || resp.Status != http.StatusOK {
				t.Fatalf("%s: key of %q %q: %v %d %s", p.name, o.user, o.team, err, resp.Status, resp.Body)
			}
		}
	}
	for from, readers := range map[*proxy][]*proxy{litellmDB: {meteorDB}, meteorDB: {litellmDB, meteorDB}} {
		for _, maker := range owners {
			from.upstream.script(jsonReply(openAIText))
			resp, err := from.do(t.Context(), creates("", maker.key, ownedGroup, "").req)
			var b struct{ ID string }
			if err != nil || json.Unmarshal(resp.Body, &b) != nil || b.ID == "" {
				t.Fatalf("%s: %v %s", from.name, err, resp.Body)
			}
			for _, to := range readers {
				for _, reader := range owners {
					want := http.StatusForbidden
					if reader.key == maker.key && (maker.interchangeable || from == to) {
						want = http.StatusOK
					}
					to.upstream.script(jsonReply(openAIText))
					got, err := to.do(t.Context(), asKey("", http.MethodGet, reader.key, "/v1/responses/"+b.ID, "").req)
					if err != nil || got.Status != want {
						t.Errorf("%s: %q %q reads what %s made for %q %q: %v %d, want %d", to.name, reader.user, reader.team, from.name, maker.user, maker.team, err, got.Status, want)
					}
				}
			}
		}
	}
}

// settingsPair starts a pair with settings of its own, on the keys of litellmDB and meteorDB.
func settingsPair(t *testing.T, name, settings string, environment ...string) (l, m *proxy) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin, err := buildMeteor(dir)
	if err != nil {
		t.Fatal(err)
	}
	l, m = newProxy("litellm-"+name, ""), newProxy("meteor-llm-"+name, "")
	for p, db := range map[*proxy]string{l: litellmDB.databaseURL, m: "sqlite://" + filepath.Join(dir, "keys.db")} {
		p.databaseURL, p.settings, p.environment = db, settings, environment
		t.Cleanup(p.close)
	}
	var stopL, stopM func()
	var errL, errM error
	var wg sync.WaitGroup
	wg.Go(func() { stopL, errL = startLiteLLM(dir, l) })
	wg.Go(func() { stopM, errM = startMeteor(dir, bin, m) })
	wg.Wait()
	for _, stop := range []func(){stopL, stopM} {
		if stop != nil {
			t.Cleanup(stop)
		}
	}
	if err := errors.Join(errL, errM); err != nil {
		t.Fatal(err)
	}
	return l, m
}

// TestResponseOwnerSettings: the settings that let every caller at the responses, and what the ids are
// encrypted with.
func TestResponseOwnerSettings(t *testing.T) {
	inLane(t, &keysLane)
	if os.Getenv(litellmDB.urlEnv) != "" {
		t.Skip("the database of a LiteLLM already running is not known")
	}
	both := []keyStep{keyOf(keyAlice, "alice"), keyOf(keyBob, "bob")}
	made := captured("ALICES", creates("alice", keyAlice, ownedGroup, "", jsonReply(openAIText)))
	stream := creates("alice", keyAlice, ownedGroup, `,"stream":true`, openAIStreamReply)
	t.Run("disabled", func(t *testing.T) {
		l, m := settingsPair(t, "disabled", "  disable_responses_id_security: true\n")
		runKeyScenariosOn(t, l, m, []keyScenario{
			scenario("ids", both, []keyStep{made, stream}, addresses("bob", keyBob, "$ALICES"), addresses("alice", keyAlice, "$ALICES"),
				[]keyStep{continuesResponse("bob", keyBob, ownedGroup, "resp_up_1", jsonReply(openAIText))},
				addresses("bob", keyBob, seal(masterKey, ";user_id:other;team_id:"))),
		})
	})
	t.Run("unmanaged-salted", func(t *testing.T) {
		l, m := settingsPair(t, "salted", "  allow_unmanaged_response_ids: true\n  encryption_algorithm: aes-256-gcm\n", "LITELLM_SALT_KEY="+saltKey)
		unreadable := asKey("bob gets one of another key", http.MethodGet, keyBob, "/v1/responses/"+seal(masterKey, ";user_id:other;team_id:"), "")
		// a 400 on both: LiteLLM finds no deployment for it, meteor-llm several that may hold it
		unreadable.allow = []string{"$.log[0].error_information.normalized_error", "$.log[0].model_group", "$.owners.answered"}
		runKeyScenariosOn(t, l, m, []keyScenario{
			scenario("ids", both, []keyStep{made, stream}, refusedOn("bob", keyBob, "$ALICES"), addresses("alice", keyAlice, "$ALICES"),
				unprovenOn("bob", keyBob, routed),
				[]keyStep{unprovenAt(continuesResponse("bob", keyBob, ownedGroup, "resp_up_1", jsonReply(openAIText))),
					asKey("bob gets one of another algorithm", http.MethodGet, keyBob, "/v1/responses/"+seal(saltKey, ";user_id:other;team_id:"), "")},
				// encrypted with the master key, which is not the signing key: an id like any other
				[]keyStep{unreadable}),
		})
		// each proxy reads the other's ids
		for from, to := range map[*proxy]*proxy{l: m, m: l} {
			from.upstream.script(jsonReply(openAIText))
			resp, err := from.do(t.Context(), made.req)
			var b struct{ ID string }
			if err != nil || json.Unmarshal(resp.Body, &b) != nil || b.ID == "" {
				t.Fatalf("%s: %v %s", from.name, err, resp.Body)
			}
			for key, want := range map[string]int{keyAlice: http.StatusOK, keyBob: http.StatusForbidden} {
				to.upstream.script(jsonReply(openAIText))
				got, err := to.do(t.Context(), asKey("", http.MethodGet, key, "/v1/responses/"+b.ID, "").req)
				if err != nil || got.Status != want {
					t.Errorf("%s reads %s's id: %v %d %s, want %d", to.name, from.name, err, got.Status, got.Body, want)
				}
			}
		}
	})
}

package responseid_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responseid"
)

type memItems struct {
	items []responseid.Item
	reads int
	err   error
}

func (m *memItems) AddItems(_ context.Context, items []responseid.Item) error {
	m.items = append(m.items, items...)
	return m.err
}

func (m *memItems) Items(_ context.Context, hashes []string, since time.Time) ([]responseid.Item, error) {
	m.reads++
	var out []responseid.Item
	for _, i := range m.items {
		if slices.Contains(hashes, i.Hash) && !i.At.Before(since) {
			out = append(out, i)
		}
	}
	return out, m.err
}

const (
	noRecord    = "Forbidden. The input references an item this proxy has no record of"
	noItemOwner = "Forbidden. An item of the input has no associated owner"
	itemOfUser  = "Forbidden. An item of the input is not associated with the user"
	itemOfTeam  = "Forbidden. An item of the input is not associated with the team"
)

func refs(ids ...string) []responseid.InputItem {
	items := make([]responseid.InputItem, len(ids))
	for i, id := range ids {
		items[i] = responseid.InputItem{ID: id, Reference: true}
	}
	return items
}

func authorizeItems(t *testing.T, s *responseid.Security, items []responseid.InputItem, who hook.UserAPIKeyAuth) error {
	t.Helper()
	v, err := s.AuthorizeNamed(t.Context(), responseid.Named{Items: items}, who)
	if len(v.Others) != 0 {
		t.Errorf("others' %v", v.Others)
	}
	return cmp.Or(err, v.Items)
}

func TestAuthorizeItems(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name         string
		maker, asker hook.UserAPIKeyAuth
		want         string
	}{
		{"its user", user("u1", "red"), user("u1", "red"), ""},
		{"another user", user("u1", "red"), user("u2", "red"), itemOfUser},
		{"the user in another team", user("u1", "red"), user("u1", "blue"), itemOfTeam},
		{"the user in no team", user("u1", "red"), user("u1", ""), itemOfTeam},
		{"another of the team", user("", "red"), user("u2", "red"), ""},
		{"another team", user("", "red"), user("", "blue"), itemOfTeam},
		{"its key", alice, alice, ""},
		{"another key", alice, bob, itemOfUser},
		{"a user named as the key", alice, user("key:"+alice.APIKeyHash, ""), itemOfUser},
		{"the key a user is named as", user("key:"+alice.APIKeyHash, ""), alice, itemOfUser},
		{"nobody's", hook.UserAPIKeyAuth{}, alice, noItemOwner},
		{"the admin's", admin, alice, itemOfUser},
		{"the admin", alice, admin, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store := &memItems{}
			s := security(responseid.Settings{Items: store})
			ids := []string{"msg_1", "rs_1", "msg_1"}
			if err := s.RecordItems(t.Context(), ids, nil, tt.maker); err != nil || len(store.items) != 2 {
				t.Fatalf("%v, stored %+v", err, store.items)
			}
			for _, i := range store.items {
				if len(i.Hash) != 64 || strings.Contains(i.Hash, "msg_1") {
					t.Errorf("stored %+v", i)
				}
			}
			refused(t, authorizeItems(t, s, refs(ids...), tt.asker), tt.want)
			// one item too many
			want := tt.want
			if want == "" && tt.asker.UserRole != hook.RoleProxyAdmin {
				want = noRecord
			}
			refused(t, authorizeItems(t, s, refs("msg_1", "msg_2"), tt.asker), want)
			// what is recorded for another is not without a record
			lenient := security(responseid.Settings{Items: store, AllowUnmanaged: true})
			refused(t, authorizeItems(t, lenient, refs("msg_2", "msg_1"), tt.asker), tt.want)
			refused(t, authorizeItems(t, security(responseid.Settings{Items: store, Disabled: true}), refs(ids...), tt.asker), "")
		})
	}
}

// Whoever else was given an item, each may reference it.
func TestItemOfSeveral(t *testing.T) {
	t.Parallel()
	for _, first := range []hook.UserAPIKeyAuth{alice, bob} {
		s := security(responseid.Settings{Items: &memItems{}})
		for _, who := range []hook.UserAPIKeyAuth{first, alice, bob} {
			if err := s.RecordItems(t.Context(), []string{"msg_1"}, nil, who); err != nil {
				t.Fatal(err)
			}
		}
		refused(t, authorizeItems(t, s, refs("msg_1"), alice), "")
		refused(t, authorizeItems(t, s, refs("msg_1"), bob), "")
		refused(t, authorizeItems(t, s, refs("msg_1"), user("u1", "")), itemOfUser)
	}
}

func TestItemsAcrossKeysAndTime(t *testing.T) {
	t.Parallel()
	store := &memItems{}
	if err := security(responseid.Settings{Items: store}).RecordItems(t.Context(), []string{"msg_1"}, nil, alice); err != nil {
		t.Fatal(err)
	}
	rotated := security(responseid.Settings{Items: store, SigningKeys: []string{"new", masterKey}})
	refused(t, authorizeItems(t, rotated, refs("msg_1"), alice), "")
	refused(t, authorizeItems(t, rotated, refs("msg_1"), bob), itemOfUser)
	refused(t, authorizeItems(t, security(responseid.Settings{Items: store, SigningKeys: []string{"new"}}), refs("msg_1"), alice), noRecord)
	store.items[0].At = time.Now().Add(-responseid.ItemRetention - time.Minute)
	refused(t, authorizeItems(t, rotated, refs("msg_1"), alice), noRecord)
}

func TestItemsWithoutStore(t *testing.T) {
	t.Parallel()
	s := security(responseid.Settings{})
	if s.RecordsItems() || s.RecordItems(t.Context(), []string{"msg_1"}, nil, alice) != nil {
		t.Error("recorded nowhere")
	}
	refused(t, authorizeItems(t, s, refs("msg_1"), alice), noRecord)
	refused(t, authorizeItems(t, s, refs("msg_1"), admin), "")
	refused(t, authorizeItems(t, security(responseid.Settings{AllowUnmanaged: true}), refs("msg_1"), alice), "")

	down := &memItems{err: errors.New("down")}
	s = security(responseid.Settings{Items: down, AllowUnmanaged: true})
	if err := authorizeItems(t, s, refs("msg_1"), alice); !errors.Is(err, down.err) {
		t.Errorf("err = %v, with a store that is down", err)
	}
	if err := authorizeItems(t, s, nil, alice); err != nil || down.reads != 1 {
		t.Errorf("%v after %d reads", err, down.reads)
	}
}

func TestInputItems(t *testing.T) {
	t.Parallel()
	for item, want := range map[string]bool{
		`{"type":"item_reference","id":"x"}`:                             true,
		`{"type":"item_reference","id":"x","content":"c","role":"user"}`: true,
		`{"id":"x"}`:                                   true,
		`{"type":null,"id":"x"}`:                       true,
		`{"id":"x","role":"assistant"}`:                true,
		`{"id":"x","role":"assistant","content":"hi"}`: false,
		`{"id":"x","role":"assistant","content":[{"type":"output_text","text":"a"}]}`: false,
		`{"type":"message","id":"x","role":"assistant","content":[{"text":"a"}]}`:     false,
		`{"type":"message","id":"x","role":"assistant","content":[]}`:                 true,
		`{"type":"message","id":"x"}`:                                                 true,
		`{"type":"reasoning","id":"x","summary":[],"encrypted_content":"e"}`:          false,
		`{"type":"reasoning","id":"x","summary":[{"text":"s"}]}`:                      true,
		`{"type":"reasoning","id":"x","summary":[],"encrypted_content":null}`:         true,
		`{"type":"image_generation_call","id":"x"}`:                                   true,
		`{"type":"image_generation_call","id":"x","status":"completed","size":"a"}`:   true,
		`{"type":"image_generation_call","id":"x","result":"aGk="}`:                   false,
		`{"type":"function_call","id":"x","call_id":"c","name":"n","arguments":"{}"}`: false,
		`{"type":"function_call_output","id":"x","call_id":"c","output":""}`:          false,
		`{"type":"function_call","id":"x"}`:                                           true,
		`{"type":"web_search_call","id":"x","status":"completed","agent":{"a":1}}`:    true,
		`{"type":"web_search_call","id":"x","action":{"type":"search"}}`:              false,
		`{"type":"compaction","id":"x"}`:                                              true,
		`{"type":"compaction","id":"x","encrypted_content":"e"}`:                      false,
		`{"type":"compaction_trigger","id":"x"}`:                                      false,
		`{"type":"item_reference"}`:                                                   false,
		`{"type":"item_reference","id":1}`:                                            false,
		`{"role":"user","content":"hi"}`:                                              false,
		`"x"`:                                                                         false,
	} {
		var v any
		if err := json.Unmarshal([]byte(item), &v); err != nil {
			t.Fatal(item, err)
		}
		got := responseid.InputItems([]any{v, map[string]any{"id": ""}})
		if len(got) > 1 || len(got) == 1 && got[0].ID != "x" || (len(got) == 1 && got[0].Reference) != want {
			t.Errorf("%s: %+v, want a reference: %v", item, got, want)
		}
	}
	for _, input := range []any{nil, "msg_1", map[string]any{"id": "x"}, []any{map[string]any{"role": "user", "content": "hi"}, "x", map[string]any{"id": 1}}} {
		if got := responseid.InputItems(input); got != nil {
			t.Errorf("%v: %+v", input, got)
		}
	}
	approval := map[string]any{"type": "mcp_approval_response", "approval_request_id": "mcpr_1", "approve": true}
	if got := responseid.InputItems([]any{approval}); !slices.Equal(got, []responseid.InputItem{{ID: "mcpr_1", Reference: true}}) {
		t.Errorf("%+v", got)
	}
}

// An item sent with its content needs no record. One recorded for others goes without its id.
func TestItemsWithContent(t *testing.T) {
	t.Parallel()
	whole := []responseid.InputItem{{ID: "msg_1"}}
	mixed := []responseid.InputItem{{ID: "msg_1"}, {ID: "msg_1", Reference: true}}
	answer := responseid.InputItems([]any{map[string]any{"type": "mcp_approval_response", "approval_request_id": "msg_1", "approve": true}})
	for _, allow := range []bool{false, true} {
		store := &memItems{}
		s := security(responseid.Settings{Items: store, AllowUnmanaged: allow})
		refused(t, authorizeItems(t, s, whole, bob), "")
		refused(t, authorizeItems(t, s, answer, bob), map[bool]string{false: noRecord}[allow])
		refused(t, authorizeItems(t, s, mixed, bob), map[bool]string{false: noRecord}[allow])
		if err := s.RecordItems(t.Context(), []string{"msg_1"}, nil, alice); err != nil {
			t.Fatal(err)
		}
		if v, err := s.AuthorizeNamed(t.Context(), responseid.Named{Items: append(whole, responseid.InputItem{ID: "msg_2"})}, bob); cmp.Or(err, v.Items) != nil || !maps.Equal(v.Others, map[string]bool{"msg_1": true}) {
			t.Errorf("%+v, %v", v, err)
		}
		refused(t, authorizeItems(t, s, mixed, bob), itemOfUser)
		refused(t, authorizeItems(t, s, answer, bob), itemOfUser)
		refused(t, authorizeItems(t, s, answer, alice), "")
		refused(t, authorizeItems(t, s, mixed, alice), "")
		refused(t, authorizeItems(t, s, whole, admin), "")
	}
	refused(t, authorizeItems(t, security(responseid.Settings{}), whole, bob), "")
	refused(t, authorizeItems(t, security(responseid.Settings{}), answer, bob), noRecord)
	refused(t, authorizeItems(t, security(responseid.Settings{AllowUnmanaged: true}), answer, bob), "")
	down := &memItems{err: errors.New("down")}
	if err := authorizeItems(t, security(responseid.Settings{Items: down}), whole, bob); !errors.Is(err, down.err) {
		t.Errorf("err = %v, with a store that is down", err)
	}
}

func TestWithoutIDs(t *testing.T) {
	t.Parallel()
	s := security(responseid.Settings{Items: &memItems{}})
	const in = `[{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"a"}]},{"type":"message","id":"msg_2","content":"b"},` +
		`{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"e"},{"role":"user","content":"msg_1"},"msg_1",` +
		`{"type":"function_call","id":"fc_1","call_id":"c","name":"n","arguments":"{}"},{"type":"function_call_output","call_id":"msg_1","output":""}]`
	const want = `[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"a"}]},{"type":"message","id":"msg_2","content":"b"},` +
		`{"type":"reasoning","summary":[],"encrypted_content":"e"},{"role":"user","content":"msg_1"},"msg_1",` +
		`{"type":"function_call","call_id":"c","name":"n","arguments":"{}"},{"type":"function_call_output","call_id":"msg_1","output":""}]`
	parse := func(text string) (v any) {
		if err := json.Unmarshal([]byte(text), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	others := map[string]bool{"msg_1": true, "rs_1": true, "fc_1": true, "mcpr_1": true}
	input := parse(in)
	if got := s.WithoutIDs(input, others); !reflect.DeepEqual(got, parse(want)) {
		t.Errorf("%v", got)
	}
	if !reflect.DeepEqual(input, parse(in)) {
		t.Errorf("the input itself changed: %v", input)
	}
	for _, v := range []any{nil, "hi", []any{}} {
		if got := s.WithoutIDs(v, others); !reflect.DeepEqual(got, v) {
			t.Errorf("%v: %v", v, got)
		}
	}
	// an approval request and its answer still name each other
	approval := parse(`[{"type":"mcp_approval_request","id":"mcpr_1","name":"n","arguments":"{}"},{"type":"mcp_approval_response","approval_request_id":"mcpr_1","approve":true}]`)
	if items := responseid.InputItems(approval); len(items) != 2 || items[0].Reference || items[1].Reference {
		t.Errorf("%+v", items)
	}
	got, _ := s.WithoutIDs(approval, others).([]any)
	id, _ := got[0].(map[string]any)["id"].(string)
	if !strings.HasPrefix(id, "mcpr_") || len(id) < 32 || len(id) > 64 || id != got[1].(map[string]any)["approval_request_id"] || !reflect.DeepEqual(any(got), s.WithoutIDs(approval, others)) {
		t.Errorf("%v", got)
	}
}

// An item of a type that must have an id gets one of the proxy's, of the type its own was.
func TestWithoutIDsWhereOneIsRequired(t *testing.T) {
	t.Parallel()
	s := security(responseid.Settings{Items: &memItems{}})
	for kind, id := range map[string]string{
		"mcp_call": "mcp_1", "mcp_list_tools": "mcpl_1", "code_interpreter_call": "ci_1", "file_search_call": "fs_1", "web_search_call": "ws_1",
		"computer_call": "cu_1", "image_generation_call": "ig_1", "local_shell_call": "lsh_1",
	} {
		item := map[string]any{"type": kind, "id": id, "approval_request_id": "mcpr_1", "status": "completed"}
		others := map[string]bool{id: true, "mcpr_1": true}
		got, _ := s.WithoutIDs([]any{item}, others).([]any)[0].(map[string]any)
		sent, _ := got["id"].(string)
		prefix, _, _ := strings.Cut(id, "_")
		if !strings.HasPrefix(sent, prefix+"_") || sent == id || len(sent) < 32 || len(sent) > 64 || got["approval_request_id"] != nil || got["status"] != "completed" {
			t.Errorf("%s: %v", kind, got)
		}
		if again, _ := s.WithoutIDs([]any{item}, others).([]any)[0].(map[string]any); again["id"] != sent {
			t.Errorf("%s: %v, then %v", kind, sent, again["id"])
		}
	}
}

func TestOutput(t *testing.T) {
	t.Parallel()
	o := &responseid.Output{}
	message := map[string]any{"type": "message", "id": "msg_1", "content": "hi"}
	reasoning := map[string]any{"type": "reasoning", "id": "rs_1"}
	add := func() {
		for _, v := range []any{message, reasoning, map[string]any{"type": "message"}, message, nil} {
			o.Add(v)
		}
	}
	add()
	if got, _, _ := o.Take(); len(got) != 2 {
		t.Errorf("took %q", got)
	}
	if ids, containers, files := o.Take(); ids != nil || containers != nil || files != nil {
		t.Errorf("took %q, %q again", ids, files)
	}
	o.Unstored = true
	add()
	if got, _, _ := o.Take(); !slices.Equal(got, []string{"rs_1"}) {
		t.Errorf("took %q of an answer the provider does not store", got)
	}
}

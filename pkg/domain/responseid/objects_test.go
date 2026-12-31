package responseid_test

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responseid"
)

func fields(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(body, err)
	}
	return m
}

func TestObjects(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]string{
		// a container to run in
		`{"tools":[{"type":"code_interpreter","container":"c1"}]}`:                                                                                      "c1",
		`{"tools":[{"type":"shell","environment":{"type":"container_reference","container_id":"c1"}}]}`:                                                 "c1",
		`{"input":[{"type":"additional_tools","tools":[{"type":"code_interpreter","container":"c1"}]}]}`:                                                "c1",
		`{"container":"c1","messages":[]}`:                                                                                                              "c1",
		`{"container":{"id":"c1","skills":[{"type":"custom","skill_id":"s"}]}}`:                                                                         "c1",
		`{"extra_body":{"container":{"id":"c1"},"tools":[{"container":"c2"}]}}`:                                                                         "c1 c2",
		`{"tools":[{"type":"code_interpreter","container":{"type":"auto","file_ids":["f1","f2"]}}]}`:                                                    "file:f1 file:f2",
		`{"tools":[{"type":"shell","environment":{"type":"container_auto","file_ids":["f1"]}}],"container":{"skills":null}}`:                            "file:f1",
		`{"input":[{"type":"message","container_id":"c1"},[{"type":"x_call","container_id":"c2"}]]}`:                                                    "c1 c2",
		`{"input":[{"type":"x_call","container":{"id":"c1"},"environment":[{"container_id":"c2"}],"y":{"container_id":"c3"}}]}`:                         "c1 c2 c3",
		`{"x":{"input":[{"type":"shell_call","container_id":"c1"}]},"extra_body":{"extra_body":{"input":[{"type":"shell_call","container_id":"c2"}]}}}`: "c1 c2",
		// one a call ran in
		`{"input":[{"type":"code_interpreter_call","id":"ci_1","code":"","container_id":"c1","outputs":[{"file_id":"f1"}]}]}`: "past:c1",
		`{"extra_body":{"input":[{"type":"shell_call","environment":{"type":"container_reference","container_id":"c1"}}]}}`:   "past:c1",
		// a file to read
		`{"input":[{"role":"user","content":[{"type":"input_file","file_id":"f1"},{"type":"input_image","file_id":"f2"}]}]}`:                                    "file:f1 file:f2",
		`{"input":[{"type":"function_call_output","output":[{"type":"input_file","file_id":"f1"}]},{"type":"computer_call_output","output":{"file_id":"f2"}}]}`: "file:f1 file:f2",
		`{"prompt":{"id":"p","variables":{"file_id":"f0","container":"c0","doc":{"type":"input_file","file_id":"f1"}}}}`:                                        "file:f1",
		`{"messages":[{"role":"user","content":[{"type":"file","file":{"file_id":"f1"}}]}]}`:                                                                    "file:f1",
		`{"messages":[{"role":"user","content":[{"type":"document","source":{"type":"file","file_id":"f1"}},{"type":"container_upload","file_id":"f2"},` +
			`{"type":"tool_result","content":[{"type":"image","source":{"type":"file","file_id":"f3"}}]}]}]}`: "file:f1 file:f2 file:f3",
		`{"tools":[{"type":"image_generation","input_image_mask":{"file_id":"f1"}}]}`: "file:f1",
		// a type hides nothing but the field of its own
		`{"type":"code_execution_output","container":"c1","extra_body":{"type":"x_code_execution_output","container":"c2"}}`:                                                   "c1 c2",
		`{"tools":[{"type":"code_execution_output","file_id":"x","function":{"type":"code_interpreter","container":"c1"}},{"type":"x_code_execution_output","file_id":"f1"}]}`: "c1 file:f1 file:x",
		`{"type":"tool_use","input":[{"role":"user","content":[{"type":"input_file","file_id":"f1"}]}]}`:                                                                       "file:f1",
		`{"input":[{"type":"tool_use","input":{"container_id":"c1"}},{"type":"x_tool_use","y":{"type":"x_tool_use","input":{"file_id":"f1"}}}]}`:                               "c1 file:f1",
		`{"input":{"type":"x_call","container_id":"c1"}}`: "c1",
		`{"tools":[{"type":"code_interpreter","variables":{"container":"c1"}}],"variables":{"file_id":"f1"},"x":{"prompt":{"variables":{"file_id":"f2"}}}}`: "c1 file:f1 file:f2",
		// data of the model's or the client's, and what earlier answers cite and resulted in
		`{"messages":[{"role":"assistant","content":[{"type":"tool_use","input":{"container_id":"x","file_id":"x"}},{"type":"mcp_tool_use","input":{"file_ids":["x"]}},` +
			`{"type":"text","text":"a","citations":[{"file_id":"x"}]},{"type":"bash_code_execution_tool_result","content":{"content":[{"type":"bash_code_execution_output","file_id":"x"}]}}]}]}`: "",
		`{"input":[{"role":"assistant","content":[{"type":"output_text","annotations":[{"type":"container_file_citation","container_id":"x","file_id":"x"}]}]},` +
			`{"type":"file_search_call","results":[{"file_id":"x"}]},{"type":"tool_search_call","arguments":{"container":"x"}}]}`: "",
		`{"client_metadata":{"container_id":"x"},"response_format":{"type":"json_object","response_schema":{"properties":{"file_id":"x"}}},"metadata":{"container_id":"x","file_id":"x"},"tools":[{"type":"function","parameters":{"default":{"container_id":"x"}}},{"type":"mcp","headers":{"container":"x"}}]}`: "",
		`{"fallbacks":[{"model":"m","container":"x"}],"container":null,"tools":[{"container":""},{"file_id":7,"file_ids":"x","container_id":["x"]}]}`:                                                                                                                                                             "",
	} {
		n := responseid.Objects(fields(t, body))
		var got []string
		for _, c := range n.Containers {
			got = append(got, map[bool]string{true: "past:"}[c.Past]+c.ID)
		}
		for _, f := range n.Files {
			got = append(got, "file:"+f)
		}
		slices.Sort(got)
		if s := strings.Join(got, " "); s != want {
			t.Errorf("%s names %q, want %q", body, s, want)
		}
	}
}

// besideOwnData are types and names a client can put beside an id, those that hide something somewhere among them.
func besideOwnData() []string {
	beside := []string{""}
	for _, kind := range []string{"tool_use", "server_tool_use", "mcp_tool_use", "code_execution_output", "bash_code_execution_output",
		"code_execution_tool_result", "bash_code_execution_tool_result", "code_interpreter_call", "input_file"} {
		beside = append(beside, `"type":"`+kind+`",`)
	}
	for _, name := range []string{"metadata", "litellm_metadata", "guardrails", "headers", "extra_headers", "extra_query", "parameters", "input_schema",
		"output_schema", "schema", "json_schema", "input_examples", "arguments", "annotations", "citations", "results", "outputs", "fallbacks",
		"context_window_fallbacks", "content_policy_fallbacks", "variables", "prompt", "input", "content",
		"response_schema", "client_metadata"} {
		beside = append(beside, `"`+name+`":{"x":"y"},`)
	}
	return beside
}

// What hides ids hides them where a provider has no use for them alone: beside it, below another name, or in an object
// of another place that says the type, they are seen.
func TestObjectsBesideOwnData(t *testing.T) {
	t.Parallel()
	const file, container = `"file_id":"f1"`, `"container":"c1"`
	// where a provider, or a translation of the proxy's, reads a file or a container without a look at the type
	places := []string{
		`{"messages":[{"role":"user","content":[{"type":"file","file":{%s}}]}]}`,
		`{"messages":[{"role":"user","content":[{"type":"document","source":{%s}}]}]}`,
		`{"messages":[{"role":"user","content":[{%s}]}]}`,
		`{"messages":[{"role":"user","content":[{"type":"tool_result","content":[{"type":"document","source":{%s}}]}]}]}`,
		`{"messages":[{"role":"user","content":[{"type":"tool_result","content":[{%s}]}]}]}`,
		`{"input":[{"role":"user","content":[{%s}]}]}`,
		`{"input":[{"type":"function_call_output","output":[{%s}]}]}`,
		`{"input":[{"type":"computer_call_output","output":{%s}}]}`,
		`{"input":[{"type":"additional_tools","tools":[{%s}]}]}`,
		`{"tools":[{%s}]}`,
		`{"tools":[{"type":"function","function":{%s}}]}`,
		`{"tools":[{"type":"image_generation","input_image_mask":{%s}}]}`,
		`{"prompt":{"id":"p","variables":{"doc":{%s}}}}`,
		`{"prompt":{"id":"p","variables":{"metadata":{%s}}}}`,
		`{"extra_body":{"tools":[{%s}]}}`,
		`{"extra_body":{"messages":[{"role":"user","content":[{"type":"file","file":{%s}}]}]}}`,
		`{"extra_body":{"fallbacks":[{%s}]}}`,
	}
	beside := besideOwnData()
	for _, place := range places {
		for _, b := range beside {
			body := fmt.Sprintf(place, b+file+","+container)
			n := responseid.Objects(fields(t, body))
			if len(n.Files) != 1 || len(n.Containers) != 1 || n.Containers[0].Past {
				t.Errorf("%s names %+v", body, n)
			}
		}
	}
	// what a call made is in the result of the call, at its place in the history alone
	const output = `{"type":"bash_code_execution_output","file_id":"f1"}`
	for body, seen := range map[string]bool{
		`{"messages":[{"role":"assistant","content":[{"type":"bash_code_execution_tool_result","content":{"content":[` + output + `]}}]}]}`:                          false,
		`{"messages":[{"role":"assistant","content":[{"type":"code_execution_tool_result","content":{"content":[` + output + `]}}]}]}`:                               false,
		`{"extra_body":{"messages":[{"role":"assistant","content":[{"type":"code_execution_tool_result","content":{"content":[` + output + `]}}]}]}}`:                false,
		`{"messages":[{"role":"assistant","content":[{"type":"x_code_execution_tool_result","content":{"content":[` + output + `]}}]}]}`:                             true,
		`{"messages":[{"role":"assistant","content":[{"type":"code_execution_tool_result","content":[` + output + `]}]}]}`:                                           true,
		`{"messages":[{"role":"assistant","content":[{"type":"code_execution_tool_result","content":{"content":[{"content":[` + output + `]}]}}]}]}`:                 true,
		`{"messages":[{"role":"assistant","content":[{"type":"code_execution_tool_result","content":{"content":[{"type":"file","file_id":"f1"}]}}]}]}`:               true,
		`{"messages":[{"role":"user","content":[{"type":"tool_result","content":[{"type":"code_execution_tool_result","content":{"content":[` + output + `]}}]}]}]}`: true,
		`{"input":[{"role":"assistant","content":[{"type":"code_execution_tool_result","content":{"content":[` + output + `]}}]}]}`:                                  true,
		`{"x":{"messages":[{"role":"assistant","content":[{"type":"code_execution_tool_result","content":{"content":[` + output + `]}}]}]}}`:                         true,
		`{"messages":[[{"role":"assistant","content":[{"type":"code_execution_tool_result","content":{"content":[` + output + `]}}]}]]}`:                             true,
	} {
		if n := responseid.Objects(fields(t, body)); len(n.Files) == 1 != seen {
			t.Errorf("%s names %+v", body, n)
		}
	}
	// an item of another's is refused, or goes without its id, whatever is beside it
	security := security(responseid.Settings{Items: &memItems{}})
	if err := security.RecordItems(t.Context(), []string{"msg_1"}, nil, alice); err != nil {
		t.Fatal(err)
	}
	for _, b := range append(beside, `"type":"compaction_trigger",`, `"type":"item_reference","content":"x",`, `"type":"reasoning","encrypted_content":"x",`) {
		body := `{"input":[{` + b + `"id":"msg_1"}]}`
		n := responseid.Named{Items: responseid.InputItems(fields(t, body)["input"])}
		if v, err := security.AuthorizeNamed(t.Context(), n, bob); err != nil || v.Items == nil && !v.Others["msg_1"] {
			t.Errorf("%s: %+v, %v", body, v, err)
		}
	}
}

const (
	noContainerRecord = "Forbidden. The request names a container this proxy has no record of"
	containerOfUser   = "Forbidden. A container the request names is not associated with the user"
	containerOfTeam   = "Forbidden. A container the request names is not associated with the team"
	containerOfNoOne  = "Forbidden. A container the request names has no associated owner"
	fileOfUser        = "Forbidden. A file the request names is not associated with the user"
)

func TestAuthorizeObjects(t *testing.T) {
	t.Parallel()
	store := &memItems{}
	s := security(responseid.Settings{Items: store})
	lenient := security(responseid.Settings{Items: store, AllowUnmanaged: true})
	for _, made := range []struct {
		id  string
		who hook.UserAPIKeyAuth
	}{{"c_alice", alice}, {"c_red", user("", "red")}, {"c_none", hook.UserAPIKeyAuth{}}} {
		if err := s.RecordItems(t.Context(), []string{made.id}, []string{"f" + made.id}, made.who); err != nil {
			t.Fatal(err)
		}
	}
	container := func(id string) responseid.Named {
		return responseid.Named{Containers: []responseid.Container{{ID: id}}}
	}
	file := func(id string) responseid.Named { return responseid.Named{Files: []string{id}} }
	for _, tt := range []struct {
		s        *responseid.Security
		n        responseid.Named
		who      hook.UserAPIKeyAuth
		want     string
		unproven bool
	}{
		{s, container("c_alice"), alice, "", false},
		{s, container("c_alice"), bob, containerOfUser, false},
		{s, container("c_alice"), admin, "", true},
		{s, container("c_red"), user("u2", "red"), "", false},
		{s, container("c_red"), user("u2", "blue"), containerOfTeam, false},
		{s, container("c_none"), alice, containerOfNoOne, false},
		{s, container("c_new"), alice, noContainerRecord, false},
		{lenient, container("c_new"), alice, "", true},
		{lenient, container("c_alice"), bob, containerOfUser, false},
		{s, file("fc_alice"), alice, "", false},
		{s, file("fc_alice"), bob, fileOfUser, false},
		{s, file("fc_alice"), admin, "", true},
		{s, file("f_new"), bob, "", true},
		// a file is no container, whatever its id
		{s, container("fc_alice"), alice, noContainerRecord, false},
		{s, file("c_alice"), bob, "", true},
		{security(responseid.Settings{}), container("c_alice"), alice, noContainerRecord, false},
		{security(responseid.Settings{AllowUnmanaged: true}), container("c_alice"), alice, "", true},
		{security(responseid.Settings{}), file("fc_alice"), bob, "", true},
		{security(responseid.Settings{Items: store, Disabled: true}), container("c_alice"), bob, "", false},
	} {
		v, err := tt.s.AuthorizeNamed(t.Context(), tt.n, tt.who)
		refused(t, cmp.Or(err, v.Items), tt.want)
		if (len(v.Unproven) == 1) != tt.unproven || v.Hidden != nil {
			t.Errorf("%+v for %+v: %+v", tt.n, tt.who, v)
		}
	}

	// the container of an earlier call is not refused: it goes out with an id nobody has
	past := func(id string) responseid.Named {
		return responseid.Named{Containers: []responseid.Container{{ID: id, Past: true}}}
	}
	for id, hidden := range map[string]bool{"c_alice": true, "c_new": true, "c_red": true} {
		if v, err := s.AuthorizeNamed(t.Context(), past(id), bob); err != nil || v.Hidden[id] != hidden {
			t.Errorf("%s: %v, %+v", id, err, v)
		}
	}
	if v, err := s.AuthorizeNamed(t.Context(), past("c_alice"), alice); err != nil || v.Hidden != nil {
		t.Errorf("%v, %+v", err, v)
	}
	if v, err := lenient.AuthorizeNamed(t.Context(), past("c_new"), bob); err != nil || v.Hidden != nil {
		t.Errorf("%v, %+v", err, v)
	}
}

// What cannot be the id of a file at a provider needs no grant.
func TestFilesByValue(t *testing.T) {
	t.Parallel()
	s := security(responseid.Settings{DenyFiles: true})
	key := hook.UserAPIKeyAuth{APIKeyHash: "k", VirtualKey: true}
	for id, passes := range map[string]bool{
		"http://example.com/a.pdf": true, "https://example.com/a.pdf": true, "HTTPS://example.com/a.pdf": true, "Http://example.com/a.pdf": true,
		"data:application/pdf;base64,JVBERi0=": true, "DATA:text/plain,a": true, "data:,": true,
		"file_1": false, "file-1": false, "https:file_1": false, "httpsfile_1": false, "data:file_1": false, "data": false, "data_file,1": false,
		" https://example.com/a.pdf": false, "s3://bucket/a.pdf": false, "file_1,data:": false, "x-https://file_1": false,
	} {
		if _, err := s.AuthorizeNamed(t.Context(), responseid.Named{Files: []string{id}}, key); (err == nil) != passes {
			t.Errorf("%q: %v", id, err)
		}
	}
}

// A file is there until it is deleted: its record says so, and does not expire.
func TestFileRecords(t *testing.T) {
	t.Parallel()
	store := &memItems{}
	if err := security(responseid.Settings{Items: store}).RecordItems(t.Context(), []string{"c_1"}, []string{"file_1"}, alice); err != nil {
		t.Fatal(err)
	}
	for i, r := range store.items {
		if len(r.Hash) != 64 || strings.HasPrefix(r.Hash, responseid.FilePrefix) != (i == 1) || time.Since(r.At) > time.Minute {
			t.Errorf("%+v", r)
		}
	}
}

func TestWithoutContainers(t *testing.T) {
	t.Parallel()
	s := security(responseid.Settings{})
	body := fields(t, `{"input":[{"type":"code_interpreter_call","id":"ci_1","container_id":"c1"},{"type":"code_interpreter_call","container_id":"c2"},`+
		`{"type":"shell_call","environment":{"type":"container_reference","container_id":"c1"}},{"role":"user","content":"c1"}]}`)
	before, _ := json.Marshal(body)
	hidden := map[string]bool{"c1": true}
	got, _ := json.Marshal(s.WithoutContainers(body["input"], hidden))
	if after, _ := json.Marshal(body); string(after) != string(before) {
		t.Errorf("the request became %s", after)
	}
	if text := string(got); strings.Count(text, `"c1"`) != 1 || strings.Count(text, `"cntr_`) != 2 || !strings.Contains(text, `"c2"`) || !strings.Contains(text, `"content":"c1"`) {
		t.Errorf("sent %s", got)
	}
	if again, _ := json.Marshal(s.WithoutContainers(body["input"], hidden)); string(again) != string(got) {
		t.Errorf("sent %s, then %s", got, again)
	}
	for _, v := range []any{nil, "hi", []any{}} {
		if got := s.WithoutContainers(v, hidden); got != nil && got != "hi" && len(got.([]any)) != 0 {
			t.Errorf("%v became %v", v, got)
		}
	}
}

func TestMade(t *testing.T) {
	t.Parallel()
	for part, want := range map[string][]string{
		`{"type":"code_interpreter_call","id":"ci_1","container_id":"c1","outputs":null}`:                                         {"c1"},
		`{"type":"shell_call","environment":{"type":"container_reference","container_id":"c1"}}`:                                  {"c1"},
		`{"type":"message","content":[{"annotations":[{"type":"container_file_citation","container_id":"c1","file_id":"x"}]}]}`:   {"c1"},
		`{"container":{"id":"c1","expires_at":"x"},"stop_reason":"end_turn"}`:                                                     {"c1"},
		`{"type":"bash_code_execution_tool_result","content":{"content":[{"type":"bash_code_execution_output","file_id":"f1"}]}}`: {"file:f1"},
		`{"type":"code_execution_tool_result","content":{"content":[{"file_id":"f1"},{"file_id":"f2"}]}}`:                         {"file:f1", "file:f2"},
		`{"type":"code_execution_tool_result","content":{"type":"code_execution_tool_result_error"}}`:                             nil,
		`{"type":"text","text":"a","citations":[{"file_id":"x"}],"container":null}`:                                               nil,
		`{"type":"web_search_tool_result","content":[{"file_id":"x"}]}`:                                                           nil,
	} {
		var m responseid.Made
		m.MadeBy(fields(t, part))
		got := m.Containers
		for _, f := range m.Files {
			got = append(got, "file:"+f)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s made %q, want %q", part, got, want)
		}
	}
	o := &responseid.Output{}
	o.Add(map[string]any{"type": "code_interpreter_call", "id": "ci_1", "container_id": "c1"})
	o.Add(map[string]any{"type": "code_interpreter_call", "id": "ci_2", "container_id": "c2"})
	o.AddMade(responseid.Made{Containers: []string{"c1", "c2"}}, nil)
	o.Without(func(id string) bool { return id == "c1" })
	if ids, containers, _ := o.Take(); !slices.Equal(ids, []string{"ci_2"}) || !slices.Equal(containers, []string{"c2"}) {
		t.Errorf("without c1: %q, %q", ids, containers)
	}
	o = &responseid.Output{Unstored: true}
	o.AddMade(responseid.Made{Containers: []string{"c1", "c2"}, Files: []string{"f1", "f2"}}, map[string]bool{"c2": true, "f1": true})
	if ids, containers, files := o.Take(); ids != nil || !slices.Equal(containers, []string{"c1"}) || !slices.Equal(files, []string{"f2"}) {
		t.Errorf("took %q, %q, %q", ids, containers, files)
	}
}

func TestMadeByRead(t *testing.T) {
	t.Parallel()
	for response, want := range map[string]string{
		`{"tools":[{"type":"code_interpreter","container":{"type":"auto"}}]}`:                                                                                   "c1 c2",
		`{"tools":[{"type":"shell","environment":{"type":"container_auto"}}]}`:                                                                                  "c1 c2",
		`{"tools":[{"type":"code_interpreter","container":{"type":"auto"}},{"type":"shell","environment":{"type":"container_reference","container_id":"c2"}}]}`: "c1",
		`{"background":true,"tools":[{"type":"code_interpreter","container":"c1"}]}`:                                                                            "c2",
		`{"background":true}`: "c1 c2",
		`{"tools":[{"type":"code_interpreter","container":"c1"}]}`:                                      "",
		`{"tools":[{"type":"function","parameters":{"container":{"type":"auto"}}}],"background":false}`: "",
	} {
		made := responseid.Made{Containers: []string{"c1", "c2"}, Files: []string{"f1"}}
		got := made.MadeByRead(fields(t, response))
		if s := strings.Join(got.Containers, " "); s != want || !slices.Equal(got.Files, []string{"f1"}) || len(made.Containers) != 2 || made.Containers[1] != "c2" {
			t.Errorf("%s made %q and %q, want %q", response, s, got.Files, want)
		}
	}
}

func TestUnrecorded(t *testing.T) {
	t.Parallel()
	store := &memItems{}
	s := security(responseid.Settings{Items: store, SigningKeys: []string{"old"}})
	if err := s.RecordItems(t.Context(), []string{"c1"}, nil, alice); err != nil {
		t.Fatal(err)
	}
	rotated := security(responseid.Settings{Items: store, SigningKeys: []string{"new", "old"}})
	for who, want := range map[*hook.UserAPIKeyAuth]string{&alice: "c2", &bob: "c1 c2", &admin: "c1 c2"} {
		for _, s := range []*responseid.Security{s, rotated} {
			if got, err := s.Unrecorded(t.Context(), []string{"c1", "c2"}, *who); strings.Join(got, " ") != want || err != nil {
				t.Errorf("%s: %q, %v, want %q", who.APIKeyHash, got, err, want)
			}
		}
	}
	store.err = errors.New("down")
	if _, err := s.Unrecorded(t.Context(), []string{"c3"}, alice); err == nil {
		t.Error("no error of a store that is down")
	}
}

package apiformat_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// Every string of a request's content that reaches the model is checked, in whatever block it is, and masked
// where it is. Each case has one in every place Zoe is.
func TestContentIsRead(t *testing.T) {
	t.Parallel()
	const (
		messages = hook.CallTypeAnthropicMessages
		chat     = hook.CallTypeCompletion
		resp     = hook.CallTypeResponses
	)
	user := func(content string) string { return `{"messages":[{"role":"user","content":` + content + `}]}` }
	result := func(content string) string {
		return user(`[{"type":"tool_result","tool_use_id":"toolu_1","content":` + content + `}]`)
	}
	tool := func(content string) string {
		return `{"messages":[{"role":"tool","tool_call_id":"c1","content":` + content + `}]}`
	}
	input := func(item string) string { return `{"input":[` + item + `]}` }
	const found = `{"type":"search_result","source":"s Zoe","title":"t Zoe","content":[{"type":"text","text":"c Zoe"}]}`
	for name, tc := range map[string]struct {
		api  hook.CallType
		body string
	}{
		"messages/search-result":           {messages, user(`[` + found + `]`)},
		"messages/search-result-in-a-tool": {messages, result(`[` + found + `]`)},
		"messages/strings":                 {messages, user(`["a Zoe",{"type":"text","text":"b Zoe"}]`)},
		"messages/object":                  {messages, user(`{"type":"text","text":"a Zoe"}`)},
		"messages/result-object":           {messages, result(`{"found":"a Zoe"}`)},
		"messages/result-strings":          {messages, result(`["a Zoe"]`)},
		"messages/system-strings":          {messages, `{"system":["a Zoe"]}`},
		"messages/web-search":              {messages, user(`[{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[{"type":"web_search_result","title":"a Zoe","url":"https://e.x/Zoe"}]}]`)},
		"messages/web-fetch":               {messages, user(`[{"type":"web_fetch_tool_result","content":{"type":"web_fetch_result","url":"https://e.x/Zoe","content":{"type":"document","title":"d"}}}]`)},
		"messages/code-execution":          {messages, user(`[{"type":"code_execution_tool_result","content":{"type":"code_execution_result","stdout":"a Zoe","stderr":"b Zoe","return_code":0,"content":[]}}]`)},
		"messages/bash":                    {messages, user(`[{"type":"bash_code_execution_tool_result","content":{"type":"bash_code_execution_result","stdout":"a Zoe"}}]`)},
		"messages/text-editor":             {messages, user(`[{"type":"text_editor_code_execution_tool_result","content":{"type":"text_editor_code_execution_view_result","file_type":"text","content":"a Zoe","lines":["b Zoe"]}}]`)},
		"messages/compaction":              {messages, user(`[{"type":"compaction","content":"a Zoe"}]`)},
		"messages/unknown":                 {messages, user(`[{"type":"new","content":[{"type":"newer","content":"a Zoe"}]}]`)},
		"chat/strings":                     {chat, user(`["a Zoe"]`)},
		"chat/object":                      {chat, tool(`{"found":"a Zoe"}`)},
		"chat/text-object":                 {chat, tool(`{"type":"text","text":"a Zoe"}`)},
		"chat/search-result":               {chat, user(`[` + found + `]`)},
		"chat/tool-reference":              {chat, tool(`[{"type":"tool_reference","tool_name":"a Zoe"}]`)},
		"chat/refusal":                     {chat, `{"messages":[{"role":"assistant","content":null,"refusal":"a Zoe"}]}`},
		"chat/search-results":              {chat, `{"messages":[{"role":"tool","tool_call_id":"c1","search_results":[{"title":"a Zoe","source":"b Zoe","content":[{"text":"c Zoe"}]}]}]}`},
		"chat/prediction":                  {chat, `{"messages":[],"prediction":{"type":"content","content":"a Zoe"}}`},
		"chat/prediction-parts":            {chat, `{"messages":[],"prediction":{"type":"content","content":[{"type":"text","text":"a Zoe"}]}}`},
		"responses/computer-output":        {resp, input(`{"type":"computer_call_output","call_id":"c1","output":{"type":"new","text":"a Zoe"}}`)},
		"responses/computer-output-text":   {resp, input(`{"type":"computer_call_output","call_id":"c1","output":"a Zoe"}`)},
		"responses/computer-output-image":  {resp, input(`{"type":"computer_call_output","call_id":"c1","output":{"type":"computer_screenshot","image_url":"data:image/png;base64,eA==","text":"a Zoe"}}`)},
		"responses/output-strings":         {resp, input(`{"type":"function_call_output","call_id":"c1","output":[{"type":"input_text","text":"a Zoe"},"b Zoe",{"type":"new","text":"c Zoe"}]}`)},
		"responses/shell-output":           {resp, input(`{"type":"shell_call_output","call_id":"c1","output":[{"stdout":"a Zoe","stderr":"b Zoe","outcome":{"type":"exit","exit_code":0}}]}`)},
		"responses/patch-output":           {resp, input(`{"type":"apply_patch_call_output","call_id":"c1","status":"completed","output":"a Zoe"}`)},
		"responses/mcp-call":               {resp, input(`{"type":"mcp_call","id":"m1","name":"f","arguments":"{}","output":"a Zoe","error":"b Zoe"}`)},
		"responses/file-search":            {resp, input(`{"type":"file_search_call","id":"f1","queries":[],"results":[{"file_id":"f","filename":"Zoe","text":"a Zoe"}]}`)},
		"responses/code-interpreter":       {resp, input(`{"type":"code_interpreter_call","id":"c1","code":"1","outputs":[{"type":"logs","logs":"a Zoe"}]}`)},
		"responses/web-search":             {resp, input(`{"type":"web_search_call","id":"w1","action":{"type":"search","query":"a Zoe","queries":["b Zoe"]}}`)},
		"responses/approval":               {resp, input(`{"type":"mcp_approval_response","approval_request_id":"a","approve":false,"reason":"a Zoe"}`)},
		"responses/strings":                {resp, input(`"a Zoe",{"role":"user","content":["b Zoe"]}`)},
		"responses/object":                 {resp, input(`{"role":"user","content":{"type":"input_text","text":"a Zoe"}}`)},
		"responses/instructions-parts":     {resp, `{"instructions":[{"role":"user","content":"a Zoe"}],"input":"hi"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var body map[string]any
			if err := json.Unmarshal([]byte(tc.body), &body); err != nil {
				t.Fatal(err)
			}
			slots, _ := apiformat.RequestSlots(tc.api, body)
			for _, s := range slots {
				s.Set(strings.ReplaceAll(s.Text, "Zoe", "{NAME}"))
			}
			left, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(apiformat.Texts(slots), "\n"); strings.Count(got, "Zoe") != strings.Count(tc.body, "Zoe") {
				t.Errorf("read %q of %s", got, tc.body)
			}
			if strings.Contains(string(left), "Zoe") || !strings.Contains(string(left), "{NAME}") {
				t.Errorf("left %s", left)
			}
		})
	}
}

// The content of a reasoning item is read, as LiteLLM reads it, and its summary is not.
func TestReasoningItemInARequest(t *testing.T) {
	t.Parallel()
	var body map[string]any
	if err := json.Unmarshal([]byte(`{"input":[{"type":"reasoning","summary":[{"type":"summary_text","text":"no"}],
		"content":[{"type":"reasoning_text","text":"yes"}]}]}`), &body); err != nil {
		t.Fatal(err)
	}
	if slots, _ := apiformat.RequestSlots(hook.CallTypeResponses, body); !slices.Equal(apiformat.Texts(slots), []string{"yes"}) {
		t.Errorf("read %q", apiformat.Texts(slots))
	}
}

// The summary of what a model thought, the calls of tools and what is no text are not read as content.
func TestContentThatIsNotRead(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		api  hook.CallType
		body string
	}{
		"messages": {hook.CallTypeAnthropicMessages, `{"messages":[{"role":"assistant","content":[
			{"type":"thinking","thinking":"no","signature":"no"},{"type":"tool_use","id":"no","name":"no","input":{"q":"no"}},
			{"type":"web_search_tool_result","tool_use_id":"no","content":[{"type":"web_search_result","encrypted_content":"no"}]}]}]}`},
		"chat": {hook.CallTypeCompletion, `{"messages":[{"role":"assistant","content":null,"reasoning_content":"no",
			"tool_calls":[{"id":"no","type":"function","function":{"name":"no","arguments":"no"}}]}]}`},
		"responses": {hook.CallTypeResponses, `{"input":[{"type":"reasoning","summary":[{"type":"summary_text","text":"no"}],"encrypted_content":"no"},
			{"type":"function_call","call_id":"no","name":"no","arguments":"no"}]}`},
	} {
		var body map[string]any
		if err := json.Unmarshal([]byte(tc.body), &body); err != nil {
			t.Fatal(err)
		}
		if slots, _ := apiformat.RequestSlots(tc.api, body); len(slots) != 0 {
			t.Errorf("%s: read %q", name, apiformat.Texts(slots))
		}
	}
}

// The attachments of content that is one block, and those in what a tool found, are found.
func TestAttachmentsInContent(t *testing.T) {
	t.Parallel()
	const image = `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"eA=="}}`
	for name, tc := range map[string]struct {
		api  hook.CallType
		body string
		want string
	}{
		"messages/one-block": {hook.CallTypeAnthropicMessages, `{"messages":[{"role":"user","content":` + image + `}]}`, "image"},
		"messages/one-block-in-a-tool": {hook.CallTypeAnthropicMessages,
			`{"messages":[{"role":"user","content":[{"type":"tool_result","content":` + image + `}]}]}`, "image"},
		"messages/web-fetch": {hook.CallTypeAnthropicMessages, `{"messages":[{"role":"assistant","content":[{"type":"web_fetch_tool_result","content":
			{"type":"web_fetch_result","content":{"type":"document","title":"A","source":{"type":"base64","media_type":"application/pdf","data":"eA=="}}}}]}]}`,
			"document in web_fetch_tool_result (messages[0].content[0]): A"},
		"messages/web-fetch-text": {hook.CallTypeAnthropicMessages, `{"messages":[{"role":"assistant","content":[{"type":"web_fetch_tool_result","content":
			{"type":"web_fetch_result","content":{"type":"document","source":{"type":"text","media_type":"text/plain","data":"a page"}}}}]}]}`, "document: a page"},
		"chat/one-part":      {hook.CallTypeCompletion, `{"messages":[{"role":"user","content":{"type":"file","file":{"file_id":"f"}}}]}`, "file"},
		"responses/one-part": {hook.CallTypeResponses, `{"input":[{"role":"user","content":{"type":"input_file","file_id":"f"}}]}`, "input_file"},
	} {
		var body map[string]any
		if err := json.Unmarshal([]byte(tc.body), &body); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, a := range apiformat.RequestAttachments(tc.api, body) {
			got = append(got, strings.TrimSuffix(a.Label+": "+a.Text, ": "))
		}
		if !slices.Equal(got, []string{tc.want}) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

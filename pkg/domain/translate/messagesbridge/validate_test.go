package messagesbridge_test

import (
	"strings"
	"testing"
)

// toolResultTurnWith is LiteLLM's _tool_result_turn_with: a tool result whose second text block is textBlock.
func toolResultTurnWith(textBlock string) string {
	return `[{"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_log",
	  "content": [{"type": "text", "text": "build ok"}, ` + textBlock + `, {"type": "text", "text": "done"}]}]}]`
}

// Ported from test_malformed_tool_result_text_answers_400_naming_the_block and
// test_non_string_user_text_answers_400_naming_its_field (drop_params off).
func TestMessagesBridgeMalformedTextAnswers400(t *testing.T) {
	t.Parallel()
	for name, block := range map[string]string{"null": `{"type": "text", "text": null}`, "number": `{"type": "text", "text": 7}`} {
		t.Run("tool_result/"+name, func(t *testing.T) {
			msg := rejected(t, request(t, `{"messages": `+toolResultTurnWith(block)+`}`))
			if want := "tool_result toolu_log: content[1].text must be a string, got " + name; msg != want {
				t.Errorf("got %q, want %q", msg, want)
			}
		})
		t.Run("user_text/"+name, func(t *testing.T) {
			msg := rejected(t, request(t, `{"messages": [{"role": "user", "content": "run the build"}, {"role": "assistant", "content": "on it"},
			  {"role": "user", "content": [{"type": "text", "text": "and test"}, `+block+`]}]}`))
			if want := "messages[2].content[1].text must be a string, got " + name; msg != want {
				t.Errorf("got %q, want %q", msg, want)
			}
		})
	}
	t.Run("tool_result_without_id", func(t *testing.T) {
		msg := rejected(t, request(t, `{"messages": [{"role": "user", "content": [{"type": "tool_result", "content": [{"type": "text", "text": 1}]}]}]}`))
		contains(t, msg, "tool_result: content[0].text must be a string, got number")
	})
	t.Run("assistant_text_is_not_checked", func(t *testing.T) {
		mustTranslate(t, request(t, `{"messages": [{"role": "user", "content": "q"}, {"role": "assistant", "content": [{"type": "text", "text": "a"}]}]}`))
	})
}

// Ported from test_many_malformed_tool_result_texts_answer_one_bounded_error.
func TestMessagesBridgeManyMalformedTextsAnswerOneBoundedError(t *testing.T) {
	t.Parallel()
	toolUseID := "toolu_" + strings.Repeat("x", 4096)
	blocks := strings.Repeat(`{"type": "text", "text": null}, `, 2047) + `{"type": "text", "text": null}`
	msg := rejected(t, request(t, `{"messages": [{"role": "user", "content": [{"type": "tool_result", "tool_use_id": "`+toolUseID+`",
	  "content": [`+blocks+`]}]}]}`))
	contains(t, msg, "tool_result "+toolUseID+": content[0].text must be a string, got null")
	if n := strings.Count(msg, toolUseID); n != 1 {
		t.Errorf("the id appears %d times", n)
	}
}

// Ported from test_tool_result_text_block_without_text_still_reaches_the_model_as_empty_text.
func TestMessagesBridgeToolResultTextWithoutTextIsEmpty(t *testing.T) {
	t.Parallel()
	sameJSON(t, input(t, toolResultTurnWith(`{"type": "text"}`)),
		`[{"type": "function_call_output", "call_id": "toolu_log", "output": "build ok\n\ndone"}]`)
}

// Ported from LiteLLM's messages_with_valid_roles (drop_params off): a malformed role answers 400.
func TestMessagesBridgeRoleValidation(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, messages, want string }{
		{"unexpected_role", `[{"role": "tool", "content": "x"}]`, `messages[0].role "tool" is none of user, assistant and system`},
		// worded so that the logs report a missing parameter, as LiteLLM's "Field required" does
		{"missing_role", `[{"role": "user", "content": "x"}, {"content": "y"}]`, `missing required parameter: messages[1].role`},
		{"empty_role", `[{"role": "", "content": "x"}]`, `messages[0].role "" is none of user, assistant and system`},
		{"non_string_role", `[{"role": 1, "content": "x"}]`, `messages[0].role 1 is none of user, assistant and system`},
		{"non_object_message", `["hello"]`, `messages[0] must be an object, got string`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if msg := rejected(t, request(t, `{"messages": `+tc.messages+`}`)); msg != tc.want {
				t.Errorf("got  %q\nwant %q", msg, tc.want)
			}
		})
	}
}

// Values LiteLLM would crash on answer 400 here instead.
func TestMessagesBridgeMalformedRequestAnswers400(t *testing.T) {
	t.Parallel()
	for name, fields := range map[string]string{
		"tools_not_a_list":       `{"tools": {"name": "x"}}`,
		"tool_not_an_object":     `{"tools": ["x"]}`,
		"tool_choice_not_object": `{"tool_choice": "auto"}`,
	} {
		t.Run(name, func(t *testing.T) {
			rejected(t, request(t, fields))
		})
	}
	t.Run("nil_body", func(t *testing.T) {
		rejected(t, nil)
	})
}

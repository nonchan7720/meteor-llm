package apiformat_test

import (
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// The variables of a stored prompt are the client's as its input is, whichever API it calls.
func TestPromptVariables(t *testing.T) {
	t.Parallel()
	const prompt = `"prompt": {"id": "pmpt_1", "version": "2", "variables": {
	  "b": {"type": "input_text", "text": "part"}, "a": "text", "none": "", "n": 3,
	  "c": {"type": "input_image", "image_url": "data:image/png;base64,CCC"}, "d": {"type": "input_image", "image_url": "https://x/i.png"},
	  "e": {"type": "input_file", "file_id": "f"}, "f": [{"type": "input_text", "text": "listed"}]}}`
	for ct, input := range map[hook.CallType]string{
		hook.CallTypeResponses: `"input": "in"`, hook.CallTypeCompletion: `"messages": [{"role": "user", "content": "in"}]`,
		hook.CallTypeAnthropicMessages: `"messages": [{"role": "user", "content": "in"}]`,
	} {
		body := decode(t, "{"+input+","+prompt+"}")
		slots, images := apiformat.RequestSlots(ct, body)
		if got := strings.Join(texts(slots), "|"); got != "in|text|part|listed" {
			t.Errorf("%s: texts %s", ct, got)
		}
		if got := strings.Join(images, "|"); got != "data:image/png;base64,CCC|https://x/i.png" {
			t.Errorf("%s: images %s", ct, got)
		}
		upper(slots)
		slots, _ = apiformat.RequestSlots(ct, body)
		if got := strings.Join(texts(slots), "|"); got != "IN|TEXT|PART|LISTED" {
			t.Errorf("%s: written back %s", ct, got)
		}
		if got := attached(apiformat.RequestAttachments(ct, body)); got != "input_image=data:image/png;base64,CCC|input_image (remote URL or file id)|input_file" {
			t.Errorf("%s: attachments %s", ct, got)
		}
	}
	// without an input, and as a text
	for body, want := range map[string]string{"{" + prompt + "}": "text|part|listed", `{"prompt": "said"}`: "said", `{"prompt": {"id": "p", "variables": null}}`: ""} {
		slots, _ := apiformat.RequestSlots(hook.CallTypeResponses, decode(t, body))
		if got := strings.Join(texts(slots), "|"); got != want {
			t.Errorf("%s: texts %s", body, got)
		}
	}
}

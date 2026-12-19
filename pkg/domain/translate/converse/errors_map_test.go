package converse_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/converse"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/translatetest"
)

// TestMapError replays testdata/golden/errors.json (testdata/gen/errors.py): the status and class
// are LiteLLM's, the message is meteor-llm's own but keeps Bedrock's, and the logs group the failure
// as LiteLLM's, even where only the status and message reach them (a stream's failure event).
func TestMapError(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/golden/errors.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Status  int    `json:"status"`
		Message string `json:"message"`
		Want    struct {
			Class   string `json:"class"`
			Status  int    `json:"status"`
			Message string `json:"message"`
		} `json:"want"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		status, class, message := converse.MapError(c.Status, c.Message)
		if status != c.Want.Status || class != c.Want.Class {
			t.Errorf("MapError(%d, %q) = %d %s, want %d %s", c.Status, c.Message, status, class, c.Want.Status, c.Want.Class)
		}
		if !strings.HasPrefix(message, "Bedrock: ") || !strings.HasSuffix(message, c.Message) {
			t.Errorf("MapError(%d, %q): message %q does not end with Bedrock's", c.Status, c.Message, message)
		}
		if p := translatetest.Pythonisms(strings.TrimSuffix(message, c.Message)); len(p) > 0 {
			t.Errorf("MapError(%d, %q): message %q says %q", c.Status, c.Message, message, p)
		}
		for _, cl := range []string{class, ""} {
			want := c.Want.Class
			if cl == "" {
				want = ""
			}
			if g, w := callback.NormalizedError(status, cl, message), callback.NormalizedError(c.Want.Status, want, c.Want.Message); g != w {
				t.Errorf("MapError(%d, %q) is logged as %s (class %q), LiteLLM's as %s", c.Status, c.Message, g, cl, w)
			}
		}
	}
}

// TestMapErrorMessages: what each kind of Bedrock error says.
func TestMapErrorMessages(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		status  int
		message string
		want    string
	}{
		{400, "Input is too long for requested model.", "Bedrock: the request exceeds the model's context window: Input is too long for requested model."},
		{400, "ThrottlingException: slow down", "Bedrock: rate limited: ThrottlingException: slow down"},
		{403, "AccessDeniedException: no", "Bedrock: access denied: AccessDeniedException: no"},
		{403, "The security token included in the request is invalid.", "Bedrock: authentication failed: The security token included in the request is invalid."},
		{400, "Read timed out.", "Bedrock: timed out: Read timed out."},
		{400, "A conversation must start with a user message.", "Bedrock: A conversation must start with a user message."},
		{500, "boom", "Bedrock: boom"},
	} {
		if _, _, got := converse.MapError(tt.status, tt.message); got != tt.want {
			t.Errorf("MapError(%d, %q) = %q, want %q", tt.status, tt.message, got, tt.want)
		}
	}
}

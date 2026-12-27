package hook_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

func TestEndUser(t *testing.T) {
	t.Parallel()
	const all = `{"user":"u","litellm_metadata":{"user":"l"},"metadata":{"user_id":"m"},"safety_identifier":"s"}`
	for _, tt := range []struct {
		name, body, want string
		header           http.Header
	}{
		{name: "none", body: `{}`},
		{name: "customer header", body: all, header: http.Header{"X-Litellm-Customer-Id": {" c "}, "X-Litellm-End-User-Id": {"e"}}, want: "c"},
		{name: "end user header", body: all, header: http.Header{"X-Litellm-Customer-Id": {" "}, "X-Litellm-End-User-Id": {"e"}}, want: "e"},
		{name: "user", body: all, want: "u"},
		{name: "a user that is none", body: `{"user":{"id":1},"litellm_metadata":{"user":"l"}}`, want: "l"},
		{name: "a flag", body: `{"user":true,"metadata":{"user_id":"m"},"safety_identifier":"s"}`, want: "m"},
		{name: "a number", body: `{"user":42}`, want: "42"},
		{name: "metadata as text", body: `{"metadata":"{\"user_id\":\"m\"}"}`, want: "m"},
		{name: "metadata that is no object", body: `{"metadata":"x","safety_identifier":" s "}`, want: "s"},
	} {
		dec := json.NewDecoder(strings.NewReader(tt.body))
		dec.UseNumber()
		var body map[string]any
		if err := dec.Decode(&body); err != nil {
			t.Fatal(err)
		}
		if got := hook.EndUser(tt.header, body); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

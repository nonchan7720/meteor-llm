package spend_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
)

func TestSessionOf(t *testing.T) {
	const id = "e96634a3-fa28-4083-b354-55542e2dca01"
	for _, tc := range []struct {
		name   string
		header http.Header
		want   string
	}{
		{"none", http.Header{}, ""},
		{"claude code", http.Header{"X-Claude-Code-Session-Id": {id}}, id},
		{"litellm trace id first", http.Header{"X-Litellm-Trace-Id": {"trace-1"}, "X-Litellm-Session-Id": {"sess-1"}, "X-Claude-Code-Session-Id": {id}}, "trace-1"},
		{"litellm session id", http.Header{"X-Litellm-Session-Id": {"s"}, "X-Claude-Code-Session-Id": {id}}, "s"},
		{"vendor id too short", http.Header{"X-Claude-Code-Session-Id": {"short"}}, ""},
		{"vendor id not an id", http.Header{"X-Foo-Session-Id": {"a b c d e f g h"}}, ""},
		{"first vendor by name", http.Header{"X-Zed-Session-Id": {"zzzzzzzz"}, "X-Aider-Session-Id": {"aaaaaaaa"}}, "aaaaaaaa"},
		{"codex", http.Header{"User-Agent": {"codex_cli_rs/0.1"}, "Session_id": {id}}, id},
		{"codex thread", http.Header{"User-Agent": {"codex_cli_rs/0.1"}, "Thread-Id": {id}}, id},
		{"session-id from another client", http.Header{"User-Agent": {"curl/8"}, "Session-Id": {id}}, ""},
		{"opencode", http.Header{"X-Session-Id": {id}}, id},
		{"vendor before opencode", http.Header{"X-Session-Id": {"opencode-1"}, "X-Parent-Session-Id": {"parent-01"}}, "parent-01"},
		{"too long for a group", http.Header{"X-Litellm-Session-Id": {strings.Repeat("a", 129)}}, ""},
		{"a credential", http.Header{"X-Litellm-Session-Id": {"sk-proj-0123456789abcdef"}}, ""},
		{"not printable", http.Header{"X-Litellm-Session-Id": {"a b"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := spend.SessionOf(tc.header); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

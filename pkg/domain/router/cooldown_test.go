package router_test

import (
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
)

// A cooldown is written as LiteLLM's async path writes it (json.dumps of its dict, in its order, a
// whole cooldown time as an int), and read back from that or from the sync path's repr.
func TestCooldownEncoding(t *testing.T) {
	t.Parallel()
	c := router.Cooldown{
		ExceptionReceived: "litellm.RateLimitError: RateLimitError: Opeé\"x**********",
		StatusCode:        "429", Timestamp: 1765976820.4021437, CooldownTime: 5,
	}
	half := c
	half.Timestamp, half.CooldownTime = 1765976820, 0.5
	for _, tc := range []struct {
		c    router.Cooldown
		want string
	}{
		{c, "{\"exception_received\": \"litellm.RateLimitError: RateLimitError: Ope\\u00e9\\\"x**********\", \"status_code\": \"429\", \"timestamp\": 1765976820.4021437, \"cooldown_time\": 5}"},
		{half, "{\"exception_received\": \"litellm.RateLimitError: RateLimitError: Ope\\u00e9\\\"x**********\", \"status_code\": \"429\", \"timestamp\": 1765976820.0, \"cooldown_time\": 0.5}"},
	} {
		if got := tc.c.Encode(); got != tc.want {
			t.Errorf("Encode() = %s\nwant      %s", got, tc.want)
		}
		if got, err := router.DecodeCooldown(tc.want); err != nil || got != tc.c {
			t.Errorf("DecodeCooldown(%s) = %#v, %v", tc.want, got, err)
		}
	}
	repr := "{'exception_received': 'litellm.RateLimitError: RateLimitError: Opeé\"x**********', 'status_code': '429', 'timestamp': 1765976820.4021437, 'cooldown_time': 5}"
	if got, err := router.DecodeCooldown(repr); err != nil || got != c {
		t.Errorf("DecodeCooldown(repr) = %#v, %v", got, err)
	}
	for _, bad := range []string{"", "nope", `{"status_code": "429"}`, `{"timestamp": "x", "cooldown_time": 5}`, `[1]`} {
		if got, err := router.DecodeCooldown(bad); err == nil {
			t.Errorf("DecodeCooldown(%s) = %#v, want an error", bad, got)
		}
	}
}

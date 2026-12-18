package responsesbridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/translatetest"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// testDecode decodes a JSON object the way the proxy does (json.Number for numbers).
func testDecode(t *testing.T, s string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("decode %q: %v", s, err)
	}
	return m
}

// testCanonical renders a value as JSON with sorted keys, so that json.Number, int64 and float64
// holding the same number compare equal.
func testCanonical(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %#v: %v", v, err)
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var normalized any
	if err := dec.Decode(&normalized); err != nil {
		t.Fatalf("re-decode: %v", err)
	}
	out, err := json.Marshal(normalized)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(out)
}

// testEqualJSON fails unless got equals the JSON document want.
func testEqualJSON(t *testing.T, got any, want string) {
	t.Helper()
	var w any
	dec := json.NewDecoder(strings.NewReader(want))
	dec.UseNumber()
	if err := dec.Decode(&w); err != nil {
		t.Fatalf("decode want %q: %v", want, err)
	}
	if g, e := testCanonical(t, got), testCanonical(t, w); g != e {
		t.Errorf("got  %s\nwant %s", g, e)
	}
}

// testFixIDs makes ids and created_at deterministic: uuids are "uuid-1", "uuid-2", ...
func testFixIDs(t *testing.T) {
	t.Helper()
	oldUUID, oldNow := newUUID, now
	n := 0
	newUUID = func() string {
		n++
		return fmt.Sprintf("uuid-%d", n)
	}
	now = func() time.Time { return time.Unix(1700000000, 0) }
	t.Cleanup(func() { newUUID, now = oldUUID, oldNow })
}

// testBadRequest fails unless err is a 400 *hook.HTTPError whose body mentions every fragment.
func testBadRequest(t *testing.T, err error, fragments ...string) {
	t.Helper()
	httpErr, ok := errors.AsType[*hook.HTTPError](err)
	if !ok {
		t.Fatalf("want *hook.HTTPError, got %v", err)
	}
	if httpErr.StatusCode != 400 {
		t.Fatalf("status = %d, want 400", httpErr.StatusCode)
	}
	body := fmt.Sprint(httpErr.Detail)
	if raw, err := json.Marshal(httpErr.Detail); err == nil {
		body = string(raw)
	}
	for _, f := range fragments {
		if !strings.Contains(body, f) && !strings.Contains(httpErr.Error(), f) {
			t.Errorf("error %s does not mention %q", body, f)
		}
	}
	if p := translatetest.Pythonisms(body); len(p) > 0 {
		t.Errorf("error %s says %q", body, p)
	}
}

// testRequest translates a Responses request given as JSON.
func testRequest(t *testing.T, body, model string) map[string]any {
	t.Helper()
	out, err := ToAnthropicRequest(testDecode(t, body), model, translate.RequestOptions{})
	if err != nil {
		t.Fatalf("ToAnthropicRequest: %v", err)
	}
	return out
}

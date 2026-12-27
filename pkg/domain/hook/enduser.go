package hook

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// endUserHeaders name the end user of any call (LiteLLM's STANDARD_CUSTOMER_ID_HEADERS).
var endUserHeaders = []string{"X-Litellm-Customer-Id", "X-Litellm-End-User-Id"}

// EndUser is the end user a request names, "" for none, as LiteLLM finds it when it authenticates the
// request (get_end_user_id_from_request_body): in its headers, then its user, litellm_metadata.user,
// metadata.user_id and safety_identifier.
func EndUser(header http.Header, body map[string]any) string {
	for _, h := range endUserHeaders {
		if id := endUserID(header.Get(h)); id != "" {
			return id
		}
	}
	for _, v := range []any{
		body["user"], jsonObject(body["litellm_metadata"])["user"],
		jsonObject(body["metadata"])["user_id"], body["safety_identifier"],
	} {
		if id := endUserID(v); id != "" {
			return id
		}
	}
	return ""
}

// endUserID is v as an end user's id: a string or a number, "" for anything else.
func endUserID(v any) string {
	switch v := v.(type) {
	case string:
		return strings.TrimSpace(v)
	case json.Number:
		return pytext.Str(v)
	}
	return ""
}

// jsonObject is v as a JSON object, or the one its text holds.
func jsonObject(v any) map[string]any {
	if s, ok := v.(string); ok {
		var out map[string]any
		dec := json.NewDecoder(strings.NewReader(s))
		dec.UseNumber()
		_ = dec.Decode(&out)
		return out
	}
	m, _ := v.(map[string]any)
	return m
}

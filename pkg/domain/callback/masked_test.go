package callback_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

func TestMask(t *testing.T) {
	t.Parallel()
	m := callback.NewMask([]string{"42", " ", "Zoe", "Zoe Doe", "山田", "a+b@x.io"})
	for text, want := range map[string]string{
		"Zoe Doe is 42":         "[REDACTED] is [REDACTED]",
		"id 1429, Zoey":         "id 1429, Zoey",
		"私は山田です":                "私は[REDACTED]です",
		"to a+b@x.io, aab@xaio": "to [REDACTED], aab@xaio",
	} {
		if got := m.Text(text); got != want {
			t.Errorf("Text(%q) = %q, want %q", text, got, want)
		}
	}
	for data, want := range map[string]string{
		`{"id":"Zoe","n":12345678901234567890,"input":"\u0022Zoe\u0022"}`: `{"id":"Zoe","input":"\"[REDACTED]\"","n":12345678901234567890}`,
		`{ "text": "fine" }`: `{ "text": "fine" }`,
		"no JSON of Zoe":     "no JSON of [REDACTED]",
	} {
		if got := string(m.JSON([]byte(data))); got != want {
			t.Errorf("JSON(%s) = %s, want %s", data, got, want)
		}
	}
	if none := callback.NewMask([]string{""}); none.Text("Zoe") != "Zoe" || string(none.JSON([]byte("Zoe"))) != "Zoe" {
		t.Error("a mask of nothing changed a text")
	}
}

func TestMaskErr(t *testing.T) {
	t.Parallel()
	m := callback.NewMask([]string{"Zoe"})
	fine := errors.New("fine")
	if m.Err(fine) != fine || m.Err(nil) != nil { //nolint:errorlint // it is the same error
		t.Error("an error without the word changed")
	}
	for name, err := range map[string]error{
		"proxy":    &hook.HTTPError{StatusCode: 400, Detail: map[string]any{"error": "no Zoe", "outputs": []any{"Zoe"}}},
		"provider": &hook.ServiceError{Service: "openai", StatusCode: 400, Message: "bad", Body: []byte(`{"error":{"message":"no Zoe","code":"c"}}`), Header: http.Header{"X-A": {"b"}}},
		"message":  &hook.ServiceError{Service: "openai", StatusCode: 400, Message: "no Zoe", Fields: map[string]any{"text": "Zoe"}},
		"reply":    &hook.ModifyResponseError{Message: "no Zoe", OriginalResponse: map[string]any{"text": "Zoe"}},
		"other":    errors.New("no Zoe"),
	} {
		got := m.Err(err)
		b, _ := json.Marshal(got)
		if se, ok := errors.AsType[*hook.ServiceError](got); ok {
			b = append(b, se.Body...)
			if se.StatusCode != 400 || name == "provider" && (se.ProviderCode() != "c" || se.Header.Get("X-A") != "b") {
				t.Errorf("%s: %+v", name, se)
			}
			if name == "message" && se.Body != nil {
				// a body, though empty, is what the client gets
				t.Errorf("%s: got the body %q", name, se.Body)
			}
		}
		if all := got.Error() + string(b); strings.Contains(all, "Zoe") || !strings.Contains(all, "[REDACTED]") {
			t.Errorf("%s: %s", name, all)
		}
		if b, _ := json.Marshal(err); name == "proxy" && !strings.Contains(string(b), "Zoe") {
			t.Error("the error itself changed")
		}
	}
}

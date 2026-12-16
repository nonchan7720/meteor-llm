package handler

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/usecase/auth"
)

// keyHeaders are the headers after Authorization that a key may come in, in the order LiteLLM reads them.
var keyHeaders = []string{"API-Key", "x-api-key", "x-goog-api-key", "Ocp-Apim-Subscription-Key"}

var (
	// awsBearer and awsCredential find the key in an AWS SigV4 Authorization header, where LangChain puts it.
	awsBearer     = regexp.MustCompile(`Credential=Bearer\s+([^/\s,]+)`)
	awsCredential = regexp.MustCompile(`Credential=([^/\s,]+)`)
)

// KeyCredential is the key r carries, read as LiteLLM's get_api_key reads it.
func KeyCredential(r *http.Request) auth.Credential {
	if v, ok := header(r, "x-litellm-api-key"); ok {
		k, ok := headerKey(v)
		if !ok {
			k = v
		}
		return auth.Credential{Key: k, Presented: true}
	}
	if v, ok := header(r, "Authorization"); ok {
		k, _ := headerKey(v)
		return auth.Credential{Key: k, Presented: true}
	}
	for _, h := range keyHeaders {
		if v, ok := header(r, h); ok {
			return auth.Credential{Key: v, Presented: true}
		}
	}
	return auth.Credential{}
}

// header is r's header h, and whether r has it: an empty header is none, as FastAPI's APIKeyHeader
// reads it.
func header(r *http.Request, h string) (string, bool) {
	v := r.Header.Get(h)
	return v, v != ""
}

// headerKey is the key in an Authorization-style value (LiteLLM's get_bearer_token), and whether the
// value had one of the forms it is read from.
func headerKey(v string) (string, bool) {
	for _, scheme := range []string{"Bearer ", "Basic ", "bearer "} {
		if strings.HasPrefix(v, scheme) {
			// Python's str.replace: every occurrence goes
			return strings.ReplaceAll(v, scheme, ""), true
		}
	}
	if scheme, credential, _ := strings.Cut(v, " "); strings.EqualFold(scheme, "bearer") {
		if k := strings.TrimSpace(credential); k != "" {
			return k, true
		}
	}
	if strings.HasPrefix(v, "AWS4-HMAC-SHA256") {
		for _, re := range []*regexp.Regexp{awsBearer, awsCredential} {
			if m := re.FindStringSubmatch(v); m != nil {
				return m[1], true
			}
		}
	}
	return "", false
}

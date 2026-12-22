package llm

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// credentialFields are the fields that hold a credential, or parameters that may (a list of fallbacks
// has keys of its own), by names credentialSuffixes and cloudPrefixes do not tell.
var credentialFields = []string{
	"api_base", "base_url", "authorization", "token", "client_id", "tenant_id", "headers", "extra_headers", "default_headers",
	"oauth_client_id", "user_config", "router_settings_override", "model_list", "litellm_params", "litellm_metadata", "fallbacks",
	"context_window_fallbacks", "content_policy_fallbacks", "slack_webhook_url", "user_api_key_auth_metadata",
}

// credentialSuffixes end the names of the credentials of every provider and logging service LiteLLM
// calls (langfuse_secret_key, zen_api_key, braintrust_api_key, valkey_password, watsonx_credentials, ...).
// No parameter of a model ends so (prompt_cache_key, max_tokens, eos_token).
var credentialSuffixes = []string{
	"apikey", "api_key", "secret", "secret_key", "access_key", "access_key_id", "private_key", "public_key", "ingestion_key", "space_key",
	"password", "credential", "credentials", "ad_token", "access_token", "auth_token", "bearer_token", "session_token", "identity_token",
	"project_token", "authorization_token",
}

// cloudPrefixes start the names of a cloud's own settings: its credentials, identities and endpoints.
var cloudPrefixes = []string{"aws_", "azure_", "vertex_", "oci_"}

// IsCredentialField is whether a field of this name may hold a credential of a deployment. None is sent
// in the body of a request, whichever provider it is for: the credential of one provider would reach
// another. LiteLLM sends those it does not know as such to OpenAI (azure_ad_token), and all of an
// extra_body; that differs on purpose.
func IsCredentialField(name string) bool {
	name = strings.ReplaceAll(strings.ToLower(name), "-", "_")
	return slices.Contains(credentialFields, name) ||
		slices.ContainsFunc(credentialSuffixes, func(s string) bool { return name == s || strings.HasSuffix(name, "_"+s) }) ||
		slices.ContainsFunc(cloudPrefixes, func(p string) bool { return strings.HasPrefix(name, p) })
}

// minSecret is the length of the shortest secret Redact looks for: a shorter one is no real key, and
// would be found in any text.
const minSecret = 8

// Redact is s, a text of the provider's or about the call to it (an error that quotes the request),
// without the credentials the deployment is called with.
func (d Deployment) Redact(s string) string {
	for _, secret := range d.secrets() {
		if len(secret) >= minSecret {
			s = strings.ReplaceAll(s, secret, "REDACTED")
		}
	}
	return s
}

func (d Deployment) secrets() []string {
	out := []string{d.APIKey, d.AWS.SecretAccessKey, d.AWS.SessionToken, d.Azure.ADToken, d.Azure.ClientSecret}
	for name, v := range d.ExtraHeaders {
		if IsCredentialField(name) || isCredentialHeader(name) {
			// the scheme of an Authorization is no part of the secret
			_, secret, ok := strings.Cut(v, " ")
			if !ok {
				secret = v
			}
			out = append(out, secret)
		}
	}
	for _, base := range []string{d.APIBase, d.AWS.RuntimeEndpoint} {
		out = append(out, urlSecrets(base)...)
	}
	// the longest first: one may hold another
	slices.SortFunc(out, func(a, b string) int { return len(b) - len(a) })
	return out
}

// maxUserName is the length of the longest user name taken for one: a longer one is a token.
const maxUserName = 20

// urlSecrets are the credentials in base, as they are and as they may be written: its password, the
// values of the query parameters named for a secret (IsSecretQuery), and its user name when that may be
// a token: with no password to speak of beside it, or too long for a name. All of a base that is no URL
// may be one.
func urlSecrets(base string) []string {
	u, err := url.Parse(base)
	if err != nil {
		return []string{base, strings.TrimRight(base, "/")}
	}
	var out []string
	add := func(s string) { out = append(out, s, url.PathEscape(s), url.QueryEscape(s)) }
	user := u.User.Username()
	password, _ := u.User.Password()
	add(password)
	if len(password) < minSecret || len(user) > maxUserName {
		add(user)
	}
	// url.Values has no part of a query it cannot read
	for part := range strings.FieldsFuncSeq(u.RawQuery, func(r rune) bool { return r == '&' || r == ';' }) {
		name, raw, _ := strings.Cut(part, "=")
		if !IsSecretQuery(name) {
			continue
		}
		out = append(out, raw)
		if v, err := url.QueryUnescape(raw); err == nil {
			add(v)
		}
	}
	return out
}

// secretQuery matches the names of query parameters that carry a credential.
var secretQuery = regexp.MustCompile(`(?i)key|token|secret|pass|pwd|signature|sig|credential|auth|code|jwt|session`)

// IsSecretQuery is whether the query parameter of this name, as it is written in a URL, may carry a
// credential.
func IsSecretQuery(name string) bool {
	if s, err := url.QueryUnescape(name); err == nil {
		name = s
	}
	return secretQuery.MatchString(name)
}

func isCredentialHeader(name string) bool {
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return r == '-' || r == '_' })
	return slices.ContainsFunc(words, func(w string) bool {
		return slices.Contains([]string{"authorization", "auth", "key", "token", "secret", "password", "cookie", "credential", "apikey"}, w)
	})
}

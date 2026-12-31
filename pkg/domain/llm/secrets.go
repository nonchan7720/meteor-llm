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
		out = append(out, headerSecrets(name, v)...)
	}
	for _, base := range []string{d.APIBase, d.AWS.RuntimeEndpoint} {
		out = append(out, urlSecrets(base)...)
	}
	// the longest first: one may hold another
	slices.SortFunc(out, func(a, b string) int { return len(b) - len(a) })
	return out
}

// headerSecrets are the credentials in v, the value of a header: all of it when the header is named for one,
// but for the scheme of an authorization, and each value of a cookie.
func headerSecrets(name, v string) []string {
	if !IsCredentialField(name) && !isCredentialHeader(name) || isTokenCount(name, v) {
		return nil
	}
	v = strings.TrimSpace(v)
	scheme, credentials, ok := strings.Cut(v, " ")
	credentials = strings.TrimSpace(credentials)
	switch {
	case strings.EqualFold(name, "cookie"):
		out := []string{v}
		for pair := range strings.SplitSeq(v, ";") {
			_, value, _ := strings.Cut(pair, "=")
			out = append(out, strings.TrimSpace(value), strings.Trim(strings.TrimSpace(value), `"`))
		}
		return out
	case !ok:
		return []string{v}
	case strings.EqualFold(name, "authorization"), strings.EqualFold(name, "proxy-authorization"):
		return []string{credentials}
	case slices.ContainsFunc(authSchemes, func(s string) bool { return strings.EqualFold(s, scheme) }):
		return []string{v, credentials}
	}
	return []string{v}
}

// authSchemes are the schemes that may stand before the credentials in another header than an
// authorization.
var authSchemes = []string{"bearer", "basic", "digest", "token", "key", "apikey", "api-key"}

// maxUserName is the length of the longest user name taken for one: a longer one is a token.
const maxUserName = 20

// urlSecrets are the credentials in base, as they are and as they may be written: its password, the
// values of the parameters named for a secret (IsSecretQuery), its fragment, and its user name when that may be
// a token: with no password to speak of beside it, or too long for a name. All of a base that is no
// endpoint may be one (IsEndpoint).
func urlSecrets(base string) []string {
	u, err := url.Parse(base)
	if err != nil {
		return []string{base, strings.TrimRight(base, "/")}
	}
	if !IsEndpoint(base) {
		// also as the URL is written again
		return []string{base, strings.TrimRight(base, "/"), strings.TrimRight(u.String(), "/"), u.Path, u.Opaque}
	}
	var out []string
	add := func(s string) { out = append(out, s, url.PathEscape(s), url.QueryEscape(s)) }
	user := u.User.Username()
	password, _ := u.User.Password()
	add(password)
	if len(password) < minSecret || len(user) > maxUserName {
		add(user)
	}
	add(u.Fragment)
	out = append(out, u.EscapedFragment())
	// url.Values has no part of a query it cannot read; a path may have parameters too (/v1;token=...)
	parts := slices.Collect(strings.FieldsFuncSeq(u.RawQuery, func(r rune) bool { return r == '&' || r == ';' }))
	for _, part := range parts {
		if !strings.Contains(part, "=") {
			// no parameter's value, but maybe a token
			add(part)
		}
	}
	parts = append(parts, strings.FieldsFunc(u.EscapedPath(), func(r rune) bool { return r == '/' || r == ';' })...)
	for _, part := range parts {
		name, raw, _ := strings.Cut(part, "=")
		if !IsSecretQuery(name) || isTokenCount(name, raw) {
			continue
		}
		out = append(out, raw)
		if v, err := url.QueryUnescape(raw); err == nil {
			add(v)
		}
	}
	return out
}

// IsEndpoint is whether the credentials of base can be told: it is a URL, and one with an "@" has a
// host, so that what stands before it is a user info. url.Parse takes user:password@host and
// https:/user:password@host for URLs with none.
func IsEndpoint(base string) bool {
	u, err := url.Parse(base)
	return err == nil && (u.Host != "" || !strings.Contains(base, "@"))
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

// A number is one of tokens, as that of an X-Max-Tokens is, and no token, when the name of its header or
// parameter says what is counted or limited, and nothing else of a credential.
var (
	number     = regexp.MustCompile(`^\s*[0-9]+\s*$`)
	tokenWord  = regexp.MustCompile(`(?i)tokens?`)
	countWords = regexp.MustCompile(`(?i)(^|[-_])(max|min|num|number|total|count|limit|budget|usage|used|remaining|input|output|prompt|completion|reasoning|thinking|cached)([-_]|$)`)
)

func isTokenCount(name, v string) bool {
	rest := tokenWord.ReplaceAllString(name, "")
	return rest != name && number.MatchString(v) && countWords.MatchString(rest) && !IsCredentialField(name) && !isCredentialHeader(rest)
}

// isCredentialHeader is whether the header of this name may carry a credential.
func isCredentialHeader(name string) bool {
	return secretQuery.MatchString(name) || strings.Contains(strings.ToLower(name), "cookie")
}

// Package secret tells credentials by their shape, for the places that log what a client wrote where no
// credential belongs.
package secret

import (
	"regexp"
	"strings"
)

// shapes are the credential shapes LiteLLM knows (secret_redaction.py): the tokens of its redact_tokens,
// and those its redact_string finds in the text around them. Only a shape tells a credential, never a
// value's length or how random it looks: an id keeps its value.
//
// They match where a word starts (redact_tokens' _TOKEN_START), so that task-management-service holds no
// sk- key. A key's shortest length is MINIMUM_CUSTOM_KEY_LENGTH's, 16.
var shapes = regexp.MustCompile(strings.Join([]string{
	`-----BEGIN[A-Z \-]*PRIVATE KEY-----`,
	`(?:^|\W)(?:` + strings.Join([]string{
		`ya29\.[A-Za-z0-9_.~+/-]{20,}`,
		`(?:AKIA|ASIA)[0-9A-Z]{16}\b`,
		`sk-[A-Za-z0-9\-_]{14,}`,
		`(?:sk|rk)_(?:live|test)_[A-Za-z0-9]{24,}`,
		`x-ak-[A-Za-z0-9\-_]{20,}`,
		`AIza[0-9A-Za-z\-_]{35}`,
		`dapi[0-9a-f]{32}\b`,
		`gh[pousr]_[A-Za-z0-9]{36,}`,
		`github_pat_[A-Za-z0-9_]{82}`,
		`glpat-[A-Za-z0-9\-_]{20,}`,
		`lin_api_[A-Za-z0-9]{40}\b`,
		`xox[abposr]-[A-Za-z0-9-]{10,}`,
		`hf_[A-Za-z0-9]{34,}`,
		`npm_[A-Za-z0-9]{36}\b`,
		`pypi-AgEIcHlwaS5vcmc[A-Za-z0-9\-_]{50,}`,
		`SG\.[A-Za-z0-9_-]{22}\.[A-Za-z0-9_-]{43}`,
		`eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`,
		`(?i:bearer)\s+[A-Za-z0-9\-._~+/]{10,}`,
		`(?i:basic)\s+[A-Za-z0-9+/]{10,}`,
		// a value given its name: api_key=..., "password": "..."
		`(?i:api[_-]?key)['"]?\s*[:=]\s*['"]?[^\s,'"})\]{}>]{8,}`,
		`(?i:\w*(?:password|passwd|client_secret|secret_key|_secret|auth_token|access_token|refresh_token|session_token))` +
			`['"]?\s*[:=]\s*['"]?[^\s,'"})\]{}>]+`,
	}, "|") + `)`,
	// in a URL: its query, and the user's password
	`[?&](?i:key|sig|\w*token)=[^\s&'"]{8,}`,
	`://[^\s'"/?#@]*:[^\s'"/?#]+@`,
}, "|"))

// In reports whether s holds what has the shape of a credential.
func In(s string) bool { return shapes.MatchString(s) }

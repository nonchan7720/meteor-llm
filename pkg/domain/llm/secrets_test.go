package llm_test

import (
	"maps"
	"reflect"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

func TestIsCredentialField(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"azure_ad_token": true, "api_key": true, "API-Key": true, "apikey": true, "token": true, "client_secret": true, "vertex_credentials": true,
		"aws_role_name": true, "oci_key": true, "zen_api_key": true, "langfuse_secret_key": true, "valkey_password": true, "extra_headers": true,
		"fallbacks": true, "user_config": true, "api_base": true,
		"prompt_cache_key": false, "max_tokens": false, "eos_token": false, "stop_token_ids": false, "temperature": false, "metadata": false,
		"user": false, "tools": false, "timeout": false, "monkey": false, "data_sources": false,
	} {
		if got := llm.IsCredentialField(name); got != want {
			t.Errorf("%s: %t, want %t", name, got, want)
		}
	}
}

func TestRedact(t *testing.T) {
	t.Parallel()
	d := llm.Deployment{APIKey: "sk-deployment", APIBase: "https://someone:p%40ssword@host/v1?sig=signature1",
		ExtraHeaders: map[string]string{"Authorization": "Bearer header-token", "X-Team": "development"},
		AWS:          llm.AWS{SecretAccessKey: "aws-secret-key", SessionToken: "aws-session"}, Azure: llm.Azure{ADToken: "azure-token", ClientSecret: "short"}}
	const (
		text = "key sk-deployment, header-token, aws-secret-key, aws-session, azure-token at https://host/v1?sig=signature1 of someone p%40ssword p@ssword: development, short"
		want = "key REDACTED, REDACTED, REDACTED, REDACTED, REDACTED at https://host/v1?sig=REDACTED of someone REDACTED REDACTED: development, short"
	)
	if got := d.Redact(text); got != want {
		t.Errorf("%s\nwant %s", got, want)
	}
}

// Of an endpoint's URL only what may be a secret is redacted, and in doubt all of it.
func TestRedactURL(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ base, text, want string }{
		{"https://host/v1?deployment=production&region=europe-west", "no production model in europe-west", "no production model in europe-west"},
		{"https://host/v1?subscription-key=0123456789", "key 0123456789", "key REDACTED"},
		{"https://host/v1?to%6ben=abcdefgh", "abcdefgh", "REDACTED"},
		{"https://host/v1?sig=a%2bb%2fcdefg", "a%2bb%2fcdefg, a%2Bb%2Fcdefg, a+b/cdefg", "REDACTED, REDACTED, REDACTED"},
		{"https://production:longpassword@host/v1", "production: longpassword", "production: REDACTED"},
		{"https://user-token@host/v1", "user-token", "REDACTED"},
		{"https://user-token:x@host/v1", "user-token", "REDACTED"},
		{"https://a-token-with-a-long-text:x-oauth-basic@host/v1", "a-token-with-a-long-text", "REDACTED"},
		{"https://host/v1;token=abcdefgh/x", "abcdefgh", "REDACTED"},
		{"https://host/v1?max_tokens=12345678&token=23456789", "12345678 23456789", "12345678 REDACTED"},
		{"https://host/v1?abcdefgh&v=production", "abcdefgh in production", "REDACTED in production"},
		{"https://host/v1#abcdefgh", "https://host/v1/chat#abcdefgh", "https://host/v1/chat#REDACTED"},
		{"https://host/a@b", "https://host/a@b/chat", "https://host/a@b/chat"},
		{"host:8000/v1", `Post "host:8000/v1/chat": unsupported`, `Post "host:8000/v1/chat": unsupported`},
		{"user:password@host/v1", `Post "user:password@host/v1/chat": unsupported`, `Post "REDACTED/chat": unsupported`},
		{"https:/user:pass word@host/v1/", `Post "https:/user:pass%20word@host/v1/chat": no Host`, `Post "REDACTED/chat": no Host`},
		{"https:///user:password@host/v1", `Post "https:///user:password@host/v1/chat": no Host`, `Post "REDACTED/chat": no Host`},
		{"https://user:pass%word@host/v1/", `parse "https://user:pass%word@host/v1/chat": invalid`, `parse "REDACTEDchat": invalid`},
	} {
		if got := (llm.Deployment{APIBase: tt.base}).Redact(tt.text); got != tt.want {
			t.Errorf("%s: %s, want %s", tt.base, got, tt.want)
		}
	}
}

// All of a credential header may be the secret, but for the scheme of an authorization; a cookie's values
// each are one.
func TestRedactHeaders(t *testing.T) {
	t.Parallel()
	d := llm.Deployment{ExtraHeaders: map[string]string{
		"Cookie":              `session=SECRET-cookie; theme=dark-mode; token="SECRET=quoted"`,
		"X-Api-Key":           "SECRET key-with-space",
		"X-Auth":              "Bearer SECRET-auth",
		"proxy-authorization": "Basic SECRET-basic",
		"X-Amz-Signature":     "SECRET-signature",
		// numbers of tokens are none, a token that is a number is one
		"X-Max-Tokens": "12345678", "x-token-count": "23456789", "Output-Token-Limit": "34567890",
		"X-Token": "45678901", "X-Auth-Token-Limit": "56789012", "X-Token-Usage": "SECRET-usage",
	}}
	const (
		text = `session=SECRET-cookie, dark-mode, SECRET=quoted, SECRET key-with-space, SECRET-auth, SECRET-basic, SECRET-signature; Basic auth 12345678 23456789 34567890, 45678901 56789012 SECRET-usage`
		want = `session=REDACTED, REDACTED, REDACTED, REDACTED, REDACTED, REDACTED, REDACTED; Basic auth 12345678 23456789 34567890, REDACTED REDACTED REDACTED`
	)
	if got := d.Redact(text); got != want {
		t.Errorf("%s\nwant %s", got, want)
	}
}

func TestWithoutCallParams(t *testing.T) {
	t.Parallel()
	all := map[string]any{"api_key": "k", "api_base": "b", "base_url": "b", "api_version": "v", "organization": "o", "extra_headers": 1,
		"headers": 1, "timeout": 1, "request_timeout": 1, "stream_timeout": 1, "aws_secret_access_key": "s", "aws_access_key_id": "i",
		"aws_session_token": "t", "client_secret": "s", "azure_ad_token": "t", "zen_api_key": "k"}
	body := maps.Clone(all)
	body["temperature"], body["prompt_cache_key"] = 1, "p"
	if llm.WithoutCallParams(body); !reflect.DeepEqual(body, map[string]any{"temperature": 1, "prompt_cache_key": "p"}) {
		t.Errorf("%v left", body)
	}
}

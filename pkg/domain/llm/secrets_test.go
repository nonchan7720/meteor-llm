package llm_test

import (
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

package bodysafety_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/bodysafety"
)

const (
	refused = "Rejected Request: "
	optIn   = " is not allowed in request body. Clientside passthrough requires explicit admin opt-in via either " +
		"`general_settings.allow_client_side_credentials = true` (proxy-wide) or `configurable_clientside_auth_params` on the " +
		"deployment in your proxy config.yaml. Relevant Issue: https://huntr.com/bounties/4001e1a2-7b7a-4776-a3ae-e6692ec3d997"
)

// TestCheck holds what LiteLLM's proxy answered each of these bodies (as Chat Completions requests):
// want is the field refused for want of an opt-in, or the start of the refusal's text; wantAll, the
// same of a proxy with general_settings.allow_client_side_credentials.
func TestCheck(t *testing.T) {
	for _, tc := range []struct{ name, body, want, wantAll string }{
		{"model_list", `{"model": "f-oai", "model_list": []}`, "model_list is not allowed in the request body.", "model_list is not allowed in the request body."},
		{"wif", `{"model": "f-oai", "anthropic_federation_rule_id": "x"}`, "anthropic_federation_rule_id is a server-owned workload identity", "anthropic_federation_rule_id is a server-owned workload identity"},
		{"oidc", `{"model": "f-oai", "api_key": "oidc/x"}`, "api_key holds an oidc/ secret reference, which only a deployment or", "api_key holds an oidc/ secret reference, which only a deployment or"},
		{"null", `{"model": "f-oai", "api_base": null}`, "api_base", ""},
		{"two", `{"model": "f-oai", "langfuse_host": "h", "base_url": "b", "api_base": "a"}`, "api_base", ""},
		{"s3", `{"model": "f-oai", "s3_bucket_name": "b"}`, "s3_bucket_name", ""},
		{"eb", `{"model": "f-oai", "extra_body": {"api_base": "x"}}`, "api_base", ""},
		{"ebfb", `{"model": "f-oai", "extra_body": {"fallbacks": ["f2"]}}`, "fallbacks", ""},
		{"ebstr", `{"model": "f-oai", "extra_body": "{\"api_base\":\"x\"}"}`, "api_base", ""},
		{"lec", `{"model": "f-oai", "litellm_embedding_config": {"api_base": "x"}}`, "api_base", ""},
		{"md", `{"model": "f-oai", "metadata": {"langfuse_host": "x"}}`, "langfuse_host", ""},
		{"mdok", `{"model": "f-oai", "metadata": {"client_secret": "x", "vertex_project": "p"}}`, "", ""},
		{"mdenv", `{"model": "f-oai", "metadata": {"api_key": "os.environ/FBENV"}}`, "", ""},
		{"lmd", `{"model": "f-oai", "litellm_metadata": {"api_base": "x"}}`, "api_base", ""},
		{"lmdstr", `{"model": "f-oai", "litellm_metadata": "{\"api_base\":\"x\"}"}`, "api_base", ""},
		{"rso", `{"model": "f-oai", "router_settings_override": {"fallbacks": [{"f-oai": [{"model": "f2", "api_base": "x"}]}]}}`, "api_base", ""},
		{"nest", `{"model": "f-oai", "fallbacks": [{"f-oai": [{"model": "f2", "api_base": "x"}]}]}`, "api_base", ""},
		{"nest2", `{"model": "f-oai", "fallbacks": [{"model": "f2", "fallbacks": [{"model": "f-az", "base_url": "x"}]}]}`, "base_url", ""},
		{"cw", `{"model": "f-oai", "context_window_fallbacks": [{"f-oai": [{"model": "f2", "api_base": "x"}]}]}`, "api_base", ""},
		{"url", `{"model": "f-oai", "fallbacks": ["openai/https://evil.example/v1"]}`, "URL-valued fallback destination 'openai/https://evil.example/v1' is", "URL-valued fallback destination 'openai/https://evil.example/v1' is"},
		{"url2", `{"model": "f-oai", "fallbacks": [{"model": "https://evil.example/v1"}]}`, "URL-valued fallback destination 'https://evil.example/v1' is not", "URL-valued fallback destination 'https://evil.example/v1' is not"},
		{"fbeb", `{"model": "f-oai", "fallbacks": [{"model": "f2", "extra_body": {"fallbacks": []}}]}`, "fallbacks", ""},
		{"fbebbase", `{"model": "f-oai", "fallbacks": [{"model": "f2", "extra_body": {"api_base": "x"}}]}`, "", ""},
		{"fbwif", `{"model": "f-oai", "fallbacks": [{"model": "f2", "openai_identity_token": "x"}]}`, "", ""},
		{"uc", `{"model": "f-oai", "user_config": {"model_list": []}}`, "user_config", ""},
		{"lp", `{"model": "f-oai", "litellm_params": {"metadata": {"langfuse_host": "x"}}}`, "langfuse_host", ""},
		{"lpwif", `{"model": "f-oai", "litellm_params": {"api_key": "oidc/x"}}`, "api_key holds an oidc/ secret reference, which only a deployment or", "api_key holds an oidc/ secret reference, which only a deployment or"},
		{"lpbase", `{"model": "f-oai", "litellm_params": {"api_base": "x"}}`, "", ""},
		{"order-envban", `{"model": "f-oai", "api_base": "os.environ/FBENV"}`, "api_base holds a secret reference, which only a deployment or", "api_base holds a secret reference, which only a deployment or"},
		{"order-ban-env", `{"model": "f-oai", "api_base": "x", "api_key": "os.environ/FBENV"}`, "api_key holds a secret reference, which only a deployment or", "api_key holds a secret reference, which only a deployment or"},
		{"nomodel", `{"api_base": "x"}`, "api_base", ""},
		{"price", `{"model": "f-oai", "cache_read_input_token_cost": 1}`, "cache_read_input_token_cost", ""},
	} {
		for _, all := range []bool{false, true} {
			want := tc.want
			if all {
				want = tc.wantAll
			}
			err := bodysafety.Check([]byte(tc.body), bodysafety.Rules{AllowAll: all})
			switch {
			case want == "":
				if err != nil {
					t.Errorf("%s (all %t): %v, want it taken", tc.name, all, err)
				}
			case err == nil:
				t.Errorf("%s (all %t): taken, want it refused for %s", tc.name, all, want)
			case strings.Contains(want, " "):
				if !strings.HasPrefix(err.Error(), refused+want) {
					t.Errorf("%s (all %t): %v, want %s", tc.name, all, err, want)
				}
			case !strings.HasPrefix(err.Error(), refused+want+optIn):
				t.Errorf("%s (all %t): %v, want %s refused", tc.name, all, err, want)
			}
		}
	}
}

// TestCheckTakes is that what is the caller's own is no field of the administrator's.
func TestCheckTakes(t *testing.T) {
	for _, body := range []string{
		`{"model":"a","api_key":"k","organization":"o","api_version":"v","extra_headers":{"a":"b"},"headers":{},"timeout":1,` +
			`"stream_timeout":1,"aws_access_key_id":"k","aws_secret_access_key":"s","aws_session_token":"t","aws_region_name":"r"}`,
		`[]`, `null`, `{"model"`, ``,
	} {
		if err := bodysafety.Check([]byte(body), bodysafety.Rules{}); err != nil {
			t.Errorf("%s: %v", body, err)
		}
	}
}

// TestCheckAllows is what the opt-in is asked about: every group the request names, with the value.
func TestCheckAllows(t *testing.T) {
	var asked []string
	rules := bodysafety.Rules{S3Buckets: []string{"mine"}, Allows: func(groups []string, param string, value any, vertex bool) bool {
		asked = append(asked, strings.Join(groups, ",")+":"+param)
		return param == "api_base" && value == "https://ok" || vertex
	}}
	body := `{"model":"a","s3_bucket_name":"mine","api_base":"https://ok","fallbacks":["b",{"model":"c"},"b"],"vertex_project":"p"}`
	if err := bodysafety.Check([]byte(body), rules); err != nil {
		t.Error(err)
	}
	slices.Sort(asked)
	if want := []string{"a,b,c:api_base", "a,b,c:vertex_project"}; !slices.Equal(asked, want) {
		t.Errorf("asked %q, want %q", asked, want)
	}
	for body, want := range map[string]string{
		`{"model":"a","api_base":"https://no"}`:   "api_base",
		`{"model":"a","s3_bucket_name":"theirs"}`: "s3_bucket_name",
	} {
		if err := bodysafety.Check([]byte(body), rules); err == nil || !strings.HasPrefix(err.Error(), refused+want+optIn) {
			t.Errorf("%s: %v, want %s refused", body, err, want)
		}
	}
}

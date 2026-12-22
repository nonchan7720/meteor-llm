package llm_test

import (
	"errors"
	"reflect"
	"regexp"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// A credential reaches no other endpoint than the one it is meant for.
func TestForCall(t *testing.T) {
	t.Parallel()
	group := func(name string, p llm.Provider, base string) llm.Deployment {
		return llm.Deployment{ID: name, ModelName: name, Provider: p, APIBase: base, APIKey: "dep-key", ExtraHeaders: map[string]string{"x-dep": "1"},
			AWS: llm.AWS{SecretAccessKey: "dep-aws", Region: "us-east-1"}, Azure: llm.Azure{ClientSecret: "dep-azure", APIVersion: "v"}}
	}
	asked, claude := group("asked", llm.ProviderOpenAI, ""), group("claude", llm.ProviderAnthropic, "")
	sameHost, elsewhere := group("same", llm.ProviderOpenAI, "https://api.openai.com/v1/"), group("elsewhere", llm.ProviderOpenAI, "https://vllm/v1")
	bedrock, azure := group("bedrock", llm.ProviderBedrock, ""), group("azure", llm.ProviderAzure, "https://az")
	open, pattern := asked, asked
	open.ClientParams = []llm.ClientParam{{Name: "api_base"}}
	pattern.ClientParams = []llm.ClientParam{{Name: "api_base", Pattern: regexp.MustCompile(`https://.*[.]example[.]com`)}}
	port, anyHost := asked, asked
	port.ClientParams = []llm.ClientParam{{Name: "api_base", Pattern: regexp.MustCompile(`https://eu[.]example[.]com(:8443)?`)}}
	anyHost.ClientParams = []llm.ClientParam{{Name: "api_base", Pattern: regexp.MustCompile(`https://.*:8443`)}}
	client := func(d llm.Deployment, body string) llm.CallSource {
		return llm.CallSource{Params: params(t, body), Group: []llm.Deployment{d}, Client: true}
	}
	admin := func(d llm.Deployment, body string) llm.CallSource {
		return llm.CallSource{Params: params(t, body), Group: []llm.Deployment{d}}
	}
	const own = `{"api_key":"own","extra_headers":{"x":"own"},"timeout":5}`
	for _, tc := range []struct {
		name    string
		d       llm.Deployment
		sources []llm.CallSource
		// want are the parameters the call is made with; nil for a refusal
		want string
		// bare is set for a call without the deployment's own credentials
		bare bool
	}{
		{"the deployment asked for", asked, []llm.CallSource{client(asked, own)}, own, false},
		{"a fallback of the same endpoint", sameHost, []llm.CallSource{client(asked, own)}, own, false},
		{"a fallback of another endpoint", elsewhere, []llm.CallSource{client(asked, own)}, `{"timeout":5}`, false},
		{"a fallback of another provider", claude, []llm.CallSource{client(asked, own)}, `{"timeout":5}`, false},
		{"an earlier fallback's", claude, []llm.CallSource{client(asked, `{}`), admin(asked, own)}, `{"timeout":5}`, false},
		{"an earlier fallback's endpoint", asked, []llm.CallSource{client(asked, `{}`), admin(sameHost, `{"api_base":"https://hop","api_key":"hop"}`)}, `{}`, false},
		{"a fallback's own", claude, []llm.CallSource{client(asked, own), admin(claude, `{"api_key":"hop"}`)}, `{"timeout":5,"api_key":"hop"}`, false},
		{"the client's key and the tier's endpoint", asked, []llm.CallSource{client(asked, own), admin(asked, `{"api_base":"https://tier"}`)}, `{"timeout":5,"api_base":"https://tier"}`, false},
		{"the client's base_url and a fallback's api_base", asked, []llm.CallSource{client(asked, `{"base_url":"https://x","api_key":"own"}`), admin(asked, `{"api_base":"https://hop"}`)}, `{"api_base":"https://hop"}`, false},
		{"the client's endpoint", open, []llm.CallSource{client(open, `{"api_base":"https://x","api_key":"own"}`)}, `{"api_base":"https://x","api_key":"own"}`, true},
		{"the client's endpoint, without a key", open, []llm.CallSource{client(open, `{"api_base":"https://x"}`)}, ``, false},
		{"the client's endpoint, with a header", open, []llm.CallSource{client(open, `{"api_base":"https://x","headers":{"Authorization":"Bearer own"}}`)}, `{"api_base":"https://x","headers":{"Authorization":"Bearer own"}}`, true},
		{"the client's endpoint and the tier's key", open, []llm.CallSource{client(open, `{"api_base":"https://x"}`), admin(open, `{"api_key":"tier"}`)}, ``, false},
		{"the client's fallback's endpoint", open, []llm.CallSource{client(open, own), client(open, `{"api_base":"https://x"}`)}, `{"timeout":5,"api_key":"own","extra_headers":{"x":"own"},"api_base":"https://x"}`, true},
		{"the deployment's own endpoint", open, []llm.CallSource{client(open, `{"api_base":"https://api.openai.com/v1"}`)}, `{"api_base":"https://api.openai.com/v1"}`, false},
		{"another path", open, []llm.CallSource{client(open, `{"api_base":"https://api.openai.com/v2"}`)}, ``, false},
		{"approved", pattern, []llm.CallSource{client(pattern, `{"api_base":"https://eu.example.com/v1"}`)}, `{"api_base":"https://eu.example.com/v1"}`, false},
		{"not the host the pattern means", pattern, []llm.CallSource{client(pattern, `{"api_base":"https://eu.example.com.evil.test/v1"}`)}, ``, false},
		{"the pattern in the path", pattern, []llm.CallSource{client(pattern, `{"api_base":"https://evil.test/x.example.com"}`)}, ``, false},
		{"the pattern before an @", pattern, []llm.CallSource{client(pattern, `{"api_base":"https://eu.example.com@evil.test"}`)}, ``, false},
		{"approved, at its default port", pattern, []llm.CallSource{client(pattern, `{"api_base":"https://eu.example.com:443/v1"}`)}, `{"api_base":"https://eu.example.com:443/v1"}`, false},
		{"another port than the pattern's", pattern, []llm.CallSource{client(pattern, `{"api_base":"https://eu.example.com:8443/v1"}`)}, ``, false},
		{"another scheme's default port", pattern, []llm.CallSource{client(pattern, `{"api_base":"https://eu.example.com:80/v1"}`)}, ``, false},
		{"the pattern's port", port, []llm.CallSource{client(port, `{"api_base":"https://eu.example.com:8443/v1"}`)}, `{"api_base":"https://eu.example.com:8443/v1"}`, false},
		{"another host at the pattern's port", port, []llm.CallSource{client(port, `{"api_base":"https://eu.example.com.evil.test:8443/v1"}`)}, ``, false},
		{"a port that goes on after the pattern's", port, []llm.CallSource{client(port, `{"api_base":"https://eu.example.com:84430/v1"}`)}, ``, false},
		{"the pattern of any host at a port", anyHost, []llm.CallSource{client(anyHost, `{"api_base":"https://evil.test:8443/v1"}`)}, ``, false},
		{"approved, another not", pattern, []llm.CallSource{client(pattern, `{"api_base":"https://eu.example.com/v1","base_url":"https://x"}`)}, ``, false},
		{"Bedrock's endpoint", bedrock, []llm.CallSource{client(bedrock, `{"aws_bedrock_runtime_endpoint":"https://x","aws_access_key_id":"i"}`)}, ``, false},
		{"Bedrock's endpoint, with a header", bedrock, []llm.CallSource{client(bedrock, `{"aws_bedrock_runtime_endpoint":"https://x","headers":{"Authorization":"Bearer own"}}`)}, ``, false},
		{"Bedrock's endpoint, with a profile", bedrock, []llm.CallSource{client(bedrock, `{"api_base":"https://x","api_key":"own","aws_profile_name":"p"}`)}, `{"api_base":"https://x","api_key":"own"}`, true},
		{"Bedrock's endpoint, with AWS keys", bedrock, []llm.CallSource{client(bedrock, `{"aws_bedrock_runtime_endpoint":"https://x","aws_access_key_id":"i","aws_secret_access_key":"s"}`)},
			`{"aws_bedrock_runtime_endpoint":"https://x","aws_access_key_id":"i","aws_secret_access_key":"s"}`, true},
		{"Azure's endpoint, with a token", azure, []llm.CallSource{client(azure, `{"api_base":"https://x","azure_ad_token":"t"}`)}, `{"api_base":"https://x","azure_ad_token":"t"}`, true},
	} {
		d, got, err := tc.d.ForCall(chat, tc.sources...)
		if tc.want == "" {
			if he, ok := errors.AsType[*hook.HTTPError](err); !ok || he.StatusCode != 401 {
				t.Errorf("%s: called with %v, %v; want a refusal", tc.name, got, err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, params(t, tc.want)) {
			t.Errorf("%s: called with %v, %v; want %s", tc.name, got, err, tc.want)
		}
		left := d.APIKey != "" || d.ExtraHeaders != nil || d.AWS.SecretAccessKey != "" || d.Azure.ClientSecret != ""
		if left == tc.bare || d.ClientOnly != tc.bare || d.AWS.Region != "us-east-1" || d.Azure.APIVersion != "v" {
			t.Errorf("%s: called %+v", tc.name, d)
		}
	}
}

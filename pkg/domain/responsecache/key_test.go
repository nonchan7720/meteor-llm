package responsecache

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// golden is testdata/keys.json, which testdata/gen/keys.py writes from LiteLLM.
type golden struct {
	Deployments map[string]string `json:"deployments"`
	Direct      []struct {
		Name      string  `json:"name"`
		Kwargs    string  `json:"kwargs"`
		Namespace string  `json:"namespace"`
		Fragments *string `json:"fragments"`
		Key       string  `json:"key"`
	} `json:"direct"`
	Proxy []struct {
		Name                     string        `json:"name"`
		CallType                 hook.CallType `json:"call_type"`
		ModelGroup               string        `json:"model_group"`
		Body                     string        `json:"body"`
		AlwaysIncludeStreamUsage *bool         `json:"always_include_stream_usage"`
		ConfigNamespace          string        `json:"config_namespace"`
		SupportsStreamOptions    bool          `json:"supports_stream_options"`
		Fragments                *string       `json:"fragments"`
		Key                      string        `json:"key"`
	} `json:"proxy"`
}

func loadGolden(t *testing.T) golden {
	t.Helper()
	data, err := os.ReadFile("testdata/keys.json")
	if err != nil {
		t.Fatal(err)
	}
	var g golden
	if err := json.Unmarshal(data, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

// TestDirect checks the keys Cache.get_cache_key(**kwargs) computes, kwargs read as the proxy reads
// a body: the parameters keyed and how their values are written.
func TestDirect(t *testing.T) {
	g := loadGolden(t)
	if len(g.Direct) == 0 {
		t.Fatal("no direct cases")
	}
	for _, c := range g.Direct {
		t.Run(c.Name, func(t *testing.T) {
			kwargs, err := decodeBody([]byte(c.Kwargs))
			if err != nil {
				t.Fatal(err)
			}
			if c.Fragments != nil {
				if got := fragments(kwargs); got != *c.Fragments {
					t.Errorf("fragments\n got: %q\nwant: %q", got, *c.Fragments)
				}
			}
			if got := keyOf(kwargs, c.Namespace); got != c.Key {
				t.Errorf("key = %s, want %s", got, c.Key)
			}
		})
	}
}

// TestProxy checks the keys the proxy computes for a request: the order it passes the model, the
// deployment's litellm_params and the body in, and the stream fields it adds.
func TestProxy(t *testing.T) {
	g := loadGolden(t)
	if len(g.Proxy) == 0 {
		t.Fatal("no proxy cases")
	}
	for _, c := range g.Proxy {
		t.Run(c.Name, func(t *testing.T) {
			deployment, ok := g.Deployments[c.ModelGroup]
			if !ok {
				t.Fatalf("no deployment %q", c.ModelGroup)
			}
			req := Request{
				CallType:                 c.CallType,
				Body:                     []byte(c.Body),
				ModelGroup:               c.ModelGroup,
				DeploymentParams:         []byte(deployment),
				Namespace:                bodyNamespace(t, c.Body, c.ConfigNamespace),
				AlwaysIncludeStreamUsage: c.AlwaysIncludeStreamUsage,
				SupportsStreamOptions:    c.SupportsStreamOptions,
			}
			got, err := Key(req)
			if err != nil {
				t.Fatal(err)
			}
			if got != c.Key {
				t.Errorf("key = %s, want %s", got, c.Key)
				if c.Fragments != nil {
					t.Logf("LiteLLM's fragments: %q", *c.Fragments)
				}
			}
		})
	}
}

// bodyNamespace is the namespace a request without key-level cache controls has: its
// cache.namespace, else its metadata.redis_namespace, else the configuration's.
func bodyNamespace(t *testing.T, body, configured string) string {
	t.Helper()
	var b struct {
		Cache struct {
			Namespace string `json:"namespace"`
		} `json:"cache"`
		Metadata struct {
			RedisNamespace string `json:"redis_namespace"`
		} `json:"metadata"`
	}
	_ = json.Unmarshal([]byte(body), &b) // a body may set either to something else
	return ResolveNamespace(b.Cache.Namespace, b.Metadata.RedisNamespace, configured)
}

// TestKeyExamples are requests through the proxy and the key LiteLLM's x-litellm-cache-key header
// gives them.
func TestKeyExamples(t *testing.T) {
	for _, c := range []struct {
		callType hook.CallType
		group    string
		body     string
		want     string
	}{
		{hook.CallTypeCompletion, "gpt-group", `{"model":"gpt-group","messages":[{"role":"user","content":"hi"}],"temperature":0.2}`,
			"ea902ff5be8a349bbc3919db2b31b53bdb273e9d12515ca4466e07c7265c24d8"},
		{hook.CallTypeResponses, "gpt-group", `{"model":"gpt-group","input":"hello"}`,
			"6975073e90be90902655ecf07e3524f273de1987a8490ecc7b20e978d86b0738"},
		{hook.CallTypeAnthropicMessages, "claude-group", `{"model":"claude-group","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`,
			"007a4520f8afef58dcbc1ea00ef1245d2b63e9e9e28b86ca9156ffce2500861f"},
	} {
		got, err := Key(Request{CallType: c.callType, Body: []byte(c.body), ModelGroup: c.group,
			DeploymentParams: []byte(`{"model":"openai/gpt-upstream","api_key":"sk-fake"}`), SupportsStreamOptions: true})
		if err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("%s %s: key = %s, want %s", c.callType, c.body, got, c.want)
		}
	}
}

// TestKeyRefuses are bodies LiteLLM's proxy does not read (it answers 400) or meteor-llm does not.
func TestKeyRefuses(t *testing.T) {
	for _, body := range []string{
		``,
		`[]`,
		`"x"`,
		`{"model":"m",}`,
		`{"model":"m"} x`,
		`{"input":"\ud800"}`,
		`{"input":"\udc00\ud800"}`,
		`{"input":"\ud800\u0041"}`,
		"{\"input\":\"\xff\"}",
		"{\"input\":\"a\nb\"}",
		`{"input":"\x"}`,
		`{"temperature":NaN}`,
		`{"temperature":01}`,
		`{"temperature":1.}`,
		`{"temperature":-}`,
	} {
		if _, err := Key(Request{CallType: hook.CallTypeResponses, Body: []byte(body), ModelGroup: "m"}); err == nil {
			t.Errorf("Key(%q) did not fail", body)
		}
	}
	if _, err := Key(Request{CallType: hook.CallTypeResponses, Body: []byte(`{}`)}); err == nil {
		t.Error("Key without a model group did not fail")
	}
	if _, err := Key(Request{CallType: hook.CallTypeResponses, Body: []byte(`{}`), ModelGroup: "m", DeploymentParams: []byte(`[1]`)}); err == nil {
		t.Error("Key with deployment params that are no object did not fail")
	}
}

// TestKeyDoesNotChangeTheBody checks Key leaves the caller's bytes alone.
func TestKeyDoesNotChangeTheBody(t *testing.T) {
	body := []byte(`{"model":"g","stream":true,"stream_options":{"x":1},"messages":[]}`)
	before := string(body)
	if _, err := Key(Request{CallType: hook.CallTypeCompletion, Body: body, ModelGroup: "g", SupportsStreamOptions: true}); err != nil {
		t.Fatal(err)
	}
	if string(body) != before {
		t.Errorf("body changed to %s", body)
	}
}

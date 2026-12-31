package config_test

import (
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const full = `
model_list:
  - model_name: gpt-4o
    litellm_params:
      model: openai/gpt-4o
      api_base: https://api.openai.com/v1
      api_key: os.environ/OPENAI_API_KEY
      extra_headers:
        x-team: a
  - model_name: claude
    litellm_params:
      model: anthropic/claude-sonnet-4-5
      api_key: os.environ/ANTHROPIC_API_KEY
      timeout: 30
litellm_settings:
  callbacks: ["generic_api"]
  success_callback: os.environ/SUCCESS_CALLBACKS
  failure_callback: datadog
  s3_callback_params:
    s3_bucket_name: logs
  generic_logger_headers:
    x-team: a
callback_settings:
  generic_api:
    endpoint: https://logs.example.com
general_settings:
  master_key: os.environ/MASTER_KEYS
guardrails:
  - guardrail_name: bedrock-pre
    litellm_params:
      guardrail: bedrock
      mode: [pre_call, post_call]
      default_on: true
      guardrailIdentifier: gid
      guardrailVersion: "1"
      aws_region_name: os.environ/AWS_REGION_NAME
`

func TestLoad(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-openai")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant")
	t.Setenv("SUCCESS_CALLBACKS", "otel, s3")
	t.Setenv("MASTER_KEYS", "sk-1,sk-2,")
	t.Setenv("AWS_REGION_NAME", "ap-northeast-1")
	cfg, err := config.Load(write(t, full))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ModelList[0].LiteLLMParams; got.Model != "openai/gpt-4o" || got.APIKey != "sk-openai" || got.APIBase != "https://api.openai.com/v1" || got.ExtraHeaders["x-team"] != "a" {
		t.Errorf("model 0: %+v", got)
	}
	if got := cfg.ModelList[1].LiteLLMParams; got.APIKey != "sk-ant" || got.Timeout != 30 {
		t.Errorf("model 1: %+v", got)
	}
	s := cfg.LiteLLMSettings
	if !reflect.DeepEqual(s.Callbacks, config.StringList{"generic_api"}) ||
		!reflect.DeepEqual(s.SuccessCallback, config.StringList{"otel", "s3"}) ||
		!reflect.DeepEqual(s.FailureCallback, config.StringList{"datadog"}) {
		t.Errorf("callbacks: %+v", s)
	}
	if cfg.CallbackSettings["generic_api"]["endpoint"] != "https://logs.example.com" {
		t.Errorf("callback settings: %v", cfg.CallbackSettings)
	}
	if s.S3CallbackParams["s3_bucket_name"] != "logs" || s.GenericLoggerHeaders["x-team"] != "a" {
		t.Errorf("s3 / generic settings: %+v", s)
	}
	if keys := cfg.UnsupportedKeys(); len(keys) != 0 {
		t.Errorf("unsupported: %v", keys)
	}
	if !reflect.DeepEqual(cfg.MasterKeys(), []string{"sk-1", "sk-2"}) {
		t.Errorf("master keys: %v", cfg.MasterKeys())
	}
	g := cfg.Guardrails[0]
	if g.GuardrailName != "bedrock-pre" || g.LiteLLMParams.Guardrail != "bedrock" || !bool(g.LiteLLMParams.DefaultOn) ||
		!reflect.DeepEqual(g.Base().Mode, guardrail.Mode{guardrail.PreCall, guardrail.PostCall}) {
		t.Errorf("guardrail: %+v", g)
	}
	params := g.LiteLLMParams.Params
	if params["guardrailIdentifier"] != "gid" || params["guardrailVersion"] != "1" || params["aws_region_name"] != "ap-northeast-1" {
		t.Errorf("guardrail params: %v", params)
	}
	for _, k := range []string{"guardrail", "mode", "default_on"} {
		if _, ok := params[k]; ok {
			t.Errorf("params keep %q", k)
		}
	}
}

func TestMasterKeyList(t *testing.T) {
	t.Setenv("K2", "sk-b")
	cfg, err := config.Load(write(t, "general_settings:\n  master_key: [sk-a, os.environ/K2]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.MasterKeys(), []string{"sk-a", "sk-b"}) {
		t.Errorf("master keys: %v", cfg.MasterKeys())
	}
}

func TestMasterKeyFromEnvFallback(t *testing.T) {
	t.Setenv("LITELLM_MASTER_KEY", "sk-x,sk-y")
	cfg, err := config.Load(write(t, "model_list: []\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.MasterKeys(), []string{"sk-x", "sk-y"}) {
		t.Errorf("master keys: %v", cfg.MasterKeys())
	}
}

func TestDatabaseURL(t *testing.T) {
	cfg, err := config.Load(write(t, "general_settings:\n  master_key: sk-1\n  database_url: sqlite://keys.db\n"))
	if err != nil || cfg.DatabaseURL() != "sqlite://keys.db" {
		t.Errorf("from the config: %v %v", cfg, err)
	}
	t.Setenv("DATABASE_URL", "postgresql://db/keys")
	cfg, err = config.Load(write(t, "general_settings:\n  master_key: sk-1\n"))
	if err != nil || cfg.DatabaseURL() != "postgresql://db/keys" {
		t.Errorf("from DATABASE_URL: %v %v", cfg, err)
	}
	// without a master key the virtual keys could not be managed
	if _, err := config.Load(write(t, "model_list: []\n")); err == nil || !strings.Contains(err.Error(), "master_key") {
		t.Errorf("database without a master key: %v", err)
	}
}

func TestCostQueue(t *testing.T) {
	const db = "general_settings:\n  master_key: sk-1\n  database_url: sqlite://keys.db\n  cost_queue:\n"
	for _, c := range []struct {
		name, queue, err string
		consumes         bool
	}{
		{name: "redis", queue: "    type: redis\n    redis_url: redis://r:6379\n", consumes: true},
		{name: "redis without a URL", queue: "    type: redis\n", err: "redis_url"},
		{name: "sqs", queue: "    type: sqs\n    queue_url: https://sqs/1/q\n    consume: false\n"},
		{name: "sqs without a queue", queue: "    type: sqs\n", err: "queue_url"},
		{name: "sns", queue: "    type: sns\n    topic_arn: arn:t\n    queue_url: https://sqs/1/q\n", consumes: true},
		{name: "sns publishing only", queue: "    type: sns\n    topic_arn: arn:t\n    consume: \"false\"\n"},
		{name: "sns consumed without a queue", queue: "    type: sns\n    topic_arn: arn:t\n", err: "queue_url"},
		{name: "kafka", queue: "    type: kafka\n    brokers: a:9092,b:9092\n    tls: true\n", consumes: true},
		{name: "kafka without brokers", queue: "    type: kafka\n", err: "brokers"},
		{name: "unknown type", queue: "    type: rabbitmq\n", err: "rabbitmq"},
		{name: "unknown key", queue: "    type: redis\n    redis_url: redis://r\n    strem: s\n", err: "strem"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg, err := config.Load(write(t, db+c.queue))
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("err = %v, want %q", err, c.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.GeneralSettings.CostQueue.Consumes(); got != c.consumes {
				t.Errorf("consumes %v", got)
			}
		})
	}
	t.Setenv("DATABASE_URL", "")
	// the queue carries the spends to the database
	if _, err := config.Load(write(t, "general_settings:\n  master_key: sk-1\n  cost_queue: {type: redis, redis_url: redis://r}\n")); err == nil || !strings.Contains(err.Error(), "database_url") {
		t.Errorf("no database: %v", err)
	}
	cfg, err := config.Load(write(t, db+"    type: kafka\n    brokers: [a:9092]\n"))
	if err != nil || !reflect.DeepEqual([]string(cfg.GeneralSettings.CostQueue.Brokers), []string{"a:9092"}) {
		t.Errorf("brokers: %v %v", cfg, err)
	}
}

func TestMissingEnvIsAnError(t *testing.T) {
	t.Parallel()
	_, err := config.Load(write(t, "general_settings:\n  master_key: os.environ/METEOR_TEST_UNSET\n"))
	if err == nil || !strings.Contains(err.Error(), "METEOR_TEST_UNSET") {
		t.Errorf("err = %v", err)
	}
}

func TestUnknownKeysAreAnError(t *testing.T) {
	t.Parallel()
	_, err := config.Load(write(t, "model_list:\n  - model_nme: x\n"))
	if err == nil {
		t.Error("a misspelt key was accepted")
	}
}

func TestGuardrailMode(t *testing.T) {
	t.Parallel()
	cfg, err := config.Parse([]byte("guardrails:\n  - guardrail_name: g\n    litellm_params: {guardrail: bedrock, mode: during_call}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.Guardrails[0].Base().Mode, guardrail.Mode{guardrail.DuringCall}) {
		t.Errorf("mode %v", cfg.Guardrails[0].Base().Mode)
	}
	// a guardrail without a mode would never run: LiteLLM requires it
	for _, bad := range []string{"mode: nope", "mode: {tags: {}}", "default_on: true", "mode: []"} {
		if _, err := config.Parse([]byte("guardrails:\n  - guardrail_name: g\n    litellm_params: {guardrail: bedrock, " + bad + "}\n")); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestPath(t *testing.T) {
	t.Setenv("CONFIG_FILE_PATH", "/from/env.yaml")
	if got := config.Path("/from/flag.yaml"); got != "/from/flag.yaml" {
		t.Errorf("flag: %q", got)
	}
	if got := config.Path(""); got != "/from/env.yaml" {
		t.Errorf("env: %q", got)
	}
}

func TestDeployment(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "k")
	t.Setenv("ANTHROPIC_API_KEY", "k")
	t.Setenv("SUCCESS_CALLBACKS", "")
	t.Setenv("MASTER_KEYS", "sk-1")
	t.Setenv("AWS_REGION_NAME", "r")
	cfg, err := config.Load(write(t, full))
	if err != nil {
		t.Fatal(err)
	}
	ds, err := cfg.Deployments()
	if err != nil {
		t.Fatal(err)
	}
	want := llm.Deployment{ModelName: "claude", ID: "claude", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-sonnet-4-5", APIKey: "k", Timeout: 30 * time.Second}
	if len(ds) != 2 || !reflect.DeepEqual(ds[1], want) {
		t.Errorf("deployments: %+v", ds)
	}
	if ds[0].ExtraHeaders["x-team"] != "a" || ds[0].APIBase != "https://api.openai.com/v1" {
		t.Errorf("openai deployment: %+v", ds[0])
	}

	cfg, err = config.Parse([]byte("model_list:\n  - {model_name: a, litellm_params: {model: vertex_ai/gemini}}\n  - {model_name: b, litellm_params: {model: openai/x}, model_info: {id: dep-b}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	ds, err = cfg.Deployments()
	if err == nil || !strings.Contains(err.Error(), "vertex_ai/gemini") || len(ds) != 1 || ds[0].ID != "dep-b" {
		t.Errorf("deployments %+v, err %v", ds, err)
	}
}

// A deployment's base_model (model_info's, else litellm_params') and model_info's
// supports_assistant_prefill say what model it serves, as LiteLLM reads them; the whole model_info, and
// the settings' reasoning_effort_rounding, what its model takes.
func TestDeploymentModelInfo(t *testing.T) {
	t.Parallel()
	cfg, err := config.Parse([]byte(`model_list:
  - {model_name: a, litellm_params: {model: openai/x, api_key: k, base_model: claude-p}, model_info: {base_model: claude-i, supports_assistant_prefill: false}}
  - {model_name: b, litellm_params: {model: openai/y, api_key: k, base_model: claude-p}}
  - {model_name: c, litellm_params: {model: openai/z, api_key: k}}
litellm_settings: {reasoning_effort_rounding: down}
`))
	if err != nil {
		t.Fatal(err)
	}
	ds, err := cfg.Deployments()
	if err != nil {
		t.Fatal(err)
	}
	if ds[0].BaseModel != "claude-i" || ds[0].AssistantPrefill == nil || *ds[0].AssistantPrefill ||
		ds[1].BaseModel != "claude-p" || ds[1].AssistantPrefill != nil || ds[2].BaseModel != "" {
		t.Errorf("deployments %+v", ds)
	}
	if ds[0].Info["base_model"] != "claude-i" || ds[0].Info["supports_assistant_prefill"] != false || ds[0].EffortRounding != "down" || len(ds[2].Info) != 0 {
		t.Errorf("model_info %v, rounding %q", ds[0].Info, ds[0].EffortRounding)
	}
	if keys := cfg.UnsupportedKeys(); len(keys) != 0 {
		t.Errorf("unsupported keys: %v", keys)
	}
}

// The example in the repository root stays a valid config.
func TestExampleConfig(t *testing.T) {
	for _, k := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "AZURE_API_KEY", "TYPESAFE_API_KEY", "MASTER_KEYS", "S3_LOG_BUCKET", "AUDIT_ENDPOINT", "AUDIT_AUTHORIZATION", "BEDROCK_GUARDRAIL_ID"} {
		t.Setenv(k, "x")
	}
	cfg, err := config.Load("../../../config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if keys := cfg.UnsupportedKeys(); len(keys) != 0 {
		t.Errorf("unsupported keys: %v", keys)
	}
	if _, err := cfg.Deployments(); err != nil {
		t.Error(err)
	}
	if s, err := cfg.Router(); err != nil || s.Fallbacks.Empty() {
		t.Errorf("router settings %+v: %v", s, err)
	}
}

// A Bedrock deployment takes LiteLLM's aws_* parameters; its api_key is a Bedrock API key.
func TestBedrockDeployment(t *testing.T) {
	t.Setenv("BEDROCK_SECRET", "s3cret")
	cfg, err := config.Parse([]byte(`model_list:
  - model_name: claude
    litellm_params:
      model: bedrock/us.anthropic.claude-sonnet-4-5-20250929-v1:0
      aws_region_name: us-east-1
      aws_access_key_id: AKIA0
      aws_secret_access_key: os.environ/BEDROCK_SECRET
      aws_session_token: tok
      aws_profile_name: dev
      aws_role_name: arn:aws:iam::123456789012:role/r
      aws_session_name: s
      aws_external_id: ext
      aws_bedrock_runtime_endpoint: http://127.0.0.1:4566
  - model_name: bedrock-key
    litellm_params: {model: bedrock/anthropic.claude-3-haiku-20240307-v1:0, api_key: bedrock-api-key}
`))
	if err != nil {
		t.Fatal(err)
	}
	ds, err := cfg.Deployments()
	if err != nil {
		t.Fatal(err)
	}
	want := llm.AWS{Region: "us-east-1", AccessKeyID: "AKIA0", SecretAccessKey: "s3cret", SessionToken: "tok", ProfileName: "dev",
		RoleName: "arn:aws:iam::123456789012:role/r", SessionName: "s", ExternalID: "ext", RuntimeEndpoint: "http://127.0.0.1:4566"}
	if len(ds) != 2 || ds[0].Provider != llm.ProviderBedrock || ds[0].UpstreamModel != "us.anthropic.claude-sonnet-4-5-20250929-v1:0" || !reflect.DeepEqual(ds[0].AWS, want) {
		t.Errorf("deployments: %+v", ds)
	}
	if ds[1].APIKey != "bedrock-api-key" || ds[1].AWS != (llm.AWS{}) {
		t.Errorf("deployment with an API key: %+v", ds[1])
	}
	if keys := cfg.UnsupportedKeys(); len(keys) != 0 {
		t.Errorf("unsupported keys: %v", keys)
	}
}

// An Azure deployment takes LiteLLM's Azure parameters, its environment variables filling those it
// leaves unset.
func TestAzureDeployment(t *testing.T) {
	for _, k := range []string{"AZURE_API_BASE", "AZURE_OPENAI_API_KEY", "AZURE_API_KEY", "AZURE_AD_TOKEN", "AZURE_TENANT_ID",
		"AZURE_CLIENT_ID", "AZURE_CLIENT_SECRET", "AZURE_SCOPE", "AZURE_API_VERSION"} {
		t.Setenv(k, "")
	}
	t.Setenv("AZURE_API_BASE", "https://env.openai.azure.com")
	t.Setenv("AZURE_API_KEY", "env-key")
	t.Setenv("AZURE_TENANT_ID", "env-tenant")
	t.Setenv("AZURE_API_VERSION", "2024-10-21")
	cfg, err := config.Parse([]byte(`litellm_settings:
  enable_azure_ad_token_refresh: true
model_list:
  - model_name: gpt-az
    litellm_params:
      model: azure/my-gpt-5
      api_base: https://res.openai.azure.com
      api_key: sk-az
      api_version: 2025-04-01-preview
      responses_api_version: preview
      messages_api: responses
  - model_name: gpt-env
    litellm_params: {model: azure/responses/dep}
  - model_name: gpt-sp
    litellm_params:
      model: azure/dep
      client_id: app
      client_secret: shh
      azure_scope: api://x/.default
      azure_ad_token: ey-static
`))
	if err != nil {
		t.Fatal(err)
	}
	ds, err := cfg.Deployments()
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 3 {
		t.Fatalf("deployments: %+v", ds)
	}
	if d := ds[0]; d.Provider != llm.ProviderAzure || d.UpstreamModel != "my-gpt-5" || d.APIBase != "https://res.openai.azure.com" ||
		d.APIKey != "sk-az" || d.Azure != (llm.Azure{APIVersion: "2025-04-01-preview", EnvAPIVersion: "2024-10-21", ResponsesAPIVersion: "preview",
		TenantID: "env-tenant", TokenRefresh: true, MessagesAPI: llm.AzureMessagesResponses}) {
		t.Errorf("deployment: %+v", d)
	}
	if d := ds[1]; d.APIBase != "https://env.openai.azure.com" || d.APIKey != "env-key" || d.UpstreamModel != "responses/dep" {
		t.Errorf("deployment from the environment: %+v", d)
	}
	if d := ds[2]; d.APIKey != "env-key" || d.Azure != (llm.Azure{ADToken: "ey-static", TenantID: "env-tenant", ClientID: "app", ClientSecret: "shh",
		Scope: "api://x/.default", TokenRefresh: true, EnvAPIVersion: "2024-10-21"}) {
		t.Errorf("service principal: %+v", d)
	}
	if keys := cfg.UnsupportedKeys(); len(keys) != 0 {
		t.Errorf("unsupported keys: %v", keys)
	}

	// AZURE_OPENAI_API_KEY comes before AZURE_API_KEY
	t.Setenv("AZURE_OPENAI_API_KEY", "openai-key")
	if ds, _ = cfg.Deployments(); ds[1].APIKey != "openai-key" {
		t.Errorf("key %q, want AZURE_OPENAI_API_KEY's", ds[1].APIKey)
	}
}

// An azure/ model of Cohere's or Mistral's is called through OpenAI's provider, with none of Azure's settings.
func TestAzureModelsThroughOpenAI(t *testing.T) {
	t.Setenv("AZURE_API_BASE", "https://env.openai.azure.com")
	cfg, err := config.Parse([]byte(`model_list:
  - {model_name: a, litellm_params: {model: azure/mistral-large-latest, api_base: https://r.example/v1, api_key: k, api_version: v, tenant_id: t}}
  - {model_name: b, litellm_params: {model: azure/command-a-03-2025, api_base: https://r.example/v1, api_key: k}}
  - {model_name: c, litellm_params: {model: azure/Mistral-Large-Latest}}
  - {model_name: d, litellm_params: {model: openai/mistral-large-latest}}
`))
	if err != nil {
		t.Fatal(err)
	}
	ds, err := cfg.Deployments()
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []struct {
		provider        llm.Provider
		upstream, model string
	}{
		{llm.ProviderOpenAI, "azure/mistral-large-latest", "azure/mistral-large-latest"},
		{llm.ProviderOpenAI, "azure/command-a-03-2025", "azure/command-a-03-2025"},
		{llm.ProviderAzure, "Mistral-Large-Latest", "azure/Mistral-Large-Latest"},
		{llm.ProviderOpenAI, "mistral-large-latest", "openai/mistral-large-latest"},
	} {
		if d := ds[i]; d.Provider != want.provider || d.UpstreamModel != want.upstream || d.Model() != want.model {
			t.Errorf("%s: %s %q %q, want %v", d.ModelName, d.Provider, d.UpstreamModel, d.Model(), want)
		}
	}
	if d := ds[0]; d.APIBase != "https://r.example/v1" || d.APIKey != "k" || d.Azure != (llm.Azure{}) {
		t.Errorf("base %q, key %q, Azure %+v", d.APIBase, d.APIKey, d.Azure)
	}
}

func TestAzureDeploymentErrors(t *testing.T) {
	t.Setenv("AZURE_API_BASE", "")
	for _, c := range []struct{ params, want string }{
		{`{model: azure/dep}`, "needs api_base"},
		{`{model: azure/dep, api_base: https://r.openai.azure.com, azure_ad_token: oidc/github/x, client_id: c, tenant_id: t}`, "oidc/"},
		{`{model: azure/dep, api_base: https://r.openai.azure.com, azure_username: u, azure_password: p, client_id: c}`, "password"},
		{`{model: azure/dep, api_base: https://r.openai.azure.com, messages_api: chat}`, "not chat_completions or responses"},
		{`{model: openai/gpt-5, messages_api: responses}`, "azure/ deployments only"},
		{`{model: azure/mistral-large-latest, api_key: k}`, "needs an api_base"},
		{`{model: azure/command-a-03-2025, api_base: https://r.services.ai.azure.com/openai/v1, azure_ad_token: t}`, "an api_key of its own"},
	} {
		cfg, err := config.Parse([]byte("model_list:\n  - model_name: m\n    litellm_params: " + c.params + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cfg.Deployments(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want one about %q", c.params, err, c.want)
		}
	}
}

// TestTimeouts: a deployment without a timeout gets LiteLLM's: litellm_settings.request_timeout, else
// REQUEST_TIMEOUT, else 600 seconds (the completion timeout LiteLLM falls back to). stream_timeout
// is a stream's.
func TestTimeouts(t *testing.T) {
	const models = "model_list:\n" +
		"  - {model_name: a, litellm_params: {model: openai/x}}\n" +
		"  - {model_name: b, litellm_params: {model: openai/x, timeout: 30, stream_timeout: 5}}\n"
	for _, tt := range []struct {
		name, env, settings string
		want                time.Duration
	}{
		{"default", "", "", 600 * time.Second},
		{"env", "120", "", 120 * time.Second},
		{"settings", "120", "litellm_settings: {request_timeout: 45}\n", 45 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("REQUEST_TIMEOUT", tt.env)
			cfg, err := config.Parse([]byte(models + tt.settings))
			if err != nil {
				t.Fatal(err)
			}
			ds, err := cfg.Deployments()
			if err != nil {
				t.Fatal(err)
			}
			if ds[0].Timeout != tt.want || ds[0].StreamTimeout != 0 {
				t.Errorf("without a timeout: %s, stream %s", ds[0].Timeout, ds[0].StreamTimeout)
			}
			if ds[1].Timeout != 30*time.Second || ds[1].StreamTimeout != 5*time.Second {
				t.Errorf("with timeouts: %s, stream %s", ds[1].Timeout, ds[1].StreamTimeout)
			}
		})
	}
}

func TestAllowedOpenAIParamsConfig(t *testing.T) {
	cfg, err := config.Parse([]byte("model_list:\n" +
		"  - {model_name: a, litellm_params: {model: openai/x}}\n" +
		"  - {model_name: b, litellm_params: {model: openai/x, allowed_openai_params: [seed]}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	ds, err := cfg.Deployments()
	if err != nil {
		t.Fatal(err)
	}
	if ds[0].AllowedOpenAIParams != nil || !reflect.DeepEqual(ds[1].AllowedOpenAIParams, []any{"seed"}) {
		t.Errorf("AllowedOpenAIParams = %v, %v", ds[0].AllowedOpenAIParams, ds[1].AllowedOpenAIParams)
	}
}

func TestDropParamsConfig(t *testing.T) {
	const models = "model_list:\n" +
		"  - {model_name: a, litellm_params: {model: openai/x}}\n" +
		"  - {model_name: b, litellm_params: {model: openai/x, drop_params: true}}\n"
	for _, tt := range []struct {
		name, env, settings string
		want                [2]llm.DropParams
	}{
		{"default", "", "", [2]llm.DropParams{{}, {Default: true}}},
		{"env", "true", "", [2]llm.DropParams{{Always: true}, {Always: true, Default: true}}},
		{"settings", "", "litellm_settings: {drop_params: \"yes\"}\n", [2]llm.DropParams{{Always: true}, {Always: true, Default: true}}},
		{"settings off", "true", "litellm_settings: {drop_params: false}\n",
			[2]llm.DropParams{{NoAgentDefault: true}, {NoAgentDefault: true, Default: true}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("LITELLM_DROP_PARAMS", tt.env)
			cfg, err := config.Parse([]byte(models + tt.settings))
			if err != nil {
				t.Fatal(err)
			}
			ds, err := cfg.Deployments()
			if err != nil {
				t.Fatal(err)
			}
			if got := [2]llm.DropParams{ds[0].DropParams, ds[1].DropParams}; got != tt.want {
				t.Errorf("DropParams = %+v, want %+v", got, tt.want)
			}
		})
	}
	for _, bad := range []struct{ env, yaml string }{
		{"maybe", models},
		{"", models + "litellm_settings: {drop_params: maybe}\n"},
		{"", "model_list:\n  - {model_name: a, litellm_params: {model: openai/x, drop_params: 2}}\n"},
	} {
		t.Setenv("LITELLM_DROP_PARAMS", bad.env)
		cfg, err := config.Parse([]byte(bad.yaml))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cfg.Deployments(); err == nil || !strings.Contains(err.Error(), "drop_params") && !strings.Contains(err.Error(), "LITELLM_DROP_PARAMS") {
			t.Errorf("env %q, config %q: error %v, want one naming the setting", bad.env, bad.yaml, err)
		}
	}
}

// TestProviderKeyFromEnv: a deployment without api_key takes its provider's key from the
// environment, as LiteLLM's (OPENAI_API_KEY, ANTHROPIC_API_KEY); a key in the configuration wins,
// and a blank one counts as unset.
func TestProviderKeyFromEnv(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-env-openai")
	t.Setenv("ANTHROPIC_API_KEY", " sk-env-anthropic ")
	cfg, err := config.Parse([]byte("model_list:\n" +
		"  - {model_name: a, litellm_params: {model: openai/x}}\n" +
		"  - {model_name: b, litellm_params: {model: anthropic/x}}\n" +
		"  - {model_name: c, litellm_params: {model: openai/x, api_key: sk-config}}\n" +
		"  - {model_name: d, litellm_params: {model: anthropic/x, api_key: \"  \"}}\n" +
		"  - {model_name: e, litellm_params: {model: bedrock/x}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	ds, err := cfg.Deployments()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"sk-env-openai", "sk-env-anthropic", "sk-config", "sk-env-anthropic", ""}
	for i, d := range ds {
		if d.APIKey != want[i] {
			t.Errorf("%s: api key %q, want %q", d.ModelName, d.APIKey, want[i])
		}
	}
}

// A TypeSafe deployment takes its key and base from TYPESAFE_API_KEY and TYPESAFE_API_BASE when it
// sets none, and the model_info flags System One reads (a flag that is no boolean is unset).
func TestTypeSafeDeployment(t *testing.T) {
	t.Setenv("TYPESAFE_API_KEY", "ts-env")
	t.Setenv("TYPESAFE_API_BASE", "https://ts.internal/v1")
	cfg, err := config.Parse([]byte("model_list:\n" +
		"  - {model_name: a, litellm_params: {model: typesafe/jev-latest}, model_info: {mode: evaluation, supports_box_questions: false, supports_audio_input: \"true\"}}\n" +
		"  - {model_name: b, litellm_params: {model: typesafe/jev-1.13.0, api_key: ts-config, api_base: \"http://h\"}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	ds, err := cfg.Deployments()
	if err != nil {
		t.Fatal(err)
	}
	a, b := ds[0], ds[1]
	if a.Provider != llm.ProviderTypeSafe || a.UpstreamModel != "jev-latest" || a.APIKey != "ts-env" || a.APIBase != "https://ts.internal/v1" {
		t.Errorf("a: %+v", a)
	}
	if b.APIKey != "ts-config" || b.APIBase != "http://h" || b.UpstreamModel != "jev-1.13.0" {
		t.Errorf("b: %+v", b)
	}
	info := a.ModelInfo
	if info.Mode == nil || *info.Mode != "evaluation" || info.SupportsBoxQuestions == nil || *info.SupportsBoxQuestions ||
		info.SupportsAudioInput != nil || info.SupportsVideoInput != nil {
		t.Errorf("model_info: %+v", info)
	}
}

// A LocalJev deployment names a model group of chat deployments, and takes LocalJev's settings.
func TestLocalJevDeployment(t *testing.T) {
	cfg, err := config.Parse([]byte(`model_list:
  - {model_name: gpt-mini, litellm_params: {model: openai/gpt-4o-mini, api_key: sk}}
  - model_name: jev-latest
    litellm_params:
      model: localjev/gpt-mini
      localjev:
        malformed_retries: 0
        max_output_tokens: 1024
        temperature: 0.5
        questions_per_call: 8
        outcomes_per_call: 64
        seed: true
        chat_template_kwargs: {enable_thinking: false}
`))
	if err != nil {
		t.Fatal(err)
	}
	ds, err := cfg.Deployments()
	if err != nil {
		t.Fatal(err)
	}
	d := ds[1]
	lj := d.LocalJev
	if d.Provider != llm.ProviderLocalJev || d.UpstreamModel != "gpt-mini" || *lj.MalformedRetries != 0 || *lj.MaxTokens != 1024 ||
		*lj.Temperature != 0.5 || *lj.QuestionsPerCall != 8 || *lj.OutcomesPerCall != 64 || !lj.Seed ||
		string(lj.ChatTemplateKwargs) != `{"enable_thinking":false}` {
		t.Errorf("deployment %+v, localjev %+v", d, lj)
	}
	for name, src := range map[string]string{
		"unknown group":   "  - {model_name: j, litellm_params: {model: localjev/nope}}\n",
		"typesafe group":  "  - {model_name: ts, litellm_params: {model: typesafe/jev-latest, api_key: k}}\n  - {model_name: j, litellm_params: {model: localjev/ts}}\n",
		"localjev group":  "  - {model_name: a, litellm_params: {model: openai/x, api_key: k}}\n  - {model_name: j1, litellm_params: {model: localjev/a}}\n  - {model_name: j2, litellm_params: {model: localjev/j1}}\n",
		"not localjev":    "  - {model_name: a, litellm_params: {model: openai/x, api_key: k, localjev: {seed: true}}}\n",
		"zero per call":   "  - {model_name: a, litellm_params: {model: openai/x, api_key: k}}\n  - {model_name: j, litellm_params: {model: localjev/a, localjev: {questions_per_call: 0}}}\n",
		"temperature":     "  - {model_name: a, litellm_params: {model: openai/x, api_key: k}}\n  - {model_name: j, litellm_params: {model: localjev/a, localjev: {temperature: 3}}}\n",
		"unknown setting": "  - {model_name: a, litellm_params: {model: openai/x, api_key: k}}\n  - {model_name: j, litellm_params: {model: localjev/a, localjev: {max_inflight: 3}}}\n",
		// Bedrock's Invoke API answers no Chat Completions
		"no chat": "  - {model_name: b, litellm_params: {model: bedrock/invoke/anthropic.claude-3-haiku-20240307-v1:0, aws_region_name: us-east-1}}\n" +
			"  - {model_name: j, litellm_params: {model: localjev/b}}\n",
	} {
		cfg, err := config.Parse([]byte("model_list:\n" + src))
		if err == nil {
			_, err = cfg.Deployments()
		}
		if err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// Converse does
	cfg, err = config.Parse([]byte("model_list:\n" +
		"  - {model_name: b, litellm_params: {model: bedrock/converse/anthropic.claude-3-haiku-20240307-v1:0, aws_region_name: us-east-1}}\n" +
		"  - {model_name: j, litellm_params: {model: localjev/b}}\n"))
	if err == nil {
		_, err = cfg.Deployments()
	}
	if err != nil {
		t.Errorf("a Converse model group: %v", err)
	}
}

// TestEmptyMasterKeyIsAnError: a master key that is written but holds no key would let every caller
// in; it is refused instead of read as "no master key".
func TestEmptyMasterKeyIsAnError(t *testing.T) {
	t.Setenv("METEOR_TEST_EMPTY", "")
	for _, src := range []string{
		"general_settings:\n  master_key: os.environ/METEOR_TEST_EMPTY\n",
		"general_settings:\n  master_key: \" , \"\n",
		"general_settings:\n  master_key: []\n",
	} {
		if _, err := config.Parse([]byte(src)); err == nil || !strings.Contains(err.Error(), "master_key") {
			t.Errorf("%q: err = %v", src, err)
		}
	}
	for _, blank := range []string{"", " "} {
		t.Setenv("LITELLM_MASTER_KEY", blank)
		if _, err := config.Parse([]byte("model_list: []\n")); err == nil || !strings.Contains(err.Error(), "LITELLM_MASTER_KEY") {
			t.Errorf("LITELLM_MASTER_KEY %q: err = %v", blank, err)
		}
	}
	// null is no master key, as leaving it out
	_ = os.Unsetenv("LITELLM_MASTER_KEY")
	if cfg, err := config.Parse([]byte("general_settings:\n  master_key: null\n")); err != nil || len(cfg.MasterKeys()) != 0 {
		t.Errorf("null: %v %v", cfg, err)
	}
}

// TestAccessSettingsAreAnError: a LiteLLM setting that restricts who gets in cannot be left to a
// warning: ignoring it would let in callers it is meant to keep out.
func TestAccessSettingsAreAnError(t *testing.T) {
	t.Parallel()
	for _, setting := range []string{"allowed_ips: [10.0.0.1]", "custom_auth: my.auth", "enable_jwt_auth: true",
		"litellm_jwtauth: {admin_jwt_scope: x}", "enable_oauth2_auth: true", "allowed_routes: [/v1/messages]",
		"admin_only_routes: [/key/generate]", "role_permissions: [{role: x}]"} {
		_, err := config.Parse([]byte("general_settings:\n  master_key: sk-1\n  " + setting + "\n"))
		name, _, _ := strings.Cut(setting, ":")
		if err == nil || !strings.Contains(err.Error(), "general_settings."+name) {
			t.Errorf("%s: err = %v", setting, err)
		}
	}
	// off is the same as left out
	if _, err := config.Parse([]byte("general_settings:\n  enable_jwt_auth: false\n  allowed_ips: null\n")); err != nil {
		t.Errorf("off: %v", err)
	}
}

// TestEnvInTypedFields: os.environ/NAME works where a number or a flag is expected, and only values
// are replaced (a mapping key that looks like one is a key).
func TestEnvInTypedFields(t *testing.T) {
	t.Setenv("METEOR_TEST_TIMEOUT", "30")
	t.Setenv("METEOR_TEST_ON", "true")
	t.Setenv("METEOR_TEST_HEADER", "replaced")
	cfg, err := config.Parse([]byte(`model_list:
  - model_name: a
    litellm_params:
      model: openai/x
      timeout: os.environ/METEOR_TEST_TIMEOUT
      stream_timeout: os.environ/METEOR_TEST_TIMEOUT
      extra_headers: {"os.environ/METEOR_TEST_HEADER": os.environ/METEOR_TEST_HEADER}
litellm_settings:
  request_timeout: os.environ/METEOR_TEST_TIMEOUT
guardrails:
  - guardrail_name: g
    litellm_params: {guardrail: bedrock, mode: pre_call, default_on: os.environ/METEOR_TEST_ON, mask_request_content: os.environ/METEOR_TEST_ON, mask_response_content: "false"}
`))
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.ModelList[0].LiteLLMParams
	if p.Timeout != 30 || p.StreamTimeout != 30 || cfg.LiteLLMSettings.RequestTimeout != 30 {
		t.Errorf("timeouts %v %v %v", p.Timeout, p.StreamTimeout, cfg.LiteLLMSettings.RequestTimeout)
	}
	if p.ExtraHeaders["os.environ/METEOR_TEST_HEADER"] != "replaced" || len(p.ExtraHeaders) != 1 {
		t.Errorf("extra headers %v", p.ExtraHeaders)
	}
	g := cfg.Guardrails[0].LiteLLMParams
	if !g.DefaultOn || !g.MaskRequestContent || g.MaskResponseContent {
		t.Errorf("flags %+v", g)
	}
	t.Setenv("METEOR_TEST_TIMEOUT", "soon")
	if _, err := config.Parse([]byte("litellm_settings:\n  request_timeout: os.environ/METEOR_TEST_TIMEOUT\n")); err == nil {
		t.Error("a timeout that is not a number was accepted")
	}
}

// A deployment's prices (of litellm_params, which win, and model_info) price its calls; they are no
// setting the proxy ignores.
func TestDeploymentPrices(t *testing.T) {
	t.Parallel()
	cfg, err := config.Parse([]byte(`model_list:
  - {model_name: a, litellm_params: {model: openai/x, api_key: k, input_cost_per_token: 0.5, output_cost_per_token: "1e-6"}, model_info: {input_cost_per_token: 9, cache_read_input_token_cost: 0.1, id: a1}}
  - {model_name: b, litellm_params: {model: openai/y, api_key: k}}
general_settings:
  cost_keys_header: X-Cost-Keys
  cost_header_prefix: X-Cost-
`))
	if err != nil {
		t.Fatal(err)
	}
	ds, err := cfg.Deployments()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"input_cost_per_token": 0.5, "output_cost_per_token": "1e-6", "cache_read_input_token_cost": 0.1}
	if !reflect.DeepEqual(ds[0].Prices, want) || ds[1].Prices != nil {
		t.Errorf("prices %v, %v", ds[0].Prices, ds[1].Prices)
	}
	if keys := cfg.UnsupportedKeys(); len(keys) != 0 {
		t.Errorf("unsupported keys: %v", keys)
	}
	if h := cfg.SpendHeaders(); h.Keys != "x-cost-keys" || h.Prefix != "x-cost-" {
		t.Errorf("headers %+v", h)
	}
	if h := (&config.Config{}).SpendHeaders(); h.Keys != "x-meteor-cost-keys" || h.Prefix != "x-meteor-cost-" {
		t.Errorf("default headers %+v", h)
	}
}

// general_settings.cost_map lays rows over the bundled cost map: written in the config, or in a file
// (JSON, or YAML by its name).
func TestCostMap(t *testing.T) {
	t.Parallel()
	priced := func(t *testing.T, cfg *config.Config, model string) float64 {
		t.Helper()
		p, ok := cost.Pricer{Map: cfg.CostMap()}.Price(cost.Record{API: cost.ResponsesAPI, Provider: "openai", Models: []string{model},
			Response: map[string]any{"model": model, "usage": map[string]any{"input_tokens": 1000, "output_tokens": 0}}})
		if !ok {
			t.Fatalf("%s is not priced", model)
		}
		return p.Cost
	}
	dir := t.TempDir()
	rows := `{"gpt-4o": {"input_cost_per_token": 0.000001}, "my-model": {"litellm_provider": "openai", "input_cost_per_token": 0.000002}}`
	json := filepath.Join(dir, "prices.json")
	yml := filepath.Join(dir, "prices.yaml")
	if err := os.WriteFile(json, []byte(rows), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(yml, []byte("gpt-4o:\n  input_cost_per_token: 0.000001\nmy-model:\n  litellm_provider: openai\n  input_cost_per_token: 0.000002\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, setting := range map[string]string{
		"inline": "\n    gpt-4o:\n      input_cost_per_token: 0.000001\n    my-model:\n      litellm_provider: openai\n      input_cost_per_token: 0.000002",
		"json":   " " + json,
		"yaml":   " " + yml,
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := config.Parse([]byte("general_settings:\n  cost_map:" + setting + "\n"))
			if err != nil {
				t.Fatal(err)
			}
			if got := priced(t, cfg, "gpt-4o"); math.Abs(got-0.001) > 1e-12 {
				t.Errorf("gpt-4o: %v", got)
			}
			if got := priced(t, cfg, "my-model"); math.Abs(got-0.002) > 1e-12 {
				t.Errorf("my-model: %v", got)
			}
		})
	}

	// without it, the bundled map
	cfg, err := config.Parse([]byte("general_settings: {}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CostMap() != cost.Default() {
		t.Error("not the bundled cost map")
	}
	for setting, want := range map[string]string{
		" " + filepath.Join(dir, "none.json"):             "no such file",
		"\n    new-model:\n      input_cost_per_token: 1": "needs litellm_provider",
		" [1]":            "a file's path or rows by model",
		"\n    gpt-4o: 1": "reading the model cost map",
	} {
		if _, err := config.Parse([]byte("general_settings:\n  cost_map:" + setting + "\n")); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("cost_map:%s: %v, want %q", setting, err, want)
		}
	}
}

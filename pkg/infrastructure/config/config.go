// Package config loads the proxy's config.yaml, a subset of LiteLLM's proxy config.
//
// Values may come from the environment as in LiteLLM: a string "os.environ/NAME" is replaced by the
// value of NAME (it is an error if NAME is not set). Fields that hold a list (StringList) also take a
// single string of comma-separated values, so a list can be set from one environment variable:
//
//	general_settings:
//	  master_key: os.environ/MASTER_KEYS   # MASTER_KEYS=sk-a,sk-b
package config

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/upstream"

	"go.yaml.in/yaml/v3"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
)

// EnvConfigPath is the environment variable that names the config file when no path is given
// (LiteLLM's CONFIG_FILE_PATH).
const EnvConfigPath = "CONFIG_FILE_PATH"

// EnvMasterKey is the environment variable with the master keys when the config sets none (LiteLLM's
// LITELLM_MASTER_KEY); several keys are separated by commas.
const EnvMasterKey = "LITELLM_MASTER_KEY"

// EnvDatabaseURL is the environment variable with the database of the virtual keys when the config
// sets none (LiteLLM's DATABASE_URL).
const EnvDatabaseURL = "DATABASE_URL"

// EnvRequestTimeout is the timeout, in seconds, of a deployment without one, as LiteLLM's.
const EnvRequestTimeout = "REQUEST_TIMEOUT"

// EnvModelCreatedAt is the created time /v1/models lists every model with, as LiteLLM's
// DEFAULT_MODEL_CREATED_AT_TIME.
const EnvModelCreatedAt = "DEFAULT_MODEL_CREATED_AT_TIME"

// defaultModelCreatedAt is LiteLLM's DEFAULT_MODEL_CREATED_AT_TIME default (litellm/constants.py).
const defaultModelCreatedAt = 1677610602

// EnvDropParams is litellm_settings.drop_params when the configuration does not set it, as LiteLLM's.
const EnvDropParams = "LITELLM_DROP_PARAMS"

const envPrefix = "os.environ/"

// Config is the proxy's configuration.
type Config struct {
	// costMap is the model cost map of general_settings.cost_map, read by Parse; nil for the bundled
	costMap *cost.Map
	// requestTimeout is litellm_settings.request_timeout as written, nil when it is not
	requestTimeoutNode *yaml.Node
	// permitUnsafeMasterKey is the setting that starts the server without a safe master key.
	permitUnsafeMasterKey bool

	ModelList       []ModelEntry     `yaml:"model_list"`
	LiteLLMSettings LiteLLMSettings  `yaml:"litellm_settings"`
	GeneralSettings GeneralSettings  `yaml:"general_settings"`
	RouterSettings  RouterSettings   `yaml:"router_settings"`
	Guardrails      []GuardrailEntry `yaml:"guardrails"`
	// CallbackSettings are the settings of each callback, by name (a top-level section, as in
	// LiteLLM). An entry with `callback_type: generic_api` defines a generic_api callback under its
	// own name.
	CallbackSettings map[string]map[string]any `yaml:"callback_settings"`
	// Unsupported holds the top-level sections of a LiteLLM config this proxy does not read.
	Unsupported map[string]any `yaml:",inline"`
}

// ModelEntry is one deployment of model_list.
type ModelEntry struct {
	ModelName     string         `yaml:"model_name"`
	LiteLLMParams ModelParams    `yaml:"litellm_params"`
	ModelInfo     map[string]any `yaml:"model_info"`
	// tierOrder is the order of the keys of litellm_params.complexity_router_config.tiers
	tierOrder []string
}

// ModelParams is where a deployment's requests go.
type ModelParams struct {
	// Model is "<provider>/<model>": openai/... (OpenAI-compatible, the Responses API),
	// anthropic/... (the Anthropic Messages API), bedrock/... (Amazon Bedrock) or azure/<deployment>
	// (Azure OpenAI: its Responses API, and its Chat Completions for the Messages API).
	Model string `yaml:"model"`
	// APIBase is the provider's base URL; of an Azure deployment, its resource's endpoint
	// (AZURE_API_BASE when empty).
	APIBase string `yaml:"api_base"`
	// APIKey is the provider's key; of a Bedrock deployment, a Bedrock API key (sent as a bearer
	// token instead of signing the request); of an Azure one, its resource's key (sent as api-key).
	APIKey string `yaml:"api_key"`
	// the Azure settings of an Azure deployment (LiteLLM's names; see llm.Azure)
	APIVersion          string `yaml:"api_version"`
	ResponsesAPIVersion string `yaml:"responses_api_version"`
	AzureADToken        string `yaml:"azure_ad_token"`
	TenantID            string `yaml:"tenant_id"`
	ClientID            string `yaml:"client_id"`
	ClientSecret        string `yaml:"client_secret"`
	AzureScope          string `yaml:"azure_scope"`
	// MessagesAPI is the API an Azure deployment's /v1/messages calls are sent in: chat_completions
	// (the default, as LiteLLM: its Messages adapter to Azure's Chat Completions) or responses (the
	// Messages to Responses API bridge LiteLLM uses for OpenAI). meteor-llm's own setting.
	MessagesAPI string `yaml:"messages_api"`
	// AzureUsername and AzurePassword are LiteLLM's username / password sign-in to Microsoft Entra
	// ID, which this proxy refuses (Microsoft retires it: use a service principal).
	AzureUsername string `yaml:"azure_username"`
	AzurePassword string `yaml:"azure_password"`
	// the AWS settings of a Bedrock deployment (LiteLLM's names)
	AWSRegionName             string `yaml:"aws_region_name"`
	AWSAccessKeyID            string `yaml:"aws_access_key_id"`
	AWSSecretAccessKey        string `yaml:"aws_secret_access_key"`
	AWSSessionToken           string `yaml:"aws_session_token"`
	AWSProfileName            string `yaml:"aws_profile_name"`
	AWSRoleName               string `yaml:"aws_role_name"`
	AWSSessionName            string `yaml:"aws_session_name"`
	AWSExternalID             string `yaml:"aws_external_id"`
	AWSBedrockRuntimeEndpoint string `yaml:"aws_bedrock_runtime_endpoint"`
	// Timeout bounds, in seconds, the wait for the provider's answer and each read of it; when 0,
	// litellm_settings.request_timeout, REQUEST_TIMEOUT or 600.
	Timeout Number `yaml:"timeout"`
	// StreamTimeout replaces Timeout for a stream when set.
	StreamTimeout Number            `yaml:"stream_timeout"`
	ExtraHeaders  map[string]string `yaml:"extra_headers"`
	// BaseModel is the model the deployment serves, when its name does not say.
	BaseModel string `yaml:"base_model"`
	// DropParams sends calls without the parameters the provider has no equivalent for, instead of
	// refusing them, unless a call says otherwise.
	DropParams any `yaml:"drop_params"`
	// The deployment's routing (see llm.Routing): numbers, or strings holding them.
	Weight       any `yaml:"weight"`
	RPM          any `yaml:"rpm"`
	TPM          any `yaml:"tpm"`
	Order        any `yaml:"order"`
	CooldownTime any `yaml:"cooldown_time"`
	NumRetries   any `yaml:"num_retries"`
	// MaxParallelRequests bounds the deployment's calls in flight (else its rpm or tpm does).
	MaxParallelRequests any `yaml:"max_parallel_requests"`
	// LocalJev are the settings of a localjev/<model group> deployment (meteor-llm's own).
	LocalJev *LocalJevParams `yaml:"localjev"`
	// ComplexityRouterConfig and ComplexityRouterDefaultModel set up an
	// auto_router/complexity_router deployment (LiteLLM's complexity router).
	ComplexityRouterConfig       map[string]any `yaml:"complexity_router_config"`
	ComplexityRouterDefaultModel string         `yaml:"complexity_router_default_model"`
	// Unsupported holds the LiteLLM parameters this proxy does not use.
	Unsupported map[string]any `yaml:",inline"`
}

// LocalJevParams are how a LocalJev deployment asks its model group, LocalJev's settings by its
// environment variables' names: unset for LocalJev's defaults.
type LocalJevParams struct {
	MalformedRetries   *int           `yaml:"malformed_retries"`
	MaxOutputTokens    *int           `yaml:"max_output_tokens"`
	Temperature        *float64       `yaml:"temperature"`
	QuestionsPerCall   *int           `yaml:"questions_per_call"`
	OutcomesPerCall    *int           `yaml:"outcomes_per_call"`
	Seed               bool           `yaml:"seed"`
	ChatTemplateKwargs map[string]any `yaml:"chat_template_kwargs"`
}

// localJev are the LocalJev settings of a deployment of p; an error for one that is out of range,
// or set on a deployment of another provider.
func (m ModelEntry) localJev(p llm.Provider) (llm.LocalJev, error) {
	lj := m.LiteLLMParams.LocalJev
	if lj == nil {
		return llm.LocalJev{}, nil
	}
	if p != llm.ProviderLocalJev {
		return llm.LocalJev{}, errors.New("localjev is a setting of localjev/ deployments only")
	}
	for name, v := range map[string]*int{"malformed_retries": lj.MalformedRetries, "max_output_tokens": lj.MaxOutputTokens,
		"questions_per_call": lj.QuestionsPerCall, "outcomes_per_call": lj.OutcomesPerCall} {
		if v != nil && (*v < 0 || *v == 0 && name != "malformed_retries") {
			return llm.LocalJev{}, fmt.Errorf("localjev.%s %d: out of range", name, *v)
		}
	}
	if t := lj.Temperature; t != nil && (*t < 0 || *t > 2) {
		return llm.LocalJev{}, fmt.Errorf("localjev.temperature %v: not between 0 and 2", *t)
	}
	out := llm.LocalJev{
		MalformedRetries: lj.MalformedRetries, MaxTokens: lj.MaxOutputTokens, Temperature: lj.Temperature,
		QuestionsPerCall: lj.QuestionsPerCall, OutcomesPerCall: lj.OutcomesPerCall, Seed: lj.Seed,
	}
	if lj.ChatTemplateKwargs != nil {
		b, err := json.Marshal(lj.ChatTemplateKwargs)
		if err != nil {
			return llm.LocalJev{}, fmt.Errorf("localjev.chat_template_kwargs: %w", err)
		}
		out.ChatTemplateKwargs = b
	}
	return out, nil
}

// checkLocalJev refuses a LocalJev deployment whose model group is not one of chat deployments:
// every one must serve Chat Completions, the calls LocalJev makes.
func checkLocalJev(ds []llm.Deployment) error {
	groups := map[string][]llm.Deployment{}
	for _, d := range ds {
		groups[d.ModelName] = append(groups[d.ModelName], d)
	}
	var errs []error
	for _, d := range ds {
		if d.Provider != llm.ProviderLocalJev {
			continue
		}
		group, ok := groups[d.UpstreamModel]
		if !ok {
			errs = append(errs, fmt.Errorf("%s: localjev/%s: no model group %q in model_list", d.ModelName, d.UpstreamModel, d.UpstreamModel))
			continue
		}
		for _, g := range group {
			if g.Provider == llm.ProviderLocalJev || g.Provider == llm.ProviderTypeSafe {
				errs = append(errs, fmt.Errorf("%s: localjev/%s: the model group asked must be of chat models, not localjev or typesafe deployments", d.ModelName, d.UpstreamModel))
				break
			}
			if !g.Serves(hook.CallTypeCompletion) {
				errs = append(errs, fmt.Errorf("%s: localjev/%s: %s/%s cannot answer Chat Completions, which LocalJev asks the model group", d.ModelName, d.UpstreamModel, g.Provider, g.UpstreamModel))
				break
			}
		}
	}
	return errors.Join(errs...)
}

// LiteLLMSettings are the callbacks (litellm_settings).
type LiteLLMSettings struct {
	// Callbacks are logged on success and failure, and their hooks run.
	Callbacks       StringList `yaml:"callbacks"`
	SuccessCallback StringList `yaml:"success_callback"`
	FailureCallback StringList `yaml:"failure_callback"`
	// S3CallbackParams are the settings of the s3 / s3_v2 callback.
	S3CallbackParams map[string]any `yaml:"s3_callback_params"`
	// GenericLoggerHeaders are headers every generic_api callback sends.
	GenericLoggerHeaders map[string]string `yaml:"generic_logger_headers"`
	// RequestTimeout is the timeout, in seconds, of a deployment without one (REQUEST_TIMEOUT when 0).
	RequestTimeout Number `yaml:"request_timeout"`
	// DropParams, when true, sends every call without the parameters its provider has no equivalent
	// for; when false, coding agents' calls no longer do so by default (LITELLM_DROP_PARAMS when unset).
	DropParams any `yaml:"drop_params"`
	// EnableAzureADTokenRefresh gets the Microsoft Entra ID tokens of the Azure deployments with no
	// credential of their own from DefaultAzureCredential.
	EnableAzureADTokenRefresh Flag `yaml:"enable_azure_ad_token_refresh"`
	// The router settings LiteLLM also reads from litellm_settings; router_settings wins.
	NumRetries       *int     `yaml:"num_retries"`
	MaxFallbacks     *int     `yaml:"max_fallbacks"`
	AllowedFails     *int     `yaml:"allowed_fails"`
	Fallbacks        []any    `yaml:"fallbacks"`
	DefaultFallbacks []string `yaml:"default_fallbacks"`

	ContextWindowFallbacks []any `yaml:"context_window_fallbacks"`
	ContentPolicyFallbacks []any `yaml:"content_policy_fallbacks"`
	// CostDiscountConfig and CostMarginConfig discount and mark up the cost of a call (see
	// Config.CostAdjustments).
	CostDiscountConfig yaml.Node `yaml:"cost_discount_config"`
	CostMarginConfig   yaml.Node `yaml:"cost_margin_config"`
	// Cache turns the response cache on; CacheParams are its settings (see Config.ResponseCache).
	Cache       Flag           `yaml:"cache"`
	CacheParams map[string]any `yaml:"cache_params"`
	Unsupported map[string]any `yaml:",inline"`
}

// GeneralSettings are the proxy's settings (general_settings).
type GeneralSettings struct {
	// MasterKey is one key or several; a request must carry one of them, or a virtual key.
	MasterKey StringList `yaml:"master_key"`
	// DatabaseURL is the database of the virtual keys (sqlite://path, mysql://..., postgresql://...);
	// DATABASE_URL when empty. Without one only master keys authenticate.
	DatabaseURL string `yaml:"database_url"`
	// CostKeysHeader names the header a client lists its cost keys in (x-meteor-cost-keys when
	// empty); CostHeaderPrefix starts the header of each key's value (x-meteor-cost-). meteor-llm's
	// own settings: see pkg/domain/spend.
	CostKeysHeader   string `yaml:"cost_keys_header"`
	CostHeaderPrefix string `yaml:"cost_header_prefix"`
	// CostQueue is the queue the calls' spends go through to the database; without one the proxy
	// writes them itself. meteor-llm's own setting.
	CostQueue *CostQueue `yaml:"cost_queue"`
	// CostMap lays rows over the bundled model cost map (see Config.CostMap): the path of a file of
	// them (JSON, or YAML when it is named .yaml / .yml), or the rows themselves. meteor-llm's own
	// setting.
	CostMap yaml.Node `yaml:"cost_map"`
	// CacheHitCostRatio is the part of a call's price a response cache hit is charged: 0 (LiteLLM's)
	// charges nothing, 1 the price the call would have cost. The provider is not paid for a hit
	// either way. meteor-llm's own setting.
	CacheHitCostRatio Number `yaml:"cache_hit_cost_ratio"`
	// DisableResponseIDSecurity lets every caller address every stored response, and
	// AllowUnmanagedResponseIDs address one by an id this proxy did not encrypt; EncryptionAlgorithm is
	// what the ids are encrypted with (see ResponseIDs).
	DisableResponseIDSecurity Flag `yaml:"disable_responses_id_security"`
	AllowUnmanagedResponseIDs Flag `yaml:"allow_unmanaged_response_ids"`
	EncryptionAlgorithm       any  `yaml:"encryption_algorithm"`
	// PermitUnsafeMasterKey starts the server without a safe master key (see CheckMasterKey, which
	// reads it as it is written).
	PermitUnsafeMasterKey any            `yaml:"dangerously_permit_weak_or_unset_master_key"`
	Unsupported           map[string]any `yaml:",inline"`
}

// CostQueue types.
const (
	CostQueueRedis = "redis"
	CostQueueSQS   = "sqs"
	CostQueueSNS   = "sns"
	CostQueueKafka = "kafka"
)

// CostQueueTypes are the types of cost_queue.
var CostQueueTypes = []string{CostQueueRedis, CostQueueSQS, CostQueueSNS, CostQueueKafka}

// CostQueue is the queue the spends go through (general_settings.cost_queue): the proxy publishes
// them, and the processes that consume the queue (the proxy too, unless consume is false, or
// meteor-llm cost-worker) write them to the database.
type CostQueue struct {
	// Type is one of CostQueueTypes.
	Type string `yaml:"type"`
	// Consume is whether the proxy also writes the queue's spends to the database (true when unset).
	Consume *Flag `yaml:"consume"`

	// redis: a stream read by a consumer group
	RedisURL string `yaml:"redis_url"`
	Stream   string `yaml:"stream"`

	// sqs: the queue; sns: the topic, and the SQS queue subscribed to it that is consumed
	QueueURL           string `yaml:"queue_url"`
	TopicARN           string `yaml:"topic_arn"`
	EndpointURL        string `yaml:"endpoint_url"`
	AWSRegionName      string `yaml:"aws_region_name"`
	AWSAccessKeyID     string `yaml:"aws_access_key_id"`
	AWSSecretAccessKey string `yaml:"aws_secret_access_key"`
	AWSSessionToken    string `yaml:"aws_session_token"`
	AWSProfileName     string `yaml:"aws_profile_name"`
	AWSRoleName        string `yaml:"aws_role_name"`
	AWSSessionName     string `yaml:"aws_session_name"`
	AWSExternalID      string `yaml:"aws_external_id"`

	// kafka: a topic read by a consumer group
	Brokers       StringList `yaml:"brokers"`
	Topic         string     `yaml:"topic"`
	SASLMechanism string     `yaml:"sasl_mechanism"`
	SASLUsername  string     `yaml:"sasl_username"`
	SASLPassword  string     `yaml:"sasl_password"`
	TLS           Flag       `yaml:"tls"`

	// Group is the consumer group of redis and kafka (meteor-llm when empty).
	Group string `yaml:"group"`
}

// Consumes is whether the proxy writes the queue's spends to the database.
func (q *CostQueue) Consumes() bool { return q.Consume == nil || bool(*q.Consume) }

func (q *CostQueue) validate(database string) []error {
	var errs []error
	missing := func(name string) {
		errs = append(errs, fmt.Errorf("general_settings.cost_queue: type %s needs %s", q.Type, name))
	}
	switch q.Type {
	case CostQueueRedis:
		if q.RedisURL == "" {
			missing("redis_url")
		}
	case CostQueueSQS:
		if q.QueueURL == "" {
			missing("queue_url")
		}
	case CostQueueSNS:
		if q.TopicARN == "" {
			missing("topic_arn")
		}
		if q.Consumes() && q.QueueURL == "" {
			missing("queue_url (the SQS queue subscribed to the topic), or consume: false")
		}
	case CostQueueKafka:
		if len(q.Brokers) == 0 {
			missing("brokers")
		}
	default:
		errs = append(errs, fmt.Errorf("general_settings.cost_queue.type %q: not one of %s", q.Type, strings.Join(CostQueueTypes, ", ")))
	}
	if database == "" {
		// the queue carries the spends to the database
		errs = append(errs, fmt.Errorf("general_settings.cost_queue needs a database_url (or %s)", EnvDatabaseURL))
	}
	return errs
}

// GuardrailEntry is one entry of guardrails.
type GuardrailEntry struct {
	GuardrailName string          `yaml:"guardrail_name"`
	LiteLLMParams GuardrailParams `yaml:"litellm_params"`
	GuardrailInfo map[string]any  `yaml:"guardrail_info"`
}

// GuardrailParams are the settings every guardrail has, and the provider's own (Params).
type GuardrailParams struct {
	// Guardrail is the provider (e.g. bedrock).
	Guardrail           string         `yaml:"guardrail"`
	Mode                Mode           `yaml:"mode"`
	DefaultOn           Flag           `yaml:"default_on"`
	MaskRequestContent  Flag           `yaml:"mask_request_content"`
	MaskResponseContent Flag           `yaml:"mask_response_content"`
	Params              map[string]any `yaml:",inline"`
}

// Base is the configuration every guardrail shares.
func (g GuardrailEntry) Base() guardrail.Base {
	return guardrail.Base{
		Name:                g.GuardrailName,
		Provider:            g.LiteLLMParams.Guardrail,
		Mode:                guardrail.Mode(g.LiteLLMParams.Mode),
		DefaultOn:           bool(g.LiteLLMParams.DefaultOn),
		MaskRequestContent:  bool(g.LiteLLMParams.MaskRequestContent),
		MaskResponseContent: bool(g.LiteLLMParams.MaskResponseContent),
	}
}

// Mode is a guardrail's mode, written as one event hook or a list of them.
type Mode guardrail.Mode

// UnmarshalYAML reads a string or a list of strings.
func (m *Mode) UnmarshalYAML(node *yaml.Node) error {
	var values []string
	switch node.Kind {
	case yaml.ScalarNode:
		values = []string{node.Value}
	case yaml.SequenceNode:
		if err := node.Decode(&values); err != nil {
			return err
		}
	default:
		// LiteLLM's tag-based mode ({tags, default}) is an enterprise feature and is not supported.
		return fmt.Errorf("line %d: guardrail mode must be a string or a list of strings", node.Line)
	}
	mode, err := guardrail.NewMode(values)
	if err != nil {
		return fmt.Errorf("line %d: %w", node.Line, err)
	}
	*m = Mode(mode)
	return nil
}

// Number is a number, written as one or as a string that holds one (as os.environ/NAME gives it).
type Number float64

// UnmarshalYAML reads a number, or a string holding one.
func (n *Number) UnmarshalYAML(node *yaml.Node) error {
	v, err := decodeScalar(node, "a number", func(s string) (float64, bool) {
		f, err := strconv.ParseFloat(s, 64)
		return f, err == nil
	})
	*n = Number(v)
	return err
}

// Flag is true or false, written as a boolean or as a string that holds one (as os.environ/NAME
// gives it: "true", "false", "1", "0", "yes", "no", ...).
type Flag bool

// UnmarshalYAML reads a boolean, or a string holding one.
func (f *Flag) UnmarshalYAML(node *yaml.Node) error {
	v, err := decodeScalar(node, "true or false", func(s string) (bool, bool) { return llm.ParseFlag(s) })
	*f = Flag(v)
	return err
}

// decodeScalar decodes node as a T, or reads a string node with parse (what is "a T" in its error).
func decodeScalar[T any](node *yaml.Node, what string, parse func(string) (T, bool)) (T, error) {
	var v T
	if node.Kind == yaml.ScalarNode && node.Tag == "!!str" {
		v, ok := parse(strings.TrimSpace(node.Value))
		if !ok {
			return v, fmt.Errorf("line %d: %q is not %s", node.Line, node.Value, what)
		}
		return v, nil
	}
	err := node.Decode(&v)
	return v, err
}

// StringList is a list of strings, written as a YAML list or as one comma-separated string.
type StringList []string

// UnmarshalYAML reads a list, or splits a string at commas (dropping empty items).
func (l *StringList) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.SequenceNode:
		var items []string
		if err := node.Decode(&items); err != nil {
			return err
		}
		// written, even if empty: not nil
		*l = StringList{}
		for _, it := range items {
			*l = append(*l, splitList(it)...)
		}
		return nil
	case yaml.ScalarNode:
		if node.Tag == "!!null" {
			*l = nil
			return nil
		}
		*l = append(StringList{}, splitList(node.Value)...)
		return nil
	default:
		return fmt.Errorf("line %d: want a string or a list of strings", node.Line)
	}
}

func splitList(s string) []string {
	var out []string
	for item := range strings.SplitSeq(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// Path is the config file to load: path if given, else $CONFIG_FILE_PATH (empty if neither is set).
func Path(path string) string {
	if path != "" {
		return path
	}
	return os.Getenv(EnvConfigPath)
}

// Load reads the config file at path.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	cfg, err := Parse(b)
	if err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	return cfg, nil
}

// Parse reads a config from YAML.
func Parse(b []byte) (*Config, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(b, &root); err != nil {
		return nil, err
	}
	permitUnsafe := permitsUnsafeMasterKey(&root)
	if err := resolveEnv(&root); err != nil {
		return nil, err
	}
	cfg := &Config{requestTimeoutNode: mappingValue(&root, "litellm_settings", "request_timeout")}
	if root.Kind != 0 {
		// re-encode the resolved tree so the decoder can check for unknown fields
		resolved, err := yaml.Marshal(&root)
		if err != nil {
			return nil, err
		}
		dec := yaml.NewDecoder(bytes.NewReader(resolved))
		dec.KnownFields(true)
		if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
	}
	readTierOrders(&root, cfg.ModelList)
	if cfg.GeneralSettings.MasterKey == nil {
		if v, ok := os.LookupEnv(EnvMasterKey); ok {
			if cfg.GeneralSettings.MasterKey = splitList(v); len(cfg.GeneralSettings.MasterKey) == 0 {
				// set, but no key: refused rather than read as no master key
				return nil, fmt.Errorf("%s is set but holds no key", EnvMasterKey)
			}
		}
	}
	if cfg.GeneralSettings.DatabaseURL == "" {
		cfg.GeneralSettings.DatabaseURL = os.Getenv(EnvDatabaseURL)
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	m, err := cfg.GeneralSettings.readCostMap()
	if err != nil {
		return nil, err
	}
	cfg.costMap = m
	cfg.permitUnsafeMasterKey = permitUnsafe
	return cfg, nil
}

// CostMap is the model cost map calls are priced with: the one bundled (LiteLLM's), with the rows of
// general_settings.cost_map laid over it as LiteLLM's register_model lays them (a row's fields
// replace those of the bundled row of its key, whose others are kept; a row of a new key is added,
// and must name its litellm_provider). A deployment's own prices (litellm_params / model_info) still
// come first.
func (c *Config) CostMap() *cost.Map {
	if c.costMap == nil {
		return cost.Default()
	}
	return c.costMap
}

// readCostMap reads general_settings.cost_map; nil when it is not set. A relative path is from the
// working directory.
func (g *GeneralSettings) readCostMap() (*cost.Map, error) {
	n := &g.CostMap
	var data []byte
	switch n.Kind {
	case 0:
		return nil, nil
	case yaml.ScalarNode:
		path := n.Value
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("general_settings.cost_map: %w", err)
		}
		data = b
		if ext := strings.ToLower(filepath.Ext(path)); ext == ".yaml" || ext == ".yml" {
			var v map[string]any
			if err := yaml.Unmarshal(b, &v); err != nil {
				return nil, fmt.Errorf("general_settings.cost_map %s: %w", path, err)
			}
			if data, err = json.Marshal(v); err != nil {
				return nil, fmt.Errorf("general_settings.cost_map %s: %w", path, err)
			}
		}
	case yaml.MappingNode:
		var v map[string]any
		if err := n.Decode(&v); err != nil {
			return nil, fmt.Errorf("general_settings.cost_map: %w", err)
		}
		b, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("general_settings.cost_map: %w", err)
		}
		data = b
	default:
		return nil, fmt.Errorf("general_settings.cost_map (line %d): a file's path or rows by model", n.Line)
	}
	rows, err := cost.ParseRows(data)
	if err != nil {
		return nil, fmt.Errorf("general_settings.cost_map: %w", err)
	}
	base := cost.Default()
	var errs []error
	for _, key := range slices.Sorted(maps.Keys(rows)) {
		if _, ok := rows[key]["litellm_provider"].(string); !ok && base.Row(key) == nil {
			errs = append(errs, fmt.Errorf("general_settings.cost_map: %s is no model of the bundled cost map: its row needs litellm_provider", key))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return base.With(rows), nil
}

// resolveEnv replaces every "os.environ/NAME" string with the value of NAME.
func resolveEnv(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode && n.Tag == "!!str" && strings.HasPrefix(n.Value, envPrefix) {
		name := strings.TrimPrefix(n.Value, envPrefix)
		v, ok := os.LookupEnv(name)
		if !ok {
			return fmt.Errorf("line %d: environment variable %s is not set", n.Line, name)
		}
		n.Value = v
		n.Style = yaml.DoubleQuotedStyle
	}
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 {
			// a mapping's key is a name, never a value to replace
			continue
		}
		if err := resolveEnv(c); err != nil {
			return err
		}
	}
	return nil
}

// mappingValue is the node at path in the document n, nil if there is none.
func mappingValue(n *yaml.Node, path ...string) *yaml.Node {
	if n.Kind == yaml.DocumentNode && len(n.Content) == 1 {
		n = n.Content[0]
	}
	for _, key := range path {
		if n.Kind != yaml.MappingNode {
			return nil
		}
		var next *yaml.Node
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == key {
				// the last of a repeated key, as a mapping keeps it
				next = n.Content[i+1]
			}
		}
		if next == nil {
			return nil
		}
		n = next
	}
	return n
}

// readTierOrders keeps the order of each complexity router's tiers mapping, which a Go map loses
// and LiteLLM's config (a dict, as PyYAML loads it) keeps.
func readTierOrders(root *yaml.Node, entries []ModelEntry) {
	list := mappingValue(root, "model_list")
	if list == nil || list.Kind != yaml.SequenceNode {
		return
	}
	for i, n := range list.Content {
		if i >= len(entries) {
			return
		}
		for _, key := range []string{"litellm_params", "complexity_router_config", "tiers"} {
			if n = resolveAlias(n); n != nil {
				n = mappingValue(n, key)
			}
		}
		entries[i].tierOrder = mappingKeys(resolveAlias(n))
	}
}

func resolveAlias(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

// mappingKeys are the keys of a mapping in the order PyYAML's dict keeps them: the keys a merge
// (<<) brings first (of a list of mappings, the last's first: flatten_mapping), then its own, each
// where it first appears.
func mappingKeys(n *yaml.Node) []string {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	var merged, own []string
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], resolveAlias(n.Content[i+1])
		if k.Tag != "!!merge" {
			own = append(own, k.Value)
			continue
		}
		if v.Kind == yaml.SequenceNode {
			for _, sub := range slices.Backward(v.Content) {
				merged = append(merged, mappingKeys(resolveAlias(sub))...)
			}
		} else {
			merged = append(merged, mappingKeys(v)...)
		}
	}
	var out []string
	for _, k := range append(merged, own...) {
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

// accessSettings are LiteLLM's general_settings that keep callers out. Ignoring one, as other
// unsupported settings are, would let in whom it is meant to keep out.
var accessSettings = []string{"allowed_ips", "custom_auth", "enable_jwt_auth", "litellm_jwtauth", "enable_oauth2_auth",
	"allowed_routes", "admin_only_routes", "role_permissions"}

func (c *Config) validate() error {
	var errs []error
	seen := map[string]bool{}
	for i, g := range c.Guardrails {
		switch {
		case g.GuardrailName == "":
			errs = append(errs, fmt.Errorf("guardrails[%d]: guardrail_name is required", i))
		case seen[g.GuardrailName]:
			errs = append(errs, fmt.Errorf("guardrails[%d]: guardrail %q is defined twice", i, g.GuardrailName))
		}
		seen[g.GuardrailName] = true
		if g.LiteLLMParams.Guardrail == "" {
			errs = append(errs, fmt.Errorf("guardrails[%d]: litellm_params.guardrail is required", i))
		}
		if len(g.LiteLLMParams.Mode) == 0 {
			errs = append(errs, fmt.Errorf("guardrails[%d]: litellm_params.mode is required (pre_call, during_call, post_call or logging_only)", i))
		}
	}
	for i, m := range c.ModelList {
		if m.ModelName == "" || m.LiteLLMParams.Model == "" {
			errs = append(errs, fmt.Errorf("model_list[%d]: model_name and litellm_params.model are required", i))
		}
	}
	if c.GeneralSettings.MasterKey != nil && len(c.GeneralSettings.MasterKey) == 0 {
		// written but empty (an empty environment variable, ""): refused rather than read as no master key,
		// which the settings may permit to let every caller in
		errs = append(errs, errors.New("general_settings.master_key is set but holds no key"))
	}
	for _, name := range accessSettings {
		if v, ok := c.GeneralSettings.Unsupported[name]; ok && v != nil && v != false {
			errs = append(errs, fmt.Errorf("general_settings.%s restricts who gets in, and this proxy does not support it: remove it, or run LiteLLM", name))
		}
	}
	if q := c.GeneralSettings.CostQueue; q != nil {
		errs = append(errs, q.validate(c.GeneralSettings.DatabaseURL)...)
	}
	if c.GeneralSettings.DatabaseURL != "" && len(c.GeneralSettings.MasterKey) == 0 {
		// without a master key nobody could manage the virtual keys, and where the settings let every
		// caller in they would check nothing
		errs = append(errs, fmt.Errorf("general_settings.database_url (or %s) needs a master_key (or %s)", EnvDatabaseURL, EnvMasterKey))
	}
	return errors.Join(errs...)
}

// SpendHeaders are the headers clients name the scopes of their calls' cost with.
func (c *Config) SpendHeaders() spend.Headers {
	h := spend.DefaultHeaders()
	if v := strings.TrimSpace(c.GeneralSettings.CostKeysHeader); v != "" {
		h.Keys = strings.ToLower(v)
	}
	if v := strings.TrimSpace(c.GeneralSettings.CostHeaderPrefix); v != "" {
		h.Prefix = strings.ToLower(v)
	}
	return h
}

// DatabaseURL is the database of the virtual keys, or "" for none.
func (c *Config) DatabaseURL() string {
	return c.GeneralSettings.DatabaseURL
}

// MasterKeys are the keys that authenticate a request.
func (c *Config) MasterKeys() []string {
	return slices.Clone(c.GeneralSettings.MasterKey)
}

// Deployments are the deployments of model_list. A deployment of a provider the proxy cannot
// forward to is an error.
func (c *Config) Deployments() ([]llm.Deployment, error) {
	var out []llm.Deployment
	var from []int // the model_list index of each deployment
	var errs []error
	fallback, err := c.requestTimeout()
	if err != nil {
		errs = append(errs, err)
	}
	dropParams, err := c.dropParams()
	if err != nil {
		errs = append(errs, err)
	}
	for i, m := range c.ModelList {
		provider, model, ok := strings.Cut(m.LiteLLMParams.Model, "/")
		p := llm.Provider(provider)
		if !ok || !slices.Contains(configuredProviders, p) || p == llm.ProviderAutoRouter && !strings.HasPrefix(model, "complexity_router") {
			errs = append(errs, fmt.Errorf("model_list[%d] (%s): model %q: only openai/<model>, anthropic/<model>, bedrock/<model>, azure/<deployment>, typesafe/<model>, localjev/<model group> and auto_router/complexity_router are supported", i, m.ModelName, m.LiteLLMParams.Model))
			continue
		}
		apiBase := m.LiteLLMParams.APIBase
		if p == llm.ProviderTypeSafe {
			apiBase = cmp.Or(strings.TrimSpace(apiBase), env("TYPESAFE_API_BASE"))
		}
		var az llm.Azure
		if p == llm.ProviderAzure {
			apiBase = cmp.Or(strings.TrimSpace(apiBase), env("AZURE_API_BASE"))
			az = m.LiteLLMParams.azure(bool(c.LiteLLMSettings.EnableAzureADTokenRefresh))
			if err := m.LiteLLMParams.azureErr(apiBase, az); err != nil {
				errs = append(errs, fmt.Errorf("model_list[%d] (%s): %w", i, m.ModelName, err))
			}
		} else if m.LiteLLMParams.MessagesAPI != "" {
			errs = append(errs, fmt.Errorf("model_list[%d] (%s): messages_api is a setting of azure/ deployments only", i, m.ModelName))
		}
		id, _ := m.ModelInfo["id"].(string)
		if id == "" {
			id = m.ModelName
		}
		drop := dropParams
		if v := m.LiteLLMParams.DropParams; v != nil {
			on, ok := llm.ParseFlag(v)
			if !ok {
				errs = append(errs, fmt.Errorf("model_list[%d] (%s): drop_params %v: not true or false", i, m.ModelName, v))
			}
			drop.Default = on
		}
		out = append(out, llm.Deployment{
			ModelName:     m.ModelName,
			ID:            id,
			Provider:      p,
			UpstreamModel: model,
			APIBase:       apiBase,
			APIKey:        providerKey(p, m.LiteLLMParams.APIKey),
			Timeout:       cmp.Or(seconds(m.LiteLLMParams.Timeout), fallback),
			StreamTimeout: seconds(m.LiteLLMParams.StreamTimeout),
			ExtraHeaders:  m.LiteLLMParams.ExtraHeaders,
			DropParams:    drop,
			AWS:           m.LiteLLMParams.aws(),
			Azure:         az,
		})
		infoBase, _ := m.ModelInfo["base_model"].(string)
		out[len(out)-1].BaseModel = cmp.Or(infoBase, m.LiteLLMParams.BaseModel)
		out[len(out)-1].ParamsBaseModel = m.LiteLLMParams.BaseModel
		pricingProvider, _ := m.ModelInfo["pricing_provider"].(string)
		paramsProvider, _ := m.LiteLLMParams.Unsupported["custom_llm_provider"].(string)
		out[len(out)-1].PricingProvider = cmp.Or(pricingProvider, paramsProvider)
		out[len(out)-1].ParamsProvider = paramsProvider
		out[len(out)-1].Prices = m.prices()
		if v, ok := m.ModelInfo["supports_assistant_prefill"].(bool); ok {
			out[len(out)-1].AssistantPrefill = &v
		}
		out[len(out)-1].ModelInfo = m.modelInfo()
		out[len(out)-1].ConfiguredModelInfo = m.ModelInfo
		out[len(out)-1].MaxInputTokens, out[len(out)-1].MaxOutputTokens = m.tokenLimits()
		if p == llm.ProviderAutoRouter {
			if out[len(out)-1].ComplexityRouter, err = m.complexityRouter(); err != nil {
				errs = append(errs, fmt.Errorf("model_list[%d] (%s): %w", i, m.ModelName, err))
			} else {
				out[len(out)-1].ComplexityRouter.TierOrder = m.tierOrder
			}
		}
		if out[len(out)-1].LocalJev, err = m.localJev(p); err != nil {
			errs = append(errs, fmt.Errorf("model_list[%d] (%s): %w", i, m.ModelName, err))
		}
		routing, err := m.routing()
		if err != nil {
			errs = append(errs, fmt.Errorf("model_list[%d] (%s): %w", i, m.ModelName, err))
		}
		out[len(out)-1].Routing = routing
		from = append(from, i)
	}
	uniqueIDs(c.ModelList, out, from)
	errs = append(errs, checkLocalJev(out))
	return out, errors.Join(errs...)
}

// configuredProviders are the providers a deployment's model may name.
var configuredProviders = []llm.Provider{llm.ProviderOpenAI, llm.ProviderAnthropic, llm.ProviderBedrock, llm.ProviderAzure, llm.ProviderTypeSafe, llm.ProviderLocalJev,
	llm.ProviderAutoRouter}

// providerKeyEnv is the environment variable a provider's key comes from when the deployment sets
// none, as LiteLLM's.
var providerKeyEnv = map[llm.Provider]string{
	llm.ProviderOpenAI:    "OPENAI_API_KEY",
	llm.ProviderAnthropic: "ANTHROPIC_API_KEY",
	llm.ProviderTypeSafe:  "TYPESAFE_API_KEY",
}

// providerKey is the key a deployment of p authenticates with: the configured one, else the
// provider's environment variable (an Azure deployment's AZURE_OPENAI_API_KEY, else AZURE_API_KEY,
// as LiteLLM's base_validate_azure_environment). A blank key counts as unset.
func providerKey(p llm.Provider, configured string) string {
	if key := strings.TrimSpace(configured); key != "" {
		return key
	}
	if p == llm.ProviderAzure {
		return cmp.Or(env("AZURE_OPENAI_API_KEY"), env("AZURE_API_KEY"))
	}
	if name, ok := providerKeyEnv[p]; ok {
		return env(name)
	}
	return ""
}

// env is the environment variable's value, "" when it is unset or blank.
func env(name string) string { return strings.TrimSpace(os.Getenv(name)) }

// defaultRequestTimeout is the timeout LiteLLM gives a completion when none is configured
// (COMPLETION_HTTP_FALLBACK_SECONDS).
const defaultRequestTimeout = 600 * time.Second

// ModelCreatedAt is the created time of every model /v1/models lists: the
// DEFAULT_MODEL_CREATED_AT_TIME environment variable as Python's int reads it, else LiteLLM's
// default, which an unset, blank or unparsable value leaves (its get_env_int).
func ModelCreatedAt() int64 {
	if v := os.Getenv(EnvModelCreatedAt); strings.TrimSpace(v) != "" {
		if n, ok := cost.ParseInt(v); ok {
			return int64(n)
		}
	}
	return defaultModelCreatedAt
}

// requestTimeout is the timeout of a deployment without one: litellm_settings.request_timeout, else
// the REQUEST_TIMEOUT environment variable, else LiteLLM's default.
func (c *Config) requestTimeout() (time.Duration, error) {
	if t := c.LiteLLMSettings.RequestTimeout; t > 0 {
		return seconds(t), nil
	}
	if v := strings.TrimSpace(os.Getenv(EnvRequestTimeout)); v != "" {
		t, err := strconv.ParseFloat(v, 64)
		if err != nil || t <= 0 {
			return defaultRequestTimeout, fmt.Errorf("%s=%q: not a positive number of seconds", EnvRequestTimeout, v)
		}
		return seconds(t), nil
	}
	return defaultRequestTimeout, nil
}

// dropParams is what litellm_settings.drop_params, else the LITELLM_DROP_PARAMS environment
// variable, makes of every deployment's drop_params.
func (c *Config) dropParams() (llm.DropParams, error) {
	if v := c.LiteLLMSettings.DropParams; v != nil {
		on, ok := llm.ParseFlag(v)
		if !ok {
			return llm.DropParams{}, fmt.Errorf("litellm_settings.drop_params %v: not true or false", v)
		}
		return llm.DropParams{Always: on, NoAgentDefault: !on}, nil
	}
	if v := strings.TrimSpace(os.Getenv(EnvDropParams)); v != "" {
		on, ok := llm.ParseFlag(v)
		if !ok {
			return llm.DropParams{}, fmt.Errorf("%s=%q: not true or false", EnvDropParams, v)
		}
		return llm.DropParams{Always: on}, nil
	}
	return llm.DropParams{}, nil
}

func seconds[N ~float64](s N) time.Duration {
	return time.Duration(float64(s) * float64(time.Second))
}

// modelInfo are the model_info flags a System One call reads; one that is not a boolean (a
// string) is unset.
func (m ModelEntry) modelInfo() llm.ModelInfo {
	var info llm.ModelInfo
	if v, ok := m.ModelInfo["mode"].(string); ok {
		info.Mode = &v
	}
	for key, dst := range map[string]**bool{
		"supports_box_questions": &info.SupportsBoxQuestions,
		"supports_audio_input":   &info.SupportsAudioInput,
		"supports_video_input":   &info.SupportsVideoInput,
	} {
		if v, ok := m.ModelInfo[key].(bool); ok {
			*dst = &v
		}
	}
	return info
}

// prices are the deployment's own prices: those of its model_info, and of its litellm_params, which
// win (LiteLLM registers both as the deployment's cost map row).
func (m ModelEntry) prices() map[string]any {
	var out map[string]any
	for _, from := range []map[string]any{m.ModelInfo, m.LiteLLMParams.Unsupported} {
		for k, v := range from {
			if cost.PriceField(k) && v != nil {
				if out == nil {
					out = map[string]any{}
				}
				out[k] = v
			}
		}
	}
	return out
}

func (p ModelParams) aws() llm.AWS {
	return llm.AWS{
		Region: p.AWSRegionName, AccessKeyID: p.AWSAccessKeyID, SecretAccessKey: p.AWSSecretAccessKey,
		SessionToken: p.AWSSessionToken, ProfileName: p.AWSProfileName, RoleName: p.AWSRoleName,
		SessionName: p.AWSSessionName, ExternalID: p.AWSExternalID, RuntimeEndpoint: p.AWSBedrockRuntimeEndpoint,
	}
}

// azure are the Azure settings of the deployment, its environment variables filling those it leaves
// unset, as LiteLLM's get_azure_ad_token reads them.
func (p ModelParams) azure(tokenRefresh bool) llm.Azure {
	return llm.Azure{
		APIVersion:          strings.TrimSpace(p.APIVersion),
		EnvAPIVersion:       env("AZURE_API_VERSION"),
		MessagesAPI:         llm.AzureMessagesAPI(strings.TrimSpace(p.MessagesAPI)),
		ResponsesAPIVersion: strings.TrimSpace(p.ResponsesAPIVersion),
		ADToken:             cmp.Or(strings.TrimSpace(p.AzureADToken), env("AZURE_AD_TOKEN")),
		TenantID:            cmp.Or(strings.TrimSpace(p.TenantID), env("AZURE_TENANT_ID")),
		ClientID:            cmp.Or(strings.TrimSpace(p.ClientID), env("AZURE_CLIENT_ID")),
		ClientSecret:        cmp.Or(strings.TrimSpace(p.ClientSecret), env("AZURE_CLIENT_SECRET")),
		Scope:               cmp.Or(strings.TrimSpace(p.AzureScope), env("AZURE_SCOPE")),
		TokenRefresh:        tokenRefresh,
	}
}

// azureErr is what keeps an Azure deployment from being sent: no endpoint, or a sign-in this proxy
// does not do.
func (p ModelParams) azureErr(apiBase string, az llm.Azure) error {
	switch {
	case az.MessagesAPI != "" && az.MessagesAPI != llm.AzureMessagesChat && az.MessagesAPI != llm.AzureMessagesResponses:
		return fmt.Errorf("messages_api %q: not chat_completions or responses", az.MessagesAPI)
	case apiBase == "":
		return errors.New("an azure/ deployment needs api_base (or AZURE_API_BASE): its resource's endpoint, such as https://<resource>.openai.azure.com")
	case strings.HasPrefix(az.ADToken, "oidc/"):
		return errors.New("azure_ad_token: oidc/ tokens (workload identity federation through LiteLLM's OIDC providers) are not supported; " +
			"use tenant_id / client_id / client_secret, or litellm_settings.enable_azure_ad_token_refresh with AZURE_FEDERATED_TOKEN_FILE")
	case p.AzureUsername != "" || p.AzurePassword != "":
		return errors.New("azure_username / azure_password: signing in to Microsoft Entra ID with a password is not supported; use a service principal (tenant_id / client_id / client_secret)")
	}
	return nil
}

// UnsupportedKeys lists the settings of a LiteLLM config this proxy ignores, to warn about them.
func (c *Config) UnsupportedKeys() []string {
	var out []string
	add := func(prefix string, m map[string]any) {
		for k := range m {
			out = append(out, prefix+k)
		}
	}
	add("", c.Unsupported)
	add("litellm_settings.", c.LiteLLMSettings.Unsupported)
	add("general_settings.", c.GeneralSettings.Unsupported)
	add("router_settings.", c.RouterSettings.Unsupported)
	out = append(out, c.RouterSettings.unsupportedChecks()...)
	for _, m := range c.ModelList {
		params := maps.Clone(m.LiteLLMParams.Unsupported)
		// a price is read (see ModelEntry.prices)
		maps.DeleteFunc(params, func(k string, _ any) bool { return cost.PriceField(k) })
		add("model_list["+m.ModelName+"].litellm_params.", params)
	}
	sort.Strings(out)
	return out
}

// The environment variables get_model_info reads to ask a provider's server for a model's info.
const (
	EnvOllamaAPIBase     = "OLLAMA_API_BASE"
	EnvOllamaAPIKey      = "OLLAMA_API_KEY"
	EnvLemonadeAPIBase   = "LEMONADE_API_BASE"
	EnvLemonadeAPIKey    = "LEMONADE_API_KEY"
	EnvMaxLRUCacheSize   = "DEFAULT_MAX_LRU_CACHE_SIZE"
	defaultModelInfoTime = 6000.0
)

// ModelInfoServers are what get_model_info asks the ollama and lemonade servers for a model's info
// with (see cost.ServerSettings), and the timeout of LiteLLM's module_level_client it asks them
// with: litellm_settings.request_timeout when it is a number (httpx's default when it is written
// otherwise, a string or null), else the REQUEST_TIMEOUT environment variable as get_env_float reads
// it, else DEFAULT_REQUEST_TIMEOUT_SECONDS.
func (c *Config) ModelInfoServers() (cost.ServerSettings, upstream.ModelInfoTimeout) {
	settings := cost.ServerSettings{
		OllamaAPIBase:     secretStr(EnvOllamaAPIBase),
		OllamaAPIBaseTrue: strings.ToLower(cost.PythonStrip(os.Getenv(EnvOllamaAPIBase))) == "true",
		OllamaAPIKey:      cmp.Or(os.Getenv(EnvOllamaAPIKey), secretStr(EnvOllamaAPIKey)),
		LemonadeAPIBase:   secretStr(EnvLemonadeAPIBase),
		LemonadeAPIKey:    secretStr(EnvLemonadeAPIKey),
		CacheSize:         envInt(EnvMaxLRUCacheSize, cost.DefaultCacheSize),
	}
	timeout := upstream.ModelInfoTimeoutOf(defaultModelInfoTime)
	if f, ok := envFloat(EnvRequestTimeout); ok {
		timeout = upstream.ModelInfoTimeoutOf(f)
	}
	if n := c.requestTimeoutNode; n != nil {
		switch n.ShortTag() {
		case "!!int", "!!float":
			timeout = upstream.ModelInfoTimeoutOf(float64(c.LiteLLMSettings.RequestTimeout))
		default:
			// litellm.request_timeout is not an int or a float: HTTPHandler's default
			timeout = upstream.DefaultModelInfoTimeout
		}
	}
	return settings, timeout
}

// secretStr is get_secret_str(name): the variable's value, "" when it is unset or a boolean ("true"
// or "false" in any case, which get_secret reads as a bool).
func secretStr(name string) string {
	v := os.Getenv(name)
	if l := strings.ToLower(cost.PythonStrip(v)); l == "true" || l == "false" {
		return ""
	}
	return v
}

// envInt is get_env_int(name, def): the variable as Python's int reads it, def when it is unset,
// blank or unparsable.
func envInt(name string, def int) int {
	v := cost.PythonStrip(os.Getenv(name))
	if v == "" {
		return def
	}
	n, ok := cost.PythonInt(v)
	switch {
	case !ok:
		return def
	case n.IsInt64() && n.Int64() <= math.MaxInt && n.Int64() >= math.MinInt:
		return int(n.Int64())
	case n.Sign() > 0:
		return math.MaxInt
	}
	return math.MinInt
}

// envFloat is get_env_float_or_none(name): the variable as Python's float reads it, false when it is
// unset, blank or unparsable.
func envFloat(name string) (float64, bool) {
	v := cost.PythonStrip(os.Getenv(name))
	if v == "" {
		return 0, false
	}
	return cost.PythonFloat(v)
}

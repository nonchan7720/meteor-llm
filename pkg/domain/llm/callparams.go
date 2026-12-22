package llm

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// credentialParams are the parameters that make a call one on the caller's own deployment
// (is_clientside_credential), whatever their value.
var credentialParams = []string{"api_key", "api_base", "base_url"}

// callParams are the parameters of a call that say where it goes, with which credentials and headers
// and for how long: LiteLLM lays them over the deployment's litellm_params ({**data, **kwargs}), and
// none of them is a field of the request the provider gets.
var callParams = append(slices.Clone(credentialParams),
	"api_version", "organization", "extra_headers", "headers", "timeout", "request_timeout", "stream_timeout",
	"aws_region_name", "aws_access_key_id", "aws_secret_access_key", "aws_session_token", "aws_profile_name",
	"aws_role_name", "aws_session_name", "aws_external_id", "aws_bedrock_runtime_endpoint",
	"azure_ad_token", "tenant_id", "client_id", "client_secret", "azure_scope")

// CallParams are the callParams a call sets: those of each source, the last one's laid over the
// others' (the client's body, then what a fallback overrides).
func CallParams(sources ...map[string]any) map[string]any {
	out := map[string]any{}
	for _, src := range sources {
		for _, k := range callParams {
			if v, ok := src[k]; ok {
				out[k] = v
			}
		}
	}
	return out
}

// WithoutCallParams takes the callParams out of body, a request about to be sent in api. The one kept
// is azure_ad_token on OpenAI's Chat Completions: no LiteLLM parameter but Azure's, its OpenAI chat
// call sends it as it sends any field it does not know.
func WithoutCallParams(body map[string]any, api Provider) {
	for _, k := range callParams {
		if k == "azure_ad_token" && api == ProviderOpenAIChat {
			continue
		}
		delete(body, k)
	}
}

// OwnDeployment is whether a call's parameters make it one on a deployment of the caller's own
// (LiteLLM's request-scoped deployment, see credentialParams): how it goes says nothing of the
// deployment's health.
func OwnDeployment(sources ...map[string]any) bool {
	return slices.ContainsFunc(sources, func(src map[string]any) bool {
		return slices.ContainsFunc(credentialParams, func(k string) bool {
			_, ok := src[k]
			return ok
		})
	})
}

// With is the deployment as a call of the type with params (see CallParams) uses it.
func (d Deployment) With(ct hook.CallType, params map[string]any) (Deployment, error) {
	if len(params) == 0 {
		return d, nil
	}
	var err error
	text := func(k string, dst *string) {
		v, ok := params[k]
		if !ok || err != nil {
			return
		}
		s, isText := v.(string)
		if v != nil && !isText {
			err = invalidCallParam(k, "a string")
			return
		}
		*dst = strings.TrimSpace(s)
	}
	text("api_key", &d.APIKey)
	text("api_base", &d.APIBase)
	if ct == hook.CallTypeCompletion || d.API(ct) == ProviderAzureChat {
		// completion() alone reads base_url, over api_base
		if v, ok := params["base_url"]; ok && v != nil {
			text("base_url", &d.APIBase)
		}
	}
	if d.API(ct) != ProviderAzureChat {
		text("organization", &d.Organization)
	}
	for k, dst := range map[string]*string{
		"aws_region_name": &d.AWS.Region, "aws_access_key_id": &d.AWS.AccessKeyID,
		"aws_secret_access_key": &d.AWS.SecretAccessKey, "aws_session_token": &d.AWS.SessionToken,
		"aws_profile_name": &d.AWS.ProfileName, "aws_role_name": &d.AWS.RoleName, "aws_session_name": &d.AWS.SessionName,
		"aws_external_id": &d.AWS.ExternalID, "aws_bedrock_runtime_endpoint": &d.AWS.RuntimeEndpoint,
	} {
		if d.Provider == ProviderBedrock {
			text(k, dst)
		}
	}
	for k, dst := range map[string]*string{
		"api_version": &d.Azure.APIVersion, "azure_ad_token": &d.Azure.ADToken, "tenant_id": &d.Azure.TenantID,
		"client_id": &d.Azure.ClientID, "client_secret": &d.Azure.ClientSecret, "azure_scope": &d.Azure.Scope,
	} {
		if d.Provider == ProviderAzure {
			text(k, dst)
		}
	}
	if err != nil {
		return d, err
	}
	if _, ok := params["api_key"]; ok && d.APIKey == "" {
		d.APIKey = d.EnvAPIKey
	}
	if d.ExtraHeaders, err = d.callHeaders(ct, params); err != nil {
		return d, err
	}
	for _, t := range []struct {
		names []string
		dst   *time.Duration
	}{{[]string{"timeout", "request_timeout"}, &d.Timeout}, {[]string{"stream_timeout"}, &d.StreamTimeout}} {
		for _, k := range t.names {
			seconds, err := callTimeout(k, params[k])
			if err != nil {
				return d, err
			}
			if seconds > 0 {
				*t.dst = seconds
				break
			}
		}
	}
	return d.withCredentials(ct)
}

// callHeaders are the headers a call is sent with: extra_headers (the call's in place of the
// deployment's), laid over the call's headers.
func (d Deployment) callHeaders(ct hook.CallType, params map[string]any) (map[string]string, error) {
	extra, api := d.ExtraHeaders, d.API(ct)
	if v, ok := params["extra_headers"]; ok {
		if api == ProviderAnthropic || api == ProviderBedrock {
			if err := invalidMessagesHeaders(v); err != nil {
				return nil, err
			}
		}
		var err error
		if extra, err = headerMap("extra_headers", v); err != nil {
			return nil, err
		}
	}
	given := params["headers"]
	if _, ok := given.(map[string]any); !ok && ct == hook.CallTypeResponses {
		// the Responses API's call reads none that are no object
		given = nil
	}
	headers, err := headerMap("headers", given)
	if err != nil || len(headers) == 0 {
		return extra, err
	}
	maps.DeleteFunc(headers, func(k, _ string) bool {
		for e := range extra {
			if strings.EqualFold(k, e) {
				return true
			}
		}
		return false
	})
	maps.Copy(headers, extra)
	return headers, nil
}

func headerMap(name string, v any) (map[string]string, error) {
	if v == nil {
		return nil, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, invalidCallParam(name, "an object")
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		s, ok := v.(string)
		if !ok {
			return nil, invalidCallParam(name, "an object of strings")
		}
		out[k] = s
	}
	return out, nil
}

// invalidMessagesHeaders is the refusal of extra_headers with a value that is no string, which a
// Messages call checks.
func invalidMessagesHeaders(v any) error {
	m, _ := v.(map[string]any)
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if _, ok := m[k].(string); !ok {
			return &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "BadRequestError", Refused: hook.RefusedBeforeProvider,
				Detail: fmt.Sprintf("invalid extra_headers: header %s must be a string, got %s", k, pythonType(m[k]))}
		}
	}
	return nil
}

func pythonType(v any) string {
	switch v := v.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case []any:
		return "list"
	case map[string]any:
		return "dict"
	case json.Number:
		if !strings.ContainsAny(v.String(), ".eE") {
			return "int"
		}
	}
	return "float"
}

// callTimeout is a timeout in seconds, written as a number or as a string holding one; 0 for none,
// which 0 is too.
func callTimeout(name string, v any) (time.Duration, error) {
	var s string
	switch v := v.(type) {
	case nil:
		return 0, nil
	case json.Number:
		s = v.String()
	case string:
		s = v
	case float64:
		s = strconv.FormatFloat(v, 'g', -1, 64)
	case int:
		s = strconv.Itoa(v)
	default:
		return 0, invalidCallParam(name, "a number of seconds")
	}
	seconds, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0, invalidCallParam(name, "a number of seconds")
	}
	return time.Duration(seconds * float64(time.Second)), nil
}

// invalidCallParam refuses a parameter of the wrong type. LiteLLM fails such a call with a 500 as it
// builds the provider's request, quoting the value; it is left out here, as it may be a secret.
func invalidCallParam(name, want string) error {
	return &hook.HTTPError{StatusCode: http.StatusInternalServerError, Class: "APIConnectionError",
		Refused: hook.RefusedBeforeParams, Detail: fmt.Sprintf("%s: want %s", name, want)}
}

// withCredentials is d with what LiteLLM sends in place of the credentials the call left it without,
// or the error it fails the call with. Bedrock and Azure's Responses API have none: the first signs
// the call with the SDK's own credentials, the second is called without any.
func (d Deployment) withCredentials(ct hook.CallType) (Deployment, error) {
	if d.APIKey != "" || slices.ContainsFunc([]string{"authorization", "x-api-key", "api-key"}, d.setsHeader) {
		return d, nil
	}
	missing := func(status int, class, message string) error {
		return &hook.HTTPError{StatusCode: status, Class: class, Detail: message}
	}
	switch api := d.API(ct); {
	case d.Provider == ProviderOpenAI && api == ProviderOpenAIChat:
		return d, missing(http.StatusInternalServerError, "AuthenticationError", "The api_key client option must be set either by "+
			"passing api_key to the client or by setting the OPENAI_API_KEY environment variable")
	case d.Provider == ProviderOpenAI:
		// its Responses API call formats the key it has: Python's None
		d.APIKey = "None"
	case d.Provider == ProviderAnthropic:
		message := "Missing Anthropic API Key - A call is being made to anthropic but no key is set either in the environment " +
			"variables or via params. Please set `ANTHROPIC_API_KEY` or `ANTHROPIC_AUTH_TOKEN` in your environment vars"
		if ct == hook.CallTypeCompletion {
			message += ", or configure workload identity federation via `ANTHROPIC_FEDERATION_RULE_ID`, `ANTHROPIC_ORGANIZATION_ID`, " +
				"`ANTHROPIC_SERVICE_ACCOUNT_ID` and `ANTHROPIC_IDENTITY_TOKEN_FILE` (or `ANTHROPIC_IDENTITY_TOKEN`)"
		}
		return d, &hook.HTTPError{StatusCode: http.StatusUnauthorized, Class: "AuthenticationError", Refused: hook.RefusedBeforeParams, Detail: message}
	case d.Provider == ProviderAzure && api == ProviderAzureChat && d.Azure.ADToken == "" && !d.Azure.TokenRefresh &&
		(d.Azure.TenantID == "" || d.Azure.ClientID == "" || d.Azure.ClientSecret == ""):
		return d, missing(http.StatusInternalServerError, "APIError", "Missing credentials. Please pass one of `api_key`, "+
			"`azure_ad_token`, `azure_ad_token_provider`, or the `AZURE_OPENAI_API_KEY` or `AZURE_OPENAI_AD_TOKEN` environment variables.")
	}
	return d, nil
}

func (d Deployment) setsHeader(name string) bool {
	for k := range d.ExtraHeaders {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

// anthropicKeyPrefix is how Anthropic's API keys start.
const anthropicKeyPrefix = "sk-ant-"

// KeepsCallerKey is whether the client's own api_key, meant for a deployment of owner, goes along to
// d (LiteLLM's leaves_caller_key_behind): a key meant for Anthropic is not sent to Bedrock's own
// endpoint in place of d's AWS credentials, nor one that is Anthropic's by its looks in place of the
// API key d has, for Bedrock's or OpenAI's own endpoint. params are the call's (CallParams), d as the
// config sets it up.
func (d Deployment) KeepsCallerKey(owner Provider, params map[string]any) bool {
	key, _ := params["api_key"].(string)
	if key == "" || owner != ProviderAnthropic || d.setsHeader("authorization") {
		return true
	}
	for _, name := range []string{"headers", "extra_headers"} {
		if h, err := headerMap(name, params[name]); err != nil || (Deployment{ExtraHeaders: h}).setsHeader("authorization") {
			return true
		}
	}
	set := func(name string) bool { v, ok := params[name]; return ok && v != nil && v != "" }
	if d.APIBase != "" || set("api_base") || set("base_url") {
		return true
	}
	anthropic := strings.HasPrefix(key, anthropicKeyPrefix)
	switch d.Provider {
	case ProviderBedrock:
		if d.AWS.RuntimeEndpoint != "" || set("aws_bedrock_runtime_endpoint") {
			return true
		}
		return d.APIKey != "" && !anthropic
	case ProviderOpenAI:
		return !anthropic || d.APIKey == ""
	}
	return true
}

// ClientParam is a parameter clients may set for a deployment (an entry of
// configurable_clientside_auth_params).
type ClientParam struct {
	Name string
	// Pattern, when set, is the regular expression a value must start with a match of (LiteLLM's
	// re.match), or be equal to as it is written.
	Pattern *regexp.Regexp
}

// AllowsClientParam is whether clients may set param to value for the deployment.
func (d Deployment) AllowsClientParam(param string, value any) bool {
	return slices.ContainsFunc(d.ClientParams, func(p ClientParam) bool {
		if p.Name != param {
			return false
		}
		if p.Pattern == nil {
			return true
		}
		s, ok := value.(string)
		if !ok {
			return false
		}
		at := p.Pattern.FindStringIndex(s)
		return at != nil && at[0] == 0 || s == p.Pattern.String()
	})
}

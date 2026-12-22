package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/azurechat"
)

// Azure OpenAI is sent the OpenAI Responses API over plain HTTP, as OpenAI is: the body passes as
// the client wrote it. Its Chat Completions (llm.AzureChatPath), which the Messages API reaches it
// through, get the body pkg/domain/translate/azurechat made. What is Azure's own is ported from
// LiteLLM (the release pkg/domain/cost/testdata/gen/litellm.env pins):
//
//   - the Responses API's URL and its api-version: AzureOpenAIResponsesAPIConfig.get_complete_url
//     (litellm/llms/azure/responses/transformation.py) and BaseAzureLLM.get_base_azure_url
//     (litellm/llms/azure/common_utils.py)
//   - Chat Completions' URL and credentials: the openai SDK client LiteLLM's AzureChatCompletion
//     makes (BaseAzureLLM.get_azure_openai_client and initialize_azure_sdk_client), AzureOpenAI
//     for a dated api-version and OpenAI on the v1 API
//   - the credentials: BaseAzureLLM.base_validate_azure_environment and get_azure_ad_token
//     (litellm/llms/azure/common_utils.py), with Microsoft Entra ID tokens from the Azure SDK
//     (azidentity), as LiteLLM gets them from azure-identity
//
// Azure's documentation of the same:
//   - https://learn.microsoft.com/azure/ai-foundry/openai/how-to/responses
//   - https://learn.microsoft.com/azure/ai-foundry/openai/reference (Chat Completions)
//   - https://learn.microsoft.com/azure/ai-foundry/openai/api-version-lifecycle
//   - https://learn.microsoft.com/azure/ai-foundry/openai/how-to/managed-identity

// azureDefaultResponsesAPIVersion is the api-version of the Responses API when the deployment names
// none (LiteLLM's AZURE_DEFAULT_RESPONSES_API_VERSION): "preview" sends it to the v1 API
// (/openai/v1/responses).
const azureDefaultResponsesAPIVersion = "preview"

// azureMinResponsesAPIDate is the first dated api-version with the Responses API: an older one is
// not sent to it (LiteLLM's _MIN_RESPONSES_API_DATE).
const azureMinResponsesAPIDate = "2025-03-01"

var (
	azureDatedGAVersion    = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	azureDatedVersion      = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}(?:-preview)?$`)
	azureFoundryProjectV1  = regexp.MustCompile(`/api/projects/[^/]+/openai/v1/responses$`)
	azureLastOpenAISegment = regexp.MustCompile(`^(.*/openai)(/|$)`)
)

// ErrAzureAPIBase is the error of an Azure deployment with no api_base (nor AZURE_API_BASE).
var ErrAzureAPIBase = errors.New("api_base is required for Azure OpenAI: set the deployment's api_base, or AZURE_API_BASE")

// AzureURL is where path of an Azure deployment's Responses API is, with query added to the
// api-version: path is "/responses" or "/responses/<id>[/cancel|/input_items]", as for OpenAI.
func AzureURL(d llm.Deployment, path, query string) (string, error) {
	if d.APIBase == "" {
		return "", ErrAzureAPIBase
	}
	u, err := url.Parse(azureResponsesURL(d.APIBase, d.Azure))
	if err != nil {
		return "", fmt.Errorf("azure api_base %q: %w", d.APIBase, err)
	}
	if rest, ok := strings.CutPrefix(path, "/responses"); ok && rest != "" {
		// a stored response: its id after the Responses API's path, before its query (LiteLLM's
		// _construct_url_for_response_id_in_path)
		u.Path = strings.TrimRight(u.Path, "/") + rest
		u.RawPath = ""
	}
	if query != "" {
		if u.RawQuery != "" {
			u.RawQuery += "&"
		}
		u.RawQuery += query
	}
	return u.String(), nil
}

// azureResponsesURL is LiteLLM's AzureOpenAIResponsesAPIConfig.get_complete_url.
func azureResponsesURL(apiBase string, az llm.Azure) string {
	base := apiBase
	if u, err := url.Parse(base); err == nil {
		q := u.Query()
		if azurePredatesResponses(firstQuery(q, "api-version")) || az.ResponsesAPIVersion != "" {
			q.Del("api-version")
			u.RawQuery = encodeQuery(u.RawQuery, q)
			base = u.String()
		}
	}
	apiVersion := azureResolveResponsesAPIVersion(base, az)
	path := ""
	if u, err := url.Parse(base); err == nil {
		path = strings.TrimRight(u.Path, "/")
	}
	optOut := strings.EqualFold(apiVersion, "none")
	var out string
	if strings.HasSuffix(path, "/openai/v1") || strings.HasSuffix(path, "/openai/v1/responses") || optOut {
		responsesPath := strings.TrimSuffix(path, "/openai/responses")
		if strings.HasSuffix(path, "/openai/v1") {
			responsesPath = path + "/responses"
		}
		u, _ := url.Parse(base)
		u.Path, u.RawPath = responsesPath, ""
		out = azureBaseURL(u.String(), apiVersion, "/openai/v1/responses")
	} else {
		out = azureBaseURL(base, apiVersion, "/openai/responses")
	}
	return azureWithoutRejectedAPIVersion(out, apiVersion)
}

// azureResolveResponsesAPIVersion is LiteLLM's _resolve_responses_api_version: the api-version the
// Responses API is sent with, "" for the default.
func azureResolveResponsesAPIVersion(apiBase string, az llm.Azure) string {
	if az.ResponsesAPIVersion != "" {
		return az.ResponsesAPIVersion
	}
	if u, err := url.Parse(apiBase); err == nil && u.Query().Has("api-version") {
		return az.APIVersion
	}
	switch {
	case azurePredatesResponses(az.APIVersion):
		return ""
	case azureDatedGAVersion.MatchString(az.APIVersion):
		// a dated GA version has no Responses API: the v1 API serves it
		return azureDefaultResponsesAPIVersion
	}
	return az.APIVersion
}

func azurePredatesResponses(v string) bool {
	return v != "" && azureDatedVersion.MatchString(v) && v[:10] < azureMinResponsesAPIDate
}

// azureBaseURL is LiteLLM's BaseAzureLLM.get_base_azure_url, with the Responses API's default
// api-version.
func azureBaseURL(apiBase, apiVersion, route string) string {
	if apiVersion == "" {
		apiVersion = azureDefaultResponsesAPIVersion
	}
	original, err := url.Parse(apiBase)
	if err != nil {
		return apiBase
	}
	q := original.Query()
	if !q.Has("api-version") {
		q.Set("api-version", apiVersion)
	}
	newURL := apiBase
	if !strings.Contains(apiBase, route) {
		newURL = addPathToAPIBase(apiBase, route)
	}
	u, err := url.Parse(newURL)
	if err != nil {
		return newURL
	}
	if azureV1APIVersion(apiVersion) && !strings.Contains(newURL, "/openai/v1") {
		// the v1 API's versions go to /openai/v1/..., not /openai/...
		if m := azureLastOpenAISegment.FindStringSubmatchIndex(u.Path); m != nil {
			u.Path = u.Path[:m[3]] + "/v1" + u.Path[m[3]:]
			u.RawPath = ""
		}
	}
	u.RawQuery = encodeQuery(original.RawQuery, q)
	return u.String()
}

// azureV1APIVersion is LiteLLM's BaseAzureLLM.is_azure_v1_api_version.
func azureV1APIVersion(v string) bool {
	return v == "preview" || v == "latest" || v == "v1"
}

// azureWithoutRejectedAPIVersion is LiteLLM's _without_rejected_api_version: an api_version of
// "none", and a Foundry project's v1 API, take no api-version.
func azureWithoutRejectedAPIVersion(raw, apiVersion string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if !strings.EqualFold(apiVersion, "none") && !azureFoundryProjectV1.MatchString(u.Path) {
		return raw
	}
	q := u.Query()
	q.Del("api-version")
	u.RawQuery = encodeQuery(u.RawQuery, q)
	return u.String()
}

// addPathToAPIBase is LiteLLM's add_path_to_api_base: ending appended to the base's path, without
// repeating the segments the path already ends with.
func addPathToAPIBase(apiBase, ending string) string {
	u, err := url.Parse(apiBase)
	if err != nil {
		return apiBase
	}
	base := segments(strings.TrimRight(u.Path, "/"))
	end := segments(strings.TrimLeft(ending, "/"))
	final := append(append([]string{}, base...), end...)
	for i := range base {
		tail := base[i:]
		if len(tail) <= len(end) && equalSegments(tail, end[:len(tail)]) {
			final = append(append([]string{}, base[:i]...), end...)
			break
		}
	}
	u.Path, u.RawPath = "/"+strings.Join(final, "/"), ""
	return u.String()
}

func segments(p string) []string {
	var out []string
	for s := range strings.SplitSeq(p, "/") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func equalSegments(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// encodeQuery writes q in the order of the keys in raw, then the new keys, as httpx keeps a query's
// order (url.Values.Encode would sort it).
func encodeQuery(raw string, q url.Values) string {
	var order []string
	seen := map[string]bool{}
	for part := range strings.SplitSeq(raw, "&") {
		k, _, _ := strings.Cut(part, "=")
		if k, err := url.QueryUnescape(k); err == nil && k != "" && !seen[k] {
			seen[k] = true
			order = append(order, k)
		}
	}
	var extra []string
	for k := range q {
		if !seen[k] {
			extra = append(extra, k)
		}
	}
	// the keys added: api-version is the only one
	order = append(order, extra...)
	var b strings.Builder
	for _, k := range order {
		for _, v := range q[k] {
			if b.Len() > 0 {
				b.WriteByte('&')
			}
			b.WriteString(url.QueryEscape(k) + "=" + url.QueryEscape(v))
		}
	}
	return b.String()
}

func firstQuery(q url.Values, key string) string {
	if vs := q[key]; len(vs) > 0 {
		return vs[0]
	}
	return ""
}

// azureAuth authenticates a call to an Azure deployment, as LiteLLM's
// base_validate_azure_environment: an api-key header already set (by the deployment's
// extra_headers) is kept; else the deployment's key is sent as api-key; else a Microsoft Entra ID
// token as a bearer token.
func (g *Gateway) azureAuth(ctx context.Context, h http.Header, d llm.Deployment) error {
	if h.Get("Api-Key") != "" {
		return nil
	}
	if d.APIKey != "" {
		h.Set("Api-Key", d.APIKey)
		return nil
	}
	token, err := g.azure.token(ctx, d.Azure, g.client)
	if err != nil {
		return err
	}
	if token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	return nil
}

// azureTokens are the Microsoft Entra ID credentials of the Azure deployments, one per set of
// settings, and their tokens.
type azureTokens struct {
	mu      sync.Mutex
	sources map[llm.Azure]*tokenSource
	// newCredential makes the credential of a deployment's settings; nil for azidentity's. Tests
	// replace it.
	newCredential func(az llm.Azure, client *http.Client) (azcore.TokenCredential, error)
}

// token is the bearer token of the deployment's settings: from its client credentials, else its
// azure_ad_token, else DefaultAzureCredential when token refresh is on (LiteLLM's
// get_azure_ad_token); "" for none.
func (t *azureTokens) token(ctx context.Context, az llm.Azure, client *http.Client) (string, error) {
	if !azureClientCredentials(az) && !az.TokenRefresh {
		return az.ADToken, nil
	}
	if !azureClientCredentials(az) && az.ADToken != "" {
		return az.ADToken, nil
	}
	t.mu.Lock()
	if t.sources == nil || len(t.sources) >= maxKeptCredentials {
		t.sources = map[llm.Azure]*tokenSource{}
	}
	src, ok := t.sources[az]
	if !ok {
		src = &tokenSource{scope: az.Scope}
		t.sources[az] = src
	}
	newCredential := t.newCredential
	t.mu.Unlock()
	if newCredential == nil {
		newCredential = newAzureCredential
	}
	return src.token(ctx, func() (azcore.TokenCredential, error) { return newCredential(az, client) })
}

func azureClientCredentials(az llm.Azure) bool {
	return az.TenantID != "" && az.ClientID != "" && az.ClientSecret != ""
}

// newAzureCredential is the credential of the deployment's settings: its service principal, else
// DefaultAzureCredential. Microsoft Entra ID is reached with the gateway's HTTP client.
func newAzureCredential(az llm.Azure, client *http.Client) (azcore.TokenCredential, error) {
	opts := azcore.ClientOptions{Transport: client}
	if azureClientCredentials(az) {
		return azidentity.NewClientSecretCredential(az.TenantID, az.ClientID, az.ClientSecret,
			&azidentity.ClientSecretCredentialOptions{ClientOptions: opts})
	}
	return azidentity.NewDefaultAzureCredential(&azidentity.DefaultAzureCredentialOptions{ClientOptions: opts})
}

// tokenRefreshMargin is how long before it expires a token is replaced (azcore's BearerTokenPolicy
// refreshes as early).
const tokenRefreshMargin = 5 * time.Minute

// tokenSource keeps one credential's token until shortly before it expires, and asks for one
// token at a time.
type tokenSource struct {
	scope string
	mu    sync.Mutex
	cred  azcore.TokenCredential
	tok   azcore.AccessToken
}

func (s *tokenSource) token(ctx context.Context, newCredential func() (azcore.TokenCredential, error)) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tok.Token != "" && time.Until(s.tok.ExpiresOn) > tokenRefreshMargin {
		return s.tok.Token, nil
	}
	if s.cred == nil {
		cred, err := newCredential()
		if err != nil {
			return "", azureTokenFailure(err)
		}
		s.cred = cred
	}
	scope := s.scope
	if scope == "" {
		scope = llm.DefaultAzureScope
	}
	tok, err := s.cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{scope}})
	if err != nil {
		return "", azureTokenFailure(err)
	}
	s.tok = tok
	return tok.Token, nil
}

// entraRejection matches the AADSTS error of Microsoft Entra ID, up to the end of its sentence.
var (
	entraRejection = regexp.MustCompile(`(?m)\bAADSTS(\d+)\b.*?(?:\.(?:[\s'"\\]|$)|$)`)
	guid           = regexp.MustCompile(`[0-9a-fA-F]{8}-(?:[0-9a-fA-F]{4}-){3}[0-9a-fA-F]{12}`)
)

// entraCredentialRejections are the AADSTS codes of credentials Microsoft Entra ID refused
// (LiteLLM's _ENTRA_CREDENTIAL_REJECTION_CODES): their failure is the caller's 401, not the proxy's.
var entraCredentialRejections = map[string]bool{
	"50012": true, "50013": true, "50027": true, "50034": true, "50053": true, "50055": true,
	"50057": true, "50059": true, "50076": true, "50079": true, "50126": true, "50128": true,
	"53003": true, "65001": true, "70001": true, "70002": true, "70011": true, "70021": true,
	"70025": true, "70052": true, "90002": true, "90094": true, "500011": true, "500014": true,
	"700016": true, "700023": true, "700024": true, "700025": true, "700027": true, "700211": true,
	"700213": true, "700223": true, "700238": true, "7000112": true, "7000215": true, "7000218": true,
	"7000222": true,
}

// azureTokenFailure is the error of a token Microsoft Entra ID did not give (LiteLLM's
// azure_ad_token_failure): a 401 when it refused the credentials, with its reason and the ids in it
// redacted; else a 500.
func azureTokenFailure(err error) error {
	if afe, ok := errors.AsType[*azidentity.AuthenticationFailedError](err); ok {
		status := 0
		if afe.RawResponse != nil {
			status = afe.RawResponse.StatusCode
		}
		if status != http.StatusTooManyRequests && status < http.StatusInternalServerError {
			if m := entraRejection.FindStringSubmatch(err.Error()); m != nil && entraCredentialRejections[m[1]] {
				reason := strings.TrimRight(m[0], " \t\n'\"\\")
				return &hook.ServiceError{Service: string(llm.ProviderAzure), StatusCode: http.StatusUnauthorized,
					Class: "AuthenticationError", Message: "Failed to get Azure AD token: " + guid.ReplaceAllString(reason, "<redacted>")}
			}
		}
	}
	return &hook.ServiceError{Service: string(llm.ProviderAzure), StatusCode: http.StatusInternalServerError,
		Class: "APIConnectionError", Message: "Failed to get Azure AD token: " + err.Error()}
}

// azureFoundryProjectV1Base matches the v1 API's base of a Microsoft Foundry project (LiteLLM's
// _FOUNDRY_PROJECT_V1_BASE_PATH).
var azureFoundryProjectV1Base = regexp.MustCompile(`/api/projects/[^/]+/openai/v1/?$`)

// AzureChatURL is where an Azure deployment's Chat Completions call goes, model being the body's
// model (the deployment the call names), with query added. It is the URL the OpenAI SDK's client
// LiteLLM's AzureChatCompletion makes (BaseAzureLLM.get_azure_openai_client in
// litellm/llms/azure/common_utils.py) posts to:
//
//   - the v1 API's versions (preview, latest, v1; and "none", the opt-out, and a base that is a v1
//     one when no version is set): <resource>/openai/v1/chat/completions with no api-version, through
//     the OpenAI client;
//   - a dated version: <api_base>/openai/deployments/<model>/chat/completions?api-version=<version>,
//     through AzureOpenAI (whose base_url an api_base with /openai/deployments in it is).
func AzureChatURL(d llm.Deployment, model, query string) (string, error) {
	if d.APIBase == "" {
		return "", ErrAzureAPIBase
	}
	base, err := url.Parse(d.APIBase)
	if err != nil {
		return "", fmt.Errorf("azure api_base %q: %w", d.APIBase, err)
	}
	var out *url.URL
	if v, v1 := azureChatAPIVersion(base.Path, d.Azure); v1 {
		// the OpenAI client of the v1 API: the api_base's query, but its api-version, is the default
		// query (LiteLLM's v1_base.params.remove("api-version"))
		q := base.Query()
		q.Del("api-version")
		root := *base
		root.RawQuery, root.Fragment = "", ""
		trimmed := strings.TrimRight(root.String(), "/")
		if !strings.HasSuffix(trimmed, "/openai/v1") {
			trimmed = strings.TrimSuffix(trimmed, "/openai") + "/openai/v1"
		}
		if out, err = url.Parse(trimmed + llm.AzureChatPath); err != nil {
			return "", fmt.Errorf("azure api_base %q: %w", d.APIBase, err)
		}
		out.RawQuery = encodeQuery(base.RawQuery, q)
	} else {
		// AzureOpenAI: an azure_endpoint gets /openai, then /deployments/<model> unless its path has
		// /deployments (the openai SDK's AzureOpenAI and _build_request); api-version is its default
		// query
		q := base.Query()
		q.Set("api-version", v)
		root := *base
		root.RawQuery, root.Fragment = "", ""
		u, path := strings.TrimRight(root.String(), "/"), root.Path
		if !strings.Contains(d.APIBase, "/openai/deployments") {
			u, path = u+"/openai", path+"/openai"
		}
		if !strings.Contains(path, "/deployments") {
			u += "/deployments/" + url.PathEscape(model)
		}
		if out, err = url.Parse(u + llm.AzureChatPath); err != nil {
			return "", fmt.Errorf("azure api_base %q: %w", d.APIBase, err)
		}
		out.RawQuery = encodeQuery(base.RawQuery, q)
	}
	if query != "" {
		if out.RawQuery != "" {
			out.RawQuery += "&"
		}
		out.RawQuery += query
	}
	return out.String(), nil
}

// azureChatAPIVersion is the api-version of a Chat Completions call and whether it goes to the v1
// API: the deployment's api_version, else default_azure_api_version (v1 for a v1 API base, else
// AZURE_API_VERSION, else LiteLLM's AZURE_DEFAULT_API_VERSION), as chat_client_api_version reads it.
func azureChatAPIVersion(basePath string, az llm.Azure) (string, bool) {
	v := az.APIVersion
	if v == "" {
		switch {
		case strings.HasSuffix(strings.TrimRight(basePath, "/"), "/openai/v1"):
			v = "v1"
		case az.EnvAPIVersion != "":
			v = az.EnvAPIVersion
		default:
			v = azurechat.DefaultAPIVersion
		}
	}
	if azureFoundryProjectV1Base.MatchString(basePath) || strings.EqualFold(v, "none") {
		v = "v1"
	}
	return v, azureV1APIVersion(v)
}

// azureChatAuth authenticates a Chat Completions call as the OpenAI SDK's client LiteLLM makes for
// it does: an api-key header already set (by the deployment's extra_headers) is kept. AzureOpenAI
// sends azure_ad_token, else the deployment's key as api-key (and as a bearer token, as the OpenAI
// client it extends does), else a Microsoft Entra ID token; the v1 API's OpenAI client sends the
// key, else a Microsoft Entra ID token, as its bearer token.
func (g *Gateway) azureChatAuth(ctx context.Context, h http.Header, d llm.Deployment, v1 bool) error {
	if h.Get("Api-Key") != "" {
		return nil
	}
	switch {
	case d.APIKey != "" && (v1 || d.Azure.ADToken == ""):
		if !v1 {
			h.Set("Api-Key", d.APIKey)
		}
		h.Set("Authorization", "Bearer "+d.APIKey)
		return nil
	case !v1 && d.Azure.ADToken != "":
		h.Set("Authorization", "Bearer "+d.Azure.ADToken)
		return nil
	}
	token, err := g.azure.token(ctx, d.Azure, g.client)
	if err != nil {
		return err
	}
	if token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	return nil
}

// azureChatModel is the deployment a Chat Completions body names (the deployment in AzureOpenAI's
// path), else the deployment's own.
func azureChatModel(body []byte, d llm.Deployment) string {
	var b struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(body, &b) == nil && b.Model != "" {
		return b.Model
	}
	return d.UpstreamModel
}

func azureBasePath(apiBase string) string {
	if u, err := url.Parse(apiBase); err == nil {
		return u.Path
	}
	return ""
}

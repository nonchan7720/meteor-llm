package llm

import (
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// CallSource are the parameters of one of those who set them for a call: the client, an auto router's
// tier, a fallback.
type CallSource struct {
	// Params are the parameters, among others that say nothing of the deployment.
	Params map[string]any
	// Group are the deployments of the model group they are meant for.
	Group []Deployment
	// Client is set for the client's own: those of the request's body and of its fallbacks.
	Client bool
}

// carriedParams are the callParams that hold no credential and no endpoint: they go along wherever the
// call goes, as in LiteLLM.
var carriedParams = []string{"timeout", "request_timeout", "stream_timeout", "api_version", "aws_region_name"}

// ForCall is d as a call of the type starts from it, and the parameters it is then called with (see
// With): those of the sources, a later one's laid over the others'. LiteLLM lays all of them over any
// deployment of the call. Here a credential goes to no other endpoint than the one it is meant for:
//
//   - The credentials and the headers of a source are for the deployments of its group, at the endpoint
//     it gives them if it gives one. They go along to a deployment of another group (a fallback's) only
//     if it is of the same provider and endpoint; the endpoint itself goes along to none.
//   - An endpoint the client chose gets the client's own credentials alone, unless it is d's own or one
//     the administrator wrote a pattern for. A call without any is refused.
func (d Deployment) ForCall(ct hook.CallType, sources ...CallSource) (Deployment, map[string]any, error) {
	// chosen is the source of the endpoint, unless d's own credentials are for it anyway
	at, chosen := d, -1
	for i, s := range sources {
		if !s.isFor(d) {
			continue
		}
		if to, by := at.at(ct, s.Params); len(by) > 0 {
			at, chosen = to, i
			disapproved := func(param string) bool { return !d.approves(param, s.Params[param]) }
			if to.endpoint() == d.endpoint() || !slices.ContainsFunc(by, disapproved) {
				chosen = -1
			}
		}
	}
	untrusted := chosen >= 0 && sources[chosen].Client
	params := map[string]any{}
	for _, s := range sources {
		own := CallParams(s.Params)
		if !s.sends(d, at, ct) && (!untrusted || !s.Client || !s.isFor(d)) || untrusted && !s.Client {
			for k := range own {
				if !slices.Contains(carriedParams, k) {
					delete(own, k)
				}
			}
		}
		for k, v := range own {
			params[k] = v
		}
	}
	if !untrusted {
		return d, params, nil
	}
	if !d.hasCredentials(params) {
		return d, nil, &hook.HTTPError{StatusCode: http.StatusUnauthorized, Class: "AuthenticationError", Refused: hook.RefusedBeforeParams,
			Detail: "The endpoint the request chose gets none of the deployment's credentials: send your own (api_key) with it"}
	}
	return d.withoutCredentials(), params, nil
}

// isFor is whether d is of the group s is meant for.
func (s CallSource) isFor(d Deployment) bool {
	return slices.ContainsFunc(s.Group, func(o Deployment) bool { return o.ID == d.ID && o.ModelName == d.ModelName })
}

// sends is whether the credentials of s are meant for the endpoint of at, d as the call reaches it.
func (s CallSource) sends(d, at Deployment, ct hook.CallType) bool {
	if s.isFor(d) {
		if own, _ := d.at(ct, s.Params); own.endpoint() == at.endpoint() {
			return true
		}
	}
	return slices.ContainsFunc(s.Group, func(o Deployment) bool {
		own, _ := o.at(ct, s.Params)
		return own.endpoint() == at.endpoint()
	})
}

// at is d with the endpoint of params, and the parameters that set it. A value of the wrong type is
// With's to refuse.
func (d Deployment) at(ct hook.CallType, params map[string]any) (at Deployment, by []string) {
	set := func(name string, dst *string) {
		if v, ok := params[name]; ok {
			s, _ := v.(string)
			*dst, by = strings.TrimSpace(s), append(by, name)
		}
	}
	if d.Provider == ProviderBedrock {
		set("aws_bedrock_runtime_endpoint", &d.AWS.RuntimeEndpoint)
	}
	set("api_base", &d.APIBase)
	if v := params["base_url"]; v != nil && (ct == hook.CallTypeCompletion || d.API(ct) == ProviderAzureChat) {
		set("base_url", &d.APIBase)
	}
	return d, by
}

// defaultBases are the endpoints of the providers' own.
var defaultBases = map[Provider]string{
	ProviderOpenAI: "https://api.openai.com/v1", ProviderAnthropic: "https://api.anthropic.com", ProviderTypeSafe: "https://api.typesafe.ai",
}

type endpoint struct {
	provider      Provider
	base, runtime string
}

// endpoint is who a call to d reaches. A path is a part of it: a gateway tells its tenants apart so.
func (d Deployment) endpoint() endpoint {
	base := strings.TrimRight(d.APIBase, "/")
	if base == "" {
		base = defaultBases[d.Provider]
	}
	return endpoint{d.Provider, base, strings.TrimRight(d.AWS.RuntimeEndpoint, "/")}
}

// elsewhere is a host no pattern of an administrator's is meant to match.
const elsewhere = ".elsewhere.invalid"

// approves is whether the administrator let clients set param to value by a pattern that says which host
// it is: the value itself, or a pattern that matches the whole host, and not one that goes on after it
// (https://api.example.com also matches https://api.example.com.evil.example).
func (d Deployment) approves(param string, value any) bool {
	s, _ := value.(string)
	u, err := url.Parse(s)
	if err != nil || u.User != nil || u.Hostname() == "" {
		return false
	}
	origin := u.Scheme + "://" + u.Hostname()
	rest, ok := strings.CutPrefix(s, origin)
	if !ok {
		return false
	}
	matches := func(p *regexp.Regexp, origin string) bool {
		at := p.FindStringIndex(origin + rest)
		return at != nil && at[0] == 0 && at[1] >= len(origin)
	}
	return slices.ContainsFunc(d.ClientParams, func(p ClientParam) bool {
		return p.Name == param && p.Pattern != nil &&
			(s == p.Pattern.String() || matches(p.Pattern, origin) && !matches(p.Pattern, origin+elsewhere))
	})
}

// hasCredentials is whether params hold what authenticates a call to d.
func (d Deployment) hasCredentials(params map[string]any) bool {
	set := func(names ...string) bool {
		return !slices.ContainsFunc(names, func(name string) bool {
			s, _ := params[name].(string)
			return strings.TrimSpace(s) == ""
		})
	}
	for _, name := range []string{"extra_headers", "headers"} {
		h, err := headerMap(name, params[name])
		if err == nil && slices.ContainsFunc([]string{"authorization", "x-api-key", "api-key"}, Deployment{ExtraHeaders: h}.setsHeader) {
			return true
		}
	}
	return set("api_key") ||
		d.Provider == ProviderBedrock && set("aws_access_key_id", "aws_secret_access_key") ||
		d.Provider == ProviderAzure && (set("azure_ad_token") || set("tenant_id", "client_id", "client_secret"))
}

// withoutCredentials is d without what only its own endpoint may get.
func (d Deployment) withoutCredentials() Deployment {
	d.APIKey, d.EnvAPIKey, d.Organization, d.ExtraHeaders = "", "", "", nil
	d.AWS = AWS{Region: d.AWS.Region}
	d.Azure.ADToken, d.Azure.TenantID, d.Azure.ClientID, d.Azure.ClientSecret, d.Azure.Scope, d.Azure.TokenRefresh = "", "", "", "", "", false
	return d
}

// Package bodysafety is LiteLLM's is_request_body_safe (litellm/proxy/auth/auth_utils.py): which fields
// of a request body the proxy refuses because they would send a deployment's credentials, or the call,
// where its administrator did not. The caller's own api_key, extra_headers, timeout and AWS keys are
// not among them.
package bodysafety

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Rules are what the administrator lets clients set.
type Rules struct {
	// AllowAll is general_settings.allow_client_side_credentials.
	AllowAll bool
	// S3Buckets and S3EndpointURLs are general_settings.allowed_client_side_s3_buckets and
	// allowed_client_side_s3_endpoint_urls: the values of those fields a client may set.
	S3Buckets, S3EndpointURLs []string
	// Allows is whether every deployment the call can reach, from the model groups the request names
	// (its model, then its fallbacks), lets clients set param to value (configurable_clientside_auth_params).
	// vertex is whether param is one only Vertex AI deployments read, which the others need not allow.
	Allows func(groups []string, param string, value any, vertex bool) bool
}

// Rejection is a refused body: the message of the ValueError LiteLLM raises.
type Rejection string

func (r Rejection) Error() string { return string(r) }

func rejectf(format string, args ...any) error {
	return Rejection("Rejected Request: " + fmt.Sprintf(format, args...))
}

const (
	// maxFallbackDepth is 2 * ROUTER_MAX_FALLBACKS.
	maxFallbackDepth = 10
	// maxOptInFallbacks is _MAX_OPT_IN_FALLBACK_MODELS.
	maxOptInFallbacks = 100

	oidcPrefix = "oidc/"
)

var (
	secretReferencePrefixes = []string{"os.environ/", oidcPrefix}
	vertexTarget            = []string{"vertex_project", "vertex_location", "vertex_ai_project", "vertex_ai_location"}
	fallbackFields          = []string{"fallbacks", "context_window_fallbacks", "content_policy_fallbacks"}
	bannedInExtraBody       = append(slices.Clone(banned), "fallbacks")
	bannedInMetadata        = slices.DeleteFunc(slices.Clone(banned), func(p string) bool { return slices.Contains(allowedInMetadata, p) })
)

// Check is the Rejection of body, a request's JSON object, or nil for one LiteLLM takes (or that is no
// JSON object, which is refused elsewhere). LiteLLM reads a body in the order it is written, and so
// does Check: the first field refused is the one named.
func Check(body []byte, rules Rules) error {
	root, ok := asObject(body)
	if !ok {
		return nil
	}
	if _, ok := root.get("model_list"); ok {
		return rejectf("model_list is not allowed in the request body.")
	}
	c := checker{rules: rules}
	targets, err := fallbackTargets(root)
	if err != nil {
		return err
	}
	c.groups = append(c.groups, root.text("model"))
	for _, t := range targets {
		if name := t.model(); name != nil && !slices.Contains(c.groups[1:], *name) {
			c.groups = append(c.groups, *name)
		}
	}
	if err := c.check(root, banned, true); err != nil {
		return err
	}
	for _, key := range []string{"litellm_embedding_config", "extra_body"} {
		if nested, ok := root.object(key); ok {
			names := banned
			if key == "extra_body" {
				names = bannedInExtraBody
			}
			if err := c.check(nested, names, true); err != nil {
				return err
			}
		}
	}
	for _, key := range []string{"metadata", "litellm_metadata"} {
		if metadata, ok := root.object(key); ok {
			if err := c.check(metadata, bannedInMetadata, false); err != nil {
				return err
			}
		}
		if err := c.check(root.formFields(key+"["), bannedInMetadata, false); err != nil {
			return err
		}
	}
	for _, t := range targets {
		if t.params != nil {
			if err := c.check(t.params, banned, true); err != nil {
				return err
			}
			extra, _ := t.params.object("extra_body")
			if v, ok := extra.get("fallbacks"); ok {
				if err := c.check(object{{"fallbacks", v}}, []string{"fallbacks"}, true); err != nil {
					return err
				}
			}
		}
		if name := t.model(); name != nil {
			if err := checkURLValued(*name); err != nil {
				return err
			}
		}
	}
	if params, ok := root.object("litellm_params"); ok {
		if err := checkServerOwned(params); err != nil {
			return err
		}
		for _, key := range []string{"litellm_embedding_config", "extra_body"} {
			if nested, ok := params.object(key); ok && strings.HasPrefix(nested.text("api_key"), oidcPrefix) {
				return errOIDCKey
			}
		}
		if metadata, ok := params.object("metadata"); ok {
			return c.check(metadata, bannedInMetadata, false)
		}
	}
	return nil
}

type checker struct {
	rules  Rules
	groups []string
}

// check is _check_banned_params of names; secrets is whether a secret reference is refused too.
func (c checker) check(o object, names []string, secrets bool) error {
	if err := checkServerOwned(o); err != nil {
		return err
	}
	if secrets {
		for _, m := range o {
			if !slices.Contains(banned, m.name) && !slices.Contains(resolvesSecrets, m.name) {
				continue
			}
			var s string
			if json.Unmarshal(m.value, &s) != nil {
				continue
			}
			if slices.ContainsFunc(secretReferencePrefixes, func(p string) bool { return strings.HasPrefix(s, p) }) {
				return rejectf("%s holds a secret reference, which only a deployment or credential a proxy admin configures can carry.", m.name)
			}
		}
	}
	for _, name := range names {
		raw, ok := o.get(name)
		if !ok {
			continue
		}
		if c.rules.AllowAll {
			return nil
		}
		var value any
		_ = json.Unmarshal(raw, &value)
		allowed, err := c.allows(name, value)
		if err != nil {
			return err
		}
		if !allowed {
			return bannedError(name)
		}
	}
	return nil
}

func (c checker) allows(name string, value any) (bool, error) {
	if s, ok := value.(string); ok && slices.Contains(c.s3Allowed(name), s) {
		return true, nil
	}
	if len(c.groups)-1 > maxOptInFallbacks {
		return false, rejectf("the request names more than %d fallback models, too many to check against configurable_clientside_auth_params.", maxOptInFallbacks)
	}
	return c.rules.Allows != nil && c.rules.Allows(c.groups, name, value, slices.Contains(vertexTarget, name)), nil
}

func (c checker) s3Allowed(name string) []string {
	switch name {
	case "s3_bucket_name", "s3_output_bucket_name":
		return c.rules.S3Buckets
	case "s3_endpoint_url":
		return c.rules.S3EndpointURLs
	}
	return nil
}

func bannedError(name string) error {
	hint := ""
	switch name {
	case "s3_bucket_name", "s3_output_bucket_name":
		hint = " To allow specific values only, list them in `general_settings.allowed_client_side_s3_buckets`" +
			" or in the team's `metadata.allowed_s3_buckets`."
	case "s3_endpoint_url":
		hint = " To allow specific values only, list them in `general_settings.allowed_client_side_s3_endpoint_urls`."
	}
	return rejectf("%s is not allowed in request body. Clientside passthrough requires explicit admin opt-in via either "+
		"`general_settings.allow_client_side_credentials = true` (proxy-wide) or `configurable_clientside_auth_params` on the "+
		"deployment in your proxy config.yaml. Relevant Issue: https://huntr.com/bounties/4001e1a2-7b7a-4776-a3ae-e6692ec3d997%s", name, hint)
}

var errOIDCKey = rejectf("api_key holds an oidc/ secret reference, which only a deployment or credential a proxy admin configures can carry.")

// checkServerOwned is reject_server_owned_wif_params: the fields no setting lets a client set.
func checkServerOwned(o object) error {
	for _, name := range serverOwned {
		if !slices.ContainsFunc(o, func(m member) bool { return strings.TrimSuffix(m.name, "[]") == name }) {
			continue
		}
		kind := "workload identity federation or OAuth token exchange"
		if slices.Contains(copilotOwned, name) {
			kind = "GitHub Copilot authentication"
		}
		return rejectf("%s is a server-owned %s parameter and cannot be set in a request body. A proxy admin configures it "+
			"on the deployment or on a stored credential.", name, kind)
	}
	if strings.HasPrefix(o.text("api_key"), oidcPrefix) {
		return errOIDCKey
	}
	return nil
}

// checkURLValued is _reject_url_valued_fallback_target.
func checkURLValued(name string) error {
	for part := range strings.SplitSeq(name, ",") {
		part = strings.TrimSpace(part)
		_, rest, _ := strings.Cut(part, "/")
		for _, candidate := range []string{part, rest} {
			if c := strings.ToLower(candidate); strings.HasPrefix(c, "http://") || strings.HasPrefix(c, "https://") {
				return rejectf("URL-valued fallback destination '%s' is not allowed. Configure custom endpoints with api_base instead, "+
					"or add the destination host to `provider_url_destination_allowed_hosts` in litellm_settings.", name)
			}
		}
	}
	return nil
}

// target is a fallback target: a model group's name, or the parameters of the call to it.
type target struct {
	name   string
	params object
}

// model is the model group the target names; nil for none.
func (t target) model() *string {
	if t.params == nil {
		return &t.name
	}
	raw, _ := t.params.get("model")
	var s *string
	_ = json.Unmarshal(raw, &s)
	return s
}

// fallbackTargets are the targets of every fallback list of the request (iter_request_fallback_targets).
func fallbackTargets(root object) ([]target, error) {
	var out []target
	sources := []object{root}
	if raw, ok := root.get("router_settings_override"); ok {
		if override, ok := asObject(raw); ok {
			sources = append(sources, override)
		}
	}
	for _, source := range sources {
		for _, field := range fallbackFields {
			raw, _ := source.get(field)
			if err := walkTargets(raw, 0, &out); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// walkTargets is _iter_fallback_targets.
func walkTargets(raw json.RawMessage, depth int, out *[]target) error {
	if depth > maxFallbackDepth {
		return rejectf("fallback nesting exceeds the allowed validation depth.")
	}
	items, ok := asList(raw)
	if !ok {
		return nil
	}
	for _, item := range items {
		var name string
		if item[0] == '"' && json.Unmarshal(item, &name) == nil {
			*out = append(*out, target{name: name})
			continue
		}
		o, ok := asObject(item)
		if !ok {
			continue
		}
		if len(o) == 0 || slices.ContainsFunc(o, func(m member) bool { return m.value[0] != '[' }) {
			*out = append(*out, target{params: o})
		}
		nested := make([]json.RawMessage, 0, len(o))
		if raw, _ := o.get("model"); len(raw) > 0 && raw[0] == '"' {
			for _, field := range fallbackFields {
				raw, _ := o.get(field)
				nested = append(nested, raw)
			}
		} else {
			for _, m := range o {
				nested = append(nested, m.value)
			}
		}
		for _, raw := range nested {
			if err := walkTargets(raw, depth+1, out); err != nil {
				return err
			}
		}
	}
	return nil
}

// object is a JSON object with its members in the order they are written; a name written twice has its
// first place and its last value, as in a Python dict.
type object []member

type member struct {
	name  string
	value json.RawMessage
}

func (o object) get(name string) (json.RawMessage, bool) {
	for _, m := range o {
		if m.name == name {
			return m.value, true
		}
	}
	return nil, false
}

// text is the string at name, "" for none.
func (o object) text(name string) string {
	raw, _ := o.get(name)
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

// object is the object at name, which may be written as a string holding its JSON
// (_coerce_metadata_to_dict).
func (o object) object(name string) (object, bool) {
	raw, _ := o.get(name)
	var s string
	if len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &s) == nil {
		raw = json.RawMessage(s)
	}
	return asObject(raw)
}

// formFields are the members named prefix + "name]", as a form writes a nested object's
// (extract_nested_form_metadata); those nested deeper are left out, as only the first level is checked.
func (o object) formFields(prefix string) object {
	var out object
	for _, m := range o {
		rest, ok := strings.CutPrefix(m.name, prefix)
		if !ok {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimRight(rest, "]"), "][")
		out = append(out, member{name, m.value})
	}
	return out
}

func asObject(raw []byte) (object, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	out := object{}
	index := map[string]int{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, false
		}
		name, _ := t.(string)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, false
		}
		if i, ok := index[name]; ok {
			out[i].value = value
			continue
		}
		index[name] = len(out)
		out = append(out, member{name, value})
	}
	return out, true
}

func asList(raw json.RawMessage) ([]json.RawMessage, bool) {
	if len(raw) == 0 || raw[0] != '[' {
		return nil, false
	}
	var out []json.RawMessage
	return out, json.Unmarshal(raw, &out) == nil
}

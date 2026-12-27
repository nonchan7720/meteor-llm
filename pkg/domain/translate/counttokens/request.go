package counttokens

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/anthropicmsg"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/messageschat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/responsesbridge"
)

// The betas get_count_tokens_headers merges.
const (
	// TokenCountingBeta is ANTHROPIC_TOKEN_COUNTING_BETA_VERSION, sent with every count.
	TokenCountingBeta = "token-counting-2024-11-01"
	// compactionBlockBeta is COMPACT_2026_09_04, for a history carrying a signed compaction block.
	compactionBlockBeta = "compact-2026-09-04"
	// fallbackBeta is SERVER_SIDE_FALLBACK_2026_06_01, for a history echoing a fallback block.
	fallbackBeta = "server-side-fallback-2026-06-01"
	// compactEditBeta is COMPACT_2026_01_12, for a compact_20260112 edit.
	compactEditBeta = "compact-2026-01-12"
	// contextManagementBeta is CONTEXT_MANAGEMENT_2025_06_27, for any other edit.
	contextManagementBeta = "context-management-2025-06-27"
	// thinkingDisplayUpdatesBeta is ANTHROPIC_THINKING_DISPLAY_UPDATES_BETA_HEADER.
	thinkingDisplayUpdatesBeta = "thinking-display-updates-2026-08-18"
	// thinkingBindingControlsBeta is ANTHROPIC_THINKING_BINDING_CONTROLS_BETA_HEADER.
	thinkingBindingControlsBeta = "thinking-binding-controls-2026-08-01"
)

// countOptionNames is COUNT_TOKEN_OPTION_NAMES, the body options a count sends.
var countOptionNames = []string{"thinking", "tool_choice", "output_config"}

// compactEdit is the context_management edit that compacts the conversation.
const compactEdit = "compact_20260112"

// unsignedThinkingDomains is _UNSIGNED_THINKING_DOMAINS: the hosts that replay thinking without Claude's
// signatures.
var unsignedThinkingDomains = []string{"deepseek.com", "minimax.io", "minimaxi.com", "tencentcloudmaas.com", "z.ai", "bigmodel.cn"}

// defaultAPIBase is where an Anthropic deployment without an api_base is (resolve_anthropic_api_base).
const defaultAPIBase = "https://api.anthropic.com"

// Options are what the deployment tells of a count.
type Options struct {
	// Model is the model the deployment sends Anthropic (its litellm_params model without the provider prefix).
	Model string
	// APIBase is the deployment's api_base, empty for Anthropic's.
	APIBase string
	// Drop is the call's drop_params.
	Drop bool
}

// Request is the call to Anthropic's count_tokens API.
type Request struct {
	Body map[string]any
	// Betas is the anthropic-beta header.
	Betas string
}

// Validate makes LiteLLM's checks of a count request before it routes it: _count_tokens refuses a request without
// a model, then one without messages, and TokenCountRequest takes the model only as a text, messages and tools only
// as lists of objects.
func Validate(body map[string]any) error {
	if !jsonvalue.Truthy(body["model"]) {
		return translate.BadRequest("model parameter is required")
	}
	if !jsonvalue.Truthy(body["messages"]) {
		return translate.BadRequest("messages parameter is required")
	}
	if _, ok := body["model"].(string); !ok {
		return translate.BadRequest("model: Input should be a valid string")
	}
	if err := objects("messages", body["messages"]); err != nil {
		return err
	}
	if tools, ok := body["tools"]; ok && tools != nil {
		return objects("tools", tools)
	}
	return nil
}

// objects is TokenCountRequest's validation of a list[dict] field.
func objects(field string, v any) error {
	list, ok := v.([]any)
	if !ok {
		return translate.BadRequest(field + ": Input should be a valid list")
	}
	for i, item := range list {
		if _, ok := item.(map[string]any); !ok {
			return translate.BadRequest(fmt.Sprintf("%s.%d: Input should be a valid dictionary", field, i))
		}
	}
	return nil
}

// Build is the count_tokens call AnthropicTokenCounter makes for a validated body.
func Build(body map[string]any, opts Options) (Request, error) {
	prepared, system, err := prepare(body)
	if err != nil {
		return Request{}, err
	}
	if err := malformedMessage(prepared); err != nil {
		return Request{}, err
	}
	options, err := countOptions(body, opts.Model, opts.Drop)
	if err != nil {
		return Request{}, err
	}
	cm := body["context_management"]

	messages := prepared
	if verifiesThinkingSignatures(opts.Model, opts.APIBase) {
		messages = withoutUnsignableThinking(messages)
	}
	sent := make([]any, len(messages))
	for i, m := range messages {
		sent[i] = withoutProviderSpecificFields(m)
	}
	messages, system = liftLeadingSystem(sent, system)
	counted := make([]any, len(messages))
	for i, m := range messages {
		message := maps.Clone(jsonvalue.Map(m))
		content, err := countContent(message["content"])
		if err != nil {
			return Request{}, err
		}
		message["content"] = content
		counted[i] = message
	}

	out := map[string]any{"model": opts.Model, "messages": counted}
	if system != nil {
		out["system"] = system
	}
	if tools, ok := body["tools"].([]any); ok {
		out["tools"] = withoutCustomFields(tools, strings.Contains(strings.ToLower(opts.Model), "claude"), opts.Drop)
	}
	if edits := contextManagementWithEdits(cm); edits != nil {
		out["context_management"] = edits
	}
	maps.Copy(out, options)
	return Request{Body: out, Betas: betas(prepared, cm, options["thinking"])}, nil
}

// prepare is the messages and system LiteLLM counts (_counted_request_messages and _counted_request_system).
func prepare(body map[string]any) ([]any, any, error) {
	raw := jsonvalue.List(body["messages"])
	prepared, system, err := messageschat.PrepareNativeMessages(raw, body["system"])
	if err == nil && len(prepared) == 0 {
		// _counted_request_messages: kept or list(messages)
		prepared = raw
	}
	return prepared, system, err
}

// countOptions is messages_count_options: the count options as LiteLLM's /v1/messages transform sends them to the
// model, thinking and output_config.effort reshaped into what it takes. The transform needs a max_tokens, which a
// count has not: it gets the most tokens the model answers with.
func countOptions(body map[string]any, model string, drop bool) (map[string]any, error) {
	options := map[string]any{}
	for _, name := range countOptionNames {
		if v := body[name]; v != nil {
			options[name] = v
		}
	}
	err := responsesbridge.ThinkingModel(model).Translate(options, responsesbridge.MaxOutputTokens(model), drop)
	if e, ok := errors.AsType[*anthropicmsg.BudgetError](err); ok {
		return nil, translate.BadRequest("litellm.UnsupportedParamsError: thinking.budget_tokens must be a number, got " +
			pythonType(e.Budget) + ". To drop it, set `litellm.drop_params=True`, or `drop_params: true` under " +
			"`litellm_settings` on the proxy")
	}
	if e, ok := errors.AsType[*anthropicmsg.EffortError](err); ok {
		return nil, translate.BadRequest("litellm.BadRequestError: Unmapped reasoning effort: " + pytext.Repr(e.Effort) +
			". Must be one of: 'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'none'.")
	}
	return options, err
}

// pythonType is the name of a decoded value's Python type.
func pythonType(v any) string {
	switch v.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case string:
		return "str"
	case []any:
		return "list"
	case map[string]any:
		return "dict"
	}
	if jsonvalue.IsInt(v) {
		return "int"
	}
	return "float"
}

// malformedMessage is malformed_message_error: a message without a role or a content.
func malformedMessage(messages []any) error {
	for i, m := range messages {
		message := jsonvalue.Map(m)
		if _, ok := message["role"]; !ok {
			return translate.BadRequest(fmt.Sprintf("Message %d must have a 'role' field", i))
		}
		if _, ok := message["content"]; !ok {
			return translate.BadRequest(fmt.Sprintf("Message %d must have a 'content' field", i))
		}
	}
	return nil
}

// verifiesThinkingSignatures is verifies_claude_thinking_signatures for an Anthropic deployment: a Claude model
// whose api_base does not replay unsigned thinking.
func verifiesThinkingSignatures(model, apiBase string) bool {
	if !strings.Contains(strings.ToLower(model), "claude") {
		return false
	}
	base := apiBase
	if base == "" {
		base = defaultAPIBase
	}
	if !strings.Contains(base, "://") {
		base = "https://" + base
	}
	u, err := url.Parse(base)
	if err != nil {
		return true
	}
	host := strings.ToLower(u.Hostname())
	return !slices.ContainsFunc(unsignedThinkingDomains, func(d string) bool {
		return host == d || strings.HasSuffix(host, "."+d)
	})
}

// withoutUnsignableThinking is strip_unsigned_thinking_from_anthropic_messages: a message left with no content is
// dropped.
func withoutUnsignableThinking(messages []any) []any {
	var out []any
	for _, m := range messages {
		message, ok := m.(map[string]any)
		content, isList := message["content"].([]any)
		if !ok || !isList {
			out = append(out, m)
			continue
		}
		kept := slices.DeleteFunc(slices.Clone(content), messageschat.IsUnsignableThinkingBlock)
		switch {
		case len(kept) == len(content):
			out = append(out, m)
		case len(kept) > 0:
			out = append(out, with(message, "content", kept))
		}
	}
	return out
}

// withoutProviderSpecificFields is json_message_without_provider_specific_fields.
func withoutProviderSpecificFields(m any) any {
	message, ok := m.(map[string]any)
	content, isList := message["content"].([]any)
	if !ok || !isList {
		return m
	}
	blocks := make([]any, len(content))
	for i, b := range content {
		block, ok := b.(map[string]any)
		if _, has := block["provider_specific_fields"]; !ok || !has {
			blocks[i] = b
			continue
		}
		block = maps.Clone(block)
		delete(block, "provider_specific_fields")
		blocks[i] = block
	}
	return with(message, "content", blocks)
}

// liftLeadingSystem is _lift_leading_system: the leading run of system-role messages is counted through system,
// the only place count_tokens takes it, after the client's own system. A system that is neither text nor a list
// leaves the messages as they are.
func liftLeadingSystem(messages []any, system any) ([]any, any) {
	n := 0
	for n < len(messages) && jsonvalue.Map(messages[n])["role"] == "system" {
		n++
	}
	if n == 0 {
		return messages, system
	}
	switch system.(type) {
	case nil, string, []any:
	default:
		return messages, system
	}
	lifted := systemBlocks(messages[:n])
	conversation := messages[n:]
	switch s := system.(type) {
	case []any:
		return conversation, append(slices.Clone(s), lifted...)
	case string:
		if s != "" {
			return conversation, append([]any{map[string]any{"type": "text", "text": s}}, lifted...)
		}
	}
	if len(lifted) > 0 {
		return conversation, lifted
	}
	return conversation, system
}

// systemBlocks is anthropic_system_blocks: every non-empty text part of the run in order, each with its
// cache_control (_text_parts). A cache_control on the message belongs to the block of its string content.
func systemBlocks(run []any) []any {
	var out []any
	for _, m := range run {
		message := jsonvalue.Map(m)
		if s, ok := message["content"].(string); ok {
			if s != "" {
				out = append(out, textBlock(s, message))
			}
			continue
		}
		for _, p := range jsonvalue.List(message["content"]) {
			part, ok := p.(map[string]any)
			if !ok || part["type"] != "text" {
				continue
			}
			if text, ok := part["text"].(string); ok && text != "" {
				out = append(out, textBlock(text, part))
			}
		}
	}
	return out
}

// textBlock is _anthropic_text_block of a text and the cache_control of its holder, rebuilt in the only shape
// Anthropic accepts (_cache_control).
func textBlock(text string, holder map[string]any) map[string]any {
	block := map[string]any{"type": "text", "text": text}
	cc, ok := holder["cache_control"].(map[string]any)
	if !ok || cc["type"] != "ephemeral" {
		return block
	}
	switch cc["ttl"] {
	case "1h", "5m":
		block["cache_control"] = map[string]any{"type": "ephemeral", "ttl": cc["ttl"]}
	default:
		block["cache_control"] = map[string]any{"type": "ephemeral"}
	}
	return block
}

// countContent is _count_content: the image_url blocks of a content list, also inside a tool_result, as
// Anthropic's.
func countContent(content any) (any, error) {
	blocks, ok := content.([]any)
	if !ok {
		return content, nil
	}
	out := make([]any, len(blocks))
	for i, b := range blocks {
		block, err := countBlock(b)
		if err != nil {
			return nil, err
		}
		out[i] = block
	}
	return out, nil
}

// countBlock is _count_block.
func countBlock(b any) (any, error) {
	block, ok := b.(map[string]any)
	if !ok || block["type"] != "tool_result" {
		return countImage(b)
	}
	parts, ok := block["content"].([]any)
	if !ok {
		return b, nil
	}
	converted := make([]any, len(parts))
	for i, p := range parts {
		part, err := countImage(p)
		if err != nil {
			return nil, err
		}
		converted[i] = part
	}
	return with(block, "content", converted), nil
}

// countImage is _count_image: an image_url block as the Anthropic block convert_to_anthropic_image_obj and
// anthropic_content_element_factory make of it, its other fields kept. A URL that is not a data URL is refused: LiteLLM
// downloads it, which this proxy does not.
func countImage(b any) (any, error) {
	block, ok := b.(map[string]any)
	if !ok || block["type"] != "image_url" {
		return b, nil
	}
	imageURL, format, ok := imageURLOf(block["image_url"])
	if !ok {
		// ChatCompletionImageObject's validation fails inside LiteLLM's handler, which answers it 500
		return nil, translate.ServerError("CountTokens processing error: image_url is not a valid image_url object")
	}
	if strings.HasPrefix(imageURL, "http") {
		return nil, translate.BadRequest("image_url " + imageURL + " is not fetched by this proxy: send the image as a base64 data URL")
	}
	mediaType, data, ok := dataURL(imageURL)
	if !ok {
		return nil, translate.ServerError(`CountTokens processing error: Image url not in expected format. Example Expected input - "image_url": "data:image/jpeg;base64,{base64_image}".`)
	}
	if format != "" {
		mediaType = format
	} else {
		mediaType = strings.ReplaceAll(mediaType, `\/`, "/")
	}
	out := map[string]any{}
	for k, v := range block {
		if k != "type" && k != "image_url" {
			out[k] = v
		}
	}
	if isPDF(mediaType) {
		out["type"] = "document"
		out["source"] = map[string]any{"type": "base64", "media_type": "application/pdf", "data": data}
	} else {
		out["type"] = "image"
		out["source"] = map[string]any{"type": "base64", "media_type": mediaType, "data": data}
	}
	return out, nil
}

// imageURLOf is the url and format of a ChatCompletionImageObject's image_url (a string, or an object with a
// string url and optional string detail and format).
func imageURLOf(v any) (imageURL, format string, ok bool) {
	switch x := v.(type) {
	case string:
		return x, "", true
	case map[string]any:
		u, ok := x["url"].(string)
		if !ok {
			return "", "", false
		}
		for _, k := range []string{"detail", "format"} {
			if f, present := x[k]; present {
				if _, isStr := f.(string); !isStr {
					return "", "", false
				}
			}
		}
		format, _ := x["format"].(string)
		return u, format, true
	}
	return "", "", false
}

// dataURL is the media type and data convert_to_anthropic_image_obj reads from a data URL:
// url.split("data:")[1].split(";base64,").
func dataURL(s string) (mediaType, data string, ok bool) {
	parts := strings.Split(s, "data:")
	if len(parts) < 2 {
		return "", "", false
	}
	fields := strings.Split(parts[1], ";base64,")
	if len(fields) != 2 {
		return "", "", false
	}
	return fields[0], fields[1], true
}

// isPDF is is_pdf_media_type.
func isPDF(mediaType string) bool {
	bare, _, _ := strings.Cut(mediaType, ";")
	bare = strings.ToLower(strings.TrimSpace(bare))
	return bare == "application/pdf" || bare == "application/x-pdf"
}

// withoutCustomFields is tools_without_custom_field: for a Claude model a tool's boolean custom.defer_loading is
// hoisted onto the tool (unless the tool sets its own), and the rest of custom is kept unless parameters are dropped.
func withoutCustomFields(tools []any, hoist, drop bool) []any {
	out := make([]any, len(tools))
	for i, t := range tools {
		out[i] = withoutCustomField(t, hoist, drop)
	}
	return out
}

func withoutCustomField(t any, hoist, drop bool) any {
	tool, ok := t.(map[string]any)
	if !ok {
		return t
	}
	field, has := tool["custom"]
	if !has {
		return t
	}
	without := maps.Clone(tool)
	delete(without, "custom")
	custom, _ := field.(map[string]any)
	deferLoading, isBool := custom["defer_loading"].(bool)
	if _, own := tool["defer_loading"]; !hoist || own || !isBool {
		if drop {
			return without
		}
		return t
	}
	without["defer_loading"] = deferLoading
	unhoisted := maps.Clone(custom)
	delete(unhoisted, "defer_loading")
	if len(unhoisted) > 0 && !drop {
		without["custom"] = unhoisted
	}
	return without
}

// anthropicContextManagement is anthropic_context_management: OpenAI's list form as Anthropic's (the list itself
// when it maps to nothing), any other value as it is.
func anthropicContextManagement(cm any) any {
	if _, ok := cm.([]any); !ok {
		return cm
	}
	if mapped := anthropicmsg.MapOpenAIContextManagement(cm); mapped != nil {
		return mapped
	}
	return cm
}

// edits is _context_management_edits: the edits of an Anthropic context_management.
func edits(spec any) []any {
	m, ok := spec.(map[string]any)
	if !ok {
		return nil
	}
	list, _ := m["edits"].([]any)
	return list
}

// contextManagementWithEdits is context_management_with_edits: the context_management sent, nil without edits.
func contextManagementWithEdits(cm any) any {
	spec := anthropicContextManagement(cm)
	if len(edits(spec)) == 0 {
		return nil
	}
	return spec
}

// contextManagementBetas is context_management_betas: compact-2026-01-12 for a compact_20260112 edit,
// context-management-2025-06-27 for any other.
func contextManagementBetas(cm any) []string {
	var compact, other bool
	for _, e := range edits(anthropicContextManagement(cm)) {
		edit, ok := e.(map[string]any)
		if !ok {
			continue
		}
		if edit["type"] == compactEdit {
			compact = true
		} else {
			other = true
		}
	}
	var out []string
	if compact {
		out = append(out, compactEditBeta)
	}
	if other {
		out = append(out, contextManagementBeta)
	}
	return out
}

// thinkingBetas is AnthropicModelInfo.thinking_betas.
func thinkingBetas(thinking any) []string {
	t, ok := thinking.(map[string]any)
	if !ok {
		return nil
	}
	var out []string
	if (t["type"] == "adaptive" || t["type"] == "enabled") && t["display"] == "updates" {
		out = append(out, thinkingDisplayUpdatesBeta)
	}
	if _, ok := t["block_binding"]; ok {
		out = append(out, thinkingBindingControlsBeta)
	}
	return out
}

// carriesBlock reports whether a content block of messages is of type typ (and, for a compaction block, signed):
// carries_signed_compaction_block and carries_fallback_block.
func carriesBlock(messages []any, match func(map[string]any) bool) bool {
	for _, m := range messages {
		for _, b := range jsonvalue.List(jsonvalue.Map(m)["content"]) {
			if block, ok := b.(map[string]any); ok && match(block) {
				return true
			}
		}
	}
	return false
}

// betas is the anthropic-beta header get_count_tokens_headers sends: the token-counting beta and the betas the
// messages, the context_management and the thinking need, merged as merge_anthropic_beta_headers merges them
// (de-duplicated, sorted, joined by commas).
func betas(messages []any, cm, thinking any) string {
	all := []string{TokenCountingBeta}
	if carriesBlock(messages, func(b map[string]any) bool {
		s, ok := b["signature"].(string)
		return b["type"] == "compaction" && ok && s != ""
	}) {
		all = append(all, compactionBlockBeta)
	}
	if carriesBlock(messages, func(b map[string]any) bool { return b["type"] == "fallback" }) {
		all = append(all, fallbackBeta)
	}
	all = append(all, contextManagementBetas(cm)...)
	all = append(all, thinkingBetas(thinking)...)
	slices.Sort(all)
	return strings.Join(slices.Compact(all), ",")
}

// with is m with key set to v, m itself left as it is.
func with(m map[string]any, key string, v any) map[string]any {
	out := maps.Clone(m)
	out[key] = v
	return out
}

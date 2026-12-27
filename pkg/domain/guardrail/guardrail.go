// Package guardrail is the guardrail interface of meteor-llm, ported from LiteLLM's CustomGuardrail.
//
// A guardrail checks the request before it goes upstream (pre_call), while it is upstream
// (during_call) or the response (post_call). It sees the texts of a request or response through
// ApplyGuardrail (LiteLLM's apply_guardrail): it returns them unchanged to allow, returns rewritten
// texts to mask, or returns an error to block. The proxy extracts the texts of each API and writes the
// returned ones back (LiteLLM's unified guardrail).
package guardrail

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// EventHook is when a guardrail runs (LiteLLM's GuardrailEventHooks).
type EventHook string

const (
	PreCall     EventHook = "pre_call"
	DuringCall  EventHook = "during_call"
	PostCall    EventHook = "post_call"
	LoggingOnly EventHook = "logging_only"
)

var knownEventHooks = []EventHook{PreCall, DuringCall, PostCall, LoggingOnly}

// Mode is the `mode` of a guardrail: the events it runs on. An empty Mode runs on every event.
type Mode []EventHook

// NewMode returns the mode of the named event hooks.
func NewMode(values []string) (Mode, error) {
	out := make(Mode, 0, len(values))
	for _, v := range values {
		h := EventHook(strings.TrimSpace(v))
		if !slices.Contains(knownEventHooks, h) {
			return nil, fmt.Errorf("unknown guardrail mode %q (supported: pre_call, during_call, post_call, logging_only)", v)
		}
		out = append(out, h)
	}
	return out, nil
}

// Has reports whether the mode includes the event (an empty mode includes every event).
func (m Mode) Has(event EventHook) bool {
	return len(m) == 0 || slices.Contains(m, event)
}

// String joins the events with commas.
func (m Mode) String() string {
	parts := make([]string, len(m))
	for i, h := range m {
		parts[i] = string(h)
	}
	return strings.Join(parts, ",")
}

// modeValue is the mode as the config gives it: the event, or the list of them.
func (b *Base) modeValue() any {
	m := b.Mode
	if len(m) == 1 && !b.ModeList {
		return string(m[0])
	}
	out := make([]any, len(m))
	for i, h := range m {
		out[i] = string(h)
	}
	return out
}

// InputType says whether ApplyGuardrail checks the request or the response.
type InputType string

const (
	InputRequest  InputType = "request"
	InputResponse InputType = "response"
)

// Inputs are what a guardrail checks (LiteLLM's GenericGuardrailAPIInputs).
//
// Texts is the flat list of the texts of the request or response, in a fixed order the proxy uses to
// write them back: a guardrail that masks returns the same number of texts in the same order.
type Inputs struct {
	Texts []string `json:"texts,omitempty"`
	// Images are image URLs or data URLs found in the request.
	Images []string `json:"images,omitempty"`
	// Attachments are the request's images, the texts of its documents, and the content that is
	// neither (a file, audio, a document that is not text, an image given by file id), which a
	// guardrail cannot check. What a guardrail changes of them is not written back.
	Attachments []Attachment `json:"attachments,omitempty"`
	// Tools are the descriptions of the tools a request offers, and ToolCalls the calls of tools in it or in
	// the response, for a guardrail that checks them (Base.Tools). As with Texts, it returns the same number.
	Tools     []ToolTexts `json:"tools,omitempty"`
	ToolCalls []ToolCall  `json:"tool_calls,omitempty"`
	// Model is the model the client asked for.
	Model string `json:"model,omitempty"`
	// Latest are the positions of those of Texts that are of the user's last message, for a guardrail that
	// checks these alone (Scope.LatestUser); nil when that is not known, and all are checked.
	Latest []int `json:"-"`
	// Event is the event the guardrail runs on.
	Event EventHook `json:"-"`
}

// Attachment is one attachment of a request: an image, the text of a document, or else content that
// cannot be checked.
type Attachment struct {
	// Label says what it is, such as "input_file".
	Label string `json:"label"`
	// Image is an image given inline, as a data URL.
	Image string `json:"image,omitempty"`
	// Text is the text of a document, or the title and context of one that cannot be checked.
	Text string `json:"text,omitempty"`
	// Unscannable is whether it is more than its text, which cannot be checked.
	Unscannable bool `json:"unscannable,omitempty"`
}

// Guardrail is a guardrail (LiteLLM's CustomGuardrail with apply_guardrail).
type Guardrail interface {
	// Base is the configuration every guardrail shares.
	Base() *Base
	// ApplyGuardrail checks inputs. It returns the inputs (rewritten texts mask them) or an error that
	// blocks: a *hook.HTTPError, *hook.GuardrailRaisedError or *hook.ModifyResponseError.
	ApplyGuardrail(ctx context.Context, inputs Inputs, req *hook.Request, inputType InputType) (Inputs, error)
}

// ImageScanner is a guardrail that can check images on their own, as the apply_guardrail endpoint
// asks (LiteLLM's scan_images). An image sent to a guardrail that is no ImageScanner is refused,
// never let through unchecked. A scanner checks the request's text, not its messages.
type ImageScanner interface {
	Guardrail
	// ScanImages checks every image. It returns nil only when the guardrail gave a verdict on each
	// of them and blocked none; an *ImageNotScannedError when it could not check one.
	ScanImages(ctx context.Context, images []string, req *hook.Request, inputType InputType) error
}

// ImageNotScannedError is a guardrail that could not give a verdict on an image: its format, size
// or the guardrail's policy keep it from being checked.
type ImageNotScannedError struct {
	Detail string
}

func (e *ImageNotScannedError) Error() string { return e.Detail }

// Base is the configuration every guardrail shares (the CustomGuardrail constructor).
type Base struct {
	// Name is the guardrail_name: the name clients request it by.
	Name string
	// Provider names the implementation, for logs (e.g. "bedrock").
	Provider string
	// Mode is the events the guardrail runs on.
	Mode Mode
	// ModeList is whether the config writes Mode as a list, though it have one event.
	ModeList bool
	// DefaultOn runs the guardrail on every request; otherwise only on requests that name it.
	DefaultOn bool
	// MaskRequestContent and MaskResponseContent ask the guardrail to mask instead of block where it
	// can.
	MaskRequestContent  bool
	MaskResponseContent bool
	// LoggingOnlyScope is what a guardrail checks on logging_only: "input", "output", or both when
	// empty.
	LoggingOnlyScope string
	// LoggingOnlyContinue has it check the response though it refused the request, or failed to check it.
	LoggingOnlyContinue bool
	// Scope narrows what of a request it checks.
	Scope Scope
	// Tools has it check the texts of tools too.
	Tools ToolScans
	// Scanned remembers the texts of a session it let through, so that it checks only the new ones; nil to
	// check them all.
	Scanned *ScannedTexts
}

// Scope narrows what of a request a guardrail checks; the zero one is everything.
type Scope struct {
	// SkipSystem leaves out the system prompt and the messages of the role system, SkipTool the results of
	// tools.
	SkipSystem, SkipTool bool
	// OnlyToolResults leaves out everything but the results of tools.
	OnlyToolResults bool
	// LatestUser leaves out everything but the last message of the user.
	LatestUser bool
}

// validate refuses a scope that leaves nothing to check, in LiteLLM's words.
func (s Scope) validate(name string) error {
	switch {
	case s.OnlyToolResults && s.LatestUser:
		return fmt.Errorf("Guardrail %s: scan_only_tool_results is enabled, but this guardrail's role filtering never scans "+ //nolint:staticcheck // LiteLLM's words
			"tool results, so no request content would ever be scanned. Remove scan_only_tool_results or the guardrail's "+
			"role-filtering option.", name)
	case s.OnlyToolResults && s.SkipTool:
		return fmt.Errorf("Guardrail %s: scan_only_tool_results and skip_tool_message_in_guardrail are enabled together, which "+ //nolint:staticcheck // LiteLLM's words
			"excludes every message from scanning, so no request content would ever be scanned. Remove one of the two.", name)
	}
	return nil
}

// Validate checks that the mode only names events the implementation supports.
func (b Base) Validate(supported []EventHook) error {
	if b.Name == "" {
		return fmt.Errorf("guardrail_name is required")
	}
	for _, h := range b.Mode {
		if !slices.Contains(supported, h) {
			return fmt.Errorf("guardrail %s: mode %s is not supported (supported: %v)", b.Name, h, supported)
		}
	}
	if b.LoggingOnlyScope != "" && b.LoggingOnlyScope != "input" && b.LoggingOnlyScope != "output" {
		return fmt.Errorf("guardrail %s: logging_only_scope is input or output, not %q", b.Name, b.LoggingOnlyScope)
	}
	if err := b.Tools.validate(b); err != nil {
		return err
	}
	return b.Scope.validate(b.Name)
}

// ShouldRun reports whether the guardrail runs on the event for this request
// (CustomGuardrail.should_run_guardrail).
//
// A default_on guardrail runs on every request. Otherwise a guardrail with a mode runs only when the
// request names it in `guardrails` (the body root, else metadata and litellm_metadata), except on
// logging_only.
func (b Base) ShouldRun(req *hook.Request, event EventHook) bool {
	if b.DefaultOn {
		return b.Mode.Has(event)
	}
	if len(b.Mode) > 0 && event != LoggingOnly && !slices.Contains(requestedNames(req), b.Name) {
		return false
	}
	return b.Mode.Has(event)
}

// DynamicRequestBodyParams returns the `extra_body` the request passes to this guardrail
// (`"guardrails": [{"<name>": {"extra_body": {...}}}]`), or an empty map.
func (b Base) DynamicRequestBodyParams(req *hook.Request) map[string]any {
	for _, entry := range requestedEntries(req) {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		params, ok := m[b.Name].(map[string]any)
		if !ok {
			continue
		}
		if extra, ok := params["extra_body"].(map[string]any); ok {
			return extra
		}
	}
	return map[string]any{}
}

// requestedEntries is the request's `guardrails` list: the body root wins, else the lists in the
// request's metadata and in litellm_metadata together (CustomGuardrail.get_guardrail_from_metadata).
func requestedEntries(req *hook.Request) []any {
	if req == nil {
		return nil
	}
	if v, ok := req.Body["guardrails"].([]any); ok {
		return v
	}
	var out []any
	if meta, ok := req.Body["metadata"].(map[string]any); ok {
		if v, ok := meta["guardrails"].([]any); ok {
			out = append(out, v...)
		}
	}
	if v, ok := req.Metadata["guardrails"].([]any); ok {
		out = append(out, v...)
	}
	return out
}

// Named are the guardrails the request asks for by their names alone, whether they exist or not:
// LiteLLM reports them as applied once the pre_call guardrails ran.
func Named(req *hook.Request) []string {
	var names []string
	for _, entry := range requestedEntries(req) {
		if name, ok := entry.(string); ok {
			names = append(names, name)
		}
	}
	return names
}

func requestedNames(req *hook.Request) []string {
	var names []string
	for _, entry := range requestedEntries(req) {
		switch e := entry.(type) {
		case string:
			names = append(names, e)
		case map[string]any:
			for k := range e {
				names = append(names, k)
			}
		}
	}
	return names
}

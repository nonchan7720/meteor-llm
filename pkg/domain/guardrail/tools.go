package guardrail

import (
	"context"
	"fmt"
	"slices"
	"sync"
)

// ToolScans are the texts of tools a guardrail checks beside those of the messages; the zero one is none.
type ToolScans struct {
	// Calls has it check the calls of tools: their names and arguments (scan_tool_calls_as_text).
	Calls bool
	// Descriptions has it check what a request says of the tools it offers (scan_tool_descriptions_as_text).
	Descriptions bool
}

// validate refuses scans the guardrail would not make on its events, in LiteLLM's words.
func (s ToolScans) validate(b Base) error {
	if !b.Mode.Has(DuringCall) && !b.Scope.LatestUser {
		return nil
	}
	switch {
	case s.Descriptions:
		return fmt.Errorf("Guardrail %s: scan_tool_descriptions_as_text is only supported by the "+ //nolint:staticcheck // LiteLLM's words
			"panw_prisma_airs, presidio and bedrock guardrails, and on bedrock not with mode during_call or "+
			"experimental_use_latest_role_message_only. Remove it from this guardrail.", b.Name)
	case s.Calls:
		return fmt.Errorf("Guardrail %s: scan_tool_calls_as_text is only supported by the bedrock "+ //nolint:staticcheck // LiteLLM's words
			"guardrail, and not with mode during_call or experimental_use_latest_role_message_only. "+
			"Remove it from this guardrail.", b.Name)
	}
	return nil
}

// ToolCall is a call of a tool.
type ToolCall struct {
	Name string `json:"name,omitempty"`
	// Arguments are the text the call has them in, JSON or any other, or the JSON value itself.
	Arguments any `json:"arguments,omitempty"`
	// Masked is whether the guardrail rewrote Arguments, keeping their form.
	Masked bool `json:"-"`
}

// ToolTexts are the descriptions of one tool a request offers, and of its parameters.
type ToolTexts struct {
	Texts []string `json:"texts,omitempty"`
	// TooDeep is whether the tool is nested too deeply to find them all.
	TooDeep bool `json:"-"`
}

// Concurrently runs f for each of the numbers below n, at most limit at a time, and returns the error of the
// first of them that failed. What they record (see Record) is in their order.
func Concurrently(ctx context.Context, n, limit int, f func(ctx context.Context, i int) error) error {
	recorders, errs := make([]recorder, n), make([]error, n)
	slots := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i := range n {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			errs[i] = f(context.WithValue(ctx, recorderKey{}, &recorders[i]), i)
		})
	}
	wg.Wait()
	if r, ok := ctx.Value(recorderKey{}).(*recorder); ok {
		for _, one := range recorders {
			r.findings = append(r.findings, one.findings...)
		}
	}
	if i := slices.IndexFunc(errs, func(err error) bool { return err != nil }); i >= 0 {
		return errs[i]
	}
	return nil
}

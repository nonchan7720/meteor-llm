package complexityrouter_test

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/complexityrouter"
)

// jevRouter is a router whose classifier is a deployment answering with classify.
func jevRouter(t *testing.T, extra map[string]any, classify func(context.Context) (*complexityrouter.Answer, error)) *complexityrouter.Router {
	t.Helper()
	raw := map[string]any{
		"classifier_type":              "jev",
		"opensource_classifier_config": map[string]any{"deployment_name": "jev"},
		"tiers":                        map[string]any{"SIMPLE": "s", "MEDIUM": "m", "COMPLEX": "c", "REASONING": "r"},
		"context_compaction":           false,
	}
	maps.Copy(raw, extra)
	cfg, err := complexityrouter.ParseConfig(raw, "")
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	return complexityrouter.New("smart", cfg, complexityrouter.Env{
		Classify: func(ctx context.Context, _ complexityrouter.Question) (*complexityrouter.Answer, error) {
			return classify(ctx)
		},
		Targets:       []complexityrouter.Target{{Model: "jev-latest"}},
		OutputCeiling: func(string) (int, bool) { return 0, false },
		CountTokens:   func(s string) int { return len(s) / 4 },
		Intn:          func(int) int { return 0 },
	})
}

func ask(text string) complexityrouter.Request {
	return complexityrouter.Request{Surface: complexityrouter.SurfaceChat,
		Body: map[string]any{"messages": []any{map[string]any{"role": "user", "content": text}}}}
}

func answering(body string) func(context.Context) (*complexityrouter.Answer, error) {
	return func(context.Context) (*complexityrouter.Answer, error) {
		return &complexityrouter.Answer{Body: []byte(body)}, nil
	}
}

// TestAnswerValidation checks what of Jev's answer LiteLLM's response models refuse: a refused
// answer is the classifier's failure, which the heuristic takes over from.
func TestAnswerValidation(t *testing.T) {
	const answer = `{"model":"jev-1.14.0","answers":{"tier":{"type":"choice","choice":"SIMPLE","probabilities":{"SIMPLE":1.0}}}`
	cases := []struct {
		name, body, cause string
	}{
		{"valid", answer + `}`, "jev_classifier"},
		// json.loads refuses anything after the value, malformed or not
		{"trailing garbage", answer + `}x`, "heuristic_scorer"},
		{"trailing value", answer + `} {}`, "heuristic_scorer"},
		// the output count is a lax int: a whole float in the 64-bit range is one
		{"whole float output", answer + `,"usage":{"input_tokens":1,"output_tokens":3.0}}`, "jev_classifier"},
		// past the 64-bit range pydantic refuses it (int_parsing_size)
		{"huge output", answer + `,"usage":{"input_tokens":1,"output_tokens":1e30}}`, "heuristic_scorer"},
		{"output at 2^63", answer + `,"usage":{"input_tokens":1,"output_tokens":9223372036854775808.0}}`, "heuristic_scorer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := jevRouter(t, nil, answering(tc.body))
			if d := r.Route(context.Background(), ask("hello there")); d == nil || d.Cause != tc.cause {
				t.Fatalf("decision %+v, want cause %s", d, tc.cause)
			}
		})
	}
}

// TestLabelsFoldFully checks that tier labels compare as Python's str.casefold() does.
func TestLabelsFoldFully(t *testing.T) {
	// İ folds to i and a combining dot, so FİNE and FINE are different labels
	if _, err := complexityrouter.ParseConfig(map[string]any{
		"classifier_type":              "jev",
		"opensource_classifier_config": map[string]any{"deployment_name": "jev"},
		"context_compaction":           false,
		"tier_labels":                  map[string]any{"SIMPLE": "FİNE", "MEDIUM": "FINE"},
	}, ""); err != nil {
		t.Errorf("labels FİNE and FINE refused: %v", err)
	}
	// ﬀ folds to ff, so Jev's OFF names the label oﬀ
	r := jevRouter(t, map[string]any{"tier_labels": map[string]any{"SIMPLE": "oﬀ"}},
		answering(`{"answers":{"tier":{"type":"choice","choice":"OFF","probabilities":{"OFF":1.0}}}}`))
	if d := r.Route(context.Background(), ask("hello there")); d == nil || d.Cause != "jev_classifier" || d.Tier != "SIMPLE" {
		t.Fatalf("decision %+v, want SIMPLE by jev_classifier", d)
	}
}

// TestRequestEndingFirstLeavesTheBreakerClosed checks that a request whose own deadline ends the
// classifier call is not counted as the classifier's timeout, which would make the next requests
// skip the classifier.
func TestRequestEndingFirstLeavesTheBreakerClosed(t *testing.T) {
	calls := 0
	r := jevRouter(t, nil, func(ctx context.Context) (*complexityrouter.Answer, error) {
		calls++
		if calls == 1 {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return answering(`{"answers":{"tier":{"type":"choice","choice":"SIMPLE","probabilities":{"SIMPLE":1.0}}}}`)(ctx)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	r.Route(ctx, ask("hello there"))
	if d := r.Route(context.Background(), ask("hello there")); d == nil || d.Cause != "jev_classifier" || calls != 2 {
		t.Fatalf("after a request that ended first: decision %+v, %d classifier calls; want jev_classifier and 2", d, calls)
	}
}

// TestClassifierTimeoutFirstOpensTheBreaker checks that the classifier's own timeout opens the
// breaker even when the request ends after it, before the failure is recorded.
func TestClassifierTimeoutFirstOpensTheBreaker(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	r := jevRouter(t, map[string]any{
		"opensource_classifier_config": map[string]any{"deployment_name": "jev", "timeout_ms": 20},
	}, func(callCtx context.Context) (*complexityrouter.Answer, error) {
		calls++
		<-callCtx.Done()
		cancel() // the request ends after the classifier's timeout, before the router records it
		return nil, callCtx.Err()
	})
	r.Route(ctx, ask("hello there"))
	if d := r.Route(context.Background(), ask("hello there")); d == nil || calls != 1 {
		t.Fatalf("after the classifier's timeout: decision %+v, %d classifier calls; want the breaker open and 1", d, calls)
	}
}

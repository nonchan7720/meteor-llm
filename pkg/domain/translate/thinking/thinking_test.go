package thinking_test

import (
	"maps"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/thinking"
)

func TestTexts(t *testing.T) {
	t.Parallel()
	const blob = `[{"type":"redacted_thinking","data":"x"},{"type":"thinking","thinking":"one","signature":"s"},` +
		`{"type":"thinking","thinking":"unsigned"},{"type":"thinking","thinking":"","signature":"s"}]`
	for name, tc := range map[string]struct {
		encrypted string
		want      map[int]string
	}{
		"blocks":        {blob, map[int]string{1: "one", 2: "unsigned"}},
		"wrapped":       {"litellm_enc:bW9kZWw=;" + blob, map[int]string{1: "one", 2: "unsigned"}},
		"opaque":        {"gAAAAABabc", nil},
		"masked":        {`[{"type":"thinking","thinking":"one","signature":""}]`, map[int]string{0: "one"}},
		"none verified": {`[{"type":"thinking","thinking":"unsigned"}]`, nil},
		"empty":         {"", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := thinking.Texts(tc.encrypted); !maps.Equal(got, tc.want) {
				t.Errorf("Texts = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWithText(t *testing.T) {
	t.Parallel()
	const wrapped = `litellm_enc:bW9kZWw=;[{"signature":"s","thinking":"one","type":"thinking"},{"data":"x","type":"redacted_thinking"}]`
	got := thinking.WithText(wrapped, 0, "{NAME}")
	if want := `litellm_enc:bW9kZWw=;[{"type":"thinking","thinking":"{NAME}","signature":""},{"type":"redacted_thinking","data":"x"}]`; got != want {
		t.Errorf("WithText = %s, want %s", got, want)
	}
	if again := thinking.WithText(got, 0, "{X}"); thinking.Texts(again)[0] != "{X}" || !thinking.Masked(again) || thinking.Masked(wrapped) {
		t.Errorf("masked again: %s", again)
	}
	if kept := thinking.Decode(thinking.Unwrap(got)); len(kept) != 1 {
		t.Errorf("a masked block is sent back: %v", kept)
	}
	for _, index := range []int{-1, 1, 2} {
		if got := thinking.WithText(wrapped, index, "z"); got != wrapped {
			t.Errorf("WithText(%d) = %s, want it unchanged", index, got)
		}
	}
	if got := thinking.WithText("gAAAAABabc", 0, "z"); got != "gAAAAABabc" {
		t.Errorf("opaque content was changed: %s", got)
	}
}

func TestCompaction(t *testing.T) {
	t.Parallel()
	const wrapped = `litellm_enc:bW9kZWw=;{"type":"compaction","content":"what was said"}`
	if got, ok := thinking.Compaction(wrapped); !ok || got != "what was said" {
		t.Errorf("Compaction = %q, %v", got, ok)
	}
	if got, want := thinking.WithCompaction(wrapped, "{NAME}"), `litellm_enc:bW9kZWw=;{"content":"{NAME}","type":"compaction"}`; got != want {
		t.Errorf("WithCompaction = %s, want %s", got, want)
	}
	for _, other := range []string{"", "gAAAAABabc", `{"type":"compaction"}`, `{"type":"text","content":"x"}`} {
		if got, ok := thinking.Compaction(other); ok {
			t.Errorf("Compaction(%s) = %q", other, got)
		}
	}
	if got := thinking.WithCompaction("gAAAAABabc", "x"); got != "gAAAAABabc" {
		t.Errorf("opaque content was changed: %s", got)
	}
}

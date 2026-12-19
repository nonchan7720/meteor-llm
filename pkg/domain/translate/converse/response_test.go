package converse_test

import (
	"encoding/json"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/converse"
)

func TestReportedTotal(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		resp map[string]any
		want int
	}{
		{map[string]any{"usage": map[string]any{"inputTokens": json.Number("40"), "totalTokens": json.Number("55")}}, 55},
		{map[string]any{"usage": map[string]any{"inputTokens": json.Number("40")}}, 0},
		{map[string]any{"usage": map[string]any{"totalTokens": true}}, 0},
		{map[string]any{}, 0},
	} {
		if got := converse.ReportedTotal(tt.resp); got != tt.want {
			t.Errorf("ReportedTotal(%v) = %d, want %d", tt.resp, got, tt.want)
		}
	}
}

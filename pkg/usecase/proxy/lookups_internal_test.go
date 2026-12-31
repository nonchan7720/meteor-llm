package proxy

import (
	"strconv"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// A client may name any model: only the config's groups are kept.
func TestJudgedModels(t *testing.T) {
	t.Parallel()
	deployments := llm.NewDeployments([]llm.Deployment{{ModelName: "gpt", ID: "gpt", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o"}})
	s := New(deployments, nil, nil, nil, WithModelInfoServers(nil, cost.ServerSettings{CacheSize: cost.DefaultCacheSize}))
	s.judgeZeroCost(t.Context(), "gpt")
	for i := range 100 {
		s.judgeZeroCost(t.Context(), "none-"+strconv.Itoa(i))
	}
	if len(s.calls.judged) != 1 || !s.calls.judged["gpt"] {
		t.Errorf("kept %v, want gpt alone", s.calls.judged)
	}
}

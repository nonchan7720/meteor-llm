package router

import (
	"fmt"
	"net/http"
	"sync"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// load is the calls in flight in the process: by model group and deployment, which least-busy
// picks by (LiteLLM's {group}_request_count:{id}), and by deployment, which its
// max_parallel_requests bounds.
type load struct {
	mu sync.Mutex
	// inGroup are the calls in flight by group and deployment id.
	inGroup map[groupDeployment]int
	// inDeployment are the calls in flight by deployment id.
	inDeployment map[string]int
}

type groupDeployment struct{ group, id string }

func newLoad() *load {
	return &load{inGroup: map[groupDeployment]int{}, inDeployment: map[string]int{}}
}

// start picks a deployment of the candidates with choose and counts a call to it in flight, at
// once, so concurrent picks see each other. It returns the deployment and the function that ends
// the call; a deployment whose slots are all in use refuses the call with LiteLLM's 429, and the
// error of a choose that picked none is returned as it is.
func (l *load) start(group string, candidates []llm.Deployment, choose func(inFlight []int) (int, error), limit func(llm.Deployment) int) (llm.Deployment, func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	counts := make([]int, len(candidates))
	for i, d := range candidates {
		counts[i] = l.inGroup[groupDeployment{group, d.ID}]
	}
	i, err := choose(counts)
	if err != nil {
		return llm.Deployment{}, nil, err
	}
	d := candidates[i]
	if n := limit(d); n != 0 && l.inDeployment[d.ID] >= n {
		return d, nil, Unsent(&hook.ProxyError{
			StatusCode: http.StatusTooManyRequests,
			Type:       "throttling_error",
			Message: fmt.Sprintf("Deployment %s of model group %s has all its max_parallel_requests=%d slots in use: "+
				"raise max_parallel_requests (or the rpm or tpm it is derived from) for this deployment.", d.ID, d.ModelName, n),
		})
	}
	key := groupDeployment{group, d.ID}
	l.inGroup[key]++
	l.inDeployment[d.ID]++
	return d, sync.OnceFunc(func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.inGroup[key]--
		l.inDeployment[d.ID]--
		if l.inGroup[key] == 0 {
			delete(l.inGroup, key)
		}
		if l.inDeployment[d.ID] == 0 {
			delete(l.inDeployment, d.ID)
		}
	}), nil
}

// leastBusy is the first of the fewest calls in flight: LiteLLM breaks ties by the group's order.
func leastBusy(inFlight []int) int {
	best := 0
	for i, n := range inFlight {
		if n < inFlight[best] {
			best = i
		}
	}
	return best
}

// parallelLimit is how many calls the deployment may have in flight: its own limit, else the
// router's default; 0 for no limit. A negative limit refuses every call, as LiteLLM's does.
func (r *Router) parallelLimit(d llm.Deployment) int {
	if n := d.Routing.MaxParallelRequests; n != nil {
		return *n
	}
	return r.settings.DefaultMaxParallelRequests
}

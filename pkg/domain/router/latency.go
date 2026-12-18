package router

import (
	"math"
	"slices"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// Latency-based routing's defaults and the penalty of a timeout (LiteLLM's).
const (
	defaultLatencyTTL      = time.Hour
	defaultLatencyListSize = 10
	timeoutPenalty         = 1000.0
)

// latencies are what latency-based routing learns of the deployments, by the model group a call
// asked for (LiteLLM's {group}_map): each one's latest latencies and times to first token, and the
// calls and tokens it served this minute.
type latencies struct {
	mu     sync.Mutex
	groups map[string]*latencyGroup
}

type latencyGroup struct {
	// expires is when the group's samples are forgotten: ttl after the first, as LiteLLM's cache
	// keeps the expiry a key was first written with.
	expires     time.Time
	deployments map[string]*latencySamples
}

type latencySamples struct {
	// latency are seconds per output token (seconds when the response reported no output tokens);
	// ttft are the seconds to first token of streams. Both keep the latest samples only.
	latency, ttft []float64
	// minute is the minute tpm and rpm count, in Unix minutes.
	minute   int64
	tpm, rpm int
}

func newLatencies() *latencies { return &latencies{groups: map[string]*latencyGroup{}} }

func (a StrategyArgs) latencyTTL() time.Duration {
	if a.TTL > 0 {
		return a.TTL
	}
	return defaultLatencyTTL
}

func (a StrategyArgs) latencyListSize() int {
	if a.MaxLatencyListSize > 0 {
		return a.MaxLatencyListSize
	}
	return defaultLatencyListSize
}

// samples are the deployment's samples in the group, created if missing; the group starts over
// once it expired.
func (l *latencies) samples(group, id string, now time.Time, args StrategyArgs) *latencySamples {
	g := l.groups[group]
	if g == nil || !now.Before(g.expires) {
		g = &latencyGroup{expires: now.Add(args.latencyTTL()), deployments: map[string]*latencySamples{}}
		l.groups[group] = g
	}
	s := g.deployments[id]
	if s == nil {
		s = &latencySamples{}
		g.deployments[id] = s
	}
	return s
}

// served records a call the deployment served: its latency, its time to first token if it was
// streamed (nil otherwise), and its tokens in the minute's counts.
func (l *latencies) served(group, id string, latency float64, ttft *float64, tokens int, now time.Time, args StrategyArgs) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.samples(group, id, now, args)
	size := args.latencyListSize()
	s.latency = keepLatest(s.latency, latency, size)
	if ttft != nil {
		s.ttft = keepLatest(s.ttft, *ttft, size)
	}
	if m := unixMinute(now); s.minute != m {
		s.minute, s.tpm, s.rpm = m, 0, 0
	}
	s.tpm += tokens
	s.rpm++
}

// timedOut records a call the deployment timed out on: a latency so high it leaves the lowest
// band until newer samples push it out.
func (l *latencies) timedOut(group, id string, now time.Time, args StrategyArgs) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.samples(group, id, now, args)
	s.latency = keepLatest(s.latency, timeoutPenalty, args.latencyListSize())
}

func keepLatest(samples []float64, v float64, size int) []float64 {
	samples = append(samples, v)
	if len(samples) > size {
		samples = slices.Delete(samples, 0, len(samples)-size)
	}
	return samples
}

func unixMinute(t time.Time) int64 { return t.Unix() / 60 }

// choose is latency-based routing's pick among the candidates: of those whose rpm and tpm (0 for
// none) leave room for the call this minute, one at random within the buffer of the lowest
// latency; ok false when none has room. A deployment with no samples has latency 0, so each is
// tried before the ones already measured. A streamed call ranks the deployments that have times
// to first token by those.
func (l *latencies) choose(group string, candidates []llm.Deployment, stream bool, inputTokens int, now time.Time, args StrategyArgs, random func() float64) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var deployments map[string]*latencySamples
	if g := l.groups[group]; g != nil && now.Before(g.expires) {
		deployments = g.deployments
	}
	minute := unixMinute(now)
	type ranked struct {
		index   int
		latency float64
	}
	var room []ranked
	for i, d := range candidates {
		s := deployments[d.ID]
		if s == nil {
			s = &latencySamples{}
		}
		tpm, rpm := 0, 0
		if s.minute == minute {
			tpm, rpm = s.tpm, s.rpm
		}
		if float64(tpm+inputTokens) > limitOrInf(d.Routing.TPM) || float64(rpm+1) > limitOrInf(d.Routing.RPM) {
			continue
		}
		room = append(room, ranked{i, s.rank(stream, args.TTFTPercentile)})
	}
	if len(room) == 0 {
		return 0, false
	}
	lowest := slices.MinFunc(room, func(a, b ranked) int { return cmpFloat(a.latency, b.latency) }).latency
	// a negative buffer leaves no deployment in the band: then any deployment with room will do
	band := slices.DeleteFunc(slices.Clone(room), func(x ranked) bool { return x.latency > lowest+lowest*args.LowestLatencyBuffer })
	if len(band) == 0 {
		band = room
	}
	return band[int(random()*float64(len(band)))].index, true
}

// limitOrInf is a latency-based routing limit: 0 and unset are none.
func limitOrInf(limit *float64) float64 {
	if limit == nil || *limit == 0 {
		return math.Inf(1)
	}
	return *limit
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// rank is the latency the deployment is ranked by: for a stream, the percentile (else the mean)
// of its times to first token when it has any; else the mean of its latencies; 0 with no samples.
// The two are in different units, as LiteLLM's are.
func (s *latencySamples) rank(stream bool, percentile float64) float64 {
	if stream {
		if ttft := usable(s.ttft); len(ttft) > 0 {
			if percentile > 0 {
				slices.Sort(ttft)
				return ttft[int(math.Ceil(float64(len(ttft))*percentile))-1]
			}
			return mean(ttft)
		}
	}
	return mean(usable(s.latency))
}

// usable are the samples that are finite and not negative.
func usable(samples []float64) []float64 {
	out := make([]float64, 0, len(samples))
	for _, v := range samples {
		if v >= 0 && !math.IsInf(v, 1) {
			out = append(out, v)
		}
	}
	return out
}

func mean(samples []float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	var sum float64
	for _, v := range samples {
		sum += v
	}
	return sum / float64(len(samples))
}

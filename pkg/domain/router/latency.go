package router

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
	"github.com/nonchan7720/meteor-llm/pkg/shared/safego"
)

// Latency-based routing's defaults and the penalty of a timeout (LiteLLM's).
const (
	defaultLatencyTTL      = time.Hour
	defaultLatencyListSize = 10
	timeoutPenalty         = 1000.0
	// sharedLatencyTTL is how long the samples of a group read from the shared state are kept: the
	// time to live of LiteLLM's in-memory cache, which a value it reads from Redis gets.
	sharedLatencyTTL = 10 * time.Minute
)

// latencies are what latency-based routing learns of the deployments, by the model group a call
// asked for (LiteLLM's {group}_map): each one's latest latencies and times to first token, and the
// calls and tokens it served this minute. With a shared state it shares them as LiteLLM does:
// each instance writes the whole group of what it learned, and starts from what was written when
// it has learned nothing of the group yet, so in effect each instance routes on its own samples.
type latencies struct {
	mu     sync.Mutex
	groups map[string]*latencyGroup
	// shared are the samples every instance writes; nil for none. They are written only once
	// latency-based routing is in use, as LiteLLM learns only for the strategies it built.
	shared sharedLatencies
	inUse  atomic.Bool
	// unwritten is the latest encoding of each group not yet written to the shared state; writing
	// has the groups being written. One write of a group at a time keeps the latest written last.
	unwritten map[string]latencyWrite
	writing   map[string]bool
	// background runs the writes to the shared state.
	background func(func())
}

type latencyWrite struct {
	ctx   context.Context
	value string
	ttl   time.Duration
}

// sharedLatencies is a state that shares latency-based routing's samples with the proxy's other
// instances, as LiteLLM's encoded {group}_map.
type sharedLatencies interface {
	// Latencies reads the group's samples; ok false when there are none or they cannot be read.
	Latencies(ctx context.Context, group string) (string, bool)
	// SetLatencies writes the group's samples for ttl (in whole seconds).
	SetLatencies(ctx context.Context, group, value string, ttl time.Duration)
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

func newLatencies() *latencies {
	return &latencies{
		groups: map[string]*latencyGroup{}, unwritten: map[string]latencyWrite{}, writing: map[string]bool{},
		background: safego.Go,
	}
}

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
func (l *latencies) served(ctx context.Context, group, id string, latency float64, ttft *float64, tokens int, now time.Time, args StrategyArgs) {
	l.mu.Lock()
	defer l.share(ctx, group, args)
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
// Like LiteLLM it starts from the shared samples when it has none of the group.
func (l *latencies) timedOut(ctx context.Context, group, id string, now time.Time, args StrategyArgs) {
	l.load(ctx, group, now)
	l.mu.Lock()
	defer l.share(ctx, group, args)
	defer l.mu.Unlock()
	s := l.samples(group, id, now, args)
	s.latency = keepLatest(s.latency, timeoutPenalty, args.latencyListSize())
}

// share writes the group's samples to the shared state in the background, as they are now.
func (l *latencies) share(ctx context.Context, group string, args StrategyArgs) {
	if l.shared == nil || !l.inUse.Load() {
		return
	}
	l.mu.Lock()
	g := l.groups[group]
	if g == nil {
		l.mu.Unlock()
		return
	}
	l.unwritten[group] = latencyWrite{context.WithoutCancel(ctx), g.encode(), args.latencyTTL()}
	start := !l.writing[group]
	l.writing[group] = true
	l.mu.Unlock()
	if start {
		l.background(func() { l.write(group) })
	}
}

// write writes the group's latest samples until none are left unwritten.
func (l *latencies) write(group string) {
	for {
		l.mu.Lock()
		w, ok := l.unwritten[group]
		delete(l.unwritten, group)
		if !ok {
			delete(l.writing, group)
			l.mu.Unlock()
			return
		}
		l.mu.Unlock()
		l.shared.SetLatencies(w.ctx, group, w.value, w.ttl)
	}
}

// load starts the group from the shared samples when the instance has none of it (LiteLLM's read
// through its in-memory cache).
func (l *latencies) load(ctx context.Context, group string, now time.Time) {
	if l.shared == nil || l.has(group, now) {
		return
	}
	value, ok := l.shared.Latencies(ctx, group)
	if !ok {
		return
	}
	deployments, err := decodeLatencies(value, now)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	// samples learned meanwhile are the instance's own, and stay
	if g := l.groups[group]; g == nil || !now.Before(g.expires) {
		l.groups[group] = &latencyGroup{expires: now.Add(sharedLatencyTTL), deployments: deployments}
	}
}

func (l *latencies) has(group string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	g := l.groups[group]
	return g != nil && now.Before(g.expires)
}

// latencyMinute is the key of a minute's counts in LiteLLM's map: the minute in local time.
const latencyMinute = "2006-01-02-15-04"

// encode is the group as LiteLLM writes its {group}_map: json.dumps of a dict by deployment id of
// the latencies, the times to first token and the counts of the minute (in local time).
func (g *latencyGroup) encode() string {
	var b strings.Builder
	b.WriteByte('{')
	for i, id := range slices.Sorted(maps.Keys(g.deployments)) {
		if i > 0 {
			b.WriteString(", ")
		}
		pytext.EncodeJSON(&b, id, ", ", ": ", true)
		b.WriteString(": {")
		s := g.deployments[id]
		var fields []string
		if s.latency != nil {
			fields = append(fields, `"latency_normalized": `+floats(s.latency))
		}
		if s.ttft != nil {
			fields = append(fields, `"time_to_first_token_seconds": `+floats(s.ttft))
		}
		if s.minute != 0 {
			minute := time.Unix(s.minute*60, 0).Local().Format(latencyMinute)
			fields = append(fields, `"`+minute+`": {"tpm": `+strconv.Itoa(s.tpm)+`, "rpm": `+strconv.Itoa(s.rpm)+`}`)
		}
		b.WriteString(strings.Join(fields, ", "))
		b.WriteByte('}')
	}
	b.WriteByte('}')
	return b.String()
}

func floats(fs []float64) string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = pytext.FloatRepr(f)
	}
	return "[" + strings.Join(out, ", ") + "]"
}

var errBadLatencies = errors.New("not a latency map")

// decodeLatencies reads a {group}_map as LiteLLM writes it: JSON, or a Python dict's repr (its
// sync path). Of the minutes' counts only now's are kept.
func decodeLatencies(value string, now time.Time) (map[string]*latencySamples, error) {
	var v any
	d := json.NewDecoder(strings.NewReader(value))
	d.UseNumber()
	if err := d.Decode(&v); err != nil || d.More() {
		if v, err = pytext.Literal(value); err != nil {
			return nil, err
		}
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errBadLatencies
	}
	minute := now.Local().Format(latencyMinute)
	out := make(map[string]*latencySamples, len(m))
	for id, e := range m {
		fields, ok := e.(map[string]any)
		if !ok {
			return nil, errBadLatencies
		}
		s := &latencySamples{}
		var ok1, ok2 bool
		s.latency, ok1 = numbers(fields["latency_normalized"])
		s.ttft, ok2 = numbers(fields["time_to_first_token_seconds"])
		if !ok1 || !ok2 {
			return nil, errBadLatencies
		}
		if counts, ok := fields[minute].(map[string]any); ok {
			tpm, _ := pytext.Int(counts["tpm"])
			rpm, _ := pytext.Int(counts["rpm"])
			s.minute, s.tpm, s.rpm = unixMinute(now), int(tpm), int(rpm)
		}
		out[id] = s
	}
	return out, nil
}

// numbers are a list's numbers; ok false for anything else but no list at all.
func numbers(v any) ([]float64, bool) {
	if v == nil {
		return nil, true
	}
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]float64, len(list))
	for i, e := range list {
		if out[i], ok = jsonvalue.Float(e); !ok {
			return nil, false
		}
	}
	return out, true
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

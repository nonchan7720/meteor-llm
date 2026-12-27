package threads

import (
	"container/heap"
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

const (
	// keyPrefix and claimTTL are the hook's _OWNER_KEY_PREFIX and _OWNER_TTL_SECONDS.
	keyPrefix = "anthropic_message_thread_owner:"
	claimTTL  = time.Hour
	// readTTL is how long an owner read from Redis is kept in the process (InMemoryCache's default).
	readTTL = 10 * time.Minute
	// maxOwners is the most owners a process keeps (InternalUsageCache's max_size_in_memory): past it,
	// those that expire first are forgotten, and their threads with them.
	maxOwners = 20_000
)

// Binding is who a message was made for, and the anthropic-beta header it was made with.
type Binding struct {
	Owner         string
	AnthropicBeta string
}

// text is b as LiteLLM writes it in Redis.
func (b Binding) text() string {
	beta := "null"
	if b.AnthropicBeta != "" {
		beta = pytext.Dumps(b.AnthropicBeta)
	}
	return `{"owner": ` + pytext.Dumps(b.Owner) + `, "anthropic_beta": ` + beta + `}`
}

// parseBinding reads a Binding Redis holds; false for anything else, which owns nothing.
func parseBinding(text string) (Binding, bool) {
	var v struct {
		Owner         *string `json:"owner"`
		AnthropicBeta *string `json:"anthropic_beta"`
	}
	if err := json.Unmarshal([]byte(text), &v); err != nil || v.Owner == nil {
		return Binding{}, false
	}
	b := Binding{Owner: *v.Owner}
	if v.AnthropicBeta != nil {
		b.AnthropicBeta = *v.AnthropicBeta
	}
	return b, true
}

// Shared is a store the proxy's instances share the owners through.
type Shared interface {
	// Get is the value of key; false when there is none.
	Get(ctx context.Context, key string) (string, bool, error)
	// SetNX sets key for ttl unless it has a value.
	SetNX(ctx context.Context, key, value string, ttl time.Duration) error
}

// Owners remembers who each message was made for: in the process, and in the shared store if any
// (LiteLLM's internal usage cache, a DualCache).
type Owners struct {
	shared Shared
	now    func() time.Time

	mu     sync.Mutex
	owners map[string]owned
	expiry expiries
}

type owned struct {
	Binding
	until time.Time
}

// Option sets up Owners.
type Option func(*Owners)

// WithShared shares the owners through s.
func WithShared(s Shared) Option { return func(o *Owners) { o.shared = s } }

// WithClock makes the owners expire by now.
func WithClock(now func() time.Time) Option { return func(o *Owners) { o.now = now } }

// NewOwners remembers no message yet.
func NewOwners(opts ...Option) *Owners {
	o := &Owners{now: time.Now, owners: map[string]owned{}}
	for _, opt := range opts {
		opt(o)
	}
	return o
}

// binding is who owns a message. A shared store that fails knows no owner, so the thread is refused.
func (o *Owners) binding(ctx context.Context, messageID string) (Binding, bool) {
	key := keyPrefix + messageID
	o.mu.Lock()
	kept, ok := o.owners[key]
	o.mu.Unlock()
	if ok && !o.now().After(kept.until) {
		return kept.Binding, true
	}
	if o.shared == nil {
		return Binding{}, false
	}
	text, found, err := o.shared.Get(ctx, key)
	if err != nil || !found {
		return Binding{}, false
	}
	b, ok := parseBinding(text)
	if ok {
		o.keep(key, b, readTTL)
	}
	return b, ok
}

// claim makes b the binding of a message no one owns yet: the first claim wins, in the shared store
// too. One that fails leaves the claim to this process.
func (o *Owners) claim(ctx context.Context, messageID string, b Binding) {
	if _, taken := o.binding(ctx, messageID); taken {
		return
	}
	key := keyPrefix + messageID
	if o.shared != nil {
		if err := o.shared.SetNX(ctx, key, b.text(), claimTTL); err == nil {
			if text, found, err := o.shared.Get(ctx, key); err == nil && found {
				first, ok := parseBinding(text)
				if !ok {
					return
				}
				b = first
			}
		}
	}
	o.keep(key, b, claimTTL)
}

// keep holds b in the process for ttl, forgetting what expired, then what expires first when it is
// full (InMemoryCache.evict_cache). A binding still held keeps its time.
func (o *Owners) keep(key string, b Binding, ttl time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := o.now()
	for len(o.expiry) > 0 && !o.expiry[0].until.After(now) {
		o.forgetFirst()
	}
	if kept, ok := o.owners[key]; ok {
		o.owners[key] = owned{b, kept.until}
		return
	}
	for len(o.owners) >= maxOwners {
		o.forgetFirst()
	}
	until := now.Add(ttl)
	o.owners[key] = owned{b, until}
	heap.Push(&o.expiry, expiring{key, until})
}

func (o *Owners) forgetFirst() {
	delete(o.owners, heap.Pop(&o.expiry).(expiring).key)
}

type expiring struct {
	key   string
	until time.Time
}

// expiries is a heap of the kept bindings, the first to expire first.
type expiries []expiring

func (e expiries) Len() int           { return len(e) }
func (e expiries) Less(i, j int) bool { return e[i].until.Before(e[j].until) }
func (e expiries) Swap(i, j int)      { e[i], e[j] = e[j], e[i] }
func (e *expiries) Push(x any)        { *e = append(*e, x.(expiring)) }
func (e *expiries) Pop() any {
	old := *e
	last := old[len(old)-1]
	*e = old[:len(old)-1]
	return last
}

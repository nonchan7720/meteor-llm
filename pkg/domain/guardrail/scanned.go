package guardrail

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
)

// ScannedTTL is how long a session's checked texts are remembered, unless
// GUARDRAIL_SCANNED_MESSAGES_CACHE_TTL_SECONDS says.
const ScannedTTL = 24 * time.Hour

// maxScanned is how many texts of a session are remembered. Those past it are checked each time.
const maxScanned = 5000

// TextStore keeps values under keys for a while: in the process, or in a Redis the proxies share.
type TextStore interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
}

// ScannedTexts remembers the texts of each session of a key that a guardrail let through, by their hashes, so that it
// checks only the new ones of the session's next request (only_scan_new_messages). A nil one remembers none.
type ScannedTexts struct {
	store     TextStore
	ttl       time.Duration
	guardrail string
	// what it remembers: texts, or tool_calls
	what string
}

// NewScannedTexts remembers in store for ttl the texts that the guardrail let through, which it names with its
// Fingerprint.
func NewScannedTexts(store TextStore, ttl time.Duration, guardrail string) *ScannedTexts {
	return &ScannedTexts{store: store, ttl: ttl, guardrail: guardrail, what: "texts"}
}

// OfToolCalls is s for the calls of tools, which are remembered apart from the texts.
func (s *ScannedTexts) OfToolCalls() *ScannedTexts {
	if s == nil {
		return nil
	}
	calls := *s
	calls.what = "tool_calls"
	return &calls
}

// New returns those of texts that were not let through before in the session of req. It is false when that
// is not known, as the request names no session or the store does not answer: all of them must be checked.
func (s *ScannedTexts) New(ctx context.Context, req *hook.Request, event EventHook, texts []string) ([]string, bool) {
	session := s.session(req, event)
	if session == "" || len(texts) == 0 {
		return nil, false
	}
	scanned, err := s.scanned(ctx, session)
	if err != nil {
		return nil, false
	}
	known := setOf(scanned)
	return slices.DeleteFunc(slices.Clone(texts), func(text string) bool { return known[hash(text)] }), true
}

// Passed remembers that the guardrail let texts through. A store that does not keep them has them checked
// again.
func (s *ScannedTexts) Passed(ctx context.Context, req *hook.Request, event EventHook, texts []string) {
	session := s.session(req, event)
	if session == "" || s.ttl <= 0 {
		return
	}
	scanned, err := s.scanned(ctx, session)
	if err != nil {
		return
	}
	known := setOf(scanned)
	for _, text := range texts {
		if h := hash(text); !known[h] && len(scanned) < maxScanned {
			known[h], scanned = true, append(scanned, h)
		}
	}
	if value, err := json.Marshal(scanned); err == nil {
		_ = s.store.Set(ctx, s.key(session), value, s.ttl)
	}
}

func (s *ScannedTexts) session(req *hook.Request, event EventHook) string {
	if s == nil || req == nil {
		return ""
	}
	session := SessionOf(req, event)
	if session == "" {
		return ""
	}
	// the client chooses the id: with that of another key's it must not learn what was sent there
	return req.Auth.APIKeyHash + ":" + session
}

// credentials are the parameters that say who asks, not what is checked. A parameter that is not known counts as a
// setting: at worst a text is checked again.
var credentials = []string{
	"api_key", "aws_access_key_id", "aws_secret_access_key", "aws_session_token", "aws_web_identity_token", "aws_external_id",
}

// Fingerprint tells the guardrail b with params from one that is set otherwise, but for its credentials. What one let
// through is not known to pass the other, though they have the same name.
func (b Base) Fingerprint(params Params) (string, error) {
	b.Scanned = nil
	kept := maps.Clone(params)
	maps.DeleteFunc(kept, func(name string, _ any) bool { return slices.Contains(credentials, name) })
	set, err := json.Marshal([]any{b, kept})
	if err != nil {
		return "", err
	}
	return hash(string(set)), nil
}

func (s *ScannedTexts) key(session string) string {
	return "guardrail_scanned_" + s.what + ":" + s.guardrail + ":" + session
}

func (s *ScannedTexts) scanned(ctx context.Context, session string) ([]string, error) {
	value, ok, err := s.store.Get(ctx, s.key(session))
	if err != nil || !ok {
		return nil, err
	}
	var hashes []string
	if json.Unmarshal(value, &hashes) != nil {
		return nil, nil
	}
	return hashes, nil
}

func setOf(hashes []string) map[string]bool {
	set := make(map[string]bool, len(hashes))
	for _, h := range hashes {
		set[h] = true
	}
	return set
}

func hash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// SessionOf is the session a request is part of, as LiteLLM's proxy gives it to a guardrail: the one its
// headers name (see spend.ChainID), else the one in the user_id of its metadata (Claude Code's), in
// litellm_session_id, in the W3C baggage header, or in its metadata. Empty for none.
//
// A logging_only guardrail does not see litellm_session_id, so it checks all of such a request.
//
// A call of a guardrail alone is part of the one its metadata names, as LiteLLM reads no other of it.
func SessionOf(req *hook.Request, event EventHook) string {
	metadata, _ := req.Body["metadata"].(map[string]any)
	own, _ := metadata["session_id"].(string)
	if req.CallType == hook.CallTypePassThrough {
		return own
	}
	if id := spend.ChainID(req.Headers); id != "" {
		return id
	}
	if id := userSession(metadata["user_id"]); id != "" {
		return id
	}
	if id, ok := req.Body["litellm_session_id"].(string); ok && id != "" {
		if event == LoggingOnly {
			return ""
		}
		return id
	}
	// the client's own wins over the baggage of its tracing
	litellm, _ := req.Metadata["session_id"].(string)
	if own == "" && (litellm == "" || req.CallType == hook.CallTypeCompletion) {
		if id := baggageSession(req.Headers.Get("baggage")); id != "" {
			return id
		}
	}
	if own != "" {
		return own
	}
	return litellm
}

// userSessionID is what a session in a user_id looks like.
var userSessionID = regexp.MustCompile(`^[a-zA-Z0-9_\-]+$`)

// userSession is the session in the user_id of a request's metadata: its session_id, or what follows
// "_session_" (_get_anthropic_session_id_from_metadata).
func userSession(userID any) string {
	id := ""
	switch u := userID.(type) {
	case map[string]any:
		id, _ = u["session_id"].(string)
	case string:
		if _, after, ok := strings.CutLast(u, "_session_"); ok {
			id = after
		}
	}
	if !userSessionID.MatchString(id) {
		return ""
	}
	return id
}

func baggageSession(baggage string) string {
	for pair := range strings.SplitSeq(baggage, ",") {
		if key, value, _ := strings.Cut(strings.TrimSpace(pair), "="); strings.TrimSpace(key) == "session.id" && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

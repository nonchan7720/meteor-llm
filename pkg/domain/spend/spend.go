// Package spend tracks what calls cost by the cost keys their client names, and holds each to the
// budget the master key sets for it.
//
// A client names the keys in a header, comma-separated (x-meteor-cost-keys: project,session), and the
// value of each in a header suffixed with the key (x-meteor-cost-project: proj-a). The cost of the
// call is added to the spend of each (key, value) scope. A budget (max_budget, in USD, optionally
// reset every budget_duration) is set for one scope, or for every value of a key; a call to a scope
// whose spend has reached its budget is refused.
package spend

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/secret"
)

// Default header names.
const (
	DefaultKeysHeader   = "x-meteor-cost-keys"
	DefaultHeaderPrefix = "x-meteor-cost-"
)

// MaxLength is the most characters a key or a value holds.
const MaxLength = 255

// Scope is what spend is tracked by: a cost key and its value.
type Scope struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

func (s Scope) String() string { return s.Key + "=" + s.Value }

// Headers are the request headers that name a call's scopes.
type Headers struct {
	// Keys names the header listing the cost keys; Prefix starts the header of each key's value.
	Keys, Prefix string
}

// DefaultHeaders are the headers clients name their scopes with unless configured otherwise.
func DefaultHeaders() Headers { return Headers{Keys: DefaultKeysHeader, Prefix: DefaultHeaderPrefix} }

// InvalidError is a request whose cost headers cannot be read.
type InvalidError struct{ Message string }

func (e *InvalidError) Error() string { return e.Message }

// Scopes are the scopes the request headers name, in the order of the keys (each once). Keys are
// read case-insensitively, as header names are; values are kept as they are. A key listed without a
// value is an error: the call would escape the budget its client meant it to count against. So is a
// credential, which the logs and the database would keep: the error names its header alone.
func (hs Headers) Scopes(h http.Header) ([]Scope, error) {
	var out []Scope
	for _, line := range h.Values(hs.Keys) {
		if secret.In(line) {
			return nil, credential(hs.Keys)
		}
		for k := range strings.SplitSeq(line, ",") {
			k = strings.ToLower(strings.TrimSpace(k))
			if k == "" || slices.ContainsFunc(out, func(s Scope) bool { return s.Key == k }) {
				continue
			}
			if err := ValidKey(k); err != nil {
				return nil, &InvalidError{Message: fmt.Sprintf("%s: %v", hs.Keys, err)}
			}
			if hs.Prefix+k == strings.ToLower(hs.Keys) {
				return nil, &InvalidError{Message: fmt.Sprintf("%s: %q names the header of the keys itself", hs.Keys, k)}
			}
			v := strings.TrimSpace(h.Get(hs.Prefix + k))
			if v == "" {
				return nil, &InvalidError{Message: fmt.Sprintf("%s lists %q but the request has no %s header", hs.Keys, k, hs.Prefix+k)}
			}
			if utf8.RuneCountInString(v) > MaxLength {
				return nil, &InvalidError{Message: fmt.Sprintf("%s is longer than %d characters", hs.Prefix+k, MaxLength)}
			}
			if secret.In(v) {
				return nil, credential(hs.Prefix + k)
			}
			out = append(out, Scope{Key: k, Value: v})
		}
	}
	return out, nil
}

// credential refuses a header that holds a credential, which it does not repeat.
func credential(header string) error {
	return &InvalidError{Message: header + " holds what looks like a credential: name the scope by a value that is no secret"}
}

// ValidKey checks a cost key: lower-case letters, digits, '-' and '_' (a header name's part), at
// most MaxLength.
func ValidKey(k string) error {
	if k == "" {
		return errors.New("a cost key is empty")
	}
	if len(k) > MaxLength {
		return fmt.Errorf("the cost key %q is longer than %d characters", k, MaxLength)
	}
	for _, c := range k {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return fmt.Errorf("the cost key %q may only have lower-case letters, digits, '-' and '_'", k)
		}
	}
	return nil
}

// Limit is a budget: of one scope, or (Value empty) of every value of the key that has no budget of
// its own.
type Limit struct {
	Key, Value string
	// MaxBudget is the most the scope may spend, in USD.
	MaxBudget float64
	// BudgetDuration is how often the spend is reset ("30d", "1mo", "daily", ...); empty for never.
	BudgetDuration string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// Default reports whether the limit is the default of its key.
func (l Limit) Default() bool { return l.Value == "" }

// ValidDuration checks a budget duration.
func ValidDuration(d string) error {
	if d == "" {
		return nil
	}
	_, err := apikey.ExpiresAfter(time.Now(), d)
	return err
}

// NextReset is when a spend counted from now under a budget of the duration is reset; nil for
// none.
func NextReset(now time.Time, duration string) *time.Time {
	if duration == "" {
		return nil
	}
	t, err := apikey.ExpiresAfter(now, duration)
	if err != nil {
		return nil
	}
	return &t
}

// Spend is what a scope spent.
type Spend struct {
	Scope
	// Amount is the spend in USD since it was last reset.
	Amount float64
	// ResetAt is when the spend is reset (its budget's duration ends); nil for never.
	ResetAt *time.Time
	// ClearedAt is when the spend was last reset by hand (ResetSpend); nil for never. What was spent
	// before it is not added, however late it is written (a batch a queue delivers late).
	ClearedAt *time.Time
	UpdatedAt time.Time
}

// Cleared reports whether an amount spent at at was spent before the spend was last reset by hand,
// and so is not added to it.
func (s Spend) Cleared(at time.Time) bool { return s.ClearedAt != nil && at.Before(*s.ClearedAt) }

// Current is the spend at now: none once it is past its reset.
func (s Spend) Current(now time.Time) float64 {
	if s.ResetAt != nil && !now.Before(*s.ResetAt) {
		return 0
	}
	return s.Amount
}

// ExceededError is a call refused because a scope it counts against spent its budget (LiteLLM's
// BudgetExceededError).
type ExceededError struct {
	Scope     Scope
	Spend     float64
	MaxBudget float64
}

func (e *ExceededError) Error() string {
	return fmt.Sprintf("Budget has been exceeded! %s=%s Current cost: %v, Max budget: %v",
		e.Scope.Key, e.Scope.Value, e.Spend, e.MaxBudget)
}

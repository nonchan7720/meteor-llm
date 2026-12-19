// Package costadmin manages the cost budgets and reads the spends of the cost keys for the master key
// (meteor-llm's /cost/* routes; LiteLLM budgets keys, users and teams instead, not keys a client
// names).
package costadmin

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
)

// Service manages the limits and spends of a repository; the tracker, if any, is told what changed.
type Service struct {
	repo    spend.Repository
	tracker *spend.Tracker
	// Now is the clock; time.Now by default.
	Now func() time.Time
}

// New returns a Service over repo. tracker is the one the proxy checks calls with (nil for none).
func New(repo spend.Repository, tracker *spend.Tracker) *Service {
	return &Service{repo: repo, tracker: tracker, Now: time.Now}
}

func badRequest(format string, a ...any) error {
	return &hook.ProxyError{StatusCode: http.StatusBadRequest, Type: "bad_request_error", Message: fmt.Sprintf(format, a...)}
}

func notFound(format string, a ...any) error {
	return &hook.ProxyError{StatusCode: http.StatusNotFound, Type: "not_found_error", Message: fmt.Sprintf(format, a...)}
}

func internal(err error) error {
	return &hook.ProxyError{StatusCode: http.StatusInternalServerError, Type: "internal_server_error", Message: err.Error()}
}

// scope checks a scope a caller names; value may be empty when emptyValue.
func scope(key, value string, emptyValue bool) (spend.Scope, error) {
	if err := spend.ValidKey(key); err != nil {
		return spend.Scope{}, badRequest("%v", err)
	}
	if value == "" && !emptyValue {
		return spend.Scope{}, badRequest("value is required")
	}
	if utf8.RuneCountInString(value) > spend.MaxLength {
		return spend.Scope{}, badRequest("the value is longer than %d characters", spend.MaxLength)
	}
	return spend.Scope{Key: key, Value: value}, nil
}

// SetLimitInput is a budget to set.
type SetLimitInput struct {
	// Key and Value name the scope; an empty Value sets the default of every value of the key.
	Key, Value string
	// MaxBudget is in USD.
	MaxBudget float64
	// BudgetDuration resets the spend every period ("30d", "1mo", "daily", ...); empty for never.
	BudgetDuration string
}

// SetLimit sets the budget of a scope, or the default of a key.
func (s *Service) SetLimit(ctx context.Context, in SetLimitInput) (spend.Limit, error) {
	sc, err := scope(in.Key, in.Value, true)
	if err != nil {
		return spend.Limit{}, err
	}
	if math.IsNaN(in.MaxBudget) || math.IsInf(in.MaxBudget, 0) || in.MaxBudget < 0 {
		return spend.Limit{}, badRequest("max_budget must be a number of at least 0")
	}
	if err := spend.ValidDuration(in.BudgetDuration); err != nil {
		return spend.Limit{}, badRequest("budget_duration: %v", err)
	}
	l, err := s.repo.SetLimit(ctx, spend.Limit{
		Key: sc.Key, Value: sc.Value, MaxBudget: in.MaxBudget, BudgetDuration: in.BudgetDuration,
		UpdatedAt: s.Now().UTC().Truncate(time.Millisecond),
	})
	if err != nil {
		return spend.Limit{}, internal(err)
	}
	s.forget(sc)
	return l, nil
}

// DeleteLimit deletes the budget of a scope, or the default of a key.
func (s *Service) DeleteLimit(ctx context.Context, key, value string) error {
	sc, err := scope(key, value, true)
	if err != nil {
		return err
	}
	if err := s.repo.DeleteLimit(ctx, sc.Key, sc.Value); err != nil {
		if errors.Is(err, spend.ErrNotFound) {
			return notFound("no cost limit for %s", sc)
		}
		return internal(err)
	}
	s.forget(sc)
	return nil
}

// forget tells the tracker a limit or spend changed.
func (s *Service) forget(sc spend.Scope) {
	if s.tracker == nil {
		return
	}
	if sc.Value == "" {
		// the default of every value
		s.tracker.ForgetKey(sc.Key)
		return
	}
	s.tracker.Forget(sc)
}

// Page is a page of a list.
type Page[T any] struct {
	Rows                                []T
	TotalCount, CurrentPage, TotalPages int
}

// ListInput selects a page; an empty Key or Value selects all.
type ListInput struct {
	Key, Value string
	Page, Size int
}

func (in ListInput) filter() spend.Filter {
	return spend.Filter{Key: in.Key, Value: in.Value, Page: max(in.Page, 1), Size: in.Size}
}

func page[T any](rows []T, total int, f spend.Filter) Page[T] {
	pages := 1
	if f.Size > 0 {
		pages = max(1, (total+f.Size-1)/f.Size)
	}
	return Page[T]{Rows: rows, TotalCount: total, CurrentPage: f.Page, TotalPages: pages}
}

// ListLimits lists the budgets.
func (s *Service) ListLimits(ctx context.Context, in ListInput) (Page[spend.Limit], error) {
	f := in.filter()
	rows, total, err := s.repo.ListLimits(ctx, f)
	if err != nil {
		return Page[spend.Limit]{}, internal(err)
	}
	return page(rows, total, f), nil
}

// SpendInfo is what a scope spent and the budget it is held to.
type SpendInfo struct {
	Scope spend.Scope
	// Spend is the spend now: what is written (the proxy writes in the background, about every second).
	Spend   float64
	ResetAt *time.Time
	// Limit is the budget that applies, nil for none.
	Limit *spend.Limit
}

// Remaining is what the scope may still spend, nil without a budget.
func (i SpendInfo) Remaining() *float64 {
	if i.Limit == nil {
		return nil
	}
	r := max(i.Limit.MaxBudget-i.Spend, 0)
	return &r
}

// ListSpends lists the spends.
func (s *Service) ListSpends(ctx context.Context, in ListInput) (Page[SpendInfo], error) {
	f := in.filter()
	rows, total, err := s.repo.ListSpends(ctx, f)
	if err != nil {
		return Page[SpendInfo]{}, internal(err)
	}
	scopes := make([]spend.Scope, len(rows))
	for i, r := range rows {
		scopes[i] = r.Scope
	}
	limits, err := s.repo.Limits(ctx, scopes)
	if err != nil {
		return Page[SpendInfo]{}, internal(err)
	}
	now := s.Now()
	infos := make([]SpendInfo, len(rows))
	for i, r := range rows {
		infos[i] = info(r, limits, now)
	}
	return page(infos, total, f), nil
}

func info(sp spend.Spend, limits []spend.Limit, now time.Time) SpendInfo {
	i := SpendInfo{Scope: sp.Scope, Spend: sp.Current(now), ResetAt: sp.ResetAt}
	if sp.ResetAt != nil && !now.Before(*sp.ResetAt) {
		// the period ended: the next spend starts the next
		i.ResetAt = nil
	}
	if l, ok := spend.Effective(limits, sp.Scope); ok {
		i.Limit = &l
	}
	return i
}

// SpendInfo is the spend of a scope; a scope that spent nothing yet has none.
func (s *Service) SpendInfo(ctx context.Context, key, value string) (SpendInfo, error) {
	sc, err := scope(key, value, false)
	if err != nil {
		return SpendInfo{}, err
	}
	spends, err := s.repo.Spends(ctx, []spend.Scope{sc})
	if err != nil {
		return SpendInfo{}, internal(err)
	}
	limits, err := s.repo.Limits(ctx, []spend.Scope{sc})
	if err != nil {
		return SpendInfo{}, internal(err)
	}
	sp := spend.Spend{Scope: sc}
	if len(spends) > 0 {
		sp = spends[0]
	}
	return info(sp, limits, s.Now()), nil
}

// ResetSpend sets the spend of a scope to 0.
func (s *Service) ResetSpend(ctx context.Context, key, value string) error {
	sc, err := scope(key, value, false)
	if err != nil {
		return err
	}
	if s.tracker != nil {
		// the calls kept were spent before the reset: batched now, they are dated before it, and not
		// added after it however late they are written (a failure to publish them changes nothing)
		_ = s.tracker.Flush(ctx)
	}
	if err := s.repo.ResetSpend(ctx, sc, s.Now()); err != nil {
		if errors.Is(err, spend.ErrNotFound) {
			return notFound("no spend for %s", sc)
		}
		return internal(err)
	}
	s.forget(sc)
	return nil
}

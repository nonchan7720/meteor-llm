package keystore

import (
	"context"
	"errors"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore/ent"
	entcostlimit "github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore/ent/costlimit"
	entcostspend "github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore/ent/costspend"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore/ent/predicate"
)

var _ spend.Repository = (*Store)(nil)

// SetLimit stores the limit of its scope, replacing the one there was (its created_at is kept).
func (s *Store) SetLimit(ctx context.Context, l spend.Limit) (spend.Limit, error) {
	now := orNow(l.UpdatedAt)
	for range 3 {
		row, err := s.client.CostLimit.Query().
			Where(entcostlimit.CostKey(l.Key), entcostlimit.CostValue(l.Value)).Only(ctx)
		switch {
		case ent.IsNotFound(err):
			row, err = s.client.CostLimit.Create().
				SetCostKey(l.Key).SetCostValue(l.Value).SetMaxBudget(l.MaxBudget).
				SetBudgetDuration(l.BudgetDuration).SetCreatedAt(now).SetUpdatedAt(now).Save(ctx)
			if ent.IsConstraintError(err) {
				// set at the same time: update the one stored
				continue
			}
		case err == nil:
			row, err = row.Update().SetMaxBudget(l.MaxBudget).SetBudgetDuration(l.BudgetDuration).
				SetUpdatedAt(now).Save(ctx)
		}
		if err != nil {
			return spend.Limit{}, err
		}
		return toLimit(row), nil
	}
	return spend.Limit{}, errors.New("set the cost limit: it kept changing")
}

// DeleteLimit deletes the limit of the scope.
func (s *Store) DeleteLimit(ctx context.Context, key, value string) error {
	n, err := s.client.CostLimit.Delete().
		Where(entcostlimit.CostKey(key), entcostlimit.CostValue(value)).Exec(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return spend.ErrNotFound
	}
	return nil
}

// Limits are the scopes' own limits and their keys' defaults.
func (s *Store) Limits(ctx context.Context, scopes []spend.Scope) ([]spend.Limit, error) {
	if len(scopes) == 0 {
		return nil, nil
	}
	var or []predicate.CostLimit
	for _, sc := range scopes {
		or = append(or, entcostlimit.And(entcostlimit.CostKey(sc.Key), entcostlimit.CostValueIn(sc.Value, "")))
	}
	rows, err := s.client.CostLimit.Query().Where(entcostlimit.Or(or...)).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]spend.Limit, len(rows))
	for i, r := range rows {
		out[i] = toLimit(r)
	}
	return out, nil
}

// ListLimits lists the limits by key, then value.
func (s *Store) ListLimits(ctx context.Context, f spend.Filter) ([]spend.Limit, int, error) {
	q := s.client.CostLimit.Query()
	if f.Key != "" {
		q.Where(entcostlimit.CostKey(f.Key))
	}
	if f.Value != "" {
		q.Where(entcostlimit.CostValue(f.Value))
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	q.Order(entcostlimit.ByCostKey(), entcostlimit.ByCostValue())
	page(f, func(offset, limit int) { q.Offset(offset).Limit(limit) })
	rows, err := q.All(ctx)
	if err != nil {
		return nil, 0, err
	}
	out := make([]spend.Limit, len(rows))
	for i, r := range rows {
		out[i] = toLimit(r)
	}
	return out, total, nil
}

func page(f spend.Filter, apply func(offset, limit int)) {
	if f.Size <= 0 {
		return
	}
	apply((max(f.Page, 1)-1)*f.Size, f.Size)
}

// AddSpend adds amount to the scope's spend. Each step is a statement of its own (no transaction
// reads before it writes): an add is the database's (spend = spend + amount), and a reset only
// applies to the spend it read, so concurrent writers, in this process or another, add up.
func (s *Store) AddSpend(ctx context.Context, sc spend.Scope, amount float64, now time.Time) error {
	now = now.UTC()
	for range 5 {
		row, err := s.client.CostSpend.Query().
			Where(entcostspend.CostKey(sc.Key), entcostspend.CostValue(sc.Value)).Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		duration, err := s.duration(ctx, sc)
		if err != nil {
			return err
		}
		next := spend.NextReset(now, duration)
		if row == nil {
			err := s.client.CostSpend.Create().SetCostKey(sc.Key).SetCostValue(sc.Value).
				SetSpend(amount).SetNillableResetAt(next).SetUpdatedAt(now).Exec(ctx)
			if ent.IsConstraintError(err) {
				// created at the same time: add to it
				continue
			}
			return err
		}
		if row.ResetAt != nil && !now.Before(*row.ResetAt) {
			// the budget's period ended: the spend starts over, unless another writer started it
			upd := s.client.CostSpend.Update().
				Where(entcostspend.ID(row.ID), entcostspend.ResetAt(*row.ResetAt)).
				SetSpend(amount).SetUpdatedAt(now)
			if next != nil {
				upd.SetResetAt(*next)
			} else {
				upd.ClearResetAt()
			}
			n, err := upd.Save(ctx)
			if err != nil {
				return err
			}
			if n == 1 {
				return nil
			}
			continue
		}
		upd := s.client.CostSpend.UpdateOneID(row.ID).AddSpend(amount).SetUpdatedAt(now)
		if row.ResetAt == nil && next != nil {
			// a budget with a period was set since the spend began: its period starts now
			upd.SetResetAt(*next)
		}
		return upd.Exec(ctx)
	}
	return errors.New("add to the spend: it kept changing")
}

// duration is the budget duration of the limit that applies to the scope, "" for none.
func (s *Store) duration(ctx context.Context, sc spend.Scope) (string, error) {
	limits, err := s.Limits(ctx, []spend.Scope{sc})
	if err != nil {
		return "", err
	}
	l, _ := spend.Effective(limits, sc)
	return l.BudgetDuration, nil
}

// Spends are the stored spends of the scopes.
func (s *Store) Spends(ctx context.Context, scopes []spend.Scope) ([]spend.Spend, error) {
	if len(scopes) == 0 {
		return nil, nil
	}
	var or []predicate.CostSpend
	for _, sc := range scopes {
		or = append(or, entcostspend.And(entcostspend.CostKey(sc.Key), entcostspend.CostValue(sc.Value)))
	}
	rows, err := s.client.CostSpend.Query().Where(entcostspend.Or(or...)).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]spend.Spend, len(rows))
	for i, r := range rows {
		out[i] = toSpend(r)
	}
	return out, nil
}

// ListSpends lists the spends by key, then value.
func (s *Store) ListSpends(ctx context.Context, f spend.Filter) ([]spend.Spend, int, error) {
	q := s.client.CostSpend.Query()
	if f.Key != "" {
		q.Where(entcostspend.CostKey(f.Key))
	}
	if f.Value != "" {
		q.Where(entcostspend.CostValue(f.Value))
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	q.Order(entcostspend.ByCostKey(), entcostspend.ByCostValue())
	page(f, func(offset, limit int) { q.Offset(offset).Limit(limit) })
	rows, err := q.All(ctx)
	if err != nil {
		return nil, 0, err
	}
	out := make([]spend.Spend, len(rows))
	for i, r := range rows {
		out[i] = toSpend(r)
	}
	return out, total, nil
}

// ResetSpend sets the scope's spend to 0; its period starts again with its next spend.
func (s *Store) ResetSpend(ctx context.Context, sc spend.Scope, now time.Time) error {
	n, err := s.client.CostSpend.Update().
		Where(entcostspend.CostKey(sc.Key), entcostspend.CostValue(sc.Value)).
		SetSpend(0).ClearResetAt().SetUpdatedAt(now.UTC()).Save(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return spend.ErrNotFound
	}
	return nil
}

func toLimit(r *ent.CostLimit) spend.Limit {
	return spend.Limit{
		Key: r.CostKey, Value: r.CostValue, MaxBudget: r.MaxBudget, BudgetDuration: r.BudgetDuration,
		CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
	}
}

func toSpend(r *ent.CostSpend) spend.Spend {
	return spend.Spend{
		Key: r.CostKey, Value: r.CostValue, Amount: r.Spend,
		ResetAt: utc(r.ResetAt), UpdatedAt: r.UpdatedAt.UTC(),
	}
}

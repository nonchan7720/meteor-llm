package keystore

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore/ent"
	entcostbatch "github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore/ent/costbatch"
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
	return limitsOf(ctx, s.client, scopes)
}

func limitsOf(ctx context.Context, c *ent.Client, scopes []spend.Scope) ([]spend.Limit, error) {
	var or []predicate.CostLimit
	for _, sc := range scopes {
		or = append(or, entcostlimit.And(entcostlimit.CostKey(sc.Key), entcostlimit.CostValueIn(sc.Value, "")))
	}
	rows, err := c.CostLimit.Query().Where(entcostlimit.Or(or...)).All(ctx)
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

// errChanged is a write another writer got in the way of: it is tried again.
var errChanged = errors.New("the spend changed while it was written")

// writeTries bounds the tries of a write that other writers keep getting in the way of.
const writeTries = 5

// AddSpend adds amount to the scope's spend. Each step is a statement of its own (no transaction
// reads before it writes): an add is the database's (spend = spend + amount), and a reset only
// applies to the spend it read, so concurrent writers, in this process or another, add up.
func (s *Store) AddSpend(ctx context.Context, sc spend.Scope, amount float64, now time.Time) error {
	for range writeTries {
		if err := addSpend(ctx, s.client, sc, amount, now); !errors.Is(err, errChanged) {
			return err
		}
	}
	return errors.New("add to the spend: it kept changing")
}

// Apply adds the tally's amounts in one transaction that also stores its ID (its batch's): a tally
// whose ID is stored was applied, and is not again.
func (s *Store) Apply(ctx context.Context, b spend.Tally) error {
	s.pruneBatches(ctx)
	var err error
	for try := range batchTries {
		if err = s.applyBatch(ctx, b); !errors.Is(err, errChanged) && !conflict(err) {
			return err
		}
		// another transaction holds the rows: let it end
		select {
		case <-time.After(time.Duration(try+1)*10*time.Millisecond + time.Duration(rand.Int64N(int64(10*time.Millisecond)))):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return fmt.Errorf("apply the spend batch: the spends kept changing: %w", err)
}

// batchTries bounds the tries of a batch whose transaction keeps conflicting with others.
const batchTries = 10

// conflict is whether err is a transaction the database aborted for another's sake (a deadlock, a
// serialization failure), which succeeds when tried again.
func conflict(err error) bool {
	if me, ok := errors.AsType[*mysql.MySQLError](err); ok {
		// ER_LOCK_DEADLOCK, ER_LOCK_WAIT_TIMEOUT
		return me.Number == 1213 || me.Number == 1205
	}
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok {
		// serialization_failure, deadlock_detected
		return pe.Code == "40001" || pe.Code == "40P01"
	}
	return false
}

func (s *Store) applyBatch(ctx context.Context, b spend.Tally) (err error) {
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	err = tx.CostBatch.Create().SetBatchID(b.ID).SetAppliedAt(time.Now().UTC()).Exec(ctx)
	if ent.IsConstraintError(err) {
		// applied already (or being applied by another consumer, which won)
		_ = tx.Rollback()
		return nil
	}
	if err != nil {
		return err
	}
	for _, a := range b.Amounts {
		if err := addSpend(ctx, tx.Client(), a.Scope(), a.Amount, b.At); err != nil {
			// a conflict aborts the transaction on PostgreSQL: the batch is tried again whole
			return err
		}
	}
	return tx.Commit()
}

// pruneEvery is how often the IDs of batches applied longer than spend.MaxDelivered ago are deleted.
const pruneEvery = time.Hour

func (s *Store) pruneBatches(ctx context.Context) {
	now := time.Now()
	last := s.pruned.Load()
	if now.Sub(time.Unix(0, last)) < pruneEvery || !s.pruned.CompareAndSwap(last, now.UnixNano()) {
		return
	}
	_, _ = s.client.CostBatch.Delete().Where(entcostbatch.AppliedAtLT(now.Add(-spend.MaxDelivered).UTC())).Exec(ctx)
}

// addSpend adds amount to the scope's spend with c; errChanged when another writer got in the way.
func addSpend(ctx context.Context, c *ent.Client, sc spend.Scope, amount float64, now time.Time) error {
	now = now.UTC()
	row, err := c.CostSpend.Query().
		Where(entcostspend.CostKey(sc.Key), entcostspend.CostValue(sc.Value)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return err
	}
	limits, err := limitsOf(ctx, c, []spend.Scope{sc})
	if err != nil {
		return err
	}
	if row != nil && row.ClearedAt != nil && now.Before(*row.ClearedAt) {
		// spent before the spend was reset by hand
		return nil
	}
	l, _ := spend.Effective(limits, sc)
	next := spend.NextReset(now, l.BudgetDuration)
	if row == nil {
		err := c.CostSpend.Create().SetCostKey(sc.Key).SetCostValue(sc.Value).
			SetSpend(amount).SetNillableResetAt(next).SetUpdatedAt(now).Exec(ctx)
		if ent.IsConstraintError(err) {
			// created at the same time: add to it
			return errChanged
		}
		return err
	}
	if row.ResetAt != nil && !now.Before(*row.ResetAt) {
		// the budget's period ended: the spend starts over, unless another writer started it
		upd := c.CostSpend.Update().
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
		if n == 0 {
			return errChanged
		}
		return nil
	}
	upd := c.CostSpend.UpdateOneID(row.ID).AddSpend(amount).SetUpdatedAt(now)
	if row.ResetAt == nil && next != nil {
		// a budget with a period was set since the spend began: its period starts now
		upd.SetResetAt(*next)
	}
	return upd.Exec(ctx)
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
		SetSpend(0).ClearResetAt().SetClearedAt(now.UTC()).SetUpdatedAt(now.UTC()).Save(ctx)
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
		ResetAt: utc(r.ResetAt), ClearedAt: utc(r.ClearedAt), UpdatedAt: r.UpdatedAt.UTC(),
	}
}

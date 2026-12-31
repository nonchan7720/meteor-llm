package keystore

import (
	"context"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/blockedtext"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore/ent"
	entblockedtext "github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore/ent/blockedtext"
)

var (
	_ blockedtext.Repository = (*Store)(nil)
	_ blockedtext.Expirer    = (*Store)(nil)
)

// AddBlockedText stores a call that a guardrail refused. The row that is there already is its own: a write
// that was tried again had been done.
func (s *Store) AddBlockedText(ctx context.Context, r blockedtext.Row) error {
	q := s.client.BlockedText.Create().
		SetID(r.ID).SetCallID(r.Call.ID).SetCreatedAt(r.At).
		SetKeyHash(r.KeyHash).SetKeyAlias(r.KeyAlias).SetUserID(r.UserID).SetTeamID(r.TeamID).
		SetGuardrailName(r.GuardrailName).SetGuardrailMode(r.Mode).SetDirection(string(r.Direction)).
		SetCallType(r.CallType).SetModel(r.Model).SetSealedText(r.Sealed)
	if !r.ExpiresAt.IsZero() {
		q.SetExpiresAt(r.ExpiresAt)
	}
	err := q.Exec(ctx)
	if ent.IsConstraintError(err) {
		return nil
	}
	return err
}

// DeleteBlockedTexts deletes the calls that expired before the time, the first of them first, at most limit. Their ids are read first, so that
// each delete is short and locks no other row; one that another process deletes meanwhile is found, and gone.
func (s *Store) DeleteBlockedTexts(ctx context.Context, before time.Time, limit int) (int, error) {
	old, err := s.client.BlockedText.Query().Where(entblockedtext.ExpiresAtLT(before.UTC())).
		Order(entblockedtext.ByExpiresAt()).Limit(limit).IDs(ctx)
	if err != nil || len(old) == 0 {
		return 0, err
	}
	for try := range writeTries {
		// a deadlock with another process deleting them ends one of the two
		if _, err = s.client.BlockedText.Delete().Where(entblockedtext.IDIn(old...)).Exec(ctx); !conflict(err) {
			break
		}
		select {
		case <-time.After(time.Duration(try+1) * 10 * time.Millisecond):
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	if err != nil {
		return 0, err
	}
	return len(old), nil
}

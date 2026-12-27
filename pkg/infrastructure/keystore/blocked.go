package keystore

import (
	"context"

	"github.com/nonchan7720/meteor-llm/pkg/domain/blockedtext"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore/ent"
)

var _ blockedtext.Repository = (*Store)(nil)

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

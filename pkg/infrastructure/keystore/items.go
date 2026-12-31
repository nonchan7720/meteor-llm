package keystore

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"time"

	entsql "entgo.io/ent/dialect/sql"

	"github.com/nonchan7720/meteor-llm/pkg/domain/responseid"
	entresponseitem "github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore/ent/responseitem"
)

var _ responseid.ItemStore = (*Store)(nil)

// itemsAtOnce bounds the items of a statement: the databases limit its parameters.
const itemsAtOnce = 1000

// AddItems stores the items, in one statement: one that is stored gets the time of the new one.
func (s *Store) AddItems(ctx context.Context, items []responseid.Item) error {
	// in one order, whoever writes them: writers that wait for each other's rows would deadlock
	items = slices.SortedFunc(slices.Values(items), func(a, b responseid.Item) int {
		return cmp.Or(cmp.Compare(a.Hash, b.Hash), cmp.Compare(a.Owner, b.Owner), cmp.Compare(a.Team, b.Team))
	})
	for chunk := range slices.Chunk(items, itemsAtOnce) {
		q := entsql.Dialect(s.driver.Dialect()).Insert(entresponseitem.Table).
			Columns(entresponseitem.FieldItemHash, entresponseitem.FieldOwner, entresponseitem.FieldTeamID, entresponseitem.FieldCreatedAt)
		for _, i := range chunk {
			q.Values(i.Hash, i.Owner, i.Team, i.At.UTC())
		}
		q.OnConflict(
			entsql.ConflictColumns(entresponseitem.FieldItemHash, entresponseitem.FieldOwner, entresponseitem.FieldTeamID),
			entsql.ResolveWith(func(u *entsql.UpdateSet) { u.SetExcluded(entresponseitem.FieldCreatedAt) }),
		)
		query, args := q.Query()
		var err error
		for try := range writeTries {
			if try > 0 && !pause(ctx, try) {
				break
			}
			var res sql.Result
			if err = s.driver.Exec(ctx, query, args, &res); !conflict(err) {
				break
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// aFile is a record that is kept for good.
var aFile = entresponseitem.ItemHashHasPrefix(responseid.FilePrefix)

// Items are the stored items with the hashes, but those from before since that are no files.
func (s *Store) Items(ctx context.Context, hashes []string, since time.Time) ([]responseid.Item, error) {
	var out []responseid.Item
	for chunk := range slices.Chunk(hashes, itemsAtOnce) {
		rows, err := s.client.ResponseItem.Query().
			Where(entresponseitem.ItemHashIn(chunk...), entresponseitem.Or(entresponseitem.CreatedAtGTE(since.UTC()), aFile)).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out = append(out, responseid.Item{Hash: r.ItemHash, Owner: r.Owner, Team: r.TeamID, At: r.CreatedAt.UTC()})
		}
	}
	return out, nil
}

// DeleteItems deletes the items from before the time that are no files. Several processes may do so at once.
func (s *Store) DeleteItems(ctx context.Context, before time.Time) (int, error) {
	return s.client.ResponseItem.Delete().Where(entresponseitem.CreatedAtLT(before.UTC()), entresponseitem.Not(aFile)).Exec(ctx)
}

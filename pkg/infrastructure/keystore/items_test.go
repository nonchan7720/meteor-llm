package keystore_test

import (
	"fmt"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/responseid"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore"
)

func TestItems(t *testing.T) {
	for _, url := range storeURLs(t) {
		driver, _, _ := keystore.DSN(url)
		t.Run(driver, func(t *testing.T) {
			s := openStore(t, url)
			ctx := t.Context()
			now := time.Now().UTC().Truncate(time.Millisecond)
			if _, err := s.DeleteItems(ctx, now.Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			item := func(hash, owner, team string, age time.Duration) responseid.Item {
				return responseid.Item{Hash: hash, Owner: owner, Team: team, At: now.Add(-age)}
			}
			hashes := func(items []responseid.Item) map[string]time.Time {
				m := map[string]time.Time{}
				for _, i := range items {
					m[i.Hash+" "+i.Owner+" "+i.Team] = i.At
				}
				return m
			}
			if err := s.AddItems(ctx, []responseid.Item{item("b", "user:u1", "red", 0), item("a", "user:u1", "", 3*time.Hour), item("a", "key:k", "", 0), item("c", "", "", 3*time.Hour)}); err != nil {
				t.Fatal(err)
			}
			got, err := s.Items(ctx, []string{"a", "b", "none"}, now.Add(-time.Hour))
			if m := hashes(got); err != nil || len(got) != 2 || !m["b user:u1 red"].Equal(now) || m["a key:k "].IsZero() {
				t.Errorf("%v, %+v", err, got)
			}
			// given again, it is kept from then on
			if err := s.AddItems(ctx, []responseid.Item{item("a", "user:u1", "", 0), item("c", "", "", 0)}); err != nil {
				t.Fatal(err)
			}
			// neither a user nor a team: one row all the same
			if got, err = s.Items(ctx, []string{"c"}, now.Add(-4*time.Hour)); err != nil || len(got) != 1 || !got[0].At.Equal(now) {
				t.Errorf("%v, %+v", err, got)
			}
			if got, err = s.Items(ctx, []string{"a"}, now.Add(-time.Hour)); err != nil || len(got) != 2 {
				t.Errorf("%v, %+v", err, got)
			}
			// owners and teams a collation takes for one another are not
			alike := []responseid.Item{item("d", "user:Alice", "Red", 0), item("d", "user:alice", "Red", 2*time.Hour), item("d", "user:Alicé", "Red", 0),
				item("d", "user:Alice", "red", 0), item("d", "user:Alice", "", 0), item("d", "user:", "AliceRed", 0)}
			if err := s.AddItems(ctx, alike); err != nil {
				t.Fatal(err)
			}
			if got, err = s.Items(ctx, []string{"d"}, now.Add(-3*time.Hour)); err != nil || len(got) != len(alike) || !maps.Equal(hashes(got), hashes(alike)) {
				t.Errorf("%v, %+v", err, got)
			}
			if err := s.AddItems(ctx, []responseid.Item{item("old", "user:u1", "", 5*time.Hour)}); err != nil {
				t.Fatal(err)
			}
			// the record of a file is kept for good
			file := item(responseid.FilePrefix+"old", "user:u1", "", 5*time.Hour)
			if err := s.AddItems(ctx, []responseid.Item{file}); err != nil {
				t.Fatal(err)
			}
			if n, err := s.DeleteItems(ctx, now.Add(-4*time.Hour)); err != nil || n != 1 {
				t.Errorf("deleted %d, %v", n, err)
			}
			if got, err = s.Items(ctx, []string{file.Hash, "old"}, now); err != nil || !maps.Equal(hashes(got), hashes([]responseid.Item{file})) {
				t.Errorf("%v, %+v", err, got)
			}
			if got, err = s.Items(ctx, nil, now); err != nil || got != nil {
				t.Errorf("%v, %+v", err, got)
			}

			// two processes, more items than a statement takes, in opposite orders
			other := openStore(t, url)
			many := make([]responseid.Item, 2500)
			for i := range many {
				many[i] = item(fmt.Sprintf("%064d", i), "user:u1", "", 0)
			}
			reversed := make([]responseid.Item, len(many))
			for i, it := range many {
				reversed[len(many)-1-i] = it
			}
			var wg sync.WaitGroup
			for _, w := range []struct {
				s     *keystore.Store
				items []responseid.Item
			}{{s, many}, {other, reversed}} {
				wg.Go(func() {
					if err := w.s.AddItems(ctx, w.items); err != nil {
						t.Error(err)
					}
				})
			}
			wg.Wait()
			want := make([]string, len(many))
			for i, it := range many {
				want[i] = it.Hash
			}
			if got, err = s.Items(ctx, want, now); err != nil || len(got) != len(many) {
				t.Errorf("%v, %d items", err, len(got))
			}
		})
	}
}

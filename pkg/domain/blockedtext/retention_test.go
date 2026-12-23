package blockedtext

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// aged are rows known by their time.
type aged struct {
	mu    sync.Mutex
	times []time.Time
	calls int
	fails int
}

func (a *aged) DeleteBlockedTexts(_ context.Context, before time.Time, limit int) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls++
	if a.fails > 0 {
		a.fails--
		return 0, errors.New("the database is down")
	}
	n := 0
	a.times = slices.DeleteFunc(a.times, func(t time.Time) bool {
		if t.Before(before) && n < limit {
			n++
			return true
		}
		return false
	})
	return n, nil
}

func (a *aged) left() (rows, calls int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.times), a.calls
}

// What is past its period is deleted at the start, in batches, and then at each interval; a failure is tried
// again before that.
func TestExpire(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const day = 24 * time.Hour
		start := time.Now()
		repo := &aged{fails: 1}
		for range 2*deleteBatch + 5 {
			repo.times = append(repo.times, start.Add(-31*day))
		}
		repo.times = append(repo.times, start.Add(-29*day), start)
		logger, out := logged()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			Expire(ctx, repo, Retention{Before: func(now time.Time) time.Time { return now.Add(-30 * day) }, Every: day}, logger)
		}()
		synctest.Wait()
		if rows, calls := repo.left(); rows != 2*deleteBatch+7 || calls != 1 {
			t.Errorf("%d rows left after a failure and %d calls", rows, calls)
		}
		time.Sleep(deleteRetry)
		synctest.Wait()
		if rows, calls := repo.left(); rows != 2 || calls != 4 {
			t.Errorf("%d rows left after %d calls", rows, calls)
		}
		time.Sleep(2 * day)
		synctest.Wait()
		if rows, _ := repo.left(); rows != 1 {
			t.Errorf("%d rows left two days later", rows)
		}
		cancel()
		<-done
		if s := out.String(); !strings.Contains(s, "deleted=2005") || strings.Count(s, "level=ERROR") != 1 {
			t.Errorf("logged %s", s)
		}
	})
}

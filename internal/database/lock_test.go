package database_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kthaisociety/luma-service/internal/database"
	"github.com/kthaisociety/luma-service/internal/database/databasetest"
)

func TestAdvisoryLockSerializesOneKey(t *testing.T) {
	l := database.AdvisoryLocker{DB: databasetest.Open(t)}
	var inside, maxInside atomic.Int32
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			require.NoError(t, l.WithLock(context.Background(), 42, func(context.Context) error {
				n := inside.Add(1)
				if n > maxInside.Load() {
					maxInside.Store(n)
				}
				time.Sleep(20 * time.Millisecond)
				inside.Add(-1)
				return nil
			}))
		}()
	}
	wg.Wait()
	assert.EqualValues(t, 1, maxInside.Load())
}

func TestAdvisoryLockTimesOutAndPassesFnErrors(t *testing.T) {
	db := databasetest.Open(t)
	l := database.AdvisoryLocker{DB: db, Wait: 100 * time.Millisecond}
	held, release := make(chan struct{}), make(chan struct{})
	go func() {
		_ = l.WithLock(context.Background(), 7, func(context.Context) error { close(held); <-release; return nil })
	}()
	<-held
	err := l.WithLock(context.Background(), 7, func(context.Context) error { t.Error("ran without the lock"); return nil })
	assert.ErrorIs(t, err, database.ErrLockTimeout)
	assert.NoError(t, l.WithLock(context.Background(), 8, func(context.Context) error { return nil }), "other keys are free")
	close(release)

	boom := errors.New("boom")
	assert.ErrorIs(t, l.WithLock(context.Background(), 7, func(context.Context) error { return boom }), boom)
	var n int64
	require.NoError(t, db.Raw(`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory'
		AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&n).Error)
	assert.Zero(t, n, "released with the transaction")
}

// fn's result stands even when ctx ends while it runs: the failed commit mustn't hide it (e.g. an
// ambiguous Luma write reported as a database error).
func TestAdvisoryLockKeepsFnsResultWhenCtxEnds(t *testing.T) {
	l := database.AdvisoryLocker{DB: databasetest.Open(t)}
	sentinel := errors.New("outcome unknown")
	ctx, cancel := context.WithCancel(context.Background())
	err := l.WithLock(ctx, 9, func(context.Context) error { cancel(); return sentinel })
	assert.ErrorIs(t, err, sentinel)

	ctx, cancel = context.WithCancel(context.Background())
	assert.NoError(t, l.WithLock(ctx, 9, func(context.Context) error { cancel(); return nil }), "and success stays success")
	assert.NoError(t, l.WithLock(context.Background(), 9, func(context.Context) error { return nil }), "released afterwards")
}

// A cancelled wait gives up, and the holder's lock goes as soon as its ctx ends.
func TestAdvisoryLockWaitAndReleaseFollowCtx(t *testing.T) {
	l := database.AdvisoryLocker{DB: databasetest.Open(t), Wait: 5 * time.Second}
	holderCtx, endHolder := context.WithCancel(context.Background())
	held, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		_ = l.WithLock(holderCtx, 11, func(ctx context.Context) error { close(held); <-ctx.Done(); return ctx.Err() })
	}()
	<-held

	waitCtx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	assert.Error(t, l.WithLock(waitCtx, 11, func(context.Context) error { t.Error("ran without the lock"); return nil }))
	assert.Less(t, time.Since(start), 2*time.Second, "the wait followed ctx, not the 5s lock_timeout")

	endHolder()
	<-done
	assert.NoError(t, l.WithLock(context.Background(), 11, func(context.Context) error { return nil }), "free once the holder's ctx ended")
}

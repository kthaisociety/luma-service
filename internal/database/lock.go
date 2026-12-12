package database

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

// ErrLockTimeout: the advisory lock wasn't free within the wait.
var ErrLockTimeout = errors.New("database: advisory lock timeout")

// AdvisoryLocker serializes work on one key across every instance, with a transaction-level Postgres
// advisory lock (docs/adr/0006). Nothing is stored: the lock ends with the transaction, so a crashed
// instance releases it when its connection drops.
//
// The lock holds one pooled connection for as long as fn runs. ctx must outlive fn: database/sql rolls
// the transaction back, releasing the lock, as soon as ctx is done, even while fn still runs.
type AdvisoryLocker struct {
	DB *gorm.DB
	// Wait bounds how long a second request for the same key waits; 10 seconds when zero.
	Wait time.Duration
}

func (l AdvisoryLocker) WithLock(ctx context.Context, key int64, fn func(ctx context.Context) error) error {
	wait := l.Wait
	if wait == 0 {
		wait = 10 * time.Second
	}
	var fnErr error
	ran := false
	err := l.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// lock_timeout applies to advisory locks too. Whole milliseconds: SET LOCAL takes no parameters.
		if err := tx.Exec(fmt.Sprintf("SET LOCAL lock_timeout = %d", wait.Milliseconds())).Error; err != nil {
			return err
		}
		if err := tx.Exec("SELECT pg_advisory_xact_lock(?)", key).Error; err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "55P03" { // lock_not_available
				return ErrLockTimeout
			}
			return err
		}
		// fn's own error isn't a database failure: it mustn't look like one to Transaction's caller.
		ran = true
		fnErr = fn(ctx)
		return nil
	})
	if ran {
		// fn ran under the lock: its result stands. The transaction wrote nothing, so a failed commit
		// (e.g. ctx done after fn) changes nothing and mustn't hide what fn did.
		if err != nil {
			log.Printf("database: advisory lock: closing the transaction after fn: %v", err)
		}
		return fnErr
	}
	return err
}

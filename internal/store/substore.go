package store

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// TryLockSubStoreOperation serializes remote ownership/content changes with
// local target mutations across control-plane processes. A busy operation
// fails immediately instead of occupying pool connections waiting for a lock
// while the holder needs those connections to finish its API workflow.
func (s *Store) TryLockSubStoreOperation(ctx context.Context, newEndpoints ...string) (context.Context, func(), error) {
	if tx, ok := ctx.Value(requestTransactionKey{}).(pgx.Tx); ok {
		_, err := s.lockSubStoreKeys(ctx, tx, "pg_try_advisory_xact_lock", newEndpoints)
		return ctx, func() {}, err // Released by the outer request commit or rollback.
	}
	connection, err := s.pool.Acquire(ctx)
	if err != nil {
		return ctx, nil, err
	}
	discard := func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = connection.Hijack().Close(cleanup)
	}
	keys, err := s.lockSubStoreKeys(ctx, connection, "pg_try_advisory_lock", newEndpoints)
	if err != nil {
		discard() // Closing also releases locks when the last reply was lost.
		return ctx, nil, err
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for i := len(keys) - 1; i >= 0; i-- {
				var unlocked bool
				if err := connection.QueryRow(cleanup, `SELECT pg_advisory_unlock(hashtextextended(current_schema() || ':qcontrolhub:substore:' || $1,0))`, keys[i]).Scan(&unlocked); err != nil || !unlocked {
					discard() // Never return a possibly locked connection to the pool.
					return
				}
			}
			connection.Release()
		})
	}
	return context.WithValue(ctx, sessionConnectionKey{}, connection), release, nil
}

func (s *Store) lockSubStoreKeys(ctx context.Context, db storeExecutor, lockFunction string, endpoints []string) ([]string, error) {
	var keys []string
	lock := func(key string) error {
		var locked bool
		if err := db.QueryRow(ctx, "SELECT "+lockFunction+"(hashtextextended(current_schema() || ':qcontrolhub:substore:' || $1,0))", key).Scan(&locked); err != nil {
			return err
		}
		if !locked {
			return fmt.Errorf("%w: 另有 Sub-Store 操作正在执行，请稍后重试", ErrConflict)
		}
		keys = append(keys, key)
		return nil
	}
	if err := lock("owner:" + scopeForConfig(ctx).OwnerID); err != nil {
		return nil, err
	}
	settings, err := s.subStoreSyncSettings(ctx, db)
	if err != nil {
		return nil, err
	}
	backends := map[string]bool{}
	if settings.BackendKey != "" {
		backends[settings.BackendKey] = true
	}
	for _, endpoint := range endpoints {
		if key := subStoreBackendKey(endpoint); key != "" {
			backends[key] = true
		}
	}
	for key := range backends {
		if err := lock("backend:" + key); err != nil {
			return nil, err
		}
	}
	return keys, nil
}

package store

import (
	"context"
	"errors"
	"iter"
	"maps"
	"net/netip"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

func restoreConnectionSnapshot(ctx context.Context, tx pgx.Tx, key string, now time.Time, budget int64) (*connectionSnapshotData, error) {
	var position, generation string
	err := tx.QueryRow(ctx, `SELECT snapshot::text,generation FROM client_connection_history_cache WHERE key=$1`, key).Scan(&position, &generation)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	limit := min(connectionSyncGroups, int(budget/(2*connectionRecordEstimate)))
	// Reject oversized durable rows before decoding their JSON in Go.
	rows, err := tx.Query(ctx, `SELECT group_key,CASE WHEN octet_length(data::text)<=$2 THEN data END
	  FROM client_connection_history_groups WHERE cache_key=$1 LIMIT $3`, key, min(budget, clientConnectionPageBudget), limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	groups := map[string]connectionGroup{}
	remaining := budget
	for rows.Next() {
		if len(groups) >= limit {
			return nil, errConnectionSnapshotBudget
		}
		var key string
		var group *connectionGroup
		if err := rows.Scan(&key, &group); err != nil {
			return nil, err
		}
		if group == nil {
			return nil, errConnectionSnapshotBudget
		}
		remaining -= connectionSnapshotGroupBytes(key, *group)
		if remaining < 0 {
			return nil, errConnectionSnapshotBudget
		}
		group.addr, _ = netip.ParseAddr(group.Record.ClientIP)
		group.Revision = 1
		groups[key] = *group
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return newConnectionSnapshot(groups, position, generation, now), nil
}

func (s *Store) saveConnectionSnapshot(ctx context.Context, key string, data *connectionSnapshotData, replace bool, dirty map[string]connectionLookupKey, groups map[string]connectionGroup) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	next := connectionDigest([]any{data.epoch, data.revision, data.position})
	if data.generation == "" {
		tag, err := tx.Exec(ctx, `INSERT INTO client_connection_history_cache (key,snapshot,generation) VALUES ($1,$2::text::pg_snapshot,$3) ON CONFLICT DO NOTHING`, key, data.position, next)
		if err != nil || tag.RowsAffected() != 1 {
			return err
		}
	} else {
		tag, err := tx.Exec(ctx, `UPDATE client_connection_history_cache SET snapshot=$2::text::pg_snapshot,generation=$3,updated_at=now() WHERE key=$1 AND generation=$4`, key, data.position, next, data.generation)
		if err != nil || tag.RowsAffected() != 1 {
			return err
		}
		// Delete old versions of changed groups; rows outside the dirty set
		// retain their stored representation across partial refreshes.
		if replace {
			_, err = tx.Exec(ctx, `DELETE FROM client_connection_history_groups WHERE cache_key=$1`, key)
		} else {
			keys := make([]string, 0, len(dirty))
			for key := range dirty {
				keys = append(keys, key)
			}
			slices.Sort(keys)
			_, err = tx.Exec(ctx, `DELETE FROM client_connection_history_groups WHERE cache_key=$1 AND group_key=ANY($2)`, key, keys)
		}
		if err != nil {
			return err
		}
	}
	if len(groups) != 0 {
		nextGroup, stop := iter.Pull2(maps.All(groups))
		defer stop()
		rows := pgx.CopyFromFunc(func() ([]any, error) {
			groupKey, group, ok := nextGroup()
			if !ok {
				return nil, nil
			}
			return []any{key, groupKey, group}, nil
		})
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"client_connection_history_groups"}, []string{"cache_key", "group_key", "data"}, rows); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	data.generation = next
	return nil
}

func (s *Store) pruneClientConnectionCache(ctx context.Context, now time.Time) error {
	cutoff := now.Add(-connectionJournalTTL)
	for {
		removed, err := s.pruneClientConnectionJournalBatch(ctx, cutoff)
		if err != nil {
			return err
		}
		if removed < connectionJournalPruneBatchSize {
			break
		}
	}
	_, err := s.drainRetention(ctx, `DELETE FROM client_connection_history_cache WHERE key IN (
		SELECT key FROM client_connection_history_cache WHERE updated_at < $1
		ORDER BY updated_at,key LIMIT $2 FOR UPDATE SKIP LOCKED)`, now.Add(-connectionSyncTTL), retentionBatchSize)
	return err
}

const connectionJournalPruneBatchSize = 5000

func (s *Store) pruneClientConnectionJournalBatch(ctx context.Context, cutoff time.Time) (int, error) {
	// Readers whose snapshot might still need any removed xid must rebuild.
	// Advance the floor atomically with each batch so an interrupted pass
	// keeps its progress without letting readers miss removed changes.
	var removed int
	err := s.pool.QueryRow(ctx, `
		WITH batch AS (
			SELECT ctid FROM client_connection_journal WHERE changed_at < $1
			ORDER BY changed_at LIMIT $2 FOR UPDATE SKIP LOCKED
		), removed AS (
			DELETE FROM client_connection_journal
			WHERE ctid=ANY(ARRAY(SELECT ctid FROM batch)) RETURNING xid
		), floor AS (SELECT xid FROM removed ORDER BY xid DESC LIMIT 1),
		advance AS (
			UPDATE client_connection_journal_floor j SET xid=floor.xid
			FROM floor WHERE j.id=1 AND j.xid<floor.xid
		)
		SELECT count(*) FROM removed`, cutoff, connectionJournalPruneBatchSize).Scan(&removed)
	return removed, err
}

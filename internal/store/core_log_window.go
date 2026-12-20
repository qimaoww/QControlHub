package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"hash"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

// CoreLogWindow is evidence for a single HTTP validator, not a log cache. It
// contains neither messages nor selectors. Only a newly authorized read can
// establish that all the same rows, in the same order, are still present.
type CoreLogWindow struct {
	keys    [sha256.Size]byte
	upper   int64
	started time.Time
}

// Sample the horizon in the same statement as the tuples. It bounds the epoch
// of their 32-bit writer IDs; it is NOT a test for other active transactions.
// A transaction can write more than one version with the same xmin. Do not
// issue or consume evidence from a writer, a replica or a request transaction.
const coreLogWindowSnapshot = `pg_postmaster_start_time(),
 (SELECT CASE WHEN pg_is_in_recovery() OR pg_current_xact_id_if_assigned() IS NOT NULL THEN 0
 ELSE pg_snapshot_xmax(pg_current_snapshot())::text::bigint END)`

func (s *Store) ListCoreLogsWithWindow(ctx context.Context, query CoreLogQuery) ([]core.CoreLogEntry, CoreLogWindow, error) {
	if _, scoped := requestConfigScope(ctx); !scoped || HasRequestTransaction(ctx) {
		entries, err := s.ListCoreLogs(ctx, query)
		return entries, CoreLogWindow{}, err
	}
	builder := coreLogWindowBuilder{digest: sha256.New()}
	entries, err := s.listCoreLogs(ctx, query, &builder)
	if err != nil || len(entries) == 0 || builder.digest == nil {
		return entries, CoreLogWindow{}, err
	}
	builder.digest.Sum(builder.window.keys[:0])
	return entries, builder.window, nil
}

// Special/frozen IDs, apparent future IDs and ages ambiguous under PostgreSQL's
// half-range transaction arithmetic cannot establish a version in this epoch.
func validCoreLogWriters(upper, oldest, newest int64) bool {
	limit := int64(uint32(upper))
	return upper > 0 && oldest >= 3 && newest >= oldest && newest < limit && limit-oldest < 1<<31
}

// The full read hashes the very same record_send bytes that string_agg joins
// on a conditional read. DriverBytes is consumed before advancing to the next row.
type coreLogWindowBuilder struct {
	window   CoreLogWindow
	digest   hash.Hash
	version  pgtype.DriverBytes
	writer   int64
	previous int64
}

func (b *coreLogWindowBuilder) add(id int64) {
	if b.digest == nil {
		return
	}
	// The public cursor orders by ID only, including across engine streams.
	ordered := id > 0 && (b.previous == 0 || b.previous > id)
	if !ordered || len(b.version) == 0 || !validCoreLogWriters(b.window.upper, b.writer, b.writer) {
		b.digest = nil
		return
	}
	b.previous = id
	b.digest.Write(b.version)
}

func (w CoreLogWindow) matches(started time.Time, upper, oldest, newest int64, keys []byte) bool {
	return !w.started.IsZero() && w.started.Equal(started) && upper >= w.upper && upper>>32 == w.upper>>32 &&
		validCoreLogWriters(w.upper, oldest, newest) && validCoreLogWriters(upper, oldest, newest) && bytes.Equal(keys, w.keys[:])
}

func (s *Store) CoreLogWindowUnchanged(ctx context.Context, query CoreLogQuery, window CoreLogWindow) (bool, error) {
	if _, scoped := requestConfigScope(ctx); !scoped || HasRequestTransaction(ctx) || window.upper == 0 {
		return false, nil
	}
	query, engines, err := normalizeCoreLogQuery(query)
	if err != nil {
		return false, err
	}
	statement, args := authorizedCoreLogWindowStatement(ctx, query, engines, coreLogVersions)
	var started time.Time
	var upper, oldest, newest int64
	var keys []byte
	err = s.pool.QueryRow(ctx, `SELECT `+coreLogWindowSnapshot+`,
		COALESCE(min(logs.writer),0), COALESCE(max(logs.writer),0),
		sha256(string_agg(logs.version_key, ''::bytea ORDER BY logs.id DESC))
		FROM (`+statement+`) logs`, args...).Scan(&started, &upper, &oldest, &newest, &keys)
	if err != nil {
		return false, err
	}
	return window.matches(started, upper, oldest, newest, keys), nil
}

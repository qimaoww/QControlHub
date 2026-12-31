package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

const probeRollupSpan = 5 * time.Minute

// BuildDashboardProbeRollup prepares at most one pair-hour of closed spans.
// Lock the markers before taking the source snapshot (READ COMMITTED). A writer
// arriving during the build will invalidate the affected span before it commits.
func (s *Store) BuildDashboardProbeRollup(ctx context.Context) (bool, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `
		WITH first_pending AS MATERIALIZED (
			SELECT pair_id,bucket FROM dashboard_probe_rollups
			WHERE tallies IS NULL AND bucket < date_bin('5 minutes',now(),'epoch')
			ORDER BY bucket,pair_id LIMIT 1
		)
		SELECT r.pair_id, r.bucket, greatest(2,jsonb_array_length(NULLIF(p.nodes,'null'::jsonb))), p.bidirectional
		FROM first_pending f JOIN dashboard_probe_rollups r ON r.pair_id=f.pair_id
		JOIN dashboard_probe_pairs p ON p.id=r.pair_id
		WHERE r.bucket >= f.bucket AND r.bucket < f.bucket + interval '1 hour'
		  AND r.bucket < date_bin('5 minutes',now(),'epoch') AND r.tallies IS NULL
		ORDER BY r.bucket FOR UPDATE OF r SKIP LOCKED`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var pairID string
	var nodes int
	var bidirectional bool
	var starts []time.Time
	for rows.Next() {
		var start time.Time
		if err := rows.Scan(&pairID, &start, &nodes, &bidirectional); err != nil {
			return false, err
		}
		starts = append(starts, start)
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if len(starts) == 0 {
		return true, tx.Commit(ctx)
	}

	// Slot zero is the chain total; slot i+1 is hop i, including missing hops.
	// Read only the dirty spans, even if intervening spans are already complete.
	rows, err = tx.Query(ctx, `
		SELECT slot, sample.forward, sample.reverse, sample.hops
		FROM unnest($2::timestamptz[]) WITH ORDINALITY AS span(start_at,slot)
		CROSS JOIN LATERAL (
			SELECT forward,reverse,hops FROM dashboard_probe_samples
			WHERE pair_id=$1 AND sampled_at>=start_at AND sampled_at<start_at+interval '5 minutes'
			ORDER BY sampled_at DESC,id DESC LIMIT $3
		) sample`, pairID, starts, dashboardProbeMaxRetainedSamples)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	tallies := make([][]core.DashboardProbeHistoryTally, len(starts))
	for rows.Next() {
		var slot int
		var sample core.DashboardProbeSample
		if err := rows.Scan(&slot, &sample.Forward, &sample.Reverse, &sample.Hops); err != nil {
			return false, err
		}
		// As in the direct projection, only legacy chain totals infer
		// their outcome from the full hop list.
		if nodes > 2 {
			sample.NormalizeOutcomes()
		}
		if tallies[slot-1] == nil {
			tallies[slot-1] = make([]core.DashboardProbeHistoryTally, nodes)
		}
		span := tallies[slot-1]
		span[0].Add(sample, nil, nodes == 2, bidirectional)
		for hop := range nodes - 1 {
			span[hop+1].Add(sample, &hop, nodes == 2, bidirectional)
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	_, err = tx.Exec(ctx, `
		WITH batch AS (
			SELECT start_at, NULLIF($3::jsonb -> (slot::int-1),'null'::jsonb) AS data
			FROM unnest($2::timestamptz[]) WITH ORDINALITY AS span(start_at,slot)
		), removed AS (
			DELETE FROM dashboard_probe_rollups r USING batch b
			WHERE r.pair_id=$1 AND r.bucket=b.start_at AND b.data IS NULL
		)
		UPDATE dashboard_probe_rollups r SET tallies=b.data,bidirectional=$4 FROM batch b
		WHERE r.pair_id=$1 AND r.bucket=b.start_at AND b.data IS NOT NULL`, pairID, starts, tallies, bidirectional)
	if err != nil {
		return false, err
	}
	return false, tx.Commit(ctx)
}

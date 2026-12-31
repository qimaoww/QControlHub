package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

func (s *Store) DashboardProbeHistory(ctx context.Context, id, period string, hop *int) (core.DashboardProbeHistoryResponse, error) {
	var empty core.DashboardProbeHistoryResponse
	window, bucket := core.DashboardProbeHistoryWindow(period)
	if window == 0 {
		return empty, fmt.Errorf("%w: 不支持该探测历史时段", ErrInvalid)
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return empty, err
	}
	defer tx.Rollback(ctx)
	pair, err := scanDashboardProbePairTx(ctx, tx, id, scopeForConfig(ctx).OwnerID, "")
	if err != nil {
		return empty, err
	}
	if hop != nil && (*hop < 0 || *hop >= len(pair.Nodes)-1) {
		return empty, fmt.Errorf("%w: hop 超出当前链路跳数", ErrInvalid)
	}
	now := time.Now().UTC()
	history := core.NewDashboardProbeHistory(pair, period, hop, now)
	raw := probeHistoryRanges{}
	if bucket > probeRollupSpan && !HasRequestTransaction(ctx) {
		raw, err = probeHistoryGaps(ctx, tx, pair, hop, now.Add(-window), now, bucket, history)
		if err != nil {
			return empty, err
		}
	}
	var rows pgx.Rows
	if len(raw.starts) == 0 {
		// An outer transaction may be READ COMMITTED: use one statement
		// there too, so detail and rollups cannot cross snapshots.
		// Short windows and retention backlogs keep the original newest-N
		// ordering, including the ID tie-breaker before filtering sparse hops.
		rows, err = tx.Query(ctx, probeHistoryDirectSQL, pair.ID, now.Add(-window), now, dashboardProbeMaxRetainedSamples, hop, len(pair.Nodes) > 2)
	} else {
		rows, err = tx.Query(ctx, probeHistoryEdgesSQL, pair.ID, raw.starts, raw.ends, dashboardProbeMaxRetainedSamples, hop, len(pair.Nodes) > 2)
	}
	if err != nil {
		return empty, err
	}
	defer rows.Close()

	for rows.Next() {
		var sample core.DashboardProbeSample
		if err := rows.Scan(&sample.SampledAt, &sample.Forward, &sample.Reverse, &sample.Hops); err != nil {
			return empty, err
		}
		sample.NormalizeOutcomes()
		history.Add(sample)
	}
	if err := rows.Err(); err != nil {
		return empty, err
	}
	if err := tx.Commit(ctx); err != nil {
		return empty, err
	}
	return history.Result(), nil
}

// Modern chain totals already carry an outcome. Only historical totals
// without one need the full hop array. A per-hop read selects by identity,
// not array position: old reports may be sparse or out of order.
const probeHistoryColumns = `
		SELECT sampled_at,
			CASE WHEN $5::integer IS NULL OR NOT $6 THEN forward END,
			CASE WHEN $5 IS NULL OR NOT $6 THEN reverse END,
			CASE
				WHEN $5 IS NOT NULL AND $6 THEN (
					SELECT jsonb_build_array(segment) FROM jsonb_array_elements(NULLIF(hops,'null'::jsonb)) segment
					WHERE COALESCE(segment->>'hop_index','0') = $5::text LIMIT 1)
				WHEN $5 IS NOT NULL THEN hops
				WHEN $6 AND ((forward IS NOT NULL AND forward <> 'null' AND COALESCE(forward->>'outcome','') = '')
					OR (reverse IS NOT NULL AND reverse <> 'null' AND COALESCE(reverse->>'outcome','') = '')) THEN hops
			END
`

const probeHistoryDirectSQL = probeHistoryColumns + `
	FROM dashboard_probe_samples
	WHERE pair_id=$1 AND sampled_at >= $2 AND sampled_at <= $3
	  AND sampled_at >= (SELECT ` + probeSeriesStartSQL + ` FROM dashboard_probe_pairs WHERE id=$1)
	ORDER BY sampled_at DESC, id DESC LIMIT $4`

// The count guard in probeHistoryGaps guarantees that even all spans together
// fit the cap. There is no need to sort wide JSON records on the hot path.
const probeHistoryEdgesSQL = probeHistoryColumns + `
	FROM unnest($2::timestamptz[], $3::timestamptz[]) span(lo,hi)
	CROSS JOIN LATERAL (
		SELECT sampled_at,forward,reverse,hops FROM dashboard_probe_samples
		WHERE pair_id=$1 AND sampled_at>=lo AND sampled_at<hi LIMIT $4
	) sample LIMIT $4`

type probeHistoryRanges struct {
	starts, ends []time.Time
}

func (r *probeHistoryRanges) add(start, end time.Time) {
	if start.Before(end) {
		r.starts = append(r.starts, start)
		r.ends = append(r.ends, end)
	}
}

func probeHistoryGaps(ctx context.Context, tx pgx.Tx, pair core.DashboardProbePair, hop *int, from, now time.Time, bucket time.Duration, history *core.DashboardProbeHistory) (probeHistoryRanges, error) {
	var raw probeHistoryRanges
	var start time.Time
	var retained int64
	err := tx.QueryRow(ctx, `SELECT greatest($2::timestamptz,`+probeSeriesStartSQL+`), coalesce(c.retained,0)
		FROM dashboard_probe_pairs p LEFT JOIN dashboard_probe_sample_counts c ON c.pair_id=p.id
		WHERE p.id=$1`, pair.ID, from).Scan(&start, &retained)
	if err != nil || retained > dashboardProbeMaxRetainedSamples {
		return raw, err
	}
	slot := 0
	if hop != nil {
		slot = *hop + 1
	}
	rows, err := tx.Query(ctx, `SELECT bucket, tallies -> $4::integer FROM dashboard_probe_rollups
		WHERE pair_id=$1 AND bucket >= $2 AND bucket <= $3 AND bidirectional=$5
		  AND jsonb_array_length(tallies)=$6 ORDER BY bucket`, pair.ID, start, now.Add(-probeRollupSpan), slot, pair.Bidirectional, len(pair.Nodes))
	if err != nil {
		return raw, err
	}
	defer rows.Close()
	for rows.Next() {
		var at time.Time
		var tally core.DashboardProbeHistoryTally
		if err := rows.Scan(&at, &tally); err != nil {
			return raw, err
		}
		// Chart buckets move with the request, not the UTC rollup grid.
		// Leave every straddling span in the raw complement, not just the
		// leading and trailing spans of the entire window.
		if at.Before(from) || at.Sub(from)%bucket > bucket-probeRollupSpan {
			continue
		}
		raw.add(start, at)
		history.AddTally(at, tally)
		start = at.Add(probeRollupSpan)
	}
	// PostgreSQL timestamps have microsecond precision. Include the upper
	// endpoint exactly once while keeping all intermediate spans half-open.
	raw.add(start, now.Truncate(time.Microsecond).Add(time.Microsecond))
	return raw, rows.Err()
}

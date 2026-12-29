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
	window, _ := core.DashboardProbeHistoryWindow(period)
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
	// Modern chain totals already carry an outcome. Only historical totals
	// without one need the full hop array. A per-hop read selects by identity,
	// not array position: old reports may be sparse or out of order.
	chain := len(pair.Nodes) > 2
	rows, err := tx.Query(ctx, `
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
		FROM dashboard_probe_samples
		WHERE pair_id=$1 AND sampled_at >= $2 AND sampled_at <= $3
		  AND sampled_at >= (SELECT `+probeSeriesStartSQL+` FROM dashboard_probe_pairs WHERE id=$1)
		ORDER BY sampled_at DESC, id DESC LIMIT $4`, pair.ID, now.Add(-window), now, dashboardProbeMaxRetainedSamples, hop, chain)
	if err != nil {
		return empty, err
	}
	defer rows.Close()

	history := core.NewDashboardProbeHistory(pair, period, hop, now)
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

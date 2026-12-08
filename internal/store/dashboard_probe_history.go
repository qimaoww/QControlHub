package store

import (
	"context"
	"encoding/json"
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
	pair, err := scanDashboardProbePairTx(ctx, tx, id, scopeForConfig(ctx).OwnerID, false)
	if err != nil {
		return empty, err
	}
	if hop != nil && (*hop < 0 || *hop >= len(pair.Nodes)-1) {
		return empty, fmt.Errorf("%w: hop 超出当前链路跳数", ErrInvalid)
	}
	now := time.Now().UTC()
	rows, err := tx.Query(ctx, `
		SELECT sampled_at, forward, reverse, hops FROM dashboard_probe_samples
		WHERE pair_id=$1 AND sampled_at >= $2 AND sampled_at <= $3
		ORDER BY sampled_at DESC, id DESC LIMIT $4`, pair.ID, now.Add(-window), now, dashboardProbeMaxRetainedSamples)
	if err != nil {
		return empty, err
	}
	defer rows.Close()

	var samples []core.DashboardProbeSample
	for rows.Next() {
		var sample core.DashboardProbeSample
		var forward, reverse, hops []byte
		if err := rows.Scan(&sample.SampledAt, &forward, &reverse, &hops); err != nil {
			return empty, err
		}
		if hop == nil || len(pair.Nodes) == 2 {
			if len(forward) > 0 && string(forward) != "null" {
				if err := json.Unmarshal(forward, &sample.Forward); err != nil {
					return empty, err
				}
			}
			if len(reverse) > 0 && string(reverse) != "null" {
				if err := json.Unmarshal(reverse, &sample.Reverse); err != nil {
					return empty, err
				}
			}
		}
		legacyChain := len(pair.Nodes) > 2 && ((sample.Forward != nil && sample.Forward.Outcome == "") ||
			(sample.Reverse != nil && sample.Reverse.Outcome == ""))
		if (hop != nil || legacyChain) && len(hops) > 0 && string(hops) != "null" {
			if err := json.Unmarshal(hops, &sample.Hops); err != nil {
				return empty, err
			}
		}
		sample.NormalizeOutcomes()
		samples = append(samples, sample)
	}
	if err := rows.Err(); err != nil {
		return empty, err
	}
	if err := tx.Commit(ctx); err != nil {
		return empty, err
	}
	return core.AggregateDashboardProbeHistory(pair, period, hop, now, samples), nil
}

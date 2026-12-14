package store

import (
	"context"
	"fmt"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

const MetricSampleInterval = time.Minute

// RecordAgentMetricSamples snapshots the current metrics of every active
// agent once per interval. The control-plane receipt time identifies the report
// across recorder retries. A node that stops reporting leaves a gap in history.
func (s *Store) RecordAgentMetricSamples(ctx context.Context, sampledAt time.Time) (int64, error) {
	return s.recordAgentMetricSamples(ctx, sampledAt.Add(-MetricSampleInterval), sampledAt)
}

// RecordCurrentAgentMetricSamples allows for late reports and a heartbeat
// committed between reading the clock and acquiring the database snapshot.
// Overlapping windows still use the original report time as the unique key.
func (s *Store) RecordCurrentAgentMetricSamples(ctx context.Context) (int64, error) {
	now := time.Now().UTC()
	const grace = 30 * time.Second
	return s.recordAgentMetricSamples(ctx, now.Add(-MetricSampleInterval-grace), now.Add(grace))
}

func (s *Store) recordAgentMetricSamples(ctx context.Context, after, through time.Time) (int64, error) {
	result, err := s.pool.Exec(ctx, `
		INSERT INTO metric_samples (
			agent_id, sampled_at, cpu_percent, memory_percent, rx_rate_bps, tx_rate_bps,
			cpu_cores, cpu_available, memory_available, memory_used_bytes, memory_total_bytes,
			disk_used_bytes, disk_total_bytes, network_rate_available, network_rx_bytes, network_tx_bytes
		)
		SELECT agents.id, m.collected_at,
			CASE WHEN m.cpu_available THEN m.cpu_percent ELSE COALESCE(m.sampled_cpu_percent, 0) END,
			CASE WHEN m.memory_available AND m.memory_total_bytes > 0
				THEN 100.0 * m.memory_used_bytes / m.memory_total_bytes ELSE 0 END,
			CASE WHEN rate.available THEN m.network_rx_bps ELSE 0 END,
			CASE WHEN rate.available THEN m.network_tx_bps ELSE 0 END,
			m.cpu_cores, m.cpu_available IS TRUE OR m.sampled_cpu_percent IS NOT NULL, m.memory_available IS TRUE,
			CASE WHEN m.memory_available THEN m.memory_used_bytes END,
			CASE WHEN m.memory_available THEN m.memory_total_bytes END,
			CASE WHEN m.disk_available THEN m.disk_used_bytes END,
			CASE WHEN m.disk_available THEN m.disk_total_bytes END,
			rate.available,
			CASE WHEN m.network_available THEN m.network_rx_bytes END,
			CASE WHEN m.network_available THEN m.network_tx_bytes END
		FROM agents
		JOIN agent_live_state live ON live.agent_id = agents.id
		CROSS JOIN LATERAL jsonb_to_record(live.metrics) AS m(
			collected_at timestamptz, cpu_cores integer, cpu_available boolean, cpu_percent real, sampled_cpu_percent real,
			memory_available boolean, memory_used_bytes bigint, memory_total_bytes bigint,
			disk_available boolean, disk_used_bytes bigint, disk_total_bytes bigint,
			network_available boolean, network_rate_available boolean, network_rx_bps bigint, network_tx_bps bigint,
			network_rx_bytes bigint, network_tx_bytes bigint
		)
		CROSS JOIN LATERAL (SELECT m.network_available IS TRUE AND m.network_rate_available IS NOT FALSE AS available) rate
		WHERE revoked_at IS NULL AND m.collected_at > $1 AND m.collected_at <= $2
		ON CONFLICT (agent_id, sampled_at) DO NOTHING`, after, through)
	if err != nil {
		return 0, fmt.Errorf("record metric samples: %w", err)
	}
	return result.RowsAffected(), nil
}

// MetricSamples returns historical samples for one agent ordered oldest first.
// The caller picks the window (for example the last 24 hours) and a limit so
// chart rendering stays bounded.
func (s *Store) MetricSamples(ctx context.Context, agentID string, since time.Time, limit int) ([]core.MetricSample, error) {
	if err := requireAgentAccess(ctx, s.pool, agentID); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT sampled_at, cpu_percent, memory_percent, rx_rate_bps, tx_rate_bps,
			COALESCE(cpu_cores, 0), cpu_available, memory_available, memory_used_bytes, memory_total_bytes,
			disk_used_bytes, disk_total_bytes, network_rate_available, network_rx_bytes, network_tx_bytes
		FROM metric_samples
		WHERE agent_id=$1 AND sampled_at >= $2
		ORDER BY sampled_at ASC
		LIMIT $3`, agentID, since, limit)
	if err != nil {
		return nil, fmt.Errorf("read metric samples: %w", err)
	}
	defer rows.Close()
	samples := make([]core.MetricSample, 0, 32)
	for rows.Next() {
		var sample core.MetricSample
		if err := rows.Scan(&sample.SampledAt, &sample.CPUPercent, &sample.MemoryPercent, &sample.RXRateBPS, &sample.TXRateBPS,
			&sample.CPUCores, &sample.CPUAvailable, &sample.MemoryAvailable, &sample.MemoryUsedBytes, &sample.MemoryTotalBytes,
			&sample.DiskUsedBytes, &sample.DiskTotalBytes, &sample.NetworkRateAvailable, &sample.NetworkRXBytes, &sample.NetworkTXBytes); err != nil {
			return nil, fmt.Errorf("scan metric sample: %w", err)
		}
		samples = append(samples, sample)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate metric samples: %w", err)
	}
	return samples, nil
}

// PruneMetricSamples deletes samples older than the retention window and
// returns the number of removed rows.
func (s *Store) PruneMetricSamples(ctx context.Context, olderThan time.Time) (int64, error) {
	args := []any{olderThan}
	where := workspaceOwnerClause(ctx, "owner_id", &args)
	result, err := s.pool.Exec(ctx, `DELETE FROM metric_samples WHERE sampled_at < $1
		AND agent_id IN(SELECT id FROM agents WHERE true`+where+`)`, args...)
	if err != nil {
		return 0, fmt.Errorf("prune metric samples: %w", err)
	}
	return result.RowsAffected(), nil
}

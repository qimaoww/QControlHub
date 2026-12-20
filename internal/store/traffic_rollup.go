package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

// Saturate each policy/day exactly as the detail query does, then sum the
// policies as numeric. An undated amount is never added to the dated bytes.
// The private per-policy split lets a changed deployment alter the current-user
// ranking without rewriting history or persisting anyone's permission set.
func trafficDayAggregate(where string) string {
	return `SELECT jsonb_strip_nulls(jsonb_build_object(
		'policy_count',count(*),'received_bytes',sum(rx),'sent_bytes',sum(tx),'used_bytes',sum(used),
		'undated_since',to_char(min(since),'YYYY-MM-DD'),
		'undated_received_bytes',sum(undated_rx),'undated_sent_bytes',sum(undated_tx),
		'month_undated_received_bytes',sum(month_rx),'month_undated_sent_bytes',sum(month_tx),
		'peak_sampled',bool_or(sampled),'peak_receive_bps',max(peak_rx),'peak_send_bps',max(peak_tx),
		'sample_count',sum(samples))) AS totals,
		jsonb_object_agg(policy_id,jsonb_build_array(rx,tx)) AS contributions
	FROM (
		SELECT policy_id,
			least(9223372036854775807,sum(received_bytes)) rx,least(9223372036854775807,sum(sent_bytes)) tx,
			least(9223372036854775807,sum(used_bytes)) used,min(undated_since) since,
			least(9223372036854775807,sum(undated_received_bytes)) undated_rx,
			least(9223372036854775807,sum(undated_sent_bytes)) undated_tx,
			least(9223372036854775807,sum(month_undated_received_bytes)) month_rx,
			least(9223372036854775807,sum(month_undated_sent_bytes)) month_tx,
			bool_or(peak_sampled OR peak_receive_bps>0 OR peak_send_bps>0) sampled,
			max(peak_receive_bps) peak_rx,max(peak_send_bps) peak_tx,least(9223372036854775807,sum(sample_count)) samples
		FROM port_traffic_daily_usage usage WHERE ` + where + ` GROUP BY policy_id
	) policies HAVING count(*)>0`
}

// Rebuild a single closed UTC node/day. Writers invalidate it in their own
// transaction, waiting for this lock if their changes race the rebuild.
func (s *Store) BuildTrafficRollup(ctx context.Context) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var agent string
	var day time.Time
	err = tx.QueryRow(ctx, `SELECT agent_id,usage_date FROM port_traffic_rollup_days
		WHERE totals IS NULL AND usage_date < (now() AT TIME ZONE 'UTC')::date
		ORDER BY usage_date,agent_id LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&agent, &day)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `UPDATE port_traffic_rollup_days d SET totals=b.totals,contributions=b.contributions
		FROM (`+trafficDayAggregate(`agent_id=$1 AND usage_date=$2`)+`) b WHERE d.agent_id=$1 AND d.usage_date=$2`, agent, day)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM port_traffic_rollup_days WHERE agent_id=$1 AND usage_date=$2`, agent, day); err != nil {
			return false, err
		}
	}
	return false, tx.Commit(ctx)
}

func trafficSummaryStatement(ctx context.Context, agentID, policyID string, month time.Time, current []string) (string, []any) {
	start := time.Date(month.UTC().Year(), month.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	scope := scopeForConfig(ctx)
	full := scope.Admin || strings.HasPrefix(scope.OwnerID, "token_")
	args := []any{start, start.AddDate(0, 1, 0), agentID, policyID, current, full, scope.OwnerID}
	nodes := agentAccessClause(ctx, "a.id", &args)
	// Shared recipients must apply live policy, engine and generation filters
	// before grouping. Whole-node rollups are never used for those reads.
	raw := trafficDayAggregate(`d.totals IS NULL AND usage.agent_id=n.id AND usage.usage_date=days.day
		AND ($4='' OR usage.policy_id=$4)` + dailyTrafficAccessClause(ctx, &args))
	return `WITH nodes AS (
		SELECT a.id,a.owner_id FROM agents a WHERE a.revoked_at IS NULL AND ($3='' OR a.id=$3)` + nodes + `
	), days AS (SELECT $1::date+i AS day FROM generate_series(0,($2::date-$1::date)-1) i),
	buckets AS (
		SELECT n.id,days.day,coalesce(d.totals,r.totals) totals,coalesce(d.contributions,r.contributions) contributions
		FROM nodes n CROSS JOIN days LEFT JOIN port_traffic_rollup_days d
		ON d.agent_id=n.id AND d.usage_date=days.day AND $4='' AND ($6::boolean OR n.owner_id=$7)
		LEFT JOIN LATERAL (` + raw + `) r ON true
	)
	SELECT totals || jsonb_build_object('agent_id',id,'day',to_char(day,'YYYY-MM-DD')) ||
		CASE WHEN $5::text[] IS NULL THEN '{}'::jsonb
		WHEN cardinality($5)=0 THEN '{"current_policy_count":0,"current_received_bytes":0,"current_sent_bytes":0}'::jsonb
		ELSE (SELECT jsonb_build_object('current_policy_count',count(*),
			'current_received_bytes',coalesce(sum((value->>0)::numeric),0),
			'current_sent_bytes',coalesce(sum((value->>1)::numeric),0))
			FROM jsonb_each(contributions) WHERE key IN (SELECT unnest($5::text[]))) END
	FROM buckets WHERE totals IS NOT NULL ORDER BY day,id`, args
}

// Resolve only the identities used for the current-user ranking. Do not load
// accounting, quota envelopes or process acknowledgements for this read.
func (s *Store) currentTrafficPolicyIDs(ctx context.Context, tx requestExecutor, agentID, policyID string) ([]string, error) {
	args := []any{agentID, policyID}
	where := trafficAccessClause(ctx, "p.agent_id", "p.id", &args)
	rows, err := tx.Query(ctx, `SELECT p.id,p.agent_id,p.engine,p.port,coalesce(p.share_id,''),p.config_id,p.config_version
		FROM port_traffic_policies p WHERE ($1='' OR p.agent_id=$1) AND ($2='' OR p.id=$2)`+where, args...)
	if err != nil {
		return nil, err
	}
	policies, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (core.PortTrafficPolicy, error) {
		var p core.PortTrafficPolicy
		err := row.Scan(&p.ID, &p.AgentID, &p.Engine, &p.Port, &p.ShareID, &p.ConfigID, &p.ConfigVersion)
		return p, err
	})
	ids := make([]string, 0)
	if err != nil || len(policies) == 0 {
		return ids, err
	}
	endpoints, err := s.appliedTrafficEndpoints(ctx, tx, agentID)
	if err != nil {
		return nil, err
	}
	for _, p := range confirmedTrafficPolicies(policies, endpoints) {
		if p.IsCurrentUser {
			ids = append(ids, p.ID)
		}
	}
	return ids, nil
}

func (s *Store) withTrafficSummary(ctx context.Context, agentID, policyID string, month time.Time, dashboard bool, read func(requestExecutor, string, []any) error) error {
	// The current-account mapping and usage must see the same grants and
	// deployments. Both views use the same uncompiled read path.
	return s.withReadOnlyNoJIT(ctx, pgx.RepeatableRead, func(reader requestExecutor) error {
		var current []string
		if dashboard {
			var err error
			current, err = s.currentTrafficPolicyIDs(ctx, reader, agentID, policyID)
			if err != nil {
				return err
			}
		}
		query, args := trafficSummaryStatement(ctx, agentID, policyID, month, current)
		return read(reader, query, args)
	})
}

func (s *Store) TrafficSummary(ctx context.Context, agentID, policyID string, month time.Time, dashboard bool) ([]json.RawMessage, error) {
	var days []json.RawMessage
	err := s.withTrafficSummary(ctx, agentID, policyID, month, dashboard, func(reader requestExecutor, query string, args []any) error {
		rows, err := reader.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		days, err = pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
		return err
	})
	return days, err
}

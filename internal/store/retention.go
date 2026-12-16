package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

func (s *Store) PruneTasks(ctx context.Context, olderThan time.Time) (int64, error) {
	args := []any{olderThan}
	where := workspaceOwnerClause(ctx, "t.owner_id", &args)
	result, err := s.pool.Exec(ctx, `DELETE FROM tasks t WHERE status IN ('succeeded','failed','canceled') AND COALESCE(finished_at,created_at) < $1
		AND NOT EXISTS(SELECT 1 FROM agent_shared_instance_ownership state WHERE state.applied_task_id=t.id OR state.last_task_id=t.id
			OR state.agent_id=t.agent_id AND state.engine=t.engine AND state.share_id=t.shared_traffic_id
			AND state.config_id=t.config_id AND state.config_version=t.config_version AND t.action='deploy' AND t.status='succeeded')
		AND NOT (status='succeeded' AND action IN ('deploy','import-existing') AND NOT EXISTS(
			SELECT 1 FROM tasks newer WHERE newer.agent_id=t.agent_id AND newer.engine=t.engine
			AND newer.owner_id=t.owner_id
			AND newer.status='succeeded' AND newer.action IN ('deploy','import-existing')
			AND (newer.finished_at,newer.id)>(t.finished_at,t.id)))`+where, args...)
	if err != nil {
		return 0, fmt.Errorf("prune tasks: %w", err)
	}
	return result.RowsAffected(), nil
}

func (s *Store) PruneConfigRevisions(ctx context.Context, keep int) (int64, error) {
	if keep < 1 {
		return 0, nil
	}
	args := []any{keep}
	where := workspaceOwnerClause(ctx, "config.owner_id", &args)
	result, err := s.pool.Exec(ctx, `
		WITH old AS (
			SELECT config_id,version FROM (
				SELECT revision.config_id,revision.version,row_number() OVER (PARTITION BY revision.config_id ORDER BY revision.version DESC) AS position
				FROM config_revisions revision JOIN configs config ON config.id=revision.config_id WHERE true`+where+`
			) ranked WHERE position > $1
		)
		DELETE FROM config_revisions revision USING old
		WHERE revision.config_id=old.config_id AND revision.version=old.version
		AND NOT EXISTS(SELECT 1 FROM agent_engine_ownership deployed
			WHERE deployed.config_id=revision.config_id AND deployed.config_version=revision.version)
		AND NOT EXISTS(SELECT 1 FROM agent_shared_instance_ownership deployed
			WHERE deployed.config_id=revision.config_id AND deployed.config_version=revision.version)
		AND NOT EXISTS(SELECT 1 FROM (`+latestDeploymentsSQL+`) deployed
			WHERE deployed.config_id=revision.config_id AND deployed.config_version=revision.version)
		AND NOT EXISTS(SELECT 1 FROM tasks t WHERE t.config_id=revision.config_id AND t.config_version=revision.version
			AND t.status IN ('pending','running'))`, args...)
	if err != nil {
		return 0, fmt.Errorf("prune config revisions: %w", err)
	}
	return result.RowsAffected(), nil
}

// Prune outside the diagnostic result transaction: finding each pair's count
// cutoff walks its history index even when there is nothing to delete.
func (s *Store) pruneDashboardProbeSamples(ctx context.Context, now time.Time) error {
	// The history index leads with pair_id. Drive the expiry scan by group
	// instead of walking the entire index for a timestamp-only predicate.
	if _, err := s.pool.Exec(ctx, `
		DELETE FROM dashboard_probe_samples sample
		USING dashboard_probe_pairs pair
		CROSS JOIN LATERAL (
			SELECT ctid FROM dashboard_probe_samples
			WHERE pair_id=pair.id AND sampled_at < $1 OFFSET 0
		) expired
		WHERE sample.ctid=expired.ctid`,
		now.Add(-core.DashboardProbeRetentionWindow)); err != nil {
		return fmt.Errorf("prune expired dashboard probe samples: %w", err)
	}
	_, err := s.pool.Exec(ctx, `
		DELETE FROM dashboard_probe_samples sample
		USING dashboard_probe_pairs pair
		CROSS JOIN LATERAL (
			SELECT sampled_at, id FROM dashboard_probe_samples
			WHERE pair_id=pair.id ORDER BY sampled_at DESC, id DESC
			OFFSET $1 LIMIT 1
		) overflow
		WHERE sample.pair_id=pair.id AND (sample.sampled_at, sample.id) <= (overflow.sampled_at, overflow.id)`,
		dashboardProbeMaxRetainedSamples)
	if err != nil {
		return fmt.Errorf("prune excess dashboard probe samples: %w", err)
	}
	return nil
}

// MaintainAccountData recovers expired leases. Only owners with a running
// task can have work here; do not scan historical tables on every tick.
func (s *Store) MaintainAccountData(ctx context.Context, now time.Time, prune bool) error {
	// The active owner set is small. Fetch encrypted user settings in the
	// same snapshot and release the connection before any recovery writes.
	rows, err := s.pool.Query(ctx, `SELECT active.owner_id,policy.content,policy.revision,policy.updated_at
		FROM (SELECT DISTINCT owner_id FROM tasks
			WHERE status='running' AND action<>'network-diagnostic' AND started_at IS NOT NULL) active
		LEFT JOIN user_panel_settings policy USING(owner_id) ORDER BY active.owner_id`)
	if err != nil {
		return err
	}
	type activeOwner struct {
		ID        string
		Content   *string
		Revision  *int64
		UpdatedAt *time.Time
	}
	owners, err := pgx.CollectRows(rows, pgx.RowToStructByPos[activeOwner])
	if err != nil {
		return err
	}
	var failures []error
	for _, owner := range owners {
		account := WithConfigScope(ctx, owner.ID, true)
		settings := core.DefaultPanelSettings()
		var err error
		if owner.ID == "" {
			settings, err = s.PanelSettings(account)
		} else if owner.Content != nil {
			settings, err = s.decodeUserPanelSettings(*owner.Content, *owner.Revision, *owner.UpdatedAt)
		}
		if err != nil {
			failures = append(failures, err)
			continue
		}
		failures = append(failures, s.RequeueStaleTasks(account,
			time.Duration(settings.TaskStaleTimeoutSeconds)*time.Second,
			time.Duration(settings.InstallTaskStaleTimeoutSeconds)*time.Second, settings.TaskMaxAttempts))
	}
	if prune {
		failures = append(failures, s.PruneAccountData(ctx, now))
	}
	return errors.Join(failures...)
}

// PruneAccountData applies each account's retention policy independently of
// lease recovery. Host logs and metrics follow the Agent owner; other records
// follow their own owner, including work performed on a shared Agent.
func (s *Store) PruneAccountData(ctx context.Context, now time.Time) error {
	rows, err := s.pool.Query(ctx, `SELECT owner_id FROM (
		SELECT ''::text AS owner_id UNION SELECT owner_id FROM user_panel_settings
		UNION SELECT owner_id FROM agents UNION SELECT owner_id FROM configs
		UNION SELECT owner_id FROM tasks UNION SELECT owner_id FROM audit_logs
        UNION SELECT owner_id FROM ip_quality_history UNION SELECT owner_id FROM network_diagnostic_sessions
	) owners ORDER BY owner_id`)
	if err != nil {
		return err
	}
	owners, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	var failures []error
	longestLogRetention := 1
	type logRetentionPolicy struct {
		owner  string
		cutoff time.Time
	}
	var logPolicies []logRetentionPolicy
	for _, owner := range owners {
		account := WithConfigScope(ctx, owner, true)
		settings, err := s.PanelSettings(account)
		if err != nil {
			failures = append(failures, err)
			longestLogRetention = slices.Max(core.PanelSettingOptions()["core_log_retention_days"]) // Keep the longest allowed history under an unreadable policy.
			continue
		}
		if settings.CoreLogRetentionDays > longestLogRetention {
			longestLogRetention = settings.CoreLogRetentionDays
		}
		if settings.ClientConnectionRetentionDays > 0 {
			failures = append(failures, s.PruneClientConnections(account, now.Add(-time.Duration(settings.ClientConnectionRetentionDays)*24*time.Hour)))
		}
		_, err = s.PruneMetricSamples(account, now.Add(-time.Duration(settings.MetricRetentionDays)*24*time.Hour))
		failures = append(failures, err)
		if settings.AuditRetentionDays > 0 {
			_, err = s.PruneAuditLogs(account, now.Add(-time.Duration(settings.AuditRetentionDays)*24*time.Hour))
			failures = append(failures, err)
		}
		if settings.IPQualityRetentionDays > 0 || settings.ToolRecordRetentionDays > 0 {
			_, err = s.PruneMeasurementHistory(account, now, settings.Revision)
			failures = append(failures, err)
		}
		if settings.TaskRetentionDays > 0 {
			_, err = s.PruneTasks(account, now.Add(-time.Duration(settings.TaskRetentionDays)*24*time.Hour))
			failures = append(failures, err)
		}
		_, err = s.PruneConfigRevisions(account, settings.ConfigRevisionRetention)
		failures = append(failures, err)
		logPolicies = append(logPolicies, logRetentionPolicy{owner, now.Add(-time.Duration(settings.CoreLogRetentionDays) * 24 * time.Hour)})
	}
	failures = append(failures, s.pruneDashboardProbeSamples(ctx, now))
	failures = append(failures, s.PruneClientConnectionLocations(ctx))
	cutoff := now.Add(-time.Duration(longestLogRetention) * 24 * time.Hour)
	// Drop fully expired partitions before applying per-owner cutoffs to
	// the remaining days. Deleting those rows first rewrites every index
	// and emits WAL for data that the partition drop would remove anyway.
	_, err = s.PruneCoreLogPartitions(ctx, cutoff)
	failures = append(failures, err)
	for _, policy := range logPolicies {
		account := WithConfigScope(ctx, policy.owner, true)
		args := []any{policy.cutoff}
		where := workspaceOwnerClause(account, "agent.owner_id", &args)
		_, err = s.pool.Exec(account, `DELETE FROM core_logs log USING agents agent
				WHERE log.agent_id=agent.id AND log.received_at<$1`+where, args...)
		failures = append(failures, err)
	}
	_, err = s.PruneCoreLogBatches(ctx, cutoff)
	failures = append(failures, err)
	_, err = s.DropLegacyCoreLogs(ctx, now)
	failures = append(failures, err)
	// The journal can have a backlog after downtime. Do not let it take
	// the shared maintenance deadline before unrelated retention runs.
	failures = append(failures, s.pruneClientConnectionCache(ctx, now))
	return errors.Join(failures...)
}

// PruneMeasurementHistory applies the saved policy, never a caller-supplied
// cutoff. Lock the policy through commit so a stale cleanup cannot race a save.
func (s *Store) PruneMeasurementHistory(ctx context.Context, now time.Time, revision int64) (core.MeasurementCleanup, error) {
	var counts core.MeasurementCleanup
	owner := scopeForConfig(ctx).OwnerID
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return counts, err
	}
	defer tx.Rollback(ctx)
	if owner == "" {
		_, err = tx.Exec(ctx, `SELECT revision FROM panel_settings WHERE id=1 FOR SHARE`)
	} else {
		_, err = tx.Exec(ctx, `SELECT revision FROM user_panel_settings WHERE owner_id=$1 FOR SHARE`, owner)
	}
	if err != nil {
		return counts, err
	}
	policy, err := s.panelSettingsForOwner(ctx, tx, owner)
	if err != nil {
		return counts, err
	}
	if policy.Revision != revision {
		return counts, ErrConflict
	}
	if days := policy.IPQualityRetentionDays; days > 0 {
		tag, err := tx.Exec(ctx, `DELETE FROM ip_quality_history WHERE owner_id=$1
            AND status IN ('succeeded','failed','canceled') AND COALESCE(finished_at,created_at)<$2`, owner, now.AddDate(0, 0, -days))
		if err != nil {
			return counts, err
		}
		counts.IPQuality = tag.RowsAffected()
	}
	if days := policy.ToolRecordRetentionDays; days > 0 {
		// While the task still exists retain just the endpoint grants needed
		// to authorize it. There is no session ID, payload or replayable input.
		err = tx.QueryRow(ctx, `WITH expired AS MATERIALIZED (
            SELECT id FROM network_diagnostic_sessions ds WHERE owner_id=$1 AND created_at<$2
                AND state IN ('succeeded','failed','canceled') AND dependent_task_id IS NULL AND NOT `+diagnosticIsTopologyProbe+`
            FOR UPDATE
        ), linked AS MATERIALIZED (
            SELECT id FROM tasks JOIN expired USING(id) FOR KEY SHARE OF tasks
        ), receipts AS (
            UPDATE network_diagnostic_sessions ds SET dependent_task_id=id,
              document=jsonb_build_object('topology_probe',false,'request',jsonb_build_object(
                'target_mode',document#>>'{request,target_mode}',
                'node1',jsonb_build_object('instance_id',document#>>'{request,node1,instance_id}'),
                'node2',jsonb_build_object('instance_id',document#>>'{request,node2,instance_id}'),
                'nodes',COALESCE((SELECT jsonb_agg(jsonb_build_object('agent_id',ep->>'agent_id','instance_id',ep->>'instance_id'))
                    FROM jsonb_array_elements(document#>'{request,nodes}') ep),'[]'::jsonb)))
            WHERE id IN (SELECT id FROM linked)
        ), removed AS (
            DELETE FROM network_diagnostic_sessions WHERE id IN (SELECT id FROM expired EXCEPT SELECT id FROM linked)
        ) SELECT count(*) FROM expired`, owner, now.AddDate(0, 0, -days)).Scan(&counts.Tools)
		if err != nil {
			return counts, err
		}
	}
	return counts, tx.Commit(ctx)
}

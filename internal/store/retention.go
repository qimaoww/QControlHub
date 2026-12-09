package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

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

// MaintainAccountData applies each account's policy only to its own records.
// Host logs and metrics follow the Agent owner; task/revision/audit policy
// follows the record owner, including work performed on a shared Agent.
func (s *Store) MaintainAccountData(ctx context.Context, now time.Time, prune bool) error {
	rows, err := s.pool.Query(ctx, `SELECT owner_id FROM (
		SELECT ''::text AS owner_id UNION SELECT owner_id FROM user_panel_settings
		UNION SELECT owner_id FROM agents UNION SELECT owner_id FROM configs
		UNION SELECT owner_id FROM tasks UNION SELECT owner_id FROM audit_logs
	) owners ORDER BY owner_id`)
	if err != nil {
		return err
	}
	var owners []string
	for rows.Next() {
		var owner string
		if err := rows.Scan(&owner); err != nil {
			rows.Close()
			return err
		}
		owners = append(owners, owner)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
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
		failures = append(failures, s.RequeueStaleTasks(account,
			time.Duration(settings.TaskStaleTimeoutSeconds)*time.Second,
			time.Duration(settings.InstallTaskStaleTimeoutSeconds)*time.Second, settings.TaskMaxAttempts))
		if !prune {
			continue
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
		if settings.TaskRetentionDays > 0 {
			_, err = s.PruneTasks(account, now.Add(-time.Duration(settings.TaskRetentionDays)*24*time.Hour))
			failures = append(failures, err)
		}
		_, err = s.PruneConfigRevisions(account, settings.ConfigRevisionRetention)
		failures = append(failures, err)
		logPolicies = append(logPolicies, logRetentionPolicy{owner, now.Add(-time.Duration(settings.CoreLogRetentionDays) * 24 * time.Hour)})
	}
	if prune {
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
	}
	return errors.Join(failures...)
}

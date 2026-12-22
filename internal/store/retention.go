package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

const keepDeploymentTasksSQL = `
		AND NOT EXISTS(SELECT 1 FROM agent_shared_instance_ownership state WHERE state.applied_task_id=t.id OR state.last_task_id=t.id
			OR state.agent_id=t.agent_id AND state.engine=t.engine AND state.share_id=t.shared_traffic_id
			AND state.config_id=t.config_id AND state.config_version=t.config_version AND t.action='deploy' AND t.status='succeeded')
		AND NOT (status='succeeded' AND action IN ('deploy','import-existing') AND NOT EXISTS(
			SELECT 1 FROM tasks newer WHERE newer.agent_id=t.agent_id AND newer.engine=t.engine
			AND newer.owner_id=t.owner_id AND newer.shared_instance=t.shared_instance
			AND newer.shared_traffic_id=t.shared_traffic_id
			AND newer.status='succeeded' AND newer.action IN ('deploy','import-existing')
			AND (newer.finished_at,newer.id)>(t.finished_at,t.id)))`

const keepActiveRevisionsSQL = `
		AND NOT EXISTS(SELECT 1 FROM agent_engine_ownership deployed
			WHERE deployed.config_id=revision.config_id AND deployed.config_version=revision.version)
		AND NOT EXISTS(SELECT 1 FROM agent_shared_instance_ownership deployed
			WHERE deployed.config_id=revision.config_id AND deployed.config_version=revision.version)
		AND NOT EXISTS(SELECT 1 FROM (` + latestDeploymentsSQL + `) deployed
			WHERE deployed.config_id=revision.config_id AND deployed.config_version=revision.version)
		AND NOT EXISTS(SELECT 1 FROM tasks t WHERE t.config_id=revision.config_id AND t.config_version=revision.version
			AND t.status IN ('pending','running'))`

func (s *Store) PruneTasks(ctx context.Context, olderThan time.Time) (int64, error) {
	args := []any{olderThan, retentionBatchSize}
	where := workspaceOwnerClause(ctx, "t.owner_id", &args)
	return s.drainRetention(ctx, `WITH expired AS (
		SELECT t.id FROM tasks t WHERE status IN ('succeeded','failed','canceled') AND COALESCE(finished_at,created_at) < $1
		`+keepDeploymentTasksSQL+where+` ORDER BY t.created_at,t.id LIMIT $2 FOR UPDATE OF t
	) DELETE FROM tasks WHERE id IN (SELECT id FROM expired)`, args...)
}

func (s *Store) PruneConfigRevisions(ctx context.Context, keep int) (int64, error) {
	if keep < 1 {
		return 0, nil
	}
	args := []any{keep, retentionBatchSize}
	where := workspaceOwnerClause(ctx, "config.owner_id", &args)
	return s.drainRetention(ctx, `WITH ranked AS (
		SELECT r.config_id,r.version,row_number() OVER (PARTITION BY r.config_id ORDER BY r.version DESC) AS position
		FROM config_revisions r JOIN configs config ON config.id=r.config_id WHERE true`+where+`
	), expired AS (
		SELECT revision.config_id,revision.version FROM ranked revision WHERE position>$1 `+keepActiveRevisionsSQL+`
		ORDER BY revision.config_id,revision.version LIMIT $2
	) DELETE FROM config_revisions WHERE (config_id,version) IN (SELECT * FROM expired)`, args...)
}

const retentionBatchSize = 512

// Deleting the selected keys advances the next batch even after a restart.
// Never use OFFSET over a shrinking set or keep a transaction across batches.
func (s *Store) drainRetention(ctx context.Context, query string, args ...any) (int64, error) {
	var total int64
	for {
		tag, err := s.pool.Exec(ctx, query, args...)
		if err != nil {
			return total, err
		}
		total += tag.RowsAffected()
		if tag.RowsAffected() < retentionBatchSize {
			return total, nil
		}
	}
}

// The history index leads with pair_id. Keep both passes out of the
// diagnostic result transaction, including the per-pair count cutoff.
func (s *Store) pruneDashboardProbeSamples(ctx context.Context, now time.Time) error {
	// A standalone probe has no task to cascade from. Keep its full report
	// through the topology history window, never prune in-flight work or a
	// manual report (including an authorization-only receipt).
	if _, err := s.drainRetention(ctx, `WITH expired AS MATERIALIZED (
		SELECT id FROM network_diagnostic_sessions
		WHERE dependent_task_id IS NULL AND state IN ('succeeded','failed','canceled')
		AND `+diagnosticIsTopologyProbe+` AND created_at<$1 AND deadline<$1
		ORDER BY created_at,id LIMIT $2 FOR UPDATE SKIP LOCKED
	), removed_keys AS (
		DELETE FROM api_key_work WHERE kind='network-diagnostic' AND work_id IN (SELECT id FROM expired)
	) DELETE FROM network_diagnostic_sessions WHERE id IN (SELECT id FROM expired)`, now.Add(-core.DashboardProbeRetentionWindow), retentionBatchSize); err != nil {
		return fmt.Errorf("prune topology sessions: %w", err)
	}
	for _, pass := range []struct {
		condition string
		value     any
	}{
		{`AND sampled_at < $1 ORDER BY sampled_at,id`, now.Add(-core.DashboardProbeRetentionWindow)},
		{`ORDER BY sampled_at DESC,id DESC OFFSET $1`, dashboardProbeMaxRetainedSamples},
	} {
		_, err := s.drainRetention(ctx, `WITH expired AS (
			SELECT candidate.id FROM dashboard_probe_pairs pair CROSS JOIN LATERAL (
				SELECT id FROM dashboard_probe_samples WHERE pair_id=pair.id `+pass.condition+` LIMIT $2
			) candidate LIMIT $2
		) DELETE FROM dashboard_probe_samples WHERE id IN (SELECT id FROM expired)`, pass.value, retentionBatchSize)
		if err != nil {
			return fmt.Errorf("prune dashboard probe samples: %w", err)
		}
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

// Only non-secret cutoffs cross the SQL boundary. A missing cutoff disables
// that category. Host data follows the agent owner, not a shared workspace.
type retentionPolicy struct {
	Owner       string     `json:"owner_id"`
	Connections *time.Time `json:"connections"`
	Metrics     *time.Time `json:"metrics"`
	Audit       *time.Time `json:"audit"`
	Quality     *time.Time `json:"quality"`
	Tools       *time.Time `json:"tools"`
	Tasks       *time.Time `json:"tasks"`
	Logs        *time.Time `json:"logs"`
	Keep        int        `json:"keep"`
}

func retentionFor(owner string, settings core.PanelSettings, now time.Time) retentionPolicy {
	cutoff := func(days int) *time.Time {
		if days <= 0 {
			return nil
		}
		value := now.UTC().AddDate(0, 0, -days)
		return &value
	}
	return retentionPolicy{Owner: owner, Connections: cutoff(settings.ClientConnectionRetentionDays),
		Metrics: cutoff(settings.MetricRetentionDays), Audit: cutoff(settings.AuditRetentionDays),
		Quality: cutoff(settings.IPQualityRetentionDays), Tools: cutoff(settings.ToolRecordRetentionDays),
		Tasks: cutoff(settings.TaskRetentionDays), Logs: cutoff(settings.CoreLogRetentionDays), Keep: settings.ConfigRevisionRetention}
}

const retentionPolicySQL = `WITH policy AS (
 SELECT * FROM jsonb_to_recordset($1::jsonb) AS p(owner_id text,connections timestamptz,metrics timestamptz,
    audit timestamptz,quality timestamptz,tools timestamptz,tasks timestamptz,logs timestamptz,keep integer)
), `

const pruneQualitySQL = retentionPolicySQL + `expired AS (
 SELECT h.id FROM ip_quality_history h JOIN policy p USING(owner_id)
 WHERE p.quality IS NOT NULL AND h.status IN ('succeeded','failed','canceled') AND COALESCE(h.finished_at,h.created_at)<p.quality
 ORDER BY h.created_at,h.id LIMIT $2 FOR UPDATE OF h
) DELETE FROM ip_quality_history WHERE id IN (SELECT id FROM expired)`

// Retain only the authorization receipt while its task still exists.
const pruneToolsSQL = retentionPolicySQL + `expired AS MATERIALIZED (
 SELECT ds.id FROM network_diagnostic_sessions ds JOIN policy p USING(owner_id)
 WHERE p.tools IS NOT NULL AND ds.created_at<p.tools AND ds.state IN ('succeeded','failed','canceled')
 AND dependent_task_id IS NULL AND NOT ` + diagnosticIsTopologyProbe + `
 ORDER BY ds.created_at,ds.id LIMIT $2 FOR UPDATE OF ds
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
        ), removed_keys AS (
            DELETE FROM api_key_work WHERE kind='network-diagnostic' AND work_id IN (SELECT id FROM expired EXCEPT SELECT id FROM linked)
        ), removed AS (
            DELETE FROM network_diagnostic_sessions WHERE id IN (SELECT id FROM expired EXCEPT SELECT id FROM linked)
        ) SELECT id FROM expired`

const pruneTasksSQL = retentionPolicySQL + `expired AS (
		SELECT t.id FROM tasks t JOIN policy p USING(owner_id) WHERE p.tasks IS NOT NULL AND t.status IN ('succeeded','failed','canceled')
		AND COALESCE(t.finished_at,t.created_at)<p.tasks ` + keepDeploymentTasksSQL + `
		ORDER BY t.created_at,t.id LIMIT $2 FOR UPDATE OF t SKIP LOCKED
	) DELETE FROM tasks WHERE id IN (SELECT id FROM expired)`

var accountRetentionBatches = []string{
	retentionPolicySQL + `expired AS (
		SELECT c.id FROM client_connections c JOIN agents a ON a.id=c.agent_id JOIN policy p ON p.owner_id=a.owner_id
		WHERE p.connections IS NOT NULL AND c.bucket<p.connections AND c.last_seen<p.connections ORDER BY c.bucket,c.id LIMIT $2 FOR UPDATE OF c SKIP LOCKED
	) DELETE FROM client_connections WHERE id IN (SELECT id FROM expired)`,
	retentionPolicySQL + `expired AS (
		SELECT m.agent_id,m.sampled_at FROM metric_samples m JOIN agents a ON a.id=m.agent_id JOIN policy p ON p.owner_id=a.owner_id
		WHERE m.sampled_at<p.metrics ORDER BY m.sampled_at,m.agent_id LIMIT $2 FOR UPDATE OF m SKIP LOCKED
	) DELETE FROM metric_samples WHERE (agent_id,sampled_at) IN (SELECT * FROM expired)`,
	retentionPolicySQL + `expired AS (
		SELECT a.id FROM audit_logs a JOIN policy p USING(owner_id) WHERE p.audit IS NOT NULL AND a.acted_at<p.audit
		ORDER BY a.acted_at,a.id LIMIT $2 FOR UPDATE OF a SKIP LOCKED
	) DELETE FROM audit_logs WHERE id IN (SELECT id FROM expired)`,
	pruneQualitySQL, pruneToolsSQL,
	pruneTasksSQL,
	retentionPolicySQL + `ranked AS (
		SELECT r.config_id,r.version,p.keep,row_number() OVER (PARTITION BY r.config_id ORDER BY r.version DESC) AS position
		FROM config_revisions r JOIN configs c ON c.id=r.config_id JOIN policy p ON p.owner_id=c.owner_id WHERE p.keep>0
	), expired AS (
		SELECT revision.config_id,revision.version FROM ranked revision WHERE position>keep ` + keepActiveRevisionsSQL + `
		ORDER BY revision.config_id,revision.version LIMIT $2
	) DELETE FROM config_revisions WHERE (config_id,version) IN (SELECT * FROM expired)`,
	retentionPolicySQL + `expired AS (
		SELECT l.id,l.received_at FROM core_logs l JOIN agents a ON a.id=l.agent_id JOIN policy p ON p.owner_id=a.owner_id
		WHERE l.received_at<p.logs ORDER BY l.received_at,l.id LIMIT $2 FOR UPDATE OF l SKIP LOCKED
	) DELETE FROM core_logs WHERE (id,received_at) IN (SELECT * FROM expired)`,
}

func pruneRetentionBatch(ctx context.Context, tx pgx.Tx, query string, policies []byte) (int64, error) {
	// For tools the SELECT command tag counts both reduced receipts and
	// removed sessions. Other batches report their DELETE count directly.
	tag, err := tx.Exec(ctx, query, policies, retentionBatchSize)
	return tag.RowsAffected(), err
}

// The legacy administrator has a separate settings row. Missing account rows
// use defaults, including deleted owners and compatibility tokens. Never take
// a runtime JSON shortcut: old rows may not have that projection.
type retentionPlan struct {
	policies  []byte
	revisions map[string]int64
	logCutoff time.Time
}

func (s *Store) accountRetentionPlan(ctx context.Context, now time.Time) (retentionPlan, error) {
	var plan retentionPlan
	admin, err := s.panelSettingsForOwner(ctx, s.pool, "")
	if err != nil {
		return plan, err
	}
	rows, err := s.pool.Query(ctx, `SELECT o.owner_id,p.content,p.revision,p.updated_at FROM (
		SELECT owner_id FROM user_panel_settings UNION SELECT owner_id FROM agents UNION SELECT owner_id FROM configs
		UNION SELECT owner_id FROM tasks UNION SELECT owner_id FROM audit_logs
		UNION SELECT owner_id FROM ip_quality_history UNION SELECT owner_id FROM network_diagnostic_sessions
	) o LEFT JOIN user_panel_settings p USING(owner_id) WHERE o.owner_id<>''`)
	if err != nil {
		return plan, err
	}
	defer rows.Close()
	plan.revisions = map[string]int64{"": admin.Revision}
	policies := []retentionPolicy{retentionFor("", admin, now)}
	longest := admin.CoreLogRetentionDays
	var failures []error
	for rows.Next() {
		var owner string
		var content *string
		var revision *int64
		var updated *time.Time
		if err := rows.Scan(&owner, &content, &revision, &updated); err != nil {
			return retentionPlan{}, err
		}
		settings := core.DefaultPanelSettings()
		if content != nil {
			plan.revisions[owner] = *revision
			settings, err = s.decodeUserPanelSettings(*content, *revision, *updated)
			if err != nil {
				failures = append(failures, err)
				longest = slices.Max(core.PanelSettingOptions()["core_log_retention_days"])
				continue
			}
		}
		longest = max(longest, settings.CoreLogRetentionDays)
		policies = append(policies, retentionFor(owner, settings, now))
	}
	if err := rows.Err(); err != nil {
		return retentionPlan{}, err
	}
	plan.logCutoff = now.UTC().AddDate(0, 0, -longest)
	plan.policies, err = json.Marshal(policies)
	return plan, errors.Join(append(failures, err)...)
}

// Fence only the final revision comparison and commit, never the history
// scan. Row locks alone cannot protect a first save (no settings row yet).
// A concurrent save invalidates this batch, not previously committed work.
func (plan retentionPlan) commit(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `LOCK TABLE user_panel_settings IN SHARE MODE`); err != nil {
		return err
	}
	var matches bool
	err := tx.QueryRow(ctx, `WITH admin AS (SELECT revision FROM panel_settings WHERE id=1 FOR SHARE)
		SELECT (SELECT jsonb_object_agg(owner_id,revision) FROM (
			SELECT '' AS owner_id,revision FROM admin UNION ALL
			SELECT owner_id,revision FROM user_panel_settings WHERE owner_id<>''
		) saved)=$1::jsonb`, plan.revisions).Scan(&matches)
	if err != nil {
		return err
	}
	if !matches {
		return ErrConflict
	}
	return tx.Commit(ctx)
}

func (s *Store) pruneAccountBatch(ctx context.Context, plan retentionPlan, query string) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	n, err := pruneRetentionBatch(ctx, tx, query, plan.policies)
	if err != nil || n == 0 {
		return 0, err
	}
	return n, plan.commit(ctx, tx)
}

const retentionConflictAttempts = 3

// PruneAccountData runs on the separate hourly budget. Drop whole partitions
// first. Give every category a turn before draining any large backlog.
func (s *Store) PruneAccountData(ctx context.Context, now time.Time) error {
	var failures []error
	var logCutoff time.Time
	for attempt := range retentionConflictAttempts {
		plan, planErr := s.accountRetentionPlan(ctx, now)
		if plan.policies == nil {
			return planErr
		}
		logCutoff = plan.logCutoff
		conflicted := false
		var conflictErr error
		_, err := s.pruneCoreLogPartitions(ctx, plan.logCutoff, func(name string) error {
			tx, err := s.pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, "DROP TABLE IF EXISTS "+pgx.Identifier{name}.Sanitize()); err != nil {
				return err
			}
			return plan.commit(ctx, tx)
		})
		if err != nil {
			if errors.Is(err, ErrConflict) {
				conflicted = true
				conflictErr = err
			} else {
				failures = append(failures, planErr, err)
				return errors.Join(failures...)
			}
		} else {
			pending := slices.Clone(accountRetentionBatches)
			for len(pending) > 0 && !conflicted {
				next := pending[:0]
				for _, query := range pending {
					n, err := s.pruneAccountBatch(ctx, plan, query)
					if err != nil {
						if errors.Is(err, ErrConflict) {
							conflicted = true
							conflictErr = err
							break
						}
						failures = append(failures, err)
						if ctx.Err() != nil {
							failures = append(failures, planErr)
							return errors.Join(failures...)
						}
					} else if n == retentionBatchSize {
						next = append(next, query)
					}
				}
				pending = next
			}
		}
		if ctx.Err() != nil {
			failures = append(failures, planErr, conflictErr)
			return errors.Join(failures...)
		}
		if conflicted && attempt+1 < retentionConflictAttempts {
			continue
		}
		failures = append(failures, planErr, conflictErr)
		break
	}
	failures = append(failures, s.pruneDashboardProbeSamples(ctx, now), s.PruneClientConnectionLocations(ctx))
	if !logCutoff.IsZero() {
		_, err := s.PruneCoreLogBatches(ctx, logCutoff)
		failures = append(failures, err)
	}
	_, err := s.DropLegacyCoreLogs(ctx, now)
	failures = append(failures, err, s.pruneClientConnectionCache(ctx, now))
	return errors.Join(failures...)
}

// Explicit cleanup keeps its existing all-or-nothing response and revision
// contract. Scheduled cleanup commits each bounded batch independently.
func (s *Store) PruneMeasurementHistory(ctx context.Context, now time.Time, revision int64) (core.MeasurementCleanup, error) {
	var counts core.MeasurementCleanup
	owner := scopeForConfig(ctx).OwnerID
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return counts, err
	}
	defer tx.Rollback(ctx)
	settings, err := s.panelSettingsForOwner(ctx, tx, owner)
	if err != nil {
		return counts, err
	}
	if settings.Revision != revision {
		return counts, ErrConflict
	}
	policies, err := json.Marshal([]retentionPolicy{retentionFor(owner, settings, now)})
	if err != nil {
		return counts, err
	}
	for _, job := range []struct {
		query string
		count *int64
	}{{pruneQualitySQL, &counts.IPQuality}, {pruneToolsSQL, &counts.Tools}} {
		for {
			n, err := pruneRetentionBatch(ctx, tx, job.query, policies)
			if err != nil {
				return core.MeasurementCleanup{}, err
			}
			*job.count += n
			if n < retentionBatchSize {
				break
			}
		}
	}
	if owner == "" {
		_, err = tx.Exec(ctx, `SELECT revision FROM panel_settings WHERE id=1 FOR SHARE`)
	} else {
		_, err = tx.Exec(ctx, `LOCK TABLE user_panel_settings IN SHARE MODE`)
	}
	if err != nil {
		return core.MeasurementCleanup{}, err
	}
	current, err := s.panelSettingsForOwner(ctx, tx, owner)
	if err != nil {
		return core.MeasurementCleanup{}, err
	}
	if current.Revision != revision {
		return core.MeasurementCleanup{}, ErrConflict
	}
	return counts, tx.Commit(ctx)
}

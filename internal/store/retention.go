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
		`+keepDeploymentTasksSQL+where+` ORDER BY COALESCE(t.finished_at,t.created_at),t.id LIMIT $2 FOR UPDATE OF t
	) DELETE FROM tasks WHERE id = ANY(ARRAY(SELECT id FROM expired))`, args...)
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
		n, err := s.execRetentionNoJIT(ctx, query, args...)
		if err != nil {
			return total, err
		}
		total += n
		if n < retentionBatchSize {
			return total, nil
		}
	}
}

func (s *Store) execRetentionNoJIT(ctx context.Context, query string, args ...any) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	committed := false
	defer func() {
		if committed {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()
	if _, err := tx.Exec(ctx, "SET LOCAL jit = off"); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	committed = true
	return tag.RowsAffected(), nil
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
	) DELETE FROM network_diagnostic_sessions WHERE id = ANY(ARRAY(SELECT id FROM expired))`, now.Add(-core.DashboardProbeRetentionWindow), retentionBatchSize); err != nil {
		return fmt.Errorf("prune topology sessions: %w", err)
	}
	if _, err := s.drainRetention(ctx, `WITH expired AS (
		SELECT candidate.id FROM dashboard_probe_pairs pair CROSS JOIN LATERAL (
			SELECT id FROM dashboard_probe_samples WHERE pair_id=pair.id AND sampled_at < $1 ORDER BY sampled_at,id LIMIT $2
		) candidate LIMIT $2
	) DELETE FROM dashboard_probe_samples WHERE id = ANY(ARRAY(SELECT id FROM expired))`, now.Add(-core.DashboardProbeRetentionWindow), retentionBatchSize); err != nil {
		return fmt.Errorf("prune dashboard probe samples: %w", err)
	}
	if err := s.pruneExcessDashboardProbeSamples(ctx); err != nil {
		return fmt.Errorf("prune dashboard probe samples: %w", err)
	}
	return nil
}

const dashboardProbeExcessPairsSQL = `
	SELECT pair.id
	FROM dashboard_probe_pairs pair
	WHERE EXISTS (
		SELECT 1 FROM dashboard_probe_samples
		WHERE pair_id=pair.id
		OFFSET $1 LIMIT 1
	)`

// Avoid sorting every pair's sample history with OFFSET when no pair exceeds
// the retained sample cap. For an over-limit pair, locate the exact boundary
// once and drain strictly older rows by keyset without re-walking OFFSET.
func (s *Store) pruneExcessDashboardProbeSamples(ctx context.Context) error {
	var overLimit []string
	if err := s.withReadOnlyNoJIT(ctx, "", func(reader requestExecutor) error {
		rows, err := reader.Query(ctx, dashboardProbeExcessPairsSQL, dashboardProbeMaxRetainedSamples)
		if err != nil {
			return err
		}
		overLimit, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		return err
	}
	for _, pairID := range overLimit {
		var cutoffAt time.Time
		var cutoffID string
		var found bool
		if err := s.withReadOnlyNoJIT(ctx, "", func(reader requestExecutor) error {
			err := reader.QueryRow(ctx, `
				SELECT sampled_at, id FROM dashboard_probe_samples
				WHERE pair_id=$1
				ORDER BY sampled_at DESC, id DESC
				OFFSET $2 LIMIT 1`, pairID, dashboardProbeMaxRetainedSamples-1).Scan(&cutoffAt, &cutoffID)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			found = true
			return nil
		}); err != nil {
			return err
		}
		if !found {
			continue
		}
		if _, err := s.drainRetention(ctx, `WITH expired AS (
			SELECT id FROM dashboard_probe_samples
			WHERE pair_id=$1 AND (sampled_at, id) < ($2, $3)
			ORDER BY sampled_at ASC, id ASC LIMIT $4
		) DELETE FROM dashboard_probe_samples WHERE id = ANY(ARRAY(SELECT id FROM expired))`,
			pairID, cutoffAt, cutoffID, retentionBatchSize); err != nil {
			return err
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
 WHERE p.quality IS NOT NULL AND h.status IN ('succeeded','failed','canceled')
   AND COALESCE(h.finished_at,h.created_at)<$3 AND COALESCE(h.finished_at,h.created_at)<p.quality
 ORDER BY h.created_at,h.id LIMIT $2 FOR UPDATE OF h
) DELETE FROM ip_quality_history WHERE id = ANY(ARRAY(SELECT id FROM expired))`

// Retain only the authorization receipt while its task still exists.
// Drive the archive index per active owner via LATERAL so PostgreSQL seeks
// (owner_id, created_at < cutoff) directly on both PG 17 and PG 18.
const pruneToolsSQL = retentionPolicySQL + `expired AS MATERIALIZED (
 SELECT candidate.id FROM policy p
 CROSS JOIN LATERAL (
  SELECT ds.id, ds.created_at FROM network_diagnostic_sessions ds
  WHERE ds.owner_id=p.owner_id AND ds.created_at<$3 AND ds.created_at<p.tools
    AND ds.state IN ('succeeded','failed','canceled')
    AND dependent_task_id IS NULL AND NOT ` + diagnosticIsTopologyProbe + `
  ORDER BY ds.created_at,ds.id LIMIT $2 FOR UPDATE OF ds
 ) candidate
 WHERE p.tools IS NOT NULL
 ORDER BY candidate.created_at,candidate.id LIMIT $2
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
            WHERE id = ANY(ARRAY(SELECT id FROM linked))
        ), removed_keys AS (
            DELETE FROM api_key_work WHERE kind='network-diagnostic' AND work_id = ANY(ARRAY(SELECT id FROM expired EXCEPT SELECT id FROM linked))
        ), removed AS (
            DELETE FROM network_diagnostic_sessions WHERE id = ANY(ARRAY(SELECT id FROM expired EXCEPT SELECT id FROM linked))
        ) SELECT id FROM expired`

const pruneTasksSQL = retentionPolicySQL + `expired AS (
		SELECT t.id FROM tasks t JOIN policy p USING(owner_id) WHERE p.tasks IS NOT NULL AND t.status IN ('succeeded','failed','canceled')
		AND COALESCE(t.finished_at,t.created_at)<$3 AND COALESCE(t.finished_at,t.created_at)<p.tasks ` + keepDeploymentTasksSQL + `
		ORDER BY COALESCE(t.finished_at,t.created_at),t.id LIMIT $2 FOR UPDATE OF t SKIP LOCKED
	) DELETE FROM tasks WHERE id = ANY(ARRAY(SELECT id FROM expired))`

const pruneConnectionsSQL = retentionPolicySQL + `expired AS (
		SELECT c.id FROM client_connections c JOIN agents a ON a.id=c.agent_id JOIN policy p ON p.owner_id=a.owner_id
		WHERE p.connections IS NOT NULL AND c.bucket<$3 AND c.last_seen<$3 AND c.bucket<p.connections AND c.last_seen<p.connections
		ORDER BY c.bucket,c.id LIMIT $2 FOR UPDATE OF c SKIP LOCKED
	) DELETE FROM client_connections WHERE id = ANY(ARRAY(SELECT id FROM expired))`

const pruneMetricsSQL = retentionPolicySQL + `expired AS (
		SELECT m.agent_id,m.sampled_at FROM metric_samples m JOIN agents a ON a.id=m.agent_id JOIN policy p ON p.owner_id=a.owner_id
		WHERE p.metrics IS NOT NULL AND m.sampled_at<$3 AND m.sampled_at<p.metrics
		ORDER BY m.sampled_at,m.agent_id LIMIT $2 FOR UPDATE OF m SKIP LOCKED
	) DELETE FROM metric_samples WHERE (agent_id,sampled_at) IN (SELECT * FROM expired)`

const pruneAuditSQL = retentionPolicySQL + `expired AS (
		SELECT a.id FROM audit_logs a JOIN policy p USING(owner_id)
		WHERE p.audit IS NOT NULL AND a.acted_at<$3 AND a.acted_at<p.audit
		ORDER BY a.acted_at,a.id LIMIT $2 FOR UPDATE OF a SKIP LOCKED
	) DELETE FROM audit_logs WHERE id = ANY(ARRAY(SELECT id FROM expired))`

const pruneConfigRevisionsSQL = retentionPolicySQL + `ranked AS (
		SELECT r.config_id,r.version,p.keep,row_number() OVER (PARTITION BY r.config_id ORDER BY r.version DESC) AS position
		FROM config_revisions r JOIN configs c ON c.id=r.config_id JOIN policy p ON p.owner_id=c.owner_id WHERE p.keep>0
	), expired AS (
		SELECT revision.config_id,revision.version FROM ranked revision WHERE position>keep ` + keepActiveRevisionsSQL + `
		ORDER BY revision.config_id,revision.version LIMIT $2
	) DELETE FROM config_revisions WHERE (config_id,version) IN (SELECT * FROM expired)`

const pruneCoreLogsSQL = retentionPolicySQL + `expired AS MATERIALIZED (
		SELECT l.id,l.received_at FROM core_logs l JOIN agents a ON a.id=l.agent_id JOIN policy p ON p.owner_id=a.owner_id
		WHERE p.logs IS NOT NULL AND l.received_at<$3 AND l.received_at<p.logs
		ORDER BY l.received_at,l.id LIMIT $2 FOR UPDATE OF l SKIP LOCKED
	) DELETE FROM core_logs WHERE received_at<$3 AND id = ANY(ARRAY(SELECT id FROM expired))
		AND (id,received_at) IN (SELECT id,received_at FROM expired)`

// Each retention category passes the latest active cutoff as a scalar bound so
// PostgreSQL can prune partitions and range-scan retention indexes instead of
// scanning full tables against jsonb_to_recordset columns. Categories disabled
// by every account are skipped entirely.
type retentionBatchSpec struct {
	query  string
	cutoff func(retentionPlan) (*time.Time, bool)
}

var (
	pruneConnectionsBatch = retentionBatchSpec{pruneConnectionsSQL, func(p retentionPlan) (*time.Time, bool) { return p.maxConnectionsCutoff, p.maxConnectionsCutoff != nil }}
	pruneMetricsBatch     = retentionBatchSpec{pruneMetricsSQL, func(p retentionPlan) (*time.Time, bool) { return p.maxMetricsCutoff, p.maxMetricsCutoff != nil }}
	pruneAuditBatch       = retentionBatchSpec{pruneAuditSQL, func(p retentionPlan) (*time.Time, bool) { return p.maxAuditCutoff, p.maxAuditCutoff != nil }}
	pruneQualityBatch     = retentionBatchSpec{pruneQualitySQL, func(p retentionPlan) (*time.Time, bool) { return p.maxQualityCutoff, p.maxQualityCutoff != nil }}
	pruneToolsBatch       = retentionBatchSpec{pruneToolsSQL, func(p retentionPlan) (*time.Time, bool) { return p.maxToolsCutoff, p.maxToolsCutoff != nil }}
	pruneTasksBatch       = retentionBatchSpec{pruneTasksSQL, func(p retentionPlan) (*time.Time, bool) { return p.maxTasksCutoff, p.maxTasksCutoff != nil }}
	pruneConfigRevBatch   = retentionBatchSpec{pruneConfigRevisionsSQL, func(p retentionPlan) (*time.Time, bool) { return nil, p.hasConfigRevisionRetention }}
	pruneCoreLogsBatch    = retentionBatchSpec{pruneCoreLogsSQL, func(p retentionPlan) (*time.Time, bool) { return p.maxLogsCutoff, p.maxLogsCutoff != nil }}
)

var accountRetentionBatches = []retentionBatchSpec{
	pruneConnectionsBatch,
	pruneMetricsBatch,
	pruneAuditBatch,
	pruneQualityBatch,
	pruneToolsBatch,
	pruneTasksBatch,
	pruneConfigRevBatch,
	pruneCoreLogsBatch,
}

func pruneRetentionBatch(ctx context.Context, tx pgx.Tx, query string, policies []byte, scalarCutoff *time.Time) (int64, error) {
	// For tools the SELECT command tag counts both reduced receipts and
	// removed sessions. Other batches report their DELETE count directly.
	var (
		tag interface{ RowsAffected() int64 }
		err error
	)
	if scalarCutoff != nil {
		tag, err = tx.Exec(ctx, query, policies, retentionBatchSize, *scalarCutoff)
	} else {
		tag, err = tx.Exec(ctx, query, policies, retentionBatchSize)
	}
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// The legacy administrator has a separate settings row. Missing account rows
// use defaults, including deleted owners and compatibility tokens. Never take
// a runtime JSON shortcut: old rows may not have that projection.
type retentionPlan struct {
	policies                   []byte
	revisions                  map[string]int64
	logCutoff                  time.Time
	maxConnectionsCutoff       *time.Time
	maxMetricsCutoff           *time.Time
	maxAuditCutoff             *time.Time
	maxQualityCutoff           *time.Time
	maxToolsCutoff             *time.Time
	maxTasksCutoff             *time.Time
	maxLogsCutoff              *time.Time
	hasConfigRevisionRetention bool
}

func (plan *retentionPlan) includePolicy(policy retentionPolicy) {
	extendMaxCutoff(&plan.maxConnectionsCutoff, policy.Connections)
	extendMaxCutoff(&plan.maxMetricsCutoff, policy.Metrics)
	extendMaxCutoff(&plan.maxAuditCutoff, policy.Audit)
	extendMaxCutoff(&plan.maxQualityCutoff, policy.Quality)
	extendMaxCutoff(&plan.maxToolsCutoff, policy.Tools)
	extendMaxCutoff(&plan.maxTasksCutoff, policy.Tasks)
	extendMaxCutoff(&plan.maxLogsCutoff, policy.Logs)
	if policy.Keep > 0 {
		plan.hasConfigRevisionRetention = true
	}
}

func extendMaxCutoff(target **time.Time, candidate *time.Time) {
	if candidate == nil {
		return
	}
	if *target == nil || candidate.After(**target) {
		value := *candidate
		*target = &value
	}
}

// Discover distinct owners from large history tables using recursive index
// skip scans over their leading-owner_id B-tree indexes instead of full table
// scans. Keep direct scans on the small metadata tables (configs only has a
// partial index for active rows).
const retentionOwnersSQL = `WITH RECURSIVE
	task_owners(owner_id) AS (
		(SELECT owner_id FROM tasks ORDER BY owner_id LIMIT 1)
		UNION ALL
		SELECT (SELECT t.owner_id FROM tasks t WHERE t.owner_id > o.owner_id ORDER BY t.owner_id LIMIT 1)
		FROM task_owners o WHERE o.owner_id IS NOT NULL
	),
	audit_owners(owner_id) AS (
		(SELECT owner_id FROM audit_logs ORDER BY owner_id LIMIT 1)
		UNION ALL
		SELECT (SELECT a.owner_id FROM audit_logs a WHERE a.owner_id > o.owner_id ORDER BY a.owner_id LIMIT 1)
		FROM audit_owners o WHERE o.owner_id IS NOT NULL
	),
	quality_owners(owner_id) AS (
		(SELECT owner_id FROM ip_quality_history ORDER BY owner_id LIMIT 1)
		UNION ALL
		SELECT (SELECT h.owner_id FROM ip_quality_history h WHERE h.owner_id > o.owner_id ORDER BY h.owner_id LIMIT 1)
		FROM quality_owners o WHERE o.owner_id IS NOT NULL
	),
	diagnostic_owners(owner_id) AS (
		(SELECT owner_id FROM network_diagnostic_sessions ORDER BY owner_id LIMIT 1)
		UNION ALL
		SELECT (SELECT d.owner_id FROM network_diagnostic_sessions d WHERE d.owner_id > o.owner_id ORDER BY d.owner_id LIMIT 1)
		FROM diagnostic_owners o WHERE o.owner_id IS NOT NULL
	)
SELECT o.owner_id,p.content,p.revision,p.updated_at FROM (
	SELECT owner_id FROM user_panel_settings
	UNION SELECT owner_id FROM agents
	UNION SELECT owner_id FROM configs
	UNION SELECT owner_id FROM task_owners WHERE owner_id IS NOT NULL
	UNION SELECT owner_id FROM audit_owners WHERE owner_id IS NOT NULL
	UNION SELECT owner_id FROM quality_owners WHERE owner_id IS NOT NULL
	UNION SELECT owner_id FROM diagnostic_owners WHERE owner_id IS NOT NULL
) o LEFT JOIN user_panel_settings p USING(owner_id) WHERE o.owner_id<>''`

func (s *Store) accountRetentionPlan(ctx context.Context, now time.Time) (retentionPlan, error) {
	var plan retentionPlan
	admin, err := s.panelSettingsForOwner(ctx, s.pool, "")
	if err != nil {
		return plan, err
	}
	rows, err := s.pool.Query(ctx, retentionOwnersSQL)
	if err != nil {
		return plan, err
	}
	defer rows.Close()
	plan.revisions = map[string]int64{"": admin.Revision}
	adminPolicy := retentionFor("", admin, now)
	plan.includePolicy(adminPolicy)
	policies := []retentionPolicy{adminPolicy}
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
		ownerPolicy := retentionFor(owner, settings, now)
		plan.includePolicy(ownerPolicy)
		policies = append(policies, ownerPolicy)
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

func (s *Store) pruneAccountBatch(ctx context.Context, plan retentionPlan, batch retentionBatchSpec) (int64, error) {
	cutoff, enabled := batch.cutoff(plan)
	if !enabled {
		return 0, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	committed := false
	defer func() {
		if committed {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()
	if _, err := tx.Exec(ctx, "SET LOCAL jit = off"); err != nil {
		return 0, err
	}
	n, err := pruneRetentionBatch(ctx, tx, batch.query, plan.policies, cutoff)
	if err != nil || n == 0 {
		return 0, err
	}
	if err := plan.commit(ctx, tx); err != nil {
		return 0, err
	}
	committed = true
	return n, nil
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
				for _, batch := range pending {
					n, err := s.pruneAccountBatch(ctx, plan, batch)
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
						next = append(next, batch)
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
	if _, err := tx.Exec(ctx, "SET LOCAL jit = off"); err != nil {
		return core.MeasurementCleanup{}, err
	}
	settings, err := s.panelSettingsForOwner(ctx, tx, owner)
	if err != nil {
		return counts, err
	}
	if settings.Revision != revision {
		return counts, ErrConflict
	}
	policy := retentionFor(owner, settings, now)
	policies, err := json.Marshal([]retentionPolicy{policy})
	if err != nil {
		return counts, err
	}
	for _, job := range []struct {
		query  string
		cutoff *time.Time
		count  *int64
	}{{pruneQualitySQL, policy.Quality, &counts.IPQuality}, {pruneToolsSQL, policy.Tools, &counts.Tools}} {
		if job.cutoff == nil {
			continue
		}
		for {
			n, err := pruneRetentionBatch(ctx, tx, job.query, policies, job.cutoff)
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

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

// RunningTask returns the task lease currently owned by an agent. A reconnecting
// Agent can resume result delivery without waiting for the stale-lease janitor.
// If the Agent no longer advertises the protocol required by the running task
// (for example a Mihomo development mirror install after the Agent was
// downgraded), the task is failed atomically instead of being delivered to an
// Agent that would silently fall back to the official repository.
func (s *Store) RunningTask(ctx context.Context, agentID string) (*core.Task, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var featuresJSON []byte
	if err := tx.QueryRow(ctx, `SELECT features FROM agents WHERE id=$1 AND revoked_at IS NULL FOR UPDATE`, agentID).Scan(&featuresJSON); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	var features []string
	if err := json.Unmarshal(featuresJSON, &features); err != nil {
		return nil, err
	}
	if err := cancelUnauthorizedAgentTasksTx(ctx, tx, agentID, features); err != nil {
		return nil, err
	}
	row := tx.QueryRow(ctx, `
		SELECT id,agent_id,action,engine,COALESCE(config_id,''),COALESCE(config_version,0),
		       COALESCE(config_content,''),COALESCE(mainland_access_policies,'[]'::jsonb),COALESCE(core_version,''),COALESCE(core_source,''),status,attempt,COALESCE(lease_id,''),
		       COALESCE(output,''),COALESCE(error,''),created_at,started_at,finished_at,tcp_settings,ip_quality_options,shared_traffic_id,cnip_source,install_if_missing,shared_instance
		FROM tasks WHERE agent_id=$1 AND status='running'
		ORDER BY started_at DESC LIMIT 1`, agentID)
	task, err := scanTask(row, true)
	if errors.Is(err, pgx.ErrNoRows) {
		if commitErr := tx.Commit(ctx); commitErr != nil {
			return nil, commitErr
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var unauthorized bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tasks t WHERE t.id=$1
		AND ((`+unauthorizedTaskPrincipalSQL+`) OR (`+unauthorizedHostConfigTaskSQL+`)))`,
		task.ID).Scan(&unauthorized); err != nil {
		return nil, err
	}
	if unauthorized {
		if _, err := tx.Exec(ctx, `UPDATE tasks SET status='failed',error='user authorization changed; execution before disconnect is unknown',
			finished_at=now(),config_content=NULL,lease_id=NULL WHERE id=$1 AND status='running'`, task.ID); err != nil {
			return nil, err
		}
		return nil, tx.Commit(ctx)
	}
	if task.CNIPSource != nil && !containsFeature(features, core.AgentFeatureCNIPSource) {
		return nil, fmt.Errorf("%w: Agent no longer supports CN IP sources", ErrConflict)
	}
	if task.SharedTrafficID != "" {
		var allowed bool
		if err := tx.QueryRow(ctx, `SELECT $2::boolean AND EXISTS(SELECT 1 FROM agent_shares s JOIN panel_users u ON u.id=s.user_id
			WHERE s.id=$1 AND s.agent_id=$3 AND $4=ANY(s.engines) AND NOT u.disabled
				AND s.enabled AND s.status='accepted' AND ($5::boolean OR s.limit_bytes=0 OR s.used_bytes<s.limit_bytes))`,
			task.SharedTrafficID, supportsSharedEngines(features), agentID, task.Engine,
			task.Action == core.ActionStop || task.Action == core.ActionStatus || task.Action == core.ActionReadConfig || task.Action == core.ActionReadManagedConfig).Scan(&allowed); err != nil {
			return nil, err
		}
		if !allowed {
			if _, err := tx.Exec(ctx, `UPDATE tasks SET status='failed',error='shared Agent authorization changed; execution before disconnect is unknown',
				finished_at=now(),config_content=NULL,lease_id=NULL WHERE id=$1 AND status='running'`, task.ID); err != nil {
				return nil, err
			}
			return nil, tx.Commit(ctx)
		}
	}
	if (isMihomoMirrorTask(task) && !containsFeature(features, core.AgentFeatureMihomoDevelopmentSource)) ||
		(task.Action == core.ActionUninstall && !containsFeature(features, core.AgentFeatureCoreUninstall)) ||
		(task.Action.SystemBBR() && !containsFeature(features, core.AgentFeatureSystemBBR)) ||
		(task.Action == core.ActionIPQuality && !supportsIPQualityOptions(features, task.IPQualityOptions)) ||
		(task.InstallIfMissing && !containsFeature(features, core.AgentFeaturePresetAutoInstall)) ||
		(task.SharedInstance && (!containsFeature(features, core.AgentFeatureSharedCoreInstances) ||
			(task.Action.SharedInstanceOperation() && !containsFeature(features, core.AgentFeatureSharedCoreLifecycle)) ||
			((task.InstallIfMissing || task.Action == core.ActionInstall) && !containsFeature(features, core.AgentFeatureSharedCorePrepare)))) {
		message := "Agent no longer advertises mihomo-development-source-v1; the mirror development task cannot be safely resumed and it is unknown whether the previous Agent executed it before the connection was lost"
		if task.Action.SystemBBR() {
			message = "Agent no longer advertises system-bbr-v1; TCP tuning cannot safely resume and previous execution before disconnect is unknown"
		}
		if task.Action == core.ActionUninstall {
			message = "Agent no longer advertises " + core.AgentFeatureCoreUninstall + "; core uninstallation cannot safely resume and previous execution before disconnect is unknown"
		}
		if task.InstallIfMissing {
			message = "Agent no longer advertises preset-auto-install-v2; automatic installation cannot safely resume and previous execution before disconnect is unknown"
		}
		if task.Action == core.ActionIPQuality {
			message = "Agent no longer supports the requested " + core.AgentFeatureIPQuality + " options; the IP quality check cannot safely resume and previous execution before disconnect is unknown"
		}
		if task.SharedInstance {
			message = "Agent no longer supports private shared instances; previous execution before disconnect is unknown"
		}
		if _, updateErr := tx.Exec(ctx, `
			UPDATE tasks SET status='failed', error=$2, finished_at=now(), config_content=NULL, lease_id=NULL
			WHERE id=$1 AND status='running'`, task.ID,
			message); updateErr != nil {
			return nil, updateErr
		}
		if commitErr := tx.Commit(ctx); commitErr != nil {
			return nil, commitErr
		}
		return nil, nil
	}
	if err := s.openTaskExecutionTx(ctx, tx, &task, features, false); err != nil {
		if saveErr := saveDispatchFailureTx(ctx, tx, task, err); saveErr != nil {
			return nil, saveErr
		}
		if _, updateErr := tx.Exec(ctx, `UPDATE tasks SET status='failed',error=$2,finished_at=now(),
			config_content=NULL,lease_id=NULL WHERE id=$1`, task.ID, truncate(core.DiagnosticText(err.Error()), 8<<10)); updateErr != nil {
			return nil, updateErr
		}
		return nil, tx.Commit(ctx)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &task, nil
}

func (s *Store) ClaimTask(ctx context.Context, agentID string) (*core.Task, error) {
	// Most fallback polls find no work. Avoid opening a transaction and locking
	// the Agent (blocking live metrics) for these idle polls. This is only a
	// hint: the transactional checks below remain authoritative when work exists.
	var pending bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(
		SELECT 1 FROM tasks WHERE agent_id=$1 AND status='pending'
	)`, agentID).Scan(&pending); err != nil {
		return nil, err
	}
	if !pending {
		return nil, nil
	}
	leaseID, err := core.NewToken()
	if err != nil {
		return nil, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var featuresJSON []byte
	if err := tx.QueryRow(ctx, `SELECT features FROM agents WHERE id=$1 AND revoked_at IS NULL FOR UPDATE`, agentID).Scan(&featuresJSON); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	var features []string
	if err := json.Unmarshal(featuresJSON, &features); err != nil {
		return nil, err
	}
	if err := cancelUnauthorizedAgentTasksTx(ctx, tx, agentID, features); err != nil {
		return nil, err
	}
	mirrorSupported := containsFeature(features, core.AgentFeatureMihomoDevelopmentSource)
	row := tx.QueryRow(ctx, `
		WITH next_task AS (
			SELECT t.id FROM tasks t
			WHERE t.agent_id=$1 AND t.status='pending'
			  AND NOT EXISTS (SELECT 1 FROM port_forward_steps s WHERE s.task_id=t.id AND s.blocked)
			  AND NOT EXISTS (SELECT 1 FROM tasks running WHERE running.agent_id=$1 AND running.status='running')
			  AND ($3::boolean OR NOT (t.action='install' AND t.engine='mihomo' AND t.core_version='development' AND COALESCE(t.core_source,'')='mirror'))
			  AND ($4::boolean OR t.action NOT IN ('enable-bbr','disable-bbr','configure-tcp'))
              AND ($5::boolean OR t.cnip_source IS NULL)
			  AND ($6::boolean OR NOT t.install_if_missing)
			  AND ($7::boolean OR t.action<>'ip-quality')
			  AND ($9::boolean OR t.ip_quality_options IS NULL)
			  AND ($8::boolean OR t.action<>'uninstall')
			ORDER BY t.created_at ASC FOR UPDATE OF t SKIP LOCKED LIMIT 1
		)
		UPDATE tasks t SET status='running',started_at=now(),attempt=attempt+1,lease_id=$2
		FROM next_task n WHERE t.id=n.id
		RETURNING t.id,t.agent_id,t.action,t.engine,COALESCE(t.config_id,''),COALESCE(t.config_version,0),
		          COALESCE(t.config_content,''),COALESCE(t.mainland_access_policies,'[]'::jsonb),COALESCE(t.core_version,''),COALESCE(t.core_source,''),t.status,t.attempt,COALESCE(t.lease_id,''),COALESCE(t.output,''),COALESCE(t.error,''),
		          t.created_at,t.started_at,t.finished_at,t.tcp_settings,t.ip_quality_options,t.shared_traffic_id,t.cnip_source,t.install_if_missing,t.shared_instance`, agentID, leaseID, mirrorSupported, containsFeature(features, core.AgentFeatureSystemBBR), containsFeature(features, core.AgentFeatureCNIPSource), containsFeature(features, core.AgentFeaturePresetAutoInstall), containsFeature(features, core.AgentFeatureIPQuality), containsFeature(features, core.AgentFeatureCoreUninstall), containsFeature(features, core.AgentFeatureIPQualityOptions))
	task, err := scanTask(row, true)
	if err == nil {
		if configErr := s.openTaskExecutionTx(ctx, tx, &task, features, true); configErr != nil {
			if saveErr := saveDispatchFailureTx(ctx, tx, task, configErr); saveErr != nil {
				return nil, saveErr
			}
			if _, updateErr := tx.Exec(ctx, `UPDATE tasks SET status='failed',error=$2,finished_at=now(),
				config_content=NULL,lease_id=NULL WHERE id=$1`, task.ID, truncate(core.DiagnosticText(configErr.Error()), 8<<10)); updateErr != nil {
				return nil, updateErr
			}
			return nil, tx.Commit(ctx)
		}
		if markErr := markEngineExecutionTx(ctx, tx, task); markErr != nil {
			return nil, markErr
		}
		if err := invalidateConfigReadSnapshotsTx(ctx, tx, task); err != nil {
			return nil, err
		}
	}
	if commitErr := tx.Commit(ctx); commitErr != nil {
		return nil, commitErr
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &task, nil
}

// isMihomoMirrorTask reports whether a task is the explicit third-party
// vernesong/mihomo mirror install that requires mihomo-development-source-v1.
func isMihomoMirrorTask(task core.Task) bool {
	return task.Action == core.ActionInstall &&
		task.Engine == core.EngineMihomo &&
		task.CoreVersion == core.CoreVersionDevelopment &&
		task.CoreSource == string(core.CoreSourceMirror)
}

func (s *Store) RequeueStaleTasks(ctx context.Context, age, installAge time.Duration, maxAttempts int) error {
	if installAge < age {
		installAge = age
	}
	args := []any{intervalString(age), intervalString(installAge), maxAttempts, intervalString(core.IPQualityLeaseTimeout), intervalString(core.ManagedTLSLeaseTimeout), intervalString(core.AgentUpgradeLeaseTimeout)}
	where := workspaceOwnerClause(ctx, "owner_id", &args)
	_, err := s.pool.Exec(ctx, `
 WITH stale AS (SELECT id,attempt,(attempt >= $3 AND action<>'migrate-tls') AS exhausted FROM tasks
 WHERE action<>'network-diagnostic' AND status='running' AND started_at < now() - CASE
 WHEN action='ip-quality' THEN GREATEST($1::interval,$4::interval)
 WHEN action IN ('migrate-tls','check-nginx','update-nginx','check-caddy','update-caddy') THEN GREATEST($1::interval,$5::interval)
 WHEN action='upgrade-agent' THEN GREATEST($1::interval,$6::interval)
 WHEN install_if_missing AND engine IN ('sing-box','xray') THEN GREATEST($2::interval,$5::interval)
 WHEN action='install' OR install_if_missing THEN $2::interval
 WHEN engine IN ('sing-box','xray') AND action IN ('validate','deploy','start','restart')
 AND EXISTS(SELECT 1 FROM agents a WHERE a.id=tasks.agent_id AND a.features ? 'managed-tls-v1')
 THEN GREATEST($1::interval,$5::interval) ELSE $1::interval END`+where+` FOR UPDATE),
 retained AS (INSERT INTO task_diagnostics(task_id,attempt,output,error,source)
 SELECT id,attempt,'','执行租约已过期，尚未收到 Agent 结果；上次执行结果不确定。','lease-expired' FROM stale ON CONFLICT DO NOTHING)
 UPDATE tasks SET
			status=CASE WHEN stale.exhausted THEN 'failed' ELSE 'pending' END,
			error=CASE WHEN stale.exhausted THEN 'agent did not report a result before the execution lease expired' ELSE error END,
			finished_at=CASE WHEN stale.exhausted THEN now() ELSE NULL END,
			started_at=CASE WHEN stale.exhausted THEN started_at ELSE NULL END,
			config_content=CASE WHEN stale.exhausted THEN NULL ELSE config_content END,
			lease_id=NULL
 FROM stale WHERE tasks.id=stale.id`, args...)

	return err
}

func (s *Store) openTaskExecutionTx(ctx context.Context, tx pgx.Tx, task *core.Task, features []string, claiming bool) error {
	// A creator update revokes keys before committing. Holding the credential row
	// serializes dispatch with revocation without reversing user/Agent row locks.
	rows, err := tx.Query(ctx, `SELECT k.id FROM admin_api_keys k WHERE k.id IN(SELECT t.api_key_id FROM tasks t WHERE t.id=$1
 UNION SELECT w.api_key_id FROM api_key_work w WHERE w.work_id=$1 AND starts_with(w.kind,'certificate-sync-task:')) ORDER BY k.id FOR SHARE OF k`, task.ID)
	if err != nil {
		return err
	}
	for rows.Next() {
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	var denied bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tasks t WHERE t.id=$1 AND (`+unauthorizedTaskAPIKeySQL+`))`, task.ID).Scan(&denied); err != nil {
		return err
	}
	if denied {
		return ErrForbidden
	}
	if task.Action == core.ActionMigrateTLS {
		return s.openTLSMigrationTx(ctx, tx, task, features)
	}
	if !task.Action.AgentLevel() {
		var runtime map[core.Engine]core.RuntimeState
		var chainStep bool
		if err := tx.QueryRow(ctx, `SELECT runtime, CASE WHEN $2 THEN EXISTS(
			SELECT 1 FROM port_forward_steps WHERE task_id=$3) ELSE false END FROM agents WHERE id=$1`,
			task.AgentID, claiming && task.Action == core.ActionDeploy, task.ID).Scan(&runtime, &chainStep); err != nil {
			return err
		}
		if chainStep {
			if err := checkForwardDispatch(ctx, tx, task.ID, runtime[task.Engine].Installed); err != nil {
				return err
			}
		}
		if reason := runtime[task.Engine].ManagedBlockReason(features, task.SharedInstance); reason != "" {
			return fmt.Errorf("%w: %s", ErrConflict, reason)
		}
	}
	if task.Action == core.ActionImportExisting {
		err := tx.QueryRow(ctx, `SELECT target_config_id,expected_version+1 FROM task_imports WHERE task_id=$1`, task.ID).Scan(&task.ConfigID, &task.ConfigVersion)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	if err := s.openExecutionConfig(task, features); err != nil {
		return err
	}
	if claiming && !task.CertificateSync && task.Action == core.ActionDeploy {
		if err := s.checkQueuedForwardTargets(ctx, tx, *task); err != nil {
			return err
		}
	}
	if err := s.openCertificateExecution(ctx, tx, task, features, claiming); err != nil {
		return err
	}
	return s.checkTaskPortUseTx(ctx, tx, task, true)
}

func saveDispatchFailureTx(ctx context.Context, tx pgx.Tx, task core.Task, cause error) error {
	_, err := tx.Exec(ctx, `INSERT INTO task_diagnostics(task_id,attempt,output,error,source) VALUES($1,$2,$3,$4,'dispatch') ON CONFLICT DO NOTHING`, task.ID, task.Attempt, "任务分派核对失败；本次未进入 Agent 执行", core.DiagnosticText(cause.Error()))
	return err
}

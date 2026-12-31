package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

// LatestSystemTCPTasks reads at most one task per active node. A global task
// history limit can hide a busy node behind another node's recent history.
func (s *Store) LatestSystemTCPTasks(ctx context.Context, agentID string) ([]core.Task, error) {
	where := "agent.revoked_at IS NULL"
	var args []any
	if agentID != "" {
		where += " AND agent.id=$1"
		args = append(args, agentID)
	}
	ownerWhere := ownerClause(ctx, "owner_id", &args)
	where += agentAdministrationClause(ctx, "agent.id", &args)
	rows, err := s.pool.Query(ctx, `
		SELECT t.id,t.agent_id,t.action,t.engine,COALESCE(t.config_id,''),COALESCE(t.config_version,0),
		       COALESCE(t.core_version,''),COALESCE(t.core_source,''),t.status,t.attempt,
		       '',COALESCE(t.error,''),t.created_at,t.started_at,t.finished_at,t.tcp_settings,t.ip_quality_options,t.install_if_missing,t.shared_instance,t.shared_traffic_id,'',false
		FROM agents agent CROSS JOIN LATERAL (
			SELECT * FROM tasks WHERE agent_id=agent.id
			AND action IN ('enable-bbr','disable-bbr','configure-tcp')`+ownerWhere+`
			ORDER BY created_at DESC,id DESC LIMIT 1
		) t WHERE `+where+` ORDER BY agent.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tasks := make([]core.Task, 0)
	for rows.Next() {
		task, err := scanTask(rows, false)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	return tasks, rows.Err()
}

// The agent row is already locked. Heartbeats and metrics pushes update it
// before the live snapshot, so the comparison and enqueue cannot straddle a
// newer sample. The baseline is a precondition, never an Agent instruction.
func checkSystemTCPTask(ctx context.Context, tx pgx.Tx, request core.TaskRequest, ownerID string) error {
	var busy bool
	var now time.Time
	var lastSeen *time.Time
	var offlineSeconds int
	var status *core.SystemBBRStatus
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tasks
		WHERE agent_id=$1 AND action IN ('enable-bbr','disable-bbr','configure-tcp')
		  AND status IN ('pending','running') AND owner_id<>$2),
		clock_timestamp(),last_seen,`+agentOfflineThresholdSQL+`,
		CASE WHEN $3 THEN (SELECT metrics->'bbr' FROM agent_live_state WHERE agent_id=agents.id) END
		FROM agents WHERE id=$1`, request.AgentID, ownerID, request.ExpectedTCPParameters != nil).Scan(&busy, &now, &lastSeen, &offlineSeconds, &status)
	if err != nil {
		return err
	}
	if busy {
		return fmt.Errorf("%w: another system TCP task is pending or running", ErrConflict)
	}
	offlineAfter := time.Duration(offlineSeconds) * time.Second
	if lastSeen == nil || !lastSeen.After(now.Add(-offlineAfter)) {
		return fmt.Errorf("%w: Agent is offline; reconnect before changing system BBR", ErrConflict)
	}
	if request.ExpectedTCPParameters == nil {
		return nil
	}
	maxAge := max(90*time.Second, offlineAfter)
	if status == nil || !status.Available || status.Persistence == "error" || status.CollectedAt.Before(now.Add(-maxAge)) || status.CollectedAt.After(now.Add(30*time.Second)) {
		return fmt.Errorf("%w: 节点调优状态不可用，请刷新后重新核对", ErrConflict)
	}
	for key, value := range request.ExpectedTCPParameters {
		if strings.Join(strings.Fields(status.Parameters[key]), " ") != strings.Join(strings.Fields(value), " ") {
			return fmt.Errorf("%w: 参数已变化，请核对当前值后重新确认", ErrConflict)
		}
	}
	return nil
}

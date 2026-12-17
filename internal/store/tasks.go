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

func (s *Store) ListTasks(ctx context.Context, agentID string, limit int) ([]core.Task, error) {
	return s.ListTasksFiltered(ctx, agentID, "", "", limit)
}

func (s *Store) ListTasksFiltered(ctx context.Context, agentID string, status core.TaskStatus, action core.Action, limit int) ([]core.Task, error) {
	return s.QueryTasks(ctx, TaskFilter{AgentID: agentID, Status: status, Action: action, Limit: limit})
}

func (s *Store) ListForegroundTasks(ctx context.Context, agentID string, status core.TaskStatus, action core.Action, limit int) ([]core.Task, error) {
	return s.QueryTasks(ctx, TaskFilter{AgentID: agentID, Status: status, Action: action, Limit: limit, ExcludeTopologyProbes: true})
}

type TaskFilter struct {
	AgentID               string
	Status                core.TaskStatus
	Action                core.Action
	Limit                 int
	ExcludeTopologyProbes bool
	View                  string
	IDs                   []string
}

// A retry replaces the step's task_id, not its saved revision. Keep earlier
// failures for that exact revision and instance under the same dependency
// gate, including receipts from before this version. Later standalone
// deployments and other owners must not inherit the operation.
const taskForwardOperationSQL = `CASE WHEN action='deploy' THEN COALESCE(
	(SELECT operation_id FROM port_forward_steps WHERE task_id=tasks.id),
	CASE WHEN status IN ('failed','canceled') THEN (
		SELECT step.operation_id FROM tasks replacement JOIN port_forward_steps step ON step.task_id=replacement.id
		WHERE replacement.agent_id=tasks.agent_id AND replacement.created_at>=tasks.created_at
		AND replacement.engine=tasks.engine AND replacement.owner_id=tasks.owner_id
		AND replacement.shared_traffic_id=tasks.shared_traffic_id AND replacement.shared_instance=tasks.shared_instance
		AND replacement.config_id=tasks.config_id AND replacement.config_version=tasks.config_version
		LIMIT 1) END) END`

func taskReadColumns(view string, ownerIndex int) string {
	output := "COALESCE(output,'')"
	switch view {
	case "status":
		output = "''"
	case "summary":
		output = `CASE WHEN status='failed' AND COALESCE(error,'')='' THEN COALESCE(output,'') ELSE '' END`
	}
	return `id,COALESCE(agent_id,''),action,engine,COALESCE(config_id,''),COALESCE(config_version,0),COALESCE(core_version,''),COALESCE(core_source,''),status,attempt,
	       ` + output + `,COALESCE(error,''),created_at,started_at,finished_at,tcp_settings,install_if_missing,shared_instance,shared_traffic_id,
	       COALESCE(` + taskForwardOperationSQL + `,''),` + fmt.Sprintf("owner_id=$%d", ownerIndex)
}

func taskListStatement(ctx context.Context, filter TaskFilter) (string, []any) {
	limit := filter.Limit
	if limit < 1 {
		limit = core.DefaultPanelSettings().TaskPageSize
	}
	if limit > 500 {
		limit = 500
	}
	// Keep optional filters out of the SQL entirely when unused. An OR against
	// a parameter can hide selective indexes once pgx reuses a generic plan.
	where := "true"
	args := make([]any, 0, 4)
	for _, filter := range []struct{ column, value string }{
		{"agent_id", filter.AgentID}, {"status", string(filter.Status)}, {"action", string(filter.Action)},
	} {
		if filter.value != "" {
			args = append(args, filter.value)
			where += fmt.Sprintf(" AND %s=$%d", filter.column, len(args))
		}
	}
	if filter.IDs != nil {
		args = append(args, filter.IDs)
		where += fmt.Sprintf(" AND id=ANY($%d::text[])", len(args))
	}
	where += ownerClause(ctx, "owner_id", &args)
	where += taskAccessClause(ctx, &args)
	if filter.ExcludeTopologyProbes && (filter.Action == "" || filter.Action == core.ActionNetworkDiagnostic) {
		where += excludeTopologyProbeTasks
	}
	args = append(args, scopeForConfig(ctx).OwnerID, limit)
	return `SELECT ` + taskReadColumns(filter.View, len(args)-1) + `
		FROM tasks
		WHERE ` + where + fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT $%d`, len(args)), args
}

func (s *Store) QueryTasks(ctx context.Context, filter TaskFilter) ([]core.Task, error) {
	var tasks []core.Task
	err := s.withTaskListReader(ctx, func(reader requestExecutor) error {
		var err error
		tasks, err = readTaskList(ctx, reader, filter)
		return err
	})
	return tasks, err
}

func (s *Store) withTaskListReader(ctx context.Context, read func(requestExecutor) error) (err error) {
	if _, scoped := requestConfigScope(ctx); !scoped {
		return read(s.pool)
	}
	// Compiling the access predicates can cost more than reading a whole page.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() {
		// Roll back even on success: releasing a nested savepoint would carry
		// SET LOCAL into the rest of the caller's request transaction.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if rollbackErr := tx.Rollback(cleanup); err == nil {
			err = rollbackErr
		}
	}()
	if _, err := tx.Exec(ctx, "SET LOCAL jit = off"); err != nil {
		return err
	}
	return read(tx)
}

func readTaskList(ctx context.Context, reader requestExecutor, filter TaskFilter) ([]core.Task, error) {
	statement, args := taskListStatement(ctx, filter)
	rows, err := reader.Query(ctx, statement, args...)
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

func (s *Store) GetTask(ctx context.Context, id string) (core.Task, error) {
	return s.getTask(ctx, id, "")
}

// GetTaskState omits the potentially large execution log from frequent
// status polls. The full task endpoint still returns that log on demand.
func (s *Store) GetTaskState(ctx context.Context, id string) (core.Task, error) {
	return s.getTask(ctx, id, "status")
}

func (s *Store) getTask(ctx context.Context, id string, view string) (core.Task, error) {
	keyID, _ := apiKeyTaskIdentity(ctx)
	args := []any{id, scopeForConfig(ctx).OwnerID, keyID}
	ownerWhere := ownerClause(ctx, "owner_id", &args)
	ownerWhere += taskAccessClause(ctx, &args)
	row := s.pool.QueryRow(ctx, `SELECT `+taskReadColumns(view, 2)+`
		FROM tasks WHERE id=COALESCE((SELECT task_id FROM config_binding_receipts
		 WHERE submission_id=$1 AND owner_id=$2 AND api_key_id=$3),$1)`+ownerWhere, args...)
	task, err := scanTask(row, false)
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Task{}, ErrNotFound
	}
	if err == nil && task.ID != id {
		task.SubmissionID = id
		task.Reused = true
	}
	return task, err
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanTask(row rowScanner, includeContent bool) (core.Task, error) {
	var task core.Task
	var err error
	var tcpSettingsJSON []byte
	if includeContent {
		var mainlandPoliciesJSON []byte
		err = row.Scan(&task.ID, &task.AgentID, &task.Action, &task.Engine, &task.ConfigID, &task.ConfigVersion,
			&task.ConfigContent, &mainlandPoliciesJSON, &task.CoreVersion, &task.CoreSource, &task.Status, &task.Attempt, &task.LeaseID, &task.Output, &task.Error,
			&task.CreatedAt, &task.StartedAt, &task.FinishedAt, &tcpSettingsJSON, &task.SharedTrafficID, &task.CNIPSource, &task.InstallIfMissing, &task.SharedInstance)
		if err == nil && len(mainlandPoliciesJSON) > 0 {
			err = json.Unmarshal(mainlandPoliciesJSON, &task.MainlandAccessPolicies)
		}
	} else {
		var own bool
		err = row.Scan(&task.ID, &task.AgentID, &task.Action, &task.Engine, &task.ConfigID, &task.ConfigVersion,
			&task.CoreVersion, &task.CoreSource, &task.Status, &task.Attempt, &task.Output, &task.Error,
			&task.CreatedAt, &task.StartedAt, &task.FinishedAt, &tcpSettingsJSON, &task.InstallIfMissing, &task.SharedInstance, &task.SharedTrafficID, &task.ForwardOperationID, &own)
		task.ForwardChain = task.ForwardOperationID != ""
		if !own {
			task.ForwardOperationID = ""
		}
	}
	if err == nil && len(tcpSettingsJSON) > 0 {
		err = json.Unmarshal(tcpSettingsJSON, &task.TCPSettings)
	}
	return task, err
}

// ProxyTaskStates reports the latest receipt for each fixed node operation.
// Keep task IDs, submitters, output and errors behind the task permissions.
func (s *Store) ProxyTaskStates(ctx context.Context, agentID string) (map[core.Action]core.ProxyTaskState, error) {
	args := []any{agentID}
	access := agentAdministrationClause(ctx, "agents.id", &args)
	rows, err := s.pool.Query(ctx, `SELECT operation.action, receipt.status, receipt.created_at, receipt.finished_at
		FROM agents CROSS JOIN (VALUES ('check-nginx'),('update-nginx'),('check-caddy'),('update-caddy')) operation(action)
		CROSS JOIN LATERAL (SELECT status, created_at, finished_at FROM tasks
			WHERE agent_id=agents.id AND action=operation.action ORDER BY created_at DESC, id DESC LIMIT 1) receipt
		WHERE agents.id=$1 AND agents.revoked_at IS NULL`+access, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[core.Action]core.ProxyTaskState{}
	for rows.Next() {
		var action core.Action
		var activity core.ProxyTaskState
		if err := rows.Scan(&action, &activity.Status, &activity.CreatedAt, &activity.FinishedAt); err != nil {
			return nil, err
		}
		result[action] = activity
	}
	return result, rows.Err()
}

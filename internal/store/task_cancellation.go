package store

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func (s *Store) CancelTask(ctx context.Context, id string) error {
	if strings.HasPrefix(id, "ndg_") {
		if _, err := s.GetTaskState(ctx, id); err != nil {
			return err
		}
		return s.StopDiagnostic(ctx, id)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockAgentUser(ctx, tx); err != nil {
		return err
	}
	if err := requireTaskPermission(ctx, tx, core.ActionStatus, false); err != nil {
		return err
	}
	args := []any{id}
	ownerWhere := ownerClause(ctx, "owner_id", &args)
	ownerWhere += agentEngineAccessClause(ctx, "tasks.agent_id", "tasks.engine", &args)
	command, err := tx.Exec(ctx, `
		UPDATE tasks SET status='canceled',error='canceled by administrator',finished_at=now(),config_content=NULL,lease_id=NULL
		WHERE id=$1 AND status='pending'`+ownerWhere, args...)
	if err != nil {
		return err
	}
	if command.RowsAffected() != 0 {
		return tx.Commit(ctx)
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE id=$1`+ownerWhere+`)`, args...).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	return fmt.Errorf("%w: only pending tasks can be canceled", ErrConflict)
}

func (s *Store) RetryTask(ctx context.Context, id string) (core.Task, error) {
	previous, err := s.GetTaskState(ctx, id)
	if err != nil {
		return core.Task{}, err
	}
	if previous.ForwardChain {
		return core.Task{}, fmt.Errorf("%w: 请通过转发链部署回执继续部署", ErrConflict)
	}
	if previous.Action == core.ActionNetworkDiagnostic {
		d, err := s.GetDiagnostic(ctx, id)
		if err != nil {
			return core.Task{}, err
		}
		if !slices.Contains([]string{"failed", "canceled"}, d.State) {
			return core.Task{}, ErrConflict
		}
		d.Request.RequestID, err = core.NewID("retry")
		if err != nil {
			return core.Task{}, err
		}
		created, err := s.CreateDiagnostic(ctx, d.Request)
		if err != nil {
			return core.Task{}, err
		}
		return s.GetTask(ctx, created.ID)
	}
	if previous.Action == core.ActionPanelFailure {
		return core.Task{}, fmt.Errorf("%w: 面板失败记录未进入 Agent 执行，请修正后重新操作", ErrConflict)
	}
	if previous.Status != core.TaskFailed && previous.Status != core.TaskCanceled {
		return core.Task{}, fmt.Errorf("%w: only failed or canceled tasks can be retried", ErrConflict)
	}
	if previous.Action == core.ActionImportExisting && previous.ConfigID == "" {
		return s.createConfigImport(ctx, previous.AgentID, previous.Engine, ConfigImportRequest{}, id)
	}
	var transition bool
	var sourceID *string
	if err := s.pool.QueryRow(ctx, `SELECT capability_transition,existing_source_id FROM tasks WHERE id=$1`, id).Scan(&transition, &sourceID); err != nil {
		return core.Task{}, err
	}
	if previous.Action == core.ActionReadConfig && !previous.SharedInstance {
		if sourceID == nil {
			return core.Task{}, fmt.Errorf("%w: 历史任务缺少来源记录，请重新选择系统服务", ErrConflict)
		}
		previous.ExistingSourceID = *sourceID
	}
	shareID, err := sharedTaskRetryOwner(ctx, s.pool, previous)
	if err != nil {
		return core.Task{}, err
	}
	if transition {
		change, err := s.ChangeAgentEngineCapability(ctx, previous.AgentID, previous.Engine, previous.Action == core.ActionStart)
		if err != nil {
			return core.Task{}, err
		}
		if change.TaskID == "" {
			return core.Task{}, fmt.Errorf("%w: 节点能力已更新，无需重试启停任务", ErrConflict)
		}
		return s.GetTask(ctx, change.TaskID)
	}
	expectedVersion := 0
	configID := previous.ConfigID
	if previous.Action.SharedInstanceOperation() {
		configID = ""
	}
	if configID != "" {
		// A retry preserves the reviewed intent. A changed draft requires an
		// explicit new deployment or edited retry, including ordinary tasks.
		if previous.ConfigVersion < 1 {
			return core.Task{}, fmt.Errorf("%w: task has no configuration revision; submit a new task", ErrConflict)
		}
		expectedVersion = previous.ConfigVersion
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return core.Task{}, err
	}
	defer tx.Rollback(ctx)
	var options core.IPQualityOptions
	if previous.IPQualityOptions != nil {
		options = *previous.IPQualityOptions
	}
	task, err := s.createTaskTx(ctx, tx, core.TaskRequest{
		IPQualityOptions: options,
		InstallIfMissing: previous.InstallIfMissing, ExpectedConfigVersion: expectedVersion,
		TCPSettings: previous.TCPSettings, ExistingSourceID: previous.ExistingSourceID,
		AgentID: previous.AgentID, Action: previous.Action, Engine: previous.Engine,
		ConfigID: configID, CoreVersion: previous.CoreVersion, CoreSource: previous.CoreSource,
	}, 0)
	if err != nil {
		return core.Task{}, err
	}
	if previous.SharedInstance != task.SharedInstance || (previous.SharedInstance && task.SharedTrafficID != shareID) {
		return core.Task{}, fmt.Errorf("%w: 共享实例已变化，请从本人配置重新提交操作", ErrConflict)
	}
	if err := tx.Commit(ctx); err != nil {
		return core.Task{}, err
	}
	if !task.Reused {
		s.signalTaskReadyAfterCommit(ctx, task.AgentID)
	}
	return task, nil
}

// Lifecycle retries retain the recipient's authority. Configuration retries
// also support administrators through the existing configuration-owner checks;
// their immutable config ID and the original share must still match creation.
func sharedTaskRetryOwner(ctx context.Context, executor storeExecutor, task core.Task) (string, error) {
	if !task.SharedInstance {
		return "", nil
	}
	var ownerID, shareID string
	if err := executor.QueryRow(ctx, `SELECT owner_id,shared_traffic_id FROM tasks WHERE id=$1`, task.ID).Scan(&ownerID, &shareID); err != nil {
		return "", err
	}
	configuration := task.Action == core.ActionDeploy || task.Action == core.ActionValidate
	if scope := scopeForConfig(ctx); scope.Admin && !configuration || !scope.Admin && scope.OwnerID != ownerID {
		return "", fmt.Errorf("%w: 共享实例任务需要由所属用户在本人工作区重试", ErrForbidden)
	}
	return shareID, nil
}

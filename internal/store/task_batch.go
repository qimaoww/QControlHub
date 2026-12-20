package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

var clientOperationID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// One independent target per node per batch. A skipped upgrade is also a
// receipt: repeating it after a panel upgrade must not start a new upgrade.
type TaskBatchItem struct {
	BatchID        string      `json:"batch_id"`
	AgentID        string      `json:"agent_id"`
	InstanceID     string      `json:"instance_id"`
	Action         core.Action `json:"action"`
	Engine         core.Engine `json:"engine,omitempty"`
	ConfigID       string      `json:"config_id,omitempty"`
	ConfigVersion  int         `json:"config_version,omitempty"`
	CurrentVersion int         `json:"current_version,omitempty"`
	TaskID         string      `json:"task_id,omitempty"`
	Status         string      `json:"status"`
	Applied        *bool       `json:"applied,omitempty"`
}

type BatchTaskOptions struct {
	ID            string
	SkipIfCurrent bool
	CanReadTasks  bool
}

// Keep the receipt and the task in the same commit, including when the normal
// task creation path reuses an equivalent pending task. No batch-wide lock.
func (s *Store) CreateBatchTask(ctx context.Context, request core.TaskRequest, options BatchTaskOptions) (core.Task, error) {
	batchID := options.ID
	if batchID == "" {
		return s.CreateTask(ctx, request)
	}
	if !clientOperationID.MatchString(batchID) || request.AgentID == "" || len(request.AgentID) > 128 || strings.ContainsRune(request.AgentID, 0) ||
		strings.ContainsRune(string(request.Engine), 0) || request.ExpectedConfigVersion > math.MaxInt32 {
		return core.Task{}, ErrInvalid
	}
	switch request.Action {
	case core.ActionConfigureTCP, core.ActionUpgradeAgent:
	case core.ActionInstall, core.ActionStart, core.ActionStop, core.ActionRestart:
		if request.ExpectedInstanceID == nil {
			return core.Task{}, ErrInvalid
		}
	case core.ActionValidate, core.ActionDeploy:
		if request.ExpectedInstanceID == nil || request.ExpectedConfigVersion < 1 || request.ConfigID == "" {
			return core.Task{}, ErrInvalid
		}
	default:
		return core.Task{}, ErrInvalid
	}
	instance := ""
	if request.ExpectedInstanceID != nil {
		instance = *request.ExpectedInstanceID
		if strings.ContainsRune(instance, 0) {
			return core.Task{}, ErrInvalid
		}
	}
	// SkipUpgradeVersion is the server's current build, not a caller input.
	raw, err := json.Marshal(struct {
		core.TaskRequest
		Install bool
		Skip    bool
	}{request, request.InstallIfMissing, options.SkipIfCurrent})
	if err != nil {
		return core.Task{}, err
	}
	digest := sha256.Sum256(raw)
	owner := scopeForConfig(ctx).OwnerID
	key, _ := apiKeyTaskIdentity(ctx)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return core.Task{}, err
	}
	defer tx.Rollback(ctx)
	claim, err := tx.Exec(ctx, `INSERT INTO task_batch_receipts
		(owner_id,api_key_id,batch_id,agent_id,instance_id,action,engine,config_id,config_version,payload_hash)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT DO NOTHING`,
		owner, key, batchID, request.AgentID, instance, request.Action, request.Engine, request.ConfigID, request.ExpectedConfigVersion, digest[:])
	if err != nil {
		return core.Task{}, err
	}
	if claim.RowsAffected() == 0 {
		// An execution-only caller may submit a correlated write, but must
		// not use a replay as a task-status endpoint after revocation.
		if !options.CanReadTasks {
			return core.Task{}, ErrForbidden
		}
		if err = lockAgentUser(ctx, tx); err != nil {
			return core.Task{}, err
		}
		if err = requireTaskPermission(ctx, tx, request.Action, false); err != nil {
			return core.Task{}, err
		}
		var prior []byte
		var taskID string
		var created *time.Time
		args := []any{owner, key, batchID, request.AgentID}
		access := batchTargetAccess(ctx, &args)
		err = tx.QueryRow(ctx, `SELECT b.payload_hash,b.task_id,b.task_created_at FROM task_batch_receipts b
			WHERE b.owner_id=$1 AND b.api_key_id=$2 AND b.batch_id=$3 AND b.agent_id=$4`+access, args...).Scan(&prior, &taskID, &created)
		if err != nil {
			return core.Task{}, mapError(err)
		}
		if !bytes.Equal(prior, digest[:]) {
			return core.Task{}, fmt.Errorf("%w: batch target input changed", ErrConflict)
		}
		if taskID == "" {
			return core.Task{}, ErrAgentAlreadyCurrent
		}
		// A caller-supplied task ID may be used again after task retention.
		// Never attach a later task or another Key's result to this receipt.
		args = []any{owner, key, taskID, created}
		access = taskAccessClause(ctx, &args)
		task, err := scanTask(tx.QueryRow(ctx, `SELECT `+taskReadColumns("status", 1)+`
			FROM tasks WHERE owner_id=$1 AND api_key_id=$2 AND id=$3 AND created_at=$4`+access, args...), false)
		if err != nil {
			return core.Task{}, mapError(err)
		}
		if task.AgentID != request.AgentID || task.SharedTrafficID != instance || task.Action != request.Action ||
			task.Engine != request.Engine || (request.ConfigID != "" && (task.ConfigID != request.ConfigID || task.ConfigVersion != request.ExpectedConfigVersion)) {
			return core.Task{}, ErrNotFound
		}
		task.Reused = true
		return task, nil
	}
	task, err := s.createTaskTx(ctx, tx, request, 0)
	skipped := errors.Is(err, ErrAgentAlreadyCurrent)
	if err != nil && !skipped {
		return core.Task{}, err
	}
	if !skipped {
		if task.SharedTrafficID != instance || (task.Action != core.ActionValidate && task.SharedInstance != (instance != "")) {
			return core.Task{}, ErrConflict
		}
		// A generic batch must not attach to a blocked hop or create a
		// replacement for a failed chain step outside the chain recovery path.
		if task.Action == core.ActionDeploy {
			var dependent bool
			err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tasks t JOIN port_forward_steps step ON step.task_id=t.id
				WHERE t.agent_id=$1 AND t.config_id=$2 AND t.config_version=$3 AND t.shared_traffic_id=$4
				AND t.status<>'succeeded')`, task.AgentID, task.ConfigID, task.ConfigVersion, task.SharedTrafficID).Scan(&dependent)
			if err != nil {
				return core.Task{}, err
			}
			if dependent {
				return core.Task{}, ErrConflict
			}
		}
		if _, err = tx.Exec(ctx, `UPDATE task_batch_receipts SET task_id=$5,task_created_at=$6
			WHERE owner_id=$1 AND api_key_id=$2 AND batch_id=$3 AND agent_id=$4`, owner, key, batchID, request.AgentID, task.ID, task.CreatedAt); err != nil {
			return core.Task{}, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return core.Task{}, err
	}
	if skipped {
		return core.Task{}, ErrAgentAlreadyCurrent
	}
	if !task.Reused {
		s.signalTaskReadyAfterCommit(ctx, task.AgentID)
	}
	return task, nil
}

// A replacement grant to the same account and engine is a different target.
func batchTargetAccess(ctx context.Context, args *[]any) string {
	main := agentAdministrationClause(ctx, "b.agent_id", args)
	shared := agentEngineAccessClause(ctx, "b.agent_id", "b.engine", args)
	return ` AND EXISTS (SELECT 1 FROM agents a WHERE a.id=b.agent_id AND a.revoked_at IS NULL)
	 AND ((b.instance_id=''` + main + `) OR (b.instance_id<>''` + shared + ` AND EXISTS (
	 SELECT 1 FROM agent_shares g WHERE g.id=b.instance_id AND g.agent_id=b.agent_id AND g.user_id=b.owner_id
	 AND g.enabled AND g.status='accepted' AND b.engine=ANY(g.engines))))`
}

func (s *Store) TaskBatch(ctx context.Context, id, agentID string, includeConfigs bool) ([]TaskBatchItem, error) {
	key, _ := apiKeyTaskIdentity(ctx)
	args := []any{scopeForConfig(ctx).OwnerID, key}
	where := `b.owner_id=$1 AND b.api_key_id=$2`
	if id == "latest-node" {
		where += ` AND b.action IN ('upgrade-agent','install','start','stop','restart') AND b.batch_id=(
		 SELECT batch_id FROM task_batch_receipts WHERE owner_id=$1 AND api_key_id=$2
		 AND action IN ('upgrade-agent','install','start','stop','restart') ORDER BY created_at DESC,batch_id DESC LIMIT 1)`
	} else {
		if !clientOperationID.MatchString(id) {
			return nil, ErrInvalid
		}
		args = append(args, id)
		where += ` AND b.batch_id=$3`
	}
	if agentID != "" {
		args = append(args, agentID)
		where += fmt.Sprintf(" AND b.agent_id=$%d", len(args))
	}
	if !includeConfigs {
		where += ` AND b.config_id=''`
	}
	where += batchTargetAccess(ctx, &args)
	configAccess := ownerClause(ctx, "c.owner_id", &args) + configAgentAccessClause(ctx, "c.agent_id", "c.engine", &args)
	where += ` AND (b.config_id='' OR c.id IS NOT NULL)`
	rows, err := s.pool.Query(ctx, `SELECT b.batch_id,b.agent_id,b.instance_id,b.action,b.engine,b.config_id,b.config_version,COALESCE(c.version,0),b.task_id,
	 CASE WHEN b.task_id='' THEN 'skipped' ELSE COALESCE(t.status,'unknown') END,
	 CASE WHEN b.action='deploy' AND t.status='succeeded' THEN (`+appliedConfigSQL("c.owner_id")+`) END
	 FROM task_batch_receipts b LEFT JOIN configs c ON c.id=b.config_id AND c.deleted_at IS NULL`+configAccess+`
	 LEFT JOIN tasks t ON t.id=b.task_id AND t.created_at=b.task_created_at AND t.owner_id=b.owner_id AND t.api_key_id=b.api_key_id
	 AND t.agent_id=b.agent_id AND t.engine=b.engine AND t.action=b.action
	 AND (b.action='validate' OR t.shared_instance=(b.instance_id<>'')) AND t.shared_traffic_id=b.instance_id
	 AND (b.config_id='' OR (t.config_id=b.config_id AND t.config_version=b.config_version))
	 WHERE `+where+` ORDER BY b.agent_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []TaskBatchItem{}
	for rows.Next() {
		var item TaskBatchItem
		if err := rows.Scan(&item.BatchID, &item.AgentID, &item.InstanceID, &item.Action, &item.Engine, &item.ConfigID, &item.ConfigVersion, &item.CurrentVersion, &item.TaskID, &item.Status, &item.Applied); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
)

// ForwardWrite is prepared from the authorized saved revision, never from
// client-supplied native configuration. The order is entry to last new relay.
type ForwardWrite struct {
	Address    string
	Config     core.Config
	Input      serverconfig.Input
	InstanceID string
}

type ForwardStep struct {
	AgentID       string          `json:"agent_id"`
	InstanceID    string          `json:"instance_id"`
	Engine        core.Engine     `json:"engine"`
	ConfigID      string          `json:"config_id"`
	ConfigVersion int             `json:"config_version"`
	TaskID        string          `json:"task_id"`
	Status        core.TaskStatus `json:"status"`
	Blocked       bool            `json:"blocked"`
	Tag           string          `json:"tag"`
	Port          int             `json:"port"`
}

type ForwardChain struct {
	OperationID string        `json:"operation_id"`
	Steps       []ForwardStep `json:"steps"`
	Reused      bool          `json:"-"`
	RequestHash string        `json:"-"`
}

func (s *Store) ForwardChain(ctx context.Context, id string) (ForwardChain, error) {
	return readForwardChain(ctx, s.pool, id)
}

// Never return a partial chain if an account lost one grant, a shared
// instance was replaced, or the task retention policy removed a receipt.
func readForwardChain(ctx context.Context, tx requestExecutor, id string) (ForwardChain, error) {
	args := []any{id, scopeForConfig(ctx).OwnerID}
	where := agentEngineAccessClause(ctx, "t.agent_id", "t.engine", &args)
	rows, err := tx.Query(ctx, `SELECT t.agent_id,t.engine,t.shared_traffic_id,t.config_id,t.config_version,t.id,t.status,
		s.blocked,s.tag,s.port,s.step_count,s.request_hash
		FROM port_forward_steps s JOIN tasks t ON t.id=s.task_id JOIN agents a ON a.id=t.agent_id
		WHERE s.operation_id=$1 AND t.owner_id=$2 AND a.revoked_at IS NULL
		AND (t.shared_traffic_id='' OR EXISTS (SELECT 1 FROM agent_shares g WHERE g.id=t.shared_traffic_id
		 AND g.agent_id=t.agent_id AND g.user_id=$2 AND g.enabled AND g.status='accepted' AND t.engine=ANY(g.engines)))`+where+` ORDER BY s.position`, args...)
	if err != nil {
		return ForwardChain{}, err
	}
	defer rows.Close()
	chain := ForwardChain{OperationID: id}
	var count int
	for rows.Next() {
		var step ForwardStep
		if err := rows.Scan(&step.AgentID, &step.Engine, &step.InstanceID, &step.ConfigID, &step.ConfigVersion, &step.TaskID, &step.Status, &step.Blocked, &step.Tag, &step.Port, &count, &chain.RequestHash); err != nil {
			return ForwardChain{}, err
		}
		chain.Steps = append(chain.Steps, step)
	}
	if err := rows.Err(); err != nil {
		return ForwardChain{}, err
	}
	if count == 0 || count != len(chain.Steps) {
		return ForwardChain{}, ErrNotFound
	}
	return chain, nil
}

// Save revisions and task snapshots atomically. Reverse order gives even a
// brand-new workspace its real config ID before its upstream metadata is saved.
func (s *Store) SaveForwardChain(ctx context.Context, id, hash string, writes []ForwardWrite, references map[string]int) (ForwardChain, error) {
	if len(writes) == 0 {
		return ForwardChain{}, ErrInvalid
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ForwardChain{}, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,81084))`, id); err != nil {
		return ForwardChain{}, err
	}
	var exists bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM port_forward_steps WHERE operation_id=$1)`, id).Scan(&exists); err != nil {
		return ForwardChain{}, err
	}
	if exists {
		chain, err := readForwardChain(ctx, tx, id)
		chain.Reused = true
		if err == nil && chain.RequestHash != hash {
			return ForwardChain{}, ErrConflict
		}
		return chain, err
	}
	if err := lockAgentUser(ctx, tx); err != nil {
		return ForwardChain{}, err
	}
	var agents []string
	for _, write := range writes {
		agents = append(agents, write.Config.AgentID)
	}
	// Competing chains can visit the same agents in opposite directions.
	locked, err := tx.Exec(ctx, `SELECT id FROM agents WHERE id=ANY($1) AND revoked_at IS NULL ORDER BY id FOR UPDATE SKIP LOCKED`, agents)
	if err != nil {
		return ForwardChain{}, err
	}
	if locked.RowsAffected() != int64(len(writes)) {
		return ForwardChain{}, ErrConflict
	}
	// Build the complete revision set first. A new listener can turn an
	// existing manual address into an edge even when it is saved last.
	savedConfigs := make([]core.Config, len(writes))
	sources := make(map[string]int, len(writes))
	var nextID string
	for i := len(writes) - 1; i >= 0; i-- {
		item := writes[i]
		if nextID != "" {
			if item.Input.ForwardTarget == nil {
				return ForwardChain{}, ErrInvalid
			}
			target := *item.Input.ForwardTarget
			target.ConfigID = nextID
			item.Input.ForwardTarget = &target
		}
		content, form, err := serverconfig.MarshalPresetMetadata(item.Config.Engine, item.Input, "")
		if err != nil {
			return ForwardChain{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		metadata := ConfigClientMetadataMutation{Tag: item.Input.Tag, Content: content, FormMetadata: form}
		saved, err := s.saveAgentConfigTx(ctx, tx, item.Config, item.Config.Version, &metadata)
		if err != nil {
			return ForwardChain{}, err
		}
		nextID = saved.ID
		savedConfigs[i] = saved
		sources[saved.ID] = saved.Version
	}
	if err := s.validateForwardSources(ctx, tx, sources, references, nil); err != nil {
		return ForwardChain{}, err
	}
	ctx = context.WithValue(ctx, validatedForwardKey{}, sources)
	taskIDs := make([]string, len(writes))
	tags := make([]string, len(writes))
	ports := make([]int, len(writes))
	for i := len(writes) - 1; i >= 0; i-- {
		item, saved := writes[i], savedConfigs[i]
		task, err := s.createTaskTx(ctx, tx, core.TaskRequest{
			AgentID: saved.AgentID, Engine: saved.Engine, ConfigID: saved.ID, ExpectedConfigVersion: saved.Version,
			ExpectedInstanceID: &item.InstanceID, Action: core.ActionDeploy, RequireInstalled: true,
		}, 0)
		if err != nil {
			return ForwardChain{}, err
		}
		taskIDs[i], tags[i], ports[i] = task.ID, item.Input.Tag, item.Input.Port
	}
	// Tasks and dependency gates become visible together at commit. Only
	// the tail starts unblocked; positions in stored chains are zero-based.
	if _, err = tx.Exec(ctx, `INSERT INTO port_forward_steps(operation_id,position,step_count,task_id,tag,port,request_hash,blocked)
		SELECT $1,ord-1,$2::int,task_id,tag,port,$3,ord<$2::int
		FROM unnest($4::text[],$5::text[],$6::int[]) WITH ORDINALITY AS steps(task_id,tag,port,ord)`,
		id, len(writes), hash, taskIDs, tags, ports); err != nil {
		return ForwardChain{}, mapError(err)
	}
	chain, err := readForwardChain(ctx, tx, id)
	if err != nil {
		return ForwardChain{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return ForwardChain{}, err
	}
	s.signalTaskReadyAfterCommit(ctx, agents[len(agents)-1])
	return chain, nil
}

// Retry only the failed hop and its canceled predecessors, using exactly the
// saved versions. The failed task ID is the compare-and-swap token for retries.
func (s *Store) RetryForwardChain(ctx context.Context, id, failedTaskID string) (ForwardChain, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ForwardChain{}, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,81084))`, id); err != nil {
		return ForwardChain{}, err
	}
	chain, err := readForwardChain(ctx, tx, id)
	if err != nil {
		return ForwardChain{}, err
	}
	last := -1
	for i, step := range chain.Steps {
		if step.Status == core.TaskRunning || step.Status == core.TaskPending {
			return ForwardChain{}, ErrConflict
		}
		if step.Status != core.TaskSucceeded {
			last = i
		}
	}
	if last < 0 || chain.Steps[last].TaskID != failedTaskID {
		return ForwardChain{}, ErrConflict
	}
	if err := lockAgentUser(ctx, tx); err != nil {
		return ForwardChain{}, err
	}
	sources := make(map[string]int, len(chain.Steps))
	for _, step := range chain.Steps {
		sources[step.ConfigID] = step.ConfigVersion
	}
	if err := s.validateForwardSources(ctx, tx, sources, nil, nil); err != nil {
		return ForwardChain{}, err
	}
	if err := checkAppliedForwardSteps(ctx, tx, id); err != nil {
		return ForwardChain{}, err
	}
	ctx = context.WithValue(ctx, validatedForwardKey{}, sources)
	previousIDs := make([]string, last+1)
	replacementIDs := make([]string, last+1)
	for i := last; i >= 0; i-- {
		step := chain.Steps[i]
		if step.Status == core.TaskSucceeded {
			return ForwardChain{}, ErrConflict
		}
		task, err := s.createTaskTx(ctx, tx, core.TaskRequest{
			AgentID: step.AgentID, Engine: step.Engine, ConfigID: step.ConfigID, ExpectedConfigVersion: step.ConfigVersion,
			ExpectedInstanceID: &step.InstanceID, Action: core.ActionDeploy, RequireInstalled: true,
		}, 0)
		if err != nil {
			return ForwardChain{}, err
		}
		if task.Reused {
			return ForwardChain{}, ErrConflict
		}
		previousIDs[i], replacementIDs[i] = step.TaskID, task.ID
	}
	updated, err := tx.Exec(ctx, `UPDATE port_forward_steps s SET task_id=r.new_id,blocked=s.position<$2
		FROM unnest($3::text[],$4::text[]) r(old_id,new_id)
		WHERE s.operation_id=$1 AND s.task_id=r.old_id`, id, last, previousIDs, replacementIDs)
	if err != nil {
		return ForwardChain{}, err
	}
	if updated.RowsAffected() != int64(last+1) {
		return ForwardChain{}, ErrConflict
	}
	chain, err = readForwardChain(ctx, tx, id)
	if err != nil {
		return ForwardChain{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return ForwardChain{}, err
	}
	s.signalTaskReadyAfterCommit(ctx, chain.Steps[last].AgentID)
	return chain, nil
}

// The ownership record follows the configuration owner, which can differ
// from the administrator submitting a standalone deployment. Callers pass
// only a fixed SQL column reference, never a request value.
func appliedConfigSQL(owner string) string {
	return `EXISTS (SELECT 1 FROM agent_engine_ownership o WHERE NOT t.shared_instance
	  AND o.agent_id=t.agent_id AND o.engine=t.engine AND o.owner_id=` + owner + ` AND o.config_id=t.config_id
	  AND o.config_version=t.config_version AND NOT o.uncertain AND NOT o.config_uncertain)
	 OR EXISTS (SELECT 1 FROM agent_shared_instance_ownership o JOIN agent_shares g ON g.id=o.share_id
	  WHERE t.shared_instance AND g.enabled AND g.status='accepted' AND t.engine=ANY(g.engines)
	  AND o.share_id=t.shared_traffic_id AND o.agent_id=t.agent_id AND o.engine=t.engine AND o.owner_id=` + owner + `
	  AND o.config_id=t.config_id AND o.config_version=t.config_version AND NOT o.uncertain AND NOT o.config_uncertain)`
}

var forwardAppliedSQL = appliedConfigSQL("t.owner_id")

// Check the whole applied suffix in a single snapshot, including a newer
// task on the same revision which may still be pending or have failed.
func checkAppliedForwardSteps(ctx context.Context, tx pgx.Tx, id string) error {
	var stale bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (
 SELECT 1 FROM port_forward_steps s JOIN tasks t ON t.id=s.task_id
 WHERE s.operation_id=$1 AND t.status='succeeded' AND (
 NOT (`+forwardAppliedSQL+`) OR (SELECT latest.status FROM tasks latest WHERE
 latest.agent_id=t.agent_id AND latest.engine=t.engine AND latest.owner_id=t.owner_id
 AND latest.config_id=t.config_id AND latest.config_version=t.config_version
 AND latest.action='deploy' AND latest.shared_instance=t.shared_instance
 AND latest.shared_traffic_id=t.shared_traffic_id ORDER BY latest.created_at DESC,latest.id DESC LIMIT 1)
 IS DISTINCT FROM 'succeeded'))`, id).Scan(&stale)
	if err != nil {
		return err
	}
	if stale {
		return errForwardStale
	}
	return nil
}

// A receipt unblocks the next task, but it may sit in the queue for a while.
// Do not activate an outdated snapshot or point it at a replaced deployment.
func checkForwardDispatch(ctx context.Context, tx pgx.Tx, taskID string, installed bool) error {
	var stale bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (
	 SELECT 1 FROM port_forward_steps s JOIN tasks current_task ON current_task.id=s.task_id
	 LEFT JOIN configs c ON c.id=current_task.config_id AND c.deleted_at IS NULL
	 LEFT JOIN port_forward_steps d ON d.operation_id=s.operation_id AND d.position=s.position+1
	 LEFT JOIN tasks t ON t.id=d.task_id
	 WHERE s.task_id=$1 AND (s.blocked OR NOT $2::boolean OR c.version IS DISTINCT FROM current_task.config_version
	 OR (s.position+1<s.step_count AND (t.status IS DISTINCT FROM 'succeeded'
	 OR NOT EXISTS(SELECT 1 FROM agents WHERE id=t.agent_id AND revoked_at IS NULL)
	 OR NOT (`+forwardAppliedSQL+`))))
	)`, taskID, installed).Scan(&stale)
	if err != nil {
		return err
	}
	if stale {
		return fmt.Errorf("%w: 转发实例或下游生效版本已变化，请重新核对", ErrConflict)
	}
	return nil
}

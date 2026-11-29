package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
)

// Compatibility is a property of the target node. Callers changing its
// monitoring set hold the same node lock as task creation and dispatch.
func checkTrafficCount(ctx context.Context, tx pgx.Tx, agentID string, count int) error {
	if count <= core.LegacyTrafficPorts {
		return nil
	}
	var batched bool
	if err := tx.QueryRow(ctx, `SELECT features ? $2 FROM agents WHERE id=$1`, agentID, core.AgentFeatureTrafficBatches).Scan(&batched); err != nil {
		return err
	}
	if !batched {
		return fmt.Errorf("%w: %s", ErrConflict, core.TrafficUpgradeRequired)
	}
	return nil
}

func checkDeploymentTrafficCount(ctx context.Context, tx pgx.Tx, task *core.Task, ports []int) error {
	var count int
	// Completion retires ports removed from this configuration and activates
	// the deployed ports. Other configurations and other engines keep theirs.
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM (
		SELECT port FROM port_traffic_policies
		WHERE agent_id=$1 AND monitoring_enabled
		AND NOT ($2<>'' AND config_id=$2 AND engine=$3 AND COALESCE(share_id,'')=$4)
		UNION SELECT unnest($5::int[])
	) monitored`, task.AgentID, task.ConfigID, task.Engine, task.SharedTrafficID, ports).Scan(&count); err != nil {
		return err
	}
	return checkTrafficCount(ctx, tx, task.AgentID, count)
}

// While a legacy deployment is running, another monitoring mutation must
// leave enough room for the already dispatched immutable snapshot to commit.
func (s *Store) checkActiveTrafficCapacity(ctx context.Context, tx pgx.Tx, agentID string) error {
	var count int
	var batched bool
	if err := tx.QueryRow(ctx, `SELECT features ? $2,(SELECT count(*) FROM port_traffic_policies WHERE agent_id=$1 AND monitoring_enabled)
		FROM agents WHERE id=$1`, agentID, core.AgentFeatureTrafficBatches).Scan(&batched, &count); err != nil {
		return err
	}
	if batched {
		return nil
	}
	if count > core.LegacyTrafficPorts {
		return fmt.Errorf("%w: %s", ErrConflict, core.TrafficUpgradeRequired)
	}
	task := core.Task{AgentID: agentID}
	var stored string
	err := tx.QueryRow(ctx, `SELECT t.engine,COALESCE(i.target_config_id,t.config_id,''),t.shared_traffic_id,t.config_content
		FROM tasks t LEFT JOIN task_imports i ON i.task_id=t.id
		WHERE t.agent_id=$1 AND t.status='running' AND t.action IN ('deploy','import-existing')`, agentID).Scan(&task.Engine, &task.ConfigID, &task.SharedTrafficID, &stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	plain, err := s.decryptContent(stored)
	if err != nil {
		return err
	}
	content, _, err := core.DecodeExecutionSnapshot(plain)
	if err != nil {
		return err
	}
	var ports []int
	for _, ep := range serverconfig.DiscoverTrafficPorts(task.Engine, content) {
		ports = append(ports, ep.Port)
	}
	return checkDeploymentTrafficCount(ctx, tx, &task, ports)
}

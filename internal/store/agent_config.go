package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

// AgentConfig returns this user's workspace for an agent/core pair.
// Node-owned configurations cannot accidentally be deployed elsewhere.
func (s *Store) AgentConfig(ctx context.Context, agentID string, engine core.Engine) (core.Config, error) {
	return s.agentConfig(ctx, agentID, engine, true)
}

func (s *Store) agentConfig(ctx context.Context, agentID string, engine core.Engine, includeContent bool) (core.Config, error) {
	if err := requireAgentEngineAccess(ctx, s.pool, agentID, engine); err != nil {
		return core.Config{}, err
	}
	contentColumn := "''"
	if includeContent {
		contentColumn = "content"
	}
	var config core.Config
	err := s.pool.QueryRow(ctx, `
		SELECT id,COALESCE(agent_id,''),name,description,engine,`+contentColumn+`,version,created_at,updated_at,owner_id
		FROM configs WHERE agent_id=$1 AND engine=$2 AND owner_id=$3 AND deleted_at IS NULL
		  AND EXISTS(SELECT 1 FROM agents a WHERE a.id=configs.agent_id AND a.revoked_at IS NULL)`, agentID, engine, scopeForConfig(ctx).OwnerID).Scan(
		&config.ID, &config.AgentID, &config.Name, &config.Description, &config.Engine, &config.Content,
		&config.Version, &config.CreatedAt, &config.UpdatedAt, &config.OwnerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Config{}, ErrNotFound
	}
	if err != nil {
		return core.Config{}, err
	}
	if includeContent {
		config.Content, err = s.decryptContent(config.Content)
		if err != nil {
			return core.Config{}, err
		}
	}
	return config, nil
}

// ListAgentConfigs returns every active node-owned configuration. The control
// plane uses this for fleet-level deployment drift and listener summaries;
// general configuration workspaces remain isolated through ListConfigs.
func (s *Store) ListAgentConfigs(ctx context.Context) ([]core.Config, error) {
	return s.listAgentConfigs(ctx, "", false)
}

// AgentConfigsForMonitoring includes every user's workspace when reconciling
// shared host counters. A user's save must not prune another user's ports.
func (s *Store) AgentConfigsForMonitoring(ctx context.Context, agentID string) ([]core.Config, error) {
	if !scopeForConfig(ctx).Admin {
		return nil, ErrForbidden
	}
	configurations, err := s.trafficConfigurations(ctx, s.pool, trafficConfigQuery{agentID: agentID, allOwners: true})
	if err != nil {
		return nil, err
	}
	result := []core.Config{}
	for _, item := range configurations {
		if item.ShareID == "" && item.AppliedVersion > 0 && item.AppliedContent != "" {
			config := item.Config
			config.Content = item.AppliedContent
			config.Version = item.AppliedVersion
			result = append(result, config)
		}
	}
	return result, nil
}

// AgentConfigs filters before fetching or decrypting configuration bodies.
func (s *Store) AgentConfigs(ctx context.Context, agentID string) ([]core.Config, error) {
	if agentID == "" {
		return nil, ErrInvalid
	}
	if err := requireAgentAccess(ctx, s.pool, agentID); err != nil {
		return nil, err
	}
	configs, err := s.listAgentConfigs(ctx, agentID, false)
	if err != nil || len(configs) > 0 {
		return configs, err
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM agents WHERE id=$1 AND revoked_at IS NULL)`, agentID).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	return configs, nil
}

func (s *Store) listAgentConfigs(ctx context.Context, agentID string, allOwners bool) ([]core.Config, error) {
	where := "agent_id IS NOT NULL"
	var args []any
	if agentID != "" {
		where = "agent_id=$1"
		args = []any{agentID}
	}
	if !allOwners {
		where += workspaceOwnerClause(ctx, "owner_id", &args)
		where += agentEngineAccessClause(ctx, "configs.agent_id", "configs.engine", &args)
	} else {
		// Isolated drafts are not host monitors. Only deployment may bind
		// their administrator-reserved listeners to cumulative accounting.
		where += ` AND NOT EXISTS(SELECT 1 FROM panel_users u JOIN agents a ON a.id=configs.agent_id
			WHERE u.id=configs.owner_id AND u.role='user' AND a.owner_id<>u.id)`
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id,COALESCE(agent_id,''),name,description,engine,content,version,created_at,updated_at,owner_id
		FROM configs WHERE `+where+` AND deleted_at IS NULL
		  AND agent_id IN (SELECT id FROM agents WHERE revoked_at IS NULL)
		ORDER BY updated_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	configs := make([]core.Config, 0)
	for rows.Next() {
		var config core.Config
		if err := rows.Scan(&config.ID, &config.AgentID, &config.Name, &config.Description, &config.Engine, &config.Content,
			&config.Version, &config.CreatedAt, &config.UpdatedAt, &config.OwnerID); err != nil {
			return nil, err
		}
		config.Content, err = s.decryptContent(config.Content)
		if err != nil {
			return nil, err
		}
		configs = append(configs, config)
	}
	return configs, rows.Err()
}

func (s *Store) LatestDeployments(ctx context.Context) ([]core.Deployment, error) {
	args := []any{}
	latestSQL := latestDeploymentsSQL
	ownerWhere := ownerClause(ctx, "c.owner_id", &args)
	if !scopeForConfig(ctx).Admin {
		latestSQL = ownedLatestDeploymentsSQL
		args = []any{scopeForConfig(ctx).OwnerID}
		ownerWhere = ""
	}
	ownerWhere += agentEngineAccessClause(ctx, "latest.agent_id", "latest.engine", &args)
	rows, err := s.pool.Query(ctx, `
		SELECT latest.agent_id,latest.engine,COALESCE(latest.config_id,''),COALESCE(latest.config_version,0),latest.finished_at
		FROM (`+latestSQL+`) latest
		LEFT JOIN configs c ON c.id=latest.config_id
		WHERE true`+ownerWhere+` ORDER BY latest.agent_id,latest.engine`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]core.Deployment, 0)
	for rows.Next() {
		var deployment core.Deployment
		if err := rows.Scan(&deployment.AgentID, &deployment.Engine, &deployment.ConfigID, &deployment.ConfigVersion, &deployment.DeployedAt); err != nil {
			return nil, err
		}
		result = append(result, deployment)
	}
	return result, rows.Err()
}

// Retain the applied revision even while stopped or a newer draft is saved.
// A recipient never falls back to another share or to the host base history.
const ownedLatestDeploymentsSQL = `
	SELECT DISTINCT ON(agent_id,engine) agent_id,engine,config_id,config_version,finished_at FROM (
		SELECT state.agent_id,state.engine,state.config_id,state.config_version,state.updated_at AS finished_at,2 AS priority
		FROM agent_engine_ownership state JOIN agents a ON a.id=state.agent_id
		WHERE state.owner_id=$1 AND a.owner_id=$1 AND state.config_id<>''
		UNION ALL
		SELECT state.agent_id,state.engine,state.config_id,state.config_version,COALESCE(state.deployed_at,state.updated_at) AS finished_at,3 AS priority
		FROM agent_shared_instance_ownership state JOIN agent_shares sh ON sh.id=state.share_id
		WHERE state.owner_id=$1 AND sh.user_id=$1 AND sh.enabled AND sh.status='accepted' AND state.engine=ANY(sh.engines) AND state.config_id<>''
		UNION ALL
		SELECT t.agent_id,t.engine,t.config_id,t.config_version,t.finished_at,1 AS priority
		FROM tasks t JOIN configs c ON c.id=t.config_id JOIN agents a ON a.id=t.agent_id
		WHERE c.owner_id=$1 AND t.action IN ('deploy','import-existing') AND t.status='succeeded'
			AND NOT t.shared_instance AND a.owner_id=$1 AND t.finished_at IS NOT NULL
	) owned ORDER BY agent_id,engine,priority DESC,finished_at DESC`

// A selected client profile is usable only while another account has not
// taken over the base core. Keep history and current availability distinct.
const ownedUsableDeploymentsSQL = `
	SELECT DISTINCT ON(agent_id,engine) agent_id,engine,config_id,config_version,finished_at FROM (
		SELECT state.agent_id,state.engine,state.config_id,state.config_version,state.updated_at AS finished_at,2 AS priority
		FROM agent_engine_ownership state JOIN agents a ON a.id=state.agent_id
		WHERE state.owner_id=$1 AND a.owner_id=$1 AND NOT state.config_uncertain AND state.config_id<>''
		UNION ALL
		SELECT state.agent_id,state.engine,state.config_id,state.config_version,COALESCE(state.deployed_at,state.updated_at) AS finished_at,3 AS priority
		FROM agent_shared_instance_ownership state JOIN agent_shares sh ON sh.id=state.share_id
		WHERE state.owner_id=$1 AND sh.user_id=$1 AND sh.enabled AND sh.status='accepted' AND state.engine=ANY(sh.engines)
		AND NOT state.config_uncertain AND state.config_id<>''
		UNION ALL
		SELECT t.agent_id,t.engine,t.config_id,t.config_version,t.finished_at,1 AS priority
		FROM tasks t JOIN configs c ON c.id=t.config_id JOIN agents a ON a.id=t.agent_id
		WHERE c.owner_id=$1 AND t.action IN ('deploy','import-existing') AND t.status='succeeded'
			AND NOT t.shared_instance AND a.owner_id=$1 AND t.finished_at IS NOT NULL
			AND NOT EXISTS(SELECT 1 FROM agent_engine_ownership state
				WHERE state.agent_id=t.agent_id AND state.engine=t.engine
				AND (state.config_uncertain OR state.owner_id<>$1 AND (state.running OR state.uncertain)))
	) owned ORDER BY agent_id,engine,priority DESC,finished_at DESC`

// Probe the existing (agent_id,engine,finished_at) partial index once per
// possible service instead of scanning every successful deployment retained
// in tasks. Do not restrict this to current capabilities: historical deployed
// services (and revoked-node history) retain the same listing semantics.
const latestDeploymentsSQL = `
	SELECT agent.id AS agent_id,latest.engine,latest.config_id,latest.config_version,latest.finished_at
	FROM agents agent CROSS JOIN unnest(ARRAY['mihomo','xray','sing-box','ss-rust']::text[]) selected(engine)
	CROSS JOIN LATERAL (
		SELECT task.engine,task.config_id,task.config_version,task.finished_at
		FROM tasks task
		WHERE task.agent_id=agent.id AND task.engine=selected.engine
		  AND NOT task.shared_instance
		  AND task.action IN ('deploy','import-existing') AND task.status='succeeded' AND task.finished_at IS NOT NULL
		ORDER BY task.finished_at DESC LIMIT 1
	) latest`

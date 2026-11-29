package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
)

func (s *Store) insertConfigRevision(ctx context.Context, tx pgx.Tx, config core.Config, stateOverride ...serverconfig.ManagedState) error {
	storedContent, err := s.encryptContent(config.Content)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO config_revisions (config_id,version,agent_id,name,description,engine,content,created_at)
		VALUES ($1,$2,NULLIF($3,''),$4,$5,$6,$7,$8)`,
		config.ID, config.Version, config.AgentID, config.Name, config.Description, config.Engine, storedContent, config.UpdatedAt)
	if err != nil {
		return mapError(err)
	}
	state, err := s.configManagementStateTx(ctx, tx, config.ID, config.Version-1)
	if err != nil {
		return err
	}
	if len(stateOverride) > 0 {
		state = stateOverride[0]
	} else if config.Engine == core.EngineShadowsocksRust && len(state.Disabled) > 0 {
		var previous string
		if err = tx.QueryRow(ctx, `SELECT content FROM config_revisions WHERE config_id=$1 AND version=$2`, config.ID, config.Version-1).Scan(&previous); err != nil {
			return err
		}
		previous, err = s.decryptContent(previous)
		if err != nil {
			return err
		}
		if err = serverconfig.ValidateManagedSourceUpdate(config.Engine, previous, config.Content, state); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
	}
	return s.saveConfigManagementStateTx(ctx, tx, config, state)
}

func (s *Store) ListConfigRevisions(ctx context.Context, configID string, limit int) ([]core.Config, error) {
	return s.ListConfigRevisionPage(ctx, configID, limit, true)
}

func (s *Store) ListConfigRevisionPage(ctx context.Context, configID string, limit int, includeContent bool) ([]core.Config, error) {
	if limit < 1 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	return s.listConfigRevisions(ctx, configID, limit, includeContent)
}

// ConfigAccountingRevisions returns only the authorized configuration's
// evidence, including revisions older than the UI history page limit.
func (s *Store) ConfigAccountingRevisions(ctx context.Context, configID string) ([]core.Config, error) {
	return s.listConfigRevisions(ctx, configID, nil, true)
}

func (s *Store) listConfigRevisions(ctx context.Context, configID string, limit any, includeContent bool) ([]core.Config, error) {
	var exists bool
	existsArgs := []any{configID}
	existsWhere := ownerClause(ctx, "owner_id", &existsArgs)
	existsWhere += configAgentAccessClause(ctx, "configs.agent_id", "configs.engine", &existsArgs)
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(
		SELECT 1 FROM configs WHERE id=$1 AND deleted_at IS NULL`+existsWhere+`
	)`, existsArgs...).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	args := []any{configID, limit}
	ownerWhere := ownerClause(ctx, "c.owner_id", &args)
	ownerWhere += configAgentAccessClause(ctx, "c.agent_id", "c.engine", &args)
	content := "''::text"
	if includeContent {
		content = "r.content"
	}
	rows, err := s.pool.Query(ctx, `
		SELECT r.config_id,COALESCE(r.agent_id,''),r.name,r.description,r.engine,`+content+`,r.version,r.created_at,r.created_at,c.owner_id
		FROM config_revisions r JOIN configs c ON c.id=r.config_id
		WHERE r.config_id=$1 AND c.deleted_at IS NULL`+ownerWhere+`
		ORDER BY r.created_at DESC,r.version DESC LIMIT $2`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]core.Config, 0)
	for rows.Next() {
		var revision core.Config
		if err := rows.Scan(&revision.ID, &revision.AgentID, &revision.Name, &revision.Description, &revision.Engine,
			&revision.Content, &revision.Version, &revision.CreatedAt, &revision.UpdatedAt, &revision.OwnerID); err != nil {
			return nil, err
		}
		revision.Content, err = s.decryptContent(revision.Content)
		if err != nil {
			return nil, err
		}
		result = append(result, revision)
	}
	return result, rows.Err()
}

func (s *Store) ConfigRevision(ctx context.Context, configID string, version int) (core.Config, error) {
	if version < 1 {
		return core.Config{}, fmt.Errorf("%w: revision version must be positive", ErrInvalid)
	}
	var revision core.Config
	args := []any{configID, version}
	ownerWhere := ownerClause(ctx, "c.owner_id", &args)
	ownerWhere += configAgentAccessClause(ctx, "c.agent_id", "c.engine", &args)
	err := s.pool.QueryRow(ctx, `
		SELECT r.config_id,COALESCE(r.agent_id,''),r.name,r.description,r.engine,r.content,r.version,r.created_at,r.created_at,c.owner_id
		FROM config_revisions r JOIN configs c ON c.id=r.config_id
		WHERE r.config_id=$1 AND r.version=$2 AND c.deleted_at IS NULL`+ownerWhere, args...).Scan(
		&revision.ID, &revision.AgentID, &revision.Name, &revision.Description, &revision.Engine,
		&revision.Content, &revision.Version, &revision.CreatedAt, &revision.UpdatedAt, &revision.OwnerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Config{}, ErrNotFound
	}
	if err != nil {
		return core.Config{}, err
	}
	revision.Content, err = s.decryptContent(revision.Content)
	if err != nil {
		return core.Config{}, err
	}
	return revision, nil
}

type ConfigRestoreOptions struct {
	DisableMutableAPI bool
}

func (s *Store) RestoreConfigRevision(ctx context.Context, configID string, revisionVersion, expectedVersion int, options ...ConfigRestoreOptions) (core.Config, error) {
	if revisionVersion < 1 {
		return core.Config{}, fmt.Errorf("%w: revision version must be positive", ErrInvalid)
	}
	if expectedVersion < 1 {
		return core.Config{}, fmt.Errorf("%w: expected configuration version must be positive", ErrInvalid)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return core.Config{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockAgentUser(ctx, tx, configID); err != nil {
		return core.Config{}, err
	}

	// Node-owned configuration writes always lock the agent before the config.
	// Keep the same ordering here so a restore cannot deadlock with
	// SaveAgentConfig or DeleteAgent while the revision foreign key is checked.
	var ownerAgentID string
	args := []any{configID}
	ownerWhere := ownerClause(ctx, "owner_id", &args)
	ownerWhere += configAgentAccessClause(ctx, "configs.agent_id", "configs.engine", &args)
	err = tx.QueryRow(ctx, `
		SELECT COALESCE(agent_id,'') FROM configs WHERE id=$1 AND deleted_at IS NULL`+ownerWhere, args...).Scan(&ownerAgentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Config{}, ErrNotFound
	}
	if err != nil {
		return core.Config{}, err
	}
	if ownerAgentID != "" {
		var lockedAgentID string
		err = tx.QueryRow(ctx, `SELECT id FROM agents WHERE id=$1 AND revoked_at IS NULL FOR UPDATE`, ownerAgentID).Scan(&lockedAgentID)
		if errors.Is(err, pgx.ErrNoRows) {
			return core.Config{}, ErrNotFound
		}
		if err != nil {
			return core.Config{}, err
		}
	}

	var current core.Config
	err = tx.QueryRow(ctx, `
		SELECT id,COALESCE(agent_id,''),name,description,engine,content,version,created_at,updated_at,owner_id
		FROM configs WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, configID).Scan(
		&current.ID, &current.AgentID, &current.Name, &current.Description, &current.Engine,
		&current.Content, &current.Version, &current.CreatedAt, &current.UpdatedAt, &current.OwnerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Config{}, ErrNotFound
	}
	if err != nil {
		return core.Config{}, err
	}
	if current.AgentID != ownerAgentID {
		return core.Config{}, fmt.Errorf("%w: configuration ownership changed during restore", ErrConflict)
	}
	if current.Version != expectedVersion {
		return core.Config{}, fmt.Errorf("%w: configuration changed; reload before restoring", ErrConflict)
	}
	if current.AgentID != "" {
		if err := requireAgentEngineAccess(ctx, tx, current.AgentID, current.Engine); err != nil {
			return core.Config{}, err
		}
		var supported bool
		if err := tx.QueryRow(ctx, `SELECT capabilities ? $2 FROM agents WHERE id=$1`, current.AgentID, current.Engine).Scan(&supported); err != nil {
			return core.Config{}, err
		}
		if !supported {
			return core.Config{}, fmt.Errorf("%w: agent no longer advertises this engine", ErrConflict)
		}
		if err := rejectPendingCapabilityTransition(ctx, tx, current.AgentID, current.Engine); err != nil {
			return core.Config{}, err
		}
	}

	var revision core.Config
	err = tx.QueryRow(ctx, `
		SELECT config_id,COALESCE(agent_id,''),name,description,engine,content,version,created_at,created_at
		FROM config_revisions WHERE config_id=$1 AND version=$2`, configID, revisionVersion).Scan(
		&revision.ID, &revision.AgentID, &revision.Name, &revision.Description, &revision.Engine,
		&revision.Content, &revision.Version, &revision.CreatedAt, &revision.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Config{}, ErrNotFound
	}
	if err != nil {
		return core.Config{}, err
	}
	if revision.AgentID != current.AgentID || (current.AgentID != "" && revision.Engine != current.Engine) {
		return core.Config{}, fmt.Errorf("%w: revision does not belong to the current configuration", ErrConflict)
	}
	revision.Content, err = s.decryptContent(revision.Content)
	if err != nil {
		return core.Config{}, err
	}
	if len(options) > 0 && options[0].DisableMutableAPI {
		if current.AgentID == "" {
			return core.Config{}, fmt.Errorf("%w: API migration requires a node configuration", ErrInvalid)
		}
		revision.Content, err = serverconfig.DisableXrayMutableAPI(revision.Engine, revision.Content)
		if err != nil {
			return core.Config{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
	}
	if err := core.ValidateConfig(revision.Engine, revision.Content); err != nil {
		return core.Config{}, fmt.Errorf("%w: stored revision is invalid: %v", ErrInvalid, err)
	}
	revision.Content, err = serverconfig.FormatConfigSource(revision.Engine, revision.Content)
	if err != nil {
		return core.Config{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if current.AgentID != "" {
		processMode, err := configUsesProcessMetering(ctx, tx, current.AgentID, current.OwnerID)
		if err != nil {
			return core.Config{}, err
		}
		if processMode {
			_, err = serverconfig.SharedProcessPlan(revision.Engine, revision.Content)
		} else {
			err = serverconfig.ValidateIndependentEgress(revision.Engine, revision.Content)
		}
		if err != nil {
			return core.Config{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		metadata, err := s.configClientMetadataTx(ctx, tx, configID, revision.Version)
		if err != nil {
			return core.Config{}, err
		}
		frontends, err := serverconfig.ManagedTLSFrontends(revision.Engine, revision.Content, metadata)
		if err != nil {
			return core.Config{}, err
		}
		ids, err := certificateReferences(revision.Engine, revision.Content, frontends...)
		if err != nil {
			return core.Config{}, err
		}
		for _, id := range ids {
			if err := certificateUseTx(ctx, tx, id, current.OwnerID); err != nil {
				return core.Config{}, err
			}
		}
	}
	name, description, err := validateConfigMetadata(revision.Name, revision.Description)
	if err != nil {
		return core.Config{}, err
	}

	restored := core.Config{
		ID: configID, OwnerID: current.OwnerID, AgentID: current.AgentID, Name: name, Description: description,
		Engine: revision.Engine, Content: revision.Content, Version: current.Version + 1,
		CreatedAt: current.CreatedAt, UpdatedAt: time.Now().UTC(),
	}
	storedRestoredContent, err := s.encryptContent(restored.Content)
	if err != nil {
		return core.Config{}, err
	}
	command, err := tx.Exec(ctx, `
		UPDATE configs SET name=$2,description=$3,engine=$4,content=$5,version=$6,updated_at=$7
		WHERE id=$1 AND deleted_at IS NULL AND version=$8`, restored.ID, restored.Name,
		restored.Description, restored.Engine, storedRestoredContent, restored.Version, restored.UpdatedAt, expectedVersion)
	if err != nil {
		return core.Config{}, mapError(err)
	}
	if command.RowsAffected() != 1 {
		return core.Config{}, fmt.Errorf("%w: configuration changed; reload before restoring", ErrConflict)
	}
	state, err := s.configManagementStateTx(ctx, tx, configID, revisionVersion)
	if err != nil {
		return core.Config{}, err
	}
	if err := s.insertConfigRevision(ctx, tx, restored, state); err != nil {
		return core.Config{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO config_client_metadata (config_id,config_version,profile_tag,content,created_at)
		SELECT config_id,$3,profile_tag,content,now()
		FROM config_client_metadata WHERE config_id=$1 AND config_version=$2
		ON CONFLICT (config_id,config_version,profile_tag) DO NOTHING`, configID, revisionVersion, restored.Version); err != nil {
		return core.Config{}, err
	}
	if current.AgentID != "" {
		if _, err := s.managedTLSFrontendsTx(ctx, tx, restored.ID, restored.Version, restored.Engine, restored.Content); err != nil {
			return core.Config{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return core.Config{}, err
	}
	return restored, nil
}

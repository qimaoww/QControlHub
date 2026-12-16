package store

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
)

// ForwardConfig is a saved workspace, not a deployment or a client export.
// Load each revision and its auxiliary fields in the same statement so a
// long chain needs neither a recursive query nor a read per hop.
type ForwardConfig struct {
	Config      core.Config
	Metadata    map[string]string
	Preferences map[string]string
	Management  serverconfig.ManagedState
}

func (s *Store) ForwardConfigs(ctx context.Context) ([]ForwardConfig, error) {
	var args []any
	where := workspaceOwnerClause(ctx, "c.owner_id", &args) + agentEngineAccessClause(ctx, "c.agent_id", "c.engine", &args)
	rows, err := s.pool.Query(ctx, `SELECT c.id,c.agent_id,c.engine,c.version,c.owner_id,c.name,c.description,c.content,COALESCE(m.content,''),
		COALESCE((SELECT jsonb_object_agg(profile_tag,content) FROM config_client_metadata
			WHERE config_id=c.id AND config_version=c.version),'{}'::jsonb),
		COALESCE((SELECT jsonb_object_agg(label,value) FROM config_client_preferences WHERE config_id=c.id),'{}'::jsonb)
		FROM configs c JOIN agents a ON a.id=c.agent_id AND a.revoked_at IS NULL
		LEFT JOIN config_management_states m ON m.config_id=c.id AND m.config_version=c.version
		WHERE c.deleted_at IS NULL`+where+` ORDER BY a.name,c.agent_id,c.engine`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var configs []ForwardConfig
	for rows.Next() {
		var item ForwardConfig
		var state string
		c := &item.Config
		if err := rows.Scan(&c.ID, &c.AgentID, &c.Engine, &c.Version, &c.OwnerID, &c.Name, &c.Description, &c.Content, &state, &item.Metadata, &item.Preferences); err != nil {
			return nil, err
		}
		if c.Content, err = s.decryptContent(c.Content); err != nil {
			return nil, err
		}
		if state != "" {
			if state, err = s.decryptContent(state); err != nil {
				return nil, err
			}
			if err := json.Unmarshal([]byte(state), &item.Management); err != nil {
				return nil, err
			}
		}
		for tag, ciphertext := range item.Metadata {
			if item.Metadata[tag], err = s.decryptContent(ciphertext); err != nil {
				return nil, err
			}
		}
		configs = append(configs, item)
	}
	return configs, rows.Err()
}

// Recheck the exact dependency set after locking the edited workspace. Two
// competing edits (A -> B and B -> A) must not both commit from old snapshots.
func checkForwardVersions(ctx context.Context, tx pgx.Tx, versions map[string]int, saved core.Config) error {
	ids := make([]string, 0, len(versions))
	for id, version := range versions {
		if id == saved.ID {
			if saved.Version != version+1 {
				return ErrConflict
			}
			continue
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil
	}
	args := []any{ids}
	where := workspaceOwnerClause(ctx, "c.owner_id", &args) + agentEngineAccessClause(ctx, "c.agent_id", "c.engine", &args)
	rows, err := tx.Query(ctx, `SELECT c.id,c.version FROM configs c JOIN agents a ON a.id=c.agent_id
		WHERE c.id=ANY($1) AND c.deleted_at IS NULL AND a.revoked_at IS NULL`+where+` FOR SHARE OF c SKIP LOCKED`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var id string
		var version int
		if err := rows.Scan(&id, &version); err != nil {
			return err
		}
		if versions[id] != version {
			return ErrConflict
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count != len(ids) {
		return ErrConflict
	}
	return nil
}

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

type userRecord struct {
	User         core.User
	PasswordHash string
}

func (s *Store) ListUsers(ctx context.Context) ([]core.User, error) {
	if !scopeForConfig(ctx).Admin {
		return nil, ErrForbidden
	}
	const withSummary = `
		SELECT u.id,u.username,u.display_name,u.role,u.permissions,u.disabled,u.created_at,u.updated_at,u.last_login_at,u.auth_revision,
			COALESCE(o.owned_nodes,0),COALESCE(g.shared_nodes,0),COALESCE(g.used_bytes,0),COALESCE(g.limit_bytes,0),COALESCE(g.has_unlimited,false)
		FROM panel_users u
		LEFT JOIN (SELECT owner_id,count(*) AS owned_nodes FROM agents WHERE revoked_at IS NULL GROUP BY owner_id) o ON o.owner_id=u.id
		LEFT JOIN (SELECT s.user_id,count(*) AS shared_nodes,sum(s.used_bytes) AS used_bytes,sum(s.limit_bytes) AS limit_bytes,
				bool_or(s.limit_bytes=0) AS has_unlimited
			FROM agent_shares s JOIN agents a ON a.id=s.agent_id
			WHERE a.revoked_at IS NULL AND s.enabled AND s.status='accepted' GROUP BY s.user_id) g ON g.user_id=u.id
		ORDER BY u.disabled ASC, u.username ASC`
	const accountsOnly = `SELECT id,username,display_name,role,permissions,disabled,created_at,updated_at,last_login_at,auth_revision
		FROM panel_users ORDER BY disabled ASC,username ASC`
	read := func(query string, withAllocations bool) ([]core.User, error) {
		rows, err := s.pool.Query(ctx, query)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		users := make([]core.User, 0)
		for rows.Next() {
			var summary core.UserAllocationSummary
			var fields []any
			if withAllocations {
				fields = []any{&summary.OwnedNodes, &summary.SharedNodes, &summary.UsedBytes, &summary.LimitBytes, &summary.HasUnlimited}
			}
			user, err := scanUser(rows, fields...)
			if err != nil {
				return nil, err
			}
			if withAllocations {
				user.Allocations = &summary
			}
			users = append(users, user)
		}
		return users, rows.Err()
	}
	users, err := read(withSummary, true)
	if err != nil && ctx.Err() == nil {
		// Account actions must remain available when optional reporting is unavailable.
		users, err = read(accountsOnly, false)
	}
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	activeAdmins := 0
	for _, user := range users {
		if user.Role == core.RoleAdmin && !user.Disabled {
			activeAdmins++
		}
	}
	auth, _ := ctx.Value(userManagementAuthKey{}).(userManagementAuth)
	for i := range users {
		users[i].AccountActions = accountActions(users[i], auth, activeAdmins)
	}
	return users, nil
}

func (s *Store) CreateUser(ctx context.Context, request core.UserRequest, passwordHash string) (core.User, error) {
	if !scopeForConfig(ctx).Admin {
		return core.User{}, ErrForbidden
	}
	if !request.Role.Valid() || strings.TrimSpace(passwordHash) == "" {
		return core.User{}, fmt.Errorf("%w: invalid user role or password hash", ErrInvalid)
	}
	id, err := core.NewID("usr")
	if err != nil {
		return core.User{}, err
	}
	username := strings.TrimSpace(request.Username)
	displayName := strings.TrimSpace(request.DisplayName)
	normalized := core.NormalizePermissions(request.Permissions)
	if request.Role == core.RoleAdmin {
		normalized = core.AllPermissions()
	}
	// Reject the requested grant before filtering it out. Otherwise direct
	// store callers receive success for an invalid role/permission pair.
	if request.Role != core.RoleAdmin && core.HasPermission(normalized, core.PermissionUsersManage) {
		return core.User{}, fmt.Errorf("%w: users.manage may not be granted to a user account", ErrInvalid)
	}
	permissions, _ := json.Marshal(normalized)
	tx, err := s.beginUserManagementTx(ctx)
	if err != nil {
		return core.User{}, err
	}
	defer tx.Rollback(ctx)
	now := time.Now().UTC()
	row := tx.QueryRow(ctx, `
		INSERT INTO panel_users (id,username,display_name,role,permissions,password_hash,created_at,updated_at,agent_isolation)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$7,$8)
		RETURNING id,username,display_name,role,permissions,disabled,created_at,updated_at,last_login_at,auth_revision`,
		id, username, displayName, request.Role, permissions, passwordHash, now, request.Role != core.RoleAdmin)
	user, err := scanUser(row)
	if err != nil {
		if isUniqueViolation(err) {
			return core.User{}, fmt.Errorf("%w: username already exists", ErrConflict)
		}
		return core.User{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return core.User{}, err
	}
	return user, nil
}

// UpdateUser applies a complete partial update in one transaction. It refuses
// to remove the last available administrator login, keeping the panel recoverable.
func (s *Store) UpdateUser(ctx context.Context, id string, update core.UserUpdate, passwordHash string) (core.User, error) {
	if !scopeForConfig(ctx).Admin {
		return core.User{}, ErrForbidden
	}
	tx, err := s.beginUserManagementTx(ctx)
	if err != nil {
		return core.User{}, err
	}
	defer tx.Rollback(ctx)
	row := tx.QueryRow(ctx, `
		SELECT id,username,display_name,role,permissions,disabled,created_at,updated_at,last_login_at,auth_revision,password_hash
		FROM panel_users WHERE id=$1 FOR UPDATE`, id)
	var current userRecord
	if err := scanUserWithHash(row, &current); errors.Is(err, pgx.ErrNoRows) {
		return core.User{}, ErrNotFound
	} else if err != nil {
		return core.User{}, err
	}
	if key, ok := ctx.Value(apiKeyAuthContextKey{}).(apiKeyAuth); ok {
		if current.User.Role == core.RoleAdmin || id == scopeForConfig(ctx).OwnerID || update.Role != nil || update.Password != nil || passwordHash != "" {
			return core.User{}, ErrForbidden
		}
		// Browser accounts can read unmasked values and manage credentials.
		// A Key must not activate an alternate identity or increase its grants
		// to obtain capabilities unavailable to delegated API credentials.
		if current.User.Disabled && update.Disabled != nil && !*update.Disabled {
			return core.User{}, ErrForbidden
		}
		if update.Permissions != nil {
			for _, p := range *update.Permissions {
				if core.PermissionGrantsAdministration(p) {
					return core.User{}, fmt.Errorf("%w: administrator-only permission", ErrInvalid)
				}
				if !core.HasPermission(key.Effective, p) || !core.HasPermission(current.User.Permissions, p) {
					return core.User{}, ErrForbidden
				}
			}
		}
	}
	role := current.User.Role
	disabled := current.User.Disabled
	wasDisabled := disabled
	displayName := current.User.DisplayName
	permissions := append([]core.Permission(nil), current.User.Permissions...)
	if permissions == nil {
		permissions = []core.Permission{}
	}
	if update.Role != nil {
		if !update.Role.Valid() {
			return core.User{}, fmt.Errorf("%w: invalid user role", ErrInvalid)
		}
		role = *update.Role
	}
	if update.Disabled != nil {
		disabled = *update.Disabled
	}
	auth, _ := ctx.Value(userManagementAuthKey{}).(userManagementAuth)
	if disabled && auth.UserID != "" && auth.UserID == id {
		return core.User{}, fmt.Errorf("%w: cannot disable the current user session", ErrConflict)
	}
	if update.DisplayName != nil {
		displayName = strings.TrimSpace(*update.DisplayName)
	}
	if update.Permissions != nil {
		permissions = core.NormalizePermissions(*update.Permissions)
	} else if current.User.Role == core.RoleAdmin && role != core.RoleAdmin {
		permissions = []core.Permission{}
	}
	if role == core.RoleAdmin {
		permissions = core.AllPermissions()
	}
	// Validate the final state while holding the row lock, including updates
	// that omit Role and demotions that supply an explicit permission list.
	if role != core.RoleAdmin && core.HasPermission(permissions, core.PermissionUsersManage) {
		return core.User{}, fmt.Errorf("%w: users.manage may not be granted to a user account", ErrInvalid)
	}
	if role != core.RoleAdmin || disabled {
		if err := protectAdministratorRemovalTx(ctx, tx, current.User); err != nil {
			return core.User{}, err
		}
	}
	if strings.TrimSpace(passwordHash) == "" {
		passwordHash = current.PasswordHash
	}
	var updatedPermissions []byte
	err = tx.QueryRow(ctx, `
		UPDATE panel_users SET display_name=$2,role=$3::varchar(20),permissions=$4,disabled=$5,password_hash=$6,
			agent_isolation=($3::varchar(20)<>'admin'),
			agent_access_revision=agent_access_revision+1,auth_revision=auth_revision+1,updated_at=now()
		WHERE id=$1
		RETURNING id,username,display_name,role,permissions,disabled,created_at,updated_at,last_login_at,auth_revision`,
		id, displayName, role, permissions, disabled, passwordHash).Scan(
		&current.User.ID, &current.User.Username, &current.User.DisplayName, &current.User.Role, &updatedPermissions,
		&current.User.Disabled, &current.User.CreatedAt, &current.User.UpdatedAt, &current.User.LastLoginAt, &current.User.AuthRevision)
	if err == nil {
		err = json.Unmarshal(updatedPermissions, &current.User.Permissions)
	}
	if err != nil {
		return core.User{}, err
	}
	// Invalidate work in this transaction, not on the next Agent poll. A
	// disable/re-enable or revoke/regrant while disconnected must never revive
	// an old lease. Keep the user -> Agent -> task lock order used by creation.
	rows, err := tx.Query(ctx, `SELECT id,features FROM agents WHERE id IN (
		SELECT t.agent_id FROM tasks t LEFT JOIN configs c ON c.id=t.config_id
		WHERE (t.owner_id=$1 OR c.owner_id=$1) AND t.status IN ('pending','running')
		UNION SELECT agent_id FROM agent_shares WHERE user_id=$1 AND $2 AND proxy_ingresses<>'[]'::jsonb
	) ORDER BY id FOR UPDATE`, id, disabled && !wasDisabled)
	if err != nil {
		return core.User{}, err
	}
	var affected []core.Agent
	for rows.Next() {
		var agent core.Agent
		if err := rows.Scan(&agent.ID, &agent.Features); err != nil {
			rows.Close()
			return core.User{}, err
		}
		affected = append(affected, agent)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return core.User{}, err
	}
	for _, agent := range affected {
		if disabled && !wasDisabled {
			var shareID string
			err := tx.QueryRow(ctx, `SELECT id FROM agent_shares WHERE agent_id=$1 AND user_id=$2`, agent.ID, id).Scan(&shareID)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return core.User{}, err
			}
			if shareID != "" {
				if err := rotateProxyIngressesTx(ctx, tx, shareID); err != nil {
					return core.User{}, err
				}
			}
		}
		if err := cancelUnauthorizedAgentTasksTx(ctx, tx, agent.ID, agent.Features); err != nil {
			return core.User{}, err
		}
	}
	if disabled || update.Role != nil || update.Permissions != nil {
		if _, err := tx.Exec(ctx, `UPDATE tasks SET config_content=NULL
			WHERE owner_id=$1 AND status='succeeded' AND action IN ('read-config','read-managed-config')`, id); err != nil {
			return core.User{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return core.User{}, err
	}
	return current.User, nil
}

func (s *Store) SetUserDisabled(ctx context.Context, id string, disabled bool) (core.User, error) {
	return s.UpdateUser(ctx, id, core.UserUpdate{Disabled: &disabled}, "")
}

func scanUser(row pgx.Row, extra ...any) (core.User, error) {
	var user core.User
	var permissions []byte
	fields := []any{&user.ID, &user.Username, &user.DisplayName, &user.Role, &permissions, &user.Disabled, &user.CreatedAt, &user.UpdatedAt, &user.LastLoginAt, &user.AuthRevision}
	err := row.Scan(append(fields, extra...)...)
	if err == nil {
		err = json.Unmarshal(permissions, &user.Permissions)
		if err == nil {
			user.Permissions = effectiveUserPermissions(user.Role, user.Permissions)
		}
	}
	return user, err
}

func scanUserWithHash(row pgx.Row, record *userRecord) error {
	var permissions []byte
	err := row.Scan(&record.User.ID, &record.User.Username, &record.User.DisplayName, &record.User.Role, &permissions, &record.User.Disabled,
		&record.User.CreatedAt, &record.User.UpdatedAt, &record.User.LastLoginAt, &record.User.AuthRevision, &record.PasswordHash)
	if err == nil {
		err = json.Unmarshal(permissions, &record.User.Permissions)
		if err == nil {
			record.User.Permissions = effectiveUserPermissions(record.User.Role, record.User.Permissions)
		}
	}
	return err
}

// Old backups may contain a non-administrator with users.manage. Do not expose
// that grant to login/session authorization, and do not let it prevent disabling
// the account. A subsequent update persists this sanitized state.
func effectiveUserPermissions(role core.Role, permissions []core.Permission) []core.Permission {
	if role == core.RoleAdmin {
		return core.AllPermissions()
	}
	return core.NormalizeGrantablePermissions(permissions)
}

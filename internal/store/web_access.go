package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// WebAccess is site-wide: the login page has no account or workspace yet.
type WebAccess struct {
	NodeIPOnly bool  `json:"node_ip_only"`
	Revision   int64 `json:"revision"`
}

// Check the setting and current fleet in one snapshot, including offline
// nodes but never revoked nodes. An unresolved source cannot match empty rows.
const matchingWebPeer = `SELECT 1 FROM agents WHERE revoked_at IS NULL AND web_access_ip=$1 AND $1<>''`

func (s *Store) WebAccessAllowed(ctx context.Context, ip string) (bool, error) {
	var allowed bool
	err := s.pool.QueryRow(ctx, `SELECT CASE WHEN node_ip_only THEN EXISTS(`+matchingWebPeer+`)
		ELSE true END FROM panel_web_access WHERE id=1`, ip).Scan(&allowed)
	return allowed, err
}

func (s *Store) WebAccess(ctx context.Context) (WebAccess, error) {
	if !scopeForConfig(ctx).Admin {
		return WebAccess{}, ErrForbidden
	}
	var access WebAccess
	err := s.pool.QueryRow(ctx, `SELECT node_ip_only,revision FROM panel_web_access WHERE id=1`).Scan(&access.NodeIPOnly, &access.Revision)
	return access, err
}

func (s *Store) SaveWebAccess(ctx context.Context, access WebAccess, ip string) (WebAccess, error) {
	if !scopeForConfig(ctx).Admin {
		return WebAccess{}, ErrForbidden
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return WebAccess{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockAgentUser(ctx, tx); err != nil {
		return WebAccess{}, err
	}
	if access.NodeIPOnly {
		// Keep the last matching node from moving or being revoked between
		// the administrator's self-lockout check and the policy commit.
		var matches bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(`+matchingWebPeer+` FOR SHARE)`, ip).Scan(&matches)
		if err != nil {
			return WebAccess{}, err
		}
		if !matches {
			return WebAccess{}, fmt.Errorf("%w: 请先通过已有节点的 IP 访问面板。", ErrInvalid)
		}
	}
	var saved WebAccess
	err = tx.QueryRow(ctx, `UPDATE panel_web_access SET node_ip_only=$1,revision=revision+1
		WHERE id=1 AND revision=$2 RETURNING node_ip_only,revision`, access.NodeIPOnly, access.Revision).Scan(&saved.NodeIPOnly, &saved.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return WebAccess{}, fmt.Errorf("%w: 面板访问限制已更改，请重新读取。", ErrConflict)
	}
	if err != nil {
		return WebAccess{}, err
	}
	return saved, tx.Commit(ctx)
}

package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/geoip"
)

// AgentRegionCode returns the optional operator-selected display region.
func AgentRegionCode(agent core.Agent) string {
	code := strings.ToUpper(strings.TrimSpace(agent.Labels["region_code"]))
	if !geoip.ValidRegionCode(code) {
		return ""
	}
	return code
}

// SetAgentRegionCode changes only the region preference, preserving all other
// labels. Clearing it restores automatic GeoIP without requiring a migration.
func (s *Store) SetAgentRegionCode(ctx context.Context, id, code string) error {
	code = strings.ToUpper(strings.TrimSpace(code))
	if code != "" && !geoip.ValidRegionCode(code) {
		return fmt.Errorf("%w: unsupported country/region code", ErrInvalid)
	}
	tx, err := s.beginAgentAdministrationTx(ctx, id)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	command, err := tx.Exec(ctx, `
		UPDATE agents SET labels = CASE
			WHEN $2='' THEN COALESCE(NULLIF(labels, 'null'::jsonb), '{}'::jsonb) - 'region_code'
			ELSE jsonb_set(COALESCE(NULLIF(labels, 'null'::jsonb), '{}'::jsonb), '{region_code}', to_jsonb($2::text), true)
		END
		WHERE id=$1 AND revoked_at IS NULL`, id, code)
	if err != nil {
		return err
	}
	if command.RowsAffected() == 0 {
		return ErrNotFound
	}
	return tx.Commit(ctx)
}

// SetAgentName changes only panel display metadata. Enrollment credentials
// keep their original names, and reconnects continue to use the stable ID/key.
// Any topology monitoring groups configured to follow node names are updated in
// the same transaction.
func (s *Store) SetAgentName(ctx context.Context, id, name string) error {
	name = strings.TrimSpace(name)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 100 || strings.ContainsFunc(name, unicode.IsControl) {
		return fmt.Errorf("%w: agent name must contain 1 to 100 characters without control characters", ErrInvalid)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = lockAgentUser(ctx, tx); err != nil {
		return err
	}
	var lockedID string
	// FOR NO KEY UPDATE serializes with concurrent renames/deletes while
	// remaining compatible with FOR KEY SHARE foreign-key checks from
	// dashboard_probe_pairs writes.
	if err = tx.QueryRow(ctx, `SELECT id FROM agents WHERE id=$1 AND revoked_at IS NULL FOR NO KEY UPDATE`, id).Scan(&lockedID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if err = requireAgentAdministration(ctx, tx, id); err != nil {
		return err
	}
	command, err := tx.Exec(ctx, `UPDATE agents SET name=$2 WHERE id=$1 AND revoked_at IS NULL`, id, name)
	if err != nil {
		return err
	}
	if command.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err = syncAutoDashboardProbeGroupNamesTx(ctx, tx, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

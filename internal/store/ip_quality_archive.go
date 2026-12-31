package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

// Check the live lease and durable authorization before the panel renders the
// report. CompleteTask rechecks them under its locks.
func (s *Store) CanArchiveIPQualityResult(ctx context.Context, agentID, taskID, leaseID string) (bool, error) {
	var allowed bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tasks t JOIN agents a ON a.id=t.agent_id
		WHERE t.id=$1 AND t.agent_id=$2 AND t.lease_id=$3 AND t.status='running'
		AND t.action='ip-quality' AND a.revoked_at IS NULL
		AND NOT (`+unauthorizedTaskPrincipalSQL+`) AND NOT (`+unauthorizedHostConfigTaskSQL+`))`,
		taskID, agentID, leaseID).Scan(&allowed)
	return allowed, err
}

func validateIPQualityArchives(result core.IPQualityResult, archives []core.IPQualityArchive) error {
	if len(archives) != len(result.Reports) {
		return fmt.Errorf("%w: IPQuality report rendering is incomplete", ErrInvalid)
	}
	next := map[int]int{}
	for i, archive := range archives {
		digest := sha256.Sum256(archive.Content)
		if archive.Index != next[archive.Family] || archive.Family != core.IPQualityReportFamily(result.Reports[i]) ||
			len(archive.Content) == 0 || len(archive.Content) > core.MaxIPQualityArchiveBytes ||
			archive.Size != len(archive.Content) || archive.SHA256 != hex.EncodeToString(digest[:]) || archive.RenderedAt.IsZero() {
			return fmt.Errorf("%w: IPQuality archive does not match the report", ErrInvalid)
		}
		next[archive.Family]++
	}
	return nil
}

func saveIPQualityArchivesTx(ctx context.Context, tx pgx.Tx, taskID string, archives []core.IPQualityArchive) error {
	_, err := tx.CopyFrom(ctx, pgx.Identifier{"ip_quality_archives"}, []string{"task_id", "family", "ordinal", "sha256", "rendered_at", "content", "source_text"}, pgx.CopyFromSlice(len(archives), func(i int) ([]any, error) {
		a := archives[i]
		return []any{taskID, a.Family, a.Index, a.SHA256, a.RenderedAt, a.Content, a.SourceText}, nil
	}))
	return err
}

func (s *Store) GetIPQualityArchive(ctx context.Context, taskID string, family int) (core.IPQualityArchive, error) {
	return s.GetIPQualityArchiveAt(ctx, taskID, family, 0)
}

func (s *Store) GetIPQualityArchiveAt(ctx context.Context, taskID string, family, index int) (core.IPQualityArchive, error) {
	args := []any{taskID, family, index}
	where := ownerClause(ctx, "t.owner_id", &args) + agentAdministrationClause(ctx, "t.agent_id", &args)
	var archive core.IPQualityArchive
	var source []byte
	err := s.pool.QueryRow(ctx, `SELECT r.family,r.sha256,r.rendered_at,r.content,r.ordinal,COALESCE(r.source_text,''),CASE WHEN r.source_text IS NULL THEN p.result END
		FROM ip_quality_archives r JOIN ip_quality_history t ON t.id=r.task_id JOIN agents a ON a.id=t.agent_id
		LEFT JOIN ip_quality_reports p ON p.task_id=t.id
		WHERE r.task_id=$1 AND r.family=$2 AND r.ordinal=$3 AND a.revoked_at IS NULL`+where, args...).Scan(
		&archive.Family, &archive.SHA256, &archive.RenderedAt, &archive.Content, &archive.Index, &archive.SourceText, &source)
	if err == nil && len(source) > 0 {
		var result core.IPQualityResult
		if json.Unmarshal(source, &result) == nil {
			for index, report := range result.Reports {
				if core.IPQualityReportFamily(report) == family && index < len(result.ReportsText) {
					archive.SourceText = result.ReportsText[index]
					break
				}
			}
		}
	}
	archive.Size = len(archive.Content)
	return archive, mapError(err)
}

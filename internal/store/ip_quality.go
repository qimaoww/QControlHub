package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

func supportsIPQualityOptions(features []string, options *core.IPQualityOptions) bool {
	return containsFeature(features, core.AgentFeatureIPQuality) && (options == nil || containsFeature(features, core.AgentFeatureIPQualityOptions))
}

func (s *Store) checkIPQualityTaskTx(ctx context.Context, tx pgx.Tx, agentID string, features []string, options core.IPQualityOptions) error {
	if err := options.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if !supportsIPQualityOptions(features, options.NonDefault()) {
		return fmt.Errorf("%w: 请先升级 Agent，以支持 IPQuality 检测", ErrConflict)
	}
	keyID, _ := apiKeyTaskIdentity(ctx)
	var online, busy bool
	if err := tx.QueryRow(ctx, `SELECT last_seen>now()-`+agentOfflineThresholdSQL+`*interval '1 second',
		EXISTS(SELECT 1 FROM tasks WHERE agent_id=$1 AND action='ip-quality'
			AND status IN ('pending','running') AND (owner_id<>$2 OR api_key_id<>$3 OR ip_quality_options IS DISTINCT FROM $4::jsonb))
		FROM agents WHERE id=$1`, agentID,
		scopeForConfig(ctx).OwnerID, keyID, options.NonDefault()).Scan(&online, &busy); err != nil {
		return err
	}
	if !online {
		return fmt.Errorf("%w: 节点离线，请重连后再执行 IPQuality 检测", ErrConflict)
	}
	if busy {
		return fmt.Errorf("%w: 此节点已有其他账号或不同参数的 IPQuality 检测任务", ErrConflict)
	}
	return nil
}

func saveIPQualityResultTx(ctx context.Context, tx pgx.Tx, taskID string, result core.IPQualityResult, archives []core.IPQualityArchive) error {
	if err := validateIPQualityArchives(result, archives); err != nil {
		return err
	}
	// Store each printed text with its own image. Fetching N masked images
	// must not repeatedly decode N reports. Old JSONB archives remain readable.
	for i, text := range result.ReportsText {
		if strings.ContainsRune(text, 0) {
			return fmt.Errorf("%w: invalid IPQuality printed text", ErrInvalid)
		}
		archives[i].SourceText = text
	}
	result.ReportsText = nil
	content, err := json.Marshal(result)
	if err != nil {
		return err
	}
	// Valid JSON can still contain strings/numbers JSONB cannot represent.
	// Isolate those data errors so the parent transaction can fail and ACK
	// the task instead of replaying an unsavable result on every reconnect.
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	defer savepoint.Rollback(ctx)
	if _, err := savepoint.Exec(ctx, `INSERT INTO ip_quality_reports(task_id,result) VALUES($1,$2)`, taskID, content); err != nil {
		if rollbackErr := savepoint.Rollback(ctx); rollbackErr != nil {
			return rollbackErr
		}
		var pgError *pgconn.PgError
		if errors.As(err, &pgError) && (strings.HasPrefix(pgError.Code, "22") ||
			pgError.Code == "23514" && pgError.TableName == "ip_quality_reports") {
			return fmt.Errorf("%w: IPQuality report contains unsupported text, numbers, or an oversized stored representation", ErrInvalid)
		}
		return err
	}
	if err := saveIPQualityArchivesTx(ctx, savepoint, taskID, archives); err != nil {
		return err
	}
	return savepoint.Commit(ctx)
}

// ListIPQualityRecords returns the latest attempt per node on the requested
// local submission date. An empty date returns each node's latest check across
// all dates, with its last successful report if the newest check has no result.
// All access filters run in SQL, before loading report bytes.
func (s *Store) ListIPQualityRecords(ctx context.Context, date, timezone string) ([]core.IPQualityRecord, error) {
	validationDate := date
	if validationDate == "" {
		validationDate = time.Now().UTC().Format(time.DateOnly)
	}
	start, end, err := core.IPQualityDateRange(validationDate, timezone)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	args := []any{}
	dateFilter := ""
	if date != "" {
		args = append(args, start, end)
		dateFilter = " AND t.created_at>=$1 AND t.created_at<$2"
	}
	where := ownerClause(ctx, "t.owner_id", &args)
	where += agentAdministrationClause(ctx, "t.agent_id", &args)
	lastSuccessful := `CASE WHEN latest.status<>'succeeded' THEN (
			SELECT jsonb_build_object('task_id',t.id,'agent_id',t.agent_id,'status',t.status,
				'created_at',t.created_at,'started_at',t.started_at,'finished_at',t.finished_at,
				'result',previous.result - 'reports_text','archives',
				COALESCE((SELECT jsonb_agg(jsonb_build_object('family',a.family,'index',a.ordinal,
					'sha256',a.sha256,'size',octet_length(a.content),'rendered_at',a.rendered_at) ORDER BY a.family,a.ordinal)
					FROM ip_quality_archives a WHERE a.task_id=t.id),'[]'::jsonb))
			FROM ip_quality_history t JOIN ip_quality_reports previous ON previous.task_id=t.id
			WHERE t.agent_id=latest.agent_id AND t.status='succeeded'
				AND (t.created_at,t.id)<(latest.created_at,latest.id)` + dateFilter + where + `
			ORDER BY t.created_at DESC,t.id DESC LIMIT 1
		) END`
	rows, err := s.pool.Query(ctx, `SELECT latest.id,latest.agent_id,latest.status,COALESCE(latest.error,''),
		latest.created_at,latest.started_at,latest.finished_at,r.result - 'reports_text',
        COALESCE((SELECT jsonb_agg(jsonb_build_object('family',a.family,'index',a.ordinal,
            'sha256',a.sha256,'size',octet_length(a.content),'rendered_at',a.rendered_at) ORDER BY a.family,a.ordinal)
            FROM ip_quality_archives a WHERE a.task_id=latest.id),'[]'::jsonb),`+lastSuccessful+` FROM (
			SELECT DISTINCT ON (t.agent_id) t.id,t.agent_id,t.status,t.error,t.created_at,t.started_at,t.finished_at
			FROM ip_quality_history t JOIN agents a ON a.id=t.agent_id AND a.revoked_at IS NULL
			WHERE true`+dateFilter+where+`
			ORDER BY t.agent_id,t.created_at DESC,t.id DESC
		) latest LEFT JOIN ip_quality_reports r ON r.task_id=latest.id
		ORDER BY latest.created_at DESC,latest.id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := make([]core.IPQualityRecord, 0)
	for rows.Next() {
		var record core.IPQualityRecord
		var content, archives, previous []byte
		if err := rows.Scan(&record.TaskID, &record.AgentID, &record.Status, &record.Error,
			&record.CreatedAt, &record.StartedAt, &record.FinishedAt, &content, &archives, &previous); err != nil {
			return nil, err
		}
		if len(content) > 0 {
			if err := json.Unmarshal(content, &record.Result); err != nil {
				return nil, err
			}
		}
		if err := json.Unmarshal(archives, &record.Archives); err != nil {
			return nil, err
		}
		if len(previous) > 0 {
			if err := json.Unmarshal(previous, &record.LastSuccessful); err != nil {
				return nil, err
			}
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

// ListIPQualityDates lists available local submission days using the same
// account and node visibility rules as report history, without loading reports.
func (s *Store) ListIPQualityDates(ctx context.Context, timezone string) ([]string, error) {
	if _, _, err := core.IPQualityDateRange(time.Now().UTC().Format(time.DateOnly), timezone); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if timezone == "" {
		timezone = "UTC"
	}
	args := []any{timezone}
	where := ownerClause(ctx, "t.owner_id", &args)
	where += agentAdministrationClause(ctx, "t.agent_id", &args)
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT to_char(t.created_at AT TIME ZONE $1,'YYYY-MM-DD') AS date
		FROM ip_quality_history t JOIN agents a ON a.id=t.agent_id AND a.revoked_at IS NULL
		WHERE true`+where+` ORDER BY date DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	dates := make([]string, 0)
	for rows.Next() {
		var date string
		if err := rows.Scan(&date); err != nil {
			return nil, err
		}
		dates = append(dates, date)
	}
	return dates, rows.Err()
}

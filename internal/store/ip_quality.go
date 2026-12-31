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

// Authorize the node before probing its index. Apply the report-owner filter
// inside LIMIT, including for admin API keys scoped to a single owner.
func ipQualityLatest(ctx context.Context, filter string, args *[]any) string {
	return ` FROM agents a CROSS JOIN LATERAL (
		SELECT t.id,t.agent_id,t.status,t.error,t.created_at,t.started_at,t.finished_at
		FROM ip_quality_history t WHERE t.agent_id=a.id` + filter + `
		ORDER BY t.created_at DESC,t.id DESC LIMIT 1
	) latest WHERE a.revoked_at IS NULL` + agentAdministrationClause(ctx, "a.id", args)
}

func ipQualityDashboardQuery(ctx context.Context) (string, []any) {
	var args []any
	filter := ownerClause(ctx, "t.owner_id", &args)
	return `SELECT latest.id,latest.agent_id,latest.status,latest.created_at` + ipQualityLatest(ctx, filter, &args) +
		` ORDER BY latest.created_at DESC,latest.id DESC`, args
}

func (s *Store) IPQualityDashboard(ctx context.Context) ([]core.IPQualityRecord, error) {
	query, args := ipQualityDashboardQuery(ctx)
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (core.IPQualityRecord, error) {
		var record core.IPQualityRecord
		err := row.Scan(&record.TaskID, &record.AgentID, &record.Status, &record.CreatedAt)
		return record, err
	})
}

// ReadIPQualityHistory binds the validator, reports, calendar and schedules
// to one snapshot. A hit only looks at currently authorized nodes and small
// generation rows, never at historical attempts, archives or report JSON.
func (s *Store) ReadIPQualityHistory(ctx context.Context, date, timezone string, unchanged func(string) bool) (core.IPQualityHistory, error) {
	history := core.IPQualityHistory{Date: date, Timezone: timezone}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return history, err
	}
	defer tx.Rollback(ctx)
	if unchanged != nil {
		var args []any
		nodes := administrableAgentIDs(ctx, "", &args)
		owner := ownerClause(ctx, "v.owner_id", &args)
		var revision string
		err = tx.QueryRow(ctx, `SELECT COALESCE(json_agg(json_build_array(a.id,v.generation,q.enabled,q.next_run_at,q.options)
			ORDER BY a.id,v.owner_id)::text,'[]') FROM (`+nodes+`) a
			LEFT JOIN ip_quality_versions v ON v.agent_id=a.id`+owner+`
			LEFT JOIN ip_quality_schedules q ON q.agent_id=a.id`, args...).Scan(&revision)
		if err != nil {
			return history, err
		}
		if unchanged(revision) {
			return history, tx.Commit(ctx)
		}
	}
	ctx = context.WithValue(ctx, requestTransactionKey{}, tx)
	if history.Records, err = s.ListIPQualityRecords(ctx, date, timezone); err != nil {
		return history, err
	}
	if history.Dates, err = s.ListIPQualityDates(ctx, timezone); err != nil {
		return history, err
	}
	if history.Schedules, err = s.ListIPQualitySchedules(ctx); err != nil {
		return history, err
	}
	return history, tx.Commit(ctx)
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
	latest := ipQualityLatest(ctx, dateFilter+where, &args)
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
            FROM ip_quality_archives a WHERE a.task_id=latest.id),'[]'::jsonb),`+lastSuccessful+` FROM (SELECT latest.*`+latest+`) latest LEFT JOIN ip_quality_reports r ON r.task_id=latest.id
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
	nodes := administrableAgentIDs(ctx, "", &args)
	rows, err := s.pool.Query(ctx, `SELECT to_char(day,'YYYY-MM-DD') FROM (
		SELECT DISTINCT (t.created_at AT TIME ZONE $1)::date AS day
		FROM ip_quality_history t JOIN (`+nodes+`) a ON a.id=t.agent_id
		WHERE true`+where+`) days ORDER BY day DESC`, args...)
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

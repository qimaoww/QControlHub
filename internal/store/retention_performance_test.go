package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

type retentionInspectTx struct {
	pgx.Tx
	inspect func(pgx.Tx, string, ...any)
}

func (tx retentionInspectTx) Begin(ctx context.Context) (pgx.Tx, error) {
	child, err := tx.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return retentionInspectTx{child, tx.inspect}, nil
}

func (tx retentionInspectTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if tx.inspect != nil && sql != "SET LOCAL jit = off" {
		tx.inspect(tx.Tx, sql, args...)
	}
	return tx.Tx.Exec(ctx, sql, args...)
}

type retentionPlanSnapshot struct {
	Plan retentionPlanNode `json:"Plan"`
	JIT  json.RawMessage   `json:"JIT"`
}

type retentionPlanNode struct {
	NodeType         string              `json:"Node Type"`
	RelationName     string              `json:"Relation Name"`
	IndexName        string              `json:"Index Name"`
	ActualLoops      float64             `json:"Actual Loops"`
	SharedHitBlocks  float64             `json:"Shared Hit Blocks"`
	SharedReadBlocks float64             `json:"Shared Read Blocks"`
	Plans            []retentionPlanNode `json:"Plans"`
}

func walkRetentionPlan(node retentionPlanNode, visit func(retentionPlanNode) bool) bool {
	if visit(node) {
		return true
	}
	for _, child := range node.Plans {
		if walkRetentionPlan(child, visit) {
			return true
		}
	}
	return false
}

// Root Plan buffers in EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) already
// include all descendant nodes and CTEs.
func retentionPlanBlocks(plan retentionPlanSnapshot) int64 {
	return int64(plan.Plan.SharedHitBlocks + plan.Plan.SharedReadBlocks)
}

func TestRetentionOwnerDiscoveryUsesIndexSkipScans(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	now := time.Now().UTC().Truncate(time.Second)

	// Cover every table in retentionOwnersSQL, including an owner present only
	// on a soft-deleted config row and retired owners with history rows only.
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO user_panel_settings(owner_id, content, revision) VALUES ('owner_settings', '{"audit_retention_days":30}', 1)`, nil},
		{`INSERT INTO agents(id, name, owner_id, os, arch, capabilities, public_key, last_seen, enrolled_at)
			VALUES ('agt_ret_own', 'ret-own', 'owner_agent', 'linux', 'amd64', '[]', decode(repeat('11',32),'hex'), $1, $1)`, []any{now}},
		{`INSERT INTO configs(id, agent_id, name, engine, owner_id, content, version, created_at, updated_at, deleted_at)
			VALUES ('cfg_ret_softdel', NULL, 'deleted-cfg', 'mihomo', 'owner_soft_deleted_config', '{}', 1, $1, $1, $1)`, []any{now}},
		{`INSERT INTO tasks(id, agent_id, owner_id, action, engine, status, attempt, created_at, finished_at)
			SELECT 'ret-own-task-'||i, 'agt_ret_own', CASE WHEN i=1 THEN 'owner_task_only' ELSE '' END,
			       'status', 'mihomo', 'succeeded', 1, $1, $1
			FROM generate_series(1, 4000) i`, []any{now}},
		{`INSERT INTO audit_logs(owner_id, actor, action, target, detail, acted_at)
			SELECT CASE WHEN i=1 THEN 'owner_audit_only' ELSE '' END,
			       'admin', 'test', 'agt_1', '', $1
			FROM generate_series(1, 2000) i`, []any{now}},
		{`INSERT INTO ip_quality_history(id, owner_id, agent_id, status, created_at, finished_at)
			SELECT 'ret-own-ipq-'||i, CASE WHEN i=1 THEN 'owner_quality_only' ELSE '' END,
			       'agt_ret_own', 'succeeded', $1, $1
			FROM generate_series(1, 2000) i`, []any{now}},
		{`INSERT INTO network_diagnostic_sessions(id, owner_id, owner_admin, request_id, node1, node2, node_ids, document, state, deadline, created_at)
			SELECT 'ret-own-ndg-'||i, CASE WHEN i=1 THEN 'owner_diag_only' ELSE '' END, true, 'req-ret-own-'||i,
			       'agt_1', 'agt_2', ARRAY['agt_1','agt_2'], '{}'::jsonb, 'succeeded', $1, $1
			FROM generate_series(1, 4000) i`, []any{now}},
	} {
		if _, err := db.pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.pool.Exec(ctx, `VACUUM (ANALYZE) tasks, audit_logs, ip_quality_history, network_diagnostic_sessions`); err != nil {
		t.Fatal(err)
	}

	plan, err := db.accountRetentionPlan(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []retentionPolicy
	if err := json.Unmarshal(plan.policies, &decoded); err != nil {
		t.Fatal(err)
	}
	gotOwners := make([]string, 0, len(decoded))
	for _, p := range decoded {
		gotOwners = append(gotOwners, p.Owner)
	}
	slices.Sort(gotOwners)
	wantOwners := []string{
		"",
		"owner_agent",
		"owner_audit_only",
		"owner_diag_only",
		"owner_quality_only",
		"owner_settings",
		"owner_soft_deleted_config",
		"owner_task_only",
	}
	if !slices.Equal(gotOwners, wantOwners) {
		t.Fatalf("discovered owners = %v, want %v", gotOwners, wantOwners)
	}

	var raw []byte
	if err := db.pool.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+retentionOwnersSQL).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var explain []retentionPlanSnapshot
	if err := json.Unmarshal(raw, &explain); err != nil || len(explain) != 1 {
		t.Fatalf("invalid explain: %s, %v", raw, err)
	}
	for _, bigTable := range []string{"tasks", "audit_logs", "ip_quality_history", "network_diagnostic_sessions"} {
		if walkRetentionPlan(explain[0].Plan, func(n retentionPlanNode) bool {
			return n.RelationName == bigTable && strings.EqualFold(n.NodeType, "Seq Scan") && n.ActualLoops > 0
		}) {
			t.Fatalf("retentionOwnersSQL sequentially scanned %s: %s", bigTable, raw)
		}
	}
	if blocks := retentionPlanBlocks(explain[0]); blocks > 400 {
		t.Fatalf("retentionOwnersSQL read %d shared blocks (want <= 400): %s", blocks, raw)
	}
}

func TestRetentionBatchesBoundScansPrunePartitionsAndAvoidJIT(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	now := time.Date(2026, 12, 30, 19, 45, 0, 0, time.UTC)
	agent, _ := enrollTaskTestAgent(t, ctx, db)

	if err := db.ensureCoreLogPartitionsFrom(ctx, time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO core_log_batches(id, agent_id, received_at)
			SELECT 'log_'||lpad(to_hex(i),16,'0'), $1, $2::timestamptz - (((i-1)%8)*interval '1 day')
			       + CASE WHEN (i-1)%8=7 THEN -interval '2 hours' ELSE interval '0' END
			FROM generate_series(1, 400) i`, []any{agent.ID, now}},
		{`INSERT INTO core_logs(batch_id, entry_index, agent_id, engine, level, message, logged_at, received_at)
			SELECT 'log_'||lpad(to_hex(((i-1)%400)+1),16,'0'), ((i-1)/400)::smallint, $1,
			       'mihomo', 'info', 'retention test '||i,
			       $2::timestamptz - (((i-1)%8)*interval '1 day') + CASE WHEN (i-1)%8=7 THEN -interval '2 hours' ELSE interval '0' END,
			       $2::timestamptz - (((i-1)%8)*interval '1 day') + CASE WHEN (i-1)%8=7 THEN -interval '2 hours' ELSE interval '0' END
			FROM generate_series(1, 3200) i`, []any{agent.ID, now}},
		{`INSERT INTO client_connections(agent_id, bucket, engine, protocol, inbound, transport, client_ip, client_port, local_ip, local_port, first_seen, last_seen, source)
			SELECT $1, $2::timestamptz - ((i%20)*interval '1 day') - (i*interval '1 second'),
			       'mihomo', 'tcp', 'in', 'tcp', ('198.51.100.'||(i%250+1))::inet, 10000+i, '10.0.0.1'::inet, 443,
			       $2::timestamptz - ((i%20)*interval '1 day'), $2::timestamptz - ((i%20)*interval '1 day'), 'agent'
			FROM generate_series(1, 4000) i`, []any{agent.ID, now}},
		{`INSERT INTO tasks(id, agent_id, owner_id, action, engine, status, attempt, created_at, finished_at)
			SELECT 'ret-perf-task-'||i, $1, '', 'status', 'mihomo', 'succeeded', 1,
			       $2::timestamptz - ((i%20)*interval '1 day'), $2::timestamptz - ((i%20)*interval '1 day')
			FROM generate_series(1, 4000) i`, []any{agent.ID, now}},
		{`INSERT INTO network_diagnostic_sessions(id, owner_id, owner_admin, request_id, node1, node2, node_ids, document, state, deadline, created_at)
			SELECT 'ret-perf-ndg-'||i, '', true, 'req-ret-perf-'||i, $1, 'agt_peer', ARRAY[$1,'agt_peer'],
			       jsonb_build_object('id','ret-perf-ndg-'||i,'topology_probe',false), 'succeeded',
			       $2::timestamptz - ((i%20)*interval '1 day'), $2::timestamptz - ((i%20)*interval '1 day')
			FROM generate_series(1, 4000) i`, []any{agent.ID, now}},
		{`INSERT INTO dashboard_probe_pairs(id, owner_id, group_name, node1_agent_id, node1_address, node2_address, parameters)
			SELECT 'ret-perf-pair-'||i, '', 'g-'||i, $1, '192.0.2.1', '192.0.2.2', '{}'
			FROM generate_series(1, 4) i`, []any{agent.ID}},
		{`INSERT INTO dashboard_probe_samples(id, pair_id, session_id, state, sampled_at)
			SELECT 'ret-perf-dps-'||i, 'ret-perf-pair-'||((i%4)+1), 'ret-perf-ndg-'||i, 'succeeded',
			       $1::timestamptz - (i*interval '10 seconds')
			FROM generate_series(1, 4000) i`, []any{now}},
	} {
		if _, err := db.pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.pool.Exec(ctx, `VACUUM (ANALYZE) core_logs, client_connections, tasks, network_diagnostic_sessions, dashboard_probe_samples`); err != nil {
		t.Fatal(err)
	}

	// Default settings have quality=0, tools=0, config_revision=0: disabled
	// categories must execute zero SQL statements.
	plan, err := db.accountRetentionPlan(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	trace := &queryBudget{}
	cfg := db.pool.Config()
	cfg.ConnConfig.Tracer = trace
	cfg.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	measured := &Store{pool: &requestPool{pool}, cryptor: db.cryptor}
	for _, disabled := range []retentionBatchSpec{pruneQualityBatch, pruneToolsBatch, pruneConfigRevBatch} {
		trace.queries.Store(0)
		if n, err := measured.pruneAccountBatch(ctx, plan, disabled); err != nil || n != 0 || trace.queries.Load() != 0 {
			t.Fatalf("disabled retention batch executed %d queries (n=%d, err=%v)", trace.queries.Load(), n, err)
		}
	}

	// Verify active bounded plans under both custom and generic plan modes.
	trace.queries.Store(0)
	if err := measured.pruneExcessDashboardProbeSamples(ctx); err != nil || trace.queries.Load() != 1 {
		t.Fatalf("idle cap check: %d statements, want a single read: %v", trace.queries.Load(), err)
	}
	activeSettings := core.DefaultPanelSettings()
	activeSettings.CoreLogRetentionDays = 7
	activeSettings.ClientConnectionRetentionDays = 30
	activeSettings.TaskRetentionDays = 30
	activeSettings.ToolRecordRetentionDays = 30
	activePolicy := retentionFor("", activeSettings, now)
	policiesJSON, err := json.Marshal([]retentionPolicy{activePolicy})
	if err != nil {
		t.Fatal(err)
	}

	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		explainInTx := func(label, query string, args ...any) retentionPlanSnapshot {
			t.Helper()
			tx, err := db.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, "SET LOCAL jit = off; SET LOCAL plan_cache_mode = "+mode); err != nil {
				t.Fatal(err)
			}
			var raw []byte
			if err := tx.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+query, args...).Scan(&raw); err != nil {
				t.Fatalf("%s (%s): %v", label, mode, err)
			}
			var out []retentionPlanSnapshot
			if err := json.Unmarshal(raw, &out); err != nil || len(out) != 1 {
				t.Fatalf("%s (%s): decode explain: %v", label, mode, err)
			}
			return out[0]
		}

		// 1. core_logs must prune all partitions newer than maxLogsCutoff (Dec 23).
		corePlan := explainInTx("core_logs", pruneCoreLogsSQL, policiesJSON, retentionBatchSize, *activePolicy.Logs)
		if walkRetentionPlan(corePlan.Plan, func(n retentionPlanNode) bool {
			return strings.HasPrefix(n.RelationName, coreLogPartitionPrefix) &&
				n.RelationName > "core_logs_p20261223" && n.ActualLoops > 0
		}) {
			t.Fatalf("%s: core_logs retention failed to prune newer partitions: %+v", mode, corePlan.Plan)
		}

		// 2. client_connections with 0 expired rows must stay bounded via bucket index.
		connPlan := explainInTx("client_connections", pruneConnectionsSQL, policiesJSON, retentionBatchSize, *activePolicy.Connections)
		if blocks := retentionPlanBlocks(connPlan); blocks > 200 {
			t.Fatalf("%s: 0-expired client_connections read %d blocks (want <= 200)", mode, blocks)
		}

		// 3. tasks with 0 expired rows must use tasks_retention_idx and stay bounded.
		taskPlan := explainInTx("tasks", pruneTasksSQL, policiesJSON, retentionBatchSize, *activePolicy.Tasks)
		if blocks := retentionPlanBlocks(taskPlan); blocks > 200 {
			t.Fatalf("%s: 0-expired tasks read %d blocks (want <= 200)", mode, blocks)
		}
		if walkRetentionPlan(taskPlan.Plan, func(n retentionPlanNode) bool {
			return n.RelationName == "tasks" && strings.EqualFold(n.NodeType, "Seq Scan") && n.ActualLoops > 0
		}) {
			t.Fatalf("%s: 0-expired tasks performed a sequential scan", mode)
		}

		// 4. tools with 0 expired rows must seek (owner_id, created_at) via
		// network_diagnostic_archive_idx and touch only a handful of blocks.
		toolPlan := explainInTx("tools", pruneToolsSQL, policiesJSON, retentionBatchSize, *activePolicy.Tools)
		if blocks := retentionPlanBlocks(toolPlan); blocks > 50 {
			t.Fatalf("%s: 0-expired tools read %d blocks (want <= 50)", mode, blocks)
		}
		if walkRetentionPlan(toolPlan.Plan, func(n retentionPlanNode) bool {
			return n.RelationName == "network_diagnostic_sessions" && strings.EqualFold(n.NodeType, "Seq Scan") && n.ActualLoops > 0
		}) {
			t.Fatalf("%s: 0-expired tools sequentially scanned network_diagnostic_sessions", mode)
		}

		// 5. Even a generic prepared plan must skip the sample history entirely.
		probePlan := explainInTx("probe_excess", dashboardProbeExcessPairsSQL, dashboardProbeMaxRetainedSamples)
		if retentionPlanBlocks(probePlan) > 8 || walkRetentionPlan(probePlan.Plan, func(n retentionPlanNode) bool {
			return n.RelationName == "dashboard_probe_samples" || strings.EqualFold(n.NodeType, "Sort") || strings.EqualFold(n.NodeType, "Bitmap Heap Scan")
		}) {
			t.Fatalf("%s: probe excess check visited history or exceeded its budget: %+v", mode, probePlan.Plan)
		}
	}

	// Verify retention write and read paths actually disable JIT on the
	// executing transaction even when the caller forces jit_above_cost=0.
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL jit = on; SET LOCAL jit_above_cost = 0`); err != nil {
		t.Fatal(err)
	}
	reqCtx := context.WithValue(ctx, requestTransactionKey{}, tx)
	if err := db.pruneExcessDashboardProbeSamples(reqCtx); err != nil {
		t.Fatal(err)
	}
	var jitAfterRead string
	if err := tx.QueryRow(ctx, "SHOW jit").Scan(&jitAfterRead); err != nil || jitAfterRead != "on" {
		t.Fatalf("caller jit after read-only probe check = %q, want on: %v", jitAfterRead, err)
	}

	// Intercept real Exec calls inside pruneAccountBatch and execRetentionNoJIT
	// via a savepoint wrapper with outer jit=on, jit_above_cost=0.
	for _, tc := range []struct {
		name string
		run  func(context.Context) error
	}{
		{"pruneAccountBatch", func(c context.Context) error {
			_, err := db.pruneAccountBatch(c, plan, pruneConnectionsBatch)
			return err
		}},
		{"execRetentionNoJIT", func(c context.Context) error {
			_, err := db.execRetentionNoJIT(c, `SELECT 1`)
			return err
		}},
	} {
		outer, err := db.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := outer.Exec(ctx, `SET LOCAL jit = on; SET LOCAL jit_above_cost = 0`); err != nil {
			_ = outer.Rollback(ctx)
			t.Fatal(err)
		}
		inspected := 0
		wrapped := retentionInspectTx{outer, func(inner pgx.Tx, query string, args ...any) {
			inspected++
			var setting string
			if err := inner.QueryRow(ctx, "SHOW jit").Scan(&setting); err != nil || setting != "off" {
				t.Fatalf("%s: inner jit=%q, want off: %v", tc.name, setting, err)
			}
		}}
		wrappedCtx := context.WithValue(ctx, requestTransactionKey{}, wrapped)
		err = tc.run(wrappedCtx)
		_ = outer.Rollback(ctx)
		if err != nil {
			t.Fatalf("%s failed: %v", tc.name, err)
		}
		if inspected == 0 {
			t.Fatalf("%s did not execute any retention SQL", tc.name)
		}
	}
}

func TestDropLegacyCoreLogsDetachesOwnedSequenceAndRestoresReceivedIndex(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	agent, _ := enrollTaskTestAgent(t, ctx, db)

	// Recreate the exact state left by earlier v49 upgrades: partitioned
	// core_logs uses core_logs_id_seq, while core_logs_legacy_* still owns
	// core_logs_id_seq and squats on core_logs_received_idx.
	const legacyTable = "core_logs_legacy_20260101000000"
	if _, err := db.pool.Exec(ctx, `
		DROP INDEX IF EXISTS core_logs_received_idx;
		CREATE TABLE `+legacyTable+` (
			id bigint NOT NULL DEFAULT nextval('core_logs_id_seq'),
			received_at timestamptz NOT NULL
		);
		ALTER SEQUENCE core_logs_id_seq OWNED BY `+legacyTable+`.id;
		CREATE INDEX core_logs_received_idx ON `+legacyTable+`(received_at)`); err != nil {
		t.Fatal(err)
	}

	dropped, err := db.DropLegacyCoreLogs(ctx, time.Now().UTC())
	if err != nil || dropped != 1 {
		t.Fatalf("DropLegacyCoreLogs = (%d, %v), want (1, nil)", dropped, err)
	}
	var legacyExists bool
	if err := db.pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, legacyTable).Scan(&legacyExists); err != nil || legacyExists {
		t.Fatalf("legacy table survived DropLegacyCoreLogs: exists=%t err=%v", legacyExists, err)
	}
	// core_logs_received_idx must now be attached to partitioned core_logs.
	var indexedParent string
	if err := db.pool.QueryRow(ctx, `
		SELECT tbl.relname
		FROM pg_index idx
		JOIN pg_class ind ON ind.oid = idx.indexrelid
		JOIN pg_class tbl ON tbl.oid = idx.indrelid
		JOIN pg_namespace ns ON ns.oid = tbl.relnamespace
		WHERE ind.relname = 'core_logs_received_idx' AND ns.nspname = current_schema()`).Scan(&indexedParent); err != nil || indexedParent != "core_logs" {
		t.Fatalf("core_logs_received_idx parent = %q, want core_logs: %v", indexedParent, err)
	}
	// Shared sequence core_logs_id_seq must remain intact for live log uploads.
	batch := core.CoreLogBatch{
		ID: fmt.Sprintf("log_%016x", 1),
		Entries: []core.CoreLogEntry{{
			Engine: core.EngineMihomo, Level: "info", Message: "after legacy drop",
		}},
	}
	if err := db.StoreCoreLogs(ctx, agent.ID, batch); err != nil {
		t.Fatalf("StoreCoreLogs after legacy drop failed: %v", err)
	}
	var inserted int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM core_logs WHERE batch_id=$1`, batch.ID).Scan(&inserted); err != nil || inserted != 1 {
		t.Fatalf("inserted core_logs = %d, want 1: %v", inserted, err)
	}
}

func TestIPQualityRetentionUsesPartialExpressionIndexAcrossOwners(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	agent, _ := enrollTaskTestAgent(t, ctx, db)
	now := time.Date(2026, 12, 30, 19, 45, 0, 0, time.UTC)

	// Verify upgrading from schema v128 creates ip_quality_history_retention_idx.
	if _, err := db.pool.Exec(ctx, `DROP INDEX ip_quality_history_retention_idx;
		DELETE FROM qcontrolhub_schema_migrations WHERE version>=129;
		INSERT INTO qcontrolhub_schema_migrations(version) VALUES(128) ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if err := db.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var idxExists bool
	if err := db.pool.QueryRow(ctx, `SELECT to_regclass('ip_quality_history_retention_idx') IS NOT NULL`).Scan(&idxExists); err != nil || !idxExists {
		t.Fatalf("migration v128->v129 did not create ip_quality_history_retention_idx: exists=%t err=%v", idxExists, err)
	}

	// Owner "" keeps 30 days (4,000 rows aged 10..20d -> all non-expired, even
	// though all 4,000 are older than the global max cutoff of 7 days).
	// Owner "short_owner" keeps 7 days (500 rows aged 1..5d -> non-expired).
	if _, err := db.pool.Exec(ctx, `INSERT INTO ip_quality_history(id, owner_id, agent_id, status, created_at, finished_at)
		SELECT 'ipq-long-'||i, '', $1, CASE WHEN i%5=0 THEN 'failed' ELSE 'succeeded' END,
		       $2::timestamptz - ((10 + (i%10))*interval '1 day'),
		       CASE WHEN i%7=0 THEN NULL ELSE $2::timestamptz - ((10 + (i%10))*interval '1 day') END
		FROM generate_series(1, 4000) i`, agent.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO ip_quality_history(id, owner_id, agent_id, status, created_at, finished_at)
		SELECT 'ipq-short-'||i, 'short_owner', $1, 'succeeded',
		       $2::timestamptz - ((1 + (i%5))*interval '1 day'),
		       $2::timestamptz - ((1 + (i%5))*interval '1 day')
		FROM generate_series(1, 500) i`, agent.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `VACUUM (ANALYZE) ip_quality_history`); err != nil {
		t.Fatal(err)
	}

	longSettings := core.DefaultPanelSettings()
	longSettings.IPQualityRetentionDays = 30
	shortSettings := core.DefaultPanelSettings()
	shortSettings.IPQualityRetentionDays = 7
	longPolicy := retentionFor("", longSettings, now)
	shortPolicy := retentionFor("short_owner", shortSettings, now)
	policiesJSON, err := json.Marshal([]retentionPolicy{longPolicy, shortPolicy})
	if err != nil {
		t.Fatal(err)
	}

	// Global $3 = max cutoff across owners = now - 7d (shortPolicy.Quality).
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		tx, err := db.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "SET LOCAL jit = off; SET LOCAL plan_cache_mode = "+mode); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		var raw []byte
		if err := tx.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+pruneQualitySQL, policiesJSON, retentionBatchSize, *shortPolicy.Quality).Scan(&raw); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("%s: %v", mode, err)
		}
		_ = tx.Rollback(ctx)
		var out []retentionPlanSnapshot
		if err := json.Unmarshal(raw, &out); err != nil || len(out) != 1 {
			t.Fatalf("%s: decode explain: %v", mode, err)
		}
		blocks := retentionPlanBlocks(out[0])
		t.Logf("%s: 0-expired multi-owner ip_quality_history blocks=%d", mode, blocks)
		if blocks > 50 {
			t.Fatalf("%s: 0-expired ip_quality_history read %d blocks (want <= 50): %s", mode, blocks, raw)
		}
		if walkRetentionPlan(out[0].Plan, func(n retentionPlanNode) bool {
			return n.RelationName == "ip_quality_history" && strings.EqualFold(n.NodeType, "Seq Scan") && n.ActualLoops > 0
		}) {
			t.Fatalf("%s: ip_quality_history retention performed a sequential scan: %s", mode, raw)
		}
		if !walkRetentionPlan(out[0].Plan, func(n retentionPlanNode) bool {
			return n.IndexName == "ip_quality_history_retention_idx"
		}) {
			t.Fatalf("%s: ip_quality_history retention did not use ip_quality_history_retention_idx: %s", mode, raw)
		}
	}

	// Insert expired terminal rows (including NULL finished_at fallback) plus an
	// old running row that must be preserved, then verify exact pruning.
	if _, err := db.pool.Exec(ctx, `INSERT INTO ip_quality_history(id, owner_id, agent_id, status, created_at, finished_at) VALUES
		('ipq-exp-fin', '', $1, 'succeeded', $2::timestamptz - interval '40 days', $2::timestamptz - interval '35 days'),
		('ipq-exp-null', '', $1, 'failed', $2::timestamptz - interval '35 days', NULL),
		('ipq-exp-short', 'short_owner', $1, 'canceled', $2::timestamptz - interval '9 days', $2::timestamptz - interval '8 days'),
		('ipq-keep-running', '', $1, 'running', $2::timestamptz - interval '40 days', NULL)`, agent.ID, now); err != nil {
		t.Fatal(err)
	}
	tag, err := db.pool.Exec(ctx, pruneQualitySQL, policiesJSON, retentionBatchSize, *shortPolicy.Quality)
	if err != nil {
		t.Fatal(err)
	}
	if tag.RowsAffected() != 3 {
		t.Fatalf("pruned %d rows, want 3", tag.RowsAffected())
	}
	var remaining int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM ip_quality_history`).Scan(&remaining); err != nil || remaining != 4501 {
		t.Fatalf("remaining rows = %d, want 4501 (4500 fresh + 1 running): %v", remaining, err)
	}
	var runningKept bool
	if err := db.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ip_quality_history WHERE id='ipq-keep-running')`).Scan(&runningKept); err != nil || !runningKept {
		t.Fatalf("running row was unexpectedly pruned: kept=%t err=%v", runningKept, err)
	}
}

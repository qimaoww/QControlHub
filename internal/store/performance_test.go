package store

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

type queryBudget struct{ queries, batches, statements atomic.Int64 }

func (trace *queryBudget) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	trace.queries.Add(1)
	return ctx
}

func (*queryBudget) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (trace *queryBudget) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	trace.batches.Add(1)
	return ctx
}

func (trace *queryBudget) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {
	trace.statements.Add(1)
}

func (*queryBudget) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestFleetReadQueryBudgets(t *testing.T) {
	base := openPerformanceStore(t)
	ctx := WithConfigScope(context.Background(), "", true)
	if _, err := base.pool.Exec(ctx, `
		INSERT INTO agents(id,name,os,arch,capabilities,public_key,last_seen,enrolled_at)
		SELECT 'agt_fleet_'||i,'fleet','linux','amd64','[]',decode(repeat(md5(i::text),2),'hex'),now(),now()
		FROM generate_series(1,100) i;
		INSERT INTO dashboard_probe_pairs(id,owner_id,group_name,node1_agent_id,node1_address,node2_agent_id,node2_address,parameters)
		SELECT 'pair-'||i,'','group-'||i,'agt_fleet_'||i,'192.0.2.1','agt_fleet_'||(i+50),'192.0.2.2','{}'
		FROM generate_series(1,50) i`); err != nil {
		t.Fatal(err)
	}
	trace := &queryBudget{}
	config := base.pool.Config()
	config.ConnConfig.Tracer = trace
	config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	measured := &Store{pool: pool, cryptor: base.cryptor}
	nodes, err := measured.DiagnosticNodes(ctx)
	if got := trace.queries.Swap(0); err != nil || len(nodes) != 100 || got != 1 {
		t.Fatalf("diagnostic nodes=%d queries=%d: %v", len(nodes), got, err)
	}
	pairs, err := measured.ListDashboardProbePairs(ctx)
	if got := trace.queries.Swap(0); err != nil || len(pairs) != 50 || got != 3 {
		t.Fatalf("probe groups=%d queries=%d: %v", len(pairs), got, err)
	}
	for _, pair := range pairs {
		if !pair.Availability.Node1Granted || !pair.Availability.Node2Granted {
			t.Fatalf("missing endpoint in %s", pair.ID)
		}
	}
	if _, err := base.pool.Exec(ctx, `UPDATE agents SET capabilities='["mihomo"]', runtime='{"mihomo":{"installed":true,"service_status":"active","version":"1.0","core_log_status":"running"}}',
		features='["shared-core-lifecycle-v1","port-traffic-v1"]', labels='{"region_code":"JP"}',
		last_seen=CASE WHEN id='agt_fleet_1' THEN now()-interval '1 hour' ELSE now() END WHERE id LIKE 'agt_fleet_%';
		INSERT INTO agent_live_state(agent_id,metrics) SELECT id,jsonb_build_object('collected_at',now(),'network_available',true,'network_rx_bps',1500,
		'network_tx_bps',300,'cpu_cores',4,'cpu_available',true,'cpu_percent',20,'network_interfaces','[{"name":"eth0","addresses":["10.0.0.1"]}]'::jsonb)
		FROM agents WHERE id LIKE 'agt_fleet_%'`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	agents, err := measured.ListTrafficAgents(ctx, true)
	trafficTime := time.Since(start)
	if got := trace.queries.Swap(0); err != nil || len(agents) != 100 || got != 1 || trace.batches.Load() != 0 {
		t.Fatalf("traffic agents=%d queries=%d batches=%d: %v", len(agents), got, trace.batches.Load(), err)
	}
	start = time.Now()
	full, err := measured.ListAgentsWithEnrollmentCommands(ctx)
	statements := trace.statements.Swap(0)
	if err != nil || len(full) != 100 || statements != 2 || trace.batches.Swap(0) != 1 || trace.queries.Swap(0) != 0 {
		t.Fatalf("full fleet rows=%d statements=%d err=%v", len(full), statements, err)
	}
	t.Logf("100 nodes: full SQL=%d read+decode=%v, duplicate traffic directory SQL=1 read+decode=%v", statements, time.Since(start), trafficTime)
	for _, dashboard := range []bool{true, false} {
		for _, metrics := range []bool{true, false} {
			start = time.Now()
			agents, err := measured.ListAgentMonitor(ctx, dashboard, metrics)
			if got := trace.queries.Swap(0); err != nil || len(agents) != 100 || got != 1 || trace.batches.Load() != 0 {
				t.Fatalf("dashboard=%v metrics=%v agents=%d queries=%d: %v", dashboard, metrics, len(agents), got, err)
			}
			t.Logf("100 nodes: dashboard=%v metrics=%v SQL=1 read+decode=%v", dashboard, metrics, time.Since(start))
			for _, a := range agents {
				state := a.Runtime[core.EngineMihomo]
				if (a.Status == "offline") != (a.ID == "agt_fleet_1") {
					t.Fatalf("wrong presence for %s: %s", a.ID, a.Status)
				}
				if !state.Installed || state.ServiceStatus != "active" || state.Version != "" || (a.Metrics.NetworkRXBPS == 1500) != metrics || (a.Metrics.CPUCores == 4) != (metrics && !dashboard) {
					t.Fatal("monitor projection lost runtime or telemetry scope")
				}
			}
		}
	}
	err = measured.MaintainAccountData(ctx, time.Now(), false)
	if got := trace.queries.Swap(0); err != nil || got != 1 {
		t.Fatalf("idle account maintenance queries=%d: %v", got, err)
	}
	if _, err := base.pool.Exec(ctx, `INSERT INTO user_panel_settings(owner_id,content,revision)
		SELECT 'token_'||i,'{"audit_retention_days":30}',i FROM generate_series(1,100) i`); err != nil {
		t.Fatal(err)
	}
	plan, err := measured.accountRetentionPlan(ctx, time.Now())
	if got := trace.queries.Swap(0); err != nil || got != 2 || len(plan.revisions) != 101 {
		t.Fatalf("retention policy snapshot: revisions=%d SQL=%d err=%v", len(plan.revisions), got, err)
	}
	t.Log("retention: administrator and 100 saved account policies in 2 SQL statements")
}

func TestRemoteDatabaseQueryBudgets(t *testing.T) {
	base := openPerformanceStore(t)
	agentID, usages := seedPerformanceAgent(t, base, 64)
	ctx := context.Background()
	for i, name := range []string{"budget-log-a", "budget-log-b"} {
		user, _ := sharedTestUser(t, base, ctx, name)
		share := fmt.Sprintf("shr_%016x", i+1)
		if _, err := base.pool.Exec(ctx, `INSERT INTO agent_shares(id,agent_id,user_id,status,engines) VALUES($1,$2,$3,'accepted',ARRAY['mihomo','xray','sing-box','ss-rust'])`, share, agentID, user.ID); err != nil {
			t.Fatal(err)
		}
		for _, engine := range core.AllEngines() {
			if _, err := base.pool.Exec(ctx, `INSERT INTO agent_shared_instance_ownership(agent_id,engine,share_id,owner_id,config_id,config_version,updated_at) VALUES($1,$2,$3,$4,'budget',1,now())`, agentID, engine, share, user.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	trace := &queryBudget{}
	config := base.pool.Config()
	config.ConnConfig.Tracer = trace
	config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	measured := &Store{pool: pool, cryptor: base.cryptor}
	entries := make([]core.CoreLogEntry, core.MaxCoreLogBatchEntries)
	for index := range entries {
		entries[index] = core.CoreLogEntry{Engine: core.EngineMihomo, Level: "warning", Message: "budget test"}
	}
	modernAgent, modern := seedPerformanceAgent(t, base, 64)
	at := prepareTrafficSamples(t, modern)
	if err := base.UpdatePortTrafficUsage(ctx, modernAgent, modern, at); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name             string
		queries, batches int64
		run              func() error
	}{
		{"logs32", 4, 1, func() error {
			return measured.StoreCoreLogs(ctx, agentID, core.CoreLogBatch{ID: "log_0000000000000001", Entries: entries})
		}},
		// Shared rows replace the main client-connection status write with one
		// source ownership lookup; eight sources still take five round trips.
		{"shared logs32 across eight sources", 4, 1, func() error {
			shared := make([]core.CoreLogEntry, core.MaxCoreLogBatchEntries)
			for i := range shared {
				engine := core.AllEngines()[i%4]
				instance := fmt.Sprintf("shr_%016x", i/4%2+1)
				shared[i] = core.CoreLogEntry{Engine: engine, InstanceID: instance, Service: core.CoreLogService(engine, instance, "systemd"), Level: "warning", Message: "shared budget"}
			}
			return measured.StoreCoreLogs(ctx, agentID, core.CoreLogBatch{ID: "log_0000000000000003", Entries: shared})
		}},
		// Connection indexing adds a single set-based write for the whole batch,
		// regardless of the number of source tuples.
		{"connection logs32", 5, 1, func() error {
			connections := make([]core.CoreLogEntry, core.MaxCoreLogBatchEntries)
			for index := range connections {
				connections[index] = core.CoreLogEntry{Engine: core.EngineMihomo, Level: "warning", Message: fmt.Sprintf("[TCP] 8.8.8.8:%d --> example.invalid:443 using DIRECT", 10000+index)}
			}
			return measured.StoreCoreLogs(ctx, agentID, core.CoreLogBatch{ID: "log_0000000000000002", Entries: connections})
		}},
		{"traffic64", 4, 0, func() error { return measured.UpdatePortTrafficUsage(ctx, agentID, usages, time.Now()) }},
		{"steady epoch traffic64", 4, 0, func() error {
			for i := range modern {
				modern[i].CollectedAt = at.Add(time.Second)
			}
			return measured.UpdatePortTrafficUsage(ctx, modernAgent, modern, at.Add(time.Second))
		}},
		{"idle task", 1, 0, func() error { _, err := measured.ClaimTask(ctx, agentID); return err }},
		{"presence", 1, 0, func() error { _, err := measured.AgentPresenceTransitions(ctx, time.Now(), 45*time.Second); return err }},
		{"quota", 1, 0, func() error { _, err := measured.ClaimTrafficQuotaTransitions(ctx); return err }},
		{"panel agents", 0, 1, func() error { _, err := measured.ListAgentsWithEnrollmentCommands(ctx); return err }},
		{"deployed configs", 1, 0, func() error { _, err := measured.DeployedConfigs(ctx); return err }},
	} {
		t.Run(test.name, func(t *testing.T) {
			trace.queries.Store(0)
			trace.batches.Store(0)
			trace.statements.Store(0)
			if err := test.run(); err != nil {
				t.Fatal(err)
			}
			if trace.queries.Load() != test.queries || trace.batches.Load() != test.batches {
				t.Fatalf("queries/batches = %d/%d, want %d/%d", trace.queries.Load(), trace.batches.Load(), test.queries, test.batches)
			}
			// Pipelining reduces protocol round trips, never statement or
			// validation coverage: every current batch has exactly two reads/writes.
			wantStatements := int64(0)
			if test.batches > 0 {
				wantStatements = 2
			}
			if got := trace.statements.Load(); got != wantStatements {
				t.Fatalf("batched statements = %d, want %d", got, wantStatements)
			}
		})
	}
}

func TestLocalTrafficBatchStatementBudget(t *testing.T) {
	base := openPerformanceStore(t)
	agentID, usages := seedPerformanceAgent(t, base, 256)
	ctx := context.Background()
	trace := &queryBudget{}
	config := base.pool.Config()
	config.MaxConns, config.MinConns = 1, 0
	config.ConnConfig.Tracer = trace
	config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	measured := &Store{pool: pool, cryptor: base.cryptor}
	// UTC bucketing must not depend on the database session's timezone.
	if _, err := pool.Exec(ctx, `SET TIME ZONE 'America/Los_Angeles'`); err != nil {
		t.Fatal(err)
	}
	trace.queries.Store(0)
	now := time.Date(2026, 9, 6, 1, 0, 0, 0, time.UTC)
	if err := measured.UpdatePortTrafficUsage(ctx, agentID, usages, now); err != nil {
		t.Fatal(err)
	}
	if got := trace.queries.Load() + trace.statements.Load(); got != 4 {
		t.Fatalf("256 ports executed %d statements, want BEGIN/read/set-write/COMMIT", got)
	}
	daily, err := base.ListPortTrafficDailyUsage(ctx, agentID, "", now)
	if err != nil || len(daily) != 256 {
		t.Fatalf("daily rows=%d, %v", len(daily), err)
	}
	for _, item := range daily {
		if item.Day != "2026-09-06" || item.UsedBytes != 100 || item.SampleCount != 1 {
			t.Fatalf("wrong daily sample: %+v", item)
		}
	}
}

func TestLocalLatestDeploymentPlanIsBounded(t *testing.T) {
	s := seedDeploymentHistory(t)
	ctx := context.Background()
	var encoded []byte
	if err := s.pool.QueryRow(ctx, `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) `+latestDeploymentsSQL).Scan(&encoded); err != nil {
		t.Fatal(err)
	}
	type planNode struct {
		Relation string            `json:"Relation Name"`
		Index    string            `json:"Index Name"`
		Rows     float64           `json:"Actual Rows"`
		Loops    float64           `json:"Actual Loops"`
		Filtered float64           `json:"Rows Removed by Filter"`
		Plans    []json.RawMessage `json:"Plans"`
	}
	var explain []struct {
		Plan        json.RawMessage `json:"Plan"`
		ExecutionMS float64         `json:"Execution Time"`
	}
	if err := json.Unmarshal(encoded, &explain); err != nil || len(explain) != 1 {
		t.Fatalf("explain result: %v", err)
	}
	var examined float64
	examinedByRelation := map[string]float64{}
	var walk func(json.RawMessage)
	walk = func(raw json.RawMessage) {
		var node planNode
		if err := json.Unmarshal(raw, &node); err != nil {
			t.Fatal(err)
		}
		examinedByRelation[node.Relation] += (node.Rows + node.Filtered) * node.Loops
		if node.Relation == "tasks" {
			if node.Index != "tasks_latest_deployment_idx" {
				t.Errorf("unexpected task access: %s", node.Index)
			}
			examined += (node.Rows + node.Filtered) * node.Loops
		}
		for _, child := range node.Plans {
			walk(child)
		}
	}
	walk(explain[0].Plan)
	if examined != 800 {
		t.Fatalf("read %.0f task rows for 800 services; history has 200000 rows", examined)
	}
	t.Logf("200000 deployments -> %.0f task rows visited, execution %.3fms", examined, explain[0].ExecutionMS)
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO configs(id,agent_id,name,description,engine,content,version,created_at,updated_at)
		SELECT 'cfg_history_'||n,'agt_history_'||n,'fixture','','mihomo',E'mixed-port: 7890\n',1,now(),now()
		FROM generate_series(1,200) n;
		INSERT INTO config_revisions(config_id,version,agent_id,name,description,engine,content,created_at)
		SELECT id,version,agent_id,name,description,engine,content,updated_at FROM configs;
		UPDATE tasks SET config_id=replace(agent_id,'agt_history_','cfg_history_'),config_version=1
		WHERE id IN (SELECT 'tsk_history_'||n FROM generate_series(1,200) n);
		ANALYZE configs; ANALYZE config_revisions;`); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) `+deployedConfigsSQL).Scan(&encoded); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &explain); err != nil {
		t.Fatal(err)
	}
	examined = 0
	clear(examinedByRelation)
	walk(explain[0].Plan)
	for _, relation := range []string{"configs", "config_revisions"} {
		if examinedByRelation[relation] > 1000 {
			t.Errorf("%s read %.0f rows; should not rescan all 200 rows per agent", relation, examinedByRelation[relation])
		}
	}
	deployed, err := s.DeployedConfigs(ctx)
	if err != nil || len(deployed) != 200 {
		t.Fatalf("deployed configs=%d, %v", len(deployed), err)
	}
	t.Logf("joined deployed config plan visited rows=%v, execution %.3fms", examinedByRelation, explain[0].ExecutionMS)
	// A revoked node and engines no longer in capabilities remain visible in
	// the historical list, matching the previous listing contract.
	if _, err := s.pool.Exec(ctx, `UPDATE agents SET revoked_at=now() WHERE id='agt_history_1'`); err != nil {
		t.Fatal(err)
	}
	got, err := s.LatestDeployments(ctx)
	if err != nil || len(got) != 800 {
		t.Fatalf("history result=%d, %v", len(got), err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE tasks SET status='failed' WHERE agent_id='agt_history_1' AND engine='mihomo'`); err != nil {
		t.Fatal(err)
	}
	got, err = s.LatestDeployments(ctx)
	if err != nil || len(got) != 799 {
		t.Fatalf("failed deployment included: %d, %v", len(got), err)
	}
}

// Count actual PostgreSQL work in just this transaction. A constant number of
// SQL statements can still hide one history scan or extra update per log line.
func TestConnectionLogWriteBudget(t *testing.T) {
	db := openPerformanceStore(t)
	ctx := context.Background()
	agentID, _ := seedPerformanceAgent(t, db, 0)
	entries := seedNamedConnectionLogs(t, db, agentID)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	request := context.WithValue(ctx, requestTransactionKey{}, tx)
	// Deliver the same observations in distinct, valid batches. Keep both
	// sets of raw logs but write the derived windows just once.
	for i := range 2 {
		batch := core.CoreLogBatch{ID: fmt.Sprintf("log_%016x", i+1), Entries: entries}
		if err := db.StoreCoreLogs(request, agentID, batch); err != nil {
			t.Fatal(err)
		}
	}
	var scanned, inserted, updated, resolved, logs int
	if err := tx.QueryRow(ctx, `SELECT
		(SELECT seq_tup_read + idx_tup_fetch FROM pg_stat_xact_user_tables WHERE relid='tasks'::regclass),
		n_tup_ins, n_tup_upd, (SELECT count(*) FROM client_connections WHERE inbound_port=8443),
		(SELECT count(*) FROM core_logs) FROM pg_stat_xact_user_tables WHERE relid='client_connections'::regclass`).
		Scan(&scanned, &inserted, &updated, &resolved, &logs); err != nil {
		t.Fatal(err)
	}
	t.Logf("deployment reads=%d, observation inserts=%d updates=%d, resolved=%d, logs=%d", scanned, inserted, updated, resolved, logs)
	if scanned > 2*connectionDeploymentHistory || inserted != len(entries) || updated != 0 || resolved != len(entries) || logs != 2*len(entries) {
		t.Fatal("expected at most one deployment scan per batch, one insert per observation and no rewrites")
	}
}

func TestTrafficSteadyStateWriteBudget(t *testing.T) {
	db := openPerformanceStore(t)
	ctx := context.Background()
	agentID, usages := seedPerformanceAgent(t, db, 64)
	at := prepareTrafficSamples(t, usages)
	if err := db.UpdatePortTrafficUsage(ctx, agentID, usages, at); err != nil {
		t.Fatal(err)
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	request := context.WithValue(ctx, requestTransactionKey{}, tx)
	at = at.Add(time.Second)
	for i := range usages {
		usages[i].CollectedAt = at
	}
	if err := db.UpdatePortTrafficUsage(request, agentID, usages, at); err != nil {
		t.Fatal(err)
	}
	var rewrites, samples, epochs int
	if err := tx.QueryRow(ctx, `SELECT n_tup_upd,
		(SELECT count(*) FROM port_traffic_daily_usage WHERE sample_count=2 AND used_bytes=100),
		(SELECT count(*) FROM port_traffic_accounting_epochs WHERE last_collected_at=$1)
		FROM pg_stat_xact_user_tables WHERE relid='port_traffic_daily_accounting'::regclass`, at).
		Scan(&rewrites, &samples, &epochs); err != nil {
		t.Fatal(err)
	}
	if rewrites != 0 || samples != len(usages) || epochs != len(usages) {
		t.Fatalf("idle sample: redundant source ledger updates=%d, current samples=%d, current epochs=%d", rewrites, samples, epochs)
	}
}

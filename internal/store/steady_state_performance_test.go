package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestSteadyStateTelemetryAvoidsWALFsyncAndThrottlesLastSeen(t *testing.T) {
	base := openPerformanceStore(t)
	ctx := context.Background()
	agentID, usages := seedPerformanceAgent(t, base, 8)
	at := prepareTrafficSamples(t, usages)

	// Force a single pooled connection so SHOW synchronous_commit checks the exact
	// connection used by UpdateAgentMetrics and UpdatePortTrafficUsage.
	cfg := base.pool.Config()
	cfg.MaxConns, cfg.MinConns = 1, 1
	cfg.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
	trace := &queryBudget{}
	cfg.ConnConfig.Tracer = trace
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s := &Store{pool: &requestPool{pool}, cryptor: base.cryptor}

	// Ensure synchronous_commit starts on.
	var syncMode string
	if err := pool.QueryRow(ctx, `SHOW synchronous_commit`).Scan(&syncMode); err != nil {
		t.Fatal(err)
	}
	if syncMode != "on" {
		t.Fatalf("initial synchronous_commit = %q, want on", syncMode)
	}

	// Push an old last_seen and verify UpdateAgentMetrics refreshes it immediately.
	if _, err := pool.Exec(ctx, `UPDATE agents SET last_seen = now() - interval '60 seconds' WHERE id=$1`, agentID); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateAgentMetrics(ctx, agentID, core.HostMetrics{CPUAvailable: true, CPUPercent: 11}); err != nil {
		t.Fatalf("first UpdateAgentMetrics: %v", err)
	}
	if err := pool.QueryRow(ctx, `SHOW synchronous_commit`).Scan(&syncMode); err != nil {
		t.Fatal(err)
	}
	if syncMode != "on" {
		t.Fatalf("synchronous_commit leaked after UpdateAgentMetrics: %q", syncMode)
	}
	agent, err := s.GetAgent(ctx, agentID)
	if err != nil || agent.Status != "online" {
		t.Fatalf("agent after stale UpdateAgentMetrics = %+v, %v", agent, err)
	}

	// Capture WAL fsync count (PG 16+ pg_stat_io) and agents updates inside a
	// second rapid metrics push (< 4s after last_seen refresh).
	readWALFsyncs := func() int64 {
		var fsyncs int64
		if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(fsyncs), 0) FROM pg_stat_io WHERE backend_type='client backend' AND object='wal'`).Scan(&fsyncs); err != nil {
			t.Fatalf("read pg_stat_io: %v", err)
		}
		return fsyncs
	}

	// Run UpdateAgentMetrics 20 times in a row while last_seen is fresh:
	// 1. WAL fsyncs must not increase on client backend.
	// 2. agents table row must not be rewritten while last_seen is fresh.
	// 3. agent_live_state.metrics must still reflect the latest value.
	var beforeAgentUpd int64
	if err := pool.QueryRow(ctx, `SELECT n_tup_upd FROM pg_stat_user_tables WHERE relname='agents'`).Scan(&beforeAgentUpd); err != nil {
		t.Fatal(err)
	}
	beforeFsyncs := readWALFsyncs()
	for i := range 20 {
		if err := s.UpdateAgentMetrics(ctx, agentID, core.HostMetrics{CPUAvailable: true, CPUPercent: float64(20 + i)}); err != nil {
			t.Fatalf("rapid UpdateAgentMetrics %d: %v", i, err)
		}
	}
	// Traffic updates also run asynchronously when standalone.
	for i := range 5 {
		stepAt := at.Add(time.Duration(i) * time.Second)
		for j := range usages {
			usages[j].CollectedAt = stepAt
			usages[j].ReceivedBytes += 100
			usages[j].UsedBytes += 100
			usages[j].LifetimeReceivedBytes += 100
		}
		if err := s.UpdatePortTrafficUsage(ctx, agentID, usages, stepAt); err != nil {
			t.Fatalf("UpdatePortTrafficUsage %d: %v", i, err)
		}
	}
	afterFsyncs := readWALFsyncs()
	if afterFsyncs != beforeFsyncs {
		t.Fatalf("standalone telemetry triggered %d client WAL fsyncs (before=%d after=%d)", afterFsyncs-beforeFsyncs, beforeFsyncs, afterFsyncs)
	}
	if err := pool.QueryRow(ctx, `SHOW synchronous_commit`).Scan(&syncMode); err != nil {
		t.Fatal(err)
	}
	if syncMode != "on" {
		t.Fatalf("synchronous_commit leaked after telemetry writes: %q", syncMode)
	}
	// Flush pgstats by reading stats in a new transaction.
	time.Sleep(50 * time.Millisecond)
	var afterAgentUpd int64
	if err := pool.QueryRow(ctx, `SELECT n_tup_upd FROM pg_stat_user_tables WHERE relname='agents'`).Scan(&afterAgentUpd); err != nil {
		t.Fatal(err)
	}
	if afterAgentUpd != beforeAgentUpd {
		t.Fatalf("fresh UpdateAgentMetrics rewrote agents row %d times", afterAgentUpd-beforeAgentUpd)
	}
	agent, err = s.GetAgent(ctx, agentID)
	if err != nil || agent.Metrics.CPUPercent != 39 {
		t.Fatalf("latest live metrics = %+v, %v (want cpu=39)", agent.Metrics, err)
	}

	// Verify caller-managed transactions keep synchronous_commit=on unchanged.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	reqCtx := context.WithValue(ctx, requestTransactionKey{}, tx)
	stepAt := at.Add(10 * time.Second)
	for j := range usages {
		usages[j].CollectedAt = stepAt
		usages[j].ReceivedBytes += 100
		usages[j].UsedBytes += 100
		usages[j].LifetimeReceivedBytes += 100
	}
	if err := s.UpdatePortTrafficUsage(reqCtx, agentID, usages, stepAt); err != nil {
		t.Fatalf("UpdatePortTrafficUsage in caller tx: %v", err)
	}
	if err := tx.QueryRow(ctx, `SHOW synchronous_commit`).Scan(&syncMode); err != nil {
		t.Fatal(err)
	}
	if syncMode != "on" {
		t.Fatalf("caller transaction synchronous_commit mutated to %q", syncMode)
	}
	_ = tx.Rollback(ctx)

	// Verify Heartbeat with metrics merges agents update + live_state upsert into 1 SQL call
	// (plus the 1 core_log_source_states cleanup = 2 queries total when no traffic/shared).
	trace.queries.Store(0)
	trace.batches.Store(0)
	if err := s.Heartbeat(ctx, agentID, core.HeartbeatRequest{
		Version: "v2",
		Metrics: &core.HostMetrics{CPUAvailable: true, CPUPercent: 55},
	}); err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	if got := trace.queries.Load(); got != 2 {
		t.Fatalf("Heartbeat with metrics executed %d queries, want 2 (merged CTE + log source cleanup)", got)
	}
}

func TestAgentRowLockCompatibilityWithRevocationAndHotPaths(t *testing.T) {
	s := openPerformanceStore(t)
	ctx := WithConfigScope(context.Background(), "", true)

	seedDiagAgent := func(name, ip string) string {
		id := seedLiveStateAgent(t, s, name)
		if _, err := s.pool.Exec(ctx, `UPDATE agents SET features='["network-diagnostics-v1","independent-topology-ping-v1"]', last_seen=now() WHERE id=$1`, id); err != nil {
			t.Fatal(err)
		}
		if err := s.UpdateDiagnosticCapabilities(ctx, id, &core.DiagnosticCapabilities{
			Addresses: []string{ip},
			Tools:     map[string]core.DiagnosticTool{"ping": {Version: "1.0"}},
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	agentA := seedDiagAgent("lock-a", "198.51.100.1")
	agentB := seedDiagAgent("lock-b", "198.51.100.2")

	// Hold an uncommitted FOR NO KEY UPDATE on agentA (simulating last_seen heartbeat).
	hbTx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hbTx.Rollback(ctx)
	if _, err := hbTx.Exec(ctx, `UPDATE agents SET last_seen=now() WHERE id=$1`, agentA); err != nil {
		t.Fatal(err)
	}

	// Both StoreCoreLogs (FOR KEY SHARE) and CreateDiagnostic (FOR KEY SHARE + advisory lock)
	// must complete promptly without blocking behind last_seen heartbeats.
	fastCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := s.StoreCoreLogs(fastCtx, agentA, core.CoreLogBatch{
		ID:      "log_0000000000001001",
		Entries: []core.CoreLogEntry{{Engine: core.EngineMihomo, Level: "info", Message: "non-blocking upload", LoggedAt: time.Now().UTC()}},
	}); err != nil {
		t.Fatalf("StoreCoreLogs blocked on last_seen update: %v", err)
	}
	pingParams := core.DiagnosticParameters{
		Tool: "ping", Protocol: "icmp", Provider: "disable-geoip", Count: 1, IntervalMS: 200, TimeoutMS: 1000, MaxHops: 30, Size: 56, Port: 5201, Duration: 5, Streams: 1,
	}
	session, err := s.CreateDiagnostic(fastCtx, core.DiagnosticRequest{
		RequestID:  "req_lock_compat_1",
		Node1:      core.DiagnosticEndpoint{AgentID: agentA, Address: "198.51.100.1"},
		Node2:      core.DiagnosticEndpoint{AgentID: agentB, Address: "198.51.100.2"},
		Parameters: pingParams,
	})
	if err != nil {
		t.Fatalf("CreateDiagnostic blocked on last_seen update: %v", err)
	}
	_ = hbTx.Rollback(ctx)

	// Concurrency reservation via advisory lock still rejects a second overlapping diagnostic.
	if _, err := s.CreateDiagnostic(ctx, core.DiagnosticRequest{
		RequestID:  "req_lock_compat_2",
		Node1:      core.DiagnosticEndpoint{AgentID: agentA, Address: "198.51.100.1"},
		Node2:      core.DiagnosticEndpoint{AgentID: agentB, Address: "198.51.100.2"},
		Parameters: pingParams,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("overlapping CreateDiagnostic = %v, want ErrConflict", err)
	}
	_ = s.StopDiagnostic(ctx, session.ID)

	// Verify revocation (FOR UPDATE) still strictly serializes with FOR KEY SHARE readers.
	agentC := seedDiagAgent("lock-c", "198.51.100.3")
	revTx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer revTx.Rollback(ctx)
	var eid *string
	if err := revTx.QueryRow(ctx, `SELECT enrollment_id FROM agents WHERE id=$1 AND revoked_at IS NULL FOR UPDATE`, agentC).Scan(&eid); err != nil {
		t.Fatal(err)
	}
	if _, err := revTx.Exec(ctx, `UPDATE agents SET revoked_at=now() WHERE id=$1`, agentC); err != nil {
		t.Fatal(err)
	}
	uploadDone := make(chan error, 1)
	go func() {
		uploadDone <- s.StoreCoreLogs(context.Background(), agentC, core.CoreLogBatch{
			ID:      "log_0000000000001002",
			Entries: []core.CoreLogEntry{{Engine: core.EngineMihomo, Level: "info", Message: "during revoke", LoggedAt: time.Now().UTC()}},
		})
	}()
	select {
	case err := <-uploadDone:
		t.Fatalf("StoreCoreLogs did not wait for concurrent revocation FOR UPDATE: err=%v", err)
	case <-time.After(150 * time.Millisecond):
	}
	if err := revTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-uploadDone; !errors.Is(err, ErrNotFound) {
		t.Fatalf("StoreCoreLogs after revocation commit = %v, want ErrNotFound", err)
	}
}

func TestDiagnosticCommandsBatchAuthAvoidLocksAndPruneSignals(t *testing.T) {
	base := openPerformanceStore(t)
	ctx := WithConfigScope(context.Background(), "", true)
	trace := &queryBudget{}
	cfg := base.pool.Config()
	cfg.ConnConfig.Tracer = trace
	cfg.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s := &Store{pool: &requestPool{pool}, cryptor: base.cryptor}

	seedNode := func(name, ip string) string {
		id := seedLiveStateAgent(t, base, name)
		if _, err := base.pool.Exec(ctx, `UPDATE agents SET features='["network-diagnostics-v1","independent-topology-ping-v1"]', last_seen=now() WHERE id=$1`, id); err != nil {
			t.Fatal(err)
		}
		if err := base.UpdateDiagnosticCapabilities(ctx, id, &core.DiagnosticCapabilities{
			Addresses: []string{ip},
			Tools: map[string]core.DiagnosticTool{
				"ping":   {Version: "1.0"},
				"iperf3": {Version: "3.16"},
			},
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	nodeA := seedNode("diag-opt-a", "198.51.100.11")
	nodeB := seedNode("diag-opt-b", "198.51.100.12")
	nodeC := seedNode("diag-opt-c", "198.51.100.13")

	// 1. Idle AgentDiagnosticCommands must execute 1 lock-free query and 0 transactions.
	trace.queries.Store(0)
	cmds, err := s.AgentDiagnosticCommands(ctx, nodeA)
	if err != nil || len(cmds) != 0 {
		t.Fatalf("idle AgentDiagnosticCommands = %+v, %v", cmds, err)
	}
	if got := trace.queries.Load(); got != 1 {
		t.Fatalf("idle AgentDiagnosticCommands executed %d SQL statements, want 1", got)
	}

	// 2. Bidirectional 2-node ping: dispatch, renewal, and completion signal pruning.
	sigA := s.DiagnosticReady(nodeA)
	sigB := s.DiagnosticReady(nodeB)
	drain := func(ch <-chan struct{}) bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}

	pingParams := core.DiagnosticParameters{Tool: "ping", Protocol: "icmp", Provider: "disable-geoip", Count: 1, IntervalMS: 200, TimeoutMS: 1000, MaxHops: 30, Size: 56, Port: 5201, Duration: 5, Streams: 1}
	pingSession, err := s.CreateDiagnostic(ctx, core.DiagnosticRequest{
		RequestID:     "req_diag_opt_ping",
		Bidirectional: true,
		Node1:         core.DiagnosticEndpoint{AgentID: nodeA, Address: "198.51.100.11"},
		Node2:         core.DiagnosticEndpoint{AgentID: nodeB, Address: "198.51.100.12"},
		Parameters:    pingParams,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !drain(sigA) || !drain(sigB) {
		t.Fatal("CreateDiagnostic did not signal both participants")
	}

	// First dispatch transitions preparing -> running and records DispatchedHops.
	cmdsA, err := s.AgentDiagnosticCommands(ctx, nodeA)
	if err != nil || len(cmdsA) != 1 {
		t.Fatalf("initial cmdsA = %+v, %v", cmdsA, err)
	}
	cmdsB, err := s.AgentDiagnosticCommands(ctx, nodeB)
	if err != nil || len(cmdsB) != 1 {
		t.Fatalf("initial cmdsB = %+v, %v", cmdsB, err)
	}

	// Steady-state renewal when nothing changes must run lock-free in 2 queries (0 BEGIN/COMMIT/UPDATE).
	trace.queries.Store(0)
	cmdsA2, err := s.AgentDiagnosticCommands(ctx, nodeA)
	if err != nil || len(cmdsA2) != 1 {
		t.Fatalf("renewal cmdsA = %+v, %v", cmdsA2, err)
	}
	if got := trace.queries.Load(); got != 2 {
		t.Fatalf("steady-state renewal executed %d SQL statements, want 2 lock-free reads", got)
	}

	// Completing nodeA's ping while nodeB is still running must NOT spuriously signal either node.
	if err := s.CompleteDiagnosticCommand(ctx, nodeA, core.DiagnosticResult{
		ID: cmdsA[0].ID, State: "succeeded", Cleaned: true, Sequence: 1,
		Output: json.RawMessage(`{"sent":1,"received":1,"avg_ms":1.5}`),
	}); err != nil {
		t.Fatal(err)
	}
	if drain(sigA) || drain(sigB) {
		t.Fatal("completing independent ping direction spuriously signaled participants")
	}

	// Completing nodeB finishes the session; neither node should be woken up.
	if err := s.CompleteDiagnosticCommand(ctx, nodeB, core.DiagnosticResult{
		ID: cmdsB[0].ID, State: "succeeded", Cleaned: true, Sequence: 1,
		Output: json.RawMessage(`{"sent":1,"received":1,"avg_ms":1.7}`),
	}); err != nil {
		t.Fatal(err)
	}
	if drain(sigA) || drain(sigB) {
		t.Fatal("completing terminal ping session spuriously signaled participants")
	}
	gotPing, err := s.GetDiagnostic(ctx, pingSession.ID)
	if err != nil || gotPing.State != "succeeded" {
		t.Fatalf("ping session state = %q, err=%v", gotPing.State, err)
	}

	// 3. iperf3 MUST still wake client on server ready and wake server to stop on client completion.
	iperfSession, err := s.CreateDiagnostic(ctx, core.DiagnosticRequest{
		RequestID: "req_diag_opt_iperf",
		Node1:     core.DiagnosticEndpoint{AgentID: nodeA, Address: "198.51.100.11"},
		Node2:     core.DiagnosticEndpoint{AgentID: nodeB, Address: "198.51.100.12"},
		Parameters: core.DiagnosticParameters{
			Tool: "iperf3", Protocol: "tcp", Provider: "disable-geoip", Count: 1, IntervalMS: 200, TimeoutMS: 1000, MaxHops: 30, Size: 56, Port: 5201, Duration: 5, Streams: 1,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	drain(sigA)
	drain(sigB)
	serverCmds, err := s.AgentDiagnosticCommands(ctx, nodeB)
	if err != nil || len(serverCmds) != 1 || serverCmds[0].Role != "server" {
		t.Fatalf("iperf server cmds = %+v, %v", serverCmds, err)
	}
	if err := s.CompleteDiagnosticCommand(ctx, nodeB, core.DiagnosticResult{
		ID: serverCmds[0].ID, State: "ready", Sequence: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if !drain(sigA) {
		t.Fatal("iperf3 server ready did not signal client nodeA")
	}
	if drain(sigB) {
		t.Fatal("iperf3 server ready spuriously signaled server nodeB")
	}
	clientCmds, err := s.AgentDiagnosticCommands(ctx, nodeA)
	if err != nil || len(clientCmds) != 1 || clientCmds[0].Role != "client" {
		t.Fatalf("iperf client cmds = %+v, %v", clientCmds, err)
	}
	if err := s.CompleteDiagnosticCommand(ctx, nodeA, core.DiagnosticResult{
		ID: clientCmds[0].ID, State: "succeeded", Cleaned: true, Sequence: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if !drain(sigB) {
		t.Fatal("iperf3 client completion did not signal server nodeB to stop")
	}
	stopCmds, err := s.AgentDiagnosticCommands(ctx, nodeB)
	if err != nil || len(stopCmds) != 1 || stopCmds[0].Role != "stop" {
		t.Fatalf("iperf server stop cmds = %+v, %v", stopCmds, err)
	}
	if err := s.CompleteDiagnosticCommand(ctx, nodeB, core.DiagnosticResult{
		ID: stopCmds[0].ID, State: "canceled", Cleaned: true, Sequence: 2,
	}); err != nil {
		t.Fatal(err)
	}
	gotIperf, err := s.GetDiagnostic(ctx, iperfSession.ID)
	if err != nil || gotIperf.State != "succeeded" {
		t.Fatalf("iperf session state = %q, err=%v", gotIperf.State, err)
	}

	// 4. Multi-hop bidirectional ping: finishing hop on relay B unlocks its next hop and signals B.
	sigC := s.DiagnosticReady(nodeC)
	multiSession, err := s.CreateDiagnostic(ctx, core.DiagnosticRequest{
		RequestID:     "req_diag_opt_multi",
		Bidirectional: true,
		Nodes: []core.DiagnosticEndpoint{
			{AgentID: nodeA, Address: "198.51.100.11"},
			{AgentID: nodeB, Address: "198.51.100.12"},
			{AgentID: nodeC, Address: "198.51.100.13"},
		},
		Parameters: pingParams,
	})
	if err != nil {
		t.Fatal(err)
	}
	drain(sigA)
	drain(sigB)
	drain(sigC)
	relayCmds, err := s.AgentDiagnosticCommands(ctx, nodeB)
	if err != nil || len(relayCmds) != 1 {
		t.Fatalf("initial relay cmds = %+v, %v", relayCmds, err)
	}
	if err := s.CompleteDiagnosticCommand(ctx, nodeB, core.DiagnosticResult{
		ID: relayCmds[0].ID, State: "succeeded", Cleaned: true, Sequence: 1,
		Output: json.RawMessage(`{"sent":1,"received":1,"avg_ms":1.0}`),
	}); err != nil {
		t.Fatal(err)
	}
	if !drain(sigB) {
		t.Fatal("completing first hop on relay nodeB did not signal nodeB for its second hop")
	}
	relayNext, err := s.AgentDiagnosticCommands(ctx, nodeB)
	if err != nil || len(relayNext) != 1 || relayNext[0].ID == relayCmds[0].ID {
		t.Fatalf("second relay hop = %+v, %v", relayNext, err)
	}
	_ = s.StopDiagnostic(ctx, multiSession.ID)
}

func TestCoreLogBatchPrunePrunesNewerPartitions(t *testing.T) {
	s := openPerformanceStore(t)
	ctx := context.Background()
	agentID, _ := seedPerformanceAgent(t, s, 0)

	today := time.Now().UTC().Truncate(24 * time.Hour)
	oldest := today.AddDate(0, 0, -4)
	if err := s.ensureCoreLogPartitionsFrom(ctx, oldest); err != nil {
		t.Fatal(err)
	}
	for dayOffset := 0; dayOffset <= 4; dayOffset++ {
		day := oldest.AddDate(0, 0, dayOffset)
		for i := range 40 {
			id := fmt.Sprintf("log_%02d%014x", dayOffset, i)
			ts := day.Add(time.Duration(i+1) * time.Minute)
			if _, err := s.pool.Exec(ctx, `INSERT INTO core_log_batches(id,agent_id,received_at) VALUES($1,$2,$3)`, id, agentID, ts); err != nil {
				t.Fatal(err)
			}
			if _, err := s.pool.Exec(ctx, `INSERT INTO core_logs(batch_id,entry_index,agent_id,engine,level,message,logged_at,received_at) VALUES($1,0,$2,'mihomo','info','partition prune test',$3,$3)`, id, agentID, ts); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := s.pool.Exec(ctx, `VACUUM (ANALYZE) core_logs`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `VACUUM (ANALYZE) core_log_batches`); err != nil {
		t.Fatal(err)
	}

	cutoff := oldest.Add(24 * time.Hour)
	// Before dropping the oldest partition, only the oldest partition should appear
	// in the anti-join plan (the 4 newer partitions must be pruned).
	planBefore := explainJSON(t, s, coreLogBatchPruneSQL, cutoff)
	if _, loops := planNodeTypes(planBefore); loops {
		t.Fatalf("coreLogBatchPruneSQL used nested loop: %s", planSummary(planBefore))
	}
	var scannedPartitions []string
	var walk func(planNode)
	walk = func(node planNode) {
		if strings.HasPrefix(node.RelationName, "core_logs_p") {
			scannedPartitions = append(scannedPartitions, node.RelationName)
		}
		for _, child := range node.Plans {
			walk(child)
		}
	}
	walk(planBefore.Plan)
	if len(scannedPartitions) > 1 {
		t.Fatalf("coreLogBatchPruneSQL scanned %d partitions (%v), want <= 1", len(scannedPartitions), scannedPartitions)
	}

	// After dropping the expired partition, all 40 oldest batch markers retire and
	// 0 core_logs partitions are scanned.
	dropped, err := s.PruneCoreLogPartitions(ctx, cutoff)
	if err != nil || dropped == 0 {
		t.Fatalf("PruneCoreLogPartitions = %d, %v", dropped, err)
	}
	// EXPLAIN's root buffers omit referential integrity triggers. Count the
	// transaction's actual table/index scans too, including those hidden checks.
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		t.Run(mode, func(t *testing.T) {
			tx, err := s.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, `SET LOCAL jit=off; SET LOCAL plan_cache_mode=`+mode+`;
				PREPARE retire_markers(timestamptz) AS `+coreLogBatchPruneSQL); err != nil {
				t.Fatal(err)
			}
			defer tx.Exec(ctx, `DEALLOCATE retire_markers`)
			activity := func() (scans, deleted int64) {
				if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(seq_scan+COALESCE(idx_scan,0)),0),
				(SELECT n_tup_del FROM pg_stat_xact_user_tables WHERE relid='core_log_batches'::regclass)
				FROM pg_stat_xact_user_tables WHERE relid IN (SELECT inhrelid FROM pg_inherits WHERE inhparent='core_logs'::regclass)`).Scan(&scans, &deleted); err != nil {
					t.Fatal(err)
				}
				return scans, deleted
			}
			beforeScans, beforeDeleted := activity()
			var plan []retentionPlanSnapshot
			if err := tx.QueryRow(ctx, `EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON) EXECUTE retire_markers(`+quoteCoreLogTimestamp(cutoff)+`)`).Scan(&plan); err != nil {
				t.Fatal(err)
			}
			scans, deleted := activity()
			scans -= beforeScans
			deleted -= beforeDeleted
			if scans != 0 || deleted != 40 || len(plan) != 1 || retentionPlanBlocks(plan[0]) > 300 {
				t.Fatalf("retired %d markers, visited retained partitions %d times: %+v", deleted, scans, plan)
			}
		})
	}
	retired, err := s.PruneCoreLogBatches(ctx, cutoff)
	if err != nil || retired != 40 {
		t.Fatalf("PruneCoreLogBatches = %d, %v (want 40)", retired, err)
	}
}

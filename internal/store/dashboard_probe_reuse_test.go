package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

// Inspect the real lookup on its own transaction (including nested savepoints),
// rather than explaining a separate query after its local settings are gone.
type probeReusePlanTx struct {
	pgx.Tx
	inspect func(pgx.Tx, string, ...any)
}

func (tx probeReusePlanTx) Begin(ctx context.Context) (pgx.Tx, error) {
	child, err := tx.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return probeReusePlanTx{child, tx.inspect}, nil
}

func (tx probeReusePlanTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if sql == dashboardProbeReuseSQL {
		tx.inspect(tx.Tx, sql, args...)
	}
	return tx.Tx.Query(ctx, sql, args...)
}

func TestTopologyReuseOnlyScansFreshSamples(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	a, _ := enrollTaskTestAgent(t, ctx, db)
	b, _ := enrollTaskTestAgent(t, ctx, db)
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO dashboard_probe_pairs(id,owner_id,group_name,node1_agent_id,node1_address,node2_address,
			parameters,auto_enabled,auto_interval_seconds,last_session_id,last_run_at)
		SELECT 'reuse-'||i,'','reuse-'||i,$1,'192.0.2.1','192.0.2.2','{}',true,60,
			CASE WHEN i=0 THEN '' ELSE 'reuse-session-'||(23992+i) END,
			CASE WHEN i>0 THEN $2::timestamptz-interval '50 seconds' END
		FROM generate_series(0,7) i`, a.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO tasks(id,agent_id,action,engine,status,attempt,created_at,finished_at)
		SELECT 'reuse-session-'||i,NULL,'network-diagnostic','mihomo','succeeded',1,$1,$1
		FROM generate_series(1,24000) i`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO network_diagnostic_sessions(id,owner_id,owner_admin,request_id,node1,node2,node_ids,document,state,deadline)
		SELECT id,'',true,id,$1,$2,ARRAY[$1,$2],jsonb_build_object('id',id),'succeeded',$3
		FROM tasks WHERE action='network-diagnostic'`, a.ID, b.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO dashboard_probe_samples(id,pair_id,session_id,state,sampled_at)
		SELECT 'reuse-sample-'||i,'reuse-'||(i%8),'reuse-session-'||i,'succeeded',
			$1::timestamptz-CASE WHEN i>23984 THEN interval '45 seconds' ELSE interval '1 day' END
		FROM generate_series(1,24000) i;
		`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `ANALYZE dashboard_probe_pairs; ANALYZE dashboard_probe_samples;
		ANALYZE network_diagnostic_sessions`); err != nil {
		t.Fatal(err)
	}

	// Exercise both a value-specific plan and the generic plan used after a
	// pooled connection has executed its cached statement several times.
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `PREPARE topology_reuse_plan(text,text,text,timestamptz,text[],integer,integer) AS `+dashboardProbeReuseSQL); err != nil {
		t.Fatal(err)
	}
	defer tx.Exec(context.Background(), `DEALLOCATE topology_reuse_plan`)
	var explain string
	if err := tx.QueryRow(ctx, `SELECT format(
		'EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON) EXECUTE topology_reuse_plan(%L,%L,%L,%L,%L,30,5)',
		''::text,'reuse-0'::text,''::text,$1::timestamptz,ARRAY[$2::text])`, now, a.ID).Scan(&explain); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		if _, err := tx.Exec(ctx, "SET LOCAL plan_cache_mode="+mode); err != nil {
			t.Fatal(err)
		}
		var raw []byte
		if err := tx.QueryRow(ctx, explain).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var plan []planSnapshot
		if err := json.Unmarshal(raw, &plan); err != nil || len(plan) != 1 {
			t.Fatalf("invalid plan: %s, %v", raw, err)
		}
		// Parent counts include child work. Allow twice the roughly 75
		// root blocks needed for seven sources and fourteen session reads.
		root := plan[0].Plan
		blocks := root.SharedHitBlocks + root.SharedReadBlocks
		t.Logf("%s root shared blocks: %.0f", mode, blocks)
		if blocks > 160 || root.TempWrittenBlocks != 0 {
			t.Fatalf("reuse walked retained history in %s: %s", mode, raw)
		}
	}

	rows, err := tx.Query(ctx, dashboardProbeReuseSQL, "", "reuse-0", "", now, []string{a.ID}, 30, 5)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
	}
	if rows.Err() != nil || count != 14 {
		t.Fatalf("fresh samples within the source cadence: got %d, err %v", count, rows.Err())
	}
}

func TestTopologyReuseDoesNotCompileUnderAgentLocks(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// Even a tiny fixture must exercise the high estimated cost failure mode.
	if _, err := tx.Exec(ctx, `SET LOCAL jit = on; SET LOCAL jit_above_cost = 0`); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		if _, err := tx.Exec(ctx, "SET LOCAL plan_cache_mode="+mode); err != nil {
			t.Fatal(err)
		}
		inspected := false
		probe := probeReusePlanTx{tx, func(reader pgx.Tx, query string, args ...any) {
			inspected = true
			var setting string
			if err := reader.QueryRow(ctx, "SHOW jit").Scan(&setting); err != nil || setting != "off" {
				t.Fatalf("%s: lookup jit=%q: %v", mode, setting, err)
			}
			var plan []struct{ JIT json.RawMessage }
			if err := reader.QueryRow(ctx, "EXPLAIN (ANALYZE, FORMAT JSON) "+query, args...).Scan(&plan); err != nil {
				t.Fatal(err)
			}
			if len(plan) != 1 || len(plan[0].JIT) != 0 {
				t.Fatalf("%s: unexpected JIT under agent locks: %s", mode, plan)
			}
		}}
		session := core.DiagnosticSession{CreatedAt: time.Now().UTC()}
		if err := reuseDashboardProbeHops(ctx, probe, &session, "pair", "", []string{"agent"}); err != nil {
			t.Fatal(err)
		}
		var jit string
		if err := tx.QueryRow(ctx, "SHOW jit").Scan(&jit); err != nil || !inspected || jit != "on" {
			t.Fatalf("%s: inspected=%t, caller jit=%q: %v", mode, inspected, jit, err)
		}
	}
}

func TestTopologyReusesRecentABWhileOnlyBCExecutes(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	var points []core.DiagnosticEndpoint
	for i := range 3 {
		a, _ := enrollTaskTestAgent(t, ctx, db)
		address := fmt.Sprintf("192.0.2.%d", i+1)
		features := append(a.Features, core.AgentFeatureNetworkDiagnostics)
		if i > 0 {
			features = append(features, core.AgentFeatureIndependentTopologyPing)
		}
		if err := db.Heartbeat(ctx, a.ID, core.HeartbeatRequest{Features: features}); err != nil {
			t.Fatal(err)
		}
		caps := core.DiagnosticCapabilities{
			Addresses: []string{address}, Tools: map[string]core.DiagnosticTool{"ping": {Version: "ICMP"}},
		}
		if err := db.UpdateDiagnosticCapabilities(ctx, a.ID, &caps); err != nil {
			t.Fatal(err)
		}
		points = append(points, core.DiagnosticEndpoint{AgentID: a.ID, Address: address})
	}
	params := core.DiagnosticParameters{
		Tool: "ping", Protocol: "icmp", Count: 3, IntervalMS: 200, TimeoutMS: 1000,
		Size: 56, MaxHops: 16, Port: 5201, Duration: 2, Streams: 1, Provider: "disable-geoip",
	}
	ab, err := db.CreateDashboardProbePair(ctx, core.DashboardProbePairRequest{
		GroupName: "A-B", Nodes: points[:2], Bidirectional: true, Parameters: params,
		AutoEnabled: true, AutoIntervalSeconds: 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	ab, err = db.RunDashboardProbePair(ctx, ab.ID)
	if err != nil {
		t.Fatal(err)
	}
	receipt := json.RawMessage(`{"sent":3,"received":3,"loss_percent":0,"avg_ms":14,"reached":true}`)
	for _, point := range points[:2] {
		commands, err := db.AgentDiagnosticCommands(ctx, point.AgentID)
		if err != nil || len(commands) != 1 || commands[0].IndependentTopologyPing {
			t.Fatalf("mixed-version A-B started on wrong execution lane: %+v, %v", commands, err)
		}
		if err = db.CompleteDiagnosticCommand(ctx, point.AgentID, core.DiagnosticResult{
			ID: commands[0].ID, State: "succeeded", Cleaned: true, Output: receipt,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Use A-B beyond the short cache window, but still within its cadence.
	source, err := db.GetDiagnostic(ctx, ab.LastSessionID)
	if err != nil {
		t.Fatal(err)
	}
	physicalTime := time.Now().UTC().Add(-45 * time.Second).Truncate(time.Microsecond)
	for id, result := range source.Results {
		result.At = physicalTime
		source.Results[id] = result
	}
	if _, err = db.pool.Exec(ctx, "UPDATE network_diagnostic_sessions SET document=$2 WHERE id=$1", source.ID, source); err != nil {
		t.Fatal(err)
	}
	if _, err = db.pool.Exec(ctx, "UPDATE dashboard_probe_samples SET sampled_at=$2 WHERE session_id=$1", source.ID, physicalTime); err != nil {
		t.Fatal(err)
	}

	// A foreground diagnostic on B must not stall the independent B-C probes.
	foreground, err := db.CreateDiagnostic(ctx, core.DiagnosticRequest{
		RequestID: "foreground-B", TargetMode: "ip", Node1: points[1],
		Node2: core.DiagnosticEndpoint{Address: "198.51.100.1"}, Parameters: params,
	})
	if err != nil {
		t.Fatal(err)
	}
	abc, err := db.CreateDashboardProbePair(ctx, core.DashboardProbePairRequest{
		GroupName: "A-B-C", Nodes: points, Bidirectional: true, Parameters: params,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, point := range points {
		consumeProbeSignal(db, point)
	}
	abc, err = db.RunDashboardProbePair(ctx, abc.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i, point := range points {
		if got := consumeProbeSignal(db, point); got != (i > 0) {
			t.Fatalf("partial reuse: wake for node %d = %t, want only B and C", i, got)
		}
	}
	abcSession, err := db.GetDiagnostic(ctx, abc.LastSessionID)
	if err != nil || !abcSession.IndependentTopologyPing || !slices.Equal(abcSession.ReservedAgents, []string{points[1].AgentID, points[2].AgentID}) {
		t.Fatalf("expected only B and C to hold independent capacity: %+v, %v", abcSession, err)
	}
	for _, suffix := range []string{"-f0", "-r0"} {
		if r := abcSession.Results[abcSession.ID+suffix]; r.State != "succeeded" || !r.At.Equal(physicalTime) {
			t.Fatalf("A-B result was not reused with its original timestamp: %+v", r)
		}
	}
	if other, err := db.AgentDiagnosticCommands(ctx, points[0].AgentID); err != nil || len(other) != 0 {
		t.Fatalf("unexpected duplicate A-B traffic on A: %+v, %v", other, err)
	}

	for i := 1; i < core.MaxConcurrentTopologyPings; i++ {
		another, err := db.CreateDashboardProbePair(ctx, core.DashboardProbePairRequest{
			GroupName: fmt.Sprintf("B-out-%d", i), TargetMode: "ip", Node1: points[1],
			Node2: core.DiagnosticEndpoint{Address: fmt.Sprintf("198.51.100.%d", 10+i)}, Parameters: params,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.RunDashboardProbePair(ctx, another.ID); err != nil {
			t.Fatal(err)
		}
	}
	extra, err := db.CreateDashboardProbePair(ctx, core.DashboardProbePairRequest{
		GroupName: "B overflow", TargetMode: "ip", Node1: points[1],
		Node2: core.DiagnosticEndpoint{Address: "198.51.100.19"}, Parameters: params,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.RunDashboardProbePair(ctx, extra.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected bounded topology capacity, got %v", err)
	}
	commands, err := db.AgentDiagnosticCommands(ctx, points[1].AgentID)
	if err != nil || len(commands) != core.MaxConcurrentTopologyPings+1 {
		t.Fatalf("foreground and topology should dispatch together: %+v, %v", commands, err)
	}
	for _, c := range commands {
		switch c.SessionID {
		case foreground.ID:
			if c.IndependentTopologyPing {
				t.Fatalf("foreground incorrectly flagged as topology: %+v", c)
			}
		case abcSession.ID:
			if c.Target.AgentID != points[2].AgentID || !c.IndependentTopologyPing {
				t.Fatalf("B should only dispatch B-C for the chain: %+v", c)
			}
		}
	}
	if _, err = db.StopDashboardProbePair(ctx, abc.ID); err != nil {
		t.Fatal(err)
	}
	activeForeground, err := db.GetDiagnostic(ctx, foreground.ID)
	if err != nil || activeForeground.State != "running" {
		t.Fatalf("stopping a topology group disturbed the foreground: %+v, %v", activeForeground, err)
	}
}

func consumeProbeSignal(db *Store, point core.DiagnosticEndpoint) bool {
	select {
	case <-db.DiagnosticReady(point.AgentID):
		return true
	default:
		return false
	}
}

func TestTopologyReuseNeedsNewEvidenceAfterFailure(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	points := topologyTestEndpoints(t, ctx, db, 2)
	start := func(name string) core.DashboardProbePair {
		t.Helper()
		pair, err := db.CreateDashboardProbePair(ctx, core.DashboardProbePairRequest{GroupName: name, Nodes: points})
		if err != nil {
			t.Fatal(err)
		}
		pair, err = db.RunDashboardProbePair(ctx, pair.ID)
		if err != nil {
			t.Fatal(err)
		}
		return pair
	}
	finish := func(pair core.DashboardProbePair, result core.DiagnosticResult) {
		t.Helper()
		cmds, err := db.AgentDiagnosticCommands(ctx, points[0].AgentID)
		if err != nil || len(cmds) != 1 || cmds[0].SessionID != pair.LastSessionID {
			t.Fatalf("expected fresh physical measurement: %+v, %v", cmds, err)
		}
		result.ID, result.Cleaned = cmds[0].ID, true
		if err := db.CompleteDiagnosticCommand(ctx, points[0].AgentID, result); err != nil {
			t.Fatal(err)
		}
	}
	success := core.DiagnosticResult{State: "succeeded", Output: json.RawMessage(`{"sent":5,"received":5,"avg_ms":14}`)}
	source := start("source")
	if !consumeProbeSignal(db, points[0]) || consumeProbeSignal(db, points[1]) {
		t.Fatal("one-way probe must wake only its source")
	}
	finish(source, success)
	for _, point := range points {
		consumeProbeSignal(db, point)
	}
	second := start("consumer")
	if second.Latest == nil || !second.Latest.Forward.Reached {
		t.Fatalf("expected first run to reuse fresh evidence: %+v", second.Latest)
	}
	if consumeProbeSignal(db, points[0]) || consumeProbeSignal(db, points[1]) {
		t.Fatal("fully reused manual probe woke an agent")
	}
	scheduled, err := db.CreateDashboardProbePair(ctx, core.DashboardProbePairRequest{
		GroupName: "scheduled", Nodes: points, AutoEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE dashboard_probe_pairs SET next_run_at=NULL WHERE id=$1`, scheduled.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.RunDueDashboardProbes(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	scheduled, err = db.GetDashboardProbePair(ctx, scheduled.ID)
	if err != nil || scheduled.Latest == nil || !scheduled.Latest.Forward.Reached || consumeProbeSignal(db, points[0]) || consumeProbeSignal(db, points[1]) {
		t.Fatalf("scheduled reuse should record a sample without waking either agent: %+v, %v", scheduled.Latest, err)
	}
	second, err = db.RunDashboardProbePair(ctx, second.ID)
	if err != nil {
		t.Fatal(err)
	}
	finish(second, core.DiagnosticResult{State: "failed", Error: "socket unavailable"})
	third := start("newer failure")
	if third.Latest != nil {
		t.Fatalf("older success masked a newer failure: %+v", third.Latest)
	}
	finish(third, success)
	if recovered := start("recovered"); recovered.Latest == nil || !recovered.Latest.Forward.Reached {
		t.Fatalf("new physical success failed to restore reuse: %+v", recovered.Latest)
	}

	// The failed command is still the newest physical attempt even though
	// an interrupted run must not publish a sample of its own.
	third, err = db.RunDashboardProbePair(ctx, third.ID)
	if err != nil {
		t.Fatal(err)
	}
	finish(third, core.DiagnosticResult{State: "failed", Error: core.DiagnosticRestartError})
	interrupted, err := db.GetDashboardProbePair(ctx, third.ID)
	if err != nil || len(interrupted.History) != 1 || interrupted.Latest == nil || interrupted.Latest.SessionID == third.LastSessionID {
		t.Fatalf("restart became a sample: %+v, %v", interrupted.History, err)
	}
	fresh := start("after restart")
	if fresh.Latest != nil {
		t.Fatal("reused stale success after an interrupted physical attempt")
	}
	finish(fresh, success)
}

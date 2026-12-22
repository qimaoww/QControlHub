package store

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func stressCreateUser(t *testing.T, ctx context.Context, db *Store, name string) core.User {
	t.Helper()
	adminCtx := WithConfigScope(ctx, "", true)
	u, err := db.CreateUser(adminCtx, core.UserRequest{
		Username: name, Role: core.RoleUser, Permissions: core.GrantablePermissions(),
	}, "test-only-hash")
	if err != nil {
		t.Fatalf("create user %s: %v", name, err)
	}
	return u
}

func stressEnrollAgent(t *testing.T, ctx context.Context, db *Store, ownerID, name string) core.Agent {
	t.Helper()
	ownerCtx := WithConfigScope(ctx, ownerID, false)
	agent, _ := enrollTaskTestAgent(t, ownerCtx, db)
	if _, err := db.pool.Exec(ctx, `UPDATE agents SET name=$2 WHERE id=$1`, agent.ID, name); err != nil {
		t.Fatalf("rename agent %s: %v", agent.ID, err)
	}
	agent.Name = name
	return agent
}

// TestStressProbeGroupsSchedulingAndFairness exercises S2:
// - 24 probe groups x 10 endpoints (240 endpoints) sustained scheduling
// - >32 groups (48 groups across multiple owners) fairness & timeout recovery
func TestStressProbeGroupsSchedulingAndFairness(t *testing.T) {
	if os.Getenv("QCH_TEST_PRESSURE") != "1" {
		t.Skip("set QCH_TEST_PRESSURE=1 to run S2 probe scheduling stress test")
	}
	db, ctx, _ := isolatedConfigScopeStore(t)
	now := time.Now().UTC().Truncate(time.Second)

	// Part A: 24 groups x 10 endpoints (240 endpoints).
	const groupCount24 = 24
	const endpointsPerGroup = 10
	nodes := make([]core.Agent, endpointsPerGroup)
	owner := stressCreateUser(t, ctx, db, "s2-main")
	ownerCtx := WithConfigScope(ctx, owner.ID, false)
	for i := range nodes {
		a := stressEnrollAgent(t, ctx, db, owner.ID, fmt.Sprintf("s2-n%02d", i))
		caps := core.DiagnosticCapabilities{
			Addresses: []string{fmt.Sprintf("198.51.100.%d", i+1)},
			Tools:     map[string]core.DiagnosticTool{"ping": {Version: "ICMP"}},
			Providers: map[string]string{"disable-geoip": ""},
		}
		if err := db.Heartbeat(ctx, a.ID, core.HeartbeatRequest{
			Features:    []string{core.AgentFeatureNetworkDiagnostics},
			Diagnostics: &caps,
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpdateDiagnosticCapabilities(ctx, a.ID, &caps); err != nil {
			t.Fatal(err)
		}
		nodes[i] = a
	}
	params := core.DiagnosticParameters{
		Tool: "ping", Protocol: "icmp", Provider: "disable-geoip",
		Count: 2, IntervalMS: 200, TimeoutMS: 200, MaxHops: 4, Size: 64, Port: 5201, Duration: 2, Streams: 1,
	}
	pairs24 := make([]string, 0, groupCount24)
	for g := range groupCount24 {
		chainNodes := make([]core.DiagnosticEndpoint, endpointsPerGroup)
		for i := range endpointsPerGroup {
			idx := (g + i) % endpointsPerGroup
			chainNodes[i] = core.DiagnosticEndpoint{AgentID: nodes[idx].ID, Address: fmt.Sprintf("198.51.100.%d", idx+1)}
		}
		pair, err := db.CreateDashboardProbePair(ownerCtx, core.DashboardProbePairRequest{
			Name:                fmt.Sprintf("s2-group-%02d", g),
			GroupName:           fmt.Sprintf("s2-group-%02d", g),
			Nodes:               chainNodes,
			Parameters:          params,
			AutoEnabled:         true,
			AutoIntervalSeconds: 60,
		})
		if err != nil {
			t.Fatalf("create 24x10 pair %d: %v", g, err)
		}
		pairs24 = append(pairs24, pair.ID)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE dashboard_probe_pairs SET last_run_at=NULL, next_run_at=$1 WHERE id=ANY($2)`, now.Add(-time.Minute), pairs24); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := db.RunDueDashboardProbes(ctx, now); err != nil {
		t.Fatalf("RunDueDashboardProbes 24x10 tick 1: %v", err)
	}
	var startedCount, duplicateCount int
	if err := db.pool.QueryRow(ctx, `
		SELECT count(*) FROM dashboard_probe_pairs p
		JOIN network_diagnostic_sessions s ON s.id = p.last_session_id
		WHERE p.id=ANY($1)`, pairs24).Scan(&startedCount); err != nil {
		t.Fatal(err)
	}
	if err := db.pool.QueryRow(ctx, `
		SELECT count(*) FROM (
			SELECT p.id FROM dashboard_probe_pairs p
			JOIN network_diagnostic_sessions s ON s.id = p.last_session_id
			WHERE p.id=ANY($1) AND s.state IN ('preparing','running','stopping')
			GROUP BY p.id HAVING count(*) > 1
		) d`, pairs24).Scan(&duplicateCount); err != nil {
		t.Fatal(err)
	}
	if duplicateCount != 0 {
		t.Fatalf("duplicate active probe claims detected: %d", duplicateCount)
	}
	listStarted := time.Now()
	listed, err := db.ListDashboardProbePairs(ownerCtx)
	if err != nil || len(listed) != groupCount24 {
		t.Fatalf("ListDashboardProbePairs len=%d err=%v", len(listed), err)
	}
	payloadBytes, _ := json.Marshal(listed)
	outsider := stressCreateUser(t, ctx, db, "s2-other")
	outsiderPairs, err := db.ListDashboardProbePairs(WithConfigScope(ctx, outsider.ID, false))
	if err != nil || len(outsiderPairs) != 0 {
		t.Fatalf("outsider saw probe groups: len=%d err=%v", len(outsiderPairs), err)
	}
	if _, err := db.pool.Exec(ctx, `
		UPDATE network_diagnostic_sessions SET deadline=$1
		WHERE id IN (SELECT last_session_id FROM dashboard_probe_pairs WHERE id=ANY($2) AND last_session_id<>'')`, now.Add(-time.Minute), pairs24); err != nil {
		t.Fatal(err)
	}
	if err := db.expireStaleDashboardProbeSessions(ctx, now.Add(time.Minute)); err != nil {
		t.Fatalf("expireStaleDashboardProbeSessions: %v", err)
	}
	var stillActive int
	if err := db.pool.QueryRow(ctx, `
		SELECT count(*) FROM dashboard_probe_pairs p
		JOIN network_diagnostic_sessions s ON s.id = p.last_session_id
		WHERE p.id=ANY($1) AND s.state IN ('preparing','running','stopping')`, pairs24).Scan(&stillActive); err != nil {
		t.Fatal(err)
	}
	if stillActive != 0 {
		t.Fatalf("timeout recovery left %d active sessions", stillActive)
	}
	t.Logf("S2 24x10: pairs=%d endpoints=%d tick1_started=%d duplicates=%d tick1_elapsed=%s list_elapsed=%s payload=%dB timeout_left=%d",
		groupCount24, groupCount24*endpointsPerGroup, startedCount, duplicateCount, time.Since(started), time.Since(listStarted), len(payloadBytes), stillActive)

	// Part B: 48 groups (>32) across 12 owners fairness across rounds.
	const ownersCount = 12
	const groupsPerOwner = 4
	pairs48 := make([]string, 0, ownersCount*groupsPerOwner)
	ownerByPair := map[string]string{}
	for o := range ownersCount {
		u := stressCreateUser(t, ctx, db, fmt.Sprintf("s2-fair-%02d", o))
		uctx := WithConfigScope(ctx, u.ID, false)
		a := stressEnrollAgent(t, ctx, db, u.ID, fmt.Sprintf("s2-fa-%02d", o))
		b := stressEnrollAgent(t, ctx, db, u.ID, fmt.Sprintf("s2-fb-%02d", o))
		for _, ag := range []struct {
			a  core.Agent
			ip string
		}{{a, "198.51.101.1"}, {b, "198.51.101.2"}} {
			caps := core.DiagnosticCapabilities{
				Addresses: []string{ag.ip},
				Tools:     map[string]core.DiagnosticTool{"ping": {Version: "ICMP"}},
				Providers: map[string]string{"disable-geoip": ""},
			}
			if err := db.Heartbeat(ctx, ag.a.ID, core.HeartbeatRequest{Features: []string{core.AgentFeatureNetworkDiagnostics}, Diagnostics: &caps}); err != nil {
				t.Fatal(err)
			}
			if err := db.UpdateDiagnosticCapabilities(ctx, ag.a.ID, &caps); err != nil {
				t.Fatal(err)
			}
		}
		for g := range groupsPerOwner {
			pair, err := db.CreateDashboardProbePair(uctx, core.DashboardProbePairRequest{
				Name:                fmt.Sprintf("fair-%02d-%d", o, g),
				GroupName:           fmt.Sprintf("fair-grp-%02d-%d", o, g),
				Nodes:               []core.DiagnosticEndpoint{{AgentID: a.ID, Address: "198.51.101.1"}, {AgentID: b.ID, Address: "198.51.101.2"}},
				Parameters:          params,
				AutoEnabled:         true,
				AutoIntervalSeconds: 60,
			})
			if err != nil {
				t.Fatalf("create fair pair %d/%d: %v", o, g, err)
			}
			pairs48 = append(pairs48, pair.ID)
			ownerByPair[pair.ID] = u.ID
		}
	}
	if _, err := db.pool.Exec(ctx, `UPDATE dashboard_probe_pairs SET last_run_at=NULL, next_run_at=$1 WHERE id=ANY($2)`, now.Add(-time.Minute), pairs48); err != nil {
		t.Fatal(err)
	}
	seenPairs := map[string]bool{}
	seenOwners := map[string]int{}
	for round := 1; round <= 4; round++ {
		tickNow := now.Add(time.Duration(round*5) * time.Second)
		if err := db.RunDueDashboardProbes(ctx, tickNow); err != nil {
			t.Fatalf("fairness round %d: %v", round, err)
		}
		rows, err := db.pool.Query(ctx, `
			SELECT DISTINCT p.id FROM dashboard_probe_pairs p
			JOIN network_diagnostic_sessions s ON s.id = p.last_session_id
			WHERE p.id=ANY($1)`, pairs48)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var pid string
			if err := rows.Scan(&pid); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			if !seenPairs[pid] {
				seenPairs[pid] = true
				seenOwners[ownerByPair[pid]]++
			}
		}
		rows.Close()
		if _, err := db.pool.Exec(ctx, `
			UPDATE network_diagnostic_sessions SET state='succeeded'
			WHERE id IN (SELECT last_session_id FROM dashboard_probe_pairs WHERE id=ANY($1) AND last_session_id<>'')
			AND state IN ('preparing','running','stopping')`, pairs48); err != nil {
			t.Fatal(err)
		}
		if round == 1 && len(seenOwners) < ownersCount {
			t.Fatalf("round 1 starved owners: %d/%d served (total started=%d)", len(seenOwners), ownersCount, len(seenPairs))
		}
	}
	if len(seenPairs) != len(pairs48) {
		t.Fatalf("48-group fairness did not cover all groups in 4 rounds: %d/%d", len(seenPairs), len(pairs48))
	}
	t.Logf("S2 >32 fairness: groups=%d owners=%d served_in_4_rounds=%d owners_round1=%d", len(pairs48), ownersCount, len(seenPairs), len(seenOwners))
}

// TestStress365DayArchivalAndMonthlyReconciliation exercises S4:
//   - 365-day retention cleanup across accounts with interruption/resume,
//     cross-account isolation, and concurrent metric sampling
//   - 3,226 / 3,300 / 5,000 policies x 31 days (>100k rows) exact monthly reconciliation
func TestStress365DayArchivalAndMonthlyReconciliation(t *testing.T) {
	if os.Getenv("QCH_TEST_PRESSURE") != "1" {
		t.Skip("set QCH_TEST_PRESSURE=1 to run S4 archival and monthly reconciliation stress test")
	}
	db, ctx, dbURL := isolatedConfigScopeStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	adminCtx := WithConfigScope(ctx, "", true)
	ownerA := stressCreateUser(t, ctx, db, "s4-alice")
	ownerB := stressCreateUser(t, ctx, db, "s4-bob")
	ctxA := WithConfigScope(ctx, ownerA.ID, false)
	ctxB := WithConfigScope(ctx, ownerB.ID, false)
	agentA := stressEnrollAgent(t, ctx, db, ownerA.ID, "s4-node-a")
	agentB := stressEnrollAgent(t, ctx, db, ownerB.ID, "s4-node-b")

	// Update agent metrics so concurrent RecordAgentMetricSamples has real rows.
	if err := db.UpdateAgentMetrics(ctx, agentA.ID, core.HostMetrics{CPUAvailable: true, CPUPercent: 42}); err != nil {
		t.Fatal(err)
	}

	seedStarted := time.Now()
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO network_diagnostic_sessions(id, owner_id, owner_admin, request_id, node1, node2, node_ids, document, state, deadline, created_at)
		SELECT 'ndg_s4a_'||lpad(to_hex(d),6,'0'), $1, false, 'req_s4a_'||d, $2, '198.51.100.1', ARRAY[$2], '{"request":{"target_mode":"ip","parameters":{"tool":"ping"}},"results":{}}'::jsonb, 'succeeded',
		       $3::timestamptz - make_interval(days => d) + interval '1 minute', $3::timestamptz - make_interval(days => d)
		FROM generate_series(0, 364) d`, ownerA.ID, agentA.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO network_diagnostic_sessions(id, owner_id, owner_admin, request_id, node1, node2, node_ids, document, state, deadline, created_at)
		SELECT 'ndg_s4b_'||lpad(to_hex(d),6,'0'), $1, false, 'req_s4b_'||d, $2, '198.51.100.2', ARRAY[$2], '{"request":{"target_mode":"ip","parameters":{"tool":"ping"}},"results":{}}'::jsonb, 'succeeded',
		       $3::timestamptz - make_interval(days => d) + interval '1 minute', $3::timestamptz - make_interval(days => d)
		FROM generate_series(0, 364) d`, ownerB.ID, agentB.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO tasks(id, owner_id, agent_id, action, engine, status, created_at, finished_at)
		SELECT 'tsk_s4a_'||lpad(to_hex(d),6,'0'), $1, $2, 'status', 'mihomo', 'succeeded',
		       $3::timestamptz - make_interval(days => d), $3::timestamptz - make_interval(days => d)
		FROM generate_series(0, 364) d`, ownerA.ID, agentA.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO tasks(id, owner_id, agent_id, action, engine, status, created_at, finished_at)
		SELECT 'tsk_s4b_'||lpad(to_hex(d),6,'0'), $1, $2, 'status', 'mihomo', 'succeeded',
		       $3::timestamptz - make_interval(days => d), $3::timestamptz - make_interval(days => d)
		FROM generate_series(0, 364) d`, ownerB.ID, agentB.ID, now); err != nil {
		t.Fatal(err)
	}

	sampleDone := make(chan error, 1)
	go func() {
		for i := range 20 {
			if _, err := db.RecordAgentMetricSamples(ctx, now.Add(time.Duration(i)*time.Second)); err != nil {
				sampleDone <- err
				return
			}
		}
		sampleDone <- nil
	}()

	prunedA, err := db.PruneTasks(ctxA, now.Add(-30*24*time.Hour))
	if err != nil {
		t.Fatalf("PruneTasks ownerA: %v", err)
	}
	var leftA, leftB int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM tasks WHERE owner_id=$1`, ownerA.ID).Scan(&leftA); err != nil {
		t.Fatal(err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM tasks WHERE owner_id=$1`, ownerB.ID).Scan(&leftB); err != nil {
		t.Fatal(err)
	}
	if leftB != 365 || leftA > 31 {
		t.Fatalf("cross-account retention violation: leftA=%d leftB=%d prunedA=%d", leftA, leftB, prunedA)
	}
	canceledCtx, cancel := context.WithCancel(ctxB)
	cancel()
	if _, err := db.PruneTasks(canceledCtx, now.Add(-180*24*time.Hour)); err == nil {
		t.Fatal("canceled retention unexpectedly succeeded")
	}
	// Reopen store to verify retention resumes cleanly across process restarts.
	reopened, err := OpenWithConfigKey(ctx, dbURL, true, testEncryptionKey("config-scope"))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	prunedB, err := reopened.PruneTasks(ctxB, now.Add(-180*24*time.Hour))
	if err != nil {
		t.Fatalf("resumed PruneTasks ownerB: %v", err)
	}
	if err := reopened.pool.QueryRow(ctx, `SELECT count(*) FROM tasks WHERE owner_id=$1`, ownerB.ID).Scan(&leftB); err != nil {
		t.Fatal(err)
	}
	if leftB > 181 || prunedB == 0 {
		t.Fatalf("resumed retention wrong counts: leftB=%d prunedB=%d", leftB, prunedB)
	}
	if err := <-sampleDone; err != nil {
		t.Fatalf("concurrent metric sampling failed during retention: %v", err)
	}
	t.Logf("S4 365d retention: seed=%s prunedA=%d leftA=%d prunedB=%d leftB=%d reopened=true concurrent_samples=20/20", time.Since(seedStarted), prunedA, leftA, prunedB, leftB)

	// Multi-epoch (reset_generation 1 & 2) reconciliation check on top of 31-day rollover.
	epochAgent := stressEnrollAgent(t, ctx, reopened, ownerA.ID, "s4-epoch")
	epochMonth := time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC)
	if _, err := reopened.pool.Exec(ctx, `
		INSERT INTO port_traffic_daily_usage
		(policy_id, reset_generation, usage_date, agent_id, name, engine, port, protocol, received_bytes, sent_bytes, used_bytes, first_reported_at, last_reported_at)
		VALUES
		('trf_epoch_1', 1, $1::date, $2, 'e', 'mihomo', 443, 'tcp', 500, 700, 1200, now(), now()),
		('trf_epoch_1', 2, $1::date, $2, 'e', 'mihomo', 443, 'tcp', 800, 900, 1700, now(), now())`, epochMonth, epochAgent.ID); err != nil {
		t.Fatal(err)
	}
	epochSummary, err := reopened.TrafficSummary(adminCtx, epochAgent.ID, "", epochMonth, false)
	if err != nil || len(epochSummary) != 1 {
		t.Fatalf("multi-epoch summary len=%d err=%v", len(epochSummary), err)
	}
	var erow struct {
		RX uint64 `json:"received_bytes"`
		TX uint64 `json:"sent_bytes"`
	}
	if err := json.Unmarshal(epochSummary[0], &erow); err != nil || erow.RX != 1300 || erow.TX != 1600 {
		t.Fatalf("multi-epoch mismatch: %+v err=%v", erow, err)
	}

	month := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, policies := range []int{3226, 3300, 5000} {
		reconcileAgent := stressEnrollAgent(t, ctx, db, ownerA.ID, fmt.Sprintf("s4-trf-%d", policies))
		if _, err := db.pool.Exec(ctx, `
			INSERT INTO port_traffic_daily_usage
			(policy_id, reset_generation, usage_date, agent_id, name, engine, port, protocol, received_bytes, sent_bytes, used_bytes, first_reported_at, last_reported_at)
			SELECT 'trf_'||$3||'_'||lpad(to_hex(p),8,'0'), 1, $1::date+d, $2, 'p', 'mihomo', p, 'tcp', 1000, 2000, 3000, now(), now()
			FROM generate_series(1, $3) p CROSS JOIN generate_series(0, 30) d`, month, reconcileAgent.ID, policies); err != nil {
			t.Fatal(err)
		}
		summary, err := db.TrafficSummary(adminCtx, reconcileAgent.ID, "", month, false)
		if err != nil {
			t.Fatalf("TrafficSummary %d policies: %v", policies, err)
		}
		if len(summary) != 31 {
			t.Fatalf("policies=%d summary days=%d, want 31", policies, len(summary))
		}
		var totalRX, totalTX uint64
		for _, raw := range summary {
			var row struct {
				RX uint64 `json:"received_bytes"`
				TX uint64 `json:"sent_bytes"`
			}
			if err := json.Unmarshal(raw, &row); err != nil {
				t.Fatal(err)
			}
			totalRX += row.RX
			totalTX += row.TX
		}
		wantRX := uint64(policies) * 31 * 1000
		wantTX := uint64(policies) * 31 * 2000
		if totalRX != wantRX || totalTX != wantTX {
			t.Fatalf("policies=%d reconciliation mismatch: got rx=%d tx=%d want rx=%d tx=%d", policies, totalRX, totalTX, wantRX, wantTX)
		}
		t.Logf("S4 monthly reconcile: policies=%d rows=%d days=%d rx=%d tx=%d exact=true", policies, policies*31, len(summary), totalRX, totalTX)
	}
}

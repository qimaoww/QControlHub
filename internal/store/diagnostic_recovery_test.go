package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestDiagnosticEndpointReadsRespectExactShareAndRevocation(t *testing.T) {
	db := openPerformanceStore(t)
	ctx := context.Background()
	user, recipient := sharedTestUser(t, db, ctx, "probe-reader")
	agent := sharedTestAgent(t, db, ctx)
	share := sharedTestAllocation(t, db, ctx, user.ID, agent.ID, 0, 21001).Shares[0]
	if _, err := db.pool.Exec(ctx, `UPDATE agents SET features=features || jsonb_build_array($2::text),
		labels='{"region_code":"jp"}', observed_public_ip='8.8.8.8' WHERE id=$1`, agent.ID, core.AgentFeatureNetworkDiagnostics); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateDiagnosticCapabilities(ctx, agent.ID, &core.DiagnosticCapabilities{
		Tools: map[string]core.DiagnosticTool{"ping": {Version: "1"}}, Addresses: []string{"8.8.8.8"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDiagnosticGrant(ctx, agent.ID, share.ID, true, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO dashboard_probe_pairs
		(id,owner_id,group_name,target_mode,node1_agent_id,node1_instance_id,node1_address,node2_address,parameters)
		SELECT name,$1,name,'ip',$2,instance,'192.0.2.1','192.0.2.2','{}'
		FROM (VALUES ('valid',$3::text),('main',''),('other','shr_0000000000000001')) paths(name,instance)`, user.ID, agent.ID, share.ID); err != nil {
		t.Fatal(err)
	}
	for _, granted := range []bool{true, false} {
		if !granted {
			if err := db.SetDiagnosticGrant(ctx, agent.ID, share.ID, false, 1); err != nil {
				t.Fatal(err)
			}
		}
		nodes, err := db.DiagnosticNodes(recipient)
		if err != nil || len(nodes) > 1 || (len(nodes) == 1) != granted {
			t.Fatalf("grant=%t nodes=%d: %v", granted, len(nodes), err)
		}
		if granted && (nodes[0].InstanceID != share.ID || len(nodes[0].NodeIPs) != 0 || len(nodes[0].Capabilities.Addresses) != 1) {
			t.Fatalf("incorrect shared endpoint: %+v", nodes[0])
		}
		pairs, err := db.ListDashboardProbePairs(recipient)
		if err != nil || len(pairs) != 3 {
			t.Fatalf("saved groups=%d: %v", len(pairs), err)
		}
		for _, pair := range pairs {
			want := granted && pair.ID == "valid"
			if pair.Availability.Node1Granted != want || pair.Availability.Node1Ping != want || (pair.Node1Region == "JP") != want || (!want && pair.Node1Name != "") {
				t.Fatalf("grant=%t, wrong instance metadata: %+v", granted, pair)
			}
		}
	}
}

func TestDiagnosticReplayAndRevokedPeerRecovery(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	var endpoints []core.DiagnosticEndpoint
	for i := range 3 {
		a, _ := enrollTaskTestAgent(t, ctx, db)
		address := fmt.Sprintf("192.0.2.%d", i+1)
		if err := db.Heartbeat(ctx, a.ID, core.HeartbeatRequest{Features: append(a.Features, core.AgentFeatureNetworkDiagnostics)}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpdateDiagnosticCapabilities(ctx, a.ID, &core.DiagnosticCapabilities{Tools: map[string]core.DiagnosticTool{"nexttrace": {Version: "fixture"}}, Providers: map[string]string{"disable-geoip": ""}, Addresses: []string{address}}); err != nil {
			t.Fatal(err)
		}
		endpoints = append(endpoints, core.DiagnosticEndpoint{AgentID: a.ID, Address: address})
	}
	in := core.DiagnosticRequest{RequestID: "before-delete", Node1: endpoints[0], Node2: endpoints[1], Bidirectional: true, Parameters: core.DiagnosticParameters{Tool: "mtr", Protocol: "icmp", Provider: "disable-geoip", Count: 2, IntervalMS: 200, TimeoutMS: 200, MaxHops: 4, Size: 64, Port: 5201, Duration: 2, Streams: 1}}
	d, err := db.CreateDiagnostic(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.SetAgentName(ctx, in.Node1.AgentID, "renamed"); err != nil {
		t.Fatal(err)
	}
	replay, err := db.CreateDiagnostic(ctx, in)
	if err != nil || replay.ID != d.ID {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	if err = db.DeleteAgent(ctx, in.Node2.AgentID); err != nil {
		t.Fatal(err)
	}
	if err = db.CleanupDeletedAgents(ctx); err != nil {
		t.Fatal(err)
	}
	in.Node2 = endpoints[2]
	in.RequestID = "after-delete"
	if _, err = db.CreateDiagnostic(ctx, in); !errors.Is(err, ErrConflict) {
		t.Fatalf("premature reuse: %v", err)
	}
	commands, err := db.AgentDiagnosticCommands(ctx, in.Node1.AgentID)
	if err != nil || len(commands) != 1 || commands[0].Role != "stop" {
		t.Fatalf("cleanup command: %+v %v", commands, err)
	}
	if err = db.CompleteDiagnosticCommand(ctx, in.Node1.AgentID, core.DiagnosticResult{ID: commands[0].ID, State: "canceled", Cleaned: true}); err != nil {
		t.Fatal(err)
	}
	var state string
	if err = db.pool.QueryRow(ctx, "SELECT status FROM tasks WHERE id=$1", d.ID).Scan(&state); err != nil || state != "failed" {
		t.Fatalf("retired task: %s %v", state, err)
	}
	if _, err = db.CreateDiagnostic(ctx, in); err != nil {
		t.Fatalf("healthy participant still reserved: %v", err)
	}
}

func TestDiagnosticWaitsForDispatchedClient(t *testing.T) {
	d := core.DiagnosticSession{ID: "ndg_test", State: "running", ClientDispatched: true, Request: core.DiagnosticRequest{Parameters: core.DiagnosticParameters{Tool: "iperf3"}}, Results: map[string]core.DiagnosticResult{"ndg_test-server": {State: "succeeded", Cleaned: true}}}
	diagnosticComplete(&d)
	if d.State != "running" {
		t.Fatalf("server finished before client: %s", d.State)
	}
	d.Results["ndg_test-client"] = core.DiagnosticResult{State: "succeeded", Cleaned: true}
	diagnosticComplete(&d)
	if d.State != "succeeded" {
		t.Fatalf("client finished: %s", d.State)
	}
}

func TestDiagnosticIperfPeerCleanup(t *testing.T) {
	for _, tc := range []struct {
		state, target, server, client, want string
	}{
		{"preparing", "", "failed", "canceled", "failed"},
		{"running", "", "failed", "canceled", "failed"},
		{"stopping", "", "failed", "canceled", "canceled"},
		{"running", "", "canceled", "succeeded", "succeeded"},
		{"running", "ip", "failed", "canceled", "canceled"},
	} {
		t.Run(tc.state+"/"+tc.server+"/"+tc.want, func(t *testing.T) {
			d := core.DiagnosticSession{
				ID: "ndg_test", State: tc.state, ClientDispatched: true,
				Request: core.DiagnosticRequest{TargetMode: tc.target, Parameters: core.DiagnosticParameters{Tool: "iperf3", Reverse: true}},
				Results: map[string]core.DiagnosticResult{
					"ndg_test-server": {State: tc.server, Cleaned: true},
					"ndg_test-client": {State: tc.client, Cleaned: false},
				},
			}
			diagnosticComplete(&d)
			if d.State != tc.state {
				t.Fatalf("finished before client cleanup: %s", d.State)
			}
			d.Results["ndg_test-client"] = core.DiagnosticResult{State: tc.client, Cleaned: true}
			diagnosticComplete(&d)
			if d.State != tc.want {
				t.Fatalf("after client cleanup: got %s, want %s", d.State, tc.want)
			}
		})
	}
}

func TestDiagnosticExpiryWaitsForCleanup(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	for _, state := range []string{"preparing", "running", "stopping", "cleanup_pending", "succeeded", "failed", "canceled"} {
		id := "ndg_" + state
		d := core.DiagnosticSession{ID: id, State: state, Deadline: time.Now().Add(-time.Minute)}
		if _, err := db.pool.Exec(ctx, `INSERT INTO tasks(id,engine,action,status,attempt,created_at) VALUES ($1,'','network-diagnostic','running',1,now())`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := db.pool.Exec(ctx, `INSERT INTO network_diagnostic_sessions(id,owner_id,owner_admin,request_id,node1,node2,document,state,deadline) VALUES ($1,'',true,$1,'a','b',$2,$3,$4)`, id, d, state, d.Deadline); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := db.ExpireDiagnosticSessions(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var waiting, terminal int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FILTER(WHERE state='cleanup_pending'),count(*) FILTER(WHERE state IN ('succeeded','canceled','failed')) FROM network_diagnostic_sessions WHERE document->>'state'=state`).Scan(&waiting, &terminal); err != nil || waiting != 4 || terminal != 3 {
		t.Fatalf("expired=%d terminal=%d: %v", waiting, terminal, err)
	}
}

func TestTopologyProbesDoNotCrowdOutForegroundHistory(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	a, _ := enrollTaskTestAgent(t, ctx, db)
	b, _ := enrollTaskTestAgent(t, ctx, db)
	falseValue, trueValue := false, true
	for i := range 33 {
		d := core.DiagnosticSession{
			ID: fmt.Sprintf("ndg_history_%02d", i),
			Request: core.DiagnosticRequest{
				RequestID:  fmt.Sprintf("dpr_%016x", i),
				Node1:      core.DiagnosticEndpoint{AgentID: a.ID},
				Node2:      core.DiagnosticEndpoint{AgentID: b.ID},
				Parameters: core.DiagnosticParameters{Tool: "ping"},
			},
			State: "succeeded", Deadline: time.Now(),
		}
		switch i {
		case 0:
			// An explicit manual source wins over an internal-looking request ID.
			d.TopologyProbe = &falseValue
		case 32:
			// A marked topology session does not depend on the request ID convention.
			d.TopologyProbe = &trueValue
			d.Request.RequestID = "topology-fixture"
		}
		if _, err := db.pool.Exec(ctx, `INSERT INTO tasks(id,engine,action,status,attempt,created_at)
			VALUES ($1,'','network-diagnostic','succeeded',1,now()+make_interval(secs=>$2))`, d.ID, float64(i)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.pool.Exec(ctx, `INSERT INTO network_diagnostic_sessions
			(id,owner_id,owner_admin,request_id,node1,node2,document,state,deadline,created_at)
			VALUES ($1,'',true,$2,$3,$4,$5,'succeeded',now(),now()+make_interval(secs=>$6))`,
			d.ID, d.Request.RequestID, a.ID, b.ID, d, float64(i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.pool.Exec(ctx, `UPDATE tasks SET status='running' WHERE id='ndg_history_31'`); err != nil {
		t.Fatal(err)
	}
	migrateLegacyProbeTasks(t, db)
	legacy, err := db.GetDiagnostic(ctx, "ndg_history_31")
	if err != nil || legacy.TopologyProbe == nil || !*legacy.TopologyProbe {
		t.Fatalf("legacy probe with no surviving group should still be identifiable: %+v, %v", legacy, err)
	}
	// A run crossing the upgrade can finish without emitting a task receipt.
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := syncDiagnosticOutcome(ctx, tx, legacy); err != nil {
		t.Fatal(err)
	}
	var retired bool
	if err := tx.QueryRow(ctx, `SELECT status='succeeded' AND finished_at IS NOT NULL
		AND NOT EXISTS(SELECT 1 FROM task_diagnostics WHERE task_id=$1) FROM tasks WHERE id=$1`, legacy.ID).Scan(&retired); err != nil || !retired {
		t.Fatalf("probe crossing the upgrade was not retired: %v, %v", retired, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	filtered, err := db.ListDiagnosticsForTool(ctx, "ping", true)
	if err != nil || len(filtered) != 1 || filtered[0].ID != "ndg_history_00" {
		t.Fatalf("filtered diagnostics = %+v, %v", filtered, err)
	}
	all, err := db.ListDiagnosticsForTool(ctx, "ping", false)
	if err != nil || len(all) != 30 || all[0].ID != "ndg_history_32" {
		t.Fatalf("unfiltered diagnostics: %d entries, %v", len(all), err)
	}
	tasks, err := db.ListTasksFiltered(ctx, "", core.TaskSucceeded, core.ActionNetworkDiagnostic, 1)
	if err != nil || len(tasks) != 1 || tasks[0].ID != "ndg_history_00" {
		t.Fatalf("manual diagnostic was displaced: %+v, %v", tasks, err)
	}
	if _, err := db.GetTask(ctx, "ndg_history_31"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("legacy probe was available as a task: %v", err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE tasks SET status='failed' WHERE id LIKE 'ndg_history_%'`); err != nil {
		t.Fatal(err)
	}
	overview, err := db.Overview(ctx)
	if err != nil || overview.TasksFailed != 1 {
		t.Fatalf("overview must count only the manual failure: %+v, %v", overview, err)
	}
}

func TestDashboardProbeSchedulerDoesNotWaitForGroupLocks(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	create := func(name string) core.DashboardProbePair {
		t.Helper()
		agent, _ := enrollTaskTestAgent(t, ctx, db)
		address := "192.0.2.1"
		if err := db.Heartbeat(ctx, agent.ID, core.HeartbeatRequest{Features: append(agent.Features, core.AgentFeatureNetworkDiagnostics)}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpdateDiagnosticCapabilities(ctx, agent.ID, &core.DiagnosticCapabilities{
			Addresses: []string{address},
			Tools:     map[string]core.DiagnosticTool{"ping": {Version: "ICMP"}},
		}); err != nil {
			t.Fatal(err)
		}
		pair, err := db.CreateDashboardProbePair(ctx, core.DashboardProbePairRequest{
			GroupName: name, TargetMode: "ip", AutoEnabled: true,
			Node1: core.DiagnosticEndpoint{AgentID: agent.ID, Address: address},
			Node2: core.DiagnosticEndpoint{Address: "192.0.2.2"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return pair
	}
	busy, edited, receiving := create("busy host"), create("being edited"), create("receiving samples")
	if _, err := db.pool.Exec(ctx, `UPDATE dashboard_probe_pairs SET next_run_at=CASE WHEN id<>$1 THEN now()-interval '1 minute' END`, busy.ID); err != nil {
		t.Fatal(err)
	}
	busyTx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer busyTx.Rollback(ctx)
	if _, err := busyTx.Exec(ctx, `SELECT id FROM agents WHERE id=$1 FOR UPDATE`, busy.Node1.AgentID); err != nil {
		t.Fatal(err)
	}
	locks, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer locks.Rollback(ctx)
	for _, lock := range []struct{ id, statement string }{
		{edited.ID, `SELECT id FROM dashboard_probe_pairs WHERE id=$1 FOR UPDATE`},
		{receiving.ID, `INSERT INTO dashboard_probe_samples (id,pair_id,session_id,state,sampled_at)
			VALUES ('in-flight-sample',$1,'previous-session','succeeded',now())`},
	} {
		if _, err := locks.Exec(ctx, lock.statement, lock.id); err != nil {
			t.Fatal(err)
		}
	}
	operation, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	// The first candidate cannot lock its host. The independent group must
	// still be scheduled before that lock is released.
	done := make(chan error, 1)
	go func() { done <- db.RunDueDashboardProbes(operation, time.Now().UTC()) }()
	for {
		var started bool
		if err := busyTx.QueryRow(operation, `SELECT last_session_id<>'' FROM dashboard_probe_pairs WHERE id=$1`, receiving.ID).Scan(&started); err != nil {
			t.Fatal(err)
		}
		if started {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := busyTx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id      string
		started bool
	}{{edited.ID, false}, {receiving.ID, true}, {busy.ID, true}} {
		var session string
		if err := db.pool.QueryRow(ctx, `SELECT last_session_id FROM dashboard_probe_pairs WHERE id=$1`, tc.id).Scan(&session); err != nil {
			t.Fatal(err)
		}
		if (session != "") != tc.started {
			t.Fatalf("group %s started: %t, want %t", tc.id, session != "", tc.started)
		}
	}
}

func TestDetachedTopologyProbeReleasesNodesAfterDeadline(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	var endpoints []core.DiagnosticEndpoint
	for i := range 2 {
		a, _ := enrollTaskTestAgent(t, ctx, db)
		address := fmt.Sprintf("192.0.2.%d", i+1)
		if err := db.Heartbeat(ctx, a.ID, core.HeartbeatRequest{Features: append(a.Features, core.AgentFeatureNetworkDiagnostics)}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpdateDiagnosticCapabilities(ctx, a.ID, &core.DiagnosticCapabilities{
			Addresses: []string{address},
			Tools:     map[string]core.DiagnosticTool{"ping": {Version: "ICMP"}},
		}); err != nil {
			t.Fatal(err)
		}
		endpoints = append(endpoints, core.DiagnosticEndpoint{AgentID: a.ID, Address: address})
	}

	req := core.DashboardProbePairRequest{
		GroupName: "Old group",
		Node1:     endpoints[0], Node2: endpoints[1],
		Parameters: core.DiagnosticParameters{Tool: "ping", Protocol: "icmp", Count: 3, IntervalMS: 200, TimeoutMS: 1000, Size: 56},
	}
	old, err := db.CreateDashboardProbePair(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	old, err = db.RunDashboardProbePair(ctx, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertNoTask := func(id string) {
		t.Helper()
		var stored bool
		err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tasks WHERE id=$1)
			OR EXISTS (SELECT 1 FROM task_diagnostics WHERE task_id=$1)`, id).Scan(&stored)
		if err != nil || stored {
			t.Fatalf("topology session created task records: %v, %v", stored, err)
		}
	}
	assertNoTask(old.LastSessionID)
	if err = db.CancelTask(ctx, old.LastSessionID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("task cancellation reached a probe: %v", err)
	}
	commands, err := db.AgentDiagnosticCommands(ctx, endpoints[0].AgentID)
	if err != nil || len(commands) != 1 {
		t.Fatalf("old probe dispatch = %+v, %v", commands, err)
	}
	if err = db.DeleteDashboardProbePair(ctx, old.ID); err != nil {
		t.Fatal(err)
	}

	req.GroupName = "New group"
	group, err := db.CreateDashboardProbePair(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.RunDashboardProbePair(ctx, group.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("old probe should still reserve the node before its deadline: %v", err)
	}
	stale, err := db.GetDiagnostic(ctx, old.LastSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.CreateDiagnostic(ctx, stale.Request); !errors.Is(err, ErrConflict) {
		t.Fatalf("a manual diagnostic reused a topology session: %v", err)
	}
	// Exercise recovery for a pre-upgrade session with no retained group.
	if _, err = db.pool.Exec(ctx, `UPDATE network_diagnostic_sessions SET document=document-'topology_probe' WHERE id=$1`, stale.ID); err != nil {
		t.Fatal(err)
	}
	if err = db.RunDueDashboardProbes(ctx, stale.Deadline.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	stale, err = db.GetDiagnostic(ctx, stale.ID)
	if err != nil || stale.State != "failed" || stale.Results[commands[0].ID].Cleaned {
		t.Fatalf("expired probe did not finish honestly: %+v, %v", stale, err)
	}
	assertNoTask(stale.ID)
	if current, err := db.RunDashboardProbePair(ctx, group.ID); err != nil || !current.Availability.Running {
		t.Fatalf("replacement group could not probe after expiry: %+v, %v", current, err)
	}
}

func TestDiagnosticAcceptsCleanStopAfterAgentLosesSequence(t *testing.T) {
	for _, tool := range []string{"ping", "mtr"} {
		t.Run(tool, func(t *testing.T) { testDiagnosticCleanStop(t, tool) })
	}
}

func testDiagnosticCleanStop(t *testing.T, tool string) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	a, _ := enrollTaskTestAgent(t, ctx, db)
	address := "192.0.2.1"
	if err := db.Heartbeat(ctx, a.ID, core.HeartbeatRequest{Features: append(a.Features, core.AgentFeatureNetworkDiagnostics)}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateDiagnosticCapabilities(ctx, a.ID, &core.DiagnosticCapabilities{
		Addresses: []string{address}, Tools: map[string]core.DiagnosticTool{"ping": {Version: "ICMP"}, "nexttrace": {Version: "fixture"}}, Providers: map[string]string{"disable-geoip": ""},
	}); err != nil {
		t.Fatal(err)
	}
	input := core.DiagnosticRequest{
		RequestID: "stop-after-restart", TargetMode: "ip",
		Node1: core.DiagnosticEndpoint{AgentID: a.ID, Address: address},
		Node2: core.DiagnosticEndpoint{Address: "192.0.2.2"},
		Parameters: core.DiagnosticParameters{
			Tool: tool, Protocol: "icmp", Count: 3, IntervalMS: 200, TimeoutMS: 1000,
			Size: 56, MaxHops: 16, Port: 5201, Duration: 2, Streams: 1, Provider: "disable-geoip",
		},
	}
	d, err := db.CreateDiagnostic(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	commands, err := db.AgentDiagnosticCommands(ctx, a.ID)
	if err != nil || len(commands) != 1 {
		t.Fatalf("probe dispatch = %+v, %v", commands, err)
	}
	progress := core.DiagnosticResult{ID: commands[0].ID, State: "running", Sequence: 5}
	if err = db.CompleteDiagnosticCommand(ctx, a.ID, progress); err != nil {
		t.Fatal(err)
	}
	stop := core.DiagnosticResult{ID: progress.ID, State: "canceled", Cleaned: true}
	if err = db.CompleteDiagnosticCommand(ctx, a.ID, stop); err != nil {
		t.Fatal(err)
	}
	if current, err := db.GetDiagnostic(ctx, d.ID); err != nil || current.State != "running" {
		t.Fatalf("stale receipt ended a running measurement: %+v, %v", current, err)
	}
	if err = db.StopDiagnostic(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	if err = db.CompleteDiagnosticCommand(ctx, a.ID, stop); err != nil {
		t.Fatal(err)
	}
	if tool != "ping" {
		current, err := db.GetDiagnostic(ctx, d.ID)
		if err != nil || current.State != "stopping" {
			t.Fatalf("external command released before expiry: %+v, %v", current, err)
		}
		deadline := time.Now().Add(-2 * core.DiagnosticCommandLease)
		if _, err = db.pool.Exec(ctx, `UPDATE network_diagnostic_sessions SET document=jsonb_set(document,'{deadline}',to_jsonb($2::timestamptz)) WHERE id=$1`, d.ID, deadline); err != nil {
			t.Fatal(err)
		}
		if err = db.CompleteDiagnosticCommand(ctx, a.ID, stop); err != nil {
			t.Fatal(err)
		}
	}
	if current, err := db.GetDiagnostic(ctx, d.ID); err != nil || current.State != "canceled" || current.Results[progress.ID].Sequence != progress.Sequence {
		t.Fatalf("Agent cleanup receipt did not release stopped measurement: %+v, %v", current, err)
	}
}

func TestDueDashboardProbeOwnerRotation(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	// Two full accounts and forty small accounts. Leave all groups due on
	// the second selection, as if another process held the first tick's locks.
	if _, err := db.pool.Exec(ctx, `INSERT INTO agents(id,owner_id,name,os,arch,capabilities,features,public_key,last_seen,enrolled_at)
		SELECT 'agt_'||i||'-'||j,'token_'||lpad(i::text,2,'0'),'probe','linux','amd64','[]',jsonb_build_array($1::text),
		decode(repeat(md5(i||'-'||j),2),'hex'),now(),now()
		FROM generate_series(1,42) i CROSS JOIN LATERAL generate_series(1, CASE WHEN i<=2 THEN 24 ELSE 1 END) j`, core.AgentFeatureNetworkDiagnostics); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO network_diagnostic_capabilities(agent_id,capabilities) SELECT id,$1 FROM agents`, core.DiagnosticCapabilities{
		Addresses: []string{"192.0.2.1"}, Tools: map[string]core.DiagnosticTool{"ping": {Version: "ICMP"}},
	}); err != nil {
		t.Fatal(err)
	}
	probe := core.DashboardProbePairRequest{
		GroupName: "probe", TargetMode: "ip",
		Node1:      core.DiagnosticEndpoint{AgentID: "agt_1-1", Address: "192.0.2.1"},
		Node2:      core.DiagnosticEndpoint{Address: "192.0.2.2"},
		Parameters: core.DiagnosticParameters{Count: 3},
	}
	if err := probe.NormalizeAndValidate(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO dashboard_probe_pairs
		(id,owner_id,group_name,node1_agent_id,node1_address,node2_address,parameters,auto_enabled,next_run_at,target_mode)
		SELECT substr(id,5),owner_id,id,id,'192.0.2.1','192.0.2.2',$1,true,
		CASE WHEN id NOT IN ('agt_1-1','agt_2-1') THEN $2::timestamptz END,'ip' FROM agents`,
		probe.Parameters, now); err != nil {
		t.Fatal(err)
	}
	plan, err := db.pool.Query(ctx, `EXPLAIN (ANALYZE,BUFFERS) `+dueDashboardProbesSQL, now, "")
	if err != nil {
		t.Fatal(err)
	}
	for plan.Next() {
		var line string
		if err := plan.Scan(&line); err != nil {
			t.Fatal(err)
		}
		t.Log(line)
	}
	if err := plan.Err(); err != nil {
		t.Fatal(err)
	}
	first := make(map[string]int)
	for tick := range 2 {
		batch, err := db.dueDashboardProbes(ctx, now.Add(time.Duration(tick)*5*time.Second))
		if err != nil || len(batch) != 32 {
			t.Fatalf("batch: %d, %v", len(batch), err)
		}
		seen := make(map[string]bool)
		for _, pair := range batch {
			if seen[pair.ownerID] || (pair.ownerID == "token_01" && pair.id != "1-1") {
				t.Fatalf("unfair order: %+v", batch)
			}
			seen[pair.ownerID] = true
			if _, ok := first[pair.ownerID]; !ok {
				first[pair.ownerID] = tick
			}
		}
	}
	if len(first) != 42 {
		t.Fatalf("served %d of 42 owners", len(first))
	}
	var maxTick int
	for _, tick := range first {
		maxTick = max(maxTick, tick)
	}
	t.Logf("88 continuously due groups, first selection for 42 owners: max %d ticks (%ds simulated), pool=%d", maxTick, maxTick*5, db.pool.Stat().MaxConns())
	started := time.Now()
	for tick := range 3 {
		if err := db.RunDueDashboardProbes(ctx, now.Add(time.Duration(tick)*5*time.Second)); err != nil {
			t.Fatal(err)
		}
		var sessions, owners int
		var wait float64
		if err := db.pool.QueryRow(ctx, `SELECT count(*),count(DISTINCT owner_id),coalesce(extract(epoch FROM max(last_run_at)-$1::timestamptz),0)
			FROM dashboard_probe_pairs WHERE last_session_id<>''`, now).Scan(&sessions, &owners, &wait); err != nil {
			t.Fatal(err)
		}
		t.Logf("tick=%d groups started=%d owners=%d max wait=%.0fs simulated, elapsed=%s", tick, sessions, owners, wait, time.Since(started))
		if sessions != min(88, (tick+1)*32) || owners != min(42, (tick+1)*32) || wait != float64(5*tick) {
			t.Fatal("missed a due account or group")
		}
	}
}

func TestConcurrentDashboardProbeClaims(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	agent, _ := enrollTaskTestAgent(t, ctx, db)
	if err := db.Heartbeat(ctx, agent.ID, core.HeartbeatRequest{Features: append(agent.Features, core.AgentFeatureNetworkDiagnostics)}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateDiagnosticCapabilities(ctx, agent.ID, &core.DiagnosticCapabilities{
		Addresses: []string{"192.0.2.1"}, Tools: map[string]core.DiagnosticTool{"ping": {Version: "ICMP"}},
	}); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		_, err := db.CreateDashboardProbePair(ctx, core.DashboardProbePairRequest{
			GroupName: fmt.Sprintf("group-%d", i), TargetMode: "ip", AutoEnabled: true,
			Node1: core.DiagnosticEndpoint{AgentID: agent.ID, Address: "192.0.2.1"},
			Node2: core.DiagnosticEndpoint{Address: fmt.Sprintf("192.0.2.%d", i+2)},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.pool.Exec(ctx, `UPDATE dashboard_probe_pairs SET next_run_at=NULL`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- db.RunDueDashboardProbes(ctx, now) }()
	}
	if err := errors.Join(<-done, <-done); err != nil {
		t.Fatal(err)
	}
	var sessions, attached int
	if err := db.pool.QueryRow(ctx, `SELECT count(*),count(p.id) FROM network_diagnostic_sessions ds
		LEFT JOIN dashboard_probe_pairs p ON p.last_session_id=ds.id`).Scan(&sessions, &attached); err != nil || sessions != 1 || attached != 1 {
		t.Fatalf("sessions=%d attached=%d: %v", sessions, attached, err)
	}
}

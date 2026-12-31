package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

func probeCallRaw(client configScopeAPIClient, method, path string, body any) int {
	encoded, _ := json.Marshal(body)
	request := httptest.NewRequest(method, "/api/v1"+path, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	if client.token != "" {
		request.Header.Set("Authorization", "Bearer "+client.token)
	} else {
		request.AddCookie(client.cookie)
		request.Header.Set(csrfHeader, client.csrf)
	}
	response := httptest.NewRecorder()
	client.handler.ServeHTTP(response, request)
	return response.Code
}

func TestDashboardProbePairsCRUDPermissionsAndScheduling(t *testing.T) {
	db, ctx, admin, alice, bob := newConfigScopeAPIFixture(t)
	a, _ := ownedConfigScopeAPIAgent(t, ctx, db, admin, "probe-a")
	b, _ := ownedConfigScopeAPIAgent(t, ctx, db, admin, "probe-b")
	for i, agent := range []core.Agent{a, b} {
		grantConfigScopeAPIAgent(t, ctx, db, agent, alice, 5201)
		caps := core.DiagnosticCapabilities{
			Tools:     map[string]core.DiagnosticTool{"ping": {Version: "ICMP"}},
			Addresses: []string{[]string{"192.0.2.10", "192.0.2.20"}[i]},
		}
		if err := db.Heartbeat(ctx, agent.ID, core.HeartbeatRequest{Features: append(agent.Features, core.AgentFeatureNetworkDiagnostics)}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpdateDiagnosticCapabilities(ctx, agent.ID, &caps); err != nil {
			t.Fatal(err)
		}
	}
	access := acceptConfigScopeAPIInvitations(alice)
	for _, sh := range access.Shares {
		admin.call("PUT", "/agents/"+sh.AgentID+"/diagnostic-grants/"+sh.ID, map[string]bool{"enabled": true}, 204, nil)
	}
	var nodes []core.DiagnosticNode
	alice.call("GET", "/network-diagnostics/nodes", nil, 200, &nodes)
	endpoints := map[string]core.DiagnosticEndpoint{}
	for _, n := range nodes {
		endpoints[n.AgentID] = core.DiagnosticEndpoint{AgentID: n.AgentID, InstanceID: n.InstanceID, Address: n.Capabilities.Addresses[0]}
	}

	// Read-only key (agents.read + tasks.read without tasks.execute) may read pairs
	// cleanly, but must be denied on mutations and manual probe execution.
	readonlyKey, _ := testCreateBusinessKey(t, alice, []core.Permission{core.PermissionAgentsRead, core.PermissionTasksRead})
	rwKey, createdRW := testCreateBusinessKey(t, alice, []core.Permission{core.PermissionAgentsRead, core.PermissionTasksRead, core.PermissionTasksExecute})

	var initialList core.DashboardProbeListResponse
	readonlyKey.call("GET", "/dashboard/probes", nil, 200, &initialList)

	// Explicit custom mode with empty group_name, or auto mode with custom group_name, must be rejected with 400.
	autoFalse := false
	autoTrue := true
	noGroupReq := core.DashboardProbePairRequest{
		Name:                "No Group",
		GroupNameAuto:       &autoFalse,
		Node1:               endpoints[a.ID],
		Node2:               endpoints[b.ID],
		Bidirectional:       true,
		AutoEnabled:         true,
		AutoIntervalSeconds: 30,
		Parameters:          core.DiagnosticParameters{Tool: "ping", Protocol: "icmp", Count: 3, IntervalMS: 200, TimeoutMS: 1000, Size: 56},
	}
	rwKey.call("POST", "/dashboard/probes", noGroupReq, 400, nil)
	conflictAutoReq := noGroupReq
	conflictAutoReq.GroupName = "不应并存"
	conflictAutoReq.GroupNameAuto = &autoTrue
	rwKey.call("POST", "/dashboard/probes", conflictAutoReq, 400, nil)

	req := core.DashboardProbePairRequest{
		Name:                "HK-SG Ping",
		GroupName:           "核心互联",
		Node1:               endpoints[a.ID],
		Node2:               endpoints[b.ID],
		Bidirectional:       true,
		AutoEnabled:         true,
		AutoIntervalSeconds: 30,
		Parameters:          core.DiagnosticParameters{Tool: "ping", Protocol: "icmp", Count: 3, IntervalMS: 200, TimeoutMS: 1000, Size: 56},
	}
	readonlyKey.call("POST", "/dashboard/probes", req, 403, nil)

	var pair core.DashboardProbePair
	rwKey.call("POST", "/dashboard/probes", req, 201, &pair)
	historyPath := "/dashboard/probes/" + pair.ID + "/history"
	var noHistory core.DashboardProbeHistoryResponse
	readonlyKey.call("GET", historyPath, nil, 200, &noHistory)
	if noHistory.Range != "1h" || noHistory.Summary.SampleCount != 0 || len(noHistory.Points) != 30 || noHistory.Points[0].Forward != nil {
		t.Fatalf("unexpected empty history: %+v", noHistory)
	}
	bob.call("GET", historyPath, nil, 404, nil)
	noTasks, _ := testCreateBusinessKey(t, alice, []core.Permission{core.PermissionAgentsRead})
	noTasks.call("GET", historyPath, nil, 403, nil)
	for _, query := range []string{"range=", "range=2h", "hop=-1", "hop=0.5", "hop=1", "hop="} {
		readonlyKey.call("GET", historyPath+"?"+query, nil, 400, nil)
	}

	if pair.ID == "" || !pair.Availability.Ready || !pair.Bidirectional {
		t.Fatalf("created probe pair unexpected: %+v", pair)
	}

	// Duplicate group_name for the same owner must fail with 409 Conflict.
	dupReq := req
	dupReq.Name = "Duplicate Attempt"
	rwKey.call("POST", "/dashboard/probes", dupReq, 409, nil)

	// Concurrent creation of the same group_name for one owner must yield exactly one success and one 409 Conflict.
	c, _ := ownedConfigScopeAPIAgent(t, ctx, db, admin, "probe-c")
	grantConfigScopeAPIAgent(t, ctx, db, c, alice, 5201)
	if err := db.Heartbeat(ctx, c.ID, core.HeartbeatRequest{Features: append(c.Features, core.AgentFeatureNetworkDiagnostics)}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateDiagnosticCapabilities(ctx, c.ID, &core.DiagnosticCapabilities{
		Tools:     map[string]core.DiagnosticTool{"ping": {Version: "ICMP"}},
		Addresses: []string{"192.0.2.30"},
	}); err != nil {
		t.Fatal(err)
	}
	access2 := acceptConfigScopeAPIInvitations(alice)
	for _, sh := range access2.Shares {
		if sh.AgentID == c.ID {
			admin.call("PUT", "/agents/"+sh.AgentID+"/diagnostic-grants/"+sh.ID, map[string]bool{"enabled": true}, 204, nil)
		}
	}
	alice.call("GET", "/network-diagnostics/nodes", nil, 200, &nodes)
	for _, n := range nodes {
		endpoints[n.AgentID] = core.DiagnosticEndpoint{AgentID: n.AgentID, InstanceID: n.InstanceID, Address: n.Capabilities.Addresses[0]}
	}

	startRace := make(chan struct{})
	var raceWG sync.WaitGroup
	raceStatuses := make(chan int, 2)
	for _, target := range []core.DiagnosticEndpoint{endpoints[b.ID], endpoints[c.ID]} {
		raceWG.Add(1)
		go func(ep core.DiagnosticEndpoint) {
			defer raceWG.Done()
			<-startRace
			raceReq := req
			raceReq.GroupName = "并发互斥组"
			raceReq.Node2 = ep
			raceStatuses <- probeCallRaw(alice, "POST", "/dashboard/probes", raceReq)
		}(target)
	}
	close(startRace)
	raceWG.Wait()
	close(raceStatuses)
	createdRace, conflictRace := 0, 0
	for code := range raceStatuses {
		if code == 201 {
			createdRace++
		} else if code == 409 {
			conflictRace++
		} else {
			t.Fatalf("unexpected concurrent group creation status: %d", code)
		}
	}
	if createdRace != 1 || conflictRace != 1 {
		t.Fatalf("expected 1 created and 1 conflict in concurrent group creation, got created=%d conflict=%d", createdRace, conflictRace)
	}

	// Cross-user isolation: bob and admin can create their own groups with the SAME group_name independently.
	grantConfigScopeAPIAgent(t, ctx, db, a, bob, 5202)
	grantConfigScopeAPIAgent(t, ctx, db, b, bob, 5202)
	bobAccess := acceptConfigScopeAPIInvitations(bob)
	for _, sh := range bobAccess.Shares {
		admin.call("PUT", "/agents/"+sh.AgentID+"/diagnostic-grants/"+sh.ID, map[string]bool{"enabled": true}, 204, nil)
	}
	var bobNodes []core.DiagnosticNode
	bob.call("GET", "/network-diagnostics/nodes", nil, 200, &bobNodes)
	bobEp := map[string]core.DiagnosticEndpoint{}
	for _, n := range bobNodes {
		bobEp[n.AgentID] = core.DiagnosticEndpoint{AgentID: n.AgentID, InstanceID: n.InstanceID, Address: n.Capabilities.Addresses[0]}
	}
	bobReq := req
	bobReq.Node1 = bobEp[a.ID]
	bobReq.Node2 = bobEp[b.ID]
	bobReq.AutoEnabled = false
	var bobPair core.DashboardProbePair
	bob.call("POST", "/dashboard/probes", bobReq, 201, &bobPair)
	var adminPair core.DashboardProbePair
	adminReq := req
	adminReq.Node1 = core.DiagnosticEndpoint{AgentID: a.ID, Address: "192.0.2.10"}
	adminReq.Node2 = core.DiagnosticEndpoint{AgentID: b.ID, Address: "192.0.2.20"}
	adminReq.AutoEnabled = false
	admin.call("POST", "/dashboard/probes", adminReq, 201, &adminPair)

	// Bob and Admin cannot view, update, trigger, stop, or delete Alice's probe pair even with identical group names.
	bob.call("PUT", "/dashboard/probes/"+pair.ID, bobReq, 404, nil)
	bob.call("POST", "/dashboard/probes/"+pair.ID+"/run", nil, 404, nil)
	bob.call("POST", "/dashboard/probes/"+pair.ID+"/stop", nil, 404, nil)
	bob.call("DELETE", "/dashboard/probes/"+pair.ID, nil, 404, nil)
	admin.call("PUT", "/dashboard/probes/"+pair.ID, adminReq, 404, nil)
	admin.call("DELETE", "/dashboard/probes/"+pair.ID, nil, 404, nil)

	// Clean up extra race/isolation pairs so the remaining scheduling test observes Alice's single pair cleanly.
	var aliceBeforeSched core.DashboardProbeListResponse
	alice.call("GET", "/dashboard/probes", nil, 200, &aliceBeforeSched)
	for _, p := range aliceBeforeSched.Pairs {
		if p.GroupName == "并发互斥组" {
			// Also verify renaming to an existing group returns 409 Conflict.
			renameConflict := req
			renameConflict.GroupName = "核心互联"
			renameConflict.Node2 = p.Node2
			renameConflict.Revision = p.Revision
			alice.call("PUT", "/dashboard/probes/"+p.ID, renameConflict, 409, nil)
			alice.call("DELETE", "/dashboard/probes/"+p.ID, nil, 204, nil)
		}
	}
	bob.call("DELETE", "/dashboard/probes/"+bobPair.ID, nil, 204, nil)
	admin.call("DELETE", "/dashboard/probes/"+adminPair.ID, nil, 204, nil)

	// Stale revision or missing revision check protects concurrent edits.
	badRev := req
	badRev.Revision = 99
	alice.call("PUT", "/dashboard/probes/"+pair.ID, badRev, 409, nil)
	zeroRev := req
	zeroRev.Revision = 0
	alice.call("PUT", "/dashboard/probes/"+pair.ID, zeroRev, 409, nil)

	// Refresh access list after second invitation acceptance so later grant-revocation subtest uses active share IDs.
	access = access2
	if err := db.RunDueDashboardProbes(ctx, time.Now().UTC().Add(time.Second)); err != nil {
		t.Fatalf("run due probes: %v", err)
	}
	for i, agent := range []core.Agent{a, b} {
		commands, err := db.AgentDiagnosticCommands(ctx, agent.ID)
		if err != nil || len(commands) != 1 {
			t.Fatalf("expected 1 probe command on agent %d, got %+v err=%v", i, commands, err)
		}
		avg := 14.2 + float64(i)*3.1
		out := map[string]any{
			"sent": 3, "received": 3, "loss_percent": 0.0,
			"min_ms": 11.0, "avg_ms": avg, "max_ms": 18.0, "stdev_ms": 1.4, "reached": true,
		}
		raw, _ := json.Marshal(out)
		if err := db.CompleteDiagnosticCommand(ctx, agent.ID, core.DiagnosticResult{
			ID: commands[0].ID, State: "succeeded", Cleaned: true, Output: raw,
		}); err != nil {
			t.Fatal(err)
		}
	}

	var listAfter core.DashboardProbeListResponse
	readonlyKey.call("GET", "/dashboard/probes", nil, 200, &listAfter)
	if len(listAfter.Pairs) != 1 || listAfter.Pairs[0].Latest == nil {
		t.Fatalf("missing completed probe sample: %+v", listAfter.Pairs)
	}
	sample := listAfter.Pairs[0].Latest
	var probeSession core.DiagnosticSession
	alice.call("GET", "/network-diagnostics/"+sample.SessionID, nil, 200, &probeSession)
	if probeSession.TopologyProbe == nil || !*probeSession.TopologyProbe {
		t.Fatal("scheduled diagnostic did not retain its topology source")
	}
	var foregroundDiagnostics []core.DiagnosticSession
	alice.call("GET", "/network-diagnostics?tool=ping&exclude_topology_probes=true", nil, 200, &foregroundDiagnostics)
	if len(foregroundDiagnostics) != 0 {
		t.Fatal("scheduled probe appeared in Tools history")
	}
	var foregroundTasks []core.Task
	alice.call("GET", "/tasks?action=network-diagnostic&exclude_topology_probes=true", nil, 200, &foregroundTasks)
	if len(foregroundTasks) != 0 {
		t.Fatal("scheduled probe appeared in foreground tasks")
	}
	alice.call("GET", "/tasks?action=network-diagnostic", nil, 200, &foregroundTasks)
	if len(foregroundTasks) != 0 {
		t.Fatal("scheduled probe appeared in the default task list")
	}
	alice.call("GET", "/tasks/"+sample.SessionID, nil, 404, nil)
	alice.call("GET", "/tasks/"+sample.SessionID+"/diagnostics", nil, 404, nil)
	if sample.Forward == nil || sample.Reverse == nil || sample.Forward.AvgMS == nil || *sample.Forward.AvgMS != 14.2 || *sample.Reverse.AvgMS != 17.3 {
		t.Fatalf("unexpected bidirectional sample metrics: %+v", sample)
	}

	for _, tt := range []struct {
		period       string
		width, count int
	}{{"1h", 120, 30}, {"6h", 600, 36}, {"24h", 1800, 48}, {"7d", 10800, 56}} {
		var result core.DashboardProbeHistoryResponse
		readonlyKey.call("GET", historyPath+"?range="+tt.period+"&hop=0", nil, 200, &result)
		if result.Range != tt.period || result.BucketSeconds != tt.width || len(result.Points) != tt.count ||
			result.HopIndex == nil || *result.HopIndex != 0 || result.Summary.SampleCount != 1 ||
			result.Summary.Forward == nil || result.Summary.Forward.AvgMS == nil || *result.Summary.Forward.AvgMS != 14.2 ||
			result.Points[len(result.Points)-1].SampleCount != 1 {
			t.Fatalf("unexpected %s history: %+v", tt.period, result)
		}
	}

	// Revoking shared diagnostic grant exposes clear unavailability reason.
	for _, sh := range access.Shares {
		if sh.AgentID == b.ID {
			admin.call("PUT", "/agents/"+sh.AgentID+"/diagnostic-grants/"+sh.ID, map[string]any{"enabled": false, "revision": 1}, 204, nil)
		}
	}
	alice.call("GET", "/dashboard/probes", nil, 200, &listAfter)
	if listAfter.Pairs[0].Availability.Ready || listAfter.Pairs[0].Availability.Reason == "" {
		t.Fatalf("expected grant revocation unavailability reason: %+v", listAfter.Pairs[0].Availability)
	}
	alice.call("POST", "/dashboard/probes/"+pair.ID+"/run", nil, http.StatusForbidden, nil)

	// Revoking API key that registered auto-probe disables its automatic runs.
	for _, sh := range access.Shares {
		if sh.AgentID == b.ID {
			admin.call("PUT", "/agents/"+sh.AgentID+"/diagnostic-grants/"+sh.ID, map[string]any{"enabled": true, "revision": 2}, 204, nil)
		}
	}
	alice.call("DELETE", "/settings/api-keys/"+createdRW.Key.ID, nil, 200, nil)
	updateNext := req
	updateNext.Name = "HK-SG Updated"
	updateNext.Revision = pair.Revision
	alice.call("PUT", "/dashboard/probes/"+pair.ID, updateNext, 200, &pair)
	pairKey, pairKeyInfo := testCreateBusinessKey(t, alice, []core.Permission{core.PermissionAgentsRead, core.PermissionTasksRead, core.PermissionTasksExecute})
	updateNext.Revision = pair.Revision
	updateNext.AutoEnabled = true
	pairKey.call("PUT", "/dashboard/probes/"+pair.ID, updateNext, 200, &pair)
	alice.call("DELETE", "/settings/api-keys/"+pairKeyInfo.Key.ID, nil, 200, nil)
	if err := db.RunDueDashboardProbes(ctx, time.Now().UTC().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	alice.call("GET", "/dashboard/probes", nil, 200, &listAfter)
	if listAfter.Pairs[0].AutoEnabled {
		t.Fatal("revoked API key scheduled probe remained auto_enabled")
	}

	// Explicit delete removes the probe pair cleanly.
	alice.call("DELETE", "/dashboard/probes/"+pair.ID, nil, 204, nil)
	alice.call("GET", "/dashboard/probes", nil, 200, &listAfter)
	if len(listAfter.Pairs) != 0 {
		t.Fatalf("deleted probe still present: %+v", listAfter.Pairs)
	}

	// Concurrent group rename into an occupied group or two concurrent renames to the same group must be serialized.
	var p1, p2 core.DashboardProbePair
	r1 := req
	r1.GroupName = "分组一"
	r2 := req
	r2.GroupName = "分组二"
	r2.Node2 = endpoints[c.ID]
	r2.AutoEnabled = false
	alice.call("POST", "/dashboard/probes", r1, 201, &p1)
	alice.call("POST", "/dashboard/probes", r2, 201, &p2)
	renameStart := make(chan struct{})
	var renameWG sync.WaitGroup
	renameCodes := make(chan int, 2)
	for _, item := range []core.DashboardProbePair{p1, p2} {
		renameWG.Add(1)
		go func(target core.DashboardProbePair) {
			defer renameWG.Done()
			<-renameStart
			up := req
			up.GroupName = "目标合并组"
			up.Nodes = target.Nodes
			up.Node1 = target.Node1
			up.Node2 = target.Node2
			up.Revision = target.Revision
			renameCodes <- probeCallRaw(alice, "PUT", "/dashboard/probes/"+target.ID, up)
		}(item)
	}
	close(renameStart)
	renameWG.Wait()
	close(renameCodes)
	rOK, rConf := 0, 0
	for code := range renameCodes {
		if code == 200 {
			rOK++
		} else if code == 409 {
			rConf++
		} else {
			t.Fatalf("unexpected concurrent rename status: %d", code)
		}
	}
	if rOK != 1 || rConf != 1 {
		t.Fatalf("expected 1 success and 1 conflict on concurrent group rename, got ok=%d conflict=%d", rOK, rConf)
	}

	// Running probe stops cleanly when chain endpoints are edited, and deleting an intermediate hop agent cleans the multi-hop group.
	alice.call("GET", "/dashboard/probes", nil, 200, &listAfter)
	var targetPair core.DashboardProbePair
	for _, p := range listAfter.Pairs {
		if p.GroupName == "目标合并组" {
			targetPair = p
			break
		}
	}
	var startedPair core.DashboardProbePair
	alice.call("POST", "/dashboard/probes/"+targetPair.ID+"/run", nil, 201, &startedPair)
	if !startedPair.Availability.Running {
		t.Fatalf("expected running state after /run, got %+v", startedPair.Availability)
	}
	extendOnRun := req
	extendOnRun.GroupName = targetPair.GroupName
	extendOnRun.Nodes = []core.DiagnosticEndpoint{endpoints[a.ID], endpoints[c.ID], endpoints[b.ID]}
	extendOnRun.Revision = startedPair.Revision
	var updatedPair core.DashboardProbePair
	alice.call("PUT", "/dashboard/probes/"+targetPair.ID, extendOnRun, 200, &updatedPair)
	if updatedPair.LastSessionID != "" || updatedPair.ActiveState != "" || updatedPair.Availability.Running {
		t.Fatalf("editing endpoints while running must stop/detach previous session, got %+v", updatedPair)
	}

	// Delete intermediate node c and run cleanup: multi-hop probe referencing c must be cleaned up.
	admin.call("DELETE", "/agents/"+c.ID, nil, 204, nil)
	if err := db.CleanupDeletedAgents(ctx); err != nil {
		t.Fatal(err)
	}
	alice.call("GET", "/dashboard/probes", nil, 200, &listAfter)
	for _, p := range listAfter.Pairs {
		for _, ep := range p.Nodes {
			if ep.AgentID == c.ID {
				t.Fatalf("expected multi-hop probe referencing deleted intermediate agent to be cleaned up, got %+v", p)
			}
		}
	}
}

func TestDashboardProbeChainABCDExtension(t *testing.T) {
	db, ctx, admin, alice, _ := newConfigScopeAPIFixture(t)
	a, _ := ownedConfigScopeAPIAgent(t, ctx, db, admin, "chain-a")
	b, _ := ownedConfigScopeAPIAgent(t, ctx, db, admin, "chain-b")
	c, _ := ownedConfigScopeAPIAgent(t, ctx, db, admin, "chain-c")
	d, _ := ownedConfigScopeAPIAgent(t, ctx, db, admin, "chain-d")
	addrs := []string{"192.0.2.11", "192.0.2.12", "192.0.2.13", "192.0.2.14"}
	for i, agent := range []core.Agent{a, b, c, d} {
		grantConfigScopeAPIAgent(t, ctx, db, agent, alice, 5201)
		caps := core.DiagnosticCapabilities{
			Tools:     map[string]core.DiagnosticTool{"ping": {Version: "ICMP"}},
			Addresses: []string{addrs[i]},
		}
		if err := db.Heartbeat(ctx, agent.ID, core.HeartbeatRequest{Features: append(agent.Features, core.AgentFeatureNetworkDiagnostics)}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpdateDiagnosticCapabilities(ctx, agent.ID, &caps); err != nil {
			t.Fatal(err)
		}
	}
	access := acceptConfigScopeAPIInvitations(alice)
	for _, sh := range access.Shares {
		admin.call("PUT", "/agents/"+sh.AgentID+"/diagnostic-grants/"+sh.ID, map[string]bool{"enabled": true}, 204, nil)
	}
	var nodes []core.DiagnosticNode
	alice.call("GET", "/network-diagnostics/nodes", nil, 200, &nodes)
	ep := map[string]core.DiagnosticEndpoint{}
	for _, n := range nodes {
		ep[n.AgentID] = core.DiagnosticEndpoint{AgentID: n.AgentID, InstanceID: n.InstanceID, Address: n.Capabilities.Addresses[0]}
	}

	// Start with A-B and extend into A-B-C-D with explicit group_name.
	createReq := core.DashboardProbePairRequest{
		Name:                "核心全程专线",
		GroupName:           "亚太核心",
		Nodes:               []core.DiagnosticEndpoint{ep[a.ID], ep[b.ID]},
		Bidirectional:       true,
		AutoEnabled:         true,
		AutoIntervalSeconds: 60,
		Parameters:          core.DiagnosticParameters{Tool: "ping", Protocol: "icmp", Count: 4, IntervalMS: 200, TimeoutMS: 1000, Size: 56},
	}
	var chain core.DashboardProbePair
	alice.call("POST", "/dashboard/probes", createReq, 201, &chain)

	extendReq := createReq
	extendReq.Nodes = []core.DiagnosticEndpoint{ep[a.ID], ep[b.ID], ep[c.ID], ep[d.ID]}
	extendReq.Revision = chain.Revision
	alice.call("PUT", "/dashboard/probes/"+chain.ID, extendReq, 200, &chain)
	if len(chain.Nodes) != 4 || chain.GroupName != "亚太核心" {
		t.Fatalf("extended chain unexpected: %+v", chain)
	}

	if err := db.RunDueDashboardProbes(ctx, time.Now().UTC().Add(time.Second)); err != nil {
		t.Fatalf("run due chain probes: %v", err)
	}
	// Run all agent polls until the multi-round A<->B<->C<->D commands complete.
	agents := []core.Agent{a, b, c, d}
	for round := 0; round < 4; round++ {
		progressed := false
		for idx, ag := range agents {
			cmds, err := db.AgentDiagnosticCommands(ctx, ag.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, cmd := range cmds {
				progressed = true
				avg := 10.0 + float64(idx+round)
				received := cmd.Parameters.Count
				if cmd.Source.AgentID == b.ID && cmd.Target.AgentID == c.ID {
					received--
				}
				raw, _ := json.Marshal(map[string]any{
					"sent": cmd.Parameters.Count, "received": received, "loss_percent": 0, // Counters override stale percentages.
					"min_ms": avg - 2, "avg_ms": avg, "max_ms": avg + 2, "stdev_ms": 0.8, "reached": true,
				})
				if err := db.CompleteDiagnosticCommand(ctx, ag.ID, core.DiagnosticResult{
					ID: cmd.ID, State: "succeeded", Cleaned: true, Output: raw,
				}); err != nil {
					t.Fatal(err)
				}
			}
		}
		if !progressed {
			break
		}
	}

	var listAfter core.DashboardProbeListResponse
	alice.call("GET", "/dashboard/probes", nil, 200, &listAfter)
	if len(listAfter.Pairs) != 1 || listAfter.Pairs[0].Latest == nil || len(listAfter.Pairs[0].Latest.Hops) != 3 {
		t.Fatalf("expected 3 measured hops on latest chain sample: %+v", listAfter.Pairs)
	}
	sample := listAfter.Pairs[0].Latest
	if sample.Forward == nil || sample.Reverse == nil || !sample.Forward.Reached || !sample.Reverse.Reached {
		t.Fatalf("expected bidirectional aggregated forward/reverse chain metrics: %+v", sample)
	}
	if sample.Forward.LossPercent != 25 || sample.Hops[1].Forward.LossPercent != 25 || sample.Reverse.LossPercent != 0 {
		t.Fatalf("expected combined forward chain loss 25%%, got %+v", sample.Forward)
	}

	for _, suffix := range []string{"", "&hop=1"} {
		var history core.DashboardProbeHistoryResponse
		alice.call("GET", "/dashboard/probes/"+chain.ID+"/history?range=1h"+suffix, nil, 200, &history)
		stats := history.Summary
		if stats.Forward == nil || stats.Reverse == nil || stats.Forward.LossPercent != 25 || stats.Reverse.LossPercent != 0 {
			t.Fatalf("directional history disagrees with latest sample (%s): %+v", suffix, stats)
		}
	}

	// A separate route can complete entirely from fresh physical receipts,
	// with its own history but no task or newly dispatched work.
	subset := createReq
	subset.GroupName = "复用同一双向跳段"
	subset.AutoEnabled = false
	var reused core.DashboardProbePair
	alice.call("POST", "/dashboard/probes", subset, 201, &reused)
	alice.call("POST", "/dashboard/probes/"+reused.ID+"/run", nil, 201, &reused)
	if reused.Latest == nil || reused.Latest.State != "succeeded" || reused.LastSessionID == listAfter.Pairs[0].LastSessionID ||
		reused.Latest.Forward == nil || reused.Latest.Forward.AvgMS == nil || *reused.Latest.Forward.AvgMS != *sample.Hops[0].Forward.AvgMS ||
		reused.Latest.Reverse == nil || reused.Latest.Reverse.AvgMS == nil || *reused.Latest.Reverse.AvgMS != *sample.Hops[0].Reverse.AvgMS {
		t.Fatalf("fully reused route did not get its own bidirectional sample: %+v", reused.Latest)
	}
	alice.call("GET", "/tasks/"+reused.LastSessionID+"?view=status", nil, 404, nil)
	var reusedSession core.DiagnosticSession
	alice.call("GET", "/network-diagnostics/"+reused.LastSessionID, nil, 200, &reusedSession)
	if len(reusedSession.DispatchedHops) != 0 || len(reusedSession.Results) != 2 {
		t.Fatalf("fully reused route should not dispatch any work: %+v", reusedSession)
	}

	// A-B-D reuses A-B in both directions but still physically dispatches B-D.
	partial := subset
	partial.GroupName = "只复用第一跳"
	partial.Nodes = []core.DiagnosticEndpoint{ep[a.ID], ep[b.ID], ep[d.ID]}
	var mixed core.DashboardProbePair
	alice.call("POST", "/dashboard/probes", partial, 201, &mixed)
	alice.call("POST", "/dashboard/probes/"+mixed.ID+"/run", nil, 201, &mixed)
	var mixedSession core.DiagnosticSession
	receipt := json.RawMessage(`{"sent":4,"received":4,"loss_percent":0,"avg_ms":21,"reached":true}`)
	for _, agent := range agents {
		cmds, err := db.AgentDiagnosticCommands(ctx, agent.ID)
		if err != nil {
			t.Fatal(err)
		}
		want := agent.ID == b.ID || agent.ID == d.ID
		if (len(cmds) == 1) != want || len(cmds) > 1 {
			t.Fatalf("expected only B-D to dispatch, got %+v for %s", cmds, agent.ID)
		}
		for _, cmd := range cmds {
			if cmd.SessionID != mixed.LastSessionID || cmd.Target.AgentID == a.ID {
				t.Fatalf("shared hop incorrectly dispatched: %+v", cmd)
			}
			if err := db.CompleteDiagnosticCommand(ctx, agent.ID, core.DiagnosticResult{
				ID: cmd.ID, State: "succeeded", Cleaned: true, Output: receipt,
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	alice.call("GET", "/network-diagnostics/"+mixed.LastSessionID, nil, 200, &mixedSession)
	if mixedSession.State != "succeeded" || len(mixedSession.DispatchedHops) != 2 || len(mixedSession.Results) != 4 {
		t.Fatalf("mixed run did not combine its two fresh receipts and two reused receipts: %+v", mixedSession)
	}

	// Changing parameters or authorization must not pick up a cached result.
	different := subset
	different.GroupName = "不同探测参数"
	different.Parameters.Count++
	var fresh core.DashboardProbePair
	alice.call("POST", "/dashboard/probes", different, 201, &fresh)
	alice.call("POST", "/dashboard/probes/"+fresh.ID+"/run", nil, 201, &fresh)
	if fresh.ActiveState == "" || fresh.Latest != nil {
		t.Fatalf("different parameters incorrectly reused results: %+v", fresh)
	}
	alice.call("POST", "/dashboard/probes/"+fresh.ID+"/stop", nil, 200, nil)
	for _, agent := range agents[:2] {
		cmds, err := db.AgentDiagnosticCommands(ctx, agent.ID)
		if err != nil || len(cmds) != 1 || cmds[0].Role != "stop" {
			t.Fatalf("fresh run did not stop cleanly: %+v %v", cmds, err)
		}
		if err := db.CompleteDiagnosticCommand(ctx, agent.ID, core.DiagnosticResult{
			ID: cmds[0].ID, State: "canceled", Cleaned: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	key, _ := testCreateBusinessKey(t, alice, []core.Permission{core.PermissionAgentsRead, core.PermissionTasksRead, core.PermissionTasksExecute})
	subset.GroupName = "独立密钥不复用"
	fresh = core.DashboardProbePair{}
	key.call("POST", "/dashboard/probes", subset, 201, &fresh)
	key.call("POST", "/dashboard/probes/"+fresh.ID+"/run", nil, 201, &fresh)
	if fresh.ActiveState == "" || fresh.Latest != nil {
		t.Fatalf("different API authorization incorrectly reused results: %+v", fresh)
	}
}

func TestDashboardProbeFollowsIPv6BeforeCapabilitiesRefresh(t *testing.T) {
	db, ctx, _, owner, _ := newConfigScopeAPIFixture(t)
	left, _ := ownedConfigScopeAPIAgent(t, ctx, db, owner, "changing-prefix")
	right, _ := ownedConfigScopeAPIAgent(t, ctx, db, owner, "peer")
	const oldIP, newIP, peerIP = "2001:4860:1::1", "2001:4860:2::1", "2001:4860:3::1"
	metrics := func(ip string) core.HostMetrics {
		return core.HostMetrics{PublicIPv6: ip, NetworkInterfaces: []core.HostNetworkInterface{{Name: "eth0", Addresses: []string{ip}}}}
	}
	nodes := []core.DiagnosticEndpoint{
		{AgentID: left.ID, Address: oldIP, UseNodeIP: true},
		{AgentID: right.ID, Address: peerIP, UseNodeIP: true},
	}
	for _, node := range nodes {
		m := metrics(node.Address)
		if err := db.Heartbeat(ctx, node.AgentID, core.HeartbeatRequest{Features: []string{core.AgentFeatureNetworkDiagnostics}, Metrics: &m}); err != nil {
			t.Fatal(err)
		}
		caps := core.DiagnosticCapabilities{Addresses: []string{node.Address}, Tools: map[string]core.DiagnosticTool{"ping": {Version: "ICMP"}}}
		if err := db.UpdateDiagnosticCapabilities(ctx, node.AgentID, &caps); err != nil {
			t.Fatal(err)
		}
	}
	var pair core.DashboardProbePair
	owner.call("POST", "/dashboard/probes", core.DashboardProbePairRequest{
		GroupName: "dynamic-v6", Nodes: nodes, Bidirectional: true, AutoEnabled: true,
	}, 201, &pair)
	// Neither the current NIC nor the previously saved literal can replace a
	// missing Agent probe, even if the new interface is publicly routable.
	missing := metrics(newIP)
	missing.PublicIPv6 = ""
	if err := db.UpdateAgentMetrics(ctx, left.ID, missing); err != nil {
		t.Fatal(err)
	}
	var unavailable core.DashboardProbeListResponse
	owner.call("GET", "/dashboard/probes", nil, 200, &unavailable)
	if got := unavailable.Pairs[0]; got.Availability.Ready || got.Chain[0].Address != "" {
		t.Fatalf("missing probe fell back to a NIC: %+v", got.Chain)
	}
	owner.call("POST", "/dashboard/probes/"+pair.ID+"/run", nil, 400, nil)
	// The metrics frame can arrive well before the next capability heartbeat.
	if err := db.UpdateAgentMetrics(ctx, left.ID, metrics(newIP)); err != nil {
		t.Fatal(err)
	}
	if err := db.RunDueDashboardProbes(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ agent, source, target string }{{left.ID, newIP, peerIP}, {right.ID, peerIP, newIP}} {
		commands, err := db.AgentDiagnosticCommands(ctx, want.agent)
		if err != nil || len(commands) != 1 || commands[0].Source.Address != want.source || commands[0].Target.Address != want.target {
			t.Fatalf("wanted %s -> %s, got %+v, %v", want.source, want.target, commands, err)
		}
		if err := db.CompleteDiagnosticCommand(ctx, want.agent, core.DiagnosticResult{
			ID: commands[0].ID, State: "succeeded", Cleaned: true, At: time.Now().UTC(), Output: json.RawMessage(`{"sent":5,"received":5,"avg_ms":2}`),
		}); err != nil {
			t.Fatal(err)
		}
	}
	var list core.DashboardProbeListResponse
	owner.call("GET", "/dashboard/probes", nil, 200, &list)
	got := list.Pairs[0]
	if got.Nodes[0].Address != oldIP || got.Chain[0].Address != newIP || got.Latest == nil || !got.Latest.Forward.Reached || !got.Latest.Reverse.Reached {
		t.Fatalf("saved family and live path diverged: %+v", got)
	}
}

func TestDashboardProbeMultiIPSelectionAndRotation(t *testing.T) {
	db, ctx, _, owner, _ := newConfigScopeAPIFixture(t)
	source, _ := ownedConfigScopeAPIAgent(t, ctx, db, owner, "multi-source")
	target, _ := ownedConfigScopeAPIAgent(t, ctx, db, owner, "multi-target")
	agents := []core.Agent{source, target}
	primary := []string{"198.35.26.96", "93.184.216.34"}
	secondary := []string{"8.8.8.8", "9.9.9.9"}
	report := func(i int, multi bool) {
		t.Helper()
		locals := []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"}
		m := core.HostMetrics{PublicIPv4: primary[i], PublicIPv4Source: core.PublicIPProbeSourceControlPlane,
			NetworkInterfaces: []core.HostNetworkInterface{{Name: "eth0", Addresses: locals}},
			PublicIPBindings:  []core.PublicIPBinding{{Address: primary[i], LocalAddress: locals[0]}},
		}
		if multi {
			m.PublicIPBindings = append(m.PublicIPBindings, core.PublicIPBinding{Address: secondary[i], LocalAddress: locals[1]})
		}
		if err := db.HeartbeatWithPublicIPProbeTrust(ctx, agents[i].ID, core.HeartbeatRequest{Features: []string{core.AgentFeatureNetworkDiagnostics, core.AgentFeatureManagedPublicIPProbe}, Metrics: &m}, store.PublicIPProbeTrust{ControlPlaneIPv4: true}); err != nil {
			t.Fatal(err)
		}
		caps := core.DiagnosticCapabilities{Tools: map[string]core.DiagnosticTool{"ping": {Version: "ICMP"}}, Addresses: locals}
		if err := db.UpdateDiagnosticCapabilities(ctx, agents[i].ID, &caps); err != nil {
			t.Fatal(err)
		}
	}
	report(0, true)
	report(1, true)
	var nodes []core.DiagnosticNode
	owner.call("GET", "/network-diagnostics/nodes", nil, 200, &nodes)
	if len(nodes) != 2 {
		t.Fatalf("unexpected nodes: %+v", nodes)
	}
	for _, n := range nodes {
		i := slices.IndexFunc(agents, func(a core.Agent) bool { return a.ID == n.AgentID })
		if i < 0 || !slices.Equal(n.NodeIPs, []core.NodeIP{{Address: primary[i], Source: "probe"}, {Address: secondary[i], Source: "probe"}}) {
			t.Fatalf("incorrect egress candidates: %+v", n)
		}
	}
	req := core.DashboardProbePairRequest{GroupName: "Multi-IP", Bidirectional: true, Nodes: []core.DiagnosticEndpoint{
		{AgentID: source.ID, Address: secondary[0], UseNodeIP: true}, {AgentID: target.ID, Address: secondary[1], UseNodeIP: true},
	}}
	var pair core.DashboardProbePair
	owner.call("POST", "/dashboard/probes", req, 201, &pair)
	path := "/dashboard/probes/" + pair.ID
	owner.call("POST", path+"/run", nil, 201, &pair)
	for i, a := range agents {
		commands, err := db.AgentDiagnosticCommands(ctx, a.ID)
		if err != nil || len(commands) != 1 || commands[0].Source.Address != "10.0.0.2" || commands[0].Target.Address != secondary[1-i] {
			t.Fatalf("wrong bound command %d: %+v %v", i, commands, err)
		}
	}
	req.Revision = pair.Revision
	req.Nodes[0].Address = primary[0]
	var edited core.DashboardProbePair
	owner.call("PUT", path, req, 200, &edited)
	if edited.LastSessionID != "" || edited.Chain[0].Address != primary[0] || edited.Chain[1].Address != secondary[1] {
		t.Fatalf("switching a live IP reused the old path: %+v", edited)
	}
	for _, multi := range []bool{false, true} {
		report(1, multi)
		var list core.DashboardProbeListResponse
		owner.call("GET", "/dashboard/probes", nil, 200, &list)
		want := primary[1]
		if multi {
			want = secondary[1]
		}
		if len(list.Pairs) != 1 || list.Pairs[0].Chain[1].Address != want {
			t.Fatalf("withdrawal or recovery failed: %+v", list.Pairs)
		}
	}
}

func TestDashboardProbeFollowsConfiguredNodeIPBehindNAT(t *testing.T) {
	db, ctx, admin, owner, other := newConfigScopeAPIFixture(t)
	source, _ := ownedConfigScopeAPIAgent(t, ctx, db, owner, "private-source")
	target, _ := ownedConfigScopeAPIAgent(t, ctx, db, owner, "private-target")
	locals := []string{"172.24.107.4", "172.26.76.13"}
	public := []string{"93.184.216.34", "198.35.26.96"}
	agents := []core.Agent{source, target}
	report := func(i int, address string) {
		t.Helper()
		agent := agents[i]
		metrics := core.HostMetrics{
			PublicIPv4:        address,
			NetworkInterfaces: []core.HostNetworkInterface{{Name: "eth0", Addresses: []string{locals[i]}}},
		}
		if err := db.Heartbeat(ctx, agent.ID, core.HeartbeatRequest{
			Features: []string{core.AgentFeatureNetworkDiagnostics}, Metrics: &metrics,
		}); err != nil {
			t.Fatal(err)
		}
		caps := core.DiagnosticCapabilities{
			Tools: map[string]core.DiagnosticTool{"ping": {Version: "ICMP"}}, Addresses: []string{locals[i]},
		}
		if err := db.UpdateDiagnosticCapabilities(ctx, agent.ID, &caps); err != nil {
			t.Fatal(err)
		}
	}
	for i := range agents {
		report(i, public[i])
	}
	sourcePath := "/agents/" + source.ID + "/client-address"
	other.call("PUT", sourcePath, map[string]string{"ip_source": "probe"}, 404, nil)
	owner.call("PUT", sourcePath, map[string]string{"ip_source": "interface"}, 400, nil)
	owner.call("PUT", sourcePath, map[string]string{"ip_source": "probe"}, 200, nil)

	var nodes []core.DiagnosticNode
	owner.call("GET", "/network-diagnostics/nodes", nil, 200, &nodes)
	for _, n := range nodes {
		i := slices.IndexFunc(agents, func(a core.Agent) bool { return a.ID == n.AgentID })
		if i < 0 {
			continue
		}
		if len(n.NodeIPs) != 1 || n.NodeIPs[0].Address != public[i] || len(n.Capabilities.Addresses) != 1 || n.Capabilities.Addresses[0] != locals[i] {
			t.Fatalf("node public IP and bind address were not distinct: %+v", n)
		}
	}
	input := core.DashboardProbePairRequest{
		GroupName: "NAT topology", Bidirectional: true,
		Nodes: []core.DiagnosticEndpoint{
			{AgentID: source.ID, Address: public[0], UseNodeIP: true},
			{AgentID: target.ID, Address: public[1], UseNodeIP: true},
		},
	}
	var pair core.DashboardProbePair
	owner.call("POST", "/dashboard/probes", input, 201, &pair)
	pairPath := "/dashboard/probes/" + pair.ID
	report(1, public[0])
	var list core.DashboardProbeListResponse
	owner.call("GET", "/dashboard/probes", nil, 200, &list)
	if len(list.Pairs) != 1 || list.Pairs[0].Availability.Ready {
		t.Fatalf("a shared public IP must not be measured as a node-to-node hop: %+v", list)
	}
	owner.call("POST", pairPath+"/run", nil, 400, nil)
	revisedIP := "1.1.1.1"
	report(1, revisedIP)
	// The private address can change independently of the public NAT IP.
	locals[1] = "172.26.76.14"
	if err := db.UpdateAgentMetrics(ctx, target.ID, core.HostMetrics{
		PublicIPv4: revisedIP, NetworkInterfaces: []core.HostNetworkInterface{{Name: "eth0", Addresses: []string{locals[1]}}},
	}); err != nil {
		t.Fatal(err)
	}
	owner.call("POST", pairPath+"/run", nil, 201, &pair)
	if !pair.Availability.Ready || pair.Chain[1].Address != revisedIP {
		t.Fatalf("saved route did not follow the new node address: %+v", pair)
	}
	for i, agent := range agents {
		cmds, err := db.AgentDiagnosticCommands(ctx, agent.ID)
		targetIP := revisedIP
		if i == 1 {
			targetIP = public[0]
		}
		if err != nil || len(cmds) != 1 || cmds[0].Source.Address != locals[i] || cmds[0].Target.Address != targetIP {
			t.Fatalf("unexpected probe command on agent %d: %+v %v", i, cmds, err)
		}
	}
	var session core.DiagnosticSession
	owner.call("GET", "/network-diagnostics/"+pair.LastSessionID, nil, 200, &session)
	if len(session.BindAddresses) != 0 || session.Request.Nodes[1].Address != revisedIP {
		t.Fatalf("public diagnostic response has wrong addresses: %+v", session)
	}
	input.Name = "Updated note"
	input.Revision = pair.Revision
	input.Nodes[1].Address = revisedIP
	owner.call("PUT", pairPath, input, 200, &pair)
	if pair.LastSessionID != session.ID || !pair.Availability.Running {
		t.Fatalf("editing a following hop in the same address family interrupted its current run: %+v", pair)
	}

	// A client access preference must not redirect a diagnostic probe.
	admin.call("PUT", sourcePath, map[string]string{"ip_source": "interface", "ip_interface": "eth0"}, 200, nil)
	owner.call("GET", "/dashboard/probes", nil, 200, &list)
	if len(list.Pairs) != 1 || !list.Pairs[0].Availability.Ready || list.Pairs[0].Chain[0].Address != public[0] {
		t.Fatalf("client interface mode changed the probe endpoint: %+v", list)
	}
	owner.call("PUT", sourcePath, map[string]string{"ip_source": "auto"}, 200, nil)
	owner.call("GET", "/dashboard/probes", nil, 200, &list)
	if !list.Pairs[0].Availability.Ready || list.Pairs[0].Chain[0].Address != public[0] {
		t.Fatalf("automatic mode did not restore the probe address: %+v", list.Pairs[0])
	}
}

func TestTopologyProbeReceiptReplayAcrossWSSReconnect(t *testing.T) {
	db, ctx, admin, _ := newConfigScopeAccounts(t)
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	httpServer := httptest.NewServer(admin.handler)
	defer httpServer.Close()
	var points []core.DiagnosticEndpoint
	var middleKey ed25519.PrivateKey
	var middleCaps *core.DiagnosticCapabilities
	features := []string{core.AgentFeatureNetworkDiagnostics, core.AgentFeatureIndependentTopologyPing}
	for i, name := range []string{"receipt-a", "receipt-b", "receipt-c"} {
		agent, key := enrollWSSAgentForUser(t, ctx, admin, db, name, features)
		address := []string{"192.0.2.10", "192.0.2.20", "192.0.2.30"}[i]
		if i == 1 {
			middleKey = key
		}
		caps := &core.DiagnosticCapabilities{
			Addresses: []string{address},
			Tools:     map[string]core.DiagnosticTool{"ping": {Version: "ICMP"}},
		}
		if err := db.Heartbeat(ctx, agent.ID, core.HeartbeatRequest{Features: features}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpdateDiagnosticCapabilities(ctx, agent.ID, caps); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			middleCaps = caps
		}
		points = append(points, core.DiagnosticEndpoint{AgentID: agent.ID, Address: address})
	}
	var pair core.DashboardProbePair
	admin.call("POST", "/dashboard/probes", core.DashboardProbePairRequest{
		GroupName: "Receipt replay", Nodes: points, Bidirectional: true,
	}, 201, &pair)
	path := "/dashboard/probes/" + pair.ID
	admin.call("POST", path+"/run", nil, 201, &pair)
	middle := points[1].AgentID

	connect := func() (*websocket.Conn, <-chan wssWireFrame) {
		conn := dialPolicySocket(t, ctx, httpServer.URL, middle, middleKey)
		t.Cleanup(func() { _ = conn.CloseNow() })
		frames := startWSSFrameReader(ctx, conn)
		if hello := readWSSFrameType(t, frames, core.WireHello, 5*time.Second); !hello.TopologyProbeReceipts {
			t.Fatal("controller did not negotiate durable topology receipts")
		}
		hb := core.WireMessage{Type: core.WireHeartbeat, Heartbeat: &core.HeartbeatRequest{Features: features, Diagnostics: middleCaps}}
		if err := wsjson.Write(ctx, conn, hb); err != nil {
			t.Fatal(err)
		}
		return conn, frames
	}
	write := func(conn *websocket.Conn, typ string, result core.DiagnosticResult) {
		t.Helper()
		if err := wsjson.Write(ctx, conn, core.WireMessage{Type: typ, DiagnosticResult: &result}); err != nil {
			t.Fatal(err)
		}
	}
	assertAck := func(frames <-chan wssWireFrame, result core.DiagnosticResult) {
		t.Helper()
		ack := readWSSFrameType(t, frames, core.WireTopologyProbeAck, 5*time.Second).TopologyProbeAck
		if ack == nil || ack.ID != result.ID || ack.Sequence != result.Sequence {
			t.Fatalf("acknowledgment = %+v, want %s sequence %d", ack, result.ID, result.Sequence)
		}
	}
	resultOf := func(cmd core.DiagnosticCommand) core.DiagnosticResult {
		return core.DiagnosticResult{ID: cmd.ID, State: "succeeded", Cleaned: true, Sequence: 2,
			Output: json.RawMessage(`{"sent":5,"received":5,"avg_ms":12,"loss_percent":0}`)}
	}
	conn, frames := connect()
	msg := readWSSFrameType(t, frames, core.WireDiagnostics, 5*time.Second)
	if len(msg.Diagnostics) != 1 || !msg.Diagnostics[0].TopologyPing {
		t.Fatalf("initial middle-node dispatch: %+v", msg.Diagnostics)
	}
	first := resultOf(msg.Diagnostics[0])
	write(conn, core.WireTopologyProbeReceipt, first)
	assertAck(frames, first)
	// The Agent has not marked the receipt acknowledged in its journal.
	// On reconnect it must safely replay it, even after this hop left
	// the runnable set and a later hop from the same node was issued.
	_ = conn.CloseNow()
	conn, frames = connect()
	msg = readWSSFrameType(t, frames, core.WireDiagnostics, 5*time.Second)
	if len(msg.Diagnostics) != 1 || msg.Diagnostics[0].ID == first.ID {
		t.Fatalf("next middle-node dispatch: %+v", msg.Diagnostics)
	}
	second := resultOf(msg.Diagnostics[0])
	write(conn, core.WireDiagnosticResult, first) // Mixed-version/legacy replay.
	write(conn, core.WireTopologyProbeReceipt, first)
	assertAck(frames, first)
	write(conn, core.WireTopologyProbeReceipt, second)
	assertAck(frames, second)

	for i, p := range points {
		if i == 1 {
			continue
		}
		commands, err := db.AgentDiagnosticCommands(ctx, p.AgentID)
		if err != nil || len(commands) != 1 {
			t.Fatalf("endpoint commands: %+v, %v", commands, err)
		}
		if err = db.CompleteTopologyProbeReceipt(ctx, p.AgentID, resultOf(commands[0])); err != nil {
			t.Fatal(err)
		}
	}
	write(conn, core.WireTopologyProbeReceipt, second)
	assertAck(frames, second)
	var probes core.DashboardProbeListResponse
	admin.call("GET", "/dashboard/probes", nil, 200, &probes)
	if len(probes.Pairs) != 1 || probes.Pairs[0].Latest == nil || len(probes.Pairs[0].History) != 1 ||
		probes.Pairs[0].Latest.Forward.Outcome != core.DashboardProbeReachable ||
		probes.Pairs[0].Latest.Reverse.Outcome != core.DashboardProbeReachable {
		t.Fatalf("replay did not converge to a single reachable sample: %+v", probes.Pairs)
	}
}

func TestDashboardProbeDualStackRelayAndNATTools(t *testing.T) {
	db, ctx, admin, alice, bob := newConfigScopeAPIFixture(t)
	const (
		leftIP   = "93.184.216.34"
		relayIP  = "198.35.26.96"
		rightIP  = "8.8.4.4"
		relayV6  = "2001:4860:4860::8844"
		rightV6  = "2001:4860:4860::8888"
		relayNIC = "100.64.19.34"
	)
	left, _ := ownedConfigScopeAPIAgent(t, ctx, db, alice, "v4-only")
	relay, _ := ownedConfigScopeAPIAgent(t, ctx, db, admin, "dual-stack")
	right, _ := ownedConfigScopeAPIAgent(t, ctx, db, alice, "dual-target")
	grantConfigScopeAPIAgent(t, ctx, db, relay, alice, 5201)
	var instance string
	for _, share := range acceptConfigScopeAPIInvitations(alice).Shares {
		if share.AgentID == relay.ID {
			instance = share.ID
		}
	}
	grantPath := "/agents/" + relay.ID + "/diagnostic-grants/" + instance
	admin.call("PUT", grantPath, map[string]bool{"enabled": true}, 204, nil)
	report := func(agent core.Agent, public4, public6 string, locals ...string) {
		t.Helper()
		metrics := core.HostMetrics{PublicIPv4: public4, PublicIPv6: public6,
			NetworkInterfaces: []core.HostNetworkInterface{{Name: "eth0", Addresses: locals}}}
		if err := db.Heartbeat(ctx, agent.ID, core.HeartbeatRequest{Features: []string{core.AgentFeatureNetworkDiagnostics}, Metrics: &metrics}); err != nil {
			t.Fatal(err)
		}
		caps := core.DiagnosticCapabilities{Addresses: locals, Tools: map[string]core.DiagnosticTool{"ping": {Version: "ICMP"}, "iperf3": {Version: "3.18"}}}
		if err := db.UpdateDiagnosticCapabilities(ctx, agent.ID, &caps); err != nil {
			t.Fatal(err)
		}
	}
	report(left, leftIP, "", leftIP)
	report(relay, relayIP, relayV6, relayNIC, relayV6)
	report(right, rightIP, rightV6, rightIP, rightV6)
	key, _ := testCreateBusinessKey(t, alice, []core.Permission{core.PermissionAgentsRead, core.PermissionTasksRead, core.PermissionTasksExecute})
	input := core.DashboardProbePairRequest{GroupName: "dual stack", Bidirectional: true, Nodes: []core.DiagnosticEndpoint{
		{AgentID: left.ID, Address: leftIP, UseNodeIP: true},
		{AgentID: relay.ID, InstanceID: instance, Address: relayIP, UseNodeIP: true, NextAddress: relayV6, NextUseNodeIP: true},
		{AgentID: right.ID, Address: rightV6, UseNodeIP: true},
	}}
	var pair core.DashboardProbePair
	key.call("POST", "/dashboard/probes", input, 201, &pair)
	path := "/dashboard/probes/" + pair.ID
	if !pair.Availability.Ready || pair.Chain[1].Address != relayIP || pair.Chain[1].NextAddress != relayV6 {
		t.Fatalf("mixed chain not ready: %+v", pair)
	}
	// A family disappearing on only one segment must not rewrite saved preferences.
	report(right, rightIP, "", rightIP)
	var list core.DashboardProbeListResponse
	alice.call("GET", "/dashboard/probes", nil, 200, &list)
	changed := list.Pairs[0]
	if !changed.Availability.Ready || changed.Chain[1].NextAddress != relayIP || changed.Chain[2].Address != rightIP || changed.Nodes[1].NextAddress != relayV6 {
		t.Fatalf("fallback changed the saved relay: %+v", changed)
	}
	report(relay, relayIP, "", relayNIC)
	report(right, "", rightV6, rightV6)
	alice.call("GET", "/dashboard/probes", nil, 200, &list)
	if unavailable := list.Pairs[0].Availability; unavailable.Ready || !strings.HasPrefix(unavailable.Reason, "第 2 段") ||
		list.Pairs[0].Chain[1].NextAddressError != unavailable.Reason || list.Pairs[0].Chain[0].NextAddressError != "" {
		t.Fatalf("missing family not attributed to its segment: %+v", unavailable)
	}
	key.call("POST", path+"/run", nil, 400, nil)
	report(relay, relayIP, relayV6, relayNIC, relayV6)
	report(right, rightIP, rightV6, rightIP, rightV6)
	key.call("POST", path+"/run", nil, 201, &pair)
	complete := func(agentID, source, target string) {
		t.Helper()
		commands, err := db.AgentDiagnosticCommands(ctx, agentID)
		if err != nil || len(commands) != 1 {
			t.Fatalf("commands: %+v %v", commands, err)
		}
		cmd := commands[0]
		if cmd.Source.Address != source || cmd.Target.Address != target || cmd.Source.NextAddress != "" || cmd.Target.NextAddress != "" || cmd.Source.UseNodeIP || cmd.Target.UseNodeIP {
			t.Fatalf("expected %s to %s: %+v", source, target, cmd)
		}
		if err := db.CompleteDiagnosticCommand(ctx, agentID, core.DiagnosticResult{ID: cmd.ID, State: "succeeded", Cleaned: true, At: time.Now().UTC(), Output: json.RawMessage(`{"sent":5,"received":5,"avg_ms":2}`)}); err != nil {
			t.Fatal(err)
		}
	}
	complete(left.ID, leftIP, relayIP)
	complete(relay.ID, relayNIC, leftIP)
	complete(relay.ID, relayV6, rightV6)
	complete(right.ID, rightV6, relayV6)
	var history core.DashboardProbeHistoryResponse
	key.call("GET", path+"/history?range=1h&hop=1", nil, 200, &history)
	if history.Summary.Forward == nil || history.Summary.Reverse == nil || history.Summary.SampleCount != 1 {
		t.Fatalf("missing relay measurements: %+v", history.Summary)
	}
	params := diagnosticTestParameters()
	params.Tool = "ping"
	request := core.DiagnosticRequest{RequestID: "nat-tools", Node1: input.Nodes[0], Node2: input.Nodes[1].SegmentEndpoint(false), Parameters: params, Bidirectional: true}
	bad := request
	bad.Node2.Address = "8.8.8.8"
	key.call("POST", "/network-diagnostics", bad, 400, nil)
	bad = request
	bad.Node2.InstanceID = ""
	key.call("POST", "/network-diagnostics", bad, 403, nil)
	var session core.DiagnosticSession
	key.call("POST", "/network-diagnostics", request, 201, &session)
	if len(session.BindAddresses) != 0 || session.Request.Node2.Address != relayIP {
		t.Fatal("public diagnostic response exposed the NAT binding")
	}
	key.call("POST", "/network-diagnostics", request, 201, nil)
	bob.call("GET", "/network-diagnostics/"+session.ID, nil, 404, nil)
	complete(left.ID, leftIP, relayIP)
	complete(relay.ID, relayNIC, leftIP)
	request.RequestID = "custom-nat"
	request.TargetMode = "ip"
	request.Node1 = request.Node2
	request.Node2 = core.DiagnosticEndpoint{Address: rightIP}
	request.Bidirectional = false
	key.call("POST", "/network-diagnostics", request, 201, nil)
	complete(relay.ID, relayNIC, rightIP)
	request.RequestID = "nat-self"
	request.Node2.Address = relayNIC
	key.call("POST", "/network-diagnostics", request, 400, nil)

	request = core.DiagnosticRequest{RequestID: "nat-server", Node1: input.Nodes[0], Node2: input.Nodes[1].SegmentEndpoint(false), Parameters: params}
	request.Parameters.Tool, request.Parameters.Protocol = "iperf3", "tcp"
	key.call("POST", "/network-diagnostics", request, 201, nil)
	commands, err := db.AgentDiagnosticCommands(ctx, relay.ID)
	if err != nil || len(commands) != 1 || commands[0].Role != "server" || commands[0].Source.Address != relayNIC {
		t.Fatalf("iperf3 server must bind locally: %+v %v", commands, err)
	}
	admin.call("PUT", grantPath, map[string]any{"enabled": false, "revision": 1}, 204, nil)
	list = core.DashboardProbeListResponse{}
	alice.call("GET", "/dashboard/probes", nil, 200, &list)
	if revoked := list.Pairs[0].Chain[1]; revoked.Granted || revoked.Address != "" || revoked.NextAddress != "" {
		t.Fatalf("revoked relay exposed current addresses: %+v", revoked)
	}
}

func TestDashboardProbeAutoGroupNameFollowsNodeNamesAndIsolation(t *testing.T) {
	db, ctx, admin, alice, bob := newConfigScopeAPIFixture(t)
	hk, _ := ownedConfigScopeAPIAgent(t, ctx, db, admin, "Akari HK")
	sg, _ := ownedConfigScopeAPIAgent(t, ctx, db, admin, "Akari SG")
	for i, agent := range []core.Agent{hk, sg} {
		grantConfigScopeAPIAgent(t, ctx, db, agent, alice, 5201)
		grantConfigScopeAPIAgent(t, ctx, db, agent, bob, 5202)
		caps := core.DiagnosticCapabilities{
			Tools:     map[string]core.DiagnosticTool{"ping": {Version: "ICMP"}},
			Addresses: []string{[]string{"192.0.2.11", "192.0.2.22"}[i]},
		}
		if err := db.Heartbeat(ctx, agent.ID, core.HeartbeatRequest{Features: append(agent.Features, core.AgentFeatureNetworkDiagnostics)}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpdateDiagnosticCapabilities(ctx, agent.ID, &caps); err != nil {
			t.Fatal(err)
		}
	}
	for _, user := range []configScopeAPIClient{alice, bob} {
		access := acceptConfigScopeAPIInvitations(user)
		for _, sh := range access.Shares {
			admin.call("PUT", "/agents/"+sh.AgentID+"/diagnostic-grants/"+sh.ID, map[string]bool{"enabled": true}, 204, nil)
		}
	}
	endpointsFor := func(client configScopeAPIClient) map[string]core.DiagnosticEndpoint {
		var nodes []core.DiagnosticNode
		client.call("GET", "/network-diagnostics/nodes", nil, 200, &nodes)
		out := map[string]core.DiagnosticEndpoint{}
		for _, n := range nodes {
			out[n.AgentID] = core.DiagnosticEndpoint{AgentID: n.AgentID, InstanceID: n.InstanceID, Address: n.Capabilities.Addresses[0]}
		}
		return out
	}
	aliceEp := endpointsFor(alice)
	bobEp := endpointsFor(bob)

	rwKey, _ := testCreateBusinessKey(t, alice, []core.Permission{core.PermissionAgentsRead, core.PermissionTasksRead, core.PermissionTasksExecute})
	baseParams := core.DiagnosticParameters{Tool: "ping", Protocol: "icmp", Count: 5, IntervalMS: 1000, TimeoutMS: 1500, Size: 56}

	// 1. Omitted group_name creates an auto-following group from live node names.
	var auto1 core.DashboardProbePair
	rwKey.call("POST", "/dashboard/probes", core.DashboardProbePairRequest{
		Node1: aliceEp[hk.ID], Node2: aliceEp[sg.ID], Bidirectional: true,
		AutoIntervalSeconds: 60, Parameters: baseParams,
	}, 201, &auto1)
	if !auto1.GroupNameAuto || auto1.GroupName != "Akari HK ⇄ Akari SG" {
		t.Fatalf("auto1 = %+v, want Akari HK ⇄ Akari SG (auto=true)", auto1)
	}

	// 2. Second auto-named pair with identical nodes deduplicates cleanly.
	var auto2 core.DashboardProbePair
	rwKey.call("POST", "/dashboard/probes", core.DashboardProbePairRequest{
		Node1: aliceEp[hk.ID], Node2: aliceEp[sg.ID], Bidirectional: true,
		AutoIntervalSeconds: 60, Parameters: core.DiagnosticParameters{Tool: "ping", Protocol: "tcp", Count: 5, IntervalMS: 1000, TimeoutMS: 1500, Port: 443},
	}, 201, &auto2)
	if !auto2.GroupNameAuto || auto2.GroupName != "Akari HK ⇄ Akari SG (2)" {
		t.Fatalf("auto2 = %+v, want Akari HK ⇄ Akari SG (2) (auto=true)", auto2)
	}

	// 3. Custom-named group stays pinned (group_name_auto=false).
	var fixed core.DashboardProbePair
	alice.call("POST", "/dashboard/probes", core.DashboardProbePairRequest{
		GroupName: "固定核心专线", Node1: aliceEp[hk.ID], Node2: aliceEp[sg.ID], Bidirectional: true,
		AutoIntervalSeconds: 60, Parameters: baseParams,
	}, 201, &fixed)
	if fixed.GroupNameAuto || fixed.GroupName != "固定核心专线" {
		t.Fatalf("fixed = %+v", fixed)
	}

	// 4. Custom IP mode with omitted group_name uses "<source> → <target IP>".
	var extAuto core.DashboardProbePair
	alice.call("POST", "/dashboard/probes", core.DashboardProbePairRequest{
		TargetMode: "ip", Node1: aliceEp[hk.ID], Node2: core.DiagnosticEndpoint{Address: "1.1.1.1"},
		AutoIntervalSeconds: 60, Parameters: baseParams,
	}, 201, &extAuto)
	if !extAuto.GroupNameAuto || extAuto.GroupName != "Akari HK → 1.1.1.1" {
		t.Fatalf("extAuto = %+v, want Akari HK → 1.1.1.1 (auto=true)", extAuto)
	}

	// 5. Independent owner (bob) has an isolated uniqueness namespace.
	var bobAuto core.DashboardProbePair
	bob.call("POST", "/dashboard/probes", core.DashboardProbePairRequest{
		Node1: bobEp[hk.ID], Node2: bobEp[sg.ID], Bidirectional: true,
		AutoIntervalSeconds: 60, Parameters: baseParams,
	}, 201, &bobAuto)
	if !bobAuto.GroupNameAuto || bobAuto.GroupName != "Akari HK ⇄ Akari SG" {
		t.Fatalf("bobAuto = %+v, want Akari HK ⇄ Akari SG", bobAuto)
	}

	// 6. Save Alice's UI selection on auto1's name before renaming nodes.
	alice.call("PATCH", "/preferences/ui", map[string]any{
		"revision": 0,
		"values": map[string]any{
			"topology":  map[string]any{"selected_group": "Akari HK ⇄ Akari SG"},
			"dashboard": map[string]any{"topo_group": "Akari HK ⇄ Akari SG"},
		},
	}, 200, nil)

	// 7. Rename both nodes via PUT /agents/{id}/name; all auto-named groups and Alice's saved selection follow atomically.
	admin.call("PUT", "/agents/"+hk.ID+"/name", map[string]string{"name": "DataWave HK"}, 200, nil)
	admin.call("PUT", "/agents/"+sg.ID+"/name", map[string]string{"name": "Datawave SG"}, 200, nil)

	var aliceList core.DashboardProbeListResponse
	alice.call("GET", "/dashboard/probes", nil, 200, &aliceList)
	byID := map[string]core.DashboardProbePair{}
	for _, p := range aliceList.Pairs {
		byID[p.ID] = p
	}
	if got := byID[auto1.ID]; !got.GroupNameAuto || got.GroupName != "DataWave HK ⇄ Datawave SG" {
		t.Fatalf("after rename auto1 = %+v", got)
	}
	if got := byID[auto2.ID]; !got.GroupNameAuto || got.GroupName != "DataWave HK ⇄ Datawave SG (2)" {
		t.Fatalf("after rename auto2 = %+v", got)
	}
	if got := byID[fixed.ID]; got.GroupNameAuto || got.GroupName != "固定核心专线" {
		t.Fatalf("custom group changed unexpectedly: %+v", got)
	}
	if got := byID[extAuto.ID]; !got.GroupNameAuto || got.GroupName != "DataWave HK → 1.1.1.1" {
		t.Fatalf("after rename extAuto = %+v", got)
	}
	var bobList core.DashboardProbeListResponse
	bob.call("GET", "/dashboard/probes", nil, 200, &bobList)
	if len(bobList.Pairs) != 1 || bobList.Pairs[0].GroupName != "DataWave HK ⇄ Datawave SG" || !bobList.Pairs[0].GroupNameAuto {
		t.Fatalf("bob auto group did not follow rename: %+v", bobList.Pairs)
	}
	var alicePrefs struct {
		Values map[string]map[string]any `json:"values"`
	}
	alice.call("GET", "/preferences/ui", nil, 200, &alicePrefs)
	if alicePrefs.Values["topology"]["selected_group"] != "DataWave HK ⇄ Datawave SG" ||
		alicePrefs.Values["dashboard"]["topo_group"] != "DataWave HK ⇄ Datawave SG" {
		t.Fatalf("alice UI preferences did not track auto rename: %+v", alicePrefs.Values)
	}

	// 8. Updating an auto-named group to unidirectional updates the arrow automatically.
	var unidir core.DashboardProbePair
	alice.call("PUT", "/dashboard/probes/"+auto1.ID, core.DashboardProbePairRequest{
		Node1: aliceEp[hk.ID], Node2: aliceEp[sg.ID], Bidirectional: false,
		AutoIntervalSeconds: 60, Parameters: baseParams, Revision: byID[auto1.ID].Revision,
	}, 200, &unidir)
	if !unidir.GroupNameAuto || unidir.GroupName != "DataWave HK → Datawave SG" {
		t.Fatalf("unidir update = %+v", unidir)
	}

	// 9. Switching custom-named group to auto-follow by omitting group_name.
	autoTrue := true
	var switchedToAuto core.DashboardProbePair
	alice.call("PUT", "/dashboard/probes/"+fixed.ID, core.DashboardProbePairRequest{
		GroupNameAuto: &autoTrue, Node1: aliceEp[hk.ID], Node2: aliceEp[sg.ID], Bidirectional: true,
		AutoIntervalSeconds: 60, Parameters: baseParams, Revision: byID[fixed.ID].Revision,
	}, 200, &switchedToAuto)
	if !switchedToAuto.GroupNameAuto || switchedToAuto.GroupName != "DataWave HK ⇄ Datawave SG" {
		t.Fatalf("switchedToAuto = %+v", switchedToAuto)
	}

	// 10. Switching an auto-named group to a custom name pins it against future node renames.
	var pinned core.DashboardProbePair
	alice.call("PUT", "/dashboard/probes/"+unidir.ID, core.DashboardProbePairRequest{
		GroupName: "手动固定名称", Node1: aliceEp[hk.ID], Node2: aliceEp[sg.ID], Bidirectional: false,
		AutoIntervalSeconds: 60, Parameters: baseParams, Revision: unidir.Revision,
	}, 200, &pinned)
	if pinned.GroupNameAuto || pinned.GroupName != "手动固定名称" {
		t.Fatalf("pinned = %+v", pinned)
	}
	admin.call("PUT", "/agents/"+hk.ID+"/name", map[string]string{"name": "DMIT HK"}, 200, nil)
	aliceList = core.DashboardProbeListResponse{}
	alice.call("GET", "/dashboard/probes", nil, 200, &aliceList)
	afterByID := map[string]core.DashboardProbePair{}
	for _, p := range aliceList.Pairs {
		afterByID[p.ID] = p
	}
	if got := afterByID[pinned.ID]; got.GroupNameAuto || got.GroupName != "手动固定名称" {
		t.Fatalf("pinned group changed after rename: %+v", got)
	}
	if got := afterByID[auto2.ID]; !got.GroupNameAuto || got.GroupName != "DMIT HK ⇄ Datawave SG" {
		t.Fatalf("auto2 did not follow rename: %+v", got)
	}
	if got := afterByID[switchedToAuto.ID]; !got.GroupNameAuto || got.GroupName != "DMIT HK ⇄ Datawave SG (2)" {
		t.Fatalf("switchedToAuto did not follow rename cleanly: %+v", got)
	}
}

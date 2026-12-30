package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestDashboardProbeRoutesPermissionsIsolationAndDefaultsPreferences(t *testing.T) {
	db, ctx, admin, alice, bob := newConfigScopeAPIFixture(t)
	a, _ := ownedConfigScopeAPIAgent(t, ctx, db, admin, "rt-a")
	b, _ := ownedConfigScopeAPIAgent(t, ctx, db, admin, "rt-b")
	for i, agent := range []core.Agent{a, b} {
		grantConfigScopeAPIAgent(t, ctx, db, agent, alice, 5201)
		caps := core.DiagnosticCapabilities{
			Tools: map[string]core.DiagnosticTool{
				"ping":      {Version: "ICMP"},
				"tcp_probe": {Version: "TCP"},
				"nexttrace": {Version: "v1.7.6"},
			},
			Providers: map[string]string{
				"NextTrace-API": "",
				"disable-geoip": "",
			},
			Addresses: []string{[]string{"192.0.2.31", "192.0.2.32"}[i]},
		}
		features := append(agent.Features,
			core.AgentFeatureNetworkDiagnostics,
			core.AgentFeatureIndependentTopologyPing,
			core.AgentFeatureTopologyTCPProbe,
		)
		if err := db.Heartbeat(ctx, agent.ID, core.HeartbeatRequest{Features: features}); err != nil {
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

	readonlyKey, _ := testCreateBusinessKey(t, alice, []core.Permission{core.PermissionAgentsRead, core.PermissionTasksRead})
	rwKey, _ := testCreateBusinessKey(t, alice, []core.Permission{core.PermissionAgentsRead, core.PermissionTasksRead, core.PermissionTasksExecute})

	n2 := endpoints[b.ID]
	n2.Port = 8443
	var pair core.DashboardProbePair
	rwKey.call("POST", "/dashboard/probes", core.DashboardProbePairRequest{
		GroupName:             "TCP路线验证",
		Nodes:                 []core.DiagnosticEndpoint{endpoints[a.ID], n2},
		Bidirectional:         true,
		CaptureRouteOnAnomaly: true,
		AutoEnabled:           true,
		AutoIntervalSeconds:   60,
		Parameters:            core.DiagnosticParameters{Tool: "ping", Protocol: "tcp", Count: 5, IntervalMS: 1000, TimeoutMS: 1500, Port: 443},
	}, 201, &pair)
	if !pair.CaptureRouteOnAnomaly || pair.Parameters.Protocol != "tcp" || pair.Parameters.Port != 443 || pair.Nodes[1].Port != 8443 {
		t.Fatalf("created TCP pair fields mismatch: %+v", pair)
	}

	routesPath := "/dashboard/probes/" + pair.ID + "/routes"
	tracePath := routesPath + "/trace"
	stopPath := routesPath + "/stop"

	// Read-only key can list routes, cannot start or stop trace.
	var emptyRoutes core.DashboardProbeRouteHistoryResponse
	readonlyKey.call("GET", routesPath+"?hop=0&direction=forward", nil, 200, &emptyRoutes)
	readonlyKey.call("POST", tracePath, core.DashboardProbeRouteTraceRequest{HopIndex: 0, Direction: "forward", Mode: "mtr", Protocol: "tcp", Port: 8443}, 403, nil)
	readonlyKey.call("POST", stopPath, nil, 403, nil)

	// Cross-owner (Bob) receives 404 on read, start, and stop.
	bob.call("GET", routesPath+"?hop=0&direction=forward", nil, 404, nil)
	bob.call("POST", tracePath, core.DashboardProbeRouteTraceRequest{HopIndex: 0, Direction: "forward", Mode: "mtr", Protocol: "icmp"}, 404, nil)
	bob.call("POST", stopPath, nil, 404, nil)

	// Owner read-write key starts a live trace and completes it into a snapshot.
	var session core.DiagnosticSession
	trace := core.DashboardProbeRouteTraceRequest{
		HopIndex: 0, Direction: "forward", Mode: "mtr", Protocol: "tcp", Port: 8443,
		RequestID: "topology-retry",
	}
	rwKey.call("POST", tracePath, trace, http.StatusCreated, &session)
	if session.ID == "" {
		t.Fatal("expected diagnostic session ID from routes/trace")
	}
	var replay core.DiagnosticSession
	rwKey.call("POST", tracePath, trace, http.StatusCreated, &replay)
	if replay.ID != session.ID {
		t.Fatal("retry started a second trace")
	}
	changed := trace
	changed.Port++
	rwKey.call("POST", tracePath, changed, http.StatusConflict, nil)

	cmds, err := db.AgentDiagnosticCommands(ctx, a.ID)
	if err != nil || len(cmds) != 1 {
		t.Fatalf("expected 1 route trace command on agent A: %+v, %v", cmds, err)
	}
	if cmds[0].Parameters.Tool != "mtr" || cmds[0].Parameters.Protocol != "tcp" || cmds[0].Parameters.Port != 8443 {
		t.Fatalf("dispatched route trace parameters mismatch: %+v", cmds[0].Parameters)
	}
	if err := db.CompleteDiagnosticCommand(ctx, a.ID, core.DiagnosticResult{
		ID: cmds[0].ID, State: "succeeded", Cleaned: true, At: time.Now().UTC(),
		Output: json.RawMessage(`{"iteration":5,"reached":true,"path_end":{"reason":"destination_reached"},"stats":[{"ttl":1,"ip":"59.43.182.9","snt":5,"received":5,"loss_percent":0,"avg_ms":14.5,"best_ms":13.9,"wrst_ms":16.0,"geo":{"asnumber":"4809","whois":"CTG-CN"}},{"ttl":2,"ip":"192.0.2.32","snt":5,"received":5,"loss_percent":0,"avg_ms":31.2,"best_ms":30.1,"wrst_ms":33.4}]}`),
	}); err != nil {
		t.Fatal(err)
	}

	var routesResp core.DashboardProbeRouteHistoryResponse
	readonlyKey.call("GET", routesPath+"?hop=0&direction=forward", nil, 200, &routesResp)
	if len(routesResp.Snapshots) != 1 || routesResp.Snapshots[0].Backbone != "CN2" || routesResp.Snapshots[0].Port != 8443 {
		t.Fatalf("expected persisted CN2 snapshot on port 8443, got %+v", routesResp)
	}
	rwKey.call("POST", tracePath, trace, http.StatusCreated, &replay)
	if replay.ID != session.ID || replay.State != "succeeded" {
		t.Fatalf("completed retry returned %+v", replay)
	}
	grantPath := "/agents/" + b.ID + "/diagnostic-grants/" + n2.InstanceID
	admin.call("PUT", grantPath, map[string]any{"enabled": false, "revision": 1}, 204, nil)
	readonlyKey.call("GET", routesPath, nil, http.StatusForbidden, nil)
	admin.call("PUT", grantPath, map[string]any{"enabled": true, "revision": 2}, 204, nil)
	readonlyKey.call("GET", routesPath, nil, 200, &routesResp)
	if len(routesResp.Snapshots) != 1 || routesResp.Snapshots[0].SessionID != session.ID {
		t.Fatalf("expected the original snapshot after restoring the grant, got %+v", routesResp)
	}

	// Verify stop returns 204 for owner even when idle.
	rwKey.call("POST", stopPath, nil, 204, nil)

	// Verify account-scoped topology new-group defaults in /preferences/ui.
	var prefsBefore struct {
		Revision int                       `json:"revision"`
		Values   map[string]map[string]any `json:"values"`
	}
	alice.call("GET", "/preferences/ui", nil, 200, &prefsBefore)
	alice.call("PATCH", "/preferences/ui", map[string]any{
		"revision": prefsBefore.Revision,
		"values": map[string]any{
			"topology": map[string]any{
				"default_protocol":                 "tcp",
				"default_count":                    8,
				"default_interval_ms":              500,
				"default_timeout_ms":               2000,
				"default_port":                     8443,
				"default_size":                     64,
				"default_auto_enabled":             true,
				"default_auto_interval_seconds":    90,
				"default_bidirectional":            true,
				"default_capture_route_on_anomaly": true,
				"route_mode":                       "traceroute",
				"route_protocol":                   "tcp",
				"route_mask_ip":                    true,
				"route_direction":                  "reverse",
			},
		},
	}, 200, nil)

	// Out-of-range port must be rejected with 400.
	alice.call("PATCH", "/preferences/ui", map[string]any{
		"revision": prefsBefore.Revision + 1,
		"values": map[string]any{
			"topology": map[string]any{"default_port": 70000},
		},
	}, 400, nil)

	// Reload under Alice confirms persistence; Bob stays isolated.
	var alicePrefs, bobPrefs struct {
		Revision int                       `json:"revision"`
		Values   map[string]map[string]any `json:"values"`
	}
	alice.call("GET", "/preferences/ui", nil, 200, &alicePrefs)
	if alicePrefs.Values["topology"]["default_protocol"] != "tcp" || alicePrefs.Values["topology"]["default_port"] != float64(8443) {
		t.Fatalf("alice topology defaults did not persist: %+v", alicePrefs.Values["topology"])
	}
	bob.call("GET", "/preferences/ui", nil, 200, &bobPrefs)
	if _, leaked := bobPrefs.Values["topology"]["default_protocol"]; leaked {
		t.Fatalf("alice topology defaults leaked to bob: %+v", bobPrefs.Values["topology"])
	}
}

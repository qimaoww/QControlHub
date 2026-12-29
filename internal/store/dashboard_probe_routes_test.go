package store

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestDashboardProbeTCPPortOverrideAndReuseIsolation(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	var points []core.DiagnosticEndpoint
	for i := range 2 {
		a, _ := enrollTaskTestAgent(t, ctx, db)
		address := []string{"192.0.2.11", "192.0.2.12"}[i]
		features := append(a.Features,
			core.AgentFeatureNetworkDiagnostics,
			core.AgentFeatureIndependentTopologyPing,
			core.AgentFeatureTopologyTCPProbe,
		)
		if err := db.Heartbeat(ctx, a.ID, core.HeartbeatRequest{Features: features}); err != nil {
			t.Fatal(err)
		}
		caps := core.DiagnosticCapabilities{
			Addresses: []string{address},
			Tools: map[string]core.DiagnosticTool{
				"ping":      {Version: "ICMP"},
				"tcp_probe": {Version: "TCP"},
				"nexttrace": {Version: "v1.7.6"},
			},
			Providers: map[string]string{
				"NextTrace-API": "",
				"disable-geoip": "",
			},
		}
		if err := db.UpdateDiagnosticCapabilities(ctx, a.ID, &caps); err != nil {
			t.Fatal(err)
		}
		points = append(points, core.DiagnosticEndpoint{AgentID: a.ID, Address: address})
	}

	// Node 2 overrides the TCP port to 8443 while Node 1 falls back to group port 443.
	tcpNodes := []core.DiagnosticEndpoint{
		points[0],
		{AgentID: points[1].AgentID, Address: points[1].Address, Port: 8443},
	}
	tcpParams := core.DiagnosticParameters{
		Tool: "ping", Protocol: "tcp", Count: 5, IntervalMS: 1000, TimeoutMS: 1500, Port: 443,
	}
	tcpPair, err := db.CreateDashboardProbePair(ctx, core.DashboardProbePairRequest{
		GroupName:             "TCP-Override",
		Nodes:                 tcpNodes,
		Bidirectional:         true,
		CaptureRouteOnAnomaly: true,
		Parameters:            tcpParams,
		AutoEnabled:           true,
		AutoIntervalSeconds:   60,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !tcpPair.Availability.Ready || !tcpPair.Availability.Node1TCPProbe || !tcpPair.Availability.Node2TCPProbe {
		t.Fatalf("expected TCP availability ready on both nodes: %+v", tcpPair.Availability)
	}
	if !tcpPair.CaptureRouteOnAnomaly || tcpPair.Nodes[1].Port != 8443 {
		t.Fatalf("expected capture_route_on_anomaly=true and node2 port=8443, got %+v", tcpPair)
	}

	if _, err := db.RunDashboardProbePair(ctx, tcpPair.ID); err != nil {
		t.Fatal(err)
	}
	fwdCmds, err := db.AgentDiagnosticCommands(ctx, points[0].AgentID)
	if err != nil || len(fwdCmds) != 1 {
		t.Fatalf("forward TCP commands: %+v, %v", fwdCmds, err)
	}
	if fwdCmds[0].Parameters.Protocol != "tcp" || fwdCmds[0].Parameters.Port != 8443 {
		t.Fatalf("forward TCP command must use target node2 override port 8443, got %+v", fwdCmds[0].Parameters)
	}
	revCmds, err := db.AgentDiagnosticCommands(ctx, points[1].AgentID)
	if err != nil || len(revCmds) != 1 {
		t.Fatalf("reverse TCP commands: %+v, %v", revCmds, err)
	}
	if revCmds[0].Parameters.Protocol != "tcp" || revCmds[0].Parameters.Port != 443 {
		t.Fatalf("reverse TCP command must fall back to default port 443, got %+v", revCmds[0].Parameters)
	}

	// Complete forward with reachable + P95, reverse with TCP RST refused.
	if err := db.CompleteDiagnosticCommand(ctx, points[0].AgentID, core.DiagnosticResult{
		ID: fwdCmds[0].ID, State: "succeeded", Cleaned: true, At: time.Now().UTC(),
		Output: json.RawMessage(`{"protocol":"tcp","port":8443,"tcp_status":"connected","sent":5,"received":5,"loss_percent":0,"min_ms":21.1,"avg_ms":24.3,"max_ms":28.9,"p95_ms":28.4,"stdev_ms":2.1,"reached":true}`),
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.CompleteDiagnosticCommand(ctx, points[1].AgentID, core.DiagnosticResult{
		ID: revCmds[0].ID, State: "succeeded", Cleaned: true, At: time.Now().UTC(),
		Output: json.RawMessage(`{"protocol":"tcp","port":443,"tcp_status":"refused","sent":5,"received":0,"refused":5,"loss_percent":100,"reached":false,"error":"已响应 · 拒绝连接"}`),
	}); err != nil {
		t.Fatal(err)
	}

	listed, err := db.ListDashboardProbePairs(ctx)
	if err != nil || len(listed) != 1 || listed[0].Latest == nil {
		t.Fatalf("list after TCP run: %+v, %v", listed, err)
	}
	latest := listed[0].Latest
	if latest.Forward == nil || latest.Forward.P95MS == nil || *latest.Forward.P95MS != 28.4 || latest.Forward.Port != 8443 || latest.Forward.TCPStatus != "connected" {
		t.Fatalf("forward TCP metrics mismatch: %+v", latest.Forward)
	}
	if latest.Reverse == nil || latest.Reverse.Reached || latest.Reverse.Outcome != core.DashboardProbeUnreachable || latest.Reverse.TCPStatus != "refused" || latest.Reverse.Refused != 5 {
		t.Fatalf("reverse refused TCP metrics must remain unreachable/refused: %+v", latest.Reverse)
	}

	// Verify reuse isolation: an ICMP pair and a TCP-8080 pair on the same nodes
	// must NOT reuse the TCP-8443/443 sample.
	icmpPair, err := db.CreateDashboardProbePair(ctx, core.DashboardProbePairRequest{
		GroupName:           "ICMP-Same-Nodes",
		Nodes:               points,
		Bidirectional:       true,
		Parameters:          core.DiagnosticParameters{Tool: "ping", Protocol: "icmp", Count: 5, IntervalMS: 1000, TimeoutMS: 1500, Size: 56},
		AutoEnabled:         true,
		AutoIntervalSeconds: 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RunDashboardProbePair(ctx, icmpPair.ID); err != nil {
		t.Fatal(err)
	}
	icmpCmds, err := db.AgentDiagnosticCommands(ctx, points[0].AgentID)
	if err != nil || len(icmpCmds) != 1 || icmpCmds[0].Parameters.Protocol != "icmp" {
		t.Fatalf("ICMP pair unexpectedly reused TCP sample instead of dispatching ICMP command: %+v, %v", icmpCmds, err)
	}
}

func TestDashboardProbeRouteSnapshotsAndABATransition(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	var points []core.DiagnosticEndpoint
	for i := range 2 {
		a, _ := enrollTaskTestAgent(t, ctx, db)
		address := []string{"192.0.2.21", "192.0.2.22"}[i]
		features := append(a.Features, core.AgentFeatureNetworkDiagnostics, core.AgentFeatureTopologyTCPProbe)
		if err := db.Heartbeat(ctx, a.ID, core.HeartbeatRequest{Features: features}); err != nil {
			t.Fatal(err)
		}
		caps := core.DiagnosticCapabilities{
			Addresses: []string{address},
			Tools: map[string]core.DiagnosticTool{
				"ping":      {Version: "ICMP"},
				"tcp_probe": {Version: "TCP"},
				"nexttrace": {Version: "v1.7.6"},
			},
			Providers: map[string]string{
				"NextTrace-API": "",
				"disable-geoip": "",
			},
		}
		if err := db.UpdateDiagnosticCapabilities(ctx, a.ID, &caps); err != nil {
			t.Fatal(err)
		}
		points = append(points, core.DiagnosticEndpoint{AgentID: a.ID, Address: address})
	}

	pair, err := db.CreateDashboardProbePair(ctx, core.DashboardProbePairRequest{
		GroupName:           "Route-ABA",
		Nodes:               points,
		Bidirectional:       true,
		Parameters:          core.DiagnosticParameters{Tool: "ping", Protocol: "icmp", Count: 5, IntervalMS: 1000, TimeoutMS: 1500, Size: 56},
		AutoEnabled:         true,
		AutoIntervalSeconds: 60,
	})
	if err != nil {
		t.Fatal(err)
	}

	runTrace := func(mtrJSON string) {
		t.Helper()
		sess, err := db.StartDashboardProbeRouteTrace(ctx, pair.ID, core.DashboardProbeRouteTraceRequest{
			HopIndex: 0, Direction: "forward", Mode: "mtr", Protocol: "icmp",
		})
		if err != nil {
			t.Fatal(err)
		}
		if sess.TopologyRoute == nil || sess.TopologyRoute.PairID != pair.ID {
			t.Fatalf("missing topology_route context on session: %+v", sess)
		}
		cmds, err := db.AgentDiagnosticCommands(ctx, points[0].AgentID)
		if err != nil || len(cmds) != 1 || cmds[0].Parameters.Tool != "mtr" {
			t.Fatalf("expected 1 MTR command, got %+v, %v", cmds, err)
		}
		if err := db.CompleteDiagnosticCommand(ctx, points[0].AgentID, core.DiagnosticResult{
			ID: cmds[0].ID, State: "succeeded", Cleaned: true, At: time.Now().UTC(),
			Output: json.RawMessage(mtrJSON),
		}); err != nil {
			t.Fatal(err)
		}
	}

	cn2Output := `{"iteration":10,"reached":true,"path_end":{"reason":"destination_reached"},"stats":[` +
		`{"ttl":1,"ip":"192.0.2.1","snt":10,"received":10,"loss_percent":0,"avg_ms":1.2,"best_ms":1.0,"wrst_ms":1.6,"geo":{"asnumber":"24940","country":"日本"}},` +
		`{"ttl":2,"ip":"59.43.182.9","snt":10,"received":10,"loss_percent":0,"avg_ms":16.4,"best_ms":15.2,"wrst_ms":18.1,"geo":{"asnumber":"4809","whois":"CTG-CN","country":"中国香港"}},` +
		`{"ttl":3,"ip":"192.0.2.22","snt":10,"received":10,"loss_percent":0,"avg_ms":34.2,"best_ms":33.0,"wrst_ms":37.5,"geo":{"asnumber":"45102","country":"中国香港"}}]}`
	net163Output := `{"iteration":10,"reached":true,"path_end":{"reason":"destination_reached"},"stats":[` +
		`{"ttl":1,"ip":"192.0.2.1","snt":10,"received":10,"loss_percent":0,"avg_ms":1.2,"best_ms":1.0,"wrst_ms":1.6,"geo":{"asnumber":"24940","country":"日本"}},` +
		`{"ttl":2,"ip":"202.97.50.11","snt":10,"received":9,"loss_percent":10,"avg_ms":64.0,"best_ms":59.0,"wrst_ms":72.0,"geo":{"asnumber":"4134","country":"中国"}},` +
		`{"ttl":3,"ip":"192.0.2.22","snt":10,"received":9,"loss_percent":10,"avg_ms":78.4,"best_ms":71.2,"wrst_ms":88.0,"geo":{"asnumber":"45102","country":"中国香港"}}]}`

	// A -> B -> A transitions must all be persisted and flagged accurately.
	runTrace(cn2Output)
	runTrace(net163Output)
	runTrace(cn2Output)

	history, err := db.DashboardProbeRoutes(ctx, pair.ID, 0, "forward")
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Snapshots) != 3 {
		t.Fatalf("expected 3 snapshots for A->B->A history, got %d", len(history.Snapshots))
	}
	// Newest first: CN2 (changed from 163), 163 (changed from CN2), CN2 (initial).
	sNewest, sMid, sOldest := history.Snapshots[0], history.Snapshots[1], history.Snapshots[2]
	if sOldest.Backbone != "CN2" || sOldest.ChangedFromPrevious {
		t.Fatalf("oldest snapshot mismatch: %+v", sOldest)
	}
	if sMid.Backbone != "163" || !sMid.ChangedFromPrevious || sMid.PreviousBackbone != "CN2" {
		t.Fatalf("middle snapshot (A->B) mismatch: %+v", sMid)
	}
	if sNewest.Backbone != "CN2" || !sNewest.ChangedFromPrevious || sNewest.PreviousBackbone != "163" {
		t.Fatalf("newest snapshot (B->A) mismatch: %+v", sNewest)
	}

	// Start another trace and cancel it via StopDashboardProbeRouteTrace.
	active, err := db.StartDashboardProbeRouteTrace(ctx, pair.ID, core.DashboardProbeRouteTraceRequest{
		HopIndex: 0, Direction: "forward", Mode: "mtr", Protocol: "tcp", Port: 443,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.StopDashboardProbeRouteTrace(ctx, pair.ID); err != nil {
		t.Fatal(err)
	}
	stopped, err := db.GetDiagnostic(ctx, active.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stopped.State != "stopping" && stopped.State != "canceled" {
		t.Fatalf("expected active route trace to enter stopping/canceled, got %q", stopped.State)
	}
}

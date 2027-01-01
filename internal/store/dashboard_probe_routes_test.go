package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func topologyTestEndpoints(t *testing.T, ctx context.Context, db *Store, count int) []core.DiagnosticEndpoint {
	t.Helper()
	var points []core.DiagnosticEndpoint
	for i := range count {
		a, _ := enrollTaskTestAgent(t, ctx, db)
		address := fmt.Sprintf("192.0.2.%d", 11+i)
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
	return points
}

func TestDashboardProbeTCPPortOverrideAndReuseIsolation(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	points := topologyTestEndpoints(t, ctx, db, 2)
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

func TestDashboardProbeRouteRequiresDestinationEvidence(t *testing.T) {
	req := core.DiagnosticRequest{Node2: core.DiagnosticEndpoint{Address: "192.0.2.12"}}
	for _, tc := range []struct{ tool, output string }{
		{"mtr", `{"path_end":{"reason":"max_hops"},"stats":[{"ttl":1,"ip":"192.0.2.1","snt":4,"received":3,"avg_ms":21,"loss_percent":25}]}`},
		{"mtr", `{"path_end":{"reason":"destination_reached","hop":2},"stats":[{"ttl":1,"ip":"192.0.2.12","snt":1,"received":1,"avg_ms":7}]}`},
		{"traceroute", `{"StopReason":{"reason":"unreachable"},"Hops":[[{"TTL":1,"Success":true,"Address":{"IP":"192.0.2.1"},"RTT":21000000},{"TTL":1}]]}`},
		{"traceroute", `{"StopReason":{"reason":"destination_reached"},"Hops":[[{"TTL":1,"Success":false}]]}`},
	} {
		req.Parameters.Tool = tc.tool
		hops, reached, _, avg, loss := parseNextTraceRouteOutput(req, json.RawMessage(tc.output))
		if len(hops) != 1 || reached || hops[0].Reached || avg != nil || loss != 0 {
			t.Errorf("%s inflated an intermediate observation into a target result: %+v, reached=%v avg=%v loss=%v", tc.tool, hops, reached, avg, loss)
		}
	}
	for _, tc := range []struct{ tool, output string }{
		{"mtr", `{"path_end":{"reason":"destination_reached","hop":1},"stats":[{"ttl":1,"ip":"192.0.2.12","snt":2,"received":1,"avg_ms":7},{"ttl":1,"ip":"192.0.2.1","snt":2,"received":1,"avg_ms":21}]}`},
		{"traceroute", `{"StopReason":{"reason":"destination_reached","hop":1},"Hops":[[{"TTL":1,"Success":true,"Address":"192.0.2.1","RTT":21000000},{"TTL":1,"Success":true,"Address":{"IP":"192.0.2.12"},"RTT":7000000}]]}`},
	} {
		req.Parameters.Tool = tc.tool
		hops, reached, _, avg, loss := parseNextTraceRouteOutput(req, json.RawMessage(tc.output))
		if !reached || avg == nil || *avg != 7 || loss != 50 || !hops[0].Reached || hops[0].IP != req.Node2.Address {
			t.Errorf("%s mixed target metrics with another responder: %+v, avg=%v loss=%v", tc.tool, hops, avg, loss)
		}
	}
}

func TestDashboardProbeRouteStopRetainsObservedProgress(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	points := topologyTestEndpoints(t, ctx, db, 2)
	pair, err := db.CreateDashboardProbePair(ctx, core.DashboardProbePairRequest{GroupName: "partial-route", Nodes: points})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ tool, progress, final string }{
		{"mtr", `{"partial":true,"stats":[{"ttl":1,"ip":"192.0.2.1","snt":4,"received":3,"avg_ms":21,"loss_percent":25}]}`, `{"stats":[]}`},
		{"traceroute", `{"Hops":[[{"TTL":1,"Success":true,"Address":"192.0.2.1","RTT":21000000}]]}`, ""},
	} {
		session, err := db.StartDashboardProbeRouteTrace(ctx, pair.ID, core.DashboardProbeRouteTraceRequest{Mode: tc.tool})
		if err != nil {
			t.Fatal(err)
		}
		source := points[0].AgentID
		cmds, err := db.AgentDiagnosticCommands(ctx, source)
		if err != nil || len(cmds) != 1 {
			t.Fatalf("dispatch %s: %+v, %v", tc.tool, cmds, err)
		}
		progress := core.DiagnosticResult{ID: cmds[0].ID, State: "running", Sequence: 1, Output: json.RawMessage(tc.progress)}
		if err := db.CompleteDiagnosticCommand(ctx, source, progress); err != nil {
			t.Fatal(err)
		}
		if err := db.StopDashboardProbeRouteTrace(ctx, pair.ID); err != nil {
			t.Fatal(err)
		}
		stop := core.DiagnosticResult{ID: cmds[0].ID, State: "canceled", Sequence: 2, Cleaned: true}
		if tc.final != "" {
			stop.Output = json.RawMessage(tc.final)
		}
		if err := db.CompleteDiagnosticCommand(ctx, source, stop); err != nil {
			t.Fatal(err)
		}
		done, err := db.GetDiagnostic(ctx, session.ID)
		if err != nil || done.State != "canceled" || done.Results[stop.ID].Sequence != 2 {
			t.Fatalf("stop not preserved: %+v, %v", done, err)
		}
		routes, err := db.DashboardProbeRoutes(ctx, pair.ID, 0, "forward")
		if err != nil || routes.ActiveSession != nil || len(routes.Snapshots) == 0 || routes.Snapshots[0].SessionID != session.ID {
			t.Errorf("lost %s progress: %+v, %v", tc.tool, routes, err)
			continue
		}
		snap := routes.Snapshots[0]
		if snap.Reached || snap.TargetAvgMS != nil || snap.PreviousAvgMS != nil || len(snap.Hops) != 1 || snap.Hops[0].AvgMS == nil || *snap.Hops[0].AvgMS != 21 {
			t.Errorf("invalid partial snapshot: %+v", snap)
		}
	}
}

func TestDashboardProbeRouteAdmissionAndUndispatchedExpiry(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	points := topologyTestEndpoints(t, ctx, db, 2)
	create := func(name string) string {
		t.Helper()
		pair, err := db.CreateDashboardProbePair(ctx, core.DashboardProbePairRequest{GroupName: name, Nodes: points, Bidirectional: true})
		if err != nil {
			t.Fatal(err)
		}
		return pair.ID
	}
	first, second := create("route-one"), create("route-two")
	req := core.DashboardProbeRouteTraceRequest{RequestID: "route-retry", Mode: "traceroute"}
	queued, err := db.StartDashboardProbeRouteTrace(ctx, first, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.StartDashboardProbeRouteTrace(ctx, second, req); !errors.Is(err, ErrConflict) {
		t.Errorf("request ID was reusable across groups: %v", err)
	}
	if cmds, err := db.AgentDiagnosticCommands(ctx, points[1].AgentID); err != nil || len(cmds) != 0 {
		t.Fatalf("passive endpoint received work: %+v, %v", cmds, err)
	}
	if d, err := db.GetDiagnostic(ctx, queued.ID); err != nil || d.State != "preparing" {
		t.Errorf("passive poll changed the trace to %q, err=%v", d.State, err)
	}
	if err := db.RunDueDashboardProbes(ctx, queued.Deadline.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if d, err := db.GetDiagnostic(ctx, queued.ID); err != nil || d.State != "failed" {
		t.Errorf("expired unissued trace still reserved the agent: %q, err=%v", d.State, err)
	}
	issued, err := db.StartDashboardProbeRouteTrace(ctx, first, core.DashboardProbeRouteTraceRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if cmds, err := db.AgentDiagnosticCommands(ctx, points[0].AgentID); err != nil || len(cmds) != 1 {
		t.Fatalf("failed to issue trace: %+v, %v", cmds, err)
	}
	if err := db.RunDueDashboardProbes(ctx, issued.Deadline.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	reverse := core.DashboardProbeRouteTraceRequest{Direction: "reverse"}
	if _, err := db.StartDashboardProbeRouteTrace(ctx, first, reverse); !errors.Is(err, ErrConflict) {
		t.Fatalf("admitted concurrent traces in one group: %v", err)
	}
	if _, err := db.StartDashboardProbeRouteTrace(ctx, second, core.DashboardProbeRouteTraceRequest{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("released a dispatched command without a cleanup receipt: %v", err)
	}
	if _, err := db.StartDashboardProbeRouteTrace(ctx, second, reverse); err != nil {
		t.Fatalf("passive endpoint needlessly reserved: %v", err)
	}
}

func TestDashboardProbeRouteTracePassiveTargetNATAndLifecycleCleanup(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)

	// Source node is behind NAT (public IP in node_ips, private local interface in addresses)
	// and only has IP.SB available (NextTrace-API unavailable).
	srcAgent, _ := enrollTaskTestAgent(t, ctx, db)
	srcFeatures := append(srcAgent.Features, core.AgentFeatureNetworkDiagnostics, core.AgentFeatureIndependentTopologyPing, core.AgentFeatureTopologyTCPProbe)
	if err := db.Heartbeat(ctx, srcAgent.ID, core.HeartbeatRequest{Features: srcFeatures}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateAgentMetrics(ctx, srcAgent.ID, core.HostMetrics{
		PublicIPv4:        "93.184.216.34",
		PublicIPv4Source:  core.PublicIPProbeSourceAgent,
		NetworkInterfaces: []core.HostNetworkInterface{{Name: "eth0", Addresses: []string{"10.0.10.2"}}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateDiagnosticCapabilities(ctx, srcAgent.ID, &core.DiagnosticCapabilities{
		Addresses: []string{"10.0.10.2"},
		Tools: map[string]core.DiagnosticTool{
			"ping":      {Version: "ICMP"},
			"tcp_probe": {Version: "TCP"},
			"nexttrace": {Version: "v1.7.6"},
		},
		Providers: map[string]string{
			"NextTrace-API": "timeout",
			"IP.SB":         "",
			"disable-geoip": "",
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Passive target node does NOT have NextTrace installed at all.
	dstAgent, _ := enrollTaskTestAgent(t, ctx, db)
	dstFeatures := append(dstAgent.Features, core.AgentFeatureNetworkDiagnostics, core.AgentFeatureIndependentTopologyPing)
	if err := db.Heartbeat(ctx, dstAgent.ID, core.HeartbeatRequest{Features: dstFeatures}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateDiagnosticCapabilities(ctx, dstAgent.ID, &core.DiagnosticCapabilities{
		Addresses: []string{"192.0.2.88"},
		Tools: map[string]core.DiagnosticTool{
			"ping":      {Version: "ICMP"},
			"nexttrace": {Error: "missing"},
		},
		Providers: map[string]string{},
	}); err != nil {
		t.Fatal(err)
	}

	pair, err := db.CreateDashboardProbePair(ctx, core.DashboardProbePairRequest{
		GroupName:             "NAT-Passive-Target",
		Nodes:                 []core.DiagnosticEndpoint{{AgentID: srcAgent.ID, Address: "93.184.216.34"}, {AgentID: dstAgent.ID, Address: "192.0.2.88"}},
		Bidirectional:         false,
		CaptureRouteOnAnomaly: true,
		Parameters:            core.DiagnosticParameters{Tool: "ping", Protocol: "icmp", Count: 5, IntervalMS: 1000, TimeoutMS: 1500, Size: 56},
		AutoEnabled:           true,
		AutoIntervalSeconds:   60,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Trigger anomaly capture via failed ping: should auto-select IP.SB fallback
	//    and succeed even though target has no NextTrace and source is a pinned NAT IP.
	if _, err := db.RunDashboardProbePair(ctx, pair.ID); err != nil {
		t.Fatal(err)
	}
	pingCmds, err := db.AgentDiagnosticCommands(ctx, srcAgent.ID)
	if err != nil || len(pingCmds) != 1 {
		t.Fatalf("expected 1 ping command, got %+v, %v", pingCmds, err)
	}
	if err := db.CompleteDiagnosticCommand(ctx, srcAgent.ID, core.DiagnosticResult{
		ID: pingCmds[0].ID, State: "succeeded", Cleaned: true, At: time.Now().UTC(),
		Output: json.RawMessage(`{"sent":8,"received":0,"loss_percent":100,"reached":false,"verified_loss":true}`),
	}); err != nil {
		t.Fatal(err)
	}

	routes, err := db.DashboardProbeRoutes(ctx, pair.ID, 0, "forward")
	if err != nil {
		t.Fatal(err)
	}
	if routes.ActiveSession == nil {
		t.Fatal("expected anomaly auto-capture to launch an active traceroute session with provider fallback")
	}
	if routes.ActiveSession.Request.Parameters.Tool != "traceroute" || routes.ActiveSession.Request.Parameters.Provider != "IP.SB" {
		t.Fatalf("expected anomaly capture traceroute using IP.SB fallback, got %+v", routes.ActiveSession.Request.Parameters)
	}
	routeCmds, err := db.AgentDiagnosticCommands(ctx, srcAgent.ID)
	if err != nil || len(routeCmds) != 1 {
		t.Fatalf("expected 1 dispatched anomaly route command, got %+v, %v", routeCmds, err)
	}
	if routeCmds[0].Source.Address != "10.0.10.2" {
		t.Fatalf("expected NAT source bind address 10.0.10.2 on route command, got %q", routeCmds[0].Source.Address)
	}

	// 2. Deleting the monitoring group must immediately transition the active
	//    route trace session into stopping so the agent releases its lock.
	activeID := routes.ActiveSession.ID
	if err := db.DeleteDashboardProbePair(ctx, pair.ID); err != nil {
		t.Fatal(err)
	}
	afterDelete, err := db.GetDiagnostic(ctx, activeID)
	if err != nil {
		t.Fatal(err)
	}
	if afterDelete.State != "stopping" {
		t.Fatalf("expected active route trace to enter stopping on pair delete, got %q", afterDelete.State)
	}
}

func TestAnomalyRouteCaptureHonorsRevokedPermissions(t *testing.T) {
	db, adminCtx, _ := isolatedConfigScopeStore(t)
	user, err := db.CreateUser(adminCtx, core.UserRequest{
		Username:    "route-revoke-user",
		DisplayName: "Route Revoke",
		Role:        core.RoleUser,
		Permissions: []core.Permission{core.PermissionAgentsRead, core.PermissionTasksRead, core.PermissionTasksExecute},
	}, "fixture-hash")
	if err != nil {
		t.Fatal(err)
	}
	userCtx := WithConfigScope(adminCtx, user.ID, false)

	var points []core.DiagnosticEndpoint
	for i := range 2 {
		a, _ := enrollTaskTestAgent(t, userCtx, db)
		address := []string{"192.0.2.41", "192.0.2.42"}[i]
		features := append(a.Features, core.AgentFeatureNetworkDiagnostics, core.AgentFeatureIndependentTopologyPing)
		if err := db.Heartbeat(adminCtx, a.ID, core.HeartbeatRequest{Features: features}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpdateDiagnosticCapabilities(adminCtx, a.ID, &core.DiagnosticCapabilities{
			Addresses: []string{address},
			Tools:     map[string]core.DiagnosticTool{"ping": {Version: "ICMP"}, "nexttrace": {Version: "v1.7.6"}},
			Providers: map[string]string{"NextTrace-API": "", "disable-geoip": ""},
		}); err != nil {
			t.Fatal(err)
		}
		points = append(points, core.DiagnosticEndpoint{AgentID: a.ID, Address: address})
	}

	pair, err := db.CreateDashboardProbePair(userCtx, core.DashboardProbePairRequest{
		GroupName:             "Revoked-Perm",
		Nodes:                 points,
		Bidirectional:         false,
		CaptureRouteOnAnomaly: true,
		Parameters:            core.DiagnosticParameters{Tool: "ping", Protocol: "icmp", Count: 5, IntervalMS: 1000, TimeoutMS: 1500, Size: 56},
		AutoEnabled:           true,
		AutoIntervalSeconds:   60,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RunDashboardProbePair(userCtx, pair.ID); err != nil {
		t.Fatal(err)
	}
	pingCmds, err := db.AgentDiagnosticCommands(adminCtx, points[0].AgentID)
	if err != nil || len(pingCmds) != 1 {
		t.Fatalf("expected 1 ping command, got %+v, %v", pingCmds, err)
	}

	// Revoke agents.read while keeping tasks.execute before the ping finishes.
	perms := []core.Permission{core.PermissionTasksRead, core.PermissionTasksExecute}
	if _, err := db.UpdateUser(adminCtx, user.ID, core.UserUpdate{
		Permissions: &perms,
	}, ""); err != nil {
		t.Fatal(err)
	}

	if err := db.CompleteDiagnosticCommand(adminCtx, points[0].AgentID, core.DiagnosticResult{
		ID: pingCmds[0].ID, State: "succeeded", Cleaned: true, At: time.Now().UTC(),
		Output: json.RawMessage(`{"sent":8,"received":0,"loss_percent":100,"reached":false,"verified_loss":true}`),
	}); err != nil {
		t.Fatal(err)
	}

	gotPair, err := db.GetDashboardProbePair(userCtx, pair.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotPair.Latest == nil || gotPair.Latest.Forward == nil || gotPair.Latest.Forward.Outcome != core.DashboardProbeUnreachable {
		t.Fatalf("expected unreachable ping sample to qualify for anomaly capture, got %+v", gotPair.Latest)
	}
	routes, err := db.DashboardProbeRoutes(userCtx, pair.ID, 0, "forward")
	if err != nil {
		t.Fatal(err)
	}
	if routes.ActiveSession != nil {
		t.Fatalf("expected revoked user permission to block anomaly auto-capture, got active session %+v", routes.ActiveSession)
	}
}

func TestAnomalyRouteCaptureRotatesAndResetsOnProtocolChange(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	points := topologyTestEndpoints(t, ctx, db, 2)
	req := core.DashboardProbePairRequest{GroupName: "route-quality", Nodes: points, Bidirectional: true, CaptureRouteOnAnomaly: true}
	pair, err := db.CreateDashboardProbePair(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	finish := func(source int, tool, output string) {
		t.Helper()
		agentID := points[source].AgentID
		cmds, err := db.AgentDiagnosticCommands(ctx, agentID)
		if err != nil || len(cmds) != 1 || cmds[0].Parameters.Tool != tool {
			t.Fatalf("expected %s on node %d, got %+v, %v", tool, source, cmds, err)
		}
		if err := db.CompleteDiagnosticCommand(ctx, agentID, core.DiagnosticResult{
			ID: cmds[0].ID, State: "succeeded", Cleaned: true, Output: json.RawMessage(output),
		}); err != nil {
			t.Fatal(err)
		}
	}
	run := func() {
		t.Helper()
		if _, err := db.RunDashboardProbePair(ctx, pair.ID); err != nil {
			t.Fatal(err)
		}
		finish(0, "ping", `{"sent":5,"received":5,"avg_ms":600}`)
		finish(1, "ping", `{"sent":5,"received":5,"avg_ms":40,"stdev_ms":15}`)
	}
	trace := func(source int) string {
		return `{"Hops":[[{"TTL":1,"Success":true,"Address":"` + points[1-source].Address + `","RTT":3000000}]],"StopReason":{"reason":"destination_reached"}}`
	}
	for i, direction := range []string{"forward", "reverse"} {
		run()
		routes, err := db.DashboardProbeRoutes(ctx, pair.ID, 0, direction)
		if err != nil || routes.ActiveSession == nil || routes.ActiveSession.TopologyRoute.Trigger != "anomaly" {
			t.Fatalf("expected capture for %s: %+v, %v", direction, routes, err)
		}
		finish(i, "traceroute", trace(i))
	}
	run()
	for _, direction := range []string{"forward", "reverse"} {
		routes, err := db.DashboardProbeRoutes(ctx, pair.ID, 0, direction)
		if err != nil || routes.ActiveSession != nil || len(routes.Snapshots) != 1 || !routes.Snapshots[0].Reached {
			t.Fatalf("cooldown failed for %s: %+v, %v", direction, routes, err)
		}
	}

	// Editing the label preserves the series. Changing protocol or the TCP
	// destination starts a new one, including the route comparison baseline.
	req.Revision, req.GroupName = pair.Revision, "renamed"
	pair, err = db.UpdateDashboardProbePair(ctx, pair.ID, req)
	if err != nil || len(pair.History) != 3 {
		t.Fatalf("rename lost samples: %+v, %v", pair, err)
	}
	manualTrace := core.DashboardProbeRouteTraceRequest{RequestID: "before-edit", Mode: "traceroute", Protocol: "icmp", Port: 443}
	if _, err := db.StartDashboardProbeRouteTrace(ctx, pair.ID, manualTrace); err != nil {
		t.Fatal(err)
	}
	for i, port := range []int{443, 8443} {
		req.Revision = pair.Revision
		req.Parameters = core.DiagnosticParameters{Protocol: "tcp", Port: port}
		pair, err = db.UpdateDashboardProbePair(ctx, pair.ID, req)
		if err != nil || pair.Latest != nil || len(pair.History) != 0 || pair.LastSessionID != "" || pair.LastRunAt != nil {
			t.Fatalf("stale measurement after edit: %+v, %v", pair, err)
		}
		if i == 0 {
			finish(0, "traceroute", trace(0)) // late receipt from the stopped ICMP trace
			if _, err := db.StartDashboardProbeRouteTrace(ctx, pair.ID, manualTrace); !errors.Is(err, ErrConflict) {
				t.Fatalf("replayed a trace from an older monitoring series: %v", err)
			}
		}
		routes, err := db.DashboardProbeRoutes(ctx, pair.ID, 0, "forward")
		if err != nil || routes.ActiveSession != nil || len(routes.Snapshots) != 0 {
			t.Fatalf("stale route: %+v, %v", routes, err)
		}
		history, err := db.DashboardProbeHistory(ctx, pair.ID, "1h", nil)
		if err != nil || history.Summary.SampleCount != 0 {
			t.Fatalf("mixed probe series: %+v, %v", history.Summary, err)
		}
		run()
		finish(0, "traceroute", trace(0))
		routes, err = db.DashboardProbeRoutes(ctx, pair.ID, 0, "forward")
		if err != nil || len(routes.Snapshots) != 1 || routes.Snapshots[0].Port != port || routes.Snapshots[0].PreviousHopCount != 0 {
			t.Fatalf("new series did not start independently: %+v, %v", routes, err)
		}
	}
}

func TestAnomalyRouteCaptureReusedSampleAndFailedTraceCooldown(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	points := topologyTestEndpoints(t, ctx, db, 2)
	req := core.DashboardProbePairRequest{GroupName: "source", Nodes: points}
	create := func() core.DashboardProbePair {
		t.Helper()
		pair, err := db.CreateDashboardProbePair(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		pair, err = db.RunDashboardProbePair(ctx, pair.ID)
		if err != nil {
			t.Fatal(err)
		}
		return pair
	}
	complete := func(tool string, result core.DiagnosticResult) {
		t.Helper()
		cmds, err := db.AgentDiagnosticCommands(ctx, points[0].AgentID)
		if err != nil || len(cmds) != 1 || cmds[0].Parameters.Tool != tool {
			t.Fatalf("expected %s, got %+v, %v", tool, cmds, err)
		}
		result.ID, result.Cleaned = cmds[0].ID, true
		if err := db.CompleteDiagnosticCommand(ctx, points[0].AgentID, result); err != nil {
			t.Fatal(err)
		}
	}
	create()
	loss := core.DiagnosticResult{State: "succeeded", Output: json.RawMessage(`{"sent":8,"received":7,"avg_ms":21}`)}
	complete("ping", loss)
	req.GroupName, req.CaptureRouteOnAnomaly = "consumer", true
	pair := create()
	if pair.Latest == nil || pair.Latest.Forward.LossPercent != 12.5 {
		t.Fatalf("expected full reuse, got %+v", pair.Latest)
	}
	complete("traceroute", core.DiagnosticResult{State: "failed", Error: "trace unavailable"})
	if _, err := db.RunDashboardProbePair(ctx, pair.ID); err != nil {
		t.Fatal(err)
	}
	complete("ping", loss)
	routes, err := db.DashboardProbeRoutes(ctx, pair.ID, 0, "forward")
	if err != nil || routes.ActiveSession != nil || len(routes.Snapshots) != 0 {
		t.Fatalf("failed trace retried inside cooldown: %+v, %v", routes, err)
	}
}

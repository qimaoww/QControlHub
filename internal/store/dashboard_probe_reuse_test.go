package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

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
	abc, err = db.RunDashboardProbePair(ctx, abc.ID)
	if err != nil {
		t.Fatal(err)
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

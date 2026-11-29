package store

import (
	"errors"
	"fmt"
	"testing"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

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

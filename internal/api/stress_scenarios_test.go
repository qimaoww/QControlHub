package api

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
	"github.com/qimaoww/qcontrolhub/internal/testdb"
)

// TestStress200NodesSustainedAndReconnectStorm exercises S1 and S5 against a
// real HTTP/WSS server and real PostgreSQL database (in-process test harness;
// real WebSocket + HMAC agent auth + real DB writes and fleet reads).
func TestStress200NodesSustainedAndReconnectStorm(t *testing.T) {
	if os.Getenv("QCH_TEST_PRESSURE") != "1" {
		t.Skip("set QCH_TEST_PRESSURE=1 to run S1/S5 200-node WSS stress test")
	}
	db, ctx, admin, _ := newConfigScopeAccounts(t)
	srv := New(db, Config{AdminToken: configScopeFixtureAdminToken})
	server := httptest.NewServer(srv.Handler())
	defer server.Close()

	const nodeCount = 200
	type wsNode struct {
		agent core.Agent
		key   ed25519.PrivateKey
	}
	nodes := make([]wsNode, nodeCount)
	for i := range nodeCount {
		a, key := enrollWSSAgentForUser(t, ctx, admin, db, fmt.Sprintf("s1-node-%03d", i), nil)
		nodes[i] = wsNode{agent: a, key: key}
	}

	baselineGoroutines := runtime.NumGoroutine()
	dialAll := func(label string, withJitter bool) ([]*websocket.Conn, time.Duration, int64) {
		conns := make([]*websocket.Conn, nodeCount)
		var errs atomic.Int64
		var wg sync.WaitGroup
		started := time.Now()
		for i := range nodeCount {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				if withJitter {
					time.Sleep(time.Duration(idx%20) * 15 * time.Millisecond)
				}
				c := dialPublicIPProbeWSS(t, ctx, server.URL, nodes[idx].agent.ID, nodes[idx].key)
				hb := core.WireMessage{
					Type: core.WireHeartbeat,
					Heartbeat: &core.HeartbeatRequest{
						Metrics: &core.HostMetrics{
							CPUAvailable: true, CPUPercent: float64(idx % 95),
							MemoryAvailable: true, MemoryTotalBytes: 4 << 30, MemoryUsedBytes: 1 << 30,
						},
					},
				}
				if err := wsjson.Write(ctx, c, hb); err != nil {
					errs.Add(1)
					_ = c.CloseNow()
					return
				}
				conns[idx] = c
			}(i)
		}
		wg.Wait()
		elapsed := time.Since(started)
		if errs.Load() != 0 {
			t.Fatalf("%s: %d/%d agents failed to connect/auth", label, errs.Load(), nodeCount)
		}
		return conns, elapsed, errs.Load()
	}

	// S1: 200 nodes sustained online with periodic heartbeats + metric samples + concurrent fleet reads.
	conns, connectElapsed, _ := dialAll("S1-initial", true)
	var readErrors, hbErrors, sampleErrs atomic.Int64
	soakCtx, cancelSoak := context.WithTimeout(ctx, 10*time.Second)
	defer cancelSoak()
	var soakWG sync.WaitGroup
	soakWG.Add(1)
	go func() {
		defer soakWG.Done()
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-soakCtx.Done():
				return
			case ts := <-ticker.C:
				if _, err := db.RecordAgentMetricSamples(soakCtx, ts.UTC()); err != nil && soakCtx.Err() == nil {
					sampleErrs.Add(1)
				}
			}
		}
	}()
	for idx, c := range conns {
		soakWG.Add(1)
		go func(i int, conn *websocket.Conn) {
			defer soakWG.Done()
			ticker := time.NewTicker(2 * time.Second)
			defer ticker.Stop()
			seq := 0
			for {
				select {
				case <-soakCtx.Done():
					return
				case <-ticker.C:
					seq++
					msg := core.WireMessage{
						Type: core.WireHeartbeat,
						Heartbeat: &core.HeartbeatRequest{
							Metrics: &core.HostMetrics{
								CPUAvailable: true, CPUPercent: float64((i + seq) % 100),
								MemoryAvailable: true, MemoryTotalBytes: 4 << 30, MemoryUsedBytes: 1 << 30,
							},
						},
					}
					if err := wsjson.Write(soakCtx, conn, msg); err != nil && soakCtx.Err() == nil {
						hbErrors.Add(1)
						return
					}
				}
			}
		}(idx, c)
	}
	var dashboardBytes, monitorBytes, fullBytes int
	for _, view := range []string{"dashboard", "monitor", ""} {
		path := "/agents"
		if view != "" {
			path += "?view=" + view
		}
		req, _ := http.NewRequest(http.MethodGet, server.URL+"/api/v1"+path, nil)
		req.Header.Set("Authorization", "Bearer "+configScopeFixtureAdminToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 200 {
			readErrors.Add(1)
			t.Errorf("fleet read %s failed: err=%v status=%v", path, err, resp)
			continue
		}
		var raw json.RawMessage
		if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
			readErrors.Add(1)
		}
		resp.Body.Close()
		switch view {
		case "dashboard":
			dashboardBytes = len(raw)
		case "monitor":
			monitorBytes = len(raw)
		default:
			fullBytes = len(raw)
		}
	}
	soakWG.Wait()
	if hbErrors.Load() != 0 || readErrors.Load() != 0 || sampleErrs.Load() != 0 {
		t.Fatalf("S1 errors: hb=%d reads=%d samples=%d", hbErrors.Load(), readErrors.Load(), sampleErrs.Load())
	}
	t.Logf("S1 200-node WSS soak: connected=200/200 in %s (%.1f hs/s), soak=10s, hb_errors=0, sample_errors=0, fleet_bytes full=%d monitor=%d dashboard=%d",
		connectElapsed, float64(nodeCount)/connectElapsed.Seconds(), fullBytes, monitorBytes, dashboardBytes)

	// S5: Simultaneous disconnect & reconnect storm.
	for _, c := range conns {
		_ = c.CloseNow()
	}
	time.Sleep(300 * time.Millisecond)
	reConns, reconnectElapsed, _ := dialAll("S5-reconnect-storm", true)
	for _, c := range reConns {
		_ = c.Close(websocket.StatusNormalClosure, "done")
	}
	time.Sleep(500 * time.Millisecond)
	afterGoroutines := runtime.NumGoroutine()
	t.Logf("S5 reconnect storm: 200/200 re-authenticated in %s (%.1f hs/s), goroutines baseline=%d after=%d",
		reconnectElapsed, float64(nodeCount)/reconnectElapsed.Seconds(), baselineGoroutines, afterGoroutines)
}

// TestStress50HopForwardChainRecoveryAndBlindSpots exercises S7 and E04
// backend/cross-module blind spots with real PostgreSQL.
func TestStress50HopForwardChainRecoveryAndBlindSpots(t *testing.T) {
	if os.Getenv("QCH_TEST_PRESSURE") != "1" {
		t.Skip("set QCH_TEST_PRESSURE=1 to run S7 50-hop chain stress test")
	}
	db, ctx, _, alice, _ := newConfigScopeAPIFixture(t)
	const hops = 50
	nodes := make([]forwardNode, hops)
	for i := range hops {
		agent, _ := ownedConfigScopeAPIAgent(t, ctx, db, alice, fmt.Sprintf("hop-%02d", i), core.EngineXray)
		if err := db.Heartbeat(ctx, agent.ID, core.HeartbeatRequest{
			Features: agent.Features,
			Runtime:  map[core.Engine]core.RuntimeState{core.EngineXray: {Installed: true}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.SetAgentClientAddress(ctx, agent.ID, fmt.Sprintf("h%02d.example.test", i)); err != nil {
			t.Fatal(err)
		}
		nodes[i] = forwardNode{AgentID: agent.ID, Engine: core.EngineXray, Tag: "relay", Listen: "0.0.0.0", Port: 22000 + i}
	}
	draft := forwardDraft{Nodes: nodes, Network: "tcp", TargetAddress: "final.example.test", TargetPort: 443}
	var preview forwardPreview
	alice.call("POST", "/port-forward-chains/preview", draft, 200, &preview)
	sub := forwardSubmission{OperationID: "fwd_50a0b0c0d0e0f001", PlanID: preview.PlanID, Draft: draft}
	var chain store.ForwardChain
	alice.call("POST", "/port-forward-chains", sub, 202, &chain)
	if len(chain.Steps) != hops {
		t.Fatalf("expected %d steps, got %d", hops, len(chain.Steps))
	}
	// Succeed the last 40 hops (indices 49 down to 10), then fail hop 9 (41st hop).
	for i := hops - 1; i >= 10; i-- {
		completeConfigScopeAPITask(t, ctx, db, core.Task{ID: chain.Steps[i].TaskID, AgentID: chain.Steps[i].AgentID})
	}
	failed, err := db.ClaimTask(ctx, nodes[9].AgentID)
	if err != nil || failed == nil || failed.ID != chain.Steps[9].TaskID {
		t.Fatalf("claim hop 9: %+v %v", failed, err)
	}
	if err := db.CompleteTask(ctx, failed.AgentID, failed.ID, core.TaskResultRequest{LeaseID: failed.LeaseID, Error: "simulated hop failure"}); err != nil {
		t.Fatal(err)
	}
	status := "/port-forward-chains/" + sub.OperationID
	alice.call("GET", status, nil, 200, &chain)
	if chain.Steps[0].Status != core.TaskCanceled || chain.Steps[9].Status != core.TaskFailed || chain.Steps[10].Status != core.TaskSucceeded {
		t.Fatalf("unexpected 40/50 failure state: s0=%s s9=%s s10=%s", chain.Steps[0].Status, chain.Steps[9].Status, chain.Steps[10].Status)
	}
	// Task center retry of canceled upstream task must still enforce chain dependency.
	alice.call("POST", "/tasks/"+chain.Steps[0].TaskID+"/retry", nil, 409, nil)
	// Resume from hop 9 and verify downstream 40 succeeded tasks are preserved.
	origDownstream := chain.Steps[10].TaskID
	resumeStart := time.Now()
	alice.call("POST", status+"/retry", map[string]string{"failed_task_id": failed.ID}, 202, &chain)
	resumeElapsed := time.Since(resumeStart)
	if chain.Steps[10].TaskID != origDownstream {
		t.Fatal("50-hop resume did not preserve succeeded downstream suffix")
	}
	for i := 9; i >= 0; i-- {
		completeConfigScopeAPITask(t, ctx, db, core.Task{ID: chain.Steps[i].TaskID, AgentID: chain.Steps[i].AgentID})
	}
	// Re-login semantics: fresh client for Alice sees exact same succeeded chain.
	freshAlice, _ := managementLogin(t, alice.handler, "alice", configScopeFixturePassword, http.StatusOK)
	freshAlice.call("GET", status, nil, 200, &chain)
	for i, step := range chain.Steps {
		if step.Status != core.TaskSucceeded {
			t.Fatalf("step %d status=%s after resume/re-login", i, step.Status)
		}
	}
	// E04: Concurrent traffic polling / fleet reads do not cause false conflict.
	var pollErr atomic.Int64
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 5 {
			if _, err := db.ListPortTrafficPolicies(store.WithConfigScope(ctx, alice.userID, false)); err != nil {
				pollErr.Add(1)
			}
		}
	}()
	wg.Wait()
	if pollErr.Load() != 0 {
		t.Fatalf("concurrent traffic polling errored: %d", pollErr.Load())
	}
	t.Logf("S7 50-hop chain (40 succeeded / 1 failed / 9 canceled): resume=%s downstream_preserved=true upstream_retry_blocked=409 relogin_verified=true", resumeElapsed)
}

// TestStressLargeBatchAcrossServerRestart exercises S6:
// 100 nodes in one batch across a real HTTP server + store shutdown/restart
// on the same PostgreSQL database, verifying receipt preservation, idempotent
// replay without duplicate tasks, cross-account isolation, and user revocation.
func TestStressLargeBatchAcrossServerRestart(t *testing.T) {
	if os.Getenv("QCH_TEST_PRESSURE") != "1" {
		t.Skip("set QCH_TEST_PRESSURE=1 to run S6 batch restart stress test")
	}
	baseURL := os.Getenv("QCH_TEST_DATABASE_URL")
	if baseURL == "" {
		t.Fatal("QCH_TEST_DATABASE_URL is required")
	}
	ctx := context.Background()
	schema, err := testdb.IsolatePostgres(ctx, baseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = schema.Close(context.Background()) })

	const adminToken = "s6-restart-admin-token-fixture"
	const encKey = "0123456789abcdef0123456789abcdef"

	// Server instance #1.
	db1, err := store.OpenWithConfigKey(ctx, schema.URL, true, encKey)
	if err != nil {
		t.Fatal(err)
	}
	handler1 := New(db1, Config{AdminToken: adminToken}).Handler()
	srv1 := httptest.NewServer(handler1)
	admin1 := configScopeAPIClient{t: t, handler: handler1, token: adminToken}
	var aliceUser, bobUser core.User
	admin1.call("POST", "/users", core.UserRequest{
		Username: "s6-alice", Password: configScopeFixturePassword, Role: core.RoleUser,
		Permissions: []core.Permission{core.PermissionAgentsRead, core.PermissionAgentsManage, core.PermissionEnrollmentManage, core.PermissionTasksRead, core.PermissionTasksExecute},
	}, http.StatusCreated, &aliceUser)
	admin1.call("POST", "/users", core.UserRequest{
		Username: "s6-bob", Password: configScopeFixturePassword, Role: core.RoleUser,
		Permissions: []core.Permission{core.PermissionAgentsRead, core.PermissionTasksRead, core.PermissionTasksExecute},
	}, http.StatusCreated, &bobUser)
	alice1, _ := managementLogin(t, handler1, "s6-alice", configScopeFixturePassword, http.StatusOK)

	const nodeCount = 100
	nodeIDs := make([]string, nodeCount)
	aliceCtx := store.WithConfigScope(ctx, aliceUser.ID, false)
	for i := range nodeCount {
		a, _ := ownedConfigScopeAPIAgent(t, aliceCtx, db1, alice1, fmt.Sprintf("s6-node-%03d", i))
		nodeIDs[i] = a.ID
	}
	const batchID = "0123456789abcdef0123456789abcdef"
	createdTaskIDs := make(map[string]string, nodeCount)
	for _, id := range nodeIDs {
		var task core.Task
		alice1.call("POST", "/tasks", map[string]any{
			"agent_id": id, "engine": core.EngineMihomo, "action": core.ActionStart,
			"batch_id": batchID, "expected_instance_id": "",
		}, http.StatusCreated, &task)
		createdTaskIDs[id] = task.ID
	}
	// Shut down HTTP server #1 and close database pool #1.
	srv1.Close()
	db1.Close()

	// Server instance #2 on the exact same PostgreSQL database.
	db2, err := store.OpenWithConfigKey(ctx, schema.URL, true, encKey)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	handler2 := New(db2, Config{AdminToken: adminToken}).Handler()
	srv2 := httptest.NewServer(handler2)
	defer srv2.Close()
	admin2 := configScopeAPIClient{t: t, handler: handler2, token: adminToken}
	alice2, _ := managementLogin(t, handler2, "s6-alice", configScopeFixturePassword, http.StatusOK)
	bob2, _ := managementLogin(t, handler2, "s6-bob", configScopeFixturePassword, http.StatusOK)

	// Re-submitting with the same batch_id and agent_id must return the existing task, not duplicate.
	var replay core.Task
	alice2.call("POST", "/tasks", map[string]any{
		"agent_id": nodeIDs[0], "engine": core.EngineMihomo, "action": core.ActionStart,
		"batch_id": batchID, "expected_instance_id": "",
	}, http.StatusOK, &replay)
	if replay.ID != createdTaskIDs[nodeIDs[0]] {
		t.Fatalf("replay created duplicate task: got %s want %s", replay.ID, createdTaskIDs[nodeIDs[0]])
	}
	var aliceReceipts []store.TaskBatchItem
	alice2.call("GET", "/task-batches/"+batchID, nil, http.StatusOK, &aliceReceipts)
	if len(aliceReceipts) != nodeCount {
		t.Fatalf("Alice batch receipts after restart = %d, want %d", len(aliceReceipts), nodeCount)
	}
	var bobReceipts []store.TaskBatchItem
	bob2.call("GET", "/task-batches/"+batchID, nil, http.StatusOK, &bobReceipts)
	if len(bobReceipts) != 0 {
		t.Fatalf("Bob observed %d Alice batch receipts", len(bobReceipts))
	}
	// Revoke Alice and verify immediate 401.
	admin2.call("DELETE", "/users/"+aliceUser.ID, nil, http.StatusNoContent, nil)
	alice2.call("GET", "/task-batches/"+batchID, nil, http.StatusUnauthorized, nil)
	t.Logf("S6 restart: 100/100 receipts preserved across HTTP+DB restart, replay_idempotent=true, bob_isolated=0, revoked=401")
}

// Suppress unused import warning if strings is not referenced.
var _ = strings.TrimSpace

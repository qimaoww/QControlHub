package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket/wsjson"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

func diagnosticTestParameters() core.DiagnosticParameters {
	return core.DiagnosticParameters{Tool: "mtr", Protocol: "icmp", Provider: "disable-geoip", Count: 2, IntervalMS: 200, TimeoutMS: 200, MaxHops: 4, Size: 64, Port: 5201, Duration: 2, Streams: 1, Bandwidth: 1000000}
}

// A quiet probe may have no new result to wake the control plane. Renew its
// command over the socket with time to spare before the Agent's watchdog.
func TestNetworkDiagnosticRenewsQuietCommand(t *testing.T) {
	if core.DiagnosticCommandLease != 10*time.Second {
		t.Fatalf("default diagnostic command lease: %v", core.DiagnosticCommandLease)
	}
	db, ctx, admin, _ := newConfigScopeAccounts(t)
	features := []string{core.AgentFeatureNetworkDiagnostics}
	agent, key := enrollWSSAgentForUser(t, ctx, admin, db, "quiet-mtr", features)
	caps := core.DiagnosticCapabilities{
		Addresses: []string{"192.0.2.1"},
		Tools:     map[string]core.DiagnosticTool{"nexttrace": {Version: "built-in"}},
		Providers: map[string]string{"disable-geoip": ""},
	}
	heartbeat := core.HeartbeatRequest{Features: features, Diagnostics: &caps}
	if err := db.Heartbeat(ctx, agent.ID, heartbeat); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateDiagnosticCapabilities(ctx, agent.ID, &caps); err != nil {
		t.Fatal(err)
	}
	request := core.DiagnosticRequest{
		RequestID: "quiet-mtr", TargetMode: "ip", Parameters: diagnosticTestParameters(),
		Node1: core.DiagnosticEndpoint{AgentID: agent.ID, Address: caps.Addresses[0]},
		Node2: core.DiagnosticEndpoint{Address: "192.0.2.2"},
	}
	var session core.DiagnosticSession
	admin.call("POST", "/network-diagnostics", request, http.StatusCreated, &session)
	srv := New(db, Config{AdminToken: configScopeFixtureAdminToken})
	srv.diagnosticRenewalInterval = 150 * time.Millisecond
	server := httptest.NewServer(srv.Handler())
	defer server.Close()
	conn := dialPublicIPProbeWSS(t, ctx, server.URL, agent.ID, key)
	defer conn.CloseNow()
	if err := wsjson.Write(ctx, conn, core.WireMessage{Type: core.WireHeartbeat, Heartbeat: &heartbeat}); err != nil {
		t.Fatal(err)
	}
	frames := startWSSFrameReader(ctx, conn)
	// The initial dispatch and the creation signal may both be ready. Leave the
	// Agent silent across successive renewals to exercise the timer itself.
	for range 4 {
		message := readWSSFrameType(t, frames, core.WireDiagnostics, 2*time.Second)
		if len(message.Diagnostics) != 1 || message.Diagnostics[0].SessionID != session.ID || message.Diagnostics[0].Role != "probe" {
			t.Fatalf("unexpected renewed command: %+v", message.Diagnostics)
		}
	}
}

func TestNetworkDiagnosticsAuthorizationAndLifecycle(t *testing.T) {
	db, ctx, admin, alice, bob := newConfigScopeAPIFixture(t)
	a, _ := ownedConfigScopeAPIAgent(t, ctx, db, admin, "diagnostic-a")
	b, _ := ownedConfigScopeAPIAgent(t, ctx, db, admin, "diagnostic-b")
	for i, agent := range []core.Agent{a, b} {
		grantConfigScopeAPIAgent(t, ctx, db, agent, alice, 5201)
		caps := core.DiagnosticCapabilities{Tools: map[string]core.DiagnosticTool{"ping": {Version: "ICMP"}, "nexttrace": {Version: "v1.7.6"}, "iperf3": {Version: "3.18"}}, Providers: map[string]string{"disable-geoip": "", "ipdb.one": "missing credentials"}, Addresses: []string{[]string{"192.0.2.2", "192.0.2.3"}[i]}}
		if err := db.Heartbeat(ctx, agent.ID, core.HeartbeatRequest{Features: append(agent.Features, core.AgentFeatureNetworkDiagnostics)}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpdateDiagnosticCapabilities(ctx, agent.ID, &caps); err != nil {
			t.Fatal(err)
		}
	}
	var nodes []core.DiagnosticNode
	alice.call("GET", "/network-diagnostics/nodes", nil, 200, &nodes)
	if len(nodes) != 0 {
		t.Fatal("visibility was promoted to network execution")
	}
	access := acceptConfigScopeAPIInvitations(alice)
	for _, sh := range access.Shares {
		admin.call("PUT", "/agents/"+sh.AgentID+"/diagnostic-grants/"+sh.ID, map[string]bool{"enabled": true}, 204, nil)
	}
	alice.call("GET", "/network-diagnostics/nodes", nil, 200, &nodes)
	if len(nodes) != 2 {
		t.Fatalf("granted shared nodes: %+v", nodes)
	}
	endpoints := map[string]core.DiagnosticEndpoint{}
	for _, n := range nodes {
		endpoints[n.AgentID] = core.DiagnosticEndpoint{AgentID: n.AgentID, InstanceID: n.InstanceID, Address: n.Capabilities.Addresses[0]}
	}
	request := core.DiagnosticRequest{RequestID: "first", Node1: endpoints[a.ID], Node2: endpoints[b.ID], Parameters: diagnosticTestParameters(), Bidirectional: true}
	reverse := request
	reverse.RequestID = "native-reverse"
	reverse.Bidirectional = false
	reverse.Parameters.Tool = "iperf3"
	reverse.Parameters.Protocol = "tcp"
	reverse.Parameters.Reverse = true
	alice.call("POST", "/network-diagnostics", reverse, http.StatusConflict, nil)
	for _, size := range []int{-1, 27, 1501} {
		invalid := request
		invalid.Parameters.Size = size
		alice.call("POST", "/network-diagnostics", invalid, 400, nil)
	}
	invalid := request
	invalid.Node2.Address = "8.8.8.8"
	alice.call("POST", "/network-diagnostics", invalid, 400, nil)
	invalid = request
	invalid.Parameters.Provider = "ipdb.one"
	alice.call("POST", "/network-diagnostics", invalid, 409, nil)
	invalid = request
	invalid.Node2 = invalid.Node1
	alice.call("POST", "/network-diagnostics", invalid, 400, nil)
	// Denied raw sockets are not an installable dependency. Both the node
	// response and admission must retain the real failure until a new report.
	denied := core.DiagnosticCapabilities{Tools: map[string]core.DiagnosticTool{"nexttrace": {Error: "NextTrace 原始套接字检测被拒绝（EPERM）；检查 CAP_NET_RAW 并重启 Agent"}}, Providers: map[string]string{"disable-geoip": ""}, Addresses: []string{endpoints[a.ID].Address}}
	if err := db.UpdateDiagnosticCapabilities(ctx, a.ID, &denied); err != nil {
		t.Fatal(err)
	}
	alice.call("GET", "/network-diagnostics/nodes", nil, 200, &nodes)
	alice.call("POST", "/network-diagnostics", request, http.StatusConflict, nil)
	for _, n := range nodes {
		if n.AgentID == a.ID && (n.Capabilities.Tools["nexttrace"].Error == "" || n.Capabilities.Tools["nexttrace"].AutoInstall) {
			t.Fatal("permission failure advertised as ready/installable")
		}
	}
	restored := core.DiagnosticCapabilities{Tools: map[string]core.DiagnosticTool{"ping": {Version: "ICMP"}, "nexttrace": {Version: "NextTrace v1.7.6 (built-in)"}, "iperf3": {Version: "3.20"}}, Providers: map[string]string{"disable-geoip": "", "ipdb.one": "missing credentials"}, Addresses: []string{endpoints[a.ID].Address}}
	if err := db.UpdateDiagnosticCapabilities(ctx, a.ID, &restored); err != nil {
		t.Fatal(err)
	}
	var session core.DiagnosticSession
	alice.call("POST", "/network-diagnostics", request, 201, &session)
	alice.call("POST", "/network-diagnostics", request, 201, nil)
	// Consume creation notifications, then report one snapshot in each
	// direction. Neither progress nor its replay should trigger dispatch.
	for _, agent := range []core.Agent{a, b} {
		select {
		case <-db.DiagnosticReady(agent.ID):
		default:
			t.Fatal("missing creation signal")
		}
	}
	for _, suffix := range []string{"-forward", "-reverse"} {
		source := a.ID
		if suffix == "-reverse" {
			source = b.ID
		}
		progress := core.DiagnosticResult{ID: session.ID + suffix, State: "running", Sequence: 1, Output: json.RawMessage(`{"iteration":1,"stats":[]}`)}
		for range 2 {
			if err := db.CompleteDiagnosticCommand(ctx, source, progress); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, agent := range []core.Agent{a, b} {
		select {
		case <-db.DiagnosticReady(agent.ID):
			t.Fatal("MTR progress triggered a command feedback loop")
		default:
		}
	}

	wrong := request
	wrong.Parameters.Port = 5202
	alice.call("POST", "/network-diagnostics", wrong, 409, nil)
	bob.call("GET", "/network-diagnostics/"+session.ID, nil, 404, nil)
	bob.call("POST", "/network-diagnostics/"+session.ID+"/stop", nil, 404, nil)
	alice.call("GET", "/network-diagnostics/records/"+session.ID, nil, 404, nil)
	var task core.Task
	alice.call("GET", "/tasks/"+session.ID, nil, 200, &task)
	if task.Action != core.ActionNetworkDiagnostic {
		t.Fatal("missing ordinary task record")
	}
	if task, err := db.ClaimTask(ctx, a.ID); err != nil || task != nil {
		t.Fatalf("diagnostic occupied ordinary dispatch: %+v %v", task, err)
	}
	for _, agent := range []core.Agent{a, b} {
		commands, err := db.AgentDiagnosticCommands(ctx, agent.ID)
		if err != nil || len(commands) != 1 {
			t.Fatalf("dispatch: %+v %v", commands, err)
		}
		c := commands[0]
		if c.Source.AgentID != agent.ID {
			t.Fatal("incorrect direction")
		}
		state := "succeeded"
		if agent.ID == b.ID {
			state = "failed"
		}
		r := core.DiagnosticResult{ID: c.ID, State: state, Sequence: 2, Cleaned: true, Output: json.RawMessage(`{"schema_version":1,"stats":[]}`)}
		if err = db.CompleteDiagnosticCommand(ctx, agent.ID, r); err != nil {
			t.Fatal(err)
		}
		if err = db.CompleteDiagnosticCommand(ctx, agent.ID, r); err != nil {
			t.Fatal(err)
		}
	}
	alice.call("GET", "/network-diagnostics/"+session.ID, nil, 200, &session)
	if session.State != "failed" || len(session.Results) != 2 {
		t.Fatalf("single-sided failure discarded results: %+v", session)
	}
	alice.call("GET", "/tasks/"+session.ID, nil, 200, &task)
	if task.Status != core.TaskFailed {
		t.Fatal("task terminal status diverged")
	}
	var summaries []core.DiagnosticSession
	projected := alice.call("GET", "/network-diagnostics?view=summary&tool=mtr", nil, 200, &summaries)
	if len(summaries) != 1 || !summaries[0].SummaryOnly || len(summaries[0].Results) != 2 || bytes.Contains(projected, []byte("schema_version")) {
		t.Fatal("unexpected summary payload")
	}
	var recent []core.DiagnosticSession
	alice.call("GET", "/network-diagnostics?tool=mtr&known_terminal_ids="+session.ID, nil, 200, &recent)
	if len(recent) != 1 || recent[0].ID != session.ID || len(recent[0].Results) != 0 {
		t.Fatalf("known measurement not projected: %+v", recent)
	}
	alice.call("GET", "/network-diagnostics?view=activity", nil, 200, &recent)
	if len(recent) != 0 {
		t.Fatalf("completed session in active reservations: %+v", recent)
	}
	alice.call("GET", "/network-diagnostics?known_terminal_ids=one,,two", nil, 400, nil)
	bob.call("GET", "/network-diagnostics?known_terminal_ids="+session.ID, nil, 200, &recent)
	if len(recent) != 0 {
		t.Fatal("known ID exposed another account's session")
	}
	var page core.MeasurementPage
	alice.call("GET", "/network-diagnostics/records?date=all&status=failed&tool=mtr&limit=1&node="+b.ID, nil, 200, &page)
	if page.Total != 1 || len(page.Dates) != 1 || len(page.Records) != 1 || page.Records[0].ID != session.ID {
		t.Fatalf("archive: %+v", page)
	}
	if page.StartCursor == "" || page.StartCursor != page.EndCursor || page.Dates[0].Membership == "" {
		t.Fatal("missing page boundaries")
	}
	cursor := page.EndCursor
	var scoped core.MeasurementPage
	bob.call("GET", "/network-diagnostics/records?before="+cursor, nil, 200, &scoped)
	if scoped.Total != 0 || len(scoped.Dates) > 0 {
		t.Fatal("foreign cursor exposed another account")
	}
	for _, query := range []string{"before=bad", "before=" + cursor + "&after=" + cursor, "anchor=x&before=" + cursor, "node=%FF", "node=a%00b", "limit=5&limit=10", "timezone=UTC&timezone=UTC", "before=&before=" + cursor, "hide_ip=true&hide_ip=false"} {
		alice.call("GET", "/network-diagnostics/records?"+query, nil, 400, nil)
	}
	alice.call("GET", "/network-diagnostics/records?date=all&page=3&limit=1&anchor="+session.ID, nil, 200, &page)
	if page.Page != 1 || len(page.Records) != 1 || page.Records[0].ID != session.ID {
		t.Fatalf("failed to restore authorized page: %+v", page)
	}
	bob.call("GET", "/network-diagnostics/records?page=3&limit=1&anchor="+session.ID, nil, 200, &page)
	if page.Page != 3 || len(page.Records) != 0 {
		t.Fatalf("exposed another user's anchor: %+v", page)
	}
	alice.call("GET", "/network-diagnostics/records?anchor=%00", nil, 400, nil)
	alice.call("GET", "/network-diagnostics/records?date=2026-02-30", nil, 400, nil)
	alice.call("GET", "/network-diagnostics/records?limit=101", nil, 400, nil)
	var masked core.DiagnosticSession
	alice.call("GET", "/network-diagnostics/records/"+session.ID+"?hide_ip=true", nil, 200, &masked)
	if masked.Request.Node1.Address != "192.0.*.*" || len(masked.Results) != 2 {
		t.Fatalf("masked record: %+v", masked)
	}
	bob.call("GET", "/network-diagnostics/records/"+session.ID, nil, 404, nil)
	admin.call("GET", "/network-diagnostics/records", nil, 200, &page)
	if page.Total != 0 || len(page.Dates) != 0 {
		t.Fatal("leaked shared user's archive")
	}
	// An explicit numeric custom target grants no execution or data access on
	// any other managed node, and only the authorized source receives work.
	custom := request
	custom.TargetMode = "ip"
	custom.Bidirectional = false
	custom.RequestID = "custom-target"
	custom.Node2 = core.DiagnosticEndpoint{Address: "198.51.100.9"}
	custom.Parameters.Tool = "ping"
	for _, target := range []string{"--help", "8.8.8.8\n--tcp", "localhost", "127.0.0.1", "::1", "fe80::1%eth0", "255.255.255.255", "0.0.0.0", "224.0.0.1", "ff02::1"} {
		bad := custom
		bad.Node2.Address = target
		alice.call("POST", "/network-diagnostics", bad, 400, nil)
	}
	bad := custom
	bad.Node2.AgentID = b.ID
	alice.call("POST", "/network-diagnostics", bad, 400, nil)
	bad = custom
	bad.Bidirectional = true
	alice.call("POST", "/network-diagnostics", bad, 400, nil)
	var external core.DiagnosticSession
	alice.call("POST", "/network-diagnostics", custom, 201, &external)
	bob.call("GET", "/network-diagnostics/"+external.ID, nil, 404, nil)
	commands, e := db.AgentDiagnosticCommands(ctx, a.ID)
	if e != nil || len(commands) != 1 || commands[0].Target.Address != "198.51.100.9" {
		t.Fatalf("custom dispatch: %+v %v", commands, e)
	}
	if other, e := db.AgentDiagnosticCommands(ctx, b.ID); e != nil || len(other) != 0 {
		t.Fatalf("custom target dispatched to another node: %+v %v", other, e)
	}
	if e = db.CompleteDiagnosticCommand(ctx, a.ID, core.DiagnosticResult{ID: commands[0].ID, State: "succeeded", Cleaned: true, Output: json.RawMessage(`{"sent":2,"received":2}`)}); e != nil {
		t.Fatal(e)
	}
	alice.call("GET", "/network-diagnostics/"+external.ID, nil, 200, &external)
	alice.call("GET", "/tasks/"+external.ID, nil, 200, &task)
	if external.State != "succeeded" || task.Status != core.TaskSucceeded {
		t.Fatal("custom target result/task not accessible to source creator")
	}
	// Only the client needs to accept --reverse. The receiving node retains its listener role.
	restored.Tools["iperf3"] = core.DiagnosticTool{Version: "3.20", Reverse: true}
	if err := db.UpdateDiagnosticCapabilities(ctx, a.ID, &restored); err != nil {
		t.Fatal(err)
	}
	var reverseSession core.DiagnosticSession
	alice.call("POST", "/network-diagnostics", reverse, http.StatusCreated, &reverseSession)
	if !reverseSession.Request.Parameters.Reverse {
		t.Fatal("reverse direction was lost on admission")
	}
	alice.call("POST", "/network-diagnostics/"+reverseSession.ID+"/stop", nil, http.StatusNoContent, nil)
	for _, agent := range []core.Agent{a, b} {
		stops, err := db.AgentDiagnosticCommands(ctx, agent.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, stop := range stops {
			if err := db.CompleteDiagnosticCommand(ctx, agent.ID, core.DiagnosticResult{ID: stop.ID, State: "canceled", Cleaned: true}); err != nil {
				t.Fatal(err)
			}
		}
	}
	// A shared user's diagnostic key needs execution/read permissions, never
	// host administration. Revoking it stops both ends through reconciliation.
	permissions := []core.Permission{core.PermissionAgentsRead, core.PermissionTasksRead, core.PermissionTasksExecute}
	key, created := testCreateBusinessKey(t, alice, permissions)
	foreign, _ := testCreateBusinessKey(t, bob, permissions)
	weak, _ := testCreateBusinessKey(t, alice, []core.Permission{core.PermissionTasksRead})
	for _, path := range []string{"/network-diagnostics?view=summary", "/network-diagnostics/records?after=" + cursor} {
		weak.call("GET", path, nil, 403, nil)
		key.call("GET", path, nil, 200, nil)
		if raw := foreign.call("GET", path, nil, 200, nil); bytes.Contains(raw, []byte(session.ID)) {
			t.Fatal("foreign diagnostic key read another account")
		}
	}
	weak.call("GET", "/network-diagnostics", nil, 403, nil)
	weak.call("GET", "/network-diagnostics/records", nil, 403, nil)
	weak.call("GET", "/network-diagnostics/records/"+session.ID, nil, 403, nil)
	key.call("GET", "/network-diagnostics/records/"+session.ID, nil, 200, nil)
	foreign.call("GET", "/network-diagnostics/records/"+session.ID, nil, 404, nil)
	keyed := request
	keyed.RequestID = "key-created"
	var keyedSession core.DiagnosticSession
	key.call("POST", "/network-diagnostics", keyed, 201, &keyedSession)
	foreign.call("GET", "/network-diagnostics/"+keyedSession.ID, nil, 404, nil)
	foreign.call("POST", "/network-diagnostics/"+keyedSession.ID+"/stop", nil, 404, nil)
	foreign.call("POST", "/tasks/"+keyedSession.ID+"/retry", nil, 404, nil)
	alice.call("DELETE", "/settings/api-keys/"+created.Key.ID, nil, 200, nil)
	key.call("GET", "/network-diagnostics/"+keyedSession.ID, nil, 401, nil)
	for _, agent := range []core.Agent{a, b} {
		commands, e := db.AgentDiagnosticCommands(ctx, agent.ID)
		if e != nil || len(commands) != 1 || commands[0].Role != "stop" {
			t.Fatalf("revoked key still executable: %+v %v", commands, e)
		}
		if e = db.CompleteDiagnosticCommand(ctx, agent.ID, core.DiagnosticResult{ID: commands[0].ID, State: "canceled", Cleaned: true}); e != nil {
			t.Fatal(e)
		}
	}
	// A new retry revalidates both allocations and keeps the exact parameters.
	// A stale failed probe blocks retry until a real Agent capability report
	// replaces it. Recovery must not rewrite the old partial failure.
	recovered := core.DiagnosticCapabilities{Tools: map[string]core.DiagnosticTool{"nexttrace": {Error: "NextTrace 原始套接字检测被拒绝（EPERM）"}}, Providers: map[string]string{"disable-geoip": ""}, Addresses: []string{endpoints[a.ID].Address}}
	if err := db.UpdateDiagnosticCapabilities(ctx, a.ID, &recovered); err != nil {
		t.Fatal(err)
	}
	alice.call("POST", "/tasks/"+session.ID+"/retry", nil, http.StatusConflict, nil)
	recovered.Tools["nexttrace"] = core.DiagnosticTool{Version: "NextTrace v1.7.6 (built-in)"}
	if err := db.UpdateDiagnosticCapabilities(ctx, a.ID, &recovered); err != nil {
		t.Fatal(err)
	}
	alice.call("GET", "/network-diagnostics/nodes", nil, 200, &nodes)
	for _, n := range nodes {
		if n.AgentID == a.ID && n.Capabilities.Tools["nexttrace"].Error != "" {
			t.Fatal("node API retained old probe failure")
		}
	}
	alice.call("GET", "/network-diagnostics/"+session.ID, nil, 200, &session)
	if session.State != "failed" || len(session.Results) != 2 {
		t.Fatal("capability recovery rewrote history")
	}
	var retry core.Task
	alice.call("POST", "/tasks/"+session.ID+"/retry", nil, http.StatusCreated, &retry)
	for _, sh := range access.Shares {
		if sh.AgentID == b.ID {
			admin.call("PUT", "/agents/"+sh.AgentID+"/diagnostic-grants/"+sh.ID, map[string]any{"enabled": false, "revision": 1}, 204, nil)
		}
	}
	alice.call("GET", "/network-diagnostics/"+retry.ID, nil, 403, nil)
	alice.call("GET", "/network-diagnostics/records/"+session.ID, nil, 403, nil)
	alice.call("GET", "/network-diagnostics?view=summary&known_terminal_ids="+session.ID, nil, 200, &summaries)
	for _, item := range summaries {
		if item.ID == session.ID || item.ID == retry.ID {
			t.Fatal("revoked measurement in summary")
		}
	}
	alice.call("GET", "/network-diagnostics/records?node="+b.ID+"&after="+cursor, nil, 200, &scoped)
	if scoped.Total != 0 || len(scoped.Dates) > 0 {
		t.Fatal("revoked access via previous cursor")
	}
	alice.call("GET", "/network-diagnostics/records?node="+b.ID, nil, 200, &page)
	if page.Total != 0 || len(page.Dates) > 0 {
		t.Fatal("revoked measurement remained visible")
	}
	alice.call("GET", "/tasks/"+retry.ID, nil, 404, nil)
	for _, agent := range []core.Agent{a, b} {
		commands, err := db.AgentDiagnosticCommands(ctx, agent.ID)
		if err != nil || len(commands) != 1 || commands[0].Role != "stop" {
			t.Fatalf("revocation did not propagate to both endpoints: %+v %v", commands, err)
		}
		if err = db.CompleteDiagnosticCommand(ctx, agent.ID, core.DiagnosticResult{ID: commands[0].ID, State: "canceled", Cleaned: true}); err != nil {
			t.Fatal(err)
		}
	}
	wrong = request
	wrong.RequestID = "forged"
	wrong.Node2.Address = "8.8.8.8"
	alice.call("POST", "/network-diagnostics", wrong, 403, nil)
}

func TestDiagnosticReadQueryValidation(t *testing.T) {
	const token = "diagnostic-query-validation-test-token"
	handler := New(nil, Config{AdminToken: token}).Handler()
	for _, path := range []string{"?view=summary&view=activity", "?known_terminal_ids=%ff", "?tool=ping&tool=mtr", "?view=%GG", "/records?node=%00", "/records?anchor=%ff", "/records?after=%00", "/records?hide_ip=true&hide_ip=false", "/records?timezone=UTC&timezone=UTC", "/records/bad%00id", "/bad%ffid"} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/network-diagnostics"+path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, r)
		if out.Code != 400 {
			t.Errorf("%s: got %d", path, out.Code)
		}
	}
}

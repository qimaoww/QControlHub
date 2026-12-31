package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/authn"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
	"github.com/qimaoww/qcontrolhub/internal/testdb"
)

func TestIPQualityAPIAndWebSocketLifecycle(t *testing.T) {
	url := os.Getenv("QCH_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("requires PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	schema, err := testdb.IsolatePostgres(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer schema.Close(context.Background())
	db, err := store.Open(ctx, schema.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	server := New(db, Config{AdminToken: "quality-admin", OperatorTokens: []string{"quality-operator"}, ReadonlyTokens: []string{"quality-reader"}})
	handler := server.Handler()
	call := func(method, path, token string, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(method, "/api/v1"+path, bytes.NewReader(encoded))
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, response.Code, want, response.Body.String())
		}
		return response
	}
	day := time.Now().UTC().Format(time.DateOnly)
	call("GET", "/ip-quality?date="+day, "", nil, 401)
	empty := call("GET", "/ip-quality?date="+day, "quality-reader", nil, 200)
	if !strings.Contains(empty.Body.String(), `"records":[]`) || !strings.Contains(empty.Body.String(), `"schedules":[]`) || !strings.Contains(empty.Body.String(), `"dates":[]`) {
		t.Fatalf("empty history did not return arrays: %s", empty.Body.String())
	}
	call("GET", "/ip-quality", "", nil, 401)
	call("GET", "/ip-quality", "quality-reader", nil, 200)
	for _, path := range []string{"/ip-quality?date=2026-02-30", "/ip-quality?timezone=Invalid/Zone", "/ip-quality?date=" + day + "&timezone=Invalid/Zone"} {
		call("GET", path, "quality-admin", nil, 400)
	}
	credential, err := db.CreateEnrollmentToken(ctx, core.EnrollmentTokenRequest{Name: "quality API"})
	if err != nil {
		t.Fatal(err)
	}
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := db.EnrollAgent(ctx, core.EnrollRequest{Name: "quality-node", OS: "linux", Arch: "amd64",
		PublicKey: authn.EncodePublicKey(publicKey), Capabilities: []core.Engine{core.EngineMihomo}}, credential.Token)
	if err != nil {
		t.Fatal(err)
	}
	input := map[string]string{"agent_id": agent.ID}
	generic := core.TaskRequest{AgentID: agent.ID, Action: core.ActionIPQuality}
	call("POST", "/ip-quality", "quality-reader", input, 403)
	call("POST", "/ip-quality", "quality-operator", input, 403)
	call("POST", "/tasks", "quality-operator", generic, 403)
	call("POST", "/ip-quality", "quality-admin", input, 409)
	call("PUT", "/ip-quality/schedules/"+agent.ID, "quality-admin", map[string]bool{}, 400)
	call("PUT", "/ip-quality/schedules/"+agent.ID, "quality-operator", map[string]bool{"enabled": true}, 403)
	beat := core.HeartbeatRequest{Features: []string{core.AgentFeatureIPQuality, core.AgentFeatureIPQualityOptions}}
	if err := db.Heartbeat(ctx, agent.ID, beat); err != nil {
		t.Fatal(err)
	}
	// Reproduce the reported post-upgrade database, including its applied v73
	// ledger. Both entry points fail before dispatch, then formal startup repairs
	// the same schema and the rest of this test exercises the signed WSS lifecycle.
	connectionDB, err := pgx.Connect(ctx, schema.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer connectionDB.Close(context.Background())
	if _, err := connectionDB.Exec(ctx, `DELETE FROM tasks WHERE action='panel-failure'; ALTER TABLE tasks ADD CHECK
		(engine IN ('mihomo','xray','sing-box','ss-rust') OR (action='upgrade-agent' AND engine=''));
		DELETE FROM qcontrolhub_schema_migrations;
		INSERT INTO qcontrolhub_schema_migrations(version) VALUES(73)`); err != nil {
		t.Fatal(err)
	}
	response := call("POST", "/ip-quality", "quality-admin", input, 500)
	var failure struct {
		Error, Code, Stage string
		RequestID          string `json:"request_id"`
		FailureSaved       bool   `json:"failure_saved"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil ||
		failure.Code != "task_schema_incompatible" || failure.Stage != "task_creation" ||
		failure.RequestID == "" || response.Header().Get("X-Request-ID") != failure.RequestID ||
		!strings.Contains(failure.Error, "尚未进入 Agent") {
		t.Fatalf("schema error lost actionable feedback: %s %v", response.Body.String(), err)
	}
	call("POST", "/tasks", "quality-admin", generic, 500)
	var tasksBefore int
	if err := connectionDB.QueryRow(ctx, `SELECT count(*) FROM tasks`).Scan(&tasksBefore); err != nil || tasksBefore != 0 {
		t.Fatalf("failed creation persisted a task: %d %v", tasksBefore, err)
	}
	upgraded, err := store.Open(ctx, schema.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	upgraded.Close()
	for _, bad := range []core.TaskRequest{
		{AgentID: agent.ID, Action: core.ActionIPQuality, Engine: core.EngineMihomo},
		{AgentID: agent.ID, Action: core.ActionIPQuality, CoreSource: "https://example.test/evil.sh"},
		{AgentID: agent.ID, Action: core.ActionIPQuality, TCPSettings: core.TCPSettings{"net.core.default_qdisc": "fq"}},
		{AgentID: agent.ID, Action: core.ActionStatus},
		{AgentID: agent.ID, Action: "unknown", Engine: core.EngineMihomo},
		{AgentID: agent.ID, Action: core.ActionStatus, Engine: "unknown"},
	} {
		call("POST", "/tasks", "quality-admin", bad, 400)
	}
	var task core.Task
	if err := json.Unmarshal(call("POST", "/ip-quality", "quality-admin", input, 201).Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}
	call("POST", "/ip-quality", "quality-admin", input, 200)
	call("PUT", "/ip-quality/schedules/"+agent.ID, "quality-admin", map[string]bool{"enabled": true}, 200)
	call("PUT", "/ip-quality/schedules/"+agent.ID, "quality-admin", map[string]bool{"enabled": false}, 200)

	// Exercise the real signed Agent transport, not just direct store calls.
	httpServer := httptest.NewServer(handler)
	defer httpServer.Close()
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/agent/v1/connect"
	handshake, _ := http.NewRequestWithContext(ctx, http.MethodGet, wsURL, nil)
	if err := authn.SignRequest(handshake, nil, agent.ID, privateKey, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	connection, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: handshake.Header, Subprotocols: []string{"qcontrolhub.agent.v1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close(websocket.StatusNormalClosure, "quality test complete")
	var message core.WireMessage
	if err := wsjson.Read(ctx, connection, &message); err != nil || message.Type != core.WireHello {
		t.Fatalf("hello = %+v %v", message, err)
	}
	if err := wsjson.Write(ctx, connection, core.WireMessage{Type: core.WireHeartbeat, Heartbeat: &beat}); err != nil {
		t.Fatal(err)
	}
	if err := wsjson.Read(ctx, connection, &message); err != nil || message.Type != core.WireTask || message.Task.ID != task.ID {
		t.Fatalf("task = %+v %v", message, err)
	}
	report, err := core.ParseIPQualityReports([]byte(`{"Head":{"IP":"203.0.113.1"},"Info":{},"Type":{},"Score":{"IPQS":"null"},"Factor":{},"Media":{},"Mail":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	report.ReportsText = []string{"IP质量体检报告(Lite)：203.0.113.1\nIP2Location：  3|低风险\n"}
	if err := wsjson.Write(ctx, connection, core.WireMessage{Type: core.WireResult, Result: &core.TaskResultEnvelope{
		TaskID: task.ID, Result: core.TaskResultRequest{LeaseID: message.Task.LeaseID, Success: true, IPQuality: &report},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := wsjson.Read(ctx, connection, &message); err != nil || message.Type != core.WireResultAck || message.TaskID != task.ID {
		t.Fatalf("ack = %+v %v", message, err)
	}
	var history core.IPQualityHistory
	historyBody := call("GET", "/ip-quality?date="+day, "quality-admin", nil, 200).Body.Bytes()
	if err := json.Unmarshal(historyBody, &history); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(historyBody), "reports_text") {
		t.Fatal("history response leaked the printed report text")
	}
	if len(history.Records) != 1 || history.Records[0].Result == nil || history.Records[0].Status != core.TaskSucceeded {
		t.Fatalf("wire result was not persisted: %+v", history)
	}
	if len(history.Dates) != 1 || history.Dates[0] != day {
		t.Fatalf("API omitted available detection dates: %+v", history.Dates)
	}
	if len(history.Records[0].Archives) != 1 {
		t.Fatal("report was not archived")
	}
	var summary core.IPQualityHistory
	if err := json.Unmarshal(call("GET", "/ip-quality?view=dashboard", "quality-admin", nil, 200).Body.Bytes(), &summary); err != nil ||
		len(summary.Records) != 1 || summary.Records[0].TaskID != task.ID || summary.Records[0].Status != core.TaskSucceeded ||
		summary.Records[0].Result != nil || len(summary.Records[0].Archives)+len(summary.Dates)+len(summary.Schedules) != 0 {
		t.Fatalf("unexpected dashboard response: %+v %v", summary, err)
	}
	call("GET", "/ip-quality?view=dashboard&date="+day, "quality-admin", nil, 400)
	validator := call("GET", "/ip-quality", "quality-admin", nil, 200).Header().Get("ETag")
	conditional := func(path, token string, want int) {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/v1/ip-quality"+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("If-None-Match", validator)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if validator == "" || rec.Code != want || (want == 304 && (rec.Body.Len() != 0 || rec.Header().Get("ETag") != validator)) {
			t.Fatalf("conditional history status=%d size=%d", rec.Code, rec.Body.Len())
		}
	}
	conditional("", "quality-admin", 304)
	conditional("?date="+day, "quality-admin", 200)
	conditional("", "quality-reader", 200)
	if _, err := connectionDB.Exec(ctx, `UPDATE ip_quality_archives SET rendered_at=rendered_at+interval '1 second' WHERE task_id=$1`, task.ID); err != nil {
		t.Fatal(err)
	}
	conditional("", "quality-admin", 200)
	if err := json.Unmarshal(call("GET", "/ip-quality", "quality-admin", nil, 200).Body.Bytes(), &history); err != nil ||
		history.Date != "" || len(history.Records) != 1 || history.Records[0].TaskID != task.ID {
		t.Fatalf("latest API did not return the stored report: %+v %v", history, err)
	}
	archivePath := "/ip-quality/" + task.ID + "/archives/4"
	for _, suffix := range []string{"", "?download=1", "?layout=aligned"} {
		response := call("GET", archivePath+suffix, "quality-admin", nil, 200)
		if !strings.HasPrefix(response.Body.String(), "<svg") ||
			strings.Join(ipQualityRenderedLines(response.Body.String()), "\n") != strings.TrimSuffix(report.ReportsText[0], "\n") ||
			response.Header().Get("Content-Type") != "image/svg+xml" || response.Header().Get("Cache-Control") != "no-store" ||
			!strings.Contains(response.Header().Get("Content-Security-Policy"), "sandbox") {
			t.Fatal("archive is not a panel-rendered SVG or lost browser isolation")
		}
		if (suffix != "?download=1") != strings.HasPrefix(response.Header().Get("Content-Disposition"), "inline;") {
			t.Fatal("incorrect preview/download disposition")
		}
	}
	original := call("GET", archivePath, "quality-admin", nil, 200).Body.String()
	for _, suffix := range []string{"?mask_ip=true", "?layout=aligned&mask_ip=true", "?download=1&mask_ip=true"} {
		response := call("GET", archivePath+suffix, "quality-admin", nil, 200)
		want := strings.ReplaceAll(strings.TrimSpace(report.ReportsText[0]), "203.0.113.1", "203.0.*.*")
		if got := strings.Join(ipQualityRenderedLines(response.Body.String()), "\n"); got != want {
			t.Fatalf("masked SVG text = %q, want %q", got, want)
		}
		if strings.HasPrefix(response.Header().Get("Content-Disposition"), "attachment") != strings.Contains(suffix, "download=1") {
			t.Fatal("wrong masked SVG disposition")
		}
	}
	if got := call("GET", archivePath+"?mask_ip=false", "quality-admin", nil, 200).Body.String(); got != original {
		t.Fatal("masking modified the original archive")
	}
	for _, suffix := range []string{"?mask_ip=", "?mask_ip=typo", "?mask_ip=false&mask_ip=true", "?mask_ip=%zz", "?mask_ip=true;download=1"} {
		call("GET", archivePath+suffix, "quality-admin", nil, 400)
	}
	call("GET", archivePath+"?mask_ip=true", "", nil, 401)
	call("GET", archivePath+"?mask_ip=true", "quality-reader", nil, 404)
	call("GET", archivePath, "", nil, 401)
	call("GET", archivePath, "quality-reader", nil, 404)
	call("GET", archivePath+"?layout=aligned", "quality-reader", nil, 404)
	call("GET", "/ip-quality/"+task.ID+"/archives/6", "quality-admin", nil, 404)
	call("GET", "/ip-quality/"+task.ID+"/archives/7", "quality-admin", nil, 400)
	reader := call("GET", "/ip-quality?date="+day, "quality-reader", nil, 200)
	if strings.Contains(reader.Body.String(), "203.0.113.1") {
		t.Fatal("read-only token inherited another principal's report")
	}
	if !strings.Contains(reader.Body.String(), `"dates":[]`) {
		t.Fatal("read-only token inherited another principal's detection dates")
	}
	if strings.Contains(call("GET", "/ip-quality", "quality-reader", nil, 200).Body.String(), "203.0.113.1") {
		t.Fatal("latest API leaked another principal's report")
	}

	// An otherwise valid result that JSONB cannot store must be ACKed as a
	// failed task, and the same authenticated connection must remain usable.
	bad := core.IPQualityResult{Reports: []json.RawMessage{
		json.RawMessage(`{"Head":{"IP":"203.0.113.1"},"Info":{"Organization":"provider\u0000value"},"Type":{},"Score":{},"Factor":{},"Media":{},"Mail":{}}`),
	}, ReportsText: []string{"IP质量体检报告：203.0.113.1\n"}}
	badXML := core.IPQualityResult{Reports: report.Reports,
		ReportsText: []string{"IP质量体检报告：203.0.113.1\n运营商：bad\ufffevalue"}}
	const v6 = "2001:db8:1234:5678:90ab:cdef:1234:5678"
	dualStack := core.IPQualityResult{
		Reports:     []json.RawMessage{report.Reports[0], bytes.ReplaceAll(report.Reports[0], []byte("203.0.113.1"), []byte(v6))},
		ReportsText: []string{report.ReportsText[0], "IP质量体检报告(Lite)：" + v6},
	}
	for _, test := range []struct {
		report core.IPQualityResult
		status core.TaskStatus
	}{{bad, core.TaskFailed}, {badXML, core.TaskFailed}, {dualStack, core.TaskSucceeded}} {
		if err := json.Unmarshal(call("POST", "/ip-quality", "quality-admin", input, 201).Body.Bytes(), &task); err != nil {
			t.Fatal(err)
		}
		if err := wsjson.Read(ctx, connection, &message); err != nil || message.Type != core.WireTask ||
			message.Task == nil || message.Task.ID != task.ID {
			t.Fatalf("follow-up task = %+v %v", message, err)
		}
		if err := wsjson.Write(ctx, connection, core.WireMessage{Type: core.WireResult, Result: &core.TaskResultEnvelope{
			TaskID: task.ID, Result: core.TaskResultRequest{LeaseID: message.Task.LeaseID, Success: true, IPQuality: &test.report},
		}}); err != nil {
			t.Fatal(err)
		}
		if err := wsjson.Read(ctx, connection, &message); err != nil || message.Type != core.WireResultAck || message.TaskID != task.ID {
			t.Fatalf("unsavable/follow-up result was not acknowledged: %+v %v", message, err)
		}
		var history core.IPQualityHistory
		if err := json.Unmarshal(call("GET", "/ip-quality?date="+day, "quality-admin", nil, 200).Body.Bytes(), &history); err != nil {
			t.Fatal(err)
		}
		if len(history.Records) != 1 || history.Records[0].TaskID != task.ID || history.Records[0].Status != test.status ||
			(history.Records[0].Result != nil) != (test.status == core.TaskSucceeded) {
			t.Fatalf("follow-up history: %+v", history)
		}
		latestBody := call("GET", "/ip-quality", "quality-admin", nil, 200).Body.Bytes()
		if err := json.Unmarshal(latestBody, &history); err != nil || len(history.Records) != 1 ||
			history.Records[0].TaskID != task.ID || strings.Contains(string(latestBody), "reports_text") {
			t.Fatalf("latest follow-up history: %+v %v", history, err)
		}
		previous := history.Records[0].LastSuccessful
		if (test.status == core.TaskFailed) != (previous != nil) || previous != nil &&
			(previous.Result == nil || len(previous.Archives) != 1 || previous.TaskID == task.ID) {
			t.Fatalf("latest API lost or misattributed the previous report: %+v", history)
		}
		if test.status == core.TaskFailed {
			call("GET", "/ip-quality/"+task.ID+"/archives/4", "quality-admin", nil, 404)
		} else if err := validateRenderedSVG(call("GET", "/ip-quality/"+task.ID+"/archives/4", "quality-admin", nil, 200).Body.Bytes()); err != nil {
			t.Fatalf("successful task served invalid SVG: %v", err)
		}
	}

	v6Archive := "/ip-quality/" + task.ID + "/archives/6"
	for _, suffix := range []string{"?layout=aligned&mask_ip=true", "?download=1&mask_ip=true"} {
		masked := call("GET", v6Archive+suffix, "quality-admin", nil, 200)
		if got := strings.Join(ipQualityRenderedLines(masked.Body.String()), "\n"); got != "IP质量体检报告(Lite)：2001:db8:1234:*:*:*:*:*" {
			t.Fatalf("masked IPv6 archive = %q", got)
		}
	}
	if got := ipQualityRenderedLines(call("GET", v6Archive, "quality-admin", nil, 200).Body.String()); len(got) != 1 || got[0] != dualStack.ReportsText[1] {
		t.Fatal("original IPv6 archive changed")
	}

	t.Run("same-family options and archives", func(t *testing.T) {
		for _, opts := range []any{map[string]int{"family": 5}, map[string]string{"language": "en -x proxy"}, map[string]int{"timeout_seconds": 601}, map[string]string{"address": "8.8.8.8"}} {
			call("POST", "/ip-quality", "quality-admin", map[string]any{"agent_id": agent.ID, "options": opts}, 400)
		}
		options := core.IPQualityOptions{Family: 4, AllIPs: true, Language: "en", TimeoutSeconds: 120}
		body := map[string]any{"agent_id": agent.ID, "options": options}
		var custom core.Task
		if err := json.Unmarshal(call("POST", "/ip-quality", "quality-admin", body, 201).Body.Bytes(), &custom); err != nil {
			t.Fatal(err)
		}
		call("POST", "/ip-quality", "quality-admin", body, 200)
		call("POST", "/ip-quality", "quality-admin", input, 409)
		var delivery core.WireMessage
		if err := wsjson.Read(ctx, connection, &delivery); err != nil || delivery.Task == nil || delivery.Task.ID != custom.ID || delivery.Task.IPQualityOptions == nil || *delivery.Task.IPQualityOptions != options {
			t.Fatalf("custom task: %+v %v", delivery.Task, err)
		}
		batch := core.IPQualityResult{Options: &options, Reports: []json.RawMessage{report.Reports[0], bytes.ReplaceAll(report.Reports[0], []byte("203.0.113.1"), []byte("203.0.113.2"))},
			ReportsText: []string{"IP QUALITY CHECK REPORT: 203.0.113.1", "IP QUALITY CHECK REPORT(LITE): 203.0.113.2"},
			Failures:    []core.IPQualityFailure{{IP: "203.0.113.3", Reason: "timeout"}}}
		if err := wsjson.Write(ctx, connection, core.WireMessage{Type: core.WireResult, Result: &core.TaskResultEnvelope{TaskID: custom.ID, Result: core.TaskResultRequest{LeaseID: delivery.Task.LeaseID, Success: true, IPQuality: &batch}}}); err != nil {
			t.Fatal(err)
		}
		if err := wsjson.Read(ctx, connection, &delivery); err != nil || delivery.Type != core.WireResultAck || delivery.TaskID != custom.ID {
			t.Fatalf("batch ACK: %+v %v", delivery, err)
		}
		var recent core.IPQualityHistory
		if err := json.Unmarshal(call("GET", "/ip-quality", "quality-admin", nil, 200).Body.Bytes(), &recent); err != nil {
			t.Fatal(err)
		}
		r := recent.Records[0]
		if r.TaskID != custom.ID || r.Status != core.TaskSucceeded || len(r.Archives) != 2 || r.Archives[1].Index != 1 || r.Result == nil || len(r.Result.Failures) != 1 || len(r.Result.ReportsText) != 0 {
			t.Fatalf("batch history: %+v", r)
		}
		path := "/ip-quality/" + custom.ID + "/archives/4"
		for _, check := range []struct{ query, want string }{{"", "IP QUALITY CHECK REPORT: 203.0.113.1"}, {"?index=1&layout=aligned", batch.ReportsText[1]}, {"?index=1&mask_ip=true&download=1", "IP QUALITY CHECK REPORT(LITE): 203.0.*.*"}} {
			lines := ipQualityRenderedLines(call("GET", path+check.query, "quality-admin", nil, 200).Body.String())
			if len(lines) != 1 || lines[0] != check.want {
				t.Fatalf("wrong archive: %q", lines)
			}
		}
		call("GET", path+"?index=1", "quality-reader", nil, 404)
		call("GET", path+"?index=2", "quality-admin", nil, 404)
		for _, suffix := range []string{"?index=-1", "?index=1&index=0", "?index="} {
			call("GET", path+suffix, "quality-admin", nil, 400)
		}
	})

	t.Run("masked archive uses the original resource scope", func(t *testing.T) {
		admin := configScopeAPIClient{t: t, handler: handler, token: "quality-admin"}
		var key struct{ Secret string }
		admin.call("POST", "/settings/api-keys", core.APIKeyInput{Name: "report viewer", Mode: core.APIKeyReadOnly,
			Permissions: []core.Permission{core.PermissionAgentsRead}}, 201, &key)
		viewer := configScopeAPIClient{t: t, handler: handler, token: key.Secret}
		masked := viewer.call("GET", archivePath+"?mask_ip=true", nil, 200, nil)
		if !strings.Contains(strings.Join(ipQualityRenderedLines(string(masked)), "\n"), "203.0.*.*") {
			t.Fatal("read-only key did not receive the masked report")
		}

		var user core.User
		admin.call("POST", "/users", core.UserRequest{Username: "report-reader", Password: configScopeFixturePassword,
			Role: core.RoleUser, Permissions: []core.Permission{core.PermissionAgentsRead}}, 201, &user)
		reader, _ := managementLogin(t, handler, user.Username, configScopeFixturePassword, 200)
		reader.userID = user.ID
		reader.call("GET", archivePath+"?mask_ip=true", nil, 404, nil)
		beat.Features = append(beat.Features, core.AgentFeatureSharedTraffic, core.AgentFeatureSharedEngines, core.AgentFeatureIndependentEgress)
		if err := db.Heartbeat(ctx, agent.ID, beat); err != nil {
			t.Fatal(err)
		}
		grantConfigScopeAPIAgent(t, ctx, db, agent, reader, 21801)
		reader.call("GET", archivePath+"?mask_ip=true", nil, 404, nil)
	})

	// Historical SVGs may outlive their printed source. A masked download
	// must fail without sending any part of the original attachment.
	if _, err := connectionDB.Exec(ctx, `UPDATE ip_quality_archives SET source_text=NULL WHERE task_id=$1`, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := connectionDB.Exec(ctx, `UPDATE ip_quality_reports SET result = result - 'reports_text' WHERE task_id=$1`, task.ID); err != nil {
		t.Fatal(err)
	}
	legacyArchive := "/ip-quality/" + task.ID + "/archives/4"
	failedMask := call("GET", legacyArchive+"?download=1&mask_ip=true", "quality-admin", nil, 409)
	if failedMask.Header().Get("Content-Disposition") != "" || strings.Contains(failedMask.Body.String(), "<svg") {
		t.Fatal("masked download fell back to original archive")
	}
	call("GET", legacyArchive+"?download=1", "quality-admin", nil, 200)

}

package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/authn"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
	"github.com/qimaoww/qcontrolhub/internal/testdb"
)

func TestTrafficUsageIncludesEndOfLargeMonth(t *testing.T) {
	db, ctx, conn := passwordLoginStore(t)
	if _, err := conn.Exec(ctx, `
		INSERT INTO agents(id,name,os,arch,capabilities,public_key,last_seen,enrolled_at)
		VALUES ('agt_large','monthly','linux','amd64','[]',decode(repeat('00',32),'hex'),now(),now());
		INSERT INTO port_traffic_daily_usage
		(policy_id,reset_generation,usage_date,agent_id,name,engine,port,protocol,received_bytes,sent_bytes,used_bytes,
		 sample_count,first_reported_at,last_reported_at)
		SELECT 'trf_'||lpad(to_hex(port),16,'0'),1,date '2026-01-01'+day_offset,'agt_large','usage','mihomo',port,'tcp',1,2,3,1,now(),now()
		FROM generate_series(1,3300) port CROSS JOIN generate_series(0,30) day_offset`); err != nil {
		t.Fatal(err)
	}
	const token = "traffic-month-test-admin-token"
	server := httptest.NewServer(New(db, Config{AdminToken: token}).Handler())
	defer server.Close()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/v1/traffic-usage?month=2026-01", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	for _, invalid := range []string{"view=other", "view=summary&view=dashboard", "agent_id=ag%00t&view=summary", "view=summary&agent_id=%FF"} {
		bad := request.Clone(ctx)
		bad.URL.RawQuery = invalid
		response, err := server.Client().Do(bad)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != 400 {
			t.Fatalf("%s: status %d", invalid, response.StatusCode)
		}
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var result struct {
		Month    string `json:"month"`
		Timezone string `json:"timezone"`
		Days     []struct {
			Day  string `json:"day"`
			Port int    `json:"port"`
			Used int    `json:"used_bytes"`
		} `json:"days"`
	}
	decoder := json.NewDecoder(response.Body)
	if err := decoder.Decode(&result); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 200 || result.Month != "2026-01" || result.Timezone != "UTC" || len(result.Days) != 3300*31 {
		t.Fatalf("incomplete traffic response: %d %q %q days=%d", response.StatusCode, result.Month, result.Timezone, len(result.Days))
	}
	if last := result.Days[len(result.Days)-1]; last.Day != "2026-01-31" || last.Port != 3300 || last.Used != 3 {
		t.Fatalf("last daily sample: %+v", last)
	}
	for i := range 32 {
		idle, err := db.BuildTrafficRollup(ctx)
		if err != nil || idle != (i == 31) {
			t.Fatalf("build day %d: idle=%t err=%v", i, idle, err)
		}
	}
	for _, view := range []string{"summary", "dashboard"} {
		q := request.Clone(ctx)
		q.URL.RawQuery += "&view=" + view
		r, err := server.Client().Do(q)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(r.Body)
		r.Body.Close()
		var summary struct {
			Month, Timezone string
			Days            []struct {
				Day     string `json:"day"`
				Count   int    `json:"policy_count"`
				Used    int    `json:"used_bytes"`
				Current *int   `json:"current_policy_count"`
			}
		}
		if err != nil || r.StatusCode != 200 || json.Unmarshal(body, &summary) != nil || len(summary.Days) != 31 || summary.Month != result.Month || summary.Timezone != "UTC" || strings.Contains(string(body), "trf_") {
			t.Fatalf("%s status=%d rows=%d bytes=%d err=%v", view, r.StatusCode, len(summary.Days), len(body), err)
		}
		for index, day := range summary.Days {
			if day.Day != result.Days[index*3300].Day || day.Count != 3300 || day.Used != 9900 || (day.Current != nil) != (view == "dashboard") {
				t.Fatalf("%s day %d: %+v", view, index, day)
			}
		}
		t.Logf("102300 detail rows: %d JSON bytes; %s: %d rows, %d bytes", decoder.InputOffset(), view, len(summary.Days), len(body))
	}
}

func TestTrafficSyncPreservesPortsThroughReconnectWithPostgreSQL(t *testing.T) {
	databaseURL := os.Getenv("QCH_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("requires PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	schema, err := testdb.IsolatePostgres(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer schema.Close(context.Background())
	db, err := store.Open(ctx, schema.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	enrollment, err := db.CreateEnrollmentToken(ctx, core.EnrollmentTokenRequest{Name: "traffic sync"})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := db.EnrollAgent(ctx, core.EnrollRequest{
		Name: "traffic sync", OS: "linux", Arch: "amd64", Capabilities: []core.Engine{core.EngineXray}, Features: []string{core.AgentFeatureIndependentEgress},
		PublicKey: authn.EncodePublicKey(randomEnrollmentKey(t)),
	}, enrollment.Token)
	if err != nil {
		t.Fatal(err)
	}

	const token = "traffic-sync-test-admin-token"
	server := New(db, Config{AdminToken: token})
	handler := server.Handler()
	call := func(method, body string) (int, []byte) {
		t.Helper()
		request := httptest.NewRequest(method, "/api/v1/traffic-endpoints/sync", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Header().Get("Cache-Control") != "no-store" && response.Code == http.StatusOK {
			t.Fatal("cacheable scan")
		}
		return response.Code, response.Body.Bytes()
	}
	preview := func() store.TrafficSyncPreview {
		t.Helper()
		code, body := call(http.MethodGet, "")
		var p store.TrafficSyncPreview
		if err := json.Unmarshal(body, &p); err != nil || code != 200 {
			t.Fatalf("preview %d %s %v", code, body, err)
		}
		return p
	}
	sync := func(snapshot string, port int) int {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"snapshot": snapshot, "selections": []core.TrafficSyncSelection{{AgentID: agent.ID, Port: port}}})
		code, _ := call(http.MethodPost, string(body))
		return code
	}
	c, err := db.SaveAgentConfig(ctx, core.Config{AgentID: agent.ID, Engine: core.EngineXray, Name: "listener", Content: `{"inbounds":[{"tag":"stable","port":8443,"protocol":"vless"}],"outbounds":[{"protocol":"freedom"}]}`}, 0)
	if err != nil {
		t.Fatal(err)
	}
	pending := preview()
	if len(pending.Candidates) != 1 || pending.Candidates[0].DeploymentStatus != "pending" || sync(pending.Snapshot, 8443) != 409 {
		t.Fatalf("undeployed scan: %+v", pending)
	}
	deploy := func() {
		t.Helper()
		task, err := db.CreateTask(ctx, core.TaskRequest{AgentID: agent.ID, Engine: c.Engine, ConfigID: c.ID, Action: core.ActionDeploy})
		if err != nil {
			t.Fatal(err)
		}
		lease, err := db.ClaimTask(ctx, agent.ID)
		if err != nil || lease == nil {
			t.Fatalf("claim: %+v %v", lease, err)
		}
		if err = db.CompleteTask(ctx, agent.ID, task.ID, core.TaskResultRequest{LeaseID: lease.LeaseID, Success: true, TrafficSettled: true}); err != nil {
			t.Fatal(err)
		}
	}
	deploy()
	t.Run("poll while deployment holds the agent lock", func(t *testing.T) {
		conn, err := pgx.Connect(ctx, schema.URL)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx)
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `SELECT id FROM agents WHERE id=$1 FOR UPDATE`, agent.ID); err != nil {
			t.Fatal(err)
		}
		read, stop := context.WithTimeout(ctx, 3*time.Second)
		defer stop()
		for _, suffix := range []string{"", "?view=page"} {
			request := httptest.NewRequestWithContext(read, http.MethodGet, "/api/v1/traffic-policies"+suffix, nil)
			request.Header.Set("Authorization", "Bearer "+token)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"port":8443`) {
				t.Fatalf("traffic list blocked or missing current port: %d %v", response.Code, read.Err())
			}
		}
	})
	p := preview()
	if len(p.Endpoints) != 1 || p.Endpoints[0].Port != 8443 {
		t.Fatalf("applied scan: %+v", p)
	}
	if sync(p.Snapshot, 8443) != 200 || sync(p.Snapshot, 8443) != 200 {
		t.Fatal("sync is not idempotent")
	}
	c.Content = strings.ReplaceAll(c.Content, "8443", "9443")
	c, err = db.SaveAgentConfig(ctx, c, 1)
	if err != nil {
		t.Fatal(err)
	}
	if sync(p.Snapshot, 8443) != 409 {
		t.Fatal("stale config scan accepted")
	}
	server.refreshSavedAgentTrafficMonitoring(ctx, agent.ID)
	server.refreshPortTrafficMonitoring(ctx, agent.ID)
	active, err := db.AgentPortTrafficPolicies(ctx, agent.ID)
	if err != nil || len(active) != 1 || active[0].Port != 8443 {
		t.Fatalf("draft/reconnect switched rules: %+v %v", active, err)
	}
	deploy()
	p = preview()
	if len(p.Endpoints) != 1 || p.Endpoints[0].Port != 9443 || sync(p.Snapshot, 9443) != 200 {
		t.Fatalf("replacement scan: %+v", p)
	}
	if sync(p.Snapshot, 8443) != 409 {
		t.Fatal("retired port reactivated")
	}
	for _, body := range []string{"", `{}`, `{"selections":[]}`, `{"snapshot":"bad","selections":[{"agent_id":"` + agent.ID + `","port":9443,"name":"untrusted"}]}`} {
		if code, _ := call(http.MethodPost, body); code != 400 {
			t.Fatalf("invalid body accepted: %s %d", body, code)
		}
	}
}

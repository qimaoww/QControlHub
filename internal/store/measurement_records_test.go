package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestMeasurementRetentionIsolation(t *testing.T) {
	for _, kind := range []string{"tasks", "quality", "tools"} {
		t.Run(kind, func(t *testing.T) {
			db, ctx, _ := isolatedConfigScopeStore(t)
			agent, _ := enrollTaskTestAgent(t, ctx, db)
			qualityHeartbeat(t, db, ctx, agent.ID)
			task, err := db.CreateTask(ctx, core.TaskRequest{AgentID: agent.ID, Action: core.ActionIPQuality})
			if err != nil {
				t.Fatal(err)
			}
			lease, err := db.ClaimTask(ctx, agent.ID)
			if err != nil || lease == nil {
				t.Fatal(err)
			}
			report := storeQualityResult(t)
			if err = db.CompleteTask(ctx, agent.ID, task.ID, core.TaskResultRequest{Success: true, LeaseID: lease.LeaseID, IPQuality: report}, storeQualityArchives(t, report)...); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			old := now.AddDate(0, 0, -30)
			owner := scopeForConfig(ctx).OwnerID
			if _, err = db.pool.Exec(ctx, `UPDATE tasks SET created_at=$1,finished_at=$1 WHERE id=$2`, old, task.ID); err != nil {
				t.Fatal(err)
			}
			if _, err = db.pool.Exec(ctx, `INSERT INTO tasks(id,owner_id,action,engine,status,attempt,created_at,finished_at) VALUES('ndg_old',$1,'network-diagnostic','','succeeded',1,$2,$2)`, owner, old); err != nil {
				t.Fatal(err)
			}
			session := core.DiagnosticSession{ID: "ndg_old", OwnerID: owner, State: "succeeded", CreatedAt: old, Request: core.DiagnosticRequest{RequestID: "old", TargetMode: "ip", Node1: core.DiagnosticEndpoint{AgentID: agent.ID, Address: "192.0.2.2"}, Node2: core.DiagnosticEndpoint{Address: "192.0.2.3"}, Parameters: core.DiagnosticParameters{Tool: "ping", Protocol: "icmp"}}, Results: map[string]core.DiagnosticResult{"ndg_old-forward": {Output: json.RawMessage(`{"reached":true,"avg_ms":2.1}`)}}}
			if _, err = db.pool.Exec(ctx, `INSERT INTO network_diagnostic_sessions(id,owner_id,owner_admin,request_id,node1,node2,document,state,deadline,created_at) VALUES('ndg_old',$1,true,'old',$2,'',$3,'succeeded',$4,$4)`, owner, agent.ID, session, old); err != nil {
				t.Fatal(err)
			}
			settings, err := db.PanelSettings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "tasks":
				settings.TaskRetentionDays = 7
			case "quality":
				settings.IPQualityRetentionDays = 7
			case "tools":
				settings.ToolRecordRetentionDays = 7
			}
			if _, err = db.SavePanelSettingsRevision(ctx, settings, settings.Revision); err != nil {
				t.Fatal(err)
			}
			if err = db.MaintainAccountData(ctx, now, true); err != nil {
				t.Fatal(err)
			}
			var tasks int
			if err = db.pool.QueryRow(ctx, `SELECT count(*) FROM tasks WHERE id=$1 OR id='ndg_old'`, task.ID).Scan(&tasks); err != nil || kind == "tasks" && tasks != 0 || kind != "tasks" && tasks != 2 {
				t.Fatalf("tasks=%d err=%v", tasks, err)
			}
			history, err := db.ListIPQualityRecords(ctx, "", "UTC")
			if err != nil || kind == "quality" && len(history) != 0 || kind != "quality" && (len(history) != 1 || history[0].Result == nil || len(history[0].Archives) != 1) {
				t.Fatalf("quality=%+v err=%v", history, err)
			}
			_, err = db.GetIPQualityArchive(ctx, task.ID, 4)
			if (err == nil) != (kind != "quality") {
				t.Fatalf("archive: %v", err)
			}
			page, err := db.MeasurementRecords(ctx, MeasurementQuery{Page: 1, Limit: 5})
			if err != nil || kind == "tools" && page.Total != 0 || kind != "tools" && (len(page.Records) != 1 || page.Records[0].Value == nil || *page.Records[0].Value != 2.1) {
				t.Fatalf("page=%+v err=%v", page, err)
			}
		})
	}
}

func TestDiagnosticListKeepsActiveAndFiltersUnreached(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	agent, _ := enrollTaskTestAgent(t, ctx, db)
	owner := scopeForConfig(ctx).OwnerID
	_, err := db.pool.Exec(ctx, `INSERT INTO network_diagnostic_sessions(id,owner_id,owner_admin,request_id,node1,node2,document,state,deadline,created_at)
		SELECT 'ndg_'||i,$1,true,'test-'||i,$2,'',jsonb_build_object('id','ndg_'||i,'state',state,'deadline',now()-interval '1 minute',
		'bind_addresses',jsonb_build_object('internal','192.0.2.3'), 'request',jsonb_build_object('target_mode','ip','node1',jsonb_build_object('agent_id',$2::text,'instance_id',''),
		'parameters',jsonb_build_object('tool','ping')), 'results',jsonb_build_object('ndg_'||i||'-forward',jsonb_build_object('output','{"received":0,"avg_ms":0}'::jsonb))),
		state,now()-interval '1 minute',now()-i*interval '1 minute'
		FROM generate_series(1,32) i, LATERAL (SELECT CASE WHEN i=32 THEN 'running' ELSE 'succeeded' END AS state) s`, owner, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	list, err := db.ListDiagnosticsForTool(ctx, "ping", true)
	if err != nil || len(list) != 31 || list[30].ID != "ndg_32" || list[30].State != "cleanup_pending" || list[30].BindAddresses != nil {
		t.Fatalf("active session missing or unfiltered: len=%d err=%v", len(list), err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE network_diagnostic_sessions SET document=jsonb_set(document,ARRAY['results',id||'-forward','stderr'], to_jsonb(repeat('sample',4096))) WHERE state='succeeded'`); err != nil {
		t.Fatal(err)
	}
	complete, err := db.ListDiagnosticsForTool(ctx, "ping", true)
	if err != nil {
		t.Fatal(err)
	}
	light, err := db.QueryDiagnostics(ctx, DiagnosticFilter{Tool: "ping", Summary: true, ExcludeTopologyProbes: true})
	if err != nil || len(light) != 31 || !light[0].SummaryOnly || light[30].SummaryOnly || light[30].State != "cleanup_pending" || len(light[30].Results) != 1 {
		t.Fatalf("summary projection: %d %v", len(light), err)
	}
	fullJSON, _ := json.Marshal(complete)
	lightJSON, _ := json.Marshal(light)
	if len(lightJSON)*10 >= len(fullJSON) || strings.Contains(string(lightJSON), "sample") {
		t.Fatal("summary retained report bodies")
	}
	t.Logf("31 reports full=%d summary=%d bytes", len(fullJSON), len(lightJSON))
	peers, err := db.QueryDiagnostics(ctx, DiagnosticFilter{ActivityOnly: true, ExcludeTopologyProbes: true})
	if err != nil || len(peers) != 1 || peers[0].ID != "ndg_32" || len(peers[0].Results) != 0 {
		t.Fatalf("activity returned reports or missed a reservation: %+v %v", peers, err)
	}
	delta, err := db.QueryDiagnostics(ctx, DiagnosticFilter{Tool: "ping", KnownTerminalIDs: []string{"ndg_1", "ndg_32"}})
	if err != nil || len(delta) != 31 || len(delta[0].Results) != 0 || len(delta[1].Results) != 1 || len(delta[30].Results) != 1 {
		t.Fatalf("unexpected result projection for %d records: %v", len(delta), err)
	}
	page, err := db.MeasurementRecords(ctx, MeasurementQuery{Page: 2, Limit: 5, Status: "unreached"})
	if err != nil || page.Total != 31 || len(page.Records) != 5 || page.Records[0].Value != nil {
		t.Fatalf("bad archive page: %+v, %v", page, err)
	}
	for _, test := range []struct {
		anchor string
		page   int
		first  string
	}{{"ndg_26", 6, "ndg_26"}, {"ndg_30", 6, "ndg_26"}, {"ndg_31", 7, "ndg_31"}, {"ndg_32", 2, "ndg_6"}, {"missing", 2, "ndg_6"}} {
		page, err := db.MeasurementRecords(ctx, MeasurementQuery{Page: 2, Limit: 5, Status: "unreached", Anchor: test.anchor})
		if err != nil || page.Page != test.page || page.Total != 31 || len(page.Records) == 0 || page.Records[0].ID != test.first {
			t.Fatalf("anchor %s: page=%+v err=%v", test.anchor, page, err)
		}
	}
}

// The tools page polls even when the selected tool has little history. A
// single manual run must not require visiting every newer topology report.
func TestMeasurementReadsSkipTopologyHistory(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	// Upgrade a populated v120 store, not just a fresh schema.
	if _, err := db.pool.Exec(ctx, `DROP INDEX network_diagnostic_manual_idx;
		DELETE FROM qcontrolhub_schema_migrations WHERE version>120;
		INSERT INTO qcontrolhub_schema_migrations(version) VALUES(120) ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	user, scope := sharedTestUser(t, db, ctx, "tools-reader")
	agent, _ := enrollTaskTestAgent(t, ctx, db)
	if _, err := db.pool.Exec(ctx, `UPDATE agents SET owner_id=$1 WHERE id=$2`, user.ID, agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO network_diagnostic_sessions
		(id,owner_id,owner_admin,request_id,node1,node2,document,state,deadline,created_at)
		SELECT 'ndg_'||i,$1,false,'run-'||i,$2,'',jsonb_build_object(
			'id','ndg_'||i,'state','succeeded','topology_probe',i>64,
			'request',jsonb_build_object('target_mode','ip','node1',jsonb_build_object('agent_id',$2::text),
				'parameters',jsonb_build_object('tool',CASE WHEN i=1 THEN 'traceroute' ELSE 'ping' END))),
			'succeeded',now(),now()-(4000-i)*interval '1 second' FROM generate_series(1,4000) i`, user.ID, agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `ANALYZE network_diagnostic_sessions; ANALYZE agents`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL jit = on; SET LOCAL plan_cache_mode = force_generic_plan`); err != nil {
		t.Fatal(err)
	}
	// Measure the delta: building the index can itself visit every session.
	visits := func() int64 {
		t.Helper()
		var n int64
		if err := tx.QueryRow(ctx, `SELECT seq_tup_read + idx_tup_fetch FROM pg_stat_xact_user_tables
			WHERE relid='network_diagnostic_sessions'::regclass`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := visits()
	request := context.WithValue(scope, requestTransactionKey{}, tx)
	list, err := db.QueryDiagnostics(request, DiagnosticFilter{Tool: "traceroute", Summary: true, ExcludeTopologyProbes: true})
	if err != nil || len(list) != 1 || list[0].ID != "ndg_1" || !list[0].SummaryOnly {
		t.Fatalf("recent diagnostics: %d rows, %v", len(list), err)
	}
	page, err := db.MeasurementRecords(request, MeasurementQuery{Page: 1, Limit: 10})
	if err != nil || page.Total != 64 || len(page.Records) != 10 || page.Records[0].ID != "ndg_64" {
		t.Fatalf("measurement archive: %d rows, %v", page.Total, err)
	}
	// One traceroute, 64 calendar entries and ten report projections. Even
	// a generic plan should skip the 63 Ping reports on the live read.
	if n := visits() - before; n < 64 || n > 100 {
		t.Fatalf("tools reads visited %d sessions", n)
	}
	var jit string
	if err := tx.QueryRow(ctx, "SHOW jit").Scan(&jit); err != nil || jit != "on" {
		t.Fatalf("caller jit=%s, want on: %v", jit, err)
	}
}

func TestPurgeDiagnosticHistoryDoesNotTransferWorkOrReplayKeys(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	admin := WithUserManagementAuth(WithConfigScope(ctx, "", true), "", 0, true)
	owner, _ := sharedTestUser(t, db, ctx, "diagnostic-owner")
	_, err := db.pool.Exec(ctx, `INSERT INTO network_diagnostic_sessions(id,owner_id,owner_admin,request_id,node1,node2,document,state,deadline)
		VALUES ('ndg_other','',true,'same','a','b','{}','succeeded',now()),
		('ndg_moved',$1,false,'same','a','b','{"id":"ndg_moved","state":"running"}','running',now()),
		('ndg_pruned',$1,false,'pruned','a','b','{"topology_probe":false}','succeeded',now())`, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.PurgeUser(admin, owner.ID); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = db.pool.QueryRow(ctx, `SELECT count(*)=2 AND bool_and(owner_id='' AND NOT owner_admin AND request_id IS NULL AND
		CASE WHEN id='ndg_moved' THEN state='stopping' AND document->>'state'=state AND document->>'owner_id'=''
		ELSE NOT document ? 'id' END) FROM network_diagnostic_sessions WHERE id<>'ndg_other'`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("retired diagnostic history: %t, %v", ok, err)
	}
}

func TestMeasurementCursorBoundary(t *testing.T) {
	at := time.Date(2026, 11, 1, 6, 30, 0, 123456000, time.UTC)
	cur := measurementCursor(at, "ndg_one")
	for _, q := range []MeasurementQuery{{Before: cur}, {After: cur}} {
		got, id, err := measurementBoundary(q)
		if err != nil || id != "ndg_one" || !got.Equal(at) {
			t.Fatalf("lost cursor precision: %v %q %v", got, id, err)
		}
	}
	for _, q := range []MeasurementQuery{{Before: cur, After: cur}, {Before: cur, Anchor: "x"}, {After: "bad"}, {After: cur + "\n"}, {Before: measurementCursor(at, "\xff")}, {Before: measurementCursor(at, "a\x00b")}, {After: strings.Repeat("Z", 145)}} {
		if _, _, err := measurementBoundary(q); !errors.Is(err, ErrInvalid) {
			t.Fatalf("accepted invalid cursor: %+v", q)
		}
	}
}

func TestMeasurementCursorConcurrentHistory(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	agent, _ := enrollTaskTestAgent(t, ctx, db)
	settings, err := db.PanelSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.TimeZone = "browser"
	if _, err = db.SavePanelSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	// The two 01:30 wall times are a real hour apart. The stored document
	// intentionally lacks the legacy created_at; pagination uses the DB key.
	at := time.Date(2026, 11, 1, 6, 30, 0, 123456000, time.UTC)
	add := func(id string, ts time.Time) {
		t.Helper()
		_, err := db.pool.Exec(ctx, `INSERT INTO network_diagnostic_sessions(id,owner_id,owner_admin,request_id,node1,node2,document,state,deadline,created_at)
            VALUES ($1,$2,true,$1,$3,'',jsonb_build_object('id',$1::text,'state','succeeded','request',jsonb_build_object(
             'target_mode','ip','node1',jsonb_build_object('agent_id',$3::text),'parameters',jsonb_build_object('tool','ping')),
             'results',jsonb_build_object($1||'-forward',jsonb_build_object('output','{"received":1,"avg_ms":1.25}'::jsonb))),
             'succeeded',$4,$4)`, id, scopeForConfig(ctx).OwnerID, agent.ID, ts)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"ndg_a", "ndg_b", "ndg_c", "ndg_d"} {
		add(id, at)
	}
	add("ndg_early", at.Add(-time.Hour))
	add("ndg_yesterday", at.Add(-3*time.Hour))
	q := MeasurementQuery{Date: "2026-11-01", Timezone: "America/New_York", Page: 1, Limit: 2, Tool: "ping"}
	check := func(q MeasurementQuery, first, last string) core.MeasurementPage {
		t.Helper()
		page, err := db.MeasurementRecords(ctx, q)
		if err != nil || len(page.Records) != 2 || page.Records[0].ID != first || page.Records[1].ID != last || page.StartCursor == "" || page.EndCursor == "" || page.Records[0].Value == nil || *page.Records[0].Value != 1.25 {
			t.Fatalf("unexpected page %+v: %v", page, err)
		}
		return page
	}
	head := check(q, "ndg_d", "ndg_c")
	if head.Total != 5 || len(head.Dates) != 2 {
		t.Fatal("browser date filtering")
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM network_diagnostic_sessions WHERE id='ndg_c'`); err != nil {
		t.Fatal(err)
	}
	add("ndg_new", at.Add(time.Microsecond))
	q.Before = head.EndCursor
	second := check(q, "ndg_b", "ndg_a")
	if second.Total != head.Total || second.Dates[0].Membership == head.Dates[0].Membership {
		t.Fatal("equal-size membership replacement not detected")
	}
	q.Before, q.After = "", second.StartCursor
	check(q, "ndg_new", "ndg_d")
	q.After, q.Anchor = "", "ndg_a"
	if page := check(q, "ndg_b", "ndg_a"); page.Page != 2 {
		t.Fatalf("wrong anchor page %d", page.Page)
	}
	q.Anchor, q.Before = "", second.EndCursor
	tail, err := db.MeasurementRecords(ctx, q)
	if err != nil || len(tail.Records) != 1 || tail.Records[0].ID != "ndg_early" {
		t.Fatalf("DST repeated hour: %+v, %v", tail, err)
	}
	q.Before, q.Timezone = "", "Asia/Tokyo"
	if page := check(q, "ndg_new", "ndg_d"); page.Total != 6 || len(page.Dates) != 1 {
		t.Fatal("timezone crossed day")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := db.MeasurementRecords(canceled, q); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read: %v", err)
	}
}

func TestMeasurementPickerProjection(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	for _, tc := range []struct {
		tool, output, unit string
		want               float64
	}{
		{"ping", `{"avg_ms":3.25,"received":3,"raw":"private"}`, "ms", 3.25},
		{"mtr", `{"stats":[{"received":1,"avg_ms":7,"ip":"private"},{"received":3,"avg_ms":2.5}],"StopReason":{"reason":"destination_reached"}}`, "ms", 2.5},
		{"traceroute", `{"Hops":[[{"TTL":4,"Address":"private"}],[{"TTL":2}]]}`, "跳", 4},
		{"iperf3", `{"end":{"sum_received":{"bits_per_second":3500000,"raw":"private"}}}`, "Mbit/s", 3.5},
		{"iperf3", `{"intervals":[{"sum":{"seconds":2,"bytes":500000},"raw":"private"}]}`, "Mbit/s", 2},
	} {
		suffix := "-forward"
		if tc.tool == "iperf3" {
			suffix = "-client"
		}
		id := "ndg_picker" + suffix
		original := core.DiagnosticSession{ID: "ndg_picker", State: "succeeded", Request: core.DiagnosticRequest{Parameters: core.DiagnosticParameters{Tool: tc.tool}}, Results: map[string]core.DiagnosticResult{id: {ID: id, State: "succeeded", Output: json.RawMessage(tc.output), Stderr: "private"}}}
		var projected core.DiagnosticSession
		if err := db.pool.QueryRow(ctx, `SELECT `+diagnosticPickerDocument+` FROM (SELECT $1::jsonb AS document) d`, original).Scan(&projected); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(projected)
		if strings.Contains(string(raw), "private") || !projected.SummaryOnly {
			t.Fatalf("%s retained raw output", tc.tool)
		}
		for _, session := range []core.DiagnosticSession{original, projected} {
			record := measurementRecord(session, "2026-11-01", session.State)
			if record.Value == nil || *record.Value != tc.want || record.Unit != tc.unit {
				t.Fatalf("%s projection=%t record=%+v", tc.tool, session.SummaryOnly, record)
			}
		}
	}
}

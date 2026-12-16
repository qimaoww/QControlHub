package store

import (
	"encoding/json"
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

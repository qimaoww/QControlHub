package store

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func drainConnectionHours(t *testing.T, db *Store) {
	t.Helper()
	for range 500 {
		idle, err := db.BuildClientConnectionHour(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if idle {
			return
		}
	}
	t.Fatal("hour worker did not become idle")
}

func TestClientConnectionRollingHourCorrections(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	_, owner := sharedTestUser(t, db, ctx, "hour-owner")
	_, other := sharedTestUser(t, db, ctx, "hour-other")
	a := sharedTestAgent(t, db, owner)
	b := sharedTestAgent(t, db, other)
	end := time.Now().UTC().Truncate(time.Hour).Add(13*time.Minute + 25*time.Second)
	start := end.Add(-24 * time.Hour)
	q := ClientConnectionQuery{Dashboard: true, Since: start, Until: end, Bucket: "hour", Limit: 1}
	add := func(agent string, at time.Time, ip string, port int) {
		t.Helper()
		_, err := db.pool.Exec(ctx, `INSERT INTO client_connections(agent_id,bucket,engine,protocol,inbound,transport,client_ip,client_port,local_ip,local_port,first_seen,last_seen,source)
		 VALUES($1,date_trunc('minute',$2::timestamptz),'mihomo','vless','test','tcp',$3,$4,'0.0.0.0',443,$2,$2,'core_logs')`, agent, at, ip, port)
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(scope context.Context, wantFlows, wantIPs int64, buckets int) {
		t.Helper()
		restarted := &Store{pool: db.pool}
		h, err := restarted.ClientConnectionHistory(scope, q)
		if err != nil || h.Flows != wantFlows || h.IPs != wantIPs || len(h.Timeline) != buckets || len(h.Records)+len(h.Sources)+len(h.CountryCodes) != 0 {
			t.Fatalf("dashboard=%+v err=%v", h, err)
		}
		full := q
		full.Dashboard = false
		detail, err := restarted.ClientConnectionHistory(scope, full)
		if err != nil || detail.Flows != h.Flows || detail.IPs != h.IPs || !reflect.DeepEqual(detail.Timeline, h.Timeline) {
			t.Fatalf("detail=%+v dashboard=%+v err=%v", detail, h, err)
		}
	}
	check(owner, 0, 0, 0)
	add(a.ID, start.Add(-time.Second), "1.1.1.1", 1)
	add(a.ID, start, "8.8.8.8", 4095)
	add(a.ID, start.Add(time.Hour), "8.8.8.8", 4095)
	add(a.ID, start.Add(2*time.Hour), "8.8.8.8", 4096)
	add(a.ID, end.Add(-time.Second), "1.1.1.1", 65535)
	add(a.ID, end, "1.1.1.1", 2)
	add(a.ID, start.Add(3*time.Hour), "10.0.0.1", 4000)
	add(b.ID, start.Add(4*time.Hour), "1.1.1.1", 65535)
	check(owner, 3, 2, 4)
	// An upgrade seeds from day markers only. Undiscovered hours must be
	// read through, including the first request before the worker runs.
	if _, err := db.pool.Exec(ctx, `DROP TABLE client_connection_hour_masks,client_connection_rollup_hours;
	 DELETE FROM qcontrolhub_schema_migrations; INSERT INTO qcontrolhub_schema_migrations(version) VALUES(127)`); err != nil {
		t.Fatal(err)
	}
	if err := db.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	check(owner, 3, 2, 4)
	// Also cover upgrades where daily discovery has not yet visited today:
	// pre-discovery reads must fall back to raw, and discovery must seed hours
	// before advancing next_day past the window.
	if _, err := db.pool.Exec(ctx, `DELETE FROM client_connection_rollup_hours;
	 DELETE FROM client_connection_rollup_days;
	 UPDATE client_connection_rollup_scan SET next_day='-infinity' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	check(owner, 3, 2, 4)
	for range 20 {
		idle, err := db.BuildClientConnectionRollup(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if idle {
			break
		}
	}
	drainConnectionHours(t, db)
	check(owner, 3, 2, 4)
	check(other, 1, 1, 1)
	check(ctx, 4, 2, 5)
	// One journal row can cover both edits. Both hours must be invalidated.
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, port := range []int{4095, 4096} {
		if _, err := tx.Exec(ctx, `UPDATE client_connections SET client_port=42 WHERE agent_id=$1 AND client_port=$2 AND bucket>$3`, a.ID, port, start); err != nil {
			t.Fatal(err)
		}
	}
	check(owner, 3, 2, 4)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	check(owner, 3, 2, 4)
	drainConnectionHours(t, db)
	check(owner, 3, 2, 4)
	add(a.ID, start.Add(67*time.Minute), "8.8.8.8", 42)
	add(a.ID, start.Add(72*time.Minute), "8.8.4.4", 50000)
	check(owner, 4, 3, 4)
	if _, err := db.pool.Exec(ctx, `UPDATE client_connections SET last_seen=$1 WHERE client_ip='8.8.4.4'`, start.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	drainConnectionHours(t, db)
	check(owner, 3, 2, 4)
	if _, err := db.pool.Exec(ctx, `DELETE FROM client_connections WHERE agent_id=$1`, a.ID); err != nil {
		t.Fatal(err)
	}
	check(owner, 0, 0, 0)
	drainConnectionHours(t, db)
	var left int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM client_connection_hour_masks WHERE agent_id=$1`, a.ID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("orphaned masks: %d %v", left, err)
	}
}

func TestDashboardReadBudgets(t *testing.T) {
	db := openPerformanceStore(t)
	ctx := WithConfigScope(t.Context(), "", true)
	end := time.Now().UTC().Truncate(time.Hour).Add(20 * time.Minute)
	for range 4 {
		seedPerformanceAgent(t, db, 0)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO client_connections(agent_id,bucket,engine,protocol,inbound,transport,client_ip,client_port,local_ip,local_port,first_seen,last_seen,source)
	 SELECT a.id,stamp,'mihomo','vless','test','tcp','8.8.8.8',4000+p,'0.0.0.0',443,stamp,stamp,'core_logs'
	 FROM generate_series($1::timestamptz-interval '24 hours',$1-interval '1 minute',interval '1 minute') stamp
	 CROSS JOIN agents a CROSS JOIN generate_series(1,8) p`, end); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO ip_quality_history(id,owner_id,agent_id,status,created_at)
	 SELECT a.id||i,'',a.id,'failed',now()-i*interval '1 minute' FROM generate_series(1,5000) i CROSS JOIN agents a`); err != nil {
		t.Fatal(err)
	}
	drainConnectionHours(t, db)
	for range 20 {
		idle, err := db.BuildClientConnectionRollup(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if idle {
			break
		}
	}
	if _, err := db.pool.Exec(ctx, `ANALYZE agents; ANALYZE client_connections; ANALYZE client_connection_hour_masks; ANALYZE client_connection_rollup_hours; ANALYZE client_connection_rollup_scan; ANALYZE ip_quality_history`); err != nil {
		t.Fatal(err)
	}
	q := ClientConnectionQuery{Since: end.Add(-24 * time.Hour), Until: end, Limit: 1, Bucket: "hour", Dashboard: true}
	h, err := db.ClientConnectionHistory(ctx, q)
	if err != nil || h.Flows != 32 || h.IPs != 1 || len(h.Timeline) != 25 {
		t.Fatalf("pulse: %+v %v", h, err)
	}
	for _, bucket := range h.Timeline {
		if bucket.Flows != 32 || bucket.IPs != 1 {
			t.Fatalf("bucket: %+v", bucket)
		}
	}
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		sql, args := connectionDashboardQuery(ctx, q)
		// Only 60 of 1440 minutes belong to the two partial boundary hours.
		checkDashboardRead(t, db, mode, sql, args, "client_connections", 26, 1920, 300)
		sql, args = ipQualityDashboardQuery(ctx)
		checkDashboardRead(t, db, mode, sql, args, "ip_quality_history", 4, 4, 100)
	}
	// Adding idle nodes with no connection logs must not degrade covered hours
	// back into full bucket-index scans across busy nodes.
	for range 12 {
		seedPerformanceAgent(t, db, 0)
	}
	if _, err := db.pool.Exec(ctx, `ANALYZE agents`); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		sql, args := connectionDashboardQuery(ctx, q)
		checkDashboardRead(t, db, mode, sql, args, "client_connections", 26, 1920, 300)
	}
}

func checkDashboardRead(t *testing.T, db *Store, mode, sql string, args []any, relation string, rows, scans, blocks float64) {
	t.Helper()
	ctx := t.Context()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SET LOCAL jit=off; SET LOCAL plan_cache_mode="+mode+"; PREPARE dashboard_read AS "+sql); err != nil {
		t.Fatal(err)
	}
	defer tx.Exec(ctx, "DEALLOCATE dashboard_read")
	var plans []planSnapshot
	params := make([]string, len(args))
	for i := range params {
		params[i] = fmt.Sprintf("$%d", i+1)
	}
	query := "EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON) EXECUTE dashboard_read(" + strings.Join(params, ",") + ")"
	if err := tx.QueryRow(ctx, query, append([]any{pgx.QueryExecModeSimpleProtocol}, args...)...).Scan(&plans); err != nil {
		t.Fatal(err)
	}
	root := plans[0].Plan
	var visited float64
	var walk func(planNode)
	walk = func(node planNode) {
		if node.RelationName == relation {
			visited += (node.ActualRows + node.RowsRemoved) * node.ActualLoops
		}
		for _, child := range node.Plans {
			walk(child)
		}
	}
	walk(root)
	t.Logf("%s %s: rows %.0f raw %.0f blocks %.0f temp %.0f", relation, mode, root.ActualRows, visited, root.SharedHitBlocks+root.SharedReadBlocks, root.TempWrittenBlocks)
	if root.ActualRows != rows || visited > scans || visited == 0 || root.TempWrittenBlocks != 0 || root.SharedHitBlocks+root.SharedReadBlocks > blocks {
		t.Fatalf("%s %s exceeded budget", relation, mode)
	}
}

func TestIPQualityConditionalHistoryVisibility(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	alice, owner := sharedTestUser(t, db, ctx, "quality-history-owner")
	bob, other := sharedTestUser(t, db, ctx, "quality-history-other")
	a := sharedTestAgent(t, db, owner)
	if _, err := db.pool.Exec(ctx, `INSERT INTO ip_quality_history(id,owner_id,agent_id,status,created_at)
	 VALUES('first',$2,$1,'succeeded',now()-interval '1 hour'),('second',$2,$1,'failed',now()),('third',$3,$1,'running',now())`, a.ID, alice.ID, bob.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO ip_quality_reports(task_id,result) VALUES('first','{}')`); err != nil {
		t.Fatal(err)
	}
	check := func(scope context.Context, want string) {
		t.Helper()
		records, err := db.IPQualityDashboard(scope)
		if err != nil || (want == "" && len(records) != 0) || (want != "" && (len(records) != 1 || records[0].TaskID != want)) {
			t.Fatalf("summary want %s: %+v %v", want, records, err)
		}
	}
	check(owner, "second")
	check(other, "")
	check(ctx, "third")
	read := func(scope context.Context, prior string, hit bool) string {
		t.Helper()
		var revision string
		history, err := db.ReadIPQualityHistory(scope, "", "Europe/Madrid", func(value string) bool { revision = value; return value == prior })
		if err != nil || revision == "" || (history.Records == nil) != hit {
			t.Fatalf("hit %t: %+v %v", hit, history, err)
		}
		if !hit && len(history.Records) != 0 {
			latest := history.Records[0]
			if latest.TaskID != "second" || latest.LastSuccessful == nil || latest.LastSuccessful.TaskID != "first" {
				t.Fatalf("fallback crossed owners: %+v", latest)
			}
		}
		return revision
	}
	first := read(owner, "", false)
	read(owner, first, true)
	if _, err := db.pool.Exec(ctx, `UPDATE ip_quality_history SET status='failed' WHERE id='third'`); err != nil {
		t.Fatal(err)
	}
	read(owner, first, true)
	if _, err := db.pool.Exec(ctx, `UPDATE ip_quality_reports SET result='{"reports":[]}' WHERE task_id='first'`); err != nil {
		t.Fatal(err)
	}
	second := read(owner, first, false)
	if _, err := db.pool.Exec(ctx, `INSERT INTO ip_quality_schedules(agent_id,owner_id,enabled,next_run_at) VALUES($1,$2,true,now())`, a.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	third := read(owner, second, false)
	if _, err := db.pool.Exec(ctx, `UPDATE ip_quality_schedules SET options='{"all_ips":true}' WHERE agent_id=$1`, a.ID); err != nil {
		t.Fatal(err)
	}
	fourth := read(owner, third, false)
	if _, err := db.pool.Exec(ctx, `DELETE FROM ip_quality_history WHERE owner_id=$1`, alice.ID); err != nil {
		t.Fatal(err)
	}
	last := read(owner, fourth, false)
	if _, err := db.pool.Exec(ctx, `UPDATE agents SET revoked_at=now() WHERE id=$1`, a.ID); err != nil {
		t.Fatal(err)
	}
	read(owner, last, false)
	check(ctx, "")
}

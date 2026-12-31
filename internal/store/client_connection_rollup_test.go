package store

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestClientConnectionMonthRollupMatchesRawHistory(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	_, owner := sharedTestUser(t, db, ctx, "rollup-owner")
	_, other := sharedTestUser(t, db, ctx, "rollup-other")
	agent := sharedTestAgent(t, db, owner)
	hidden := sharedTestAgent(t, db, other)
	day := time.Now().UTC().Truncate(24 * time.Hour).Add(-5 * 24 * time.Hour)
	q := ClientConnectionQuery{Since: day.Add(-8 * time.Hour), Until: day.Add(64 * time.Hour), GroupByIP: true, SkipTimeline: true, Limit: 100, Bucket: "day"}
	insert := func(id string, hour, srcPort, endpoint int) {
		t.Helper()
		at := day.Add(time.Duration(hour) * time.Hour)
		if _, err := db.pool.Exec(ctx, `INSERT INTO client_connections(agent_id,bucket,engine,protocol,inbound,transport,client_ip,client_port,local_ip,local_port,inbound_port,first_seen,last_seen,source)
		 VALUES($1,$2,'mihomo','vless','test','tcp','8.8.8.8',$3,'0.0.0.0',443,$4,$2,$2,'core_logs')`, id, at, srcPort, endpoint); err != nil {
			t.Fatal(err)
		}
	}
	// Identical flows recur on different days and different derived endpoints.
	// Both UTC edge days also contain a row outside the requested range.
	for _, row := range [][3]int{{-9, 1, 80}, {-7, 65535, 443}, {1, 4095, 443}, {25, 4095, 8443}, {40, 4096, 8443}, {63, 65535, 443}, {64, 9000, 80}} {
		insert(agent.ID, row[0], row[1], row[2])
	}
	insert(hidden.ID, 4, 50000, 80)
	check := func(flows int64, ports int) {
		t.Helper()
		// A new process cannot rely on an earlier in-memory projection.
		store := &Store{pool: db.pool}
		raw, err := db.ClientConnectionHistory(owner, q)
		if err != nil {
			t.Fatal(err)
		}
		got, used, err := store.SyncClientConnections(owner, q, "rollup", "")
		if err != nil || !used || got.Flows != flows || got.Flows != raw.Flows || got.IPs != 1 || len(got.Records) != 1 {
			t.Fatalf("flows %d want %d raw %d: used=%v err=%v", got.Flows, flows, raw.Flows, used, err)
		}
		g, r := got.Records[0], raw.Records[0]
		if g.AgentID != agent.ID || g.ID != r.ID || !g.FirstSeen.Equal(r.FirstSeen) || !g.LastSeen.Equal(r.LastSeen) || len(g.Endpoints) != ports || len(g.Endpoints) != len(r.Endpoints) {
			t.Fatalf("groups differ: %+v vs %+v", g, r)
		}
		for i, port := range r.Endpoints {
			if g.Endpoints[i] != port {
				t.Fatalf("endpoints differ: %+v vs %+v", g.Endpoints, r.Endpoints)
			}
		}
	}
	drain := func() {
		t.Helper()
		for {
			done, err := db.BuildClientConnectionRollup(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if done {
				return
			}
		}
	}
	// Simulate observations retained across upgrade before marker discovery.
	if _, err := db.pool.Exec(ctx, "DELETE FROM client_connection_rollup_days"); err != nil {
		t.Fatal(err)
	}
	check(3, 2)
	drain()
	check(3, 2)
	for _, grain := range []string{"day", "hour", "minute"} {
		full := q
		full.GroupByIP, full.SkipTimeline, full.Bucket = false, false, grain
		h, err := db.ClientConnectionHistory(owner, full)
		if err != nil || len(h.Records) != 5 || h.Flows != 3 {
			t.Fatalf("%s details: %d %d %v", grain, len(h.Records), h.Flows, err)
		}
		var observed int64
		for _, b := range h.Timeline {
			observed += b.Flows
			if b.IPs != 1 {
				t.Fatalf("%s bucket IPs: %d", grain, b.IPs)
			}
		}
		if observed != 5 {
			t.Fatalf("%s timeline counted %d observations", grain, observed)
		}
		full.ClientIP = "8.8.8.8"
		full.Port = 8443
		h, err = db.ClientConnectionHistory(owner, full)
		if err != nil || h.Flows != 2 || len(h.Records) != 2 {
			t.Fatalf("%s endpoint filter: %d %d %v", grain, h.Flows, len(h.Records), err)
		}
	}
	insert(agent.ID, 30, 42, 9443)
	check(4, 3)
	drain()
	check(4, 3)
	if _, err := db.pool.Exec(ctx, `DELETE FROM client_connections WHERE agent_id=$1 AND client_port IN (42,4096)`, agent.ID); err != nil {
		t.Fatal(err)
	}
	check(2, 2)
	drain()
	check(2, 2)
	if _, err := db.pool.Exec(ctx, `DELETE FROM client_connections WHERE agent_id=$1`, agent.ID); err != nil {
		t.Fatal(err)
	}
	drain()
	var count int
	if err := db.pool.QueryRow(ctx, "SELECT count(*) FROM client_connection_rollup_masks WHERE agent_id=$1", agent.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("retained deleted observations: %d %v", count, err)
	}
}

func TestClientConnectionGroupPlansBoundTemporaryIO(t *testing.T) {
	db := openPerformanceStore(t)
	ctx := t.Context()
	day := time.Now().UTC().Truncate(24 * time.Hour).Add(-48 * time.Hour)
	var agents []string
	for range 6 {
		id, _ := seedPerformanceAgent(t, db, 0)
		agents = append(agents, id)
	}
	// Each IP has 1024 distinct flows and two serving ports. The first
	// (closed) day repeats every flow in the subsequent partial day.
	if _, err := db.pool.Exec(ctx, `INSERT INTO client_connections
		(agent_id,bucket,engine,protocol,inbound,transport,client_ip,client_port,local_ip,local_port,inbound_port,first_seen,last_seen,source)
		SELECT ($1::text[])[1+i%6],b,'mihomo','vless','test','tcp','8.0.0.0'::inet+i,
		 1+(m*499+i*317)%65535,'0.0.0.0',443,CASE WHEN m%7=0 THEN 8443 ELSE 443 END,b,b,'core_logs'
		FROM generate_series(1,48)i CROSS JOIN generate_series(1,1024)m CROSS JOIN generate_series(0,1)d
		CROSS JOIN LATERAL (SELECT $2::timestamptz+m*interval '1 minute'-d*interval '24 hours' b) times`, agents, day); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `VACUUM ANALYZE client_connections,client_connection_rollup_days,agents`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	q := ClientConnectionQuery{Since: day, Until: day.Add(20 * time.Hour), IncludeNonPublic: true}
	raw, _ := connectionRawGroups(ctx, q, nil, connectionSyncGroups)
	q.Since = day.Add(-24 * time.Hour)
	monthly, _ := connectionMonthlyGroups(ctx, q, nil, connectionSyncGroups)
	if _, err := tx.Exec(ctx, `SET LOCAL work_mem='4MB'; SET LOCAL jit=off;
		PREPARE raw_groups AS `+raw+`; PREPARE monthly_groups AS `+monthly); err != nil {
		t.Fatal(err)
	}
	defer tx.Exec(ctx, `DEALLOCATE raw_groups; DEALLOCATE monthly_groups`)
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		if _, err := tx.Exec(ctx, "SET LOCAL plan_cache_mode="+mode); err != nil {
			t.Fatal(err)
		}
		for _, statement := range []string{
			fmt.Sprintf("raw_groups(%s,%s,%s,%d)", quoteCoreLogTimestamp(day), quoteCoreLogTimestamp(q.Until), quoteCoreLogTimestamp(day), connectionSyncGroups),
			fmt.Sprintf("monthly_groups(%s,%s,%d)", quoteCoreLogTimestamp(q.Since), quoteCoreLogTimestamp(q.Until), connectionSyncGroups),
		} {
			var plan []planSnapshot
			if err := tx.QueryRow(ctx, `EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON) EXECUTE `+statement).Scan(&plan); err != nil || len(plan) != 1 {
				t.Fatalf("%s %s: %v", mode, statement, err)
			}
			root := plan[0].Plan
			if root.ActualRows != 48 || root.TempWrittenBlocks != 0 || root.SharedHitBlocks+root.SharedReadBlocks > 60000 {
				t.Fatalf("%s %s: rows %.0f, temp blocks %.0f, shared blocks %.0f", mode, statement, root.ActualRows, root.TempWrittenBlocks, root.SharedHitBlocks+root.SharedReadBlocks)
			}
		}
	}
}

func TestClientConnectionSyncKeepsCallerPlannerSettings(t *testing.T) {
	db := openPerformanceStore(t)
	ctx := t.Context()
	outer, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer outer.Rollback(ctx)
	if _, err := outer.Exec(ctx, "SET LOCAL jit=on"); err != nil {
		t.Fatal(err)
	}
	nested := context.WithValue(ctx, requestTransactionKey{}, outer)
	now := time.Now().UTC()
	for _, window := range []time.Duration{time.Hour, 24 * time.Hour, 7 * 24 * time.Hour} {
		q := ClientConnectionQuery{Since: now.Add(-window), Until: now, GroupByIP: true, SkipTimeline: true, Limit: 10, Bucket: "hour"}
		if _, used, err := db.SyncClientConnections(nested, q, "probe", ""); err != nil || !used {
			t.Fatalf("sync %v: used=%t, %v", window, used, err)
		}
		if _, err := db.ClientConnectionHistory(nested, q); err != nil {
			t.Fatal(err)
		}
		var jit string
		if err := outer.QueryRow(ctx, "SHOW jit").Scan(&jit); err != nil || jit != "on" {
			t.Fatalf("caller jit=%s: %v", jit, err)
		}
	}
}

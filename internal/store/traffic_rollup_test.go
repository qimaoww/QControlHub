package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestTrafficRollupLateDaysAndCoverage(t *testing.T) {
	db, ctx, url := isolatedConfigScopeStore(t)
	agent, _ := enrollTaskTestAgent(t, ctx, db)
	// Emulate the pre-rollup database: these rows have never fired the new
	// trigger. The migration must discover them without changing the ledger.
	if _, err := db.pool.Exec(ctx, `DROP FUNCTION dirty_traffic_rollup_days() CASCADE;
		DROP TABLE port_traffic_rollup_days;
		DELETE FROM qcontrolhub_schema_migrations WHERE version>116;
		INSERT INTO qcontrolhub_schema_migrations(version) VALUES(116) ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	month := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := db.pool.Exec(ctx, `INSERT INTO port_traffic_daily_usage
		(policy_id,reset_generation,usage_date,agent_id,name,engine,port,protocol,received_bytes,undated_since,
		undated_received_bytes,month_undated_received_bytes,peak_receive_bps,first_reported_at,last_reported_at)
		SELECT 'trf_0000000000000001',g,$1::date+i,$2,'old','mihomo',1234,'tcp',g,$1::date+i-2,7,
		CASE WHEN i>1 THEN 7 ELSE 0 END,g*100,now(),now()
		FROM unnest(ARRAY[-1,0,2,31]) i CROSS JOIN generate_series(1,2) g`, month, agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	check := func(db *Store, want int, received uint64) {
		t.Helper()
		detail, err := db.ListPortTrafficDailyUsage(ctx, agent.ID, "", month)
		if err != nil || len(detail) != want {
			t.Fatalf("detail count=%d: %v", len(detail), err)
		}
		summary, err := db.TrafficSummary(ctx, agent.ID, "", month, false)
		if err != nil || len(summary) != want {
			t.Fatalf("summary count=%d: %v", len(summary), err)
		}
		for i, raw := range summary {
			var row struct {
				Day      string `json:"day"`
				Received uint64 `json:"received_bytes"`
				Undated  uint64 `json:"undated_received_bytes"`
				Month    uint64 `json:"month_undated_received_bytes"`
				Peak     uint64 `json:"peak_receive_bps"`
			}
			d := detail[i]
			if err := json.Unmarshal(raw, &row); err != nil || row.Day != d.Day || row.Received != d.ReceivedBytes || row.Undated != 14 || row.Month != d.MonthUndatedReceivedBytes || row.Peak != 200 || i == 0 && row.Received != received {
				t.Fatalf("day %d: %s detail=%+v %v", i, raw, d, err)
			}
		}
	}
	check(db, 2, 3)
	for range 4 {
		if idle, err := db.BuildTrafficRollup(ctx); err != nil || idle {
			t.Fatalf("build: %t %v", idle, err)
		}
	}
	reopened, err := OpenWithConfigKey(ctx, url, true, testEncryptionKey("config-scope"))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	check(reopened, 2, 3)
	writer, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	if _, err := writer.Exec(ctx, `UPDATE port_traffic_daily_usage SET received_bytes=received_bytes+10 WHERE usage_date=$1`, month); err != nil {
		t.Fatal(err)
	}
	check(reopened, 2, 3)
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var pending int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM port_traffic_rollup_days WHERE totals IS NULL`).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("dirty=%d: %v", pending, err)
	}
	check(reopened, 2, 23)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := db.BuildTrafficRollup(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
	if _, err := reopened.BuildTrafficRollup(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM port_traffic_rollup_days WHERE usage_date=$1::date+2`, month); err != nil {
		t.Fatal(err)
	}
	check(reopened, 2, 23)
	if _, err := db.pool.Exec(ctx, `DELETE FROM port_traffic_daily_usage WHERE usage_date=$1`, month); err != nil {
		t.Fatal(err)
	}
	check(reopened, 1, 3)
	if _, err := reopened.BuildTrafficRollup(ctx); err != nil {
		t.Fatal(err)
	}
	check(reopened, 1, 3)
}

func TestTrafficRollupScanBudget(t *testing.T) {
	db := openPerformanceStore(t)
	ctx := WithConfigScope(context.Background(), "", true)
	agent, _ := seedPerformanceAgent(t, db, 0)
	month := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := db.pool.Exec(ctx, `INSERT INTO port_traffic_daily_usage
		(policy_id,reset_generation,usage_date,agent_id,name,engine,port,protocol,received_bytes,sent_bytes,used_bytes,first_reported_at,last_reported_at)
		SELECT 'trf_'||lpad(to_hex(port),16,'0'),1,$1::date+day_offset,$2,'history','mihomo',port,'tcp',100000,100000,200000,now(),now()
		FROM generate_series(1,3300) port CROSS JOIN generate_series(0,30) day_offset`, month, agent); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `ANALYZE port_traffic_daily_usage`); err != nil {
		t.Fatal(err)
	}
	// Exercise the actual dashboard's deployed-listener lookup and policy
	// split, not an injected list of IDs or an empty current user.
	for _, sql := range []string{
		`INSERT INTO configs(id,agent_id,name,engine,content,version,created_at,updated_at)
		 SELECT 'cfg_rollup',$1,'fixture','mihomo',jsonb_build_object('listeners',jsonb_agg(jsonb_build_object(
		 'name','test-'||i,'type','socks','port',i)))::text,1,now(),now() FROM generate_series(1,3300) i`,
		`INSERT INTO agent_engine_ownership(agent_id,engine,owner_id,config_id,config_version,traffic_config_confirmed,updated_at)
		 VALUES ($1,'mihomo','','cfg_rollup',1,true,now())`,
		`INSERT INTO port_traffic_policies(id,agent_id,name,engine,port,protocol,cycle,cycle_anchor,limit_bytes,created_at,updated_at)
		 SELECT 'trf_'||lpad(to_hex(i),16,'0'),$1,'fixture','mihomo',i,'both','monthly',now(),1000000,now(),now() FROM generate_series(1,3300) i`,
	} {
		if _, err := db.pool.Exec(ctx, sql, agent); err != nil {
			t.Fatal(err)
		}
	}
	for _, phase := range []string{"cold", "closed", "repeat"} {
		if phase == "closed" {
			for range 31 {
				if idle, err := db.BuildTrafficRollup(ctx); err != nil || idle {
					t.Fatalf("unexpected build: %t %v", idle, err)
				}
			}
		}
		for _, dashboard := range []bool{false, true} {
			var plan []struct {
				Plan map[string]any
				JIT  json.RawMessage
				Time float64 `json:"Execution Time"`
			}
			if err := db.withTrafficSummary(ctx, agent, "", month, dashboard, func(reader requestExecutor, query string, args []any) error {
				return reader.QueryRow(ctx, "EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON) "+query, args...).Scan(&plan)
			}); err != nil {
				t.Fatal(err)
			}
			if len(plan[0].JIT) != 0 {
				t.Fatalf("unexpected compilation: %s", plan[0].JIT)
			}
			var scanned float64
			var visit func(map[string]any)
			visit = func(node map[string]any) {
				if node["Relation Name"] == "port_traffic_daily_usage" {
					scanned += node["Actual Rows"].(float64) * node["Actual Loops"].(float64)
				}
				children, _ := node["Plans"].([]any)
				for _, child := range children {
					visit(child.(map[string]any))
				}
			}
			visit(plan[0].Plan)
			t.Logf("%s dashboard=%t: raw rows=%.0f buffers=%v+%v time=%.2fms", phase, dashboard, scanned, plan[0].Plan["Shared Hit Blocks"], plan[0].Plan["Shared Read Blocks"], plan[0].Time)
			if phase != "cold" && scanned != 0 {
				t.Fatalf("reread %.0f covered usage rows", scanned)
			}
			started := time.Now()
			rows, err := db.TrafficSummary(ctx, agent, "", month, dashboard)
			payload, marshalErr := json.Marshal(rows)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			t.Logf("%s production dashboard=%t wall+marshal=%s payload=%d", phase, dashboard, time.Since(started), len(payload))
			if err != nil || len(rows) != 31 {
				t.Fatalf("rows=%d %v", len(rows), err)
			}
			var sum int64
			for _, data := range rows {
				var day struct {
					Used    int64 `json:"used_bytes"`
					Current int   `json:"current_policy_count"`
				}
				if err := json.Unmarshal(data, &day); err != nil {
					t.Fatal(err)
				}
				if dashboard && day.Current != 3300 {
					t.Fatalf("current dashboard policies=%d", day.Current)
				}
				sum += day.Used
			}
			if sum != 20460000000 {
				t.Fatalf("%s: bytes=%d", phase, sum)
			}
		}
	}
}

func TestTrafficSummaryCanceledSetup(t *testing.T) {
	for _, dashboard := range []bool{false, true} {
		ctx, cancel := context.WithCancel(WithConfigScope(t.Context(), "tenant", false))
		tx := &canceledTaskListTx{cancel: cancel}
		request := context.WithValue(ctx, requestTransactionKey{}, tx)
		db := &Store{pool: &requestPool{}}
		days, err := db.TrafficSummary(request, "", "", time.Now(), dashboard)
		cancel()
		if !errors.Is(err, context.Canceled) || days != nil || !tx.rolledBack {
			t.Fatalf("dashboard=%t canceled setup: days=%v err=%v live rollback=%t", dashboard, days, err, tx.rolledBack)
		}
	}
}

func TestTrafficSummaryRequestTransaction(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SET LOCAL jit = on"); err != nil {
		t.Fatal(err)
	}
	request := context.WithValue(ctx, requestTransactionKey{}, tx)
	checkOuter := func() {
		t.Helper()
		var setting string
		if err := tx.QueryRow(ctx, "SHOW jit").Scan(&setting); err != nil || setting != "on" {
			t.Fatalf("outer jit=%q: %v", setting, err)
		}
	}
	for _, dashboard := range []bool{false, true} {
		days, err := db.TrafficSummary(request, "missing", "", time.Now(), dashboard)
		if err != nil || days == nil || len(days) != 0 {
			t.Fatalf("dashboard=%t days=%#v: %v", dashboard, days, err)
		}
		checkOuter()
		if _, err := db.TrafficSummary(request, "bad\x00id", "", time.Now(), dashboard); err == nil {
			t.Fatal("database accepted NUL")
		}
		checkOuter()
	}
	canceled, cancel := context.WithCancel(request)
	defer cancel()
	err = db.withReadOnlyNoJIT(canceled, pgx.RepeatableRead, func(reader requestExecutor) error {
		var setting string
		if err := reader.QueryRow(canceled, "SHOW jit").Scan(&setting); err != nil || setting != "off" {
			t.Fatalf("local jit=%q: %v", setting, err)
		}
		cancel()
		return canceled.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	checkOuter()
}

func TestTrafficRollupIdleAgentsScanBudget(t *testing.T) {
	db := openPerformanceStore(t)
	ctx := WithConfigScope(context.Background(), "", true)
	busy, _ := seedPerformanceAgent(t, db, 0)
	for i := 1; i <= 12; i++ {
		seedPerformanceAgent(t, db, i)
	}
	month := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := db.pool.Exec(ctx, `INSERT INTO port_traffic_daily_usage
		(policy_id,reset_generation,usage_date,agent_id,name,engine,port,protocol,received_bytes,sent_bytes,used_bytes,first_reported_at,last_reported_at)
		SELECT 'trf_'||lpad(to_hex(port),16,'0'),1,$1::date+day_offset,$2,'history','mihomo',port,'tcp',1000,2000,3000,now(),now()
		FROM generate_series(1,120) port CROSS JOIN generate_series(0,30) day_offset`, month, busy); err != nil {
		t.Fatal(err)
	}
	for range 31 {
		if idle, err := db.BuildTrafficRollup(ctx); err != nil || idle {
			t.Fatalf("build rollup: idle=%t err=%v", idle, err)
		}
	}
	if _, err := db.pool.Exec(ctx, `VACUUM (ANALYZE) agents, port_traffic_daily_usage, port_traffic_rollup_days`); err != nil {
		t.Fatal(err)
	}
	checkPlans := func(wantRawMax, wantBlocksMax float64) {
		t.Helper()
		for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
			for _, dashboard := range []bool{false, true} {
				var plan []struct {
					Plan map[string]any
					JIT  json.RawMessage
					Time float64 `json:"Execution Time"`
				}
				if err := db.withTrafficSummary(ctx, "", "", month, dashboard, func(reader requestExecutor, query string, args []any) error {
					if _, err := reader.Exec(ctx, "SET LOCAL plan_cache_mode = "+mode); err != nil {
						return err
					}
					return reader.QueryRow(ctx, "EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON) "+query, args...).Scan(&plan)
				}); err != nil {
					t.Fatalf("%s dashboard=%t: %v", mode, dashboard, err)
				}
				if len(plan[0].JIT) != 0 {
					t.Fatalf("%s dashboard=%t: unexpected JIT: %s", mode, dashboard, plan[0].JIT)
				}
				var scanned float64
				var visit func(map[string]any)
				visit = func(node map[string]any) {
					if node["Relation Name"] == "port_traffic_daily_usage" {
						scanned += node["Actual Rows"].(float64) * node["Actual Loops"].(float64)
					}
					children, _ := node["Plans"].([]any)
					for _, child := range children {
						visit(child.(map[string]any))
					}
				}
				visit(plan[0].Plan)
				hit, _ := plan[0].Plan["Shared Hit Blocks"].(float64)
				read, _ := plan[0].Plan["Shared Read Blocks"].(float64)
				blocks := hit + read
				t.Logf("%s dashboard=%t (1 busy + 12 idle): raw_rows=%.0f blocks=%.0f time=%.2fms", mode, dashboard, scanned, blocks, plan[0].Time)
				if scanned > wantRawMax {
					t.Fatalf("%s dashboard=%t: scanned %.0f raw rows (want <= %.0f)", mode, dashboard, scanned, wantRawMax)
				}
				if blocks > wantBlocksMax {
					rawPlan, _ := json.Marshal(plan[0].Plan)
					t.Fatalf("%s dashboard=%t: touched %.0f shared blocks (want <= %.0f): %s", mode, dashboard, blocks, wantBlocksMax, rawPlan)
				}
			}
		}
		rows, err := db.TrafficSummary(ctx, "", "", month, true)
		if err != nil || len(rows) != 31 {
			t.Fatalf("TrafficSummary rows=%d err=%v", len(rows), err)
		}
	}
	// All 31 busy days rolled up + 12 idle agents: zero raw rows scanned and
	// at most 1 index probe per idle node (far below the old 1,120+ blocks).
	checkPlans(0, 150)

	// Deleting a rollup row must still read through to port_traffic_daily_usage
	// while keeping idle-node probes bounded.
	if _, err := db.pool.Exec(ctx, `DELETE FROM port_traffic_rollup_days WHERE agent_id=$1 AND usage_date=$2`, busy, month.AddDate(0, 0, 14)); err != nil {
		t.Fatal(err)
	}
	checkPlans(125, 250)
}

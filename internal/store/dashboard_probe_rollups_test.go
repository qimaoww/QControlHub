package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

func drainProbeRollups(t *testing.T, db *Store) {
	t.Helper()
	for range 500 {
		idle, err := db.BuildDashboardProbeRollup(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if idle {
			return
		}
	}
	t.Fatal("probe rollup worker did not become idle")
}

func TestDashboardProbeRollupCorrections(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	agent, _ := enrollTaskTestAgent(t, ctx, db)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO dashboard_probe_pairs(id,owner_id,group_name,node1_agent_id,node1_address,node2_address,parameters,nodes,bidirectional)
		VALUES ('chain','','chain',$1,'','','{}','[{},{},{}]',true)`, agent.ID)
	start := time.Now().UTC().Truncate(probeRollupSpan).Add(-4 * time.Hour)
	exec(`INSERT INTO dashboard_probe_samples(id,pair_id,session_id,state,forward,reverse,hops,sampled_at)
		VALUES ('legacy','chain','a','succeeded','{"reached":true,"avg_ms":77}',NULL,
		 '[{"hop_index":1,"forward":{"outcome":"reachable","avg_ms":9}},{"forward":{"outcome":"unreachable"}}]',$1),
		 ('current','chain','b','succeeded',NULL,'{"outcome":"reachable","avg_ms":8}',
		 '[{"hop_index":1,"reverse":{"outcome":"reachable","avg_ms":4}}]',$1::timestamptz+interval '20 seconds')`, start)
	// Upgrade retained rows and check dirty reads before and after each build.
	exec(`TRUNCATE dashboard_probe_rollups; DELETE FROM qcontrolhub_schema_migrations WHERE version>=126;
		INSERT INTO qcontrolhub_schema_migrations(version) VALUES(125) ON CONFLICT DO NOTHING`)
	if err := db.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	check := func(want int) {
		t.Helper()
		var before []core.DashboardProbeHistorySummary
		for pass := 0; pass < 2; pass++ {
			for i, hop := range []*int{nil, new(0), new(1)} {
				got, err := db.DashboardProbeHistory(ctx, "chain", "7d", hop)
				if err != nil {
					t.Fatal(err)
				}
				if i == 0 && got.Summary.SampleCount != want {
					t.Fatalf("want %d, got %+v", want, got.Summary)
				}
				if pass == 0 {
					before = append(before, got.Summary)
				} else if !reflect.DeepEqual(before[i], got.Summary) {
					t.Fatalf("hop slot %d: changed %+v to %+v", i, before[i], got.Summary)
				}
			}
			drainProbeRollups(t, db)
		}
	}
	check(2)
	var ready bool
	if err := db.pool.QueryRow(ctx, `SELECT tallies IS NOT NULL FROM dashboard_probe_rollups WHERE pair_id='chain'`).Scan(&ready); err != nil || !ready {
		t.Fatalf("missing rollup: %v", err)
	}
	exec(`INSERT INTO dashboard_probe_samples(id,pair_id,session_id,state,sampled_at,forward)
		VALUES ('late','chain','c','succeeded',$1,'{"outcome":"reachable","avg_ms":12}')`, start.Add(time.Minute))
	check(3)
	exec(`UPDATE dashboard_probe_samples SET forward='{"outcome":"unreachable"}' WHERE id='late'`)
	check(3)
	// Hold the builder's publication open while retention deletes a sample.
	// The delete must invalidate the newly published version, not the dirty
	// marker that was visible when the deleting statement began.
	exec(`UPDATE dashboard_probe_samples SET forward=NULL WHERE id='late'`)
	build, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer build.Rollback(ctx)
	if idle, err := db.BuildDashboardProbeRollup(context.WithValue(ctx, requestTransactionKey{}, build)); err != nil || idle {
		t.Fatalf("rebuild: idle=%v err=%v", idle, err)
	}
	deleted := make(chan error, 1)
	go func() {
		_, err := db.pool.Exec(ctx, `DELETE FROM dashboard_probe_samples WHERE id='current'`)
		deleted <- err
	}()
	waitForPurgeBlockedBy(t, db, ctx, build.Conn().PgConn().PID())
	if err := build.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	check(2)
	exec(`UPDATE dashboard_probe_pairs SET parameters=jsonb_build_object('series_start',$1::timestamptz) WHERE id='chain'`, start.Add(time.Second))
	check(1)
	if _, err := db.DashboardProbeHistory(WithConfigScope(ctx, "other", false), "chain", "7d", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := db.DashboardProbeHistory(canceled, "chain", "7d", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read: %v", err)
	}
	exec(`DELETE FROM dashboard_probe_samples`)
	check(0)
	var left int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM dashboard_probe_rollups`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("orphan spans: %d (%v)", left, err)
	}
}

func TestDashboardProbeHistoryMovingWindowBudget(t *testing.T) {
	db := openPerformanceStore(t)
	ctx := t.Context()
	agentID, _ := seedPerformanceAgent(t, db, 0)
	if _, err := db.pool.Exec(ctx, `INSERT INTO dashboard_probe_pairs(id,owner_id,group_name,node1_agent_id,node1_address,node2_address,parameters,nodes)
		VALUES ('history','','history',$1,'','','{}','null')`, agentID); err != nil {
		t.Fatal(err)
	}
	// Seven days of 24-second reports. Shift the series away from both the
	// five-minute rollup grid and the moving chart boundaries.
	start := time.Now().UTC().Truncate(time.Minute).Add(-core.DashboardProbeRetentionWindow - 13*time.Second)
	if _, err := db.pool.Exec(ctx, `INSERT INTO dashboard_probe_samples(id,pair_id,session_id,state,sampled_at,forward)
		SELECT i::text,'history',i::text,'succeeded',$1::timestamptz + i*interval '24 seconds',
		jsonb_build_object('reached',true,'avg_ms',i%17,'loss_percent',i%4)
		FROM generate_series(0,25205) i`, start); err != nil {
		t.Fatal(err)
	}
	drainProbeRollups(t, db)
	if _, err := db.pool.Exec(ctx, `ANALYZE dashboard_probe_samples; ANALYZE dashboard_probe_rollups`); err != nil {
		t.Fatal(err)
	}
	pair := core.DashboardProbePair{ID: "history", Nodes: make([]core.DiagnosticEndpoint, 2)}
	var samples []core.DashboardProbeSample
	for i := 0; i <= 25205; i++ {
		samples = append(samples, core.DashboardProbeSample{SampledAt: start.Add(time.Duration(i) * 24 * time.Second), Forward: &core.DashboardProbeDirectionMetrics{Reached: true, AvgMS: new(float64(i % 17)), LossPercent: float64(i % 4)}})
	}
	for _, period := range []string{"1h", "6h", "24h", "7d"} {
		got, err := db.DashboardProbeHistory(ctx, pair.ID, period, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := core.AggregateDashboardProbeHistory(pair, period, nil, got.To, samples)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s moving buckets differ: %+v vs %+v", period, got.Summary, want.Summary)
		}
		if period == "1h" {
			continue
		}
		tx, err := db.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, bucket := core.DashboardProbeHistoryWindow(period)
		raw, err := probeHistoryGaps(ctx, tx, pair, nil, got.From, got.To, bucket, core.NewDashboardProbeHistory(pair, period, nil, got.To))
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
			checkProbeEdgeBudget(t, db, period, mode, raw, len(got.Points))
		}
	}
}

func checkProbeEdgeBudget(t *testing.T, db *Store, period, mode string, raw probeHistoryRanges, points int) {
	t.Helper()
	ctx := t.Context()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SET LOCAL plan_cache_mode="+mode+"; PREPARE history_edges AS "+probeHistoryEdgesSQL); err != nil {
		t.Fatal(err)
	}
	defer tx.Exec(ctx, "DEALLOCATE history_edges")
	var data []byte
	if err := tx.QueryRow(ctx, `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) EXECUTE history_edges('history',$1,$2,$3,NULL,false)`, pgx.QueryExecModeSimpleProtocol, raw.starts, raw.ends, dashboardProbeMaxRetainedSamples).Scan(&data); err != nil {
		t.Fatal(err)
	}
	var plans []struct {
		Plan planNode        `json:"Plan"`
		JIT  json.RawMessage `json:"JIT"`
	}
	if err := json.Unmarshal(data, &plans); err != nil {
		t.Fatal(err)
	}
	plan := plans[0].Plan
	// At most one 5-minute fragment at each chart boundary, plus a
	// possibly unsealed tail. Allow index descent for each fragment.
	maxRows := (points + 2) * 13
	if plan.ActualRows > float64(maxRows) || plan.TempWrittenBlocks != 0 || plan.SharedReadBlocks+plan.SharedHitBlocks > float64(maxRows*2) || len(plans[0].JIT) > 0 {
		t.Fatalf("%s %s raw edge budget exceeded: %+v", period, mode, plan)
	}
}

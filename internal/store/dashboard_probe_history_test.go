package store

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestDashboardProbeRestartIsNotASample(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	points := topologyTestEndpoints(t, ctx, db, 3)
	pair, err := db.CreateDashboardProbePair(ctx, core.DashboardProbePairRequest{
		GroupName: "restart", Nodes: points, Bidirectional: true, CaptureRouteOnAnomaly: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// A successful reverse receipt closes the run after both forward hops
	// were interrupted. Replay each receipt as on a reconnect.
	run := func(interrupted bool) string {
		t.Helper()
		started, err := db.RunDashboardProbePair(ctx, pair.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, index := range []int{0, 1, 1, 2} {
			agent := points[index].AgentID
			cmds, err := db.AgentDiagnosticCommands(ctx, agent)
			if err != nil || len(cmds) != 1 || cmds[0].SessionID != started.LastSessionID {
				t.Fatalf("node %d commands = %+v, %v", index, cmds, err)
			}
			r := core.DiagnosticResult{ID: cmds[0].ID, State: "succeeded", Cleaned: true, Sequence: 2,
				Output: []byte(`{"sent":5,"received":5,"avg_ms":12}`)}
			if interrupted {
				if r.ID == started.LastSessionID+"-f0" || r.ID == started.LastSessionID+"-f1" {
					r.State, r.Error, r.Output = "failed", core.DiagnosticRestartError, nil
				} else {
					r.Output = []byte(`{"sent":5,"received":4,"avg_ms":235}`)
				}
			}
			for range 2 {
				if err := db.CompleteTopologyProbeReceipt(ctx, agent, r); err != nil {
					t.Fatal(err)
				}
			}
		}
		return started.LastSessionID
	}
	first := run(false)
	interrupted := run(true)
	got, err := db.GetDashboardProbePair(ctx, pair.ID)
	if err != nil || got.Availability.Running || got.ActiveState != "failed" || got.LastSessionID != interrupted ||
		len(got.History) != 1 || got.Latest == nil || got.Latest.SessionID != first {
		t.Fatalf("interrupted execution replaced the last sample: %+v, %v", got, err)
	}
	d, err := db.GetDiagnostic(ctx, interrupted)
	if err != nil || d.State != "failed" || len(d.Results) != 4 || d.Results[interrupted+"-r0"].State != "succeeded" {
		t.Fatalf("execution receipts lost: %+v, %v", d, err)
	}
	var routes int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM network_diagnostic_sessions WHERE document ? 'topology_route'`).Scan(&routes); err != nil || routes != 0 {
		t.Fatalf("unexpected anomaly traces: %d, %v", routes, err)
	}
	last := run(false)
	got, err = db.GetDashboardProbePair(ctx, pair.ID)
	if err != nil || len(got.History) != 2 || got.Latest == nil || got.Latest.SessionID != last {
		t.Fatalf("next measurement did not recover: %+v, %v", got, err)
	}
	for _, hop := range []*int{nil, new(0), new(1)} {
		history, err := db.DashboardProbeHistory(ctx, pair.ID, "7d", hop)
		summary := history.Summary
		if err != nil || summary.SampleCount != 2 || summary.Reverse == nil || summary.Reverse.SampleCount != 2 || summary.Reverse.LossPercent != 0 {
			t.Fatalf("interrupted run counted in history: %+v, %v", summary, err)
		}
	}
}

func TestDashboardProbeSampleRetention(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	agent, _ := enrollTaskTestAgent(t, ctx, db)
	now := time.Now().UTC().Truncate(time.Second)
	cutoff := now.Add(-core.DashboardProbeRetentionWindow)
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO dashboard_probe_pairs
			(id, owner_id, name, group_name, node1_agent_id, node1_address, node2_address, parameters)
		VALUES ('full', '', 'full', 'full', $1, '', '', '{}'),
		       ('small', 'other', 'small', 'small', $1, '', '', '{}')`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO dashboard_probe_samples (id, pair_id, session_id, state, sampled_at)
		SELECT 'full-' || lpad(i::text, 6, '0'), 'full', i::text, 'succeeded', $1::timestamptz
		FROM generate_series(1, $2::integer) AS series(i)
		UNION ALL VALUES ('expired', 'small', 'expired', 'failed', $3::timestamptz),
		                 ('at-cutoff', 'small', 'at-cutoff', 'failed', $4::timestamptz)`,
		now, dashboardProbeMaxRetainedSamples+2*retentionBatchSize+2, cutoff.Add(-time.Second), cutoff); err != nil {
		t.Fatal(err)
	}

	if _, err := db.pool.Exec(ctx, `INSERT INTO network_diagnostic_sessions
		(id,owner_id,owner_admin,request_id,node1,node2,document,state,created_at,deadline)
		SELECT kind,'',true,kind,'a','b',jsonb_build_object('topology_probe',kind<>'manual'),
			CASE WHEN kind='active' THEN 'running' ELSE 'succeeded' END,
			$1::timestamptz - interval '1 hour', CASE WHEN kind='recent' THEN $1::timestamptz ELSE $1::timestamptz - interval '1 minute' END
		FROM unnest(ARRAY['old','manual','active','recent']) kind`, cutoff); err != nil {
		t.Fatal(err)
	}

	// Rebuild counts from a pre-upgrade database before pruning multiple batches.
	if _, err := db.pool.Exec(ctx, `DELETE FROM dashboard_probe_sample_counts;
		DELETE FROM qcontrolhub_schema_migrations WHERE version>=125;
		INSERT INTO qcontrolhub_schema_migrations(version) VALUES(124) ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if err := db.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := db.pruneDashboardProbeSamples(ctx, now); err != nil {
			t.Fatal(err)
		}
		var retained bool
		if err := db.pool.QueryRow(ctx, `SELECT array_agg(id ORDER BY id)=ARRAY['active','manual','recent']
			FROM network_diagnostic_sessions`).Scan(&retained); err != nil || !retained {
			t.Fatalf("standalone probe history retention: %v, %v", retained, err)
		}
		var count int
		var oldest string
		if err := db.pool.QueryRow(ctx, `SELECT count(*), min(id) FROM dashboard_probe_samples WHERE pair_id='full'`).
			Scan(&count, &oldest); err != nil {
			t.Fatal(err)
		}
		if count != dashboardProbeMaxRetainedSamples || oldest != fmt.Sprintf("full-%06d", 2*retentionBatchSize+3) {
			t.Fatalf("count retention with tied timestamps: got %d samples, oldest ID %q", count, oldest)
		}
		var ids []string
		if err := db.pool.QueryRow(ctx, `SELECT array_agg(id ORDER BY id) FROM dashboard_probe_samples WHERE pair_id='small'`).
			Scan(&ids); err != nil {
			t.Fatal(err)
		}
		if len(ids) != 1 || ids[0] != "at-cutoff" {
			t.Fatalf("age retention in another group: got %v", ids)
		}
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO dashboard_probe_samples SELECT * FROM dashboard_probe_samples WHERE id='at-cutoff'
		ON CONFLICT (pair_id,session_id) DO NOTHING;
		UPDATE dashboard_probe_samples SET pair_id='small' WHERE id='full-004500'`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM dashboard_probe_samples WHERE pair_id='small'`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var counts []int64
	if err := db.pool.QueryRow(ctx, `SELECT array_agg(retained ORDER BY pair_id) FROM dashboard_probe_sample_counts`).Scan(&counts); err != nil ||
		len(counts) != 2 || counts[0] != dashboardProbeMaxRetainedSamples-1 || counts[1] != 2 {
		t.Fatalf("counts after conflict, move and rollback: %v, %v", counts, err)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM dashboard_probe_pairs WHERE id='small'`); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM dashboard_probe_sample_counts`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("orphan counters after cascade: %d, %v", count, err)
	}
}

func TestDashboardProbeHistorySingleDirectionNullableSamples(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	agent, _ := enrollTaskTestAgent(t, ctx, db)
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO dashboard_probe_pairs(id, owner_id, group_name, node1_agent_id, node1_address, node2_address, parameters)
		VALUES ('nullable_history', '', '单向链路', $1, '192.0.2.1', '192.0.2.2', '{}')`, agent.ID); err != nil {
		t.Fatal(err)
	}

	// PostgreSQL NULL is read as a nil byte slice, unlike a JSON null literal.
	const direction = `{"state":"succeeded","avg_ms":18.5,"loss_percent":0,"reached":true}`
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO dashboard_probe_samples (id, pair_id, session_id, state, forward, reverse, hops, sampled_at)
		VALUES ('has_forward', 'nullable_history', 'has_forward', 'succeeded', $1::jsonb, NULL, 'null', now() - interval '2 minutes'),
		       ('no_directions', 'nullable_history', 'no_directions', 'failed', NULL, NULL, '[]', now() - interval '1 minute'),
		       ('has_hop', 'nullable_history', 'has_hop', 'succeeded', NULL, NULL,
		        jsonb_build_array(jsonb_build_object('hop_index', 0, 'forward', $1::jsonb)), now() - interval '30 seconds')`, direction); err != nil {
		t.Fatal(err)
	}

	for _, period := range []string{"1h", "6h", "24h", "7d"} {
		t.Run(period, func(t *testing.T) {
			hop := 0
			for _, tc := range []struct {
				hop            *int
				count          int
				directionCount int
			}{{nil, 3, 1}, {&hop, 2, 2}} {
				result, err := db.DashboardProbeHistory(ctx, "nullable_history", period, tc.hop)
				if err != nil {
					t.Fatal(err)
				}
				window, bucket := core.DashboardProbeHistoryWindow(period)
				forward := result.Summary.Forward
				if result.Bidirectional || len(result.Points) != int(window/bucket) ||
					result.Summary.SampleCount != tc.count || result.Summary.Reverse != nil ||
					forward == nil || forward.SampleCount != tc.directionCount || forward.AvgMS == nil || *forward.AvgMS != 18.5 {
					t.Fatalf("unexpected single-direction history (hop specified: %t): %+v", tc.hop != nil, result.Summary)
				}
			}
		})
	}
}

func TestDashboardProbeResultsSeparateExecutionAndReachability(t *testing.T) {
	cases := []struct {
		name, state, err, payload string
		expected                  core.DashboardProbeOutcome
	}{
		{"missing callback", "", "", "", core.DashboardProbeInconclusive},
		{"node busy", "failed", "节点正在执行部署或升级", "", core.DashboardProbeInconclusive},
		{"empty report", "succeeded", "", `{"sent":0,"received":0}`, core.DashboardProbeInconclusive},
		{"incomplete report", "succeeded", "", `{"sent":1,"received":0,"loss_percent":100}`, core.DashboardProbeInconclusive},
		{"canceled", "canceled", "测量已停止", `{"sent":2,"received":0}`, core.DashboardProbeInconclusive},
		{"read failure", "failed", "read: socket closed", `{"sent":3,"received":0}`, core.DashboardProbeInconclusive},
		{"unverified timeout", "succeeded", "", `{"sent":3,"received":0}`, core.DashboardProbeInconclusive},
		{"complete timeout", "succeeded", "", `{"sent":6,"received":0,"verified_loss":true}`, core.DashboardProbeUnreachable},
		{"timeout with execution error", "succeeded", "socket error", `{"sent":6,"received":0,"verified_loss":true}`, core.DashboardProbeInconclusive},
		{"ICMP destination unreachable", "failed", core.DiagnosticPingUnreachableError, `{"sent":6,"received":0,"unreachable":6,"verified_loss":true}`, core.DashboardProbeUnreachable},
		{"missing received counter", "succeeded", "", `{"sent":6,"verified_loss":true}`, core.DashboardProbeInconclusive},
		{"incomplete success", "succeeded", "", `{"sent":1,"received":1,"avg_ms":2}`, core.DashboardProbeInconclusive},
		{"no loss but claimed confirmation", "succeeded", "", `{"sent":6,"received":6,"avg_ms":2}`, core.DashboardProbeInconclusive},
		{"contradictory loss proof", "succeeded", "", `{"sent":6,"received":1,"verified_loss":true}`, core.DashboardProbeInconclusive},
		{"impossible unreachable count", "succeeded", "", `{"sent":3,"received":2,"unreachable":2}`, core.DashboardProbeInconclusive},
		{"reply in confirmation", "succeeded", "", `{"sent":6,"received":2,"avg_ms":18.5}`, core.DashboardProbeReachable},
		{"reply", "succeeded", "", `{"sent":3,"received":2,"avg_ms":18.5}`, core.DashboardProbeReachable},
		{"successful legacy reply with advisory text", "succeeded", "diagnostic note", `{"sent":3,"received":2,"avg_ms":18.5}`, core.DashboardProbeReachable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := extractPingDirectionMetrics(core.DiagnosticResult{State: tc.state, Error: tc.err, Output: []byte(tc.payload)}, tc.state != "", "failed", core.DiagnosticParameters{Tool: "ping", Protocol: "icmp", Count: 3})
			if d.Outcome != tc.expected || (tc.expected == core.DashboardProbeUnreachable) != (d.LossPercent == 100) ||
				(tc.expected == core.DashboardProbeReachable) != (d.Reached && d.AvgMS != nil) {
				t.Fatalf("unexpected outcome: %+v", d)
			}
			path := make([]core.DiagnosticEndpoint, 3)
			good := &core.DashboardProbeDirectionMetrics{State: "succeeded", Outcome: core.DashboardProbeReachable, Reached: true}
			group := aggregateChainDirectionMetrics([]*core.DashboardProbeDirectionMetrics{good, d}, path, false, "failed")
			if group.Outcome != tc.expected || (group.LossPercent == 100) != (tc.expected == core.DashboardProbeUnreachable) {
				t.Fatalf("unexpected group outcome: %+v", group)
			}
		})
	}
}

func TestTopologyPingCountersOverrideReportedLoss(t *testing.T) {
	result := core.DiagnosticResult{State: "succeeded", Output: []byte(`{"sent":8,"received":7,"avg_ms":25,"min_ms":35,"max_ms":20,"stdev_ms":-1,"loss_percent":0}`)}
	d := extractPingDirectionMetrics(result, true, "succeeded", core.DiagnosticParameters{Tool: "ping", Protocol: "icmp", Count: 5})
	if !d.Reached || d.LossPercent != 12.5 || d.AvgMS == nil || *d.AvgMS != 25 || d.MinMS != nil || d.MaxMS != nil || d.StdevMS != nil {
		t.Fatalf("invalid partial loss: %+v", d)
	}
	good := &core.DashboardProbeDirectionMetrics{State: "succeeded", Reached: true, AvgMS: new(5.0), StdevMS: new(1.0)}
	chain := aggregateChainDirectionMetrics([]*core.DashboardProbeDirectionMetrics{good, d}, make([]core.DiagnosticEndpoint, 3), false, "succeeded")
	if chain.AvgMS == nil || *chain.AvgMS != 30 || chain.StdevMS != nil || chain.LossPercent != 12.5 {
		t.Fatalf("incomplete jitter exposed as a full chain metric: %+v", chain)
	}
}

func TestDashboardProbeTCPRequiresConsistentEvidence(t *testing.T) {
	params := core.DiagnosticParameters{Protocol: "tcp", Port: 443, Count: 3}
	for _, tc := range []struct{ name, state, payload string }{
		{"canceled after RST", "canceled", `{"sent":3,"received":0,"refused":1,"tcp_status":"refused"}`},
		{"local failure", "failed", `{"sent":3,"received":0,"refused":1,"tcp_status":"refused"}`},
		{"wrong port", "succeeded", `{"sent":3,"received":3,"port":8443}`},
		{"wrong protocol", "succeeded", `{"sent":3,"received":3,"protocol":"icmp"}`},
		{"contradictory refusal", "succeeded", `{"sent":3,"received":2,"refused":1,"tcp_status":"refused"}`},
		{"contradictory timeout", "succeeded", `{"sent":6,"received":0,"refused":1,"verified_loss":true}`},
		{"impossible connection", "succeeded", `{"sent":6,"received":0,"verified_loss":true,"tcp_status":"connected"}`},
		{"execution error", "succeeded", `{"sent":6,"received":0,"verified_loss":true,"tcp_status":"error"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := extractPingDirectionMetrics(core.DiagnosticResult{State: tc.state, Output: []byte(tc.payload)}, true, tc.state, params)
			if d.Outcome != core.DashboardProbeInconclusive || d.Reached || d.LossPercent != 0 || d.TCPStatus == "refused" || isAnomalousDirection(d) {
				t.Fatalf("unreliable receipt became a network measurement: %+v", d)
			}
		})
	}
}

func TestDashboardProbeTCPChainStatusInBothDirections(t *testing.T) {
	connected := &core.DashboardProbeDirectionMetrics{Protocol: "tcp", Outcome: core.DashboardProbeReachable, TCPStatus: "connected"}
	refused := &core.DashboardProbeDirectionMetrics{Protocol: "tcp", Outcome: core.DashboardProbeUnreachable, TCPStatus: "refused"}
	timeout := &core.DashboardProbeDirectionMetrics{Protocol: "tcp", Outcome: core.DashboardProbeUnreachable, TCPStatus: "timeout"}
	for _, tc := range []struct {
		first, second *core.DashboardProbeDirectionMetrics
		want          string
	}{
		{connected, connected, "connected"}, {connected, nil, ""}, {connected, refused, "refused"},
		{connected, timeout, "timeout"}, {refused, timeout, "timeout"}, {nil, timeout, "timeout"},
	} {
		for _, reverse := range []bool{false, true} {
			chain := aggregateChainDirectionMetrics([]*core.DashboardProbeDirectionMetrics{tc.first, tc.second}, make([]core.DiagnosticEndpoint, 3), reverse, "failed")
			if chain.TCPStatus != tc.want || chain.Reached != (tc.want == "connected") {
				t.Fatalf("expected %q, reverse=%v, got %+v", tc.want, reverse, chain)
			}
		}
	}
}

func TestDashboardProbeHistorySparseChain(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	agent, _ := enrollTaskTestAgent(t, ctx, db)
	if _, err := db.pool.Exec(ctx, `INSERT INTO dashboard_probe_pairs(id,owner_id,group_name,node1_agent_id,node1_address,node2_address,parameters,nodes,bidirectional)
	 VALUES ('chain','','chain',$1,'','','{}','[{},{},{}]',true)`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO dashboard_probe_samples(id,pair_id,session_id,state,forward,reverse,hops,sampled_at)
	 VALUES ('legacy','chain','a','succeeded','{"reached":true,"avg_ms":77}',NULL,
	 '[{"hop_index":1,"forward":{"outcome":"reachable","avg_ms":9}},{"forward":{"outcome":"unreachable"}}]',now()),
	 ('current','chain','b','succeeded',NULL,'{"outcome":"reachable","avg_ms":8}',
	 '[{"hop_index":1,"reverse":{"outcome":"reachable","avg_ms":4}}]',now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DashboardProbeHistory(WithConfigScope(ctx, "other", false), "chain", "1h", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner: %v", err)
	}
	for _, hop := range []*int{nil, new(0), new(1)} {
		h, err := db.DashboardProbeHistory(ctx, "chain", "1h", hop)
		if err != nil {
			t.Fatal(err)
		}
		f, r := h.Summary.Forward, h.Summary.Reverse
		if f == nil || f.SampleCount != 1 {
			t.Fatalf("missing forward: %+v", f)
		}
		switch {
		case hop == nil:
			if f.LossPercent != 100 || r == nil || r.AvgMS == nil || *r.AvgMS != 8 {
				t.Fatalf("legacy total: %+v %+v", f, r)
			}
		case *hop == 0:
			if h.Summary.SampleCount != 1 || f.LossPercent != 100 || r != nil {
				t.Fatalf("empty hop counted: %+v", h.Summary)
			}
		default:
			if h.Summary.SampleCount != 2 || f.AvgMS == nil || *f.AvgMS != 9 || r == nil || r.AvgMS == nil || *r.AvgMS != 4 {
				t.Fatalf("out of order: %+v %+v", f, r)
			}
		}
	}
}

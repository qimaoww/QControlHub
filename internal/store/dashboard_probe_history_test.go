package store

import (
	"testing"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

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
		{"reply", "succeeded", "", `{"sent":3,"received":2,"avg_ms":18.5}`, core.DashboardProbeReachable},
		{"successful legacy reply with advisory text", "succeeded", "diagnostic note", `{"sent":3,"received":2,"avg_ms":18.5}`, core.DashboardProbeReachable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := extractPingDirectionMetrics(core.DiagnosticResult{State: tc.state, Error: tc.err, Output: []byte(tc.payload)}, tc.state != "", "failed", 3)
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

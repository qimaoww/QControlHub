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

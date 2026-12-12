package api

import (
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestMetricSamplesUseSavedHardwareAndNodeAccess(t *testing.T) {
	db, ctx, admin, owner, guest := newConfigScopeAPIFixture(t)
	host, _ := ownedConfigScopeAPIAgent(t, ctx, db, owner, "archived metrics")
	if err := db.UpdateAgentMetrics(ctx, host.ID, core.HostMetrics{CPUCores: 2, CPUAvailable: true, CPUPercent: 25}); err != nil {
		t.Fatal(err)
	}
	if n, err := db.RecordAgentMetricSamples(ctx, time.Now().UTC()); err != nil || n != 1 {
		t.Fatalf("record metrics: %d, %v", n, err)
	}
	if err := db.UpdateAgentMetrics(ctx, host.ID, core.HostMetrics{CPUCores: 4}); err != nil {
		t.Fatal(err)
	}
	path := "/metrics/" + host.ID
	guest.call("GET", path, nil, 404, nil)
	grantConfigScopeAPIAgent(t, ctx, db, host, guest, 21301)
	reader, _ := testCreateBusinessKey(t, guest, []core.Permission{core.PermissionMetricsRead})
	for _, client := range []configScopeAPIClient{admin, owner, guest, reader} {
		var rows []core.MetricSample
		client.call("GET", path, nil, 200, &rows)
		if len(rows) != 1 || rows[0].CPUCores != 2 || rows[0].CPUPercent != 25 {
			t.Fatalf("expected the saved sample, got %+v", rows)
		}
	}
	limited, _ := testCreateBusinessKey(t, owner, []core.Permission{core.PermissionAgentsRead})
	limited.call("GET", path, nil, 403, nil)
	var nodes []core.Agent
	limited.call("GET", "/agents", nil, 200, &nodes)
	if len(nodes) != 1 || nodes[0].Metrics.CPUCores != 0 {
		t.Fatal("node list exposed hardware without metrics.read")
	}
}

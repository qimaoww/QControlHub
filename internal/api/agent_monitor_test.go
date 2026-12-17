package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestAgentMonitorMetricBoundary(t *testing.T) {
	agents := []core.Agent{{ID: "one", NodeIPs: []core.NodeIP{{Address: "192.0.2.1"}}, Geo: &core.AgentGeo{City: "private-city"},
		Metrics: core.HostMetrics{CPUAvailable: true, CPUPercent: 70, NetworkRXBPS: 42, NetworkInterfaces: []core.HostNetworkInterface{{Name: "private-interface"}}}}}
	for _, dashboard := range []bool{true, false} {
		for _, telemetry := range []bool{true, false} {
			body, err := json.Marshal(monitorItems(agents, dashboard, telemetry))
			if err != nil {
				t.Fatal(err)
			}
			for key, want := range map[string]bool{`"region_code":""`: true, `"metrics"`: telemetry, `"node_ips"`: telemetry,
				`"network_rx_bps":42`: telemetry, `"cpu_percent":70`: telemetry && !dashboard, `"geo"`: telemetry && dashboard, `private-interface`: false} {
				if bytes.Contains(body, []byte(key)) != want {
					t.Fatalf("dashboard=%t metrics=%t unexpected projection for %s", dashboard, telemetry, key)
				}
			}
		}
	}
}

func TestAgentMonitorScope(t *testing.T) {
	db, ctx, admin, owner, guest := newConfigScopeAPIFixture(t)
	host, _ := ownedConfigScopeAPIAgent(t, ctx, db, owner, "monitor-host")
	if err := db.Heartbeat(ctx, host.ID, core.HeartbeatRequest{Features: host.Features,
		Runtime: map[core.Engine]core.RuntimeState{core.EngineMihomo: {Installed: true, ServiceStatus: "active", CoreLogError: "private-error"}}}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAgentRegionCode(ctx, host.ID, "JP"); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateAgentMetrics(ctx, host.ID, core.HostMetrics{CPUCores: 4, CPUAvailable: true, CPUPercent: 30,
		NetworkAvailable: true, NetworkRXBPS: 42, NetworkInterfaces: []core.HostNetworkInterface{{Name: "private-device", Addresses: []string{"10.0.0.2"}}}}); err != nil {
		t.Fatal(err)
	}
	limited, _ := testCreateBusinessKey(t, owner, []core.Permission{core.PermissionAgentsRead})
	metricsOnly, _ := testCreateBusinessKey(t, owner, []core.Permission{core.PermissionMetricsRead})
	grantConfigScopeAPIAgent(t, ctx, db, host, guest, 21302)
	for _, view := range []string{"monitor", "dashboard"} {
		path := "/agents?view=" + view
		metricsOnly.call("GET", path, nil, 403, nil)
		for _, client := range []configScopeAPIClient{owner, admin, limited, guest} {
			var rows []core.Agent
			body := client.call("GET", path, nil, 200, &rows)
			if len(rows) != 1 || rows[0].ID != host.ID || rows[0].RegionCode != "JP" || !rows[0].Runtime[core.EngineMihomo].Installed {
				t.Fatalf("%s missing node or engine", view)
			}
			for _, forbidden := range []string{"private-device", "private-error", "managed_proxies", "capability_transitions", "shared_allocation", "enrolled_at"} {
				if bytes.Contains(body, []byte(forbidden)) {
					t.Fatalf("%s exposed %s", view, forbidden)
				}
			}
			if client.token == limited.token {
				if bytes.Contains(body, []byte(`"metrics"`)) || bytes.Contains(body, []byte(`"node_ips"`)) {
					t.Fatal("metrics exposed without grant")
				}
			} else if client.userID == guest.userID {
				if rows[0].CanManage || rows[0].Runtime[core.EngineMihomo].ServiceStatus != "unknown" {
					t.Fatal("missing instance inherited host service")
				}
			} else if rows[0].Metrics.NetworkRXBPS != 42 || (view == "monitor") != (rows[0].Metrics.CPUCores == 4) {
				t.Fatalf("wrong telemetry for %s", view)
			}
		}
	}
	detail := "/agents?view=detail&agent_id=" + host.ID
	if !bytes.Equal(owner.call("GET", detail, nil, 200, nil), owner.call("GET", "/agents", nil, 200, nil)) {
		t.Fatal("detail did not preserve full list semantics")
	}
	var shared []core.Agent
	guest.call("GET", detail, nil, 200, &shared)
	if len(shared) != 1 || shared[0].SharedAllocation == nil || shared[0].CanManage {
		t.Fatal("lost instance detail")
	}
	access, err := db.UserAgentAccess(ctx, guest.userID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.SetUserAgentAccess(ctx, guest.userID, core.AgentAccessRequest{Revision: access.Revision, Isolated: true}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{detail, "/agents?view=dashboard", "/agents?view=monitor"} {
		var rows []core.Agent
		guest.call("GET", path, nil, 200, &rows)
		if len(rows) != 0 {
			t.Fatal("revoked share still present")
		}
	}
	for _, suffix := range []string{"", "&agent_id=", "&agent_id=%00", "&agent_id=one&agent_id=two"} {
		owner.call("GET", "/agents?view=detail"+suffix, nil, 400, nil)
	}
	expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancel()
	if _, err := db.ListAgentMonitor(expired, false, true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout: %v", err)
	}
}

// Measure the wire projection and decode cost independently of PostgreSQL.
// TestFleetReadQueryBudgets exercises the SQL on an isolated database.
func BenchmarkAgentFleetJSON100(b *testing.B) {
	full := make([]agentListItem, 100)
	lean := make([]core.Agent, len(full))
	for i := range full {
		a := core.Agent{ID: fmt.Sprintf("agt_%016x", i), Name: fmt.Sprintf("node-%03d", i), Status: "online", Arch: "amd64", OS: "linux", CanManage: true,
			RegionCode: "JP", Labels: map[string]string{"region_code": "JP"}, LastSeen: time.Unix(1700000000, 0).UTC(),
			Runtime: map[core.Engine]core.RuntimeState{core.EngineMihomo: {Installed: true, ServiceStatus: "active"}},
			Metrics: core.HostMetrics{CPUCores: 4, CPUAvailable: true, CPUPercent: 20, NetworkAvailable: true, NetworkRXBPS: 1500, NetworkTXBPS: 300, CollectedAt: time.Unix(1700000000, 0).UTC()}}
		lean[i] = a
		a.Capabilities = core.AllEngines()
		a.SupportedCapabilities = core.AllEngines()
		a.Features = []string{core.AgentFeatureSharedCoreLifecycle, core.AgentFeaturePortTraffic}
		a.Metrics.NetworkInterfaces = []core.HostNetworkInterface{{Name: "eth0", Addresses: []string{"10.0.0.1", "192.168.0.1"}}}
		a.Runtime = map[core.Engine]core.RuntimeState{core.EngineMihomo: {Installed: true, ServiceStatus: "active", Version: "1.0", CoreLogStatus: "running"}}
		full[i] = agentListItem{Agent: a, RegionCode: a.RegionCode}
	}
	for _, row := range []struct {
		name  string
		items any
	}{{"full", full}, {"monitor", monitorItems(lean, false, true)}, {"dashboard", monitorItems(lean, true, true)}} {
		body, err := json.Marshal(row.items)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(row.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var agents []agentListItem
				if err := json.Unmarshal(body, &agents); err != nil || len(agents) != 100 {
					b.Fatalf("decode: %v", err)
				}
			}
			b.ReportMetric(float64(len(body)), "bytes/response")
		})
	}
}

package api

import (
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestTrafficPoliciesForAgentKeepsMonitorOnlySafeForLegacyAgents(t *testing.T) {
	t.Parallel()
	policies := []core.PortTrafficPolicy{
		{ID: "trf_0123456789abcdef", LimitBytes: 1024, AutoBlock: false},
		{ID: "trf_fedcba9876543210", LimitBytes: 2048, AutoBlock: true, QuotaEnabled: true},
	}
	prepared := trafficPoliciesForAgent(policies)
	if prepared[0].LimitBytes != math.MaxInt64 || prepared[1].LimitBytes != 2048 {
		t.Fatalf("prepared policies = %+v", prepared)
	}
	if policies[0].LimitBytes != 1024 {
		t.Fatal("preparing Agent policies mutated the management API value")
	}
}

func TestTrafficEndpointsFromConfigsReturnsPortsBeforePoliciesExist(t *testing.T) {
	t.Parallel()
	updatedAt := time.Date(2026, 8, 27, 0, 0, 0, 0, time.UTC)
	endpoints := trafficEndpointsFromConfigs([]core.Config{
		{
			AgentID: "agt_0123456789abcdef", Engine: core.EngineXray, Version: 4, UpdatedAt: updatedAt,
			Content: `{"inbounds":[{"tag":"existing-reality","protocol":"vless","port":443},{"tag":"existing-udp","protocol":"future","port":2443,"settings":{"network":"udp"}}]}`,
		},
		{Engine: core.EngineSingBox, Content: `{"inbounds":[{"tag":"archive-only","type":"vless","listen_port":8443}]}`},
	})
	if len(endpoints) != 2 {
		t.Fatalf("endpoints = %+v", endpoints)
	}
	if endpoints[0].AgentID != "agt_0123456789abcdef" || endpoints[0].Name != "existing-reality" || endpoints[0].Port != 443 || endpoints[0].Protocol != core.TrafficProtocolTCP || endpoints[0].ConfigVersion != 4 || !endpoints[0].ConfigUpdatedAt.Equal(updatedAt) {
		t.Fatalf("first endpoint = %+v", endpoints[0])
	}
	if endpoints[1].Name != "existing-udp" || endpoints[1].Port != 2443 || endpoints[1].Protocol != core.TrafficProtocolUDP {
		t.Fatalf("second endpoint = %+v", endpoints[1])
	}
}

func TestTrafficUsageQueryValidation(t *testing.T) {
	t.Parallel()
	const token = "traffic-usage-query-validation-token"
	handler := New(nil, Config{AdminToken: token}).Handler()
	for _, test := range []struct {
		name string
		path string
		want string
	}{
		{name: "unknown view", path: "/api/v1/traffic-usage?view=other", want: "流量查询视图无效"},
		{name: "duplicate view", path: "/api/v1/traffic-usage?view=summary&view=dashboard", want: "流量查询参数无效"},
		{name: "nul", path: "/api/v1/traffic-usage?agent_id=ag%00t&view=summary", want: "流量查询参数无效"},
		{name: "invalid UTF-8", path: "/api/v1/traffic-usage?view=summary&agent_id=%FF", want: "流量查询参数无效"},
		{name: "escape", path: "/api/v1/traffic-usage?view=%zz", want: "流量查询参数无效"},
		{name: "month", path: "/api/v1/traffic-usage?month=2026-13", want: "月份格式应为 YYYY-MM"},
		{name: "policy", path: "/api/v1/traffic-usage?month=2026-08&policy_id=invalid", want: "流量策略标识无效"},
		{name: "agent", path: "/api/v1/traffic-usage?month=2026-08&agent_id=" + strings.Repeat("a", 101), want: "节点标识无效"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			request.Header.Set("Authorization", "Bearer "+token)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), test.want) {
				t.Fatalf("status=%d body=%q, want 400 containing %q", response.Code, response.Body.String(), test.want)
			}
		})
	}
}

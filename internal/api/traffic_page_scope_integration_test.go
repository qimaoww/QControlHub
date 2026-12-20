package api

import (
	"bytes"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

func TestTrafficPageMetadataUsesTrafficPermissionAndResourceScope(t *testing.T) {
	db, ctx, admin, alice, bob := newConfigScopeAPIFixture(t)
	own, _ := ownedConfigScopeAPIAgent(t, ctx, db, alice, "alice private traffic")
	foreign, _ := ownedConfigScopeAPIAgent(t, ctx, db, bob, "bob private traffic")
	shared := enrollConfigScopeAPIAgent(t, ctx, db)
	grantConfigScopeAPIAgent(t, ctx, db, shared, alice, 21001)
	grantConfigScopeAPIAgent(t, ctx, db, shared, bob, 21002)
	for id, code := range map[string]string{own.ID: "JP", shared.ID: "HK", foreign.ID: "US"} {
		if err := db.SetAgentRegionCode(ctx, id, code); err != nil {
			t.Fatal(err)
		}
	}
	for _, agent := range []core.Agent{own, foreign, shared} {
		if err := db.Heartbeat(ctx, agent.ID, core.HeartbeatRequest{Features: append(agent.Features, "port-traffic-v1"), Runtime: map[core.Engine]core.RuntimeState{core.EngineMihomo: {Installed: true}}}); err != nil {
			t.Fatal(err)
		}
	}
	admin.call("PUT", "/users/"+alice.userID, map[string]any{"permissions": []string{"traffic.read", "traffic.manage"}}, http.StatusOK, nil)
	aliceID := alice.userID
	alice, _ = managementLogin(t, alice.handler, "alice", "config scope password fixture", http.StatusOK)
	alice.userID = aliceID
	alice.call("GET", "/agents", nil, http.StatusForbidden, nil)
	var page struct {
		Agents []struct {
			ID         string `json:"id"`
			Name       string `json:"name"`
			CanManage  bool   `json:"can_manage"`
			RegionCode string `json:"region_code"`
		} `json:"agents"`
		Policies []core.PortTrafficPolicy `json:"policies"`
	}
	body := alice.call("GET", "/traffic-policies?view=page&owner_id="+bob.userID+"&agent_id="+foreign.ID, nil, http.StatusOK, &page)
	if len(page.Agents) != 2 || bytes.Contains(body, []byte(foreign.ID)) || bytes.Contains(body, []byte(foreign.Name)) {
		t.Fatalf("traffic scope did not isolate A's nodes: %s", body)
	}
	for _, source := range page.Agents {
		if source.CanManage != (source.ID == own.ID) {
			t.Fatalf("owned/shared node confused: %+v", source)
		}
		if want := map[string]string{own.ID: "JP", shared.ID: "HK"}[source.ID]; source.RegionCode != want {
			t.Fatalf("traffic-only account lost node region: %+v, want %s", source, want)
		}
	}
	for _, field := range []string{`"metrics"`, `"runtime"`, `"labels"`, `"owner_id"`, `"content"`} {
		if bytes.Contains(body, []byte(field)) {
			t.Fatalf("traffic page exposed unrelated metadata %s: %s", field, body)
		}
	}
	// Minimal permissions still allow a host policy on the owned node. The
	// same global permission must not grant host quota edits on a shared node.
	policy := core.PortTrafficPolicyRequest{AgentID: own.ID, Name: "owned policy", Engine: core.EngineMihomo, Port: 21011,
		Protocol: core.TrafficProtocolBoth, Cycle: core.TrafficCycleMonthly, CycleAnchor: time.Now().UTC(), LimitBytes: 1 << 30}
	alice.call("POST", "/traffic-policies", policy, http.StatusCreated, nil)
	policy.AgentID = shared.ID
	alice.call("POST", "/traffic-policies", policy, http.StatusForbidden, nil)
	// Existing integrations continue receiving an array, not the page envelope.
	var legacy []core.PortTrafficPolicy
	alice.call("GET", "/traffic-policies", nil, http.StatusOK, &legacy)
	if len(legacy) != 0 {
		t.Fatalf("undeployed policy visible: %+v", legacy)
	}
	scoped := store.WithConfigScope(ctx, alice.userID, false)
	c, err := db.SaveAgentConfig(scoped, core.Config{AgentID: own.ID, Engine: core.EngineMihomo, Name: "traffic-only account", Content: "listeners: [{name: own, type: http, port: 21011}]\n"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Fixture maintenance deploys Alice's configuration; her session retains
	// only traffic permissions throughout every HTTP assertion.
	task, err := db.CreateTask(ctx, core.TaskRequest{AgentID: own.ID, Engine: c.Engine, ConfigID: c.ID, ExpectedConfigVersion: c.Version, Action: core.ActionDeploy})
	if err != nil {
		t.Fatal(err)
	}
	completeConfigScopeAPITask(t, ctx, db, task)
	alice.call("GET", "/traffic-policies?view=page", nil, http.StatusOK, &page)
	if len(page.Policies) != 1 || !page.Policies[0].IsCurrentUser || page.Policies[0].OwnerID != alice.userID || !page.Policies[0].DeploymentConfirmed {
		t.Fatalf("traffic-only account lost ownership metadata: %+v", page.Policies)
	}
	alice.call("GET", "/traffic-policies", nil, http.StatusOK, &legacy)
	if len(legacy) != 1 || legacy[0].AgentID != own.ID {
		t.Fatalf("legacy traffic response: %+v", legacy)
	}
	at := time.Now().UTC().Truncate(time.Second)
	start, end, err := core.TrafficPeriodAt(legacy[0].CycleAnchor, legacy[0].Cycle, at)
	if err != nil {
		t.Fatal(err)
	}
	usage := core.PortTrafficUsage{PolicyID: legacy[0].ID, ResetGeneration: legacy[0].ResetGeneration, PeriodStart: start, PeriodEnd: end,
		ReceivedBytes: 100, SentBytes: 70, UsedBytes: 170, EnforcementAvailable: true}
	if err := db.UpdatePortTrafficUsage(ctx, own.ID, []core.PortTrafficUsage{usage}, at); err != nil {
		t.Fatal(err)
	}
	key, _ := testCreateBusinessKey(t, admin, []core.Permission{core.PermissionTrafficRead})
	denied, _ := testCreateBusinessKey(t, admin, []core.Permission{core.PermissionAgentsRead})
	var catalog struct {
		Endpoints []string `json:"endpoints"`
	}
	key.call("GET", "/api-key", nil, 200, &catalog)
	if !slices.Contains(catalog.Endpoints, "GET /api/v1/traffic-usage") {
		t.Fatal("traffic.read key missing usage endpoint")
	}
	for _, query := range []string{"view=other", "view=summary&view=dashboard", "agent_id=ag%00t&view=summary", "view=summary&agent_id=%FF", "month=&month=2025-01", "agent_id=&agent_id=a", "policy_id=&policy_id="} {
		for _, client := range []configScopeAPIClient{alice, key} {
			client.call("GET", "/traffic-usage?"+query, nil, 400, nil)
		}
	}
	for _, view := range []string{"summary", "dashboard"} {
		path := "/traffic-usage?view=" + view + "&month=" + at.Format("2006-01") + "&agent_id=" + own.ID + "&policy_id=" + legacy[0].ID
		for _, client := range []configScopeAPIClient{alice, key} {
			var result struct {
				Days []struct {
					Agent string `json:"agent_id"`
					Count int    `json:"policy_count"`
				}
			}
			raw := client.call("GET", path, nil, 200, &result)
			if len(result.Days) != 1 || result.Days[0].Agent != own.ID || result.Days[0].Count != 1 || bytes.Contains(raw, []byte(legacy[0].ID)) || bytes.Contains(raw, []byte("contributions")) {
				t.Fatalf("unexpected usage response: %s", raw)
			}
		}
		var hidden struct{ Days []any }
		bob.call("GET", path, nil, 200, &hidden)
		if hidden.Days == nil || len(hidden.Days) != 0 {
			t.Fatalf("foreign usage response: %+v", hidden)
		}
		denied.call("GET", path, nil, 403, nil)
	}
}

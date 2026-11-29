package api

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
	"github.com/qimaoww/qcontrolhub/internal/trafficwire"
)

func TestWSSBatchedTrafficAndLegacyUpgrade(t *testing.T) {
	db, ctx, _, alice, _ := newConfigScopeAPIFixture(t)
	httpServer := httptest.NewServer(alice.handler)
	defer httpServer.Close()
	features := []string{core.AgentFeaturePortTraffic, core.AgentFeatureIndependentEgress, core.AgentFeatureTrafficBatches}
	agent, key := enrollWSSAgentForUser(t, ctx, alice, db, "large-meter", features)
	var listeners []string
	for i := range core.LegacyTrafficPorts + 1 {
		listeners = append(listeners, fmt.Sprintf("  - {name: p%d, type: http, port: %d}", i, 19000+i))
	}
	owner := store.WithConfigScope(ctx, alice.userID, false)
	c, err := db.SaveAgentConfig(owner, core.Config{AgentID: agent.ID, Engine: core.EngineMihomo, Name: "large", Content: "listeners:\n" + strings.Join(listeners, "\n")}, 0)
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.CreateTask(owner, core.TaskRequest{AgentID: agent.ID, ConfigID: c.ID, Engine: c.Engine, Action: core.ActionDeploy})
	if err != nil {
		t.Fatal(err)
	}
	completeConfigScopeAPITask(t, ctx, db, task)
	conn := dialPolicySocket(t, ctx, httpServer.URL, agent.ID, key, trafficwire.Batched, trafficwire.Legacy)
	defer conn.CloseNow()
	conn.SetReadLimit(core.MaxConfigEnvelopeBytes)
	var hello core.WireMessage
	if err := trafficwire.Read(ctx, conn, true, &hello); err != nil || hello.Type != core.WireHello || len(hello.TrafficPolicies) != len(listeners) {
		t.Fatalf("hello: %d policies, %v", len(hello.TrafficPolicies), err)
	}
	now := time.Now().UTC()
	hb := core.HeartbeatRequest{Features: features}
	for _, p := range hello.TrafficPolicies {
		start, end, err := core.TrafficPeriodAt(p.CycleAnchor, p.Cycle, now)
		if err != nil {
			t.Fatal(err)
		}
		hb.TrafficUsage = append(hb.TrafficUsage, core.PortTrafficUsage{PolicyID: p.ID, ResetGeneration: p.ResetGeneration, PeriodStart: start, PeriodEnd: end, EnforcementAvailable: true, ReceivedBytes: uint64(p.Port), UsedBytes: uint64(p.Port)})
	}
	if err := trafficwire.Write(ctx, conn, core.WireMessage{Type: core.WireHeartbeat, Heartbeat: &hb}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; {
		policies, err := db.AgentPortTrafficPolicies(owner, agent.ID)
		if err != nil {
			t.Fatal(err)
		}
		all := len(policies) == len(listeners)
		for _, p := range policies {
			all = all && p.UsedBytes == uint64(p.Port)
		}
		if all {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("incomplete stored usage")
		}
		time.Sleep(20 * time.Millisecond)
	}
	conn.CloseNow()
	legacy := dialPolicySocket(t, ctx, httpServer.URL, agent.ID, key, trafficwire.Legacy)
	defer legacy.CloseNow()
	if err := trafficwire.Write(ctx, legacy, core.WireMessage{Type: core.WireHeartbeat, Heartbeat: &core.HeartbeatRequest{Features: features[:2]}}); err != nil {
		t.Fatal(err)
	}
	var notice core.WireMessage
	if err := trafficwire.Read(ctx, legacy, true, &notice); err != nil || notice.Type != core.WireError || notice.Error != core.TrafficUpgradeRequired {
		t.Fatalf("legacy downgrade: %+v %v", notice, err)
	}
}

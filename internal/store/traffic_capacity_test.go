package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestTrafficCapacityAcrossDeployments(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	_, owner := sharedTestUser(t, db, ctx, "capacity-owner")
	agent := allEnginesSharedTestAgent(t, db, owner)
	var listeners []string
	for i := range core.LegacyTrafficPorts {
		listeners = append(listeners, fmt.Sprintf("  - {name: l%d, type: http, port: %d}", i, 18000+i))
	}
	main, err := db.SaveAgentConfig(owner, core.Config{AgentID: agent.ID, Engine: core.EngineMihomo, Name: "full", Content: "listeners:\n" + strings.Join(listeners, "\n") + "\n"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	create := func(c core.Config) (core.Task, error) {
		return db.CreateTask(owner, core.TaskRequest{AgentID: agent.ID, Engine: c.Engine, Action: core.ActionDeploy, ConfigID: c.ID})
	}
	claim := func(task core.Task) *core.Task {
		t.Helper()
		lease, err := db.ClaimTask(ctx, agent.ID)
		if err != nil || lease == nil || lease.ID != task.ID {
			t.Fatalf("claim %s: %+v %v", task.ID, lease, err)
		}
		return lease
	}
	finish := func(lease *core.Task) {
		t.Helper()
		if err := db.CompleteTask(ctx, agent.ID, lease.ID, core.TaskResultRequest{LeaseID: lease.LeaseID, Success: true}); err != nil {
			t.Fatal(err)
		}
	}
	task, err := create(main)
	if err != nil {
		t.Fatal(err)
	}
	lease := claim(task)
	_, err = db.CreatePortTrafficPolicy(owner, core.PortTrafficPolicyRequest{AgentID: agent.ID, Engine: core.EngineXray, Name: "competing", Port: 21002, Protocol: core.TrafficProtocolTCP, Cycle: core.TrafficCycleMonthly, CycleAnchor: core.UTCDate(time.Now())})
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), core.TrafficUpgradeRequired) {
		t.Fatalf("running deployment lost a reserved slot: %v", err)
	}
	finish(lease)
	// Replacing a listener uses the slot retired by the same deployment.
	main.Content = strings.Replace(main.Content, "port: 18000", "port: 20000", 1)
	main, err = db.SaveAgentConfig(owner, main, main.Version)
	if err != nil {
		t.Fatal(err)
	}
	task, err = create(main)
	if err != nil {
		t.Fatal(err)
	}
	finish(claim(task))
	other, err := db.SaveAgentConfig(owner, core.Config{AgentID: agent.ID, Engine: core.EngineXray, Name: "additional", Content: sharedEngineConfigs()[1].Content}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = create(other); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), core.TrafficUpgradeRequired) {
		t.Fatalf("legacy deployment: %v", err)
	}
	setFeature := func(enabled bool) {
		t.Helper()
		f := agent.Features
		if enabled {
			f = append(f, core.AgentFeatureTrafficBatches)
		}
		if err := db.Heartbeat(ctx, agent.ID, core.HeartbeatRequest{Features: f, Runtime: agent.Runtime}); err != nil {
			t.Fatal(err)
		}
	}
	setFeature(true)
	task, err = create(other)
	if err != nil {
		t.Fatal(err)
	}
	setFeature(false)
	if got, err := db.ClaimTask(ctx, agent.ID); err != nil || got != nil {
		t.Fatalf("downgraded dispatch: %+v %v", got, err)
	}
	failed, err := db.GetTask(owner, task.ID)
	if err != nil || failed.Status != core.TaskFailed || !strings.Contains(failed.Error, core.TrafficUpgradeRequired) {
		t.Fatalf("missing upgrade result: %+v %v", failed, err)
	}
	setFeature(true)
	task, err = create(other)
	if err != nil {
		t.Fatal(err)
	}
	finish(claim(task))
	policies, err := db.AgentPortTrafficPolicies(ctx, agent.ID)
	if err != nil || len(policies) != core.LegacyTrafficPorts+1 {
		t.Fatalf("policies: %d %v", len(policies), err)
	}
	now := time.Now().UTC()
	var samples []core.PortTrafficUsage
	for _, p := range policies {
		start, end, err := core.TrafficPeriodAt(p.CycleAnchor, p.Cycle, now)
		if err != nil {
			t.Fatal(err)
		}
		samples = append(samples, core.PortTrafficUsage{PolicyID: p.ID, ResetGeneration: p.ResetGeneration, ReceivedBytes: 7, UsedBytes: 7, PeriodStart: start, PeriodEnd: end, EnforcementAvailable: true})
	}
	if err = db.UpdatePortTrafficUsage(ctx, agent.ID, samples, now); err != nil {
		t.Fatal(err)
	}
	policies, err = db.AgentPortTrafficPolicies(ctx, agent.ID)
	if err != nil || len(policies) != len(samples) {
		t.Fatalf("reported policies: %d %v", len(policies), err)
	}
	for _, p := range policies {
		if p.UsedBytes != 7 {
			t.Fatalf("missing usage on %d", p.Port)
		}
	}
}

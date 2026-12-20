package api

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

func TestForwardTargetsAcrossWorkspaces(t *testing.T) {
	db, ctx, admin, alice, bob := newConfigScopeAPIFixture(t)
	base := func(node core.Agent, engine core.Engine) string {
		return "/agents/" + node.ID + "/configs/" + string(engine)
	}
	var nodes []core.Agent
	engines := []core.Engine{core.EngineMihomo, core.EngineSingBox, core.EngineXray}
	for i, engine := range engines {
		node, _ := ownedConfigScopeAPIAgent(t, ctx, db, alice, fmt.Sprintf("node-%d", i), engine)
		if err := db.Heartbeat(ctx, node.ID, core.HeartbeatRequest{Features: node.Features, Runtime: map[core.Engine]core.RuntimeState{engine: {Installed: true}}}); err != nil {
			t.Fatal(err)
		}
		if err := db.SetAgentClientAddress(ctx, node.ID, fmt.Sprintf("hop%d.example.test", i)); err != nil {
			t.Fatal(err)
		}
		nodes = append(nodes, node)
	}
	grantConfigScopeAPIAgent(t, ctx, db, nodes[0], bob, 0)
	key, _ := testCreateBusinessKey(t, alice, []core.Permission{core.PermissionAgentConfigRead, core.PermissionAgentConfigWrite, core.PermissionTasksExecute})
	var options []forwardOption
	var forward serverconfig.Input
	for i, engine := range engines {
		protocol := serverconfig.ProtocolPortForward
		if i == 0 {
			protocol = serverconfig.ProtocolSS2022
		}
		preset, _ := serverconfig.FindProtocol(engine, protocol)
		plan, err := serverconfig.NewPlan(preset)
		if err != nil {
			t.Fatal(err)
		}
		plan.Tag, plan.Port = "same", 24001+i
		if i == 0 {
			plan.ClientPort = 443
		} else {
			var found bool
			for _, option := range options {
				if option.Target.AgentID == nodes[i-1].ID {
					plan.ForwardTarget = &option.Target
					plan.TargetAddress, plan.TargetPort, plan.Network = option.Address, option.Port, "tcp"
					found = true
				}
			}
			if !found {
				t.Fatal("previous hop not found")
			}
		}
		path := base(nodes[i], engine)
		body := map[string]any{"operation": "add", "intent": "deploy", "input": plan, "expected_version": 0}
		var saved configMutationResult
		if i == 0 {
			for _, version := range []any{nil, -1} {
				body["expected_version"] = version
				alice.call("POST", path+"/server-inbounds", body, 400, nil)
			}
			delete(body, "expected_version")
		}
		if i == 2 {
			forward = plan
			writeOnly, _ := testCreateBusinessKey(t, alice, []core.Permission{core.PermissionAgentConfigWrite, core.PermissionTasksExecute})
			writeOnly.call("GET", "/port-forward-targets", nil, 403, nil)
			writeOnly.call("POST", path+"/server-inbounds", body, 403, nil)
			plan.TargetPort++
			body["input"] = plan
			alice.call("POST", path+"/server-inbounds", body, 409, nil)
			plan = forward
			bad := *plan.ForwardTarget
			bad.InstanceID = "foreign"
			plan.ForwardTarget = &bad
			plan.TargetAddress = strings.ToUpper(plan.TargetAddress) + "."
			body["input"] = plan
			alice.call("POST", path+"/server-inbounds", body, 409, nil)
			plan = forward
			plan.Network = "udp"
			body["input"] = plan
			alice.call("POST", path+"/server-inbounds", body, 400, nil)
			plan = forward
			body["input"] = plan
		}
		client := alice
		if i > 0 {
			client = key
		}
		client.call("POST", path+"/server-inbounds", body, 200, &saved)
		completeConfigScopeAPITask(t, ctx, db, saved.Task)
		if i == 0 {
			alice.call("POST", path+"/server-inbounds", body, 409, nil)
		}
		if i > 0 {
			var workspace agentConfigWorkspaceResource
			alice.call("GET", path+"/workspace", nil, 200, &workspace)
			parsed := workspace.Inbounds[0]
			if parsed.ForwardTarget == nil || *parsed.ForwardTarget != *plan.ForwardTarget || parsed.TargetAddress != fmt.Sprintf("hop%d.example.test", i-1) || parsed.TargetPort != []int{0, 443, 24002}[i] || strings.Contains(workspace.Config.Content, "forward_target") {
				t.Fatalf("wrong next hop: %s:%d, %+v", parsed.TargetAddress, parsed.TargetPort, parsed.ForwardTarget)
			}
		}
		response := key.call("GET", "/port-forward-targets", nil, 200, &options)
		if len(options) != i+1 || strings.Contains(string(response), "credential") || plan.Credential != "" && strings.Contains(string(response), plan.Credential) {
			t.Fatalf("unexpected target response, count=%d", len(options))
		}
	}
	var others []forwardOption
	for _, client := range []configScopeAPIClient{admin, bob} {
		client.call("GET", "/port-forward-targets", nil, 200, &others)
		if len(others) != 0 {
			t.Fatal("another workspace's listeners exposed")
		}
	}
	for _, option := range options {
		if option.Target.AgentID == nodes[2].ID {
			forward.ForwardTarget, forward.TargetAddress, forward.TargetPort = &option.Target, option.Address, option.Port
		}
	}
	forward.Port = 24001
	body := map[string]any{"operation": "modify", "original_tag": "same", "intent": "deploy", "input": forward, "expected_version": 1}
	path := base(nodes[0], engines[0])
	alice.call("POST", path+"/server-inbounds", body, 400, nil)
	manual := forward
	manual.ForwardTarget = nil
	manual.TargetAddress = "HOP2.EXAMPLE.TEST."
	body["input"] = manual
	alice.call("POST", path+"/server-inbounds", body, 400, nil)
	manual.Listen, manual.Port, manual.TargetPort = "0.0.0.0", 25003, 25003
	for _, address := range []string{"hop0.example.test", "127.0.0.1", "LOCALHOST."} {
		manual.TargetAddress = address
		body["input"] = manual
		alice.call("POST", path+"/server-inbounds", body, 400, nil)
	}
	body["input"] = forward
	var workspace agentConfigWorkspaceResource
	alice.call("GET", path+"/workspace", nil, 200, &workspace)
	if workspace.Config.Version != 1 {
		t.Fatal("cycle changed source")
	}
	// An upstream edit must also reject a stale address deeper in the chain.
	if err := db.SetAgentClientAddress(ctx, nodes[0].ID, "changed.example.test"); err != nil {
		t.Fatal(err)
	}
	forward.Tag, forward.Port = "another-relay", 25002
	delete(body, "original_tag")
	body["operation"], body["input"] = "add", forward
	alice.call("POST", path+"/server-inbounds", body, 409, nil)
	if err := db.SetAgentClientAddress(ctx, nodes[0].ID, "hop0.example.test"); err != nil {
		t.Fatal(err)
	}
	var local configMutationResult
	alice.call("POST", path+"/server-inbounds", body, 200, &local)
	completeConfigScopeAPITask(t, ctx, db, local.Task)
	body["expected_version"] = 0
	bob.call("POST", path+"/server-inbounds", body, 409, nil)
	forward.ForwardTarget, forward.TargetAddress, forward.TargetPort, forward.Port = nil, "example.test", 443, 25001
	body["input"] = forward
	var shared configMutationResult
	bob.call("POST", path+"/server-inbounds", body, 200, &shared)
	completeConfigScopeAPITask(t, ctx, db, shared.Task)
	bob.call("GET", "/port-forward-targets", nil, 200, &others)
	if len(others) != 1 || others[0].Target.InstanceID == "" || others[0].Target.InstanceID != shared.Task.SharedTrafficID {
		t.Fatal("shared target identity missing")
	}

	ownerCtx := store.WithConfigScope(ctx, alice.userID, false)
	middle, err := db.AgentConfig(ownerCtx, nodes[1].ID, engines[1])
	if err != nil {
		t.Fatal(err)
	}
	queued, err := db.CreateTask(ownerCtx, core.TaskRequest{AgentID: nodes[0].ID, Engine: engines[0], ConfigID: local.Config.ID, Action: core.ActionDeploy})
	if err != nil || queued.Reused {
		t.Fatalf("queue deployment before disabling the downstream: %v", err)
	}
	disabled := serverconfig.ManagedState{Disabled: []serverconfig.ManagedResource{{Section: "inbounds", Tag: "same"}}}
	_, disableTask, err := db.SaveAgentConfigManagement(ownerCtx, middle, middle.Version, disabled, core.ActionValidate)
	if err != nil {
		t.Fatal(err)
	}
	completeConfigScopeAPITask(t, ctx, db, disableTask)
	if task, err := db.ClaimTask(ctx, nodes[0].ID); err != nil || task != nil {
		t.Fatalf("queued task dispatched with disabled target: %v %v", task, err)
	}
	var failed core.Task
	alice.call("GET", "/tasks/"+queued.ID, nil, 200, &failed)
	if failed.Status != core.TaskFailed {
		t.Fatalf("stale deployment remained %s", failed.Status)
	}
	_, err = db.CreateTask(ownerCtx, core.TaskRequest{AgentID: nodes[0].ID, Engine: engines[0], ConfigID: local.Config.ID, Action: core.ActionDeploy})
	if !errors.Is(err, store.ErrConflict) {
		t.Fatalf("re-deployment accepted disabled downstream listener: %v", err)
	}
	// An edit to a disabled source should still validate a newly selected
	// target, even though the listener will not enter the runtime snapshot.
	middlePath := base(nodes[1], engines[1])
	var inactive agentConfigWorkspaceResource
	alice.call("GET", middlePath+"/workspace", nil, 200, &inactive)
	change := inactive.Inbounds[0]
	if change.ForwardTarget == nil {
		t.Fatal("disabled listener lost its saved target")
	}
	change.ForwardTarget.ConfigID = "missing"
	edit := map[string]any{"operation": "modify", "original_tag": "same", "intent": "validate", "input": change, "expected_version": inactive.Config.Version}
	alice.call("POST", middlePath+"/server-inbounds", edit, 409, nil)
	var after agentConfigWorkspaceResource
	alice.call("GET", middlePath+"/workspace", nil, 200, &after)
	if after.Config.Version != inactive.Config.Version {
		t.Fatal("rejected edit changed disabled source")
	}
	var active []forwardOption
	alice.call("GET", "/port-forward-targets", nil, 200, &active)
	for _, option := range active {
		if option.Target.ConfigID == middle.ID || option.Next != nil && option.Next.ConfigID == middle.ID {
			t.Fatal("picker exposed an inactive listener")
		}
	}
	// Revocation must remove both halves of the combined picker and make
	// the old scoped identity unusable, even with an unchanged revision.
	var before forwardEditor
	bob.call("GET", "/port-forward-instances?view=editor", nil, 200, &before)
	if len(before.Targets) != 1 || before.Targets[0].Target.InstanceID != shared.Task.SharedTrafficID {
		t.Fatal("missing shared editor target")
	}
	access, err := db.UserAgentAccess(ctx, bob.userID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetUserAgentAccess(ctx, bob.userID, core.AgentAccessRequest{Isolated: true, Revision: access.Revision}); err != nil {
		t.Fatal(err)
	}
	var afterRevoke forwardEditor
	bob.call("GET", "/port-forward-instances?view=editor", nil, 200, &afterRevoke)
	if len(afterRevoke.Targets) != 0 || len(afterRevoke.Instances) != 0 {
		t.Fatal("revoked instance remained in editor")
	}
	stale := before.Targets[0]
	_, _, err = db.PreviewForwardTargets(store.WithConfigScope(ctx, bob.userID, false), []store.ForwardWrite{{
		Config: core.Config{AgentID: "entry", Engine: core.EngineMihomo},
		Input:  serverconfig.Input{Protocol: serverconfig.ProtocolPortForward, Tag: "entry", Port: 21000, Network: "tcp", ForwardTarget: &stale.Target, TargetAddress: stale.Address, TargetPort: stale.Port},
	}})
	if !errors.Is(err, store.ErrConflict) {
		t.Fatalf("revoked explicit reference: %v", err)
	}

}

package api

import (
	"fmt"
	"strings"
	"testing"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
)

func TestForwardChainHasNoDepthCutoff(t *testing.T) {
	const depth = 10000
	hops := make([]forwardHop, depth)
	for i := range hops {
		id := fmt.Sprint(i)
		target := serverconfig.ForwardTarget{AgentID: id, ConfigID: id, Tag: "same", Port: 8080, Protocol: serverconfig.ProtocolPortForward}
		hops[i] = forwardHop{option: forwardOption{Target: target, Address: "relay.example.test", Port: 8080, Network: "tcp"}, version: 1}
		if i > 0 {
			hops[i-1].next = &hops[i].option.Target
			hops[i-1].nextAddress, hops[i-1].nextPort = hops[i].option.Address, hops[i].option.Port
		}
	}
	input := serverconfig.Input{ForwardTarget: &hops[0].option.Target, TargetAddress: "relay.example.test", TargetPort: 8080, Network: "tcp"}
	check := func() (map[string]int, error) {
		return resolveForwardTarget(hops, "source", core.EngineMihomo, "", &input)
	}
	if versions, err := check(); err != nil || len(versions) != depth {
		t.Fatalf("resolved %d hops: %v", len(versions), err)
	}
	hops[depth-1].next = &hops[depth/2].option.Target
	if _, err := check(); err == nil || !strings.Contains(err.Error(), "循环") {
		t.Fatalf("indirect cycle accepted: %v", err)
	}
}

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
}

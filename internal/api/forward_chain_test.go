package api

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

func TestForwardChainDeployAndResume(t *testing.T) {
	db, ctx, admin, alice, bob := newConfigScopeAPIFixture(t)
	var nodes []forwardNode
	for i, engine := range []core.Engine{core.EngineXray, core.EngineSingBox, core.EngineMihomo, core.EngineXray} {
		owner := alice
		if i == 1 {
			owner = bob
		}
		agent, _ := ownedConfigScopeAPIAgent(t, ctx, db, owner, fmt.Sprintf("relay-%d", i), engine)
		if i == 1 {
			grantConfigScopeAPIAgent(t, ctx, db, agent, alice, 0)
		}
		if err := db.Heartbeat(ctx, agent.ID, core.HeartbeatRequest{Features: agent.Features, Runtime: map[core.Engine]core.RuntimeState{engine: {Installed: true}}}); err != nil {
			t.Fatal(err)
		}
		if err := db.SetAgentClientAddress(ctx, agent.ID, fmt.Sprintf("hop%d.example.test", i)); err != nil {
			t.Fatal(err)
		}
		nodes = append(nodes, forwardNode{AgentID: agent.ID, Engine: engine, Tag: "flight", Listen: "0.0.0.0", Port: 21001 + i})
	}
	var instances []forwardInstance
	alice.call("GET", "/port-forward-instances", nil, 200, &instances)
	for _, instance := range instances {
		if instance.AgentID == nodes[1].AgentID {
			nodes[1].InstanceID = instance.InstanceID
		}
	}
	if nodes[1].InstanceID == "" {
		t.Fatal("missing shared instance")
	}
	endpoint := nodes[3]
	preset, _ := serverconfig.FindProtocol(endpoint.Engine, serverconfig.ProtocolVMess)
	plan, err := serverconfig.NewPlan(preset)
	if err != nil {
		t.Fatal(err)
	}
	plan.Tag, plan.Port, plan.ClientPort = "ws", 30443, 443
	plan.TLSEnabled, plan.Transport, plan.TransportPath = false, "websocket", "/ws"
	var terminal configMutationResult
	path := "/agents/" + endpoint.AgentID + "/configs/xray/server-inbounds"
	alice.call("POST", path, map[string]any{"operation": "add", "intent": "deploy", "input": plan}, 200, &terminal)
	completeConfigScopeAPITask(t, ctx, db, terminal.Task)
	var targets []forwardOption
	alice.call("GET", "/port-forward-targets", nil, 200, &targets)
	if len(targets) != 1 || targets[0].Port != 443 {
		t.Fatal("terminal listener missing")
	}
	draft := forwardDraft{Nodes: nodes[:3], Network: "tcp", Target: &targets[0].Target, TargetAddress: targets[0].Address, TargetPort: 443}
	const root = "/port-forward-chains"
	const preview = root + "/preview"
	var proposal forwardPreview
	alice.call("POST", preview, draft, 200, &proposal)
	if len(proposal.Changes) != 3 || proposal.Changes[1].TargetPort != nodes[2].Port || proposal.Changes[2].TargetPort != 443 || len(proposal.References) != 1 {
		t.Fatalf("unexpected plan: %+v", proposal)
	}
	alice.call("GET", "/port-forward-targets", nil, 200, &targets)
	if len(targets) != 1 {
		t.Fatal("preview wrote a configuration")
	}
	invalid := draft
	invalid.Nodes = append([]forwardNode{}, draft.Nodes...)
	invalid.Nodes[1].InstanceID = ""
	var refused struct {
		Retention string `json:"failure_retention"`
	}
	alice.call("POST", preview, invalid, 409, &refused)
	if refused.Retention != "not_required" {
		t.Fatal("read-only preview recorded an execution failure")
	}
	invalid.Nodes[1] = nodes[0]
	alice.call("POST", preview, invalid, 400, nil)
	bob.call("POST", preview, draft, 404, nil)
	readOnly, _ := testCreateBusinessKey(t, alice, []core.Permission{core.PermissionAgentConfigRead})
	readOnly.call("POST", preview, draft, 403, nil)
	for _, client := range []configScopeAPIClient{alice, readOnly} {
		var instances []forwardInstance
		var targets []forwardOption
		client.call("GET", "/port-forward-instances", nil, 200, &instances)
		client.call("GET", "/port-forward-targets", nil, 200, &targets)
		var editor forwardEditor
		client.call("GET", "/port-forward-instances?view=editor", nil, 200, &editor)
		if !reflect.DeepEqual(editor.Instances, instances) || !reflect.DeepEqual(editor.Targets, targets) {
			t.Fatal("editor does not match authorized standalone pickers")
		}
		client.call("GET", "/port-forward-instances?view=editor&view=editor", nil, 400, nil)
	}
	var hidden forwardEditor
	bob.call("GET", "/port-forward-instances?view=editor", nil, 200, &hidden)
	if hidden.Targets == nil || len(hidden.Targets) != 0 {
		t.Fatal("another user's listener exposed")
	}
	submission := forwardSubmission{OperationID: "fwd_0123456789abcdef", PlanID: proposal.PlanID, Draft: draft}
	var chain store.ForwardChain
	alice.call("POST", root, submission, 202, &chain)
	status := root + "/" + submission.OperationID
	for _, other := range []configScopeAPIClient{admin, bob} {
		other.call("GET", status, nil, 404, nil)
	}
	if len(chain.Steps) != 3 || !chain.Steps[0].Blocked || chain.Steps[2].Blocked || chain.Steps[1].InstanceID != nodes[1].InstanceID {
		t.Fatalf("invalid acceptance: %+v", chain)
	}
	original := chain.Steps[2].TaskID
	alice.call("POST", root, submission, 200, &chain)
	if chain.Steps[2].TaskID != original {
		t.Fatal("duplicate submission replaced the task")
	}
	submission.Draft.Network = "udp"
	alice.call("POST", root, submission, 409, nil)
	for _, step := range chain.Steps[:2] {
		alice.call("POST", "/configs/"+step.ConfigID+"/tasks", map[string]any{
			"batch_id": "0123456789abcdef0123456789abcdef", "agent_id": step.AgentID, "action": "deploy",
			"expected_config_version": step.ConfigVersion, "expected_instance_id": step.InstanceID,
		}, 409, nil)
		if task, err := db.ClaimTask(ctx, step.AgentID); err != nil || task != nil {
			t.Fatalf("premature dispatch: %v %v", task, err)
		}
	}
	completeConfigScopeAPITask(t, ctx, db, core.Task{ID: original, AgentID: nodes[2].AgentID})
	failed, err := db.ClaimTask(ctx, nodes[1].AgentID)
	if err != nil || failed == nil || failed.ID != chain.Steps[1].TaskID {
		t.Fatalf("second task: %+v %v", failed, err)
	}
	if err := db.CompleteTask(ctx, failed.AgentID, failed.ID, core.TaskResultRequest{LeaseID: failed.LeaseID, Error: "test failure"}); err != nil {
		t.Fatal(err)
	}
	alice.call("GET", status, nil, 200, &chain)
	if chain.Steps[0].Status != core.TaskCanceled || chain.Steps[1].Status != core.TaskFailed || chain.Steps[2].Status != core.TaskSucceeded {
		t.Fatalf("failure not propagated: %+v", chain)
	}
	blockedIDs := []string{chain.Steps[0].TaskID, failed.ID}
	checkRecovery := func() {
		t.Helper()
		for _, id := range blockedIDs {
			var task core.Task
			alice.call("GET", "/tasks/"+id+"?view=status", nil, 200, &task)
			if !task.ForwardChain || task.ForwardOperationID != submission.OperationID || task.Output != "" {
				t.Fatalf("missing operation for %s", id)
			}
			alice.call("POST", "/tasks/"+id+"/retry", nil, 409, nil)
			alice.call("GET", "/tasks/"+id+"/retry-editor", nil, 409, nil)
			alice.call("POST", "/tasks/"+id+"/edit-retry", map[string]any{"expected_version": 1, "content": "{}"}, 409, nil)
		}
	}
	checkRecovery()
	var selected []core.Task
	alice.call("GET", "/tasks?view=status&task_ids="+blockedIDs[0]+","+blockedIDs[1], nil, 200, &selected)
	if len(selected) != 2 || selected[0].ForwardOperationID != submission.OperationID || selected[1].ForwardOperationID != submission.OperationID {
		t.Fatalf("wrong selected tasks: %+v", selected)
	}
	selected = nil
	admin.call("GET", "/tasks?view=summary&task_ids="+blockedIDs[0], nil, 200, &selected)
	if len(selected) != 1 || selected[0].ForwardOperationID != "" {
		t.Fatal("operation disclosed to a different owner")
	}
	retry := map[string]string{"failed_task_id": failed.ID}
	alice.call("POST", status+"/retry", retry, 202, &chain)
	alice.call("POST", status+"/retry", retry, 409, nil)
	checkRecovery() // superseded failures must not bypass the new gates either
	if chain.Steps[2].TaskID != original || chain.Steps[1].TaskID == failed.ID {
		t.Fatal("retry did not preserve downstream success")
	}
	for i := 1; i >= 0; i-- {
		step := chain.Steps[i]
		completeConfigScopeAPITask(t, ctx, db, core.Task{ID: step.TaskID, AgentID: step.AgentID})
	}
	alice.call("GET", status, nil, 200, &chain)
	for _, step := range chain.Steps {
		if step.Status != core.TaskSucceeded || step.ConfigVersion != 1 {
			t.Fatalf("unexpected final state: %+v", step)
		}
	}
	alice.call("GET", "/port-forward-targets", nil, 200, &targets)
	if len(targets) != 4 {
		t.Fatalf("expected three new listeners and one existing, got %d", len(targets))
	}
	for _, option := range targets {
		for i, node := range nodes[:3] {
			if option.Target.AgentID == node.AgentID && (option.Next == nil || option.Next.AgentID != nodes[i+1].AgentID) {
				t.Fatalf("hop %d skipped its next listener: %+v", i, option)
			}
		}
	}
	var workspace agentConfigWorkspaceResource
	alice.call("GET", "/agents/"+endpoint.AgentID+"/configs/xray/workspace", nil, 200, &workspace)
	if workspace.Config.Version != terminal.Config.Version {
		t.Fatal("referenced endpoint changed")
	}
}

func TestForwardChainRequiresInstalledRelays(t *testing.T) {
	db, ctx, _, alice, _ := newConfigScopeAPIFixture(t)
	entry, _ := ownedConfigScopeAPIAgent(t, ctx, db, alice, "entry")
	relay, _ := ownedConfigScopeAPIAgent(t, ctx, db, alice, "relay")
	if err := db.SetAgentClientAddress(ctx, relay.ID, "relay.example.test"); err != nil {
		t.Fatal(err)
	}
	const root = "/port-forward-chains"
	draft := forwardDraft{Nodes: []forwardNode{
		{AgentID: entry.ID, Engine: core.EngineMihomo, Tag: "entry", Listen: "0.0.0.0", Port: 21001},
		{AgentID: relay.ID, Engine: core.EngineMihomo, Tag: "relay", Listen: "0.0.0.0", Port: 21002},
	}, Network: "tcp", TargetAddress: "target.example.test", TargetPort: 443}
	var preview forwardPreview
	alice.call("POST", root+"/preview", draft, 200, &preview)
	setInstalled := func(installed bool) {
		t.Helper()
		if err := db.Heartbeat(ctx, relay.ID, core.HeartbeatRequest{Features: relay.Features,
			Runtime: map[core.Engine]core.RuntimeState{core.EngineMihomo: {Installed: installed}}}); err != nil {
			t.Fatal(err)
		}
	}
	// The relay still advertises this capability after the binary is removed.
	setInstalled(false)
	var instances []forwardInstance
	alice.call("GET", "/port-forward-instances", nil, 200, &instances)
	var blocked bool
	for _, instance := range instances {
		if instance.AgentID == relay.ID && instance.Engine == core.EngineMihomo {
			blocked = instance.Unavailable != ""
		}
	}
	if !blocked {
		t.Error("missing relay core was selectable")
	}
	alice.call("POST", root+"/preview", draft, 409, nil)
	request := forwardSubmission{Draft: draft, OperationID: "fwd_ffeeddccbbaa0011", PlanID: preview.PlanID}
	alice.call("POST", root, request, 409, nil)
	alice.call("GET", root+"/"+request.OperationID, nil, 404, nil)
	if configs, err := db.ForwardConfigs(ctx); err != nil || len(configs) != 0 {
		t.Fatalf("unexpected saved configurations: %d, %v", len(configs), err)
	}

	setInstalled(true)
	var chain store.ForwardChain
	alice.call("POST", root, request, 202, &chain)
	setInstalled(false)
	if task, err := db.ClaimTask(ctx, relay.ID); err != nil || task != nil {
		t.Fatalf("dispatch after uninstall: %+v %v", task, err)
	}
	status := root + "/" + request.OperationID
	alice.call("GET", status, nil, 200, &chain)
	if chain.Steps[0].Status != core.TaskCanceled || chain.Steps[1].Status != core.TaskFailed {
		t.Fatalf("missing core did not stop the chain: %+v", chain)
	}
	retry := map[string]string{"failed_task_id": chain.Steps[1].TaskID}
	alice.call("POST", status+"/retry", retry, 409, nil)
	setInstalled(true)
	alice.call("POST", status+"/retry", retry, 202, &chain)
	for i := len(chain.Steps) - 1; i >= 0; i-- {
		step := chain.Steps[i]
		completeConfigScopeAPITask(t, ctx, db, core.Task{ID: step.TaskID, AgentID: step.AgentID})
	}
}

func TestForwardChainManualAndStalePreview(t *testing.T) {
	db, ctx, _, alice, _ := newConfigScopeAPIFixture(t)
	var nodes []forwardNode
	for i := range 2 {
		agent, _ := ownedConfigScopeAPIAgent(t, ctx, db, alice, fmt.Sprintf("edge-%d", i), core.EngineXray)
		if err := db.Heartbeat(ctx, agent.ID, core.HeartbeatRequest{Features: agent.Features, Runtime: map[core.Engine]core.RuntimeState{core.EngineXray: {Installed: true}}}); err != nil {
			t.Fatal(err)
		}
		if err := db.SetAgentClientAddress(ctx, agent.ID, fmt.Sprintf("edge%d.example.test", i)); err != nil {
			t.Fatal(err)
		}
		nodes = append(nodes, forwardNode{AgentID: agent.ID, Engine: core.EngineXray, Tag: "relay", Listen: "0.0.0.0", Port: 31001 + i})
	}
	key, _ := testCreateBusinessKey(t, alice, []core.Permission{core.PermissionAgentConfigRead, core.PermissionAgentConfigWrite, core.PermissionTasksExecute, core.PermissionTasksRead})
	const path = "/port-forward-chains"
	draft := forwardDraft{Nodes: nodes, Network: "tcp,udp", TargetAddress: "edge0.example.test", TargetPort: nodes[0].Port}
	key.call("POST", path+"/preview", draft, 400, nil)
	draft.TargetAddress, draft.TargetPort = "localhost", nodes[1].Port
	key.call("POST", path+"/preview", draft, 400, nil)
	draft.TargetAddress, draft.TargetPort = "destination.example.test", 443
	var preview forwardPreview
	key.call("POST", path+"/preview", draft, 200, &preview)
	request := forwardSubmission{Draft: draft, OperationID: "fwd_aabbccddeeff0011", PlanID: preview.PlanID}
	if err := db.SetAgentClientAddress(ctx, nodes[1].AgentID, "changed.example.test"); err != nil {
		t.Fatal(err)
	}
	key.call("POST", path, request, 409, nil)
	key.call("GET", path+"/"+request.OperationID, nil, 404, nil)
	key.call("POST", path+"/preview", draft, 200, &preview)
	request.PlanID = preview.PlanID
	var chain store.ForwardChain
	key.call("POST", path, request, 202, &chain)
	key.call("GET", path+"/"+request.OperationID, nil, 200, &chain)
	if len(chain.Steps) != 2 {
		t.Fatal("missing tasks")
	}
	// A late edit of the waiting entry must not be overwritten by dispatch.
	draft.Nodes[0].ExpectedVersion = 1
	draft.Nodes = draft.Nodes[:1]
	draft.Nodes[0].Tag = "other"
	key.call("POST", path+"/preview", draft, 409, nil)
	draft.Nodes[0].Port++
	key.call("POST", path+"/preview", draft, 200, &preview)
	entry := "/agents/" + nodes[0].AgentID + "/configs/xray"
	var workspace agentConfigWorkspaceResource
	alice.call("GET", entry+"/workspace", nil, 200, &workspace)
	if workspace.Inbounds[0].TargetAddress != "changed.example.test" {
		t.Fatal("wrong relay address")
	}
	workspace.Config.Description = "newer revision"
	alice.call("PUT", entry, workspace.Config, 200, nil)
	completeConfigScopeAPITask(t, ctx, db, core.Task{ID: chain.Steps[1].TaskID, AgentID: nodes[1].AgentID})
	if task, err := db.ClaimTask(ctx, nodes[0].AgentID); err != nil || task != nil {
		t.Fatalf("stale task dispatched: %+v %v", task, err)
	}
	key.call("GET", path+"/"+request.OperationID, nil, 200, &chain)
	if chain.Steps[0].Status != core.TaskFailed {
		t.Fatal("stale task was not failed")
	}
	key.call("POST", path+"/"+request.OperationID+"/retry", map[string]string{"failed_task_id": chain.Steps[0].TaskID}, 409, nil)
}

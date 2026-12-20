package api

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

func TestSubmissionReceiptsEffectiveKeyRoutes(t *testing.T) {
	for path, permission := range map[string]core.Permission{
		"GET /api/v1/certificate-operations/{id}": core.PermissionCertificatesRead,
		"GET /api/v1/task-batches/{id}":           core.PermissionTasksRead,
	} {
		read := apiKeyRouteList(core.APIKeyReadOnly, []core.Permission{permission})
		writeOnly := apiKeyRouteList(core.APIKeyReadWrite, []core.Permission{core.PermissionCertificatesManage, core.PermissionTasksExecute})
		if !slices.Contains(read, path) || slices.Contains(writeOnly, path) {
			t.Fatalf("incorrect effective read permission: %s", path)
		}
	}
}

func TestCertificateOperationScopeAndReplay(t *testing.T) {
	_, _, admin, alice, bob := newConfigScopeAPIFixture(t)
	id := strings.Repeat("a", 32)
	payload := map[string]any{"name": "receipt", "source": "self-signed", "domains": []string{"receipt.example.test"}, "key_type": "ecdsa256", "days": 30, "operation_id": id}
	lookup := "/certificate-operations/" + id
	var cert, prior core.Certificate
	alice.call("POST", "/certificates", payload, 201, &cert)
	alice.call("POST", "/certificates", payload, 200, &prior)
	if cert.ID == "" || prior.ID != cert.ID || prior.Version != 1 || prior.Fingerprint != cert.Fingerprint {
		t.Fatal("repeated creation changed certificate")
	}
	var receipt store.CertificateOperation
	raw := alice.call("GET", lookup, nil, 200, &receipt)
	if receipt.OperationID != id || receipt.CertificateID != cert.ID || receipt.Status != "issued" || bytes.Contains(raw, []byte("key")) || bytes.Contains(raw, []byte("receipt.example.test")) {
		t.Fatal("unexpected receipt data")
	}
	payload["days"] = 45
	alice.call("POST", "/certificates", payload, 409, nil)
	alice.call("POST", "/certificates/"+cert.ID+"/grants", map[string]string{"username": "bob"}, 204, nil)
	bob.call("GET", lookup, nil, 404, nil)
	admin.call("GET", lookup, nil, 404, nil)
	key, created := testCreateBusinessKey(t, alice, []core.Permission{core.PermissionCertificatesManage, core.PermissionCertificatesRead})
	key.call("GET", lookup, nil, 404, nil)
	key.call("POST", "/certificates", payload, 201, &prior)
	key.call("GET", lookup, nil, 200, &receipt)
	if receipt.CertificateID == cert.ID || receipt.CertificateID != prior.ID {
		t.Fatal("key inherited browser submission")
	}
	alice.call("DELETE", "/settings/api-keys/"+created.Key.ID, nil, 200, nil)
	key.call("GET", lookup, nil, 401, nil)
	key.call("POST", "/certificates", payload, 401, nil)
	writeOnly, _ := testCreateBusinessKey(t, alice, []core.Permission{core.PermissionCertificatesManage})
	writeOnly.call("POST", "/certificates", payload, 201, nil)
	writeOnly.call("GET", lookup, nil, 403, nil)
	writeOnly.call("POST", "/certificates", payload, 403, nil)
}

func TestConfigBatchIndependentTargetsAndSharedRevocation(t *testing.T) {
	db, ctx, admin, alice, bob := newConfigScopeAPIFixture(t)
	batch := strings.Repeat("b", 32)
	lookup := "/task-batches/" + batch
	key, _ := testCreateBusinessKey(t, alice, []core.Permission{core.PermissionConfigsRead, core.PermissionTasksRead, core.PermissionTasksExecute, core.PermissionAgentConfigWrite})
	var firstID string
	for index, port := range []int{21401, 21402} {
		agent := enrollConfigScopeAPIAgent(t, ctx, db)
		grantConfigScopeAPIAgent(t, ctx, db, agent, alice, port)
		access, err := db.UserAgentAccess(ctx, alice.userID)
		if err != nil {
			t.Fatal(err)
		}
		var share string
		for _, grant := range access.Shares {
			if grant.AgentID == agent.ID {
				share = grant.ID
			}
		}
		if share == "" {
			t.Fatal("missing allocation")
		}
		var config core.Config
		alice.call("PUT", "/agents/"+agent.ID+"/configs/mihomo", configScopeAPIConfig(t, port), 200, &config)
		path := "/configs/" + config.ID + "/tasks"
		input := map[string]any{"action": "deploy", "batch_id": batch, "agent_id": agent.ID, "expected_config_version": config.Version, "expected_instance_id": ""}
		key.call("POST", path, input, 409, nil)
		input["expected_instance_id"] = share
		var task, prior core.Task
		key.call("POST", path, input, 201, &task)
		if task.ID == "" || !task.SharedInstance || task.SharedTrafficID != share || task.ConfigVersion != config.Version {
			t.Fatal("wrong target allocation")
		}
		if index == 0 {
			firstID = task.ID
		}
		if index == 1 {
			completeConfigScopeAPITask(t, ctx, db, task)
		} else {
			claim, err := db.ClaimTask(ctx, agent.ID)
			if err != nil || claim == nil || claim.ID != task.ID {
				t.Fatalf("claim: %v", err)
			}
			if err = db.CompleteTask(ctx, agent.ID, task.ID, core.TaskResultRequest{LeaseID: claim.LeaseID, Error: "fixture failure"}); err != nil {
				t.Fatal(err)
			}
		}
		key.call("POST", path, input, 200, &prior)
		if prior.ID != task.ID || !prior.Reused {
			t.Fatal("terminal replay created a task")
		}
		input["action"] = "validate"
		key.call("POST", path, input, 409, nil)
		var items []store.TaskBatchItem
		key.call("GET", lookup+"?agent_id="+agent.ID, nil, 200, &items)
		if len(items) != 1 || items[0].TaskID != task.ID || items[0].ConfigID != config.ID || items[0].CurrentVersion != config.Version || items[0].InstanceID != share {
			t.Fatalf("unexpected item: %v", items)
		}
		if index == 1 {
			if items[0].Applied == nil || !*items[0].Applied {
				t.Fatalf("deployment not confirmed: %v", items)
			}
			draft := configScopeAPIConfig(t, port)
			draft.Version = config.Version
			alice.call("PUT", "/agents/"+agent.ID+"/configs/mihomo", draft, 200, nil)
			key.call("GET", lookup+"?agent_id="+agent.ID, nil, 200, &items)
			if len(items) != 1 || items[0].CurrentVersion != config.Version+1 || items[0].ConfigVersion != config.Version || items[0].Applied == nil || !*items[0].Applied {
				t.Fatalf("new draft replaced applied revision: %v", items)
			}
			input["action"] = "deploy"
			key.call("POST", path, input, 200, &prior)
			if prior.ID != task.ID {
				t.Fatal("replay deployed a new revision")
			}
			input["batch_id"] = strings.Repeat("f", 32)
			key.call("POST", path, input, 409, nil)
			// Lifecycle tasks select the deployed revision on the server.
			stop := map[string]any{"action": "stop", "engine": "mihomo", "agent_id": agent.ID, "expected_instance_id": share, "batch_id": strings.Repeat("e", 32)}
			var stopped, replayed core.Task
			alice.call("POST", "/tasks", stop, 201, &stopped)
			completeConfigScopeAPITask(t, ctx, db, stopped)
			alice.call("POST", "/tasks", stop, 200, &replayed)
			if replayed.ID != stopped.ID || replayed.SharedTrafficID != share || replayed.ConfigVersion != config.Version {
				t.Fatal("shared service replay followed the new draft")
			}
		}
	}
	var items []store.TaskBatchItem
	key.call("GET", lookup, nil, 200, &items)
	if len(items) != 2 {
		t.Fatalf("lost independent result: %v", items)
	}
	for _, item := range items {
		if item.TaskID == firstID && (item.Status != "failed" || item.Applied != nil) {
			t.Fatal("failed target was treated as applied")
		}
	}
	for _, client := range []configScopeAPIClient{admin, alice, bob} {
		client.call("GET", lookup, nil, 200, &items)
		if len(items) != 0 {
			t.Fatal("batch escaped original key")
		}
	}
	access, err := db.UserAgentAccess(ctx, alice.userID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetUserAgentAccess(ctx, alice.userID, core.AgentAccessRequest{Isolated: true, Revision: access.Revision}); err != nil {
		t.Fatal(err)
	}
	key.call("GET", lookup, nil, 200, &items)
	if len(items) != 0 {
		t.Fatal("revoked allocations retained batch access")
	}
	alice.call("GET", "/task-batches/latest-node", nil, 200, &items)
	if len(items) != 0 {
		t.Fatal("revoked allocation retained lifecycle receipts")
	}
}

package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

func TestCoreLogConditionalReadRechecksOwnership(t *testing.T) {
	db, ctx, _, alice, bob := newConfigScopeAPIFixture(t)
	agent, _ := ownedConfigScopeAPIAgent(t, ctx, db, alice, "conditional-owner")
	grantConfigScopeAPIAgent(t, ctx, db, agent, bob, 21001)
	if err := db.StoreCoreLogs(ctx, agent.ID, core.CoreLogBatch{ID: "log_abcdefabcdef1234", Entries: []core.CoreLogEntry{
		{Engine: core.EngineMihomo, Level: "warning", Message: "owner-only diagnostic"},
	}}); err != nil {
		t.Fatal(err)
	}
	fetch := func(client configScopeAPIClient, query, tag string, status int) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/api/v1/core-logs"+query, nil)
		request.AddCookie(client.cookie)
		request.Header.Set("If-None-Match", tag)
		response := httptest.NewRecorder()
		client.handler.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("%s: status=%d, body=%s", query, response.Code, response.Body.String())
		}
		if response.Code == http.StatusOK {
			// Existing clients must keep matching the exact pre-optimization
			// validator, including query, credential scope and trailing newline.
			old := sha256.Sum256(append([]byte(request.URL.RawQuery+"\x00"+request.Header.Get("Authorization")+request.Header.Get("Cookie")+"\x00"), response.Body.Bytes()...))
			if response.Header().Get("ETag") != `W/"`+hex.EncodeToString(old[:])+`"` {
				t.Fatal("response validator changed")
			}
		}
		return response
	}
	query := "?agent_id=" + agent.ID
	tag := fetch(alice, query, "", http.StatusOK).Header().Get("ETag")
	fetch(alice, query, tag, http.StatusNotModified)
	if got := fetch(alice, query, tag, http.StatusNotModified); got.Header().Get("ETag") != tag || got.Body.Len() != 0 {
		t.Fatal("warm validator did not preserve the exact 304 response")
	}
	fetch(alice, query+"&limit=1", tag, http.StatusOK)
	fetch(bob, query, tag, http.StatusNotFound)
	// Aggregate reads must also evaluate ownership before comparing the tag.
	fetch(bob, "", tag, http.StatusOK)
	alice.call(http.MethodDelete, "/agents/"+agent.ID, nil, http.StatusNoContent, nil)
	fetch(alice, query, tag, http.StatusNotFound)
}

func TestLogValidatorScopeCollisionAndRestart(t *testing.T) {
	var validators coreLogValidators
	scope := sha256.Sum256([]byte("session"))
	other := scope
	other[1]++ // Same bounded slot; never reuse another session's proof.
	const tag = `W/"example"`
	if _, ok := validators.lookup(tag, scope); ok {
		t.Fatal("a cold process must use the full validator")
	}
	validators.remember(coreLogValidator{scope: scope, tag: tag})
	if got, ok := validators.lookup(`"example"`, scope); !ok || got.tag != tag {
		t.Fatal("weak tag not matched")
	}
	if _, ok := validators.lookup(tag, other); ok {
		t.Fatal("foreign scope")
	}
	validators.remember(coreLogValidator{scope: other, tag: tag})
	if _, ok := validators.lookup(tag, scope); ok {
		t.Fatal("slot collision did not invalidate the old proof")
	}
	if _, ok := validators.lookup(`"another"`, other); ok {
		t.Fatal("nonmatching validator")
	}
	var restarted coreLogValidators
	if _, ok := restarted.lookup("*", other); ok {
		t.Fatal("after restart wildcard must also authorize a fresh read")
	}
}

func TestCoreLogSharedSessionsAndPrivacy(t *testing.T) {
	db, ctx, admin, alice, bob := newConfigScopeAPIFixture(t)
	host := enrollConfigScopeAPIAgent(t, ctx, db)
	host.Features = append(host.Features, core.AgentFeatureSharedCoreInstances, core.AgentFeatureSharedCorePrepare, core.AgentFeatureCoreLogs, core.AgentFeatureCoreLogStatus, core.AgentFeatureCoreLogInstances)
	if err := db.Heartbeat(ctx, host.ID, core.HeartbeatRequest{Features: host.Features, Runtime: map[core.Engine]core.RuntimeState{core.EngineMihomo: {Installed: true, ServiceStatus: "inactive"}}}); err != nil {
		t.Fatal(err)
	}
	ownA, _ := ownedConfigScopeAPIAgent(t, ctx, db, alice, "private-A")
	ownB, _ := ownedConfigScopeAPIAgent(t, ctx, db, bob, "private-B")
	shareIDs := []string{}
	for i, client := range []configScopeAPIClient{alice, bob} {
		grantConfigScopeAPIAgent(t, ctx, db, host, client, 21001+i)
		var config core.Config
		client.call("PUT", "/agents/"+host.ID+"/configs/mihomo", configScopeAPIConfig(t, 21001+i), http.StatusOK, &config)
		var task core.Task
		client.call("POST", "/tasks", core.TaskRequest{AgentID: host.ID, Engine: config.Engine, ConfigID: config.ID, Action: core.ActionDeploy}, http.StatusCreated, &task)
		claimed, err := db.ClaimTask(ctx, host.ID)
		if err != nil || claimed == nil || !claimed.SharedInstance {
			t.Fatalf("claim %+v %v", claimed, err)
		}
		shareIDs = append(shareIDs, claimed.SharedTrafficID)
		if err := db.CompleteTask(ctx, host.ID, claimed.ID, core.TaskResultRequest{LeaseID: claimed.LeaseID, Success: true, TrafficSettled: true,
			InstanceStatus: &core.SharedInstanceStatus{Engine: claimed.Engine, ShareID: claimed.SharedTrafficID, ConfigID: claimed.ConfigID, ConfigVersion: claimed.ConfigVersion, TaskID: claimed.ID, AppliedTaskID: claimed.ID, Status: "active", ObservedAt: time.Now().UTC()}}); err != nil {
			t.Fatal(err)
		}
	}
	write := func(agent, instance, message string) {
		t.Helper()
		id, _ := core.NewID("log")
		if err := db.StoreCoreLogs(ctx, agent, core.CoreLogBatch{ID: id, Entries: []core.CoreLogEntry{{Engine: core.EngineMihomo, InstanceID: instance, Service: core.CoreLogService(core.EngineMihomo, instance, "systemd"), Level: "warning", Message: message}}}); err != nil {
			t.Fatal(err)
		}
	}
	write(host.ID, "main", "host-main")
	write(host.ID, shareIDs[0], "alice-instance")
	write(host.ID, shareIDs[1], "bob-instance")
	write(ownA.ID, "main", "alice-private")
	write(ownB.ID, "main", "bob-private")
	for _, item := range []struct {
		client configScopeAPIClient
		want   []string
	}{{admin, []string{"host-main", "alice-instance", "bob-instance"}}, {alice, []string{"alice-instance", "alice-private"}}, {bob, []string{"bob-instance", "bob-private"}}} {
		var entries []core.CoreLogEntry
		item.client.call("GET", "/core-logs", nil, http.StatusOK, &entries)
		if len(entries) != len(item.want) {
			t.Fatalf("scope entries %+v", entries)
		}
		found := map[string]bool{}
		for _, entry := range entries {
			found[entry.Message] = true
		}
		for _, message := range item.want {
			if !found[message] {
				t.Fatalf("missing %s", message)
			}
		}
	}
	// API Key responses use a separate redaction/serialization path. Verify
	// the same ownership checks there, including another user's shared instance.
	for _, client := range []configScopeAPIClient{admin, alice, bob} {
		var created struct {
			Secret string `json:"secret"`
		}
		client.call("POST", "/settings/api-keys", core.APIKeyInput{Name: "log-isolation", Permissions: []core.Permission{core.PermissionCoreLogsRead}}, http.StatusCreated, &created)
		keyClient := client
		keyClient.token = created.Secret
		var sessionLogs, keyLogs []core.CoreLogEntry
		client.call("GET", "/core-logs", nil, http.StatusOK, &sessionLogs)
		keyClient.call("GET", "/core-logs", nil, http.StatusOK, &keyLogs)
		if len(keyLogs) != len(sessionLogs) {
			t.Fatal("API Key changed the authorized window")
		}
		for i := range sessionLogs {
			if keyLogs[i].ID != sessionLogs[i].ID || keyLogs[i].OwnerID != sessionLogs[i].OwnerID || keyLogs[i].InstanceID != sessionLogs[i].InstanceID {
				t.Fatal("API Key crossed an account or instance boundary")
			}
		}
		var sessionSources, keySources []store.CoreLogSource
		client.call("GET", "/core-log-sources", nil, http.StatusOK, &sessionSources)
		keyClient.call("GET", "/core-log-sources", nil, http.StatusOK, &keySources)
		if len(keySources) != len(sessionSources) {
			t.Fatal("API Key changed the source scope")
		}
		for i, source := range sessionSources {
			if keySources[i].AgentID != source.AgentID || keySources[i].Engine != source.Engine || keySources[i].InstanceID != source.InstanceID || keySources[i].OwnerID != source.OwnerID {
				t.Fatal("API Key crossed a source ownership boundary")
			}
		}
		foreign := ownA.ID
		if client.userID == alice.userID {
			foreign = ownB.ID
		}
		keyClient.call("GET", "/core-logs?agent_id="+foreign, nil, http.StatusNotFound, nil)
		if client.userID != "" {
			foreignShare := shareIDs[0]
			if client.userID == alice.userID {
				foreignShare = shareIDs[1]
			}
			keyClient.call("GET", "/core-logs?agent_id="+host.ID+"&instance_id="+foreignShare, nil, http.StatusNotFound, nil)
		}
	}
	for _, query := range []string{"agent_id=" + ownA.ID, "agent_id=" + ownB.ID} {
		admin.call("GET", "/core-logs?"+query, nil, http.StatusNotFound, nil)
	}
	for _, query := range []string{"agent_id=" + ownB.ID, "agent_id=" + host.ID + "&instance_id=" + shareIDs[1], "user_id=" + bob.userID, "agent_id=" + host.ID + "&instance_id=main"} {
		alice.call("GET", "/core-logs?"+query, nil, http.StatusNotFound, nil)
	}
	var logs []core.CoreLogEntry
	alice.call("GET", "/core-logs?agent_id="+host.ID+"&engine=mihomo&level=warning&q=instance&limit=1", nil, http.StatusOK, &logs)
	if len(logs) != 1 || logs[0].InstanceID != shareIDs[0] {
		t.Fatal("filtered scope leaked")
	}
	alice.call("GET", fmt.Sprintf("/core-logs?agent_id=%s&before=%d&limit=1", host.ID, logs[0].ID), nil, http.StatusOK, &logs)
	if len(logs) != 0 {
		t.Fatal("history leaked another instance")
	}
	if err := db.Heartbeat(ctx, host.ID, core.HeartbeatRequest{Features: host.Features, SharedInstances: []core.SharedInstanceStatus{
		{Engine: core.EngineMihomo, ShareID: shareIDs[0], Status: "active", CoreLogStatus: "failed", CoreLogError: "permission-denied"},
		{Engine: core.EngineMihomo, ShareID: shareIDs[1], Status: "active", CoreLogStatus: "active"},
	}}); err != nil {
		t.Fatal(err)
	}
	var sources []store.CoreLogSource
	alice.call("GET", "/core-log-sources", nil, http.StatusOK, &sources)
	for _, source := range sources {
		if source.AgentID == host.ID && (source.InstanceID != shareIDs[0] || source.Status != "failed") {
			t.Fatalf("shared state leaked %+v", source)
		}
		if source.OwnerID == bob.userID {
			t.Fatal("foreign user exposed")
		}
	}
	bob.call("GET", "/core-log-sources", nil, http.StatusOK, &sources)
	for _, source := range sources {
		if source.AgentID == host.ID && source.Status != "active" {
			t.Fatal("one failure overwrote another source")
		}
	}
	admin.call("GET", "/core-log-sources", nil, http.StatusOK, &sources)
	for _, source := range sources {
		if source.AgentID == ownA.ID || source.AgentID == ownB.ID {
			t.Fatal("admin source privacy")
		}
	}
	// The directory exposes the transport and the last delivered line for both
	// the main runtime snapshot and shared state rows. A non-failed status must
	// drop a stale reason; not-configured passes through unchanged.
	lastLogAt := time.Now().UTC().Add(-90 * time.Second)
	if err := db.Heartbeat(ctx, host.ID, core.HeartbeatRequest{
		Features: host.Features,
		Runtime: map[core.Engine]core.RuntimeState{
			core.EngineMihomo: {Installed: true, ServiceStatus: "active", CoreLogStatus: core.CoreLogStatusNotConfigured, CoreLogError: "config-missing", CoreLogSource: core.CoreLogSourceFile, CoreLogLastAt: &lastLogAt},
			core.EngineXray:   {Installed: true, ServiceStatus: "active", CoreLogStatus: core.CoreLogStatusFailed, CoreLogError: "permission-denied", CoreLogSource: core.CoreLogSourceJournal, CoreLogLastAt: &lastLogAt},
		},
		SharedInstances: []core.SharedInstanceStatus{
			{Engine: core.EngineMihomo, ShareID: shareIDs[0], Status: "active", CoreLogStatus: core.CoreLogStatusNotConfigured, CoreLogError: "config-missing", CoreLogSource: core.CoreLogSourceFile, CoreLogLastAt: &lastLogAt},
			{Engine: core.EngineMihomo, ShareID: shareIDs[1], Status: "active", CoreLogStatus: core.CoreLogStatusActive, CoreLogError: "stale failure text", CoreLogSource: core.CoreLogSourceJournalHost, CoreLogLastAt: &lastLogAt},
		},
	}); err != nil {
		t.Fatal(err)
	}
	findSource := func(sources []store.CoreLogSource, instance string, engine core.Engine) *store.CoreLogSource {
		t.Helper()
		for index := range sources {
			if sources[index].AgentID == host.ID && sources[index].InstanceID == instance && sources[index].Engine == engine {
				return &sources[index]
			}
		}
		t.Fatalf("missing source %s/%s: %+v", instance, engine, sources)
		return nil
	}
	sources = nil
	admin.call("GET", "/core-log-sources", nil, http.StatusOK, &sources)
	main := findSource(sources, "main", core.EngineMihomo)
	if main.Status != core.CoreLogStatusNotConfigured || main.Error != "" || main.Source != core.CoreLogSourceFile || main.LastLogAt == nil {
		t.Fatalf("main not-configured source = %+v", main)
	}
	failed := findSource(sources, "main", core.EngineXray)
	if failed.Status != core.CoreLogStatusFailed || failed.Error != "permission-denied" || failed.Source != core.CoreLogSourceJournal {
		t.Fatalf("main failed source = %+v", failed)
	}
	sources = nil
	alice.call("GET", "/core-log-sources", nil, http.StatusOK, &sources)
	shared := findSource(sources, shareIDs[0], core.EngineMihomo)
	if shared.Status != core.CoreLogStatusNotConfigured || shared.Error != "" || shared.Source != core.CoreLogSourceFile || shared.LastLogAt == nil || shared.LastLogAt.Sub(lastLogAt).Abs() > time.Second {
		t.Fatalf("shared not-configured source = %+v", shared)
	}
	sources = nil
	bob.call("GET", "/core-log-sources", nil, http.StatusOK, &sources)
	shared = findSource(sources, shareIDs[1], core.EngineMihomo)
	if shared.Status != core.CoreLogStatusActive || shared.Error != "" || shared.Source != core.CoreLogSourceJournalHost || shared.LastLogAt == nil {
		t.Fatalf("shared active source = %+v", shared)
	}
	// Conditional refresh uses the same live authorization after grant revocation.
	fetch := func(client configScopeAPIClient, tag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/api/v1/core-logs", nil)
		r.AddCookie(client.cookie)
		r.Header.Set("If-None-Match", tag)
		w := httptest.NewRecorder()
		client.handler.ServeHTTP(w, r)
		return w
	}
	first := fetch(alice, "")
	tag := first.Header().Get("ETag")
	if tag == "" {
		t.Fatal("missing ETag")
	}
	if _, err := db.SetUserAgentAccess(ctx, alice.userID, core.AgentAccessRequest{Isolated: true}); err != nil {
		t.Fatal(err)
	}
	after := fetch(alice, tag)
	if after.Code != http.StatusOK || bytes.Contains(after.Body.Bytes(), []byte("alice-instance")) {
		t.Fatalf("revoked conditional refresh: %d %s", after.Code, after.Body.String())
	}
	admin.call("PUT", "/users/"+bob.userID, map[string]any{"disabled": true}, http.StatusOK, nil)
	if result := fetch(bob, ""); result.Code != http.StatusUnauthorized {
		t.Fatalf("disabled session survived: %d", result.Code)
	}
}

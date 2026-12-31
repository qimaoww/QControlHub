package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/qimaoww/qcontrolhub/internal/authn"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

func TestWebAccessPolicy(t *testing.T) {
	db, ctx, admin, alice, bob := newConfigScopeAPIFixture(t)
	const path = "/settings/web-access"
	var state store.WebAccess
	admin.call("GET", path, nil, 200, &state)
	if state.NodeIPOnly || state.Revision != 1 {
		t.Fatalf("unexpected default: %+v", state)
	}
	enable := store.WebAccess{Revision: 1, NodeIPOnly: true}
	admin.call("PUT", path, enable, 400, nil)
	for _, bad := range []any{map[string]int{"revision": 1}, map[string]any{"revision": 1, "node_ip_only": nil}, store.WebAccess{}} {
		admin.call("PUT", path, bad, 400, nil)
	}
	agent := enrollConfigScopeAPIAgent(t, ctx, db)
	grantConfigScopeAPIAgent(t, ctx, db, agent, bob, 21355)
	key, _ := testCreateBusinessKey(t, admin, []core.Permission{core.PermissionSettingsManage})
	limited, _ := testCreateBusinessKey(t, admin, []core.Permission{core.PermissionSettingsRead})
	userKey, _ := testCreateBusinessKey(t, alice, []core.Permission{core.PermissionSettingsManage})
	for _, user := range []configScopeAPIClient{alice, bob, limited, userKey} {
		user.call("GET", path, nil, 403, nil)
		user.call("PUT", path, enable, 403, nil)
	}
	for _, client := range []configScopeAPIClient{key, limited, userKey} {
		var auth apiKeyAuthorization
		client.call("GET", "/api-key", nil, 200, &auth)
		for _, method := range []string{"GET", "PUT"} {
			if slices.Contains(auth.Endpoints, method+" /api/v1"+path) != (client.token == key.token) {
				t.Fatalf("incorrect %s authorization", method)
			}
		}
	}
	cfg := configScopeFixtureConfig()
	cfg.TrustedProxies, _ = authn.ParseTrustedProxies([]string{"10.5.0.1", "10.5.0.2"})
	server := New(db, cfg).Handler()
	from := func(ip string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.RemoteAddr = ip; server.ServeHTTP(w, r) })
	}
	const peer = "192.168.10.8"
	key.handler = from(peer)
	key.call("PUT", path, enable, 400, nil)
	if err := db.UpdateAgentPeerIPs(ctx, agent.ID, "", peer); err != nil {
		t.Fatal(err)
	}
	key.call("PUT", path, enable, 200, &state)
	if !state.NodeIPOnly || state.Revision != 2 {
		t.Fatalf("enable: %+v", state)
	}
	key.call("PUT", path, enable, 409, nil)
	admin.call("GET", path, nil, 403, nil)
	alice.call("GET", "/settings", nil, 403, nil)
	bob.call("GET", "/agents", nil, 403, nil)
	check := func(method, path, remote string, status int, chain ...string) {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		req.Header["X-Forwarded-For"] = chain
		resp := httptest.NewRecorder()
		from(remote).ServeHTTP(resp, req)
		if resp.Code != status {
			t.Fatalf("%s %s got %d want %d", method, path, resp.Code, status)
		}
	}
	const gate = "/internal/web-access"
	check("GET", gate, "[::ffff:192.168.10.8]:8000", 204)
	check("GET", gate, "10.5.0.1", 204, peer+", 10.5.0.2")
	check("GET", gate, "10.5.0.1", 403, peer, "192.168.10.9")
	check("GET", gate, "10.5.0.1", 403, "bad")
	check("GET", gate, "192.168.10.9", 403, peer)
	check("GET", gate, "10.5.0.1", 403)
	check("GET", "/api/v1/branding", peer, 200)
	check("GET", "/api/v1/settings", peer, 401)
	check("POST", "/api/v1/auth/login", "192.168.10.9", 403)
	check("GET", "/api/v1/auth/session", "192.168.10.9", 403)
	check("GET", "/healthz", "192.168.10.9", 200)
	check("GET", "/readyz", "192.168.10.9", 200)
	check("GET", "/agent/v1/connect", "192.168.10.9", 401)
	check("GET", "/agent/v1/public-ip", "192.168.10.9", 401)
	check("GET", "/agent/v1/binary", "192.168.10.9", 401)
	check("POST", "/agent/v1/tasks/tsk_1/diagnostics", "192.168.10.9", 401)
	check("POST", "/agent/v1/tasks//diagnostics", "192.168.10.9", 403)
	check("POST", "/agent/v1/tasks/tsk_1/extra/diagnostics", "192.168.10.9", 403)
	check("GET", "/api/v1/tasks/tsk_1/diagnostics", "192.168.10.9", 403)
	check("POST", "/agent/v1/enroll", "192.168.10.9", 400)
	check("GET", "/api/v1/agent-installer", "192.168.10.9", 404)
	check("GET", "/api/v1/agent-binary", "192.168.10.9", 404)
	const next = "2001:4860:4860::8888"
	if err := db.UpdateAgentObservedPublicIP(ctx, agent.ID, next); err != nil {
		t.Fatal(err)
	}
	check("GET", gate, peer, 403)
	check("GET", gate, next, 204)
	server = New(db, cfg).Handler()
	check("GET", gate, peer, 403)
	key.handler = from(next)
	key.call("PUT", path, store.WebAccess{Revision: 2}, 200, &state)
	if state.NodeIPOnly || state.Revision != 3 {
		t.Fatalf("disable: %+v", state)
	}
	check("GET", gate, peer, 204)
	key.call("PUT", path, store.WebAccess{NodeIPOnly: true, Revision: 3}, 200, nil)
	if err := db.DeleteAgent(ctx, agent.ID); err != nil {
		t.Fatal(err)
	}
	check("GET", gate, next, 403)
	check("GET", gate, "", 403)
	check("GET", "/agent/v1/connect", next, 401)
}

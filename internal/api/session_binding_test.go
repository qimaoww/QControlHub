package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBrowserReadsStayBoundToTheirSessionAfterCookieReplacement(t *testing.T) {
	_, _, admin, alice, bob := newConfigScopeAPIFixture(t)
	for _, path := range []string{"/overview", "/auth/session", "/agent-access", "/core-log-sources", "/core-logs", "/preferences/node-order"} {
		request := httptest.NewRequest(http.MethodGet, "/api/v1"+path, nil)
		request.AddCookie(bob.cookie)              // Another tab has signed in as B.
		request.Header.Set(csrfHeader, alice.csrf) // This page still belongs to A.
		response := httptest.NewRecorder()
		alice.handler.ServeHTTP(response, request)
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("%s returned %d to the previous account: %s", path, response.Code, response.Body.String())
		}
	}
	// Rejection of A's old page must not revoke B's valid login or affect a
	// token client. Reads without the optional binding retain compatibility.
	bob.call("GET", "/overview", nil, http.StatusOK, nil)
	admin.call("GET", "/overview", nil, http.StatusOK, nil)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
	request.AddCookie(bob.cookie)
	response := httptest.NewRecorder()
	bob.handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("unbound API client: %d %s", response.Code, response.Body.String())
	}
}

func TestStaleSessionCheckPreservesFreshLogin(t *testing.T) {
	db, _, admin, alice, bob := newConfigScopeAPIFixture(t)
	// Another control plane updates the account while this process still has
	// the old session. Its next poll may arrive after the user signs in again.
	other := admin
	other.handler = New(db, configScopeFixtureConfig()).Handler()
	other.call("PUT", "/users/"+alice.userID, map[string]any{"permissions": []string{"overview.read"}}, http.StatusOK, nil)
	fresh := loginWithCookie(t, alice, "alice", configScopeFixturePassword)
	if fresh.csrf == alice.csrf {
		t.Fatal("browser binding survived an account change")
	}
	fresh.call("GET", "/auth/session", nil, http.StatusOK, nil)
	alice.call("GET", "/overview", nil, http.StatusUnauthorized, nil)
	fresh.call("GET", "/auth/session", nil, http.StatusOK, nil)
	fresh.call("GET", "/overview", nil, http.StatusOK, nil)
	fresh.call("GET", "/agents", nil, http.StatusForbidden, nil)
	bob.call("GET", "/auth/session", nil, http.StatusOK, nil)
}

func TestBrowserSessionIgnoresStaleCookieBeforeLiveCookie(t *testing.T) {
	handler := New(nil, configScopeFixtureConfig()).Handler()
	live, _ := managementLogin(t, handler, "admin", configScopeFixtureAdminToken, http.StatusOK)
	stale := &http.Cookie{Name: live.cookie.Name, Value: "expired-before-restart"}
	check := func(method, path string, first *http.Cookie, want int) {
		t.Helper()
		request := httptest.NewRequest(method, "/api/v1"+path, nil)
		request.AddCookie(first)
		request.AddCookie(live.cookie)
		request.Header.Set(csrfHeader, live.csrf)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("%s %s: got %d, want %d", method, path, response.Code, want)
		}
	}
	check("GET", "/auth/session", stale, http.StatusOK)
	other, _ := managementLogin(t, handler, "admin", "legacy-bob-fixture", http.StatusOK)
	check("GET", "/auth/session", other.cookie, http.StatusUnauthorized)
	check("POST", "/auth/logout", stale, http.StatusNoContent)
	live.call("GET", "/auth/session", nil, http.StatusUnauthorized, nil)
	other.call("GET", "/auth/session", nil, http.StatusOK, nil)
}

func TestBrowserSessionRejectsAmbiguousCookiesThroughoutRequest(t *testing.T) {
	server := New(nil, configScopeFixtureConfig())
	handler := server.Handler()
	first, _ := managementLogin(t, handler, "admin", configScopeFixtureAdminToken, http.StatusOK)
	second, _ := managementLogin(t, handler, "admin", "legacy-bob-fixture", http.StatusOK)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
	request.AddCookie(first.cookie)
	request.AddCookie(second.cookie)
	request.Header.Set(csrfHeader, first.csrf)

	// A logout between validation and the middleware's role lookup must not
	// turn an ambiguous request into a request by the remaining account.
	checked, proceed := server.validateSession(httptest.NewRecorder(), request)
	first.call("POST", "/auth/logout", nil, http.StatusNoContent, nil)
	if _, ok := server.sessionRole(checked); proceed && ok {
		t.Fatal("the original request acquired a different account after validation")
	}
	second.call("GET", "/auth/session", nil, http.StatusOK, nil)
}

func TestSameBrowserLoginKeepsOnlyLiveAccountBinding(t *testing.T) {
	handler := New(nil, configScopeFixtureConfig()).Handler()
	first, _ := managementLogin(t, handler, "admin", configScopeFixtureAdminToken, http.StatusOK)
	independent, _ := managementLogin(t, handler, "admin", configScopeFixtureAdminToken, http.StatusOK)
	// Two tabs were both showing the login form. The second POST carries
	// the cookie set by the first, and the next poll uses the new cookie.
	second := loginWithCookie(t, first, "admin", configScopeFixtureAdminToken)
	first.call("GET", "/auth/session", nil, http.StatusUnauthorized, nil)
	oldTab := first
	oldTab.cookie = second.cookie
	oldTab.call("GET", "/auth/session", nil, http.StatusOK, nil)
	if independent.csrf == second.csrf {
		t.Fatal("unrelated browser sessions shared a binding")
	}
	second.call("POST", "/auth/logout", nil, http.StatusNoContent, nil)
	second.call("GET", "/auth/session", nil, http.StatusUnauthorized, nil)
	independent.call("GET", "/auth/session", nil, http.StatusOK, nil)
	fresh := loginWithCookie(t, second, "admin", configScopeFixtureAdminToken)
	if fresh.csrf == second.csrf {
		t.Fatal("logout did not end the browser binding")
	}
	switched := loginWithCookie(t, fresh, "admin", "legacy-bob-fixture")
	fresh.cookie = switched.cookie
	fresh.call("GET", "/auth/session", nil, http.StatusUnauthorized, nil)
	switched.call("GET", "/auth/session", nil, http.StatusOK, nil)
}

func loginWithCookie(t *testing.T, previous configScopeAPIClient, username, password string) configScopeAPIClient {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": username, "token": password})
	request := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(body))
	request.AddCookie(previous.cookie)
	response := httptest.NewRecorder()
	previous.handler.ServeHTTP(response, request)
	var session sessionInfo
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &session) != nil {
		t.Fatalf("login failed: %d", response.Code)
	}
	cookie := response.Result().Cookies()[0]
	if cookie.Value == previous.cookie.Value {
		t.Fatal("login did not rotate the session cookie")
	}
	return configScopeAPIClient{t: t, handler: previous.handler, cookie: cookie, csrf: session.CSRF}
}

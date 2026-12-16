package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
	"github.com/qimaoww/qcontrolhub/internal/testdb"
)

const configScopeFixtureAdminToken = "config-scope-administrator-fixture"
const configScopeFixturePassword = "config scope password fixture"

func configScopeFixtureConfig() Config {
	return Config{AdminToken: configScopeFixtureAdminToken, OperatorTokens: []string{"legacy-alice-fixture", "legacy-bob-fixture"},
		// Scope checks must not depend on an external geolocation provider.
		GeoIPHTTPClient: &http.Client{Transport: connectionGeoTransport(func(request *http.Request) (*http.Response, error) {
			if strings.HasSuffix(request.URL.Path, ".svg") {
				return regionTestResponse(http.StatusOK, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 4 3"><rect width="4" height="3"/></svg>`), nil
			}
			return regionTestResponse(http.StatusOK, `{"country_code":"US","country":"United States"}`), nil
		})},
	}
}

func configScopeFixtureUser(name string) core.UserRequest {
	return core.UserRequest{Username: name, Password: configScopeFixturePassword, Role: core.RoleUser,
		Permissions: []core.Permission{
			core.PermissionOverviewRead, core.PermissionAgentsRead, core.PermissionAgentsManage,
			core.PermissionAgentConfigRead, core.PermissionAgentConfigWrite, core.PermissionConfigsRead,
			core.PermissionConfigsWrite, core.PermissionConfigsDelete, core.PermissionConfigsRestore,
			core.PermissionTemplatesRead, core.PermissionTemplatesWrite, core.PermissionTemplatesDelete,
			core.PermissionTasksRead, core.PermissionTasksExecute, core.PermissionClientAccessRead,
			core.PermissionDeploymentsRead, core.PermissionSettingsManage,
			core.PermissionSettingsRead, core.PermissionEnrollmentManage, core.PermissionAuditRead,
			core.PermissionCoreLogsRead, core.PermissionMetricsRead, core.PermissionTrafficRead, core.PermissionTrafficManage,
		}}
}

var configScopeTemplate struct {
	testdb.Template
	users map[string]core.User
}

// Only independent clones run concurrently. Keep dependent protocol steps
// serial within a scope, and release the slot after database cleanup.
var configScopeSlots = make(chan struct{}, 2)

func parallelConfigScope(t *testing.T) {
	t.Helper()
	if os.Getenv("QCH_TEST_API_FIXTURE_TEMPLATE") != "1" {
		return
	}
	t.Parallel()
	configScopeSlots <- struct{}{}
	t.Cleanup(func() { <-configScopeSlots })
}

// Clone the migrated API users, not their sessions. Each requested session
// logs in through a new fixture handler. Schema-only runners create their own users.
func configScopeFixtureDatabase(ctx context.Context, baseURL string) (string, func(context.Context) error, map[string]core.User, error) {
	clone := os.Getenv("QCH_TEST_API_FIXTURE_TEMPLATE") == "1"
	databaseURL, cleanup, err := configScopeTemplate.Isolate(ctx, baseURL, clone, prepareConfigScopeTemplate)
	if err != nil || !clone {
		return databaseURL, cleanup, nil, err
	}
	return databaseURL, cleanup, configScopeTemplate.users, nil
}

func prepareConfigScopeTemplate(ctx context.Context, databaseURL string) error {
	db, err := store.OpenWithConfigKey(ctx, databaseURL, true, strings.Repeat("s", 32))
	if err != nil {
		return err
	}
	defer db.Close() // A template must have no connections while being cloned.
	handler := New(db, configScopeFixtureConfig()).Handler()
	configScopeTemplate.users = make(map[string]core.User)
	for _, username := range []string{"alice", "bob"} {
		payload, err := json.Marshal(configScopeFixtureUser(username))
		if err != nil {
			return err
		}
		request := httptest.NewRequest("POST", "/api/v1/users", bytes.NewReader(payload)).WithContext(ctx)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+configScopeFixtureAdminToken)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusCreated {
			return fmt.Errorf("seed API fixture user %s: %d %s", username, response.Code, response.Body.String())
		}
		var user core.User
		if err := json.Unmarshal(response.Body.Bytes(), &user); err != nil {
			return err
		}
		configScopeTemplate.users[username] = user
	}
	return nil
}

func TestConfigScopeFixtureIsolation(t *testing.T) {
	modes := []string{"schema"}
	if os.Getenv("QCH_TEST_API_FIXTURE_TEMPLATE") == "1" {
		modes = append(modes, "template")
	}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			value := ""
			if mode == "template" {
				value = "1"
			}
			t.Setenv("QCH_TEST_API_FIXTURE_TEMPLATE", value)
			first, firstContext, firstAdmin, firstAlice, firstBob := newConfigScopeAPIFixture(t)
			second, secondContext, secondAdmin, secondAlice, secondBob := newConfigScopeAPIFixture(t)
			if mode == "template" && firstAlice.userID != secondAlice.userID {
				t.Fatal("fixture did not copy the seeded identity")
			}
			// Even identical seeded IDs cannot make cookies valid in another server.
			foreignSession := firstAlice
			foreignSession.handler = secondAlice.handler
			foreignSession.call("GET", "/auth/session", nil, http.StatusUnauthorized, nil)
			firstAdmin.call("DELETE", "/users/"+firstAlice.userID, nil, http.StatusNoContent, nil)
			firstAlice.call("GET", "/auth/session", nil, http.StatusUnauthorized, nil)
			secondAlice.call("GET", "/auth/session", nil, http.StatusOK, nil)
			firstBob.call("GET", "/auth/session", nil, http.StatusOK, nil)
			secondBob.call("GET", "/auth/session", nil, http.StatusOK, nil)

			firstAgent := enrollConfigScopeAPIAgent(t, firstContext, first)
			var agents []core.Agent
			secondAdmin.call("GET", "/agents", nil, http.StatusOK, &agents)
			if len(agents) != 0 {
				t.Fatalf("another fixture's node leaked: %+v", agents)
			}
			secondAgent := enrollConfigScopeAPIAgent(t, secondContext, second)
			if firstAgent.Name != secondAgent.Name || firstAgent.ID == secondAgent.ID {
				t.Fatal("same-name nodes must remain separate resources")
			}
			firstAdmin.call("GET", "/agents", nil, http.StatusOK, &agents)
			if len(agents) != 1 || agents[0].ID != firstAgent.ID {
				t.Fatalf("fixture node ownership changed: %+v", agents)
			}
			// A later clone must still contain the pristine users and no nodes.
			third, thirdContext, thirdAdmin, accounts := newConfigScopeAccounts(t)
			for name, id := range map[string]string{"alice": accounts.aliceID, "bob": accounts.bobID} {
				user, err := third.UserForSession(thirdContext, id)
				if err != nil || user.Username != name || user.LastLoginAt != nil {
					t.Fatalf("expected a pristine account for %s before login: %v", name, err)
				}
			}
			thirdAlice := loginConfigScopeUser(thirdAdmin, "alice", accounts.aliceID)
			thirdBob := loginConfigScopeUser(thirdAdmin, "bob", accounts.bobID)
			thirdAlice.call("GET", "/auth/session", nil, http.StatusOK, nil)
			thirdBob.call("GET", "/auth/session", nil, http.StatusOK, nil)
			thirdAdmin.call("GET", "/agents", nil, http.StatusOK, &agents)
			if len(agents) != 0 {
				t.Fatalf("mutations reached the fixture template: %+v", agents)
			}
		})
	}
}

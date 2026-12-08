package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestClientConnectionRetentionSettingsAPI(t *testing.T) {
	_, _, _, alice, bob := newConfigScopeAPIFixture(t)
	var settings core.PanelSettings
	alice.call("GET", "/settings", nil, http.StatusOK, &settings)
	if settings.ClientConnectionRetentionDays != 30 {
		t.Fatalf("default: %+v", settings)
	}
	settings.ClientConnectionRetentionDays = 45
	alice.call("PUT", "/settings", settings, http.StatusOK, &settings)
	if settings.ClientConnectionRetentionDays != 45 {
		t.Fatalf("save: %+v", settings)
	}
	// Older clients cannot reset retention to permanent just by omitting the field.
	payload, _ := json.Marshal(settings)
	var legacy map[string]any
	if err := json.Unmarshal(payload, &legacy); err != nil {
		t.Fatal(err)
	}
	delete(legacy, "client_connection_retention_days")
	alice.call("PUT", "/settings", legacy, http.StatusOK, &settings)
	if settings.ClientConnectionRetentionDays != 45 {
		t.Fatalf("legacy reset: %+v", settings)
	}
	for _, days := range []int{-1, 3651} {
		invalid := settings
		invalid.ClientConnectionRetentionDays = days
		alice.call("PUT", "/settings", invalid, http.StatusBadRequest, nil)
	}
	settings.ClientConnectionRetentionDays = 0
	alice.call("PUT", "/settings", settings, http.StatusOK, &settings)
	alice.call("GET", "/settings", nil, http.StatusOK, &settings)
	if settings.ClientConnectionRetentionDays != 0 {
		t.Fatalf("permanent: %+v", settings)
	}
	bob.call("GET", "/settings", nil, http.StatusOK, &settings)
	if settings.ClientConnectionRetentionDays != 30 {
		t.Fatalf("account policy leaked: %+v", settings)
	}
}

func TestBrowserSessionsUseAccountTimeSettings(t *testing.T) {
	_, _, _, alice, bob := newConfigScopeAPIFixture(t)
	var settings core.PanelSettings
	alice.call("GET", "/settings", nil, http.StatusOK, &settings)
	settings.TimeZone, settings.TimeDisplay = "Asia/Shanghai", "absolute"
	alice.call("PUT", "/settings", settings, http.StatusOK, nil)

	var session sessionInfo
	var raw map[string]json.RawMessage
	body := alice.call("GET", "/auth/session", nil, http.StatusOK, &session)
	if session.TimeZone != "Asia/Shanghai" || session.TimeDisplay != "absolute" {
		t.Fatalf("session did not load account appearance: %q %q", session.TimeZone, session.TimeDisplay)
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"webhook_url", "acme_email", "cnip_source"} {
		if _, present := raw[field]; present {
			t.Errorf("browser session exposed unrelated panel setting %q", field)
		}
	}
	bob.call("GET", "/auth/session", nil, http.StatusOK, &session)
	defaults := core.DefaultPanelSettings()
	if session.TimeZone != defaults.TimeZone || session.TimeDisplay != defaults.TimeDisplay {
		t.Fatalf("another account's appearance leaked: %q %q", session.TimeZone, session.TimeDisplay)
	}
}

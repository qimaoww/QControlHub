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

func TestMeasurementRetentionSettingsAPI(t *testing.T) {
	_, _, _, alice, bob := newConfigScopeAPIFixture(t)
	var settings core.PanelSettings
	alice.call("GET", "/settings", nil, 200, &settings)
	if settings.IPQualityRetentionDays != 0 || settings.ToolRecordRetentionDays != 0 {
		t.Fatal("histories must be permanent by default")
	}
	before := settings.Revision
	settings.IPQualityRetentionDays, settings.ToolRecordRetentionDays = 7, 365
	alice.call("PUT", "/settings", settings, 200, &settings)
	alice.call("POST", "/settings/prune-measurements", map[string]int64{"revision": before}, 409, nil)
	alice.call("POST", "/settings/prune-measurements", map[string]int64{"revision": settings.Revision}, 200, nil)
	raw, _ := json.Marshal(settings)
	var legacy map[string]any
	if err := json.Unmarshal(raw, &legacy); err != nil {
		t.Fatal(err)
	}
	delete(legacy, "ip_quality_retention_days")
	delete(legacy, "tool_record_retention_days")
	alice.call("PUT", "/settings", legacy, 200, &settings)
	if settings.IPQualityRetentionDays != 7 || settings.ToolRecordRetentionDays != 365 || settings.TaskRetentionDays != 0 {
		t.Fatal("legacy update changed independent policy")
	}
	settings.ToolRecordRetentionDays = 8
	alice.call("PUT", "/settings", settings, 400, nil)
	bob.call("GET", "/settings", nil, 200, &settings)
	if settings.IPQualityRetentionDays != 0 || settings.ToolRecordRetentionDays != 0 {
		t.Fatal("policy crossed owners")
	}
}

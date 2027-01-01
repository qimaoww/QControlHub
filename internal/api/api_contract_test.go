package api

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/qimaoww/qcontrolhub/internal/apidoc"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

func TestAPIContractMatchesSourceAndEveryKeyPolicy(t *testing.T) {
	generated, err := apidoc.Generate("../..")
	if err != nil {
		t.Fatal(err)
	}
	shipped, err := os.ReadFile("contract/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(generated, shipped) {
		t.Fatal("API contract drift; run go run scripts/generate-api-spec.go")
	}
	var document struct {
		Paths map[string]map[string]struct {
			ID        string                     `json:"operationId"`
			Auth      string                     `json:"x-authentication"`
			Security  []map[string][]string      `json:"security"`
			Responses map[string]json.RawMessage `json:"responses"`
			Key       bool                       `json:"x-api-key"`
			Access    struct {
				Any         bool              `json:"any"`
				Permissions []core.Permission `json:"permissions"`
			} `json:"x-permissions"`
			RequestBody struct {
				Content map[string]struct {
					Example json.RawMessage `json:"example"`
				} `json:"content"`
			} `json:"requestBody"`
			Policy struct {
				Write       bool              `json:"write"`
				Any         bool              `json:"any"`
				Permissions []core.Permission `json:"permissions"`
			} `json:"x-key-policy"`
			Parameters []struct {
				Name   string `json:"name"`
				In     string `json:"in"`
				Schema struct {
					Type    string `json:"type"`
					Maximum int    `json:"maximum"`
				} `json:"schema"`
			} `json:"parameters"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err = json.Unmarshal(shipped, &document); err != nil {
		t.Fatal(err)
	}
	const snapshot = "core_PanelMetricsSnapshot"
	var panelResponse struct {
		Content map[string]struct {
			Schema struct {
				Ref string `json:"$ref"`
			} `json:"schema"`
			Example core.PanelMetricsSnapshot `json:"example"`
		} `json:"content"`
	}
	rawPanel := document.Paths["/api/v1/panel-metrics"]["get"].Responses["200"]
	if err := json.Unmarshal(rawPanel, &panelResponse); err != nil {
		t.Fatal(err)
	}
	panel := panelResponse.Content["application/json"]
	if panel.Schema.Ref != "#/components/schemas/"+snapshot || panel.Example.CollectedAt.IsZero() ||
		len(panel.Example.History) == 0 || panel.Example.PanelRuntime == nil {
		t.Fatal("panel metrics must reference a snapshot schema and include an example with host, history and runtime metrics")
	}
	properties := document.Components.Schemas[snapshot].Properties
	if !bytes.Contains(properties["history"], []byte(`"#/components/schemas/core_PanelMetricSample"`)) ||
		!bytes.Contains(properties["panel_runtime"], []byte(`"#/components/schemas/core_PanelRuntimeStatus"`)) ||
		len(document.Components.Schemas["core_PanelMetricSample"].Properties) == 0 ||
		len(document.Components.Schemas["core_PanelRuntimeStatus"].Properties) == 0 {
		t.Fatal("panel metrics must define and reference the history sample and runtime schemas")
	}
	deletion := document.Paths["/api/v1/dashboard/probes/{id}"]["delete"].Responses
	for code, body := range deletion {
		if strings.HasPrefix(code, "2") && (code != "204" || bytes.Contains(body, []byte(`"content"`))) {
			t.Fatalf("dashboard probe deletion has unexpected success response %s", code)
		}
	}
	if len(deletion["204"]) == 0 {
		t.Fatal("dashboard probe deletion must declare 204 No Content")
	}
	preferences := document.Paths["/api/v1/preferences/ui"]["patch"].RequestBody.Content["application/json"]
	var patch struct {
		Revision *int64                                `json:"revision"`
		Values   map[string]map[string]json.RawMessage `json:"values"`
	}
	if err := json.Unmarshal(preferences.Example, &patch); err != nil {
		t.Fatal(err)
	}
	if patch.Revision == nil || *patch.Revision < 0 || !store.ValidUIPreferencePatch(patch.Values) {
		t.Fatal("the documented UI preference patch must pass request validation")
	}
	const routes = "/api/v1/dashboard/probes/{id}/routes"
	start := document.Paths[routes+"/trace"]["post"]
	var trace core.DashboardProbeRouteTraceRequest
	if err := json.Unmarshal(start.RequestBody.Content["application/json"].Example, &trace); err != nil {
		t.Fatal(err)
	}
	if err := trace.NormalizeAndValidate(); err != nil || trace.HopIndex != 0 || trace.Mode != "mtr" {
		t.Fatalf("invalid route example: %+v, %v", trace, err)
	}
	stop := document.Paths[routes+"/stop"]["post"].Responses
	if !bytes.Contains(start.Responses["201"], []byte(`"Location"`)) || len(stop["204"]) == 0 || len(stop["200"]) != 0 {
		t.Fatal("route start must document the polling location and stop must return 204")
	}
	ids := map[string]string{}
	seen := map[string]bool{}
	for path, methods := range document.Paths {
		for method, operation := range methods {
			pattern := strings.ToUpper(method) + " " + path
			if operation.ID == "" || ids[operation.ID] != "" {
				t.Fatalf("missing or duplicate operationId for %s (previous %s)", pattern, ids[operation.ID])
			}
			ids[operation.ID] = pattern
			if path == "/api/v1/api-key" {
				if len(operation.Security) != 1 || operation.Security[0]["apiKey"] == nil || operation.Auth != "api_key" {
					t.Fatal("self-inspection requires a delegated Key")
				}
			}
			for responseCode, raw := range operation.Responses {
				if responseCode == "204" && bytes.Contains(raw, []byte(`"content"`)) {
					t.Fatalf("204 response documents a body for %s", pattern)
				}
			}
			policy, exists := apiKeyPolicies[pattern]
			if operation.Key != exists {
				t.Fatalf("route/Key policy mismatch: %s", pattern)
			}
			if !exists {
				continue
			}
			seen[pattern] = true
			if strings.HasPrefix(path, "/api/v1/dashboard/probes") && (operation.Access.Any || !slices.Equal(operation.Access.Permissions, policy.Permissions)) {
				t.Fatalf("topology session permissions differ from the registered Key permissions: %s", pattern)
			}
			raw, _ := json.Marshal(policy.Permissions)
			declared, _ := json.Marshal(operation.Policy.Permissions)
			if policy.Write != operation.Policy.Write || policy.Any != operation.Policy.Any || (len(policy.Permissions) > 0 && !bytes.Equal(raw, declared)) {
				t.Fatalf("capability drift: %s", pattern)
			}
			if policy.Write && policy.allows(core.APIKeyReadOnly, core.APIKeyPermissions()) {
				t.Fatalf("read-only mutation: %s", pattern)
			}
			for _, p := range policy.Permissions {
				if !core.HasPermission(core.APIKeyPermissions(), p) {
					t.Fatalf("unknown/nondelegable policy permission: %s", p)
				}
			}
			if len(policy.Permissions) > 0 && policy.allows(core.APIKeyReadWrite, nil) {
				t.Fatalf("empty permission bypass: %s", pattern)
			}
		}
	}
	for pattern := range apiKeyPolicies {
		if !seen[pattern] {
			t.Fatalf("unregistered or undocumented Key route: %s", pattern)
		}
	}
	// Aliased url.Values, range-based filters and repeated query parameters
	// must survive generation, so clients can call the documented read APIs.
	for path, names := range map[string][]string{
		"/api/v1/core-logs":          {"agent_id", "instance_id", "engine", "level", "q", "before", "limit"},
		"/api/v1/client-connections": {"since", "until", "port", "limit", "node_order", "cursor", "include_non_public"},
	} {
		parameters := document.Paths[path]["get"].Parameters
		for _, name := range names {
			found := false
			for _, parameter := range parameters {
				if parameter.Name == name && parameter.In == "query" {
					found = true
					if name == "limit" && (parameter.Schema.Type != "integer" || parameter.Schema.Maximum == 0) {
						t.Fatalf("unbounded limit in %s", path)
					}
				}
			}
			if !found {
				t.Fatalf("missing query %s in %s", name, path)
			}
		}
	}
	for _, pattern := range []string{"POST /api/v1/users", "DELETE /api/v1/users/{id}", "POST /api/v1/enrollment-tokens", "POST /api/v1/settings/api-keys", "PUT /api/v1/certificate-accounts/{id}/credentials"} {
		if _, ok := apiKeyPolicies[pattern]; ok {
			t.Fatalf("credential boundary opened: %s", pattern)
		}
	}
}

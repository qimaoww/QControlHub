package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

func TestInboundListenAddressReuseWorkspacePlansAndForwardInstances(t *testing.T) {
	db, ctx, admin, alice, bob := newConfigScopeAPIFixture(t)
	agent, _ := ownedConfigScopeAPIAgent(t, ctx, db, alice, "multi-ip-node", core.EngineXray, core.EngineSingBox, core.EngineShadowsocksRust)
	features := append([]string(nil), agent.Features...)
	features = append(features, core.AgentFeatureIndependentEgress, core.AgentFeatureManagedTLS, core.AgentFeatureSharedCoreInstances, core.AgentFeatureSharedCoreLifecycle)
	if err := db.HeartbeatWithPublicIPProbeTrust(ctx, agent.ID, core.HeartbeatRequest{
		Features: features,
		Runtime: map[core.Engine]core.RuntimeState{
			core.EngineXray:            {Installed: true, ServiceStatus: "active"},
			core.EngineSingBox:         {Installed: true, ServiceStatus: "active"},
			core.EngineShadowsocksRust: {Installed: true, ServiceStatus: "active"},
		},
		Metrics: &core.HostMetrics{
			PublicIPv4:       "93.184.216.34",
			PublicIPv4Source: core.PublicIPProbeSourceControlPlane,
			PublicIPv6:       "2001:4860:4860::8888",
			PublicIPv6Source: core.PublicIPProbeSourceControlPlane,
			NetworkInterfaces: []core.HostNetworkInterface{
				{Name: "eth0", Addresses: []string{"10.0.0.10", "10.0.0.11", "2001:4860:4860::8888"}},
			},
			PublicIPBindings: []core.PublicIPBinding{
				{Address: "93.184.216.34", LocalAddress: "10.0.0.10"},
				{Address: "198.35.26.96", LocalAddress: "10.0.0.11"},
			},
		},
	}, store.PublicIPProbeTrust{ControlPlaneIPv4: true, ControlPlaneIPv6: true}); err != nil {
		t.Fatal(err)
	}
	grantConfigScopeAPIAgent(t, ctx, db, agent, bob, 24100, 24101)

	var created struct {
		Secret string `json:"secret"`
	}
	alice.call("POST", "/settings/api-keys", core.APIKeyInput{
		Name: "config-no-metrics", Mode: core.APIKeyReadWrite,
		Permissions: []core.Permission{
			core.PermissionAgentConfigRead, core.PermissionAgentConfigWrite,
			core.PermissionTasksExecute, core.PermissionTasksRead,
		},
	}, http.StatusCreated, &created)
	noMetricsClient := configScopeAPIClient{t: t, handler: alice.handler, token: created.Secret}

	xrayBase := "/agents/" + agent.ID + "/configs/xray"
	ssBase := "/agents/" + agent.ID + "/configs/ss-rust"
	singBase := "/agents/" + agent.ID + "/configs/sing-box"

	// 1. Workspace exposes deduplicated bindable Agent IPs for owner/admin (local NICs + public bindings),
	// while shared user (bob) receives verified public NodeIPs without leaking private NIC addresses.
	for _, client := range []configScopeAPIClient{alice, admin} {
		var ws struct {
			ListenAddresses []serverconfig.ListenAddressCandidate `json:"listen_addresses"`
		}
		client.call("GET", xrayBase+"/workspace", nil, http.StatusOK, &ws)
		if len(ws.ListenAddresses) != 3 {
			t.Fatalf("expected 3 listen addresses, got %+v", ws.ListenAddresses)
		}
		if ws.ListenAddresses[0].Address != "10.0.0.10" || ws.ListenAddresses[0].PublicAddress != "93.184.216.34" ||
			ws.ListenAddresses[1].Address != "10.0.0.11" || ws.ListenAddresses[1].PublicAddress != "198.35.26.96" ||
			ws.ListenAddresses[2].Address != "2001:4860:4860::8888" {
			t.Fatalf("unexpected workspace listen_addresses: %+v", ws.ListenAddresses)
		}
	}
	var bobWS struct {
		ListenAddresses []serverconfig.ListenAddressCandidate `json:"listen_addresses"`
	}
	bob.call("GET", xrayBase+"/workspace", nil, http.StatusOK, &bobWS)
	if len(bobWS.ListenAddresses) != 1 || bobWS.ListenAddresses[0].Address != "2001:4860:4860::8888" {
		t.Fatalf("shared user workspace should expose only bindable public NIC IPs without private NICs or unbindable NAT IPs: %+v", bobWS.ListenAddresses)
	}

	// 2. Caller without metrics.read must NOT receive host interface/probed IPs in workspace or forward instances.
	var redactedWS struct {
		ListenAddresses []serverconfig.ListenAddressCandidate `json:"listen_addresses"`
	}
	noMetricsClient.call("GET", xrayBase+"/workspace", nil, http.StatusOK, &redactedWS)
	if len(redactedWS.ListenAddresses) != 0 {
		t.Fatalf("expected redacted workspace listen_addresses without metrics.read, got %+v", redactedWS.ListenAddresses)
	}

	var fwdEditor struct {
		Instances []struct {
			AgentID         string                                `json:"agent_id"`
			ListenAddresses []serverconfig.ListenAddressCandidate `json:"listen_addresses"`
		} `json:"instances"`
	}
	alice.call("GET", "/port-forward-instances?view=editor", nil, http.StatusOK, &fwdEditor)
	foundWithMetrics := false
	for _, inst := range fwdEditor.Instances {
		if inst.AgentID == agent.ID && len(inst.ListenAddresses) == 3 {
			foundWithMetrics = true
		}
	}
	if !foundWithMetrics {
		t.Fatalf("expected forward instances to include listen_addresses for owner: %+v", fwdEditor.Instances)
	}
	noMetricsClient.call("GET", "/port-forward-instances?view=editor", nil, http.StatusOK, &fwdEditor)
	for _, inst := range fwdEditor.Instances {
		if inst.AgentID == agent.ID && len(inst.ListenAddresses) != 0 {
			t.Fatalf("forward instance leaked host listen_addresses without metrics.read: %+v", inst.ListenAddresses)
		}
	}

	// 3. POST /plans defaults to wildcard listen (0.0.0.0 for xray, :: for ss-rust).
	var defaultXray, defaultSS, agentV4, agentV6, wildcardPlan, regenerated serverconfig.Input
	alice.call("POST", xrayBase+"/plans", map[string]any{"protocol": serverconfig.ProtocolVLESS}, http.StatusCreated, &defaultXray)
	if defaultXray.Listen != "0.0.0.0" {
		t.Fatalf("expected default xray listen 0.0.0.0, got %q", defaultXray.Listen)
	}
	alice.call("POST", ssBase+"/plans", map[string]any{"protocol": serverconfig.ProtocolSS2022}, http.StatusCreated, &defaultSS)
	if defaultSS.Listen != "::" {
		t.Fatalf("expected default ss-rust listen ::, got %q", defaultSS.Listen)
	}

	// 4. POST /plans with listen_mode selects Agent IPv4/IPv6 or wildcard; fails closed without metrics.read or on locked protocols.
	alice.call("POST", xrayBase+"/plans", map[string]any{"protocol": serverconfig.ProtocolVLESS, "listen_mode": "agent_ipv4"}, http.StatusCreated, &agentV4)
	if agentV4.Listen != "10.0.0.10" {
		t.Fatalf("expected agent_ipv4 listen 10.0.0.10, got %q", agentV4.Listen)
	}
	bob.call("POST", xrayBase+"/plans", map[string]any{"protocol": serverconfig.ProtocolVLESS, "listen_mode": "agent_ipv6"}, http.StatusCreated, &agentV6)
	if agentV6.Listen != "2001:4860:4860::8888" {
		t.Fatalf("expected shared user agent_ipv6 listen 2001:4860:4860::8888, got %q", agentV6.Listen)
	}
	alice.call("POST", xrayBase+"/plans", map[string]any{"protocol": serverconfig.ProtocolVLESS, "input": agentV4, "listen_mode": "wildcard"}, http.StatusCreated, &wildcardPlan)
	if wildcardPlan.Listen != "0.0.0.0" {
		t.Fatalf("expected wildcard listen_mode to restore 0.0.0.0, got %q", wildcardPlan.Listen)
	}
	// Omitting listen_mode on regeneration preserves chosen listen address.
	agentV4.Listen = "10.0.0.11"
	alice.call("POST", xrayBase+"/plans", map[string]any{"protocol": serverconfig.ProtocolVLESS, "input": agentV4}, http.StatusCreated, &regenerated)
	if regenerated.Listen != "10.0.0.11" {
		t.Fatalf("expected regeneration without listen_mode to preserve 10.0.0.11, got %q", regenerated.Listen)
	}

	noMetricsClient.call("POST", xrayBase+"/plans", map[string]any{"protocol": serverconfig.ProtocolVLESS, "listen_mode": "agent"}, http.StatusForbidden, nil)
	noMetricsClient.call("POST", xrayBase+"/plans", map[string]any{"protocol": serverconfig.ProtocolVLESS, "listen_mode": "wildcard"}, http.StatusCreated, &wildcardPlan)
	alice.call("POST", singBase+"/plans", map[string]any{"protocol": "vless-ws-tls", "listen_mode": "agent"}, http.StatusBadRequest, nil)
	alice.call("POST", singBase+"/plans", map[string]any{"protocol": serverconfig.ProtocolWireGuard, "listen_mode": "agent"}, http.StatusBadRequest, nil)
	alice.call("POST", xrayBase+"/plans", map[string]any{"protocol": serverconfig.ProtocolVLESS, "listen_mode": "bogus"}, http.StatusBadRequest, nil)

	// 5. Saving an inbound bound to the secondary NAT local IP (10.0.0.11) persists listen=10.0.0.11
	// and exports client access dialing its paired public IP (198.35.26.96).
	agentV4.RealityServerName = "dl.google.com"
	var saved configMutationResult
	alice.call("POST", xrayBase+"/server-inbounds", map[string]any{
		"operation": "add", "expected_version": 0, "intent": "deploy", "input": agentV4,
	}, http.StatusOK, &saved)
	var doc struct {
		Inbounds []struct {
			Tag    string `json:"tag"`
			Listen string `json:"listen"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal([]byte(saved.Config.Content), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Inbounds) != 1 || doc.Inbounds[0].Listen != "10.0.0.11" {
		t.Fatalf("saved xray inbound did not bind 10.0.0.11: %+v", doc.Inbounds)
	}
	var savedWS struct {
		ClientSource string               `json:"client_source"`
		Inbounds     []serverconfig.Input `json:"inbounds"`
	}
	alice.call("GET", xrayBase+"/workspace", nil, http.StatusOK, &savedWS)
	if len(savedWS.Inbounds) != 1 || savedWS.Inbounds[0].Listen != "10.0.0.11" {
		t.Fatalf("workspace did not parse back listen=10.0.0.11: %+v", savedWS.Inbounds)
	}
	var exported struct {
		Content string `json:"content"`
	}
	alice.call("GET", xrayBase+"/client-access?source="+savedWS.ClientSource+"&tag="+agentV4.Tag+"&port="+strconv.Itoa(agentV4.Port)+"&protocol="+agentV4.Protocol, nil, http.StatusOK, &exported)
	if !strings.Contains(exported.Content, "@198.35.26.96:") {
		t.Fatalf("expected client export to dial bound NAT public IP 198.35.26.96, got %q", exported.Content)
	}
}

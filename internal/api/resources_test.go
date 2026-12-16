package api

import (
	"strings"
	"testing"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
)

func TestClientAddressCandidatesFollowManagedObservedAndInterfacePriority(t *testing.T) {
	agent := core.Agent{
		Labels: map[string]string{
			"client_address": "Node.Example.COM.",
			"public_host":    "Public.Example.COM.",
			"public_ip":      "1.1.1.1",
		},
		Metrics: core.HostMetrics{
			ObservedPublicIP: "93.184.216.34",
			NetworkInterfaces: []core.HostNetworkInterface{{
				Name: "eth0", Addresses: []string{"10.0.0.8"},
			}},
		},
	}

	candidates := serverconfig.ClientAddressCandidates(agent)
	if len(candidates) != 4 {
		t.Fatalf("client address candidates = %+v", candidates)
	}
	if candidates[0].Address != "Node.Example.COM." || candidates[0].Source != "手动设置" {
		t.Fatalf("managed client address = %+v", candidates[0])
	}
	if candidates[1].Source != "节点公网域名" || candidates[2].Source != "节点公网 IP" || candidates[3].Source != "已验证连接来源 · IPv4" {
		t.Fatalf("client address sources = %+v", candidates)
	}

	delete(agent.Labels, "client_address")
	delete(agent.Labels, "public_host")
	delete(agent.Labels, "public_ip")
	candidates = serverconfig.ClientAddressCandidates(agent)
	if len(candidates) != 1 || candidates[0].Address != "93.184.216.34" || candidates[0].Source != "已验证连接来源 · IPv4" {
		t.Fatalf("restored automatic candidates = %+v", candidates)
	}

	agent.Metrics.ObservedPublicIP = "2001:4860:4860::8888"
	if changed := serverconfig.ClientAddressCandidates(agent); len(changed) != 1 || changed[0].Address != "2001:4860:4860::8888" || changed[0].Source != "已验证连接来源 · IPv6" {
		t.Fatalf("changed WSS source candidates = %+v", changed)
	}

	agent.Metrics.ObservedPublicIP = "172.69.135.152"
	if candidates := serverconfig.ClientAddressCandidates(agent); len(candidates) != 0 {
		t.Fatalf("Cloudflare WSS relay surfaced as a client candidate = %+v", candidates)
	}

	// A private interface address must never become a node candidate.
	agent.Metrics.ObservedPublicIP = "198.51.100.9"
	candidates = serverconfig.ClientAddressCandidates(agent)
	if len(candidates) != 0 {
		t.Fatalf("private interface or special-purpose observation surfaced = %+v", candidates)
	}

	// A truly public default-route interface address becomes the next fallback.
	agent.Metrics.ObservedPublicIP = ""
	agent.Metrics.NetworkInterfaces = []core.HostNetworkInterface{{
		Name: "eth0", Addresses: []string{"93.184.216.34"},
	}}
	candidates = serverconfig.ClientAddressCandidates(agent)
	if len(candidates) != 1 || candidates[0].Address != "93.184.216.34" || candidates[0].Source != "Agent 默认路由接口 eth0" {
		t.Fatalf("public interface fallback = %+v", candidates)
	}
}

func TestClientAddressCandidatesIncludeProbedDualStackAddresses(t *testing.T) {
	agent := core.Agent{
		Metrics: core.HostMetrics{
			// The control plane only ever observes the family the connection
			// used; the probed pair must still surface both.
			ObservedPublicIP: "93.184.216.34",
			PublicIPv4:       "198.35.26.96",
			PublicIPv6:       "2001:4860:4860::8888",
		},
	}
	candidates := serverconfig.ClientAddressCandidates(agent)
	if len(candidates) != 3 {
		t.Fatalf("probed candidates = %+v", candidates)
	}
	if candidates[0].Address != "198.35.26.96" || candidates[0].Source != "Agent 探测（来源未知） · IPv4" {
		t.Fatalf("probed IPv4 candidate = %+v", candidates[0])
	}
	if candidates[1].Address != "2001:4860:4860::8888" || candidates[1].Source != "Agent 探测（来源未知） · IPv6" {
		t.Fatalf("probed IPv6 candidate = %+v", candidates[1])
	}
	if candidates[2].Address != "93.184.216.34" || candidates[2].Source != "已验证连接来源 · IPv4" {
		t.Fatalf("observed candidate = %+v", candidates[2])
	}

	// A probed address that equals the observation must not duplicate it.
	agent.Metrics.PublicIPv4 = "93.184.216.34"
	candidates = serverconfig.ClientAddressCandidates(agent)
	if len(candidates) != 2 {
		t.Fatalf("deduplicated candidates = %+v", candidates)
	}
}

func TestBuildClientAccessAddressOptionsKeepsBothFamilies(t *testing.T) {
	input := serverconfig.Input{Tag: "vless-in", Protocol: serverconfig.ProtocolVLESS, Port: 443, Credential: "123e4567-e89b-42d3-a456-426614174000", TLSEnabled: true, Transport: "tcp"}
	candidates := []serverconfig.ClientAddressCandidate{
		{Address: "198.51.100.10", Source: "IPv4", Family: core.SubStoreAddressModeIPv4},
		{Address: "2001:db8::10", Source: "IPv6", Family: core.SubStoreAddressModeIPv6},
	}
	label := core.ClientProfileNameLabel(core.EngineXray, input.Listen, input.Port)
	options := buildClientAccessAddressOptions(core.EngineXray, []serverconfig.Input{input}, candidates, "edge.example.com", map[string]string{label: "Tokyo"})
	if len(options) != 2 || len(options[0].Profiles) != 1 || len(options[1].Profiles) != 1 {
		t.Fatalf("dual-stack options = %+v", options)
	}
	if !strings.Contains(options[0].Profiles[0].Profile.URI, "Tokyo") || !strings.Contains(options[1].Profiles[0].Profile.URI, "Tokyo") {
		t.Fatalf("custom client name missing from profiles = %+v", options)
	}
	unlabelled := buildClientAccessAddressOptions(core.EngineXray, []serverconfig.Input{input}, candidates, "edge.example.com", map[string]string{})
	if strings.Contains(unlabelled[0].Profiles[0].Profile.URI, "Tokyo") || !strings.Contains(unlabelled[0].Profiles[0].Profile.URI, "vless-in") {
		t.Fatalf("node-wide client name leaked into an unlabelled port = %+v", unlabelled)
	}
}

func TestClientAddressCandidatesRejectCloudflareProbesAndKeepFallbacks(t *testing.T) {
	agent := core.Agent{Metrics: core.HostMetrics{
		PublicIPv4:       "172.69.135.152",
		PublicIPv6:       "::ffff:172.69.135.152",
		ObservedPublicIP: "93.184.216.34",
		NetworkInterfaces: []core.HostNetworkInterface{{
			Name: "eth0", Addresses: []string{"198.35.26.96", "2001:4860:4860::8888"},
		}},
	}}
	candidates := serverconfig.ClientAddressCandidates(agent)
	if len(candidates) != 3 {
		t.Fatalf("Cloudflare probes did not fall back cleanly: %+v", candidates)
	}
	if candidates[0].Address != "198.35.26.96" || candidates[0].Source != "Agent 默认路由接口 eth0" {
		t.Fatalf("IPv4 interface fallback = %+v", candidates[0])
	}
	if candidates[1].Address != "2001:4860:4860::8888" || candidates[1].Source != "Agent 默认路由接口 eth0" {
		t.Fatalf("IPv6 interface fallback = %+v", candidates[1])
	}
	if candidates[2].Address != "93.184.216.34" || candidates[2].Source != "已验证连接来源 · IPv4" {
		t.Fatalf("verified WSS fallback = %+v", candidates[2])
	}
}

func TestClientAddressCandidatesRejectUnauditedProbeAndCloudflareInterface(t *testing.T) {
	agent := core.Agent{Metrics: core.HostMetrics{
		PublicIPv4: "198.35.26.96", PublicIPv4Source: "untrusted-source",
		NetworkInterfaces: []core.HostNetworkInterface{{Name: "eth0", Addresses: []string{"104.22.17.83", "2606:4700::1111"}}},
	}}
	if candidates := serverconfig.ClientAddressCandidates(agent); len(candidates) != 0 {
		t.Fatalf("unaudited or Cloudflare automatic source surfaced = %+v", candidates)
	}
}

func TestClientAddressCandidatesKeepManualConnectionAheadOfAutomaticFamilies(t *testing.T) {
	agent := core.Agent{
		Labels: map[string]string{
			"client_address": "node.example.com",
			"public_ip":      "93.184.216.34",
		},
		Metrics: core.HostMetrics{
			PublicIPv4: "198.35.26.96",
			NetworkInterfaces: []core.HostNetworkInterface{{
				Name: "eth0", Addresses: []string{"2001:4860:4860::8888"},
			}},
		},
	}

	candidates := serverconfig.ClientAddressCandidates(agent)
	if len(candidates) != 4 {
		t.Fatalf("manual and automatic candidates = %+v", candidates)
	}
	if candidates[0].Address != "node.example.com" || candidates[0].Source != "手动设置" {
		t.Fatalf("manual client address priority = %+v", candidates[0])
	}
	if candidates[1].Address != "93.184.216.34" || candidates[1].Source != "节点公网 IP" {
		t.Fatalf("manual public IP priority = %+v", candidates[1])
	}
	if candidates[2].Address != "198.35.26.96" || candidates[2].Source != "Agent 探测（来源未知） · IPv4" {
		t.Fatalf("probe fallback priority = %+v", candidates[2])
	}
	if candidates[3].Address != "2001:4860:4860::8888" || candidates[3].Source != "Agent 默认路由接口 eth0" {
		t.Fatalf("interface fallback priority = %+v", candidates[3])
	}
}

func TestClientAddressCandidatesRejectNonRoutableInterfaceAddresses(t *testing.T) {
	agent := core.Agent{
		Metrics: core.HostMetrics{
			ObservedPublicIP: "93.184.216.34",
			NetworkInterfaces: []core.HostNetworkInterface{
				{Name: "tailscale0", Addresses: []string{"100.64.0.8"}},
				{Name: "docker0", Addresses: []string{"172.17.0.1"}},
				{Name: "lo", Addresses: []string{"127.0.0.1"}},
				{Name: "eth0", Addresses: []string{"192.0.2.9", "198.51.100.9", "203.0.113.9"}},
				{Name: "eth1", Addresses: []string{"2606:4700:4700::1111%eth1", "2001:db8::8", "fe80::1"}},
			},
		},
	}
	candidates := serverconfig.ClientAddressCandidates(agent)
	if len(candidates) != 1 || candidates[0].Address != "93.184.216.34" || candidates[0].Source != "已验证连接来源 · IPv4" {
		t.Fatalf("non-routable interfaces leaked into candidates = %+v", candidates)
	}

	// A genuine public default-route IPv6 surface is kept on its family.
	agent.Metrics.ObservedPublicIP = ""
	agent.Metrics.NetworkInterfaces = []core.HostNetworkInterface{{
		Name: "eth0", Addresses: []string{"2001:4860:4860::8888"},
	}}
	candidates = serverconfig.ClientAddressCandidates(agent)
	if len(candidates) != 1 || candidates[0].Address != "2001:4860:4860::8888" || candidates[0].Source != "Agent 默认路由接口 eth0" {
		t.Fatalf("public interface IPv6 did not surface = %+v", candidates)
	}
}

func TestClientAddressCandidatesPriorityAndDedup(t *testing.T) {
	agent := core.Agent{
		Metrics: core.HostMetrics{
			PublicIPv4:       "198.35.26.96",
			PublicIPv6:       "2001:4860:4860::8888",
			ObservedPublicIP: "93.184.216.34",
			NetworkInterfaces: []core.HostNetworkInterface{{
				Name: "eth0", Addresses: []string{"8.8.8.8"},
			}},
		},
	}
	candidates := serverconfig.ClientAddressCandidates(agent)
	// probe IPv4, probe IPv6, then the distinct route-interface address, and
	// finally the verified WSS value.
	if len(candidates) != 4 {
		t.Fatalf("priority candidates = %+v", candidates)
	}
	if candidates[0].Address != "198.35.26.96" || candidates[0].Source != "Agent 探测（来源未知） · IPv4" {
		t.Fatalf("probe IPv4 candidate = %+v", candidates[0])
	}
	if candidates[1].Address != "2001:4860:4860::8888" || candidates[1].Source != "Agent 探测（来源未知） · IPv6" {
		t.Fatalf("probe IPv6 candidate = %+v", candidates[1])
	}
	if candidates[2].Address != "8.8.8.8" || candidates[2].Source != "Agent 默认路由接口 eth0" {
		t.Fatalf("route-interface candidate = %+v", candidates[2])
	}
	if candidates[3].Address != "93.184.216.34" || candidates[3].Source != "已验证连接来源 · IPv4" {
		t.Fatalf("verified WSS fallback source = %+v", candidates[3])
	}
}

func TestBuildClientAccessAddressOptionsPinsManualAddress(t *testing.T) {
	input := serverconfig.Input{Tag: "vless-in", Protocol: serverconfig.ProtocolVLESS, Port: 443, Credential: "123e4567-e89b-42d3-a456-426614174000", TLSEnabled: true, Transport: "tcp"}
	candidates := []serverconfig.ClientAddressCandidate{
		{Address: "198.51.100.10", Source: "IPv4", Family: core.SubStoreAddressModeIPv4},
		{Address: "2001:db8::10", Source: "IPv6", Family: core.SubStoreAddressModeIPv6},
	}
	addressLabel := core.ClientProfileAddressLabel(core.EngineXray, input.Listen, input.Port)
	shared := buildClientAccessAddressOptions(core.EngineXray, []serverconfig.Input{input}, candidates, "edge.example.com", map[string]string{addressLabel: "198.51.100.10"})
	counts := map[string]int{}
	for _, option := range shared {
		counts[option.Address] = len(option.Profiles)
	}
	if counts["198.51.100.10"] != 1 || counts["2001:db8::10"] != 0 {
		t.Fatalf("manual address leaked across candidates: %+v", counts)
	}
	pinned := buildClientAccessAddressOptions(core.EngineXray, []serverconfig.Input{input}, candidates, "edge.example.com", map[string]string{addressLabel: "pinned.example.com"})
	if len(pinned) != 1 || pinned[0].Address != "pinned.example.com" || len(pinned[0].Profiles) != 1 {
		t.Fatalf("a manual-only hostname did not remain usable: %+v", pinned)
	}
	other := input
	other.Tag, other.Port = "other-port", 8443
	pinned = buildClientAccessAddressOptions(core.EngineXray, []serverconfig.Input{input, other}, candidates, "edge.example.com", map[string]string{addressLabel: "pinned.example.com"})
	for _, option := range pinned {
		for _, profile := range option.Profiles {
			if (option.Address == "pinned.example.com") != (profile.Tag == input.Tag) {
				t.Fatalf("manual address was inherited by a different port: %+v", option)
			}
		}
	}
}

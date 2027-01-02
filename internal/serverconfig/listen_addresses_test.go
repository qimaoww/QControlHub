package serverconfig

import (
	"errors"
	"testing"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestListenAddressCandidatesPrefersLocalInterfacesAndAnnotatesPublicBindings(t *testing.T) {
	agent := core.Agent{
		Labels: map[string]string{
			core.NodeIPModeLabel:      core.NodeIPModeInterface,
			core.NodeIPInterfaceLabel: "eth1",
		},
		Metrics: core.HostMetrics{
			PublicIPv4:       "93.184.216.34",
			PublicIPv4Source: core.PublicIPProbeSourceAgent,
			NetworkInterfaces: []core.HostNetworkInterface{
				{Name: "eth0", Addresses: []string{"10.0.0.10", "198.35.26.96", "fe80::1", "127.0.0.1", "0.0.0.0", "104.22.17.83"}},
				{Name: "eth1", Addresses: []string{"10.0.0.11", "2001:4860:4860::8888", "10.0.0.11"}},
			},
			PublicIPBindings: []core.PublicIPBinding{
				{Address: "93.184.216.34", LocalAddress: "10.0.0.10"},
				{Address: "198.35.26.97", LocalAddress: "10.0.0.11"},
			},
		},
	}

	got := ListenAddressCandidates(agent)
	if len(got) != 4 {
		t.Fatalf("expected 4 bindable candidates, got %+v", got)
	}
	// Preferred interface eth1 comes first (IPv4 before IPv6), then eth0 (public before private).
	if got[0].Address != "10.0.0.11" || got[0].Interface != "eth1" || got[0].PublicAddress != "198.35.26.97" || got[0].Family != "ipv4" {
		t.Fatalf("unexpected first candidate: %+v", got[0])
	}
	if got[1].Address != "2001:4860:4860::8888" || got[1].Interface != "eth1" || got[1].PublicAddress != "2001:4860:4860::8888" || got[1].Family != "ipv6" {
		t.Fatalf("unexpected second candidate: %+v", got[1])
	}
	if got[2].Address != "198.35.26.96" || got[2].Interface != "eth0" || got[2].PublicAddress != "198.35.26.96" {
		t.Fatalf("unexpected third candidate: %+v", got[2])
	}
	if got[3].Address != "10.0.0.10" || got[3].Interface != "eth0" || got[3].PublicAddress != "93.184.216.34" {
		t.Fatalf("unexpected fourth candidate: %+v", got[3])
	}
}

func TestListenAddressCandidatesAnnotatesSingleNATAndFallsBackWhenNoInterfaces(t *testing.T) {
	natAgent := core.Agent{
		Metrics: core.HostMetrics{
			PublicIPv4:        "198.35.26.96",
			PublicIPv4Source:  core.PublicIPProbeSourceAgent,
			NetworkInterfaces: []core.HostNetworkInterface{{Name: "ens3", Addresses: []string{"10.10.0.5"}}},
		},
	}
	got := ListenAddressCandidates(natAgent)
	if len(got) != 1 || got[0].Address != "10.10.0.5" || got[0].PublicAddress != "198.35.26.96" {
		t.Fatalf("expected single NAT local IP annotated with probed public IP, got %+v", got)
	}

	probeOnly := core.Agent{
		Metrics: core.HostMetrics{
			PublicIPv4:       "93.184.216.34",
			PublicIPv4Source: core.PublicIPProbeSourceAgent,
			PublicIPv6:       "2001:4860:4860::8888",
			PublicIPv6Source: core.PublicIPProbeSourceControlPlane,
		},
	}
	fallback := ListenAddressCandidates(probeOnly)
	if len(fallback) != 2 || fallback[0].Address != "93.184.216.34" || fallback[0].Source != "probe" || fallback[1].Address != "2001:4860:4860::8888" {
		t.Fatalf("expected probe fallback when interfaces absent, got %+v", fallback)
	}

	hostnameOnly := core.Agent{
		Labels: map[string]string{"client_address": "vpn.example.test"},
	}
	if empty := ListenAddressCandidates(hostnameOnly); empty == nil || len(empty) != 0 {
		t.Fatalf("expected non-nil empty candidates for hostname-only agent, got %#v", empty)
	}
}

func TestResolveListenModeDefaultsWildcardAndSelectsAgentFamilies(t *testing.T) {
	xrayVLESS, ok := FindProtocol(core.EngineXray, ProtocolVLESS)
	if !ok {
		t.Fatal("missing xray vless protocol")
	}
	ssRust, ok := FindProtocol(core.EngineShadowsocksRust, ProtocolSS2022)
	if !ok {
		t.Fatal("missing ss-rust ss2022 protocol")
	}
	agent := core.Agent{
		Metrics: core.HostMetrics{
			NetworkInterfaces: []core.HostNetworkInterface{
				{Name: "eth0", Addresses: []string{"198.35.26.96", "2001:4860:4860::8888"}},
			},
		},
	}
	if got, err := ResolveListenMode(agent, xrayVLESS, ""); err != nil || got != "0.0.0.0" {
		t.Fatalf("expected xray default wildcard 0.0.0.0, got %q %v", got, err)
	}
	if got, err := ResolveListenMode(agent, ssRust, ListenModeWildcard); err != nil || got != "::" {
		t.Fatalf("expected ss-rust wildcard ::, got %q %v", got, err)
	}
	if got, err := ResolveListenMode(agent, xrayVLESS, ListenModeAgent); err != nil || got != "198.35.26.96" {
		t.Fatalf("expected agent primary IPv4, got %q %v", got, err)
	}
	if got, err := ResolveListenMode(agent, xrayVLESS, ListenModeAgentIPv6); err != nil || got != "2001:4860:4860::8888" {
		t.Fatalf("expected agent IPv6, got %q %v", got, err)
	}
	if _, err := ResolveListenMode(core.Agent{}, xrayVLESS, ListenModeAgentIPv4); !errors.Is(err, ErrInvalidPlanInput) {
		t.Fatalf("expected ErrInvalidPlanInput when no agent IPv4 exists, got %v", err)
	}
	if _, err := ResolveListenMode(agent, xrayVLESS, "invalid"); !errors.Is(err, ErrInvalidPlanInput) {
		t.Fatalf("expected ErrInvalidPlanInput for unknown listen_mode, got %v", err)
	}
}

func TestClientDialAddressMatchesSpecificBoundListenIP(t *testing.T) {
	agent := core.Agent{
		Metrics: core.HostMetrics{
			PublicIPv4:       "93.184.216.34",
			PublicIPv4Source: core.PublicIPProbeSourceAgent,
			NetworkInterfaces: []core.HostNetworkInterface{
				{Name: "eth0", Addresses: []string{"10.0.0.10", "10.0.0.11", "2001:4860:4860::8888"}},
			},
			PublicIPBindings: []core.PublicIPBinding{
				{Address: "93.184.216.34", LocalAddress: "10.0.0.10"},
				{Address: "198.35.26.96", LocalAddress: "10.0.0.11"},
			},
		},
	}
	candidates := ClientAddressCandidates(agent)

	// Wildcard listen still uses the primary candidate.
	addr, _, _ := ClientDialAddress(core.EngineXray, Input{Listen: "0.0.0.0", Port: 443}, candidates, nil)
	if addr != "93.184.216.34" {
		t.Fatalf("expected wildcard listen to use primary address, got %q", addr)
	}
	// Specific NAT local listen resolves to its paired public IP.
	addr, _, _ = ClientDialAddress(core.EngineXray, Input{Listen: "10.0.0.11", Port: 443}, candidates, nil)
	if addr != "198.35.26.96" {
		t.Fatalf("expected NAT local listen 10.0.0.11 to dial 198.35.26.96, got %q", addr)
	}
	// Specific public IPv6 listen resolves to that IPv6 address instead of primary IPv4.
	addr, _, _ = ClientDialAddress(core.EngineXray, Input{Listen: "2001:4860:4860::8888", Port: 443}, candidates, nil)
	if addr != "2001:4860:4860::8888" {
		t.Fatalf("expected IPv6 listen to dial IPv6, got %q", addr)
	}
	// Explicit manual client_address override still wins.
	addr, _, overridden := ClientDialAddress(core.EngineXray, Input{Listen: "10.0.0.11", Port: 443, ClientAddress: "edge.example.test"}, candidates, nil)
	if addr != "edge.example.test" || !overridden {
		t.Fatalf("expected explicit client_address override to win, got %q overridden=%v", addr, overridden)
	}
}

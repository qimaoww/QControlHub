package netpolicy

import (
	"slices"
	"testing"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestResolveNodeIPsKeepsOnlyUsableProbedExits(t *testing.T) {
	const first = "2001:4860:4860::8888"
	const second = "2001:4860:4860::8844"
	metrics := core.HostMetrics{
		PublicIPv6: first, PublicIPv6Source: core.PublicIPProbeSourceControlPlane,
		NetworkInterfaces: []core.HostNetworkInterface{{Name: "eth0", Addresses: []string{first, second, "fd00::1", "8.8.8.8"}}},
		PublicIPBindings: []core.PublicIPBinding{
			{Address: first, LocalAddress: first},
			{Address: second, LocalAddress: second},
			{Address: second, LocalAddress: "fd00::1"},
			{Address: "2001:4860:4860::64", LocalAddress: "fd00::2"},
			{Address: "fd00::1", LocalAddress: "fd00::1"},
		},
	}
	labels := map[string]string{core.NodeIPModeLabel: core.NodeIPModeProbe}
	want := []core.NodeIP{{Address: first, Source: "probe"}, {Address: second, Source: "probe"}}
	if got := ResolveNodeIPs(metrics, labels); !slices.Equal(got, want) {
		t.Fatalf("unexpected candidates: %+v", got)
	}
	metrics.ObservedPublicIP = "9.9.9.9"
	if got := ResolveNodeIPs(metrics, nil); !slices.Equal(got, want) {
		t.Fatalf("automatic monitoring inferred an unprobed address: %+v", got)
	}
	configured := map[string]string{core.NodeIPModeLabel: core.NodeIPModeInterface, core.NodeIPInterfaceLabel: "eth0"}
	if got := ResolveNodeIPs(metrics, configured); len(got) != 2 || got[0].Address != "8.8.8.8" || got[0].Source != "interface" {
		t.Fatalf("explicit interface selection lost: %+v", got)
	}
	metrics.NetworkInterfaces[0].Addresses = []string{first}
	if got := ResolveNodeIPs(metrics, labels); !slices.Equal(got, want[:1]) {
		t.Fatalf("retained a dead source: %+v", got)
	}
}

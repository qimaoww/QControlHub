package store

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestEncodeHeartbeatMetricsValidatesAndServerStamps(t *testing.T) {
	t.Parallel()
	receivedAt := time.Date(2026, 7, 31, 5, 0, 0, 0, time.UTC)
	encoded, err := encodeHeartbeatMetrics(&core.HostMetrics{
		CollectedAt: time.Unix(1, 0), CPUAvailable: true, CPUPercent: 23.5,
		MemoryAvailable: true, MemoryUsedBytes: 2 << 30, MemoryTotalBytes: 4 << 30,
		DiskAvailable: true, DiskUsedBytes: 10 << 30, DiskTotalBytes: 20 << 30,
		NetworkAvailable: true, NetworkRXBytes: 1000, NetworkTXBytes: 500, NetworkRXBPS: 20, NetworkTXBPS: 10,
		NetworkInterfaces: []core.HostNetworkInterface{{Name: "eth0", Addresses: []string{"192.0.2.20"}}},
		ObservedPublicIP:  "::ffff:93.184.216.34",
	}, receivedAt)
	if err != nil {
		t.Fatal(err)
	}
	var decoded core.HostMetrics
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.CollectedAt.Equal(receivedAt) || decoded.CPUPercent != 23.5 || decoded.MemoryUsedBytes != 2<<30 || len(decoded.NetworkInterfaces) != 1 || decoded.ObservedPublicIP != "93.184.216.34" {
		t.Fatalf("encoded metrics = %+v", decoded)
	}

	invalid := []core.HostMetrics{
		{CPUAvailable: true, CPUPercent: math.NaN()},
		{CPUAvailable: true, CPUPercent: 101},
		{MemoryAvailable: true, MemoryUsedBytes: 2, MemoryTotalBytes: 1},
		{DiskAvailable: true, DiskUsedBytes: 1, DiskTotalBytes: 0},
		{NetworkAvailable: true, NetworkRXBPS: maxReportedMetricBytes + 1},
		{NetworkInterfaces: []core.HostNetworkInterface{{Name: "../eth0", Addresses: []string{"192.0.2.20"}}}},
		{NetworkInterfaces: []core.HostNetworkInterface{{Name: "eth0", Addresses: []string{"0.0.0.0"}}}},
		{ObservedPublicIP: "10.0.0.8"},
		{ObservedPublicIP: "100.64.0.8"},
		{ObservedPublicIP: "192.0.2.8"},
		{ObservedPublicIP: "198.18.0.8"},
		{ObservedPublicIP: "198.51.100.8"},
		{ObservedPublicIP: "203.0.113.8"},
		{ObservedPublicIP: "2001:db8::8"},
		{ObservedPublicIP: "not-an-address"},
		{PublicIPv4: "2606:4700:4700::1111"},
		{PublicIPv4: "10.0.0.8"},
		{PublicIPv4: "203.0.113.8"},
		{PublicIPv4: "not-an-address"},
		{PublicIPv6: "93.184.216.34"},
		{PublicIPv6: "::ffff:93.184.216.34"},
		{PublicIPv6: "fc00::8"},
		{PublicIPv6: "2001:db8::8"},
		{PublicIPv6: "not-an-address"},
		{PublicIPv4: "93.184.216.34", PublicIPv4Source: "unknown-source"},
	}
	for _, metrics := range invalid {
		if _, err := encodeHeartbeatMetrics(&metrics, receivedAt); err == nil {
			t.Errorf("encodeHeartbeatMetrics(%+v) unexpectedly succeeded", metrics)
		}
	}
}

func TestEncodeHeartbeatMetricsAcceptsDualStackProbedAddresses(t *testing.T) {
	t.Parallel()
	receivedAt := time.Date(2026, 7, 31, 5, 0, 0, 0, time.UTC)
	encoded, err := encodeHeartbeatMetrics(&core.HostMetrics{
		ObservedPublicIP: "93.184.216.34",
		PublicIPv4:       "198.35.26.96",
	}, receivedAt)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) == "" {
		t.Fatal("expected encoded payload")
	}
	encoded, err = encodeHeartbeatMetrics(&core.HostMetrics{
		PublicIPv6: "2001:4860:4860::8888", PublicIPv6Source: core.PublicIPProbeSourceControlPlane,
	}, receivedAt)
	if err != nil {
		t.Fatal(err)
	}
	var decoded core.HostMetrics
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.PublicIPv6 != "2001:4860:4860::8888" || decoded.PublicIPv6Source != core.PublicIPProbeSourceControlPlane || decoded.PublicIPv4 != "" {
		t.Fatalf("encoded probed addresses = %+v", decoded)
	}
	// Older Agents never probe; empty fields must keep encoding successfully.
	if _, err := encodeHeartbeatMetrics(&core.HostMetrics{}, receivedAt); err != nil {
		t.Fatal(err)
	}
}

func TestEncodeHeartbeatMetricsClearsCloudflareProbes(t *testing.T) {
	t.Parallel()
	receivedAt := time.Date(2026, 8, 24, 5, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name    string
		metrics core.HostMetrics
	}{
		{name: "IPv4", metrics: core.HostMetrics{PublicIPv4: "172.69.135.152"}},
		{name: "IPv6", metrics: core.HostMetrics{PublicIPv6: "2400:cb00::1"}},
		{name: "mapped IPv4", metrics: core.HostMetrics{PublicIPv4: "::ffff:172.69.135.152"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			encoded, err := encodeHeartbeatMetrics(&test.metrics, receivedAt)
			if err != nil {
				t.Fatalf("encode relay probe: %v", err)
			}
			var decoded core.HostMetrics
			if err := json.Unmarshal(encoded, &decoded); err != nil {
				t.Fatalf("decode cleared relay probe: %v", err)
			}
			if decoded.PublicIPv4 != "" || decoded.PublicIPv6 != "" {
				t.Fatalf("relay probe was persisted: %+v", decoded)
			}
		})
	}

	encoded, err := encodeHeartbeatMetrics(&core.HostMetrics{PublicIPv4: "93.184.216.34", PublicIPv6: "2001:4860:4860::8888"}, receivedAt)
	if err != nil {
		t.Fatalf("encode genuine probes: %v", err)
	}
	var decoded core.HostMetrics
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("decode genuine probes: %v", err)
	}
	if decoded.PublicIPv4 != "93.184.216.34" || decoded.PublicIPv6 != "2001:4860:4860::8888" {
		t.Fatalf("genuine probes were not retained: %+v", decoded)
	}
}

func TestPublicIPBindingValidationAndTrust(t *testing.T) {
	ipv4 := core.PublicIPBinding{Address: "198.35.26.96", LocalAddress: "10.0.0.2"}
	ipv6 := core.PublicIPBinding{Address: "2001:4860:4860::8888", LocalAddress: "fd00::2"}
	m := core.HostMetrics{PublicIPBindings: []core.PublicIPBinding{ipv4, ipv6}}
	sample := m
	applyPublicIPProbeTrust(&sample, PublicIPProbeTrust{ControlPlaneIPv6: true})
	if len(sample.PublicIPBindings) != 1 || sample.PublicIPBindings[0] != ipv6 || m.PublicIPBindings[0] != ipv4 {
		t.Fatal("managed checks crossed trust or snapshot boundaries")
	}
	applyPublicIPProbeTrust(&sample, PublicIPProbeTrust{})
	if len(sample.PublicIPBindings) != 0 {
		t.Fatal("stale bindings retained")
	}
	for _, bad := range []core.PublicIPBinding{
		{Address: "10.0.0.1", LocalAddress: "10.0.0.1"},
		{Address: "172.69.135.152", LocalAddress: "10.0.0.2"},
		{Address: ipv6.Address, LocalAddress: ipv4.LocalAddress},
		{Address: ipv4.Address, LocalAddress: "127.0.0.1"},
	} {
		if _, err := encodeHeartbeatMetrics(&core.HostMetrics{PublicIPBindings: []core.PublicIPBinding{bad}}, time.Now()); err == nil {
			t.Errorf("accepted invalid binding %+v", bad)
		}
	}
}

func TestSharedNodeIPsHidePrivateProbeBindings(t *testing.T) {
	agent := core.Agent{OwnerID: "owner", Metrics: core.HostMetrics{
		PublicIPv4:        "8.8.8.8",
		NetworkInterfaces: []core.HostNetworkInterface{{Name: "eth0", Addresses: []string{"10.0.0.2"}}},
		PublicIPBindings:  []core.PublicIPBinding{{Address: "9.9.9.9", LocalAddress: "10.0.0.2"}},
	}}
	scopeAgentPresentation(WithConfigScope(t.Context(), "recipient", false), &agent)
	if len(agent.NodeIPs) != 2 || agent.NodeIPs[1].Address != "9.9.9.9" {
		t.Fatalf("public observations lost: %+v", agent.NodeIPs)
	}
	if len(agent.Metrics.NetworkInterfaces) != 0 || len(agent.Metrics.PublicIPBindings) != 0 {
		t.Fatal("private probe bindings exposed to a shared user")
	}
}

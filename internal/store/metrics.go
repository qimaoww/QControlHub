package store

import (
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/authn"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/netpolicy"
)

const maxReportedMetricBytes = uint64(1 << 60)

// PublicIPProbeTrust describes which managed probe results the currently
// authenticated WSS session is entitled to report. It deliberately is not
// derived from the Agent row: persisted features can belong to an older
// connection.
type PublicIPProbeTrust struct {
	ControlPlaneIPv4 bool
	ControlPlaneIPv6 bool
}

func applyPublicIPProbeTrust(metrics *core.HostMetrics, trust PublicIPProbeTrust) {
	if metrics == nil {
		return
	}
	if strings.TrimSpace(metrics.PublicIPv4Source) == core.PublicIPProbeSourceControlPlane && !trust.ControlPlaneIPv4 {
		metrics.PublicIPv4 = ""
		metrics.PublicIPv4Source = ""
		metrics.PublicIPv4ObservedAt, metrics.PublicIPv4ChangedAt = time.Time{}, time.Time{}
	}
	if strings.TrimSpace(metrics.PublicIPv6Source) == core.PublicIPProbeSourceControlPlane && !trust.ControlPlaneIPv6 {
		metrics.PublicIPv6 = ""
		metrics.PublicIPv6Source = ""
		metrics.PublicIPv6ObservedAt, metrics.PublicIPv6ChangedAt = time.Time{}, time.Time{}
	}
	if len(metrics.PublicIPBindings) > 0 && (!trust.ControlPlaneIPv4 || !trust.ControlPlaneIPv6) {
		metrics.PublicIPBindings = slices.DeleteFunc(slices.Clone(metrics.PublicIPBindings), func(b core.PublicIPBinding) bool {
			if strings.Contains(b.Address, ":") {
				return !trust.ControlPlaneIPv6
			}
			return !trust.ControlPlaneIPv4
		})
	}
}

func encodeHeartbeatMetrics(input *core.HostMetrics, receivedAt time.Time) ([]byte, error) {
	if input == nil {
		return nil, nil
	}
	metrics := *input
	if metrics.ClockSync != nil {
		status := *metrics.ClockSync
		if status.Status != "synchronized" && status.Status != "unsynchronized" && status.Status != "unavailable" {
			status.Status = "unavailable"
			status.OffsetMilliseconds = nil
		}
		if status.OffsetMilliseconds != nil && (math.IsNaN(*status.OffsetMilliseconds) || math.IsInf(*status.OffsetMilliseconds, 0) || math.Abs(*status.OffsetMilliseconds) > 1_000_000) {
			status.OffsetMilliseconds = nil
		}
		if status.CheckedAt.After(receivedAt.Add(30 * time.Second)) {
			status.CheckedAt = receivedAt.UTC()
		} else if !status.CheckedAt.IsZero() {
			status.CheckedAt = status.CheckedAt.UTC()
		}
		metrics.ClockSync = &status
	}
	if metrics.BBR != nil {
		status := *metrics.BBR
		encoded, err := json.Marshal(status)
		if err != nil || len(encoded) > 32<<10 || len(status.Parameters) > 32 || len(status.ConfiguredParameters) > 16 || len(status.Qdiscs) > 256 || len(status.AvailableAlgorithms) > 64 {
			return nil, errors.New("agent reported oversized system TCP status")
		}
		// Both timestamps come from the same Agent clock. When it is skewed,
		// preserve the age of a cached TCP reading relative to the host sample.
		// A compact push without BBR still keeps the original stored timestamp.
		if !input.CollectedAt.IsZero() && !status.CollectedAt.IsZero() && receivedAt.Sub(input.CollectedAt).Abs() > 30*time.Second {
			age := max(input.CollectedAt.Sub(status.CollectedAt), 0)
			status.CollectedAt = receivedAt.Add(-age).UTC()
		} else if status.CollectedAt.After(receivedAt.Add(30 * time.Second)) {
			status.CollectedAt = receivedAt.UTC()
		}
		metrics.BBR = &status
	}
	metrics.NetworkSampledAt = time.Time{}
	if metrics.NetworkRateAvailable != nil && *metrics.NetworkRateAvailable && metrics.NetworkAvailable {
		sampled := input.CollectedAt
		if !sampled.IsZero() && !sampled.After(receivedAt.Add(30*time.Second)) && receivedAt.Sub(sampled) <= 2*time.Minute {
			metrics.NetworkSampledAt = sampled.UTC()
		} else {
			valid := false
			metrics.NetworkRateAvailable = &valid
		}
	}
	metrics.CollectedAt = receivedAt.UTC()
	if metrics.CPUCores < 0 {
		return nil, errors.New("agent reported invalid CPU core count")
	}
	if metrics.CPUAvailable {
		if math.IsNaN(metrics.CPUPercent) || math.IsInf(metrics.CPUPercent, 0) || metrics.CPUPercent < 0 || metrics.CPUPercent > 100 {
			return nil, errors.New("agent reported invalid CPU usage")
		}
	} else {
		metrics.CPUPercent = 0
	}
	if metrics.MemoryAvailable {
		if metrics.MemoryTotalBytes == 0 || metrics.MemoryTotalBytes > maxReportedMetricBytes || metrics.MemoryUsedBytes > metrics.MemoryTotalBytes {
			return nil, errors.New("agent reported invalid memory usage")
		}
	} else {
		metrics.MemoryUsedBytes, metrics.MemoryTotalBytes = 0, 0
	}
	if metrics.DiskAvailable {
		if metrics.DiskTotalBytes == 0 || metrics.DiskTotalBytes > maxReportedMetricBytes || metrics.DiskUsedBytes > metrics.DiskTotalBytes {
			return nil, errors.New("agent reported invalid disk usage")
		}
	} else {
		metrics.DiskUsedBytes, metrics.DiskTotalBytes = 0, 0
	}
	if metrics.NetworkAvailable {
		if metrics.NetworkRXBytes > maxReportedMetricBytes || metrics.NetworkTXBytes > maxReportedMetricBytes || metrics.NetworkRXBPS > maxReportedMetricBytes || metrics.NetworkTXBPS > maxReportedMetricBytes {
			return nil, errors.New("agent reported invalid network usage")
		}
	} else {
		metrics.NetworkRXBytes, metrics.NetworkTXBytes, metrics.NetworkRXBPS, metrics.NetworkTXBPS = 0, 0, 0, 0
	}
	if len(metrics.NetworkInterfaces) > 16 {
		return nil, errors.New("agent reported too many network interfaces")
	}
	for _, networkInterface := range metrics.NetworkInterfaces {
		if !validReportedInterfaceName(networkInterface.Name) || len(networkInterface.Addresses) == 0 || len(networkInterface.Addresses) > 2*core.MaxPublicIPBindingsPerFamily {
			return nil, errors.New("agent reported invalid network interface")
		}
		for _, address := range networkInterface.Addresses {
			ip := net.ParseIP(strings.TrimSpace(address))
			if ip == nil || !ip.IsGlobalUnicast() || ip.IsUnspecified() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
				return nil, errors.New("agent reported invalid network interface address")
			}
		}
	}
	if value := strings.TrimSpace(metrics.ObservedPublicIP); value != "" {
		metrics.ObservedPublicIP = authn.NormalizePublicIP(value)
		if metrics.ObservedPublicIP == "" {
			return nil, errors.New("control plane observed invalid public agent address")
		}
	} else {
		metrics.ObservedPublicIP = ""
	}
	if err := validateProbedPublicAddress(&metrics.PublicIPv4, &metrics.PublicIPv4Source, true); err != nil {
		return nil, err
	}
	if err := validateProbedPublicAddress(&metrics.PublicIPv6, &metrics.PublicIPv6Source, false); err != nil {
		return nil, err
	}
	if err := validateProbeBindings(metrics); err != nil {
		return nil, err
	}
	return json.Marshal(metrics)
}

func validateProbeBindings(m core.HostMetrics) error {
	if len(m.PublicIPBindings) > 2*core.MaxPublicIPBindingsPerFamily {
		return errors.New("agent reported too many public IP bindings")
	}
	var counts [2]int
	for _, binding := range m.PublicIPBindings {
		ip, err := core.DiagnosticAddress(binding.Address)
		if err != nil || !netpolicy.IsPublicAddress(ip) || netpolicy.IsCloudflareAddress(ip) || ip.String() != binding.Address {
			return errors.New("agent reported an invalid bound public IP")
		}
		local, err := core.DiagnosticAddress(binding.LocalAddress)
		if err != nil || local.Is4() != ip.Is4() || local.String() != binding.LocalAddress {
			return errors.New("agent reported an invalid public IP bind address")
		}
		family := 0
		if ip.Is6() {
			family = 1
		}
		counts[family]++
		if counts[family] > core.MaxPublicIPBindingsPerFamily {
			return errors.New("agent reported too many public IP bindings")
		}
	}
	return nil
}

// validateProbedPublicAddress normalizes an Agent-probed egress address and
// verifies it belongs to the expected family. Empty stays empty so older
// Agents that never probe keep working.
func validateProbedPublicAddress(value, source *string, wantIPv4 bool) error {
	if strings.TrimSpace(*value) == "" {
		*value = ""
		*source = ""
		return nil
	}
	*source = strings.TrimSpace(*source)
	if *source != "" && *source != core.PublicIPProbeSourceAgent && *source != core.PublicIPProbeSourceControlPlane {
		return errors.New("agent reported an invalid public IP probe source")
	}
	normalized := authn.NormalizePublicIP(*value)
	if normalized == "" {
		return errors.New("agent reported an invalid probed public address")
	}
	address, err := netip.ParseAddr(normalized)
	if err != nil || address.Is4() != wantIPv4 {
		if wantIPv4 {
			return errors.New("agent reported a non-IPv4 public IPv4 address")
		}
		return errors.New("agent reported a non-IPv6 public IPv6 address")
	}
	if netpolicy.IsCloudflareAddress(address) {
		// A relay can be globally routable but is not the Agent's egress. Clear
		// it so callers retain the interface or verified-WSS fallback instead of
		// rejecting the entire heartbeat/metrics update or surfacing the relay.
		*value = ""
		*source = ""
		return nil
	}
	*value = normalized
	return nil
}

func validReportedInterfaceName(name string) bool {
	if name == "" || name == "lo" || len(name) > 64 || strings.ContainsAny(name, "/\\\x00") {
		return false
	}
	for _, character := range name {
		if (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') || (character >= '0' && character <= '9') || strings.ContainsRune("_.:-", character) {
			continue
		}
		return false
	}
	return true
}

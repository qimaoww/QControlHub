package core

import (
	"slices"
	"time"
)

type HostMetrics struct {
	BBR                  *SystemBBRStatus       `json:"bbr,omitempty"`
	ClockSync            *ClockSyncStatus       `json:"clock_sync,omitempty"`
	CollectedAt          time.Time              `json:"collected_at"`
	CPUCores             int32                  `json:"cpu_cores,omitempty"`
	CPUAvailable         bool                   `json:"cpu_available"`
	CPUPercent           float64                `json:"cpu_percent"`
	MemoryAvailable      bool                   `json:"memory_available"`
	MemoryUsedBytes      uint64                 `json:"memory_used_bytes"`
	MemoryTotalBytes     uint64                 `json:"memory_total_bytes"`
	DiskAvailable        bool                   `json:"disk_available"`
	DiskUsedBytes        uint64                 `json:"disk_used_bytes"`
	DiskTotalBytes       uint64                 `json:"disk_total_bytes"`
	NetworkSampledAt     time.Time              `json:"network_sampled_at,omitempty"`
	NetworkRateAvailable *bool                  `json:"network_rate_available,omitempty"`
	NetworkAvailable     bool                   `json:"network_available"`
	NetworkRXBytes       uint64                 `json:"network_rx_bytes"`
	NetworkTXBytes       uint64                 `json:"network_tx_bytes"`
	NetworkRXBPS         uint64                 `json:"network_rx_bps"`
	NetworkTXBPS         uint64                 `json:"network_tx_bps"`
	NetworkInterfaces    []HostNetworkInterface `json:"network_interfaces,omitzero"` // nil preserves the previous snapshot; [] clears it.
	// ObservedPublicIP is assigned by the control plane from the authenticated
	// WSS source. Agent-provided values are never trusted. It only ever
	// reflects the address family the WSS connection itself used.
	ObservedPublicIP string `json:"observed_public_ip,omitempty"`
	// PublicIPv4 and PublicIPv6 are the egress addresses the Agent probed
	// outbound over each family. Together with ObservedPublicIP they close the
	// single-family blind spot: a node that connects over IPv4 still reports
	// its routable IPv6, and vice versa.
	PublicIPv4 string `json:"public_ipv4,omitempty"`
	PublicIPv6 string `json:"public_ipv6,omitempty"`
	// PublicIPBindings supplements the default egress addresses on multi-IP
	// nodes. Only a successful, source-bound observation can add an entry.
	PublicIPBindings []PublicIPBinding `json:"public_ip_bindings,omitzero"`
	// Probe sources are fixed audit enums and never contain endpoint URLs.
	PublicIPv4Source     string    `json:"public_ipv4_source,omitempty"`
	PublicIPv6Source     string    `json:"public_ipv6_source,omitempty"`
	PublicIPv4ObservedAt time.Time `json:"public_ipv4_observed_at,omitzero"`
	PublicIPv6ObservedAt time.Time `json:"public_ipv6_observed_at,omitzero"`
	PublicIPv4ChangedAt  time.Time `json:"public_ipv4_changed_at,omitzero"`
	PublicIPv6ChangedAt  time.Time `json:"public_ipv6_changed_at,omitzero"`
}

type ClockSyncStatus struct {
	Status             string    `json:"status"`
	OffsetMilliseconds *float64  `json:"offset_milliseconds,omitempty"`
	CheckedAt          time.Time `json:"checked_at,omitempty"`
}

// Bound checks share one deadline. Cap work independently of the number of NICs.
const MaxPublicIPBindingsPerFamily = 16

type PublicIPBinding struct {
	Address      string `json:"address"`
	LocalAddress string `json:"local_address"`
}

// HostNetworkInterface describes addresses assigned to an interface that
// carries a default route. Agents only report usable unicast addresses; the
// control plane never needs wildcard, loopback, multicast or link-local
// addresses to generate client connection details.
type HostNetworkInterface struct {
	Name      string   `json:"name"`
	Addresses []string `json:"addresses,omitempty"`
}

func HasInterfaceAddress(interfaces []HostNetworkInterface, address string) bool {
	for _, iface := range interfaces {
		if slices.Contains(iface.Addresses, address) {
			return true
		}
	}
	return false
}

// MetricSample is one historical resource sample recorded for an agent.
// Rates are stored in bytes per second and percentages as 0-100 values.
type MetricSample struct {
	SampledAt     time.Time `json:"sampled_at"`
	CPUPercent    float64   `json:"cpu_percent"`
	MemoryPercent float64   `json:"memory_percent"`
	RXRateBPS     uint64    `json:"rx_rate_bps"`
	TXRateBPS     uint64    `json:"tx_rate_bps"`

	// Legacy samples predate availability flags and capacity measurements.
	// Do not substitute the node's current hardware for missing history.
	CPUCores             int32   `json:"cpu_cores,omitempty"`
	CPUAvailable         *bool   `json:"cpu_available,omitempty"`
	MemoryAvailable      *bool   `json:"memory_available,omitempty"`
	MemoryUsedBytes      *uint64 `json:"memory_used_bytes,omitempty"`
	MemoryTotalBytes     *uint64 `json:"memory_total_bytes,omitempty"`
	DiskUsedBytes        *uint64 `json:"disk_used_bytes,omitempty"`
	DiskTotalBytes       *uint64 `json:"disk_total_bytes,omitempty"`
	NetworkRateAvailable *bool   `json:"network_rate_available,omitempty"`
	NetworkRXBytes       *uint64 `json:"network_rx_bytes,omitempty"`
	NetworkTXBytes       *uint64 `json:"network_tx_bytes,omitempty"`
}

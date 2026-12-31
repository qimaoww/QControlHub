package api

import (
	"slices"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

const (
	wsIdleControlReconcileInterval = 10 * time.Second
	wsInboundGlobalRatePerSec      = 40.0
	wsInboundGlobalBurst           = 120.0
	wsInboundTelemetryRatePerSec   = 2.5
	wsInboundTelemetryBurst        = 10.0
	wsMaxDroppedTelemetryFrames    = 25
	wsMaxUnchangedMetricsKeepalive = 5 * time.Second
	wsMaxIdleTrafficKeepalive      = 30 * time.Second
)

type wsRateBucket struct {
	rate       float64
	burst      float64
	tokens     float64
	lastRefill time.Time
}

func newWSRateBucket(ratePerSecond, burst float64, now time.Time) wsRateBucket {
	return wsRateBucket{
		rate:       ratePerSecond,
		burst:      burst,
		tokens:     burst,
		lastRefill: now,
	}
}

func (b *wsRateBucket) allow(now time.Time) bool {
	if now.After(b.lastRefill) {
		b.tokens += now.Sub(b.lastRefill).Seconds() * b.rate
		if b.tokens > b.burst {
			b.tokens = b.burst
		}
		b.lastRefill = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func buildAgentSessionPolicy(baseProbe core.PublicIPProbeConfig, settings core.PanelSettings) (core.AgentPolicy, core.PublicIPProbeConfig) {
	policy := settings.AgentPolicy()
	probe := baseProbe
	probe.IntervalSeconds = uint32(settings.PublicIPProbeIntervalSeconds)
	return policy, probe
}

func compatibleAgentPolicy(policy core.AgentPolicy, shortMetricsIntervals bool) core.AgentPolicy {
	if !shortMetricsIntervals && (policy.MetricsIntervalSeconds == 2 || policy.MetricsIntervalSeconds == 3) {
		// Older Agents reject unfamiliar intervals and disconnect. Use the
		// next slower supported interval without changing the saved preference.
		policy.MetricsIntervalSeconds = 5
	}
	return policy
}

func sameHTTPChallenges(a, b []core.HTTPChallenge) bool {
	if len(a) != len(b) {
		return false
	}
	return slices.EqualFunc(a, b, func(left, right core.HTTPChallenge) bool {
		return left.OrderID == right.OrderID &&
			left.Domain == right.Domain &&
			left.Token == right.Token &&
			left.Value == right.Value &&
			left.ExpiresAt.Equal(right.ExpiresAt)
	})
}

func sameHostMetricsSnapshot(prev, cur core.HostMetrics) bool {
	if prev.CollectedAt.IsZero() != cur.CollectedAt.IsZero() ||
		prev.CPUCores != cur.CPUCores ||
		prev.CPUAvailable != cur.CPUAvailable ||
		prev.CPUPercent != cur.CPUPercent ||
		prev.MemoryAvailable != cur.MemoryAvailable ||
		prev.MemoryUsedBytes != cur.MemoryUsedBytes ||
		prev.MemoryTotalBytes != cur.MemoryTotalBytes ||
		prev.DiskAvailable != cur.DiskAvailable ||
		prev.DiskUsedBytes != cur.DiskUsedBytes ||
		prev.DiskTotalBytes != cur.DiskTotalBytes ||
		!sameBoolPtr(prev.NetworkRateAvailable, cur.NetworkRateAvailable) ||
		prev.NetworkAvailable != cur.NetworkAvailable ||
		prev.NetworkRXBytes != cur.NetworkRXBytes ||
		prev.NetworkTXBytes != cur.NetworkTXBytes ||
		prev.NetworkRXBPS != cur.NetworkRXBPS ||
		prev.NetworkTXBPS != cur.NetworkTXBPS ||
		prev.ObservedPublicIP != cur.ObservedPublicIP ||
		prev.PublicIPv4 != cur.PublicIPv4 ||
		prev.PublicIPv6 != cur.PublicIPv6 ||
		!slices.Equal(prev.PublicIPBindings, cur.PublicIPBindings) ||
		!prev.PublicIPv4ObservedAt.Equal(cur.PublicIPv4ObservedAt) || !prev.PublicIPv6ObservedAt.Equal(cur.PublicIPv6ObservedAt) ||
		!prev.PublicIPv4ChangedAt.Equal(cur.PublicIPv4ChangedAt) || !prev.PublicIPv6ChangedAt.Equal(cur.PublicIPv6ChangedAt) ||
		prev.PublicIPv4Source != cur.PublicIPv4Source ||
		prev.PublicIPv6Source != cur.PublicIPv6Source {
		return false
	}
	if cur.BBR != nil && !sameSystemBBRStatus(prev.BBR, cur.BBR) {
		return false
	}
	if cur.ClockSync != nil && !sameClockSyncStatus(prev.ClockSync, cur.ClockSync) {
		return false
	}
	if cur.NetworkInterfaces != nil && !sameHostNetworkInterfaces(prev.NetworkInterfaces, cur.NetworkInterfaces) {
		return false
	}
	return true
}

func mergeCompactHostMetrics(prev *core.HostMetrics, cur core.HostMetrics) *core.HostMetrics {
	merged := cur
	if prev != nil {
		if merged.BBR == nil && prev.BBR != nil {
			merged.BBR = prev.BBR
		}
		if merged.ClockSync == nil && prev.ClockSync != nil {
			merged.ClockSync = prev.ClockSync
		}
		if merged.NetworkInterfaces == nil && prev.NetworkInterfaces != nil {
			merged.NetworkInterfaces = prev.NetworkInterfaces
		}
	}
	if merged.NetworkInterfaces != nil {
		copied := make([]core.HostNetworkInterface, len(merged.NetworkInterfaces))
		for i, iface := range merged.NetworkInterfaces {
			copied[i] = core.HostNetworkInterface{
				Name:      iface.Name,
				Addresses: slices.Clone(iface.Addresses),
			}
		}
		merged.NetworkInterfaces = copied
	}
	return &merged
}

func sameBoolPtr(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameStringMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func sameSystemBBRStatus(a, b *core.SystemBBRStatus) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.CollectedAt.Equal(b.CollectedAt) &&
		a.Available == b.Available &&
		a.KernelRelease == b.KernelRelease &&
		a.CongestionControl == b.CongestionControl &&
		slices.Equal(a.AvailableAlgorithms, b.AvailableAlgorithms) &&
		a.DefaultQdisc == b.DefaultQdisc &&
		sameStringMap(a.Parameters, b.Parameters) &&
		slices.Equal(a.Qdiscs, b.Qdiscs) &&
		a.QdiscError == b.QdiscError &&
		a.Persistence == b.Persistence &&
		a.ConfiguredAlgorithm == b.ConfiguredAlgorithm &&
		a.ConfiguredQdisc == b.ConfiguredQdisc &&
		sameStringMap(a.ConfiguredParameters, b.ConfiguredParameters) &&
		a.Error == b.Error
}

func sameClockSyncStatus(a, b *core.ClockSyncStatus) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Status != b.Status || !a.CheckedAt.Equal(b.CheckedAt) {
		return false
	}
	if (a.OffsetMilliseconds == nil) != (b.OffsetMilliseconds == nil) {
		return false
	}
	return a.OffsetMilliseconds == nil || *a.OffsetMilliseconds == *b.OffsetMilliseconds
}

func sameHostNetworkInterfaces(a, b []core.HostNetworkInterface) bool {
	if (a == nil) != (b == nil) {
		return false
	}
	return slices.EqualFunc(a, b, func(left, right core.HostNetworkInterface) bool {
		return left.Name == right.Name && slices.Equal(left.Addresses, right.Addresses)
	})
}

func samePortTrafficUsageSlice(a, b []core.PortTrafficUsage) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !a[i].CollectedAt.Equal(b[i].CollectedAt) || !a[i].SameReading(&b[i]) {
			return false
		}
	}
	return true
}

type persistedTrafficState struct {
	usage      core.PortTrafficUsage
	storedAt   time.Time
	activeRate bool
}

func trafficCountersChanged(prev, cur core.PortTrafficUsage) bool {
	return prev.ReceivedBytes != cur.ReceivedBytes ||
		prev.SentBytes != cur.SentBytes ||
		prev.LifetimeReceivedBytes != cur.LifetimeReceivedBytes ||
		prev.LifetimeSentBytes != cur.LifetimeSentBytes ||
		prev.ShareUsedBytes != cur.ShareUsedBytes
}

// filterTrafficUsageForPersist selects the subset of policies that must be
// persisted on this metrics tick. Active byte counters, rate decay to zero,
// status/epoch/period changes, UTC day rollovers, legacy timestamp-less rows,
// and periodic idle checkpoints are always persisted; idle zero-rate ports are
// coalesced between checkpoints so they do not rewrite three tables every 2s.
func filterTrafficUsageForPersist(persisted map[string]persistedTrafficState, current []core.PortTrafficUsage, now time.Time) []core.PortTrafficUsage {
	if len(current) == 0 {
		return nil
	}
	var selected []core.PortTrafficUsage
	for _, row := range current {
		prev, ok := persisted[row.PolicyID]
		if !ok ||
			row.CollectedAt.IsZero() ||
			prev.usage.CollectedAt.IsZero() ||
			!prev.usage.SameReading(&row) ||
			prev.activeRate ||
			row.ReceiveBPS > 0 || row.SendBPS > 0 ||
			!core.UTCDate(prev.usage.CollectedAt).Equal(core.UTCDate(row.CollectedAt)) ||
			now.Sub(prev.storedAt) >= wsMaxIdleTrafficKeepalive {
			selected = append(selected, row)
		}
	}
	return selected
}

func recordPersistedTrafficUsage(persisted map[string]persistedTrafficState, written []core.PortTrafficUsage, now time.Time) {
	for _, row := range written {
		prev, hadPrev := persisted[row.PolicyID]
		activeRate := row.ReceiveBPS > 0 || row.SendBPS > 0
		if !activeRate && hadPrev {
			activeRate = trafficCountersChanged(prev.usage, row)
		}
		persisted[row.PolicyID] = persistedTrafficState{
			usage:      row,
			storedAt:   now,
			activeRate: activeRate,
		}
	}
}

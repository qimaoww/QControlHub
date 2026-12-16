package agent

import (
	"context"
	"maps"
	"slices"
	"sync"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

const wireOutboxLogQueueLimit = 4

// wireOutbox serializes outbound session frames with strict control priority
// and latest-value coalescing for periodic heartbeats and host metrics.
type wireOutbox struct {
	highCh chan core.WireMessage
	notify chan struct{}

	mu                  sync.Mutex
	pendingHeartbeat    *core.WireMessage
	logs                []core.WireMessage
	pendingMetric       *core.WireMessage
	coalescedHeartbeats uint64
	coalescedMetrics    uint64
}

func newWireOutbox(highBuffer int) *wireOutbox {
	if highBuffer <= 0 {
		highBuffer = 8
	}
	return &wireOutbox{
		highCh: make(chan core.WireMessage, highBuffer),
		notify: make(chan struct{}, 1),
	}
}

func (o *wireOutbox) High() chan<- core.WireMessage {
	return o.highCh
}

func (o *wireOutbox) EnqueueHigh(ctx context.Context, msg core.WireMessage) error {
	select {
	case o.highCh <- msg:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (o *wireOutbox) signal() {
	select {
	case o.notify <- struct{}{}:
	default:
	}
}

func (o *wireOutbox) EnqueueHeartbeat(msg core.WireMessage) {
	o.mu.Lock()
	if o.pendingHeartbeat != nil {
		o.coalescedHeartbeats++
	}
	copyMsg := msg
	o.pendingHeartbeat = &copyMsg
	o.mu.Unlock()
	o.signal()
}

func (o *wireOutbox) TryEnqueueLogs(msg core.WireMessage) bool {
	o.mu.Lock()
	if len(o.logs) >= wireOutboxLogQueueLimit {
		o.mu.Unlock()
		return false
	}
	o.logs = append(o.logs, msg)
	o.mu.Unlock()
	o.signal()
	return true
}

func (o *wireOutbox) EnqueueMetric(msg core.WireMessage) {
	o.mu.Lock()
	if o.pendingMetric != nil {
		o.coalescedMetrics++
	}
	copyMsg := msg
	o.pendingMetric = &copyMsg
	o.mu.Unlock()
	o.signal()
}

func (o *wireOutbox) popLocked() (core.WireMessage, bool) {
	if o.pendingHeartbeat != nil {
		msg := *o.pendingHeartbeat
		o.pendingHeartbeat = nil
		return msg, true
	}
	if len(o.logs) > 0 {
		msg := o.logs[0]
		copy(o.logs, o.logs[1:])
		o.logs[len(o.logs)-1] = core.WireMessage{}
		o.logs = o.logs[:len(o.logs)-1]
		return msg, true
	}
	if o.pendingMetric != nil {
		msg := *o.pendingMetric
		o.pendingMetric = nil
		return msg, true
	}
	return core.WireMessage{}, false
}

func (o *wireOutbox) Pop(ctx context.Context) (core.WireMessage, bool) {
	for {
		select {
		case <-ctx.Done():
			return core.WireMessage{}, false
		case msg := <-o.highCh:
			return msg, true
		default:
		}

		o.mu.Lock()
		msg, ok := o.popLocked()
		o.mu.Unlock()
		if ok {
			return msg, true
		}

		select {
		case <-ctx.Done():
			return core.WireMessage{}, false
		case msg := <-o.highCh:
			return msg, true
		case <-o.notify:
		}
	}
}

func (o *wireOutbox) stats() (heartbeatsCoalesced, metricsCoalesced uint64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.coalescedHeartbeats, o.coalescedMetrics
}

// compactTelemetryState tracks the latest slow-changing snapshots and traffic
// timestamps sent within a session so unchanged sections can be omitted on
// high-frequency WireMetrics pushes without losing control-plane state.
type compactTelemetryState struct {
	mu            sync.Mutex
	resyncPending bool
	interfaces    []core.HostNetworkInterface
	bbr           *core.SystemBBRStatus
	clockSync     *core.ClockSyncStatus
	traffic       []core.PortTrafficUsage
}

func newCompactTelemetryState() *compactTelemetryState {
	return &compactTelemetryState{}
}

func cloneNetworkInterfaces(src []core.HostNetworkInterface) []core.HostNetworkInterface {
	if src == nil {
		return nil
	}
	out := make([]core.HostNetworkInterface, len(src))
	for i := range src {
		out[i] = core.HostNetworkInterface{
			Name:      src[i].Name,
			Addresses: slices.Clone(src[i].Addresses),
		}
	}
	return out
}

func equalNetworkInterfaces(a, b []core.HostNetworkInterface) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name || !slices.Equal(a[i].Addresses, b[i].Addresses) {
			return false
		}
	}
	return true
}

func (s *compactTelemetryState) Invalidate() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resyncPending = true
	s.interfaces = nil
	s.bbr = nil
	s.clockSync = nil
	s.traffic = nil
}

// Call with the session lock held and a private copy of the host sample.
// BBR and clock collectors publish immutable snapshots. Network interfaces
// come from the host sampler, so keep an independent copy when they change.
func (s *compactTelemetryState) compactSlowFields(m *core.HostMetrics) {
	// A non-nil empty list explicitly clears a previously reported address.
	if s.interfaces != nil && equalNetworkInterfaces(m.NetworkInterfaces, s.interfaces) {
		m.NetworkInterfaces = nil
	} else if m.NetworkInterfaces != nil {
		s.interfaces = cloneNetworkInterfaces(m.NetworkInterfaces)
	}
	if equalBBRStatus(m.BBR, s.bbr) {
		m.BBR = nil
	} else if m.BBR != nil {
		s.bbr = m.BBR
	}
	if equalClockSync(m.ClockSync, s.clockSync) {
		m.ClockSync = nil
	} else if m.ClockSync != nil {
		s.clockSync = m.ClockSync
	}
}

func (s *compactTelemetryState) RecordHeartbeat(msg core.WireMessage) {
	if msg.Heartbeat == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resyncPending = false
	if m := msg.Heartbeat.Metrics; m != nil {
		// Update the baseline without stripping fields from the full heartbeat.
		sample := *m
		s.compactSlowFields(&sample)
	}
	s.traffic = msg.Heartbeat.TrafficUsage
}

func (s *compactTelemetryState) CompactMetrics(msg core.WireMessage) core.WireMessage {
	if msg.Metrics == nil {
		return msg
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.resyncPending {
		msg.TelemetryFullSync = true
		s.resyncPending = false
	}
	sample := *msg.Metrics
	s.compactSlowFields(&sample)
	msg.Metrics = &sample

	previous := s.traffic
	s.traffic = msg.TrafficUsage
	msg.TrafficUsage = changedTrafficUsage(previous, s.traffic)
	return msg
}

// Both frames borrow sorted, immutable snapshots from TrafficManager. The
// common cases (same sample, or all ports sampled again) need no new slice.
func changedTrafficUsage(previous, current []core.PortTrafficUsage) []core.PortTrafficUsage {
	if len(previous) == 0 || len(current) == 0 {
		return current
	}
	if len(previous) == len(current) && &previous[0] == &current[0] {
		return nil
	}
	var changed []core.PortTrafficUsage
	for i := range current {
		for len(previous) > 0 && previous[0].PolicyID < current[i].PolicyID {
			previous = previous[1:]
		}
		if len(previous) > 0 && sameTrafficUsageSnapshot(&previous[0], &current[i]) {
			continue
		}
		if len(changed) == i {
			// Limit capacity so a later append after a gap cannot overwrite current.
			changed = current[: i+1 : i+1]
		} else {
			changed = append(changed, current[i])
		}
	}
	return changed
}

func equalBBRStatus(a, b *core.SystemBBRStatus) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.CollectedAt.Equal(b.CollectedAt) &&
		a.Available == b.Available &&
		a.KernelRelease == b.KernelRelease &&
		a.CongestionControl == b.CongestionControl &&
		a.DefaultQdisc == b.DefaultQdisc &&
		a.QdiscError == b.QdiscError &&
		a.Persistence == b.Persistence &&
		a.ConfiguredAlgorithm == b.ConfiguredAlgorithm &&
		a.ConfiguredQdisc == b.ConfiguredQdisc &&
		a.Error == b.Error &&
		slices.Equal(a.AvailableAlgorithms, b.AvailableAlgorithms) &&
		maps.Equal(a.Parameters, b.Parameters) &&
		slices.Equal(a.Qdiscs, b.Qdiscs) &&
		maps.Equal(a.ConfiguredParameters, b.ConfiguredParameters)
}

func equalClockSync(a, b *core.ClockSyncStatus) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.Status != b.Status || !a.CheckedAt.Equal(b.CheckedAt) {
		return false
	}
	if (a.OffsetMilliseconds == nil) != (b.OffsetMilliseconds == nil) {
		return false
	}
	if a.OffsetMilliseconds != nil && *a.OffsetMilliseconds != *b.OffsetMilliseconds {
		return false
	}
	return true
}

func equalAccounting(a, b *core.TrafficAccounting) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Source == b.Source &&
		a.Inbound == b.Inbound &&
		a.Mark == b.Mark &&
		a.ProcessEpoch == b.ProcessEpoch &&
		a.ClientReceived == b.ClientReceived &&
		a.ClientSent == b.ClientSent &&
		a.TargetReceived == b.TargetReceived &&
		a.TargetSent == b.TargetSent &&
		slices.Equal(a.Outbounds, b.Outbounds) &&
		maps.Equal(a.Counters, b.Counters)
}

func sameTrafficUsageSnapshot(a, b *core.PortTrafficUsage) bool {
	return a.PolicyID == b.PolicyID && a.CollectedAt.Equal(b.CollectedAt) &&
		(a.ProcessUsage == b.ProcessUsage || a.ProcessUsage != nil && b.ProcessUsage != nil && *a.ProcessUsage == *b.ProcessUsage) &&
		a.ShareID == b.ShareID &&
		a.ShareUsedBytes == b.ShareUsedBytes &&
		a.ResetGeneration == b.ResetGeneration &&
		a.ReceivedBytes == b.ReceivedBytes &&
		a.SentBytes == b.SentBytes &&
		a.UsedBytes == b.UsedBytes &&
		a.LifetimeReceivedBytes == b.LifetimeReceivedBytes &&
		a.LifetimeSentBytes == b.LifetimeSentBytes &&
		a.ReceiveBPS == b.ReceiveBPS &&
		a.SendBPS == b.SendBPS &&
		a.Blocked == b.Blocked &&
		a.EnforcementAvailable == b.EnforcementAvailable &&
		a.EnforcementError == b.EnforcementError &&
		a.CounterEpoch == b.CounterEpoch &&
		a.PeriodStart.Equal(b.PeriodStart) &&
		a.PeriodEnd.Equal(b.PeriodEnd) &&
		equalAccounting(a.Accounting, b.Accounting)
}

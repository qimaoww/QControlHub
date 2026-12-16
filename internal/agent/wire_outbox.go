package agent

import (
	"context"
	"maps"
	"slices"
	"sync"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/trafficwire"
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
	// A sparse delta may differ from the full local collection. Only refer
	// to rows that the peer actually received, never a coalesced sample.
	lastSent      []core.PortTrafficUsage
	watermarks    bool
	heartbeatSent bool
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
	s.lastSent = nil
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
	s.heartbeatSent = true
	s.traffic = msg.Heartbeat.TrafficUsage
	s.lastSent = s.traffic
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
	delta := changedTrafficUsage(previous, s.traffic)
	msg.TrafficUsage = delta
	if len(delta) > 0 {
		// Older servers may advertise support in the provisional hello.
		if s.watermarks && s.heartbeatSent && !msg.TelemetryFullSync {
			msg.TrafficUsage, msg.TrafficSampledAt = trafficwire.CompactSamples(s.lastSent, delta)
		}
		s.lastSent = delta
	}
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
		if len(previous) > 0 && previous[0].CollectedAt.Equal(current[i].CollectedAt) && previous[0].SameReading(&current[i]) {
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

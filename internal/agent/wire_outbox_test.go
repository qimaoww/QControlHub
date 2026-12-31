package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/authn"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/trafficwire"
)

func TestWireOutboxPriorityAndCoalescing(t *testing.T) {
	outbox := newWireOutbox(8)
	ctx := context.Background()

	// Coalesce multiple pending metrics down to the latest value.
	outbox.EnqueueMetric(core.WireMessage{Type: core.WireMetrics, Metrics: &core.HostMetrics{CPUPercent: 10}})
	outbox.EnqueueMetric(core.WireMessage{Type: core.WireMetrics, Metrics: &core.HostMetrics{CPUPercent: 42}})

	// Coalesce multiple pending heartbeats down to the latest value.
	outbox.EnqueueHeartbeat(core.WireMessage{Type: core.WireHeartbeat, Heartbeat: &core.HeartbeatRequest{Version: "1"}})
	outbox.EnqueueHeartbeat(core.WireMessage{Type: core.WireHeartbeat, Heartbeat: &core.HeartbeatRequest{Version: "2"}})

	// Queue core logs and high-priority control result.
	if !outbox.TryEnqueueLogs(core.WireMessage{Type: core.WireCoreLogs, CoreLogs: &core.CoreLogBatch{ID: "batch-1"}}) {
		t.Fatal("TryEnqueueLogs failed")
	}
	if err := outbox.EnqueueHigh(ctx, core.WireMessage{Type: core.WireResult, Result: &core.TaskResultEnvelope{TaskID: "task-1"}}); err != nil {
		t.Fatal(err)
	}

	got1, ok := outbox.Pop(ctx)
	if !ok || got1.Type != core.WireResult || got1.Result.TaskID != "task-1" {
		t.Fatalf("pop 1 = %+v, ok=%v; want high-priority WireResult", got1, ok)
	}
	got2, ok := outbox.Pop(ctx)
	if !ok || got2.Type != core.WireHeartbeat || got2.Heartbeat.Version != "2" {
		t.Fatalf("pop 2 = %+v, ok=%v; want coalesced latest WireHeartbeat v2", got2, ok)
	}
	got3, ok := outbox.Pop(ctx)
	if !ok || got3.Type != core.WireCoreLogs || got3.CoreLogs.ID != "batch-1" {
		t.Fatalf("pop 3 = %+v, ok=%v; want WireCoreLogs", got3, ok)
	}
	got4, ok := outbox.Pop(ctx)
	if !ok || got4.Type != core.WireMetrics || got4.Metrics.CPUPercent != 42 {
		t.Fatalf("pop 4 = %+v, ok=%v; want coalesced latest WireMetrics CPU=42", got4, ok)
	}

	hbCoalesced, mCoalesced := outbox.stats()
	if hbCoalesced != 1 || mCoalesced != 1 {
		t.Fatalf("coalesced stats = (%d, %d); want (1, 1)", hbCoalesced, mCoalesced)
	}
}

func TestCompactInterfaceClearOnWire(t *testing.T) {
	state := newCompactTelemetryState()
	for _, step := range []struct {
		interfaces []core.HostNetworkInterface
		want       string
	}{
		{[]core.HostNetworkInterface{{Name: "eth0", Addresses: []string{"192.0.2.2"}}}, `[{"name":"eth0","addresses":["192.0.2.2"]}]`},
		{nil, ""}, {[]core.HostNetworkInterface{}, "[]"}, {[]core.HostNetworkInterface{}, ""},
	} {
		frame := state.CompactMetrics(core.WireMessage{Type: core.WireMetrics, Metrics: &core.HostMetrics{NetworkInterfaces: step.interfaces}})
		raw, err := json.Marshal(frame)
		if err != nil {
			t.Fatal(err)
		}
		var wire struct {
			Metrics map[string]json.RawMessage `json:"metrics"`
		}
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		if got := string(wire.Metrics["network_interfaces"]); got != step.want {
			t.Fatalf("network_interfaces = %q, want %q", got, step.want)
		}
	}
}

func TestRepeatedHeartbeatKeepsFullSamplesAndTracksSnapshotReplacement(t *testing.T) {
	state := newCompactTelemetryState()
	sample := &core.HostMetrics{
		NetworkInterfaces: []core.HostNetworkInterface{{Name: "eth0", Addresses: []string{"192.0.2.1"}}},
		BBR:               &core.SystemBBRStatus{Parameters: map[string]string{"algorithm": "bbr"}},
		ClockSync:         &core.ClockSyncStatus{Status: "synchronized"},
	}
	heartbeat := core.WireMessage{Heartbeat: &core.HeartbeatRequest{Metrics: sample}}
	state.RecordHeartbeat(heartbeat)
	state.RecordHeartbeat(heartbeat)
	if sample.BBR == nil || sample.ClockSync == nil || len(sample.NetworkInterfaces) != 1 {
		t.Fatal("the baseline stripped fields from a full heartbeat")
	}
	// The sampler may reuse its address storage; BBR and clock publish new objects.
	sample.NetworkInterfaces[0].Addresses[0] = "192.0.2.2"
	sample.BBR = &core.SystemBBRStatus{Parameters: map[string]string{"algorithm": "cubic"}}
	sample.ClockSync = &core.ClockSyncStatus{Status: "unsynchronized"}
	frame := core.WireMessage{Metrics: sample}
	changed := state.CompactMetrics(frame)
	if changed.Metrics.BBR == nil || changed.Metrics.ClockSync == nil || len(changed.Metrics.NetworkInterfaces) != 1 {
		t.Fatal("snapshot replacement was suppressed")
	}
	if next := state.CompactMetrics(frame); next.Metrics.BBR != nil || next.Metrics.ClockSync != nil || next.Metrics.NetworkInterfaces != nil {
		t.Fatal("unchanged snapshot sent twice")
	}
	state.Invalidate()
	state.RecordHeartbeat(heartbeat)
	if next := state.CompactMetrics(frame); next.TelemetryFullSync || next.Metrics.BBR != nil || next.Metrics.ClockSync != nil || next.Metrics.NetworkInterfaces != nil {
		t.Fatal("heartbeat did not restore the complete baseline")
	}
}

func TestCompactTelemetryStateDiffing(t *testing.T) {
	state := newCompactTelemetryState()
	now := time.Now().UTC().Truncate(time.Second)
	offset := 1.25
	interfaces := []core.HostNetworkInterface{{Name: "eth0", Addresses: []string{"192.0.2.10", "2001:db8::1"}}}
	bbr := &core.SystemBBRStatus{
		CollectedAt:       now,
		Available:         true,
		CongestionControl: "bbr",
		DefaultQdisc:      "fq",
	}
	clock := &core.ClockSyncStatus{Status: "synchronized", OffsetMilliseconds: &offset, CheckedAt: now}
	usage := []core.PortTrafficUsage{{
		PolicyID:              "ptp_0123456789abcdef",
		ResetGeneration:       1,
		ReceivedBytes:         1024,
		SentBytes:             2048,
		UsedBytes:             3072,
		LifetimeReceivedBytes: 1024,
		LifetimeSentBytes:     2048,
		CollectedAt:           now,
		PeriodStart:           now.Add(-time.Hour),
		PeriodEnd:             now.Add(23 * time.Hour),
		EnforcementAvailable:  true,
		CounterEpoch:          "ep_1",
	}}

	state.RecordHeartbeat(core.WireMessage{
		Type: core.WireHeartbeat,
		Heartbeat: &core.HeartbeatRequest{
			Metrics: &core.HostMetrics{
				CollectedAt:       now,
				CPUAvailable:      true,
				CPUPercent:        12.5,
				NetworkInterfaces: interfaces,
				BBR:               bbr,
				ClockSync:         clock,
			},
			TrafficUsage: usage,
		},
	})

	unchanged := state.CompactMetrics(core.WireMessage{
		Type: core.WireMetrics,
		Metrics: &core.HostMetrics{
			CollectedAt:       now.Add(time.Second),
			CPUAvailable:      true,
			CPUPercent:        14.0,
			NetworkInterfaces: interfaces,
			BBR:               bbr,
			ClockSync:         clock,
		},
		TrafficUsage: usage,
	})
	if unchanged.Metrics.NetworkInterfaces != nil || unchanged.Metrics.BBR != nil || unchanged.Metrics.ClockSync != nil || len(unchanged.TrafficUsage) != 0 {
		t.Fatalf("expected unchanged slow snapshots and identical CollectedAt usage to be omitted, got %+v", unchanged)
	}

	fullRaw, err := json.Marshal(core.WireMessage{
		Type: core.WireMetrics,
		Metrics: &core.HostMetrics{
			CollectedAt:       now.Add(time.Second),
			CPUAvailable:      true,
			CPUPercent:        14.0,
			NetworkInterfaces: interfaces,
			BBR:               bbr,
			ClockSync:         clock,
		},
		TrafficUsage: usage,
	})
	if err != nil {
		t.Fatal(err)
	}
	compactRaw, err := json.Marshal(unchanged)
	if err != nil {
		t.Fatal(err)
	}
	if len(compactRaw) >= len(fullRaw) {
		t.Fatalf("compact payload (%d bytes) did not shrink below full (%d bytes)", len(compactRaw), len(fullRaw))
	}

	// Any changed interface list, clock refresh, or newer CollectedAt sample must be emitted immediately.
	nextNow := now.Add(2 * time.Second)
	changedClock := &core.ClockSyncStatus{Status: "synchronized", OffsetMilliseconds: &offset, CheckedAt: nextNow}
	changedUsage := append([]core.PortTrafficUsage(nil), usage...)
	changedUsage[0].CollectedAt = nextNow
	changedUsage[0].ReceivedBytes = 2048
	changedUsage[0].UsedBytes = 4096
	changedUsage[0].LifetimeReceivedBytes = 2048
	changed := state.CompactMetrics(core.WireMessage{
		Type: core.WireMetrics,
		Metrics: &core.HostMetrics{
			CollectedAt:       nextNow,
			CPUAvailable:      true,
			CPUPercent:        20.0,
			NetworkInterfaces: []core.HostNetworkInterface{{Name: "eth0", Addresses: []string{"192.0.2.11"}}},
			BBR:               bbr,
			ClockSync:         changedClock,
		},
		TrafficUsage: changedUsage,
	})
	if changed.Metrics.BBR != nil {
		t.Fatal("unchanged BBR should stay omitted while changed sections transmit")
	}
	if len(changed.Metrics.NetworkInterfaces) != 1 || changed.Metrics.ClockSync == nil || len(changed.TrafficUsage) != 1 {
		t.Fatalf("changed snapshots or newer usage missing: %+v", changed)
	}

	// Outbox overwrite of uncompacted frames followed by send-time CompactMetrics preserves B->C transitions.
	outbox := newWireOutbox(8)
	baseIface := []core.HostNetworkInterface{{Name: "eth0", Addresses: []string{"10.0.0.1"}}}
	newIface := []core.HostNetworkInterface{{Name: "eth0", Addresses: []string{"10.0.0.2"}}}
	newBBR := &core.SystemBBRStatus{CollectedAt: nextNow.Add(time.Second), Available: true, CongestionControl: "cubic", DefaultQdisc: "fq_codel"}
	outboxState := newCompactTelemetryState()
	outboxState.RecordHeartbeat(core.WireMessage{
		Type: core.WireHeartbeat,
		Heartbeat: &core.HeartbeatRequest{
			Metrics: &core.HostMetrics{
				CollectedAt:       now,
				CPUAvailable:      true,
				NetworkInterfaces: baseIface,
				BBR:               bbr,
				ClockSync:         clock,
			},
			TrafficUsage: usage,
		},
	})
	firstUncompacted := core.WireMessage{
		Type: core.WireMetrics,
		Metrics: &core.HostMetrics{
			CollectedAt:       nextNow,
			CPUAvailable:      true,
			CPUPercent:        30,
			NetworkInterfaces: newIface,
			BBR:               newBBR,
			ClockSync:         changedClock,
		},
		TrafficUsage: changedUsage,
	}
	secondUncompacted := core.WireMessage{
		Type: core.WireMetrics,
		Metrics: &core.HostMetrics{
			CollectedAt:       nextNow.Add(time.Second),
			CPUAvailable:      true,
			CPUPercent:        35,
			NetworkInterfaces: newIface,
			BBR:               newBBR,
			ClockSync:         changedClock,
		},
		TrafficUsage: changedUsage,
	}
	outbox.EnqueueMetric(firstUncompacted)
	outbox.EnqueueMetric(secondUncompacted) // Overwrites firstUncompacted in outbox.
	popped, ok := outbox.Pop(context.Background())
	if !ok {
		t.Fatal("expected metric frame from outbox")
	}
	emitted := outboxState.CompactMetrics(popped)
	if len(emitted.Metrics.NetworkInterfaces) != 1 || emitted.Metrics.NetworkInterfaces[0].Addresses[0] != "10.0.0.2" {
		t.Fatalf("emitted frame lost overwritten interface change: %+v", emitted.Metrics.NetworkInterfaces)
	}
	if emitted.Metrics.BBR == nil || emitted.Metrics.BBR.CongestionControl != "cubic" {
		t.Fatalf("emitted frame lost overwritten BBR change: %+v", emitted.Metrics.BBR)
	}
	if emitted.Metrics.ClockSync == nil || len(emitted.TrafficUsage) != 1 || emitted.TrafficUsage[0].ReceivedBytes != 2048 {
		t.Fatalf("emitted frame lost overwritten clock or traffic change: clock=%+v traffic=%+v", emitted.Metrics.ClockSync, emitted.TrafficUsage)
	}

	// Invalidate forces next CompactMetrics frame to carry full state with TelemetryFullSync=true.
	outboxState.Invalidate()
	resynced := outboxState.CompactMetrics(core.WireMessage{
		Type: core.WireMetrics,
		Metrics: &core.HostMetrics{
			CollectedAt:       nextNow.Add(2 * time.Second),
			CPUAvailable:      true,
			CPUPercent:        40,
			NetworkInterfaces: newIface,
			BBR:               newBBR,
			ClockSync:         changedClock,
		},
		TrafficUsage: changedUsage,
	})
	if !resynced.TelemetryFullSync || len(resynced.Metrics.NetworkInterfaces) != 1 || resynced.Metrics.BBR == nil || resynced.Metrics.ClockSync == nil || len(resynced.TrafficUsage) != 1 {
		t.Fatalf("invalidated CompactMetrics did not emit full resync frame: %+v", resynced)
	}
}

func TestCachedPrivateKeyReusesDecodedKeyAndUpdatesOnChange(t *testing.T) {
	_, pk1, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, pk2, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{}
	raw1, raw2 := authn.EncodePrivateKey(pk1), authn.EncodePrivateKey(pk2)
	got1a, err := c.cachedPrivateKey(raw1)
	if err != nil {
		t.Fatal(err)
	}
	got1b, err := c.cachedPrivateKey(raw1)
	if err != nil {
		t.Fatal(err)
	}
	if !got1a.Equal(pk1) || &got1a[0] != &got1b[0] {
		t.Fatal("expected subsequent cachedPrivateKey call to reuse decoded key slice")
	}
	got2, err := c.cachedPrivateKey(raw2)
	if err != nil {
		t.Fatal(err)
	}
	if !got2.Equal(pk2) {
		t.Fatal("expected cachedPrivateKey to update when credential rotates")
	}
}

func TestRunWebSocketPingTimeoutClosesHalfOpenSession(t *testing.T) {
	prevInterval, prevTimeout := wsPingInterval, wsPingTimeout
	wsPingInterval, wsPingTimeout = 40*time.Millisecond, 40*time.Millisecond
	defer func() {
		wsPingInterval, wsPingTimeout = prevInterval, prevTimeout
	}()

	client := reconnectTestClient(t)
	client.config.HeartbeatEvery, client.config.MetricsEvery = time.Hour, time.Hour
	body := newBlockedWebSocketBody(t) // Reads never return Ping/Pong responses, simulating silent drop.
	client.http.Transport = reconnectTransport(func(request *http.Request) (*http.Response, error) {
		return body.response(request), nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := client.runWebSocket(ctx)
	if err == nil || errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "websocket keepalive ping") {
		t.Fatalf("expected websocket keepalive ping timeout error, got %v", err)
	}
}

func TestTrafficDeltaPreservesPublishedSamples(t *testing.T) {
	manager := &TrafficManager{}
	previous := []core.PortTrafficUsage{
		{PolicyID: "a"}, {PolicyID: "b"}, {PolicyID: "c"},
		{PolicyID: "d", ProcessUsage: &core.SharedProcessUsage{Epoch: "first", Bytes: 1}},
	}
	current := []core.PortTrafficUsage{
		{PolicyID: "a", SentBytes: 1}, {PolicyID: "c"},
		{PolicyID: "d", ProcessUsage: &core.SharedProcessUsage{Epoch: "first", Bytes: 2}},
		{PolicyID: "e", Accounting: &core.TrafficAccounting{Counters: map[string]uint64{"rx": 4}}},
	}
	manager.snapshot.Store(&previous)
	baseline := newCompactTelemetryState()
	baseline.RecordHeartbeat(core.WireMessage{Heartbeat: &core.HeartbeatRequest{TrafficUsage: manager.publishedSnapshot()}})
	manager.snapshot.Store(&current)
	copyUsage := manager.Snapshot()
	copyUsage[2].ProcessUsage.Bytes++
	copyUsage[3].Accounting.Counters["rx"]++
	message := core.WireMessage{Metrics: &core.HostMetrics{}, TrafficUsage: manager.publishedSnapshot()}
	delta := baseline.CompactMetrics(message).TrafficUsage
	if len(delta) != 3 || delta[0].PolicyID != "a" || delta[1].PolicyID != "d" || delta[2].PolicyID != "e" {
		t.Fatalf("unexpected delta: %+v", delta)
	}
	if current[1].PolicyID != "c" || current[2].ProcessUsage.Bytes != 2 || current[3].Accounting.Counters["rx"] != 4 {
		t.Fatal("delta or public snapshot mutated the published sample")
	}
	if got := baseline.CompactMetrics(message).TrafficUsage; len(got) > 0 {
		t.Fatal("identical sample was resent")
	}
	baseline.CompactMetrics(core.WireMessage{Metrics: &core.HostMetrics{}})
	if got := baseline.CompactMetrics(message).TrafficUsage; len(got) != len(current) {
		t.Fatal("an empty snapshot did not clear the previous baseline")
	}
}

func TestTrafficWatermarkRoundTripAndFallback(t *testing.T) {
	at := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	previous := make([]core.PortTrafficUsage, 6400)
	for i := range previous {
		previous[i] = core.PortTrafficUsage{
			PolicyID: fmt.Sprintf("trf_%016x", i), ResetGeneration: 1,
			CounterEpoch: strings.Repeat("a", 32), CollectedAt: at, EnforcementAvailable: true,
			PeriodStart: at, PeriodEnd: at.Add(24 * time.Hour),
		}
	}
	current := slices.Clone(previous)
	for i := range current {
		current[i].CollectedAt = at.Add(time.Second)
	}
	state := newCompactTelemetryState()
	heartbeat := core.WireMessage{Heartbeat: &core.HeartbeatRequest{TrafficUsage: previous}}
	msg := core.WireMessage{Type: core.WireMetrics, Metrics: &core.HostMetrics{}, TrafficUsage: current}
	state.RecordHeartbeat(heartbeat)
	legacy := state.CompactMetrics(msg)
	if !legacy.TrafficSampledAt.IsZero() || len(legacy.TrafficUsage) != len(current) {
		t.Fatal("sent watermark without peer support")
	}
	// A control plane from before the handshake fix can advertise support
	// while the first heartbeat is still being built. Exercise two early ticks.
	state = newCompactTelemetryState()
	state.watermarks = true
	state.CompactMetrics(core.WireMessage{Metrics: &core.HostMetrics{}, TrafficUsage: previous})
	if early := state.CompactMetrics(msg); !early.TrafficSampledAt.IsZero() || len(early.TrafficUsage) != len(current) {
		t.Fatal("used a traffic watermark before sending the first heartbeat")
	}
	state.RecordHeartbeat(heartbeat)
	idle := state.CompactMetrics(msg)
	if len(idle.TrafficUsage) != 0 || !idle.TrafficSampledAt.Equal(current[0].CollectedAt) {
		t.Fatal("idle counters were resent or lost freshness")
	}
	full, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(idle)
	if err != nil || len(encoded) >= len(full) {
		t.Fatalf("watermark encoding: %v, %d vs %d", err, len(encoded), len(full))
	}
	t.Logf("6400 idle ports: %d -> %d JSON bytes before batching", len(full), len(encoded))
	next := slices.Clone(current)
	for i := range next {
		next[i].CollectedAt = at.Add(2 * time.Second)
	}
	next[0].CounterEpoch = strings.Repeat("b", 32)
	next[20].ReceiveBPS = 4
	next[99].Blocked = true
	next[100].EnforcementAvailable = false
	next[300].ResetGeneration++
	next[400].PeriodEnd = at.Add(48 * time.Hour)
	next[500].ProcessUsage = &core.SharedProcessUsage{Epoch: strings.Repeat("c", 32), Bytes: 9}
	next[600].SentBytes = 5
	msg.TrafficUsage = next
	mixed := state.CompactMetrics(msg)
	if len(mixed.TrafficUsage) != 8 {
		t.Fatalf("unexpected explicit rows: %d", len(mixed.TrafficUsage))
	}
	restored, ok := trafficwire.ExpandSamples(current, mixed.TrafficUsage, mixed.TrafficSampledAt)
	if !ok || !slices.Equal(restored, next) || current[1].CollectedAt != at.Add(time.Second) {
		t.Fatal("mixed delta failed to round trip or modified the previous sample")
	}
	if _, ok := trafficwire.ExpandSamples(nil, nil, mixed.TrafficSampledAt); ok {
		t.Fatal("missing baseline accepted")
	}
	if _, ok := trafficwire.ExpandSamples(current, []core.PortTrafficUsage{next[20], next[0]}, mixed.TrafficSampledAt); ok {
		t.Fatal("out-of-order replacements accepted")
	}
	state.Invalidate()
	if got := state.CompactMetrics(msg); !got.TelemetryFullSync || !got.TrafficSampledAt.IsZero() || len(got.TrafficUsage) != len(next) {
		t.Fatal("resynchronization omitted counters")
	}
}

func TestCompactPublicIPBindingWithdrawal(t *testing.T) {
	state := newCompactTelemetryState()
	binding := []core.PublicIPBinding{{Address: "198.35.26.96", LocalAddress: "10.0.0.2"}}
	frame := func(values []core.PublicIPBinding) string {
		message := state.CompactMetrics(core.WireMessage{Type: core.WireMetrics, Metrics: &core.HostMetrics{PublicIPBindings: values}})
		raw, err := json.Marshal(message.Metrics)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		return string(fields["public_ip_bindings"])
	}
	first := frame(binding)
	if first == "" || frame(binding) != "" || frame(nil) != "[]" || frame(nil) != "" {
		t.Fatal("unchanged bindings must be omitted and withdrawal sent once")
	}
	state.RecordHeartbeat(core.WireMessage{Heartbeat: &core.HeartbeatRequest{Metrics: &core.HostMetrics{PublicIPBindings: binding}}})
	if frame(binding) != "" {
		t.Fatal("heartbeat did not establish the binding baseline")
	}
	state.Invalidate()
	if frame(binding) != first {
		t.Fatal("resync omitted bindings")
	}
}

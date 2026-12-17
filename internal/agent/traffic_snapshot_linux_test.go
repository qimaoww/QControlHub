package agent

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/trafficwire"
)

func snapshotTrafficRecords(n int) (*TrafficManager, []string) {
	m := &TrafficManager{records: make(map[string]*trafficRecord, n)}
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("trf_%016x", i)
		r := &trafficRecord{CounterEpoch: "counter", LastCollectedAt: time.Unix(1000, 0),
			Accounting: &core.TrafficAccounting{Source: "nft-dual", Outbounds: []string{"direct"}, Counters: map[string]uint64{"rx": 1}},
		}
		r.Process.Epoch = "process"
		m.records[ids[i]] = r
	}
	m.refreshSnapshotLocked(ids, true, "")
	return m, ids
}

func BenchmarkAgentTelemetry(b *testing.B) {
	m, ids := snapshotTrafficRecords(6400)
	b.Run("publish", func(b *testing.B) {
		for b.Loop() {
			m.refreshSnapshotLocked(ids, true, "")
		}
	})
	previous := m.publishedSnapshot()
	host := &core.HostMetrics{NetworkInterfaces: []core.HostNetworkInterface{{Name: "eth0", Addresses: []string{"192.0.2.1"}}}, BBR: &core.SystemBBRStatus{Parameters: map[string]string{"a": "b"}}}
	hb := core.WireMessage{Type: core.WireHeartbeat, Heartbeat: &core.HeartbeatRequest{Metrics: host, TrafficUsage: previous}}
	b.Run("heartbeat", func(b *testing.B) {
		state := newCompactTelemetryState()
		state.RecordHeartbeat(hb)
		for b.Loop() {
			state.RecordHeartbeat(hb)
		}
	})
	for _, stride := range []int{0, 100, 2} {
		rows := slices.Clone(previous)
		for i := range rows {
			rows[i].CollectedAt = rows[i].CollectedAt.Add(time.Second)
			if stride != 0 && i%stride == 0 {
				rows[i].ReceivedBytes++
			}
		}
		metrics := core.WireMessage{Type: core.WireMetrics, Metrics: host, TrafficUsage: rows}
		b.Run(fmt.Sprintf("watermark/stride=%d", stride), func(b *testing.B) {
			state := newCompactTelemetryState()
			state.watermarks = true
			for b.Loop() {
				state.RecordHeartbeat(hb)
				state.CompactMetrics(metrics)
			}
		})
	}
}

func TestTrafficSnapshotOwnershipAndEpochs(t *testing.T) {
	m, ids := snapshotTrafficRecords(5)
	first := m.publishedSnapshot()
	for _, id := range ids {
		r := m.records[id]
		r.LastCollectedAt = r.LastCollectedAt.Add(time.Second)
	}
	m.records[ids[0]].Accounting.Counters["rx"]++
	m.records[ids[1]].Process.Epoch = "restarted"
	m.records[ids[2]].CounterEpoch = "new"
	m.records[ids[3]].Policy.SharedQuota = &core.SharedTrafficQuota{ID: "shr_0000000000000001"}
	m.refreshSnapshotLocked(ids, true, "")
	second := m.publishedSnapshot()
	if first[0].Accounting.Counters["rx"] != 1 || first[1].ProcessUsage.Epoch != "process" || first[2].CounterEpoch != "counter" || first[3].ShareID != "" {
		t.Fatal("an in-flight sample was mutated")
	}
	if first[3].Accounting == second[3].Accounting || first[4].Accounting != second[4].Accounting || first[4].ProcessUsage != second[4].ProcessUsage {
		t.Fatal("stable snapshots not reused within their original binding")
	}
	changed, at := trafficwire.CompactSamples(first, second)
	restored, ok := trafficwire.ExpandSamples(first, changed, at)
	if !ok || len(changed) != 4 || !slices.Equal(restored, second) {
		t.Fatal("counter, process, or share transition lost")
	}
	// The complete published graph remains safe to encode while the next
	// collection mutates the manager's maps, slices and process counters.
	done := make(chan error, 1)
	go func() {
		for range 100 {
			if _, err := json.Marshal(m.publishedSnapshot()); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for i := range 100 {
		r := m.records[ids[4]]
		r.Accounting.Outbounds[0] = fmt.Sprint(i)
		r.Accounting.Counters["rx"]++
		r.Process.Bytes++
		m.refreshSnapshotLocked(ids, true, "")
	}
	if err := <-done; err != nil || second[4].Accounting.Outbounds[0] != "direct" || second[4].ProcessUsage.Bytes != 0 {
		t.Fatalf("concurrent publication changed old rows: %v", err)
	}
}

func TestTrafficSnapshotSettlementAndResync(t *testing.T) {
	m, backend, policies, now := sharedTrafficFixture(t)
	if err := m.SetPolicies(t.Context(), policies, "agt_shared"); err != nil {
		t.Fatal(err)
	}
	baseline := newCompactTelemetryState()
	baseline.watermarks = true
	hb := core.WireMessage{Type: core.WireHeartbeat, Heartbeat: &core.HeartbeatRequest{TrafficUsage: m.publishedSnapshot()}}
	baseline.RecordHeartbeat(hb)
	task := core.Task{Engine: policies[0].Engine, SharedTrafficID: policies[0].SharedQuota.ID}
	counter := trafficCounterName(m.records[policies[0].ID], "in", "tcp")
	backend.counters[counter] = 99
	*now = now.Add(time.Second)
	settlement, ok := m.settledSnapshot(t.Context(), task)
	if !ok || settlement[0].Blocked || settlement[0].ShareUsedBytes != 99 || &settlement[0] != &m.publishedSnapshot()[0] {
		t.Fatal("settlement is not the exact final collection")
	}
	outbox := newWireOutbox(1)
	if err := outbox.EnqueueHigh(t.Context(), core.WireMessage{Type: core.WireResult, TrafficUsage: settlement}); err != nil {
		t.Fatal(err)
	}
	backend.counters[counter]++
	*now = now.Add(time.Second)
	m.collect(t.Context(), false)
	current := m.publishedSnapshot()
	outbox.EnqueueMetric(core.WireMessage{Type: core.WireMetrics, Metrics: &core.HostMetrics{}, TrafficUsage: current})
	result, ok := outbox.Pop(t.Context())
	if !ok || result.Type != core.WireResult || len(result.TrafficUsage) != len(policies) || result.TrafficUsage[0].ShareUsedBytes != 99 {
		t.Fatal("later collection replaced or compacted the queued settlement")
	}
	metric, _ := outbox.Pop(t.Context())
	delta := baseline.CompactMetrics(metric)
	restored, ok := trafficwire.ExpandSamples(hb.Heartbeat.TrafficUsage, delta.TrafficUsage, delta.TrafficSampledAt)
	if !ok || !slices.Equal(restored, current) || !restored[0].Blocked || !restored[1].Blocked || restored[2].Blocked {
		t.Fatal("quota edge lost or settlement used as watermark baseline")
	}
	baseline.Invalidate()
	full := baseline.CompactMetrics(metric)
	if !full.TelemetryFullSync || !full.TrafficSampledAt.IsZero() || !slices.Equal(full.TrafficUsage, current) {
		t.Fatal("explicit sync omitted the settled quota state")
	}
}

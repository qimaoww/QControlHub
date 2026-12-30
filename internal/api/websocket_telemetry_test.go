package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestWSRateBucketRefillBurstAndLimit(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	bucket := newWSRateBucket(2.0, 3.0, start)

	for i := 0; i < 3; i++ {
		if !bucket.allow(start) {
			t.Fatalf("burst frame %d rejected unexpectedly", i)
		}
	}
	if bucket.allow(start) {
		t.Fatal("frame beyond initial burst was allowed")
	}
	if !bucket.allow(start.Add(500 * time.Millisecond)) {
		t.Fatal("token should have refilled after 500ms at 2/s")
	}
	if bucket.allow(start.Add(500 * time.Millisecond)) {
		t.Fatal("second frame after 500ms refill should be rate limited")
	}
	// Huge elapsed interval clamps at burst ceiling.
	afterIdle := start.Add(10 * time.Minute)
	for i := 0; i < 3; i++ {
		if !bucket.allow(afterIdle) {
			t.Fatalf("burst frame %d after idle rejected", i)
		}
	}
	if bucket.allow(afterIdle) {
		t.Fatal("refill exceeded burst cap")
	}
}

func TestSameHTTPChallenges(t *testing.T) {
	t.Parallel()
	exp := time.Date(2026, 11, 15, 1, 0, 0, 0, time.UTC)
	a := []core.HTTPChallenge{{OrderID: "ord1", Domain: "a.example", Token: "t1", Value: "v1", ExpiresAt: exp}}
	b := []core.HTTPChallenge{{OrderID: "ord1", Domain: "a.example", Token: "t1", Value: "v1", ExpiresAt: exp}}

	if !sameHTTPChallenges(nil, []core.HTTPChallenge{}) {
		t.Fatal("nil and empty slices should match to suppress empty broadcasts")
	}
	if !sameHTTPChallenges(a, b) {
		t.Fatal("equal challenge slices reported different")
	}
	b[0].Value = "v2"
	if sameHTTPChallenges(a, b) {
		t.Fatal("different challenge value reported equal")
	}
}

func TestSameHostMetricsSnapshotAndMergeCompact(t *testing.T) {
	t.Parallel()
	ts := time.Date(2026, 11, 15, 1, 0, 0, 0, time.UTC)
	rateAvail := true
	prev := core.HostMetrics{
		CollectedAt:          ts,
		CPUAvailable:         true,
		CPUPercent:           12.5,
		NetworkRateAvailable: &rateAvail,
		NetworkInterfaces:    []core.HostNetworkInterface{{Name: "eth0", Addresses: []string{"10.0.0.2/24"}}},
		BBR:                  &core.SystemBBRStatus{CollectedAt: ts, Available: true, CongestionControl: "bbr"},
		ClockSync:            &core.ClockSyncStatus{Status: "synchronized", CheckedAt: ts},
	}

	// Advancing CollectedAt with omitted nested snapshots should be recognized as unchanged.
	compactUnchanged := core.HostMetrics{
		CollectedAt:          ts.Add(time.Second),
		CPUAvailable:         true,
		CPUPercent:           12.5,
		NetworkRateAvailable: &rateAvail,
	}
	if !sameHostMetricsSnapshot(prev, compactUnchanged) {
		t.Fatal("compact snapshot with identical scalars treated as changed")
	}

	resized := compactUnchanged
	resized.CPUCores = 4
	if sameHostMetricsSnapshot(prev, resized) {
		t.Fatal("changed CPU core count treated as identical")
	}

	compactChanged := compactUnchanged
	compactChanged.CPUPercent = 25.0
	if sameHostMetricsSnapshot(prev, compactChanged) {
		t.Fatal("changed CPUPercent treated as identical")
	}

	merged := mergeCompactHostMetrics(&prev, compactChanged)
	if merged.CPUPercent != 25.0 || len(merged.NetworkInterfaces) != 1 || merged.BBR == nil || merged.ClockSync == nil {
		t.Fatalf("compact merge dropped prior nested snapshots: %+v", merged)
	}
	// Mutating source slice must not affect merged copy.
	prev.NetworkInterfaces[0].Addresses[0] = "192.0.2.99/24"
	if merged.NetworkInterfaces[0].Addresses[0] != "10.0.0.2/24" {
		t.Fatalf("merged NetworkInterfaces aliases previous slice: %+v", merged.NetworkInterfaces)
	}

	// Present empty interface slice explicitly replaces prior interfaces.
	clearedIfaces := compactUnchanged
	clearedIfaces.NetworkInterfaces = []core.HostNetworkInterface{}
	if sameHostMetricsSnapshot(prev, clearedIfaces) {
		t.Fatal("explicit empty NetworkInterfaces should differ from non-empty snapshot")
	}
	if sameHostMetricsSnapshot(compactUnchanged, clearedIfaces) || !sameHostMetricsSnapshot(clearedIfaces, compactUnchanged) {
		t.Fatal("first explicit clear after reconnect must be written; a later omission must not rewrite it")
	}
}

func TestSamePortTrafficUsageSliceAndClone(t *testing.T) {
	t.Parallel()
	ts := time.Date(2026, 11, 15, 1, 0, 0, 0, time.UTC)
	items := []core.PortTrafficUsage{{
		PolicyID:              "pol1",
		ShareID:               "shr1",
		CollectedAt:           ts,
		CounterEpoch:          "boot-1",
		LifetimeReceivedBytes: 1000,
		ReceivedBytes:         500,
		Accounting: &core.TrafficAccounting{
			Source:         "listener",
			Inbound:        "mixed-1",
			Outbounds:      []string{"direct"},
			ProcessEpoch:   "proc-1",
			ClientReceived: 500,
			Counters:       map[string]uint64{"tcp": 500},
		},
	}}
	data, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	var cloned []core.PortTrafficUsage
	if err := json.Unmarshal(data, &cloned); err != nil {
		t.Fatal(err)
	}
	if !samePortTrafficUsageSlice(items, cloned) {
		t.Fatal("cloned slice does not compare equal")
	}
	// Advancing CollectedAt invalidates equality so live rate calculations still persist.
	items[0].CollectedAt = ts.Add(time.Second)
	if samePortTrafficUsageSlice(items, cloned) {
		t.Fatal("CollectedAt change was incorrectly ignored")
	}
	items[0].CollectedAt = ts
	items[0].Accounting.ClientReceived = 999
	if samePortTrafficUsageSlice(items, cloned) {
		t.Fatal("Accounting scalar mutation leaked into clone")
	}
	items[0].Accounting.ClientReceived = 500
	items[0].Accounting.Counters["tcp"] = 999
	if samePortTrafficUsageSlice(items, cloned) {
		t.Fatal("Accounting map mutation leaked into clone")
	}
}

func TestFilterTrafficUsageForPersistCoalescesIdleAndDecaysRates(t *testing.T) {
	base := time.Date(2026, 11, 15, 23, 59, 50, 0, time.UTC)
	makeRow := func(id string, at time.Time, rx uint64) core.PortTrafficUsage {
		return core.PortTrafficUsage{
			PolicyID:              id,
			ResetGeneration:       1,
			CollectedAt:           at,
			CounterEpoch:          "epoch-1",
			EnforcementAvailable:  true,
			ReceivedBytes:         rx,
			UsedBytes:             rx,
			LifetimeReceivedBytes: rx,
		}
	}
	persisted := make(map[string]persistedTrafficState)

	// Initial sample for both policies always persists.
	t0 := base
	s0 := []core.PortTrafficUsage{makeRow("pol1", t0, 100), makeRow("pol2", t0, 50)}
	got := filterTrafficUsageForPersist(persisted, s0, t0)
	if len(got) != 2 {
		t.Fatalf("initial sample persisted %d rows, want 2", len(got))
	}
	recordPersistedTrafficUsage(persisted, got, t0)

	// Idle 2s later: zero counters changed and neither had active rate -> coalesced.
	t1 := t0.Add(2 * time.Second)
	s1 := []core.PortTrafficUsage{makeRow("pol1", t1, 100), makeRow("pol2", t1, 50)}
	if got := filterTrafficUsageForPersist(persisted, s1, t1); len(got) != 0 {
		t.Fatalf("idle sample persisted %d rows, want 0", len(got))
	}

	// Only pol1 receives traffic: only pol1 persists (pol2 stays coalesced).
	t2 := t1.Add(2 * time.Second)
	s2 := []core.PortTrafficUsage{makeRow("pol1", t2, 300), makeRow("pol2", t2, 50)}
	got = filterTrafficUsageForPersist(persisted, s2, t2)
	if len(got) != 1 || got[0].PolicyID != "pol1" {
		t.Fatalf("mixed sample persisted %+v, want only pol1", got)
	}
	recordPersistedTrafficUsage(persisted, got, t2)

	// Next tick after traffic stops: pol1 MUST persist once to decay live BPS back to 0.
	t3 := t2.Add(2 * time.Second)
	s3 := []core.PortTrafficUsage{makeRow("pol1", t3, 300), makeRow("pol2", t3, 50)}
	got = filterTrafficUsageForPersist(persisted, s3, t3)
	if len(got) != 1 || got[0].PolicyID != "pol1" {
		t.Fatalf("rate-decay sample persisted %+v, want only pol1", got)
	}
	recordPersistedTrafficUsage(persisted, got, t3)

	// Next idle tick: both pol1 and pol2 are now coalesced.
	t4 := t3.Add(2 * time.Second)
	s4 := []core.PortTrafficUsage{makeRow("pol1", t4, 300), makeRow("pol2", t4, 50)}
	if got := filterTrafficUsageForPersist(persisted, s4, t4); len(got) != 0 {
		t.Fatalf("post-decay idle sample persisted %d rows, want 0", len(got))
	}

	// Crossing UTC midnight persists immediately even before wsMaxIdleTrafficKeepalive.
	tMidnight := base.Add(12 * time.Second) // 00:00:02 next UTC day
	sMidnight := []core.PortTrafficUsage{makeRow("pol1", tMidnight, 300), makeRow("pol2", tMidnight, 50)}
	got = filterTrafficUsageForPersist(persisted, sMidnight, tMidnight)
	if len(got) != 2 {
		t.Fatalf("UTC day rollover persisted %d rows, want 2", len(got))
	}
	recordPersistedTrafficUsage(persisted, got, tMidnight)

	// After wsMaxIdleTrafficKeepalive elapses, idle checkpoint persists again.
	tKeepalive := tMidnight.Add(wsMaxIdleTrafficKeepalive)
	sKeepalive := []core.PortTrafficUsage{makeRow("pol1", tKeepalive, 300), makeRow("pol2", tKeepalive, 50)}
	if got := filterTrafficUsageForPersist(persisted, sKeepalive, tKeepalive); len(got) != 2 {
		t.Fatalf("idle keepalive checkpoint persisted %d rows, want 2", len(got))
	}
}

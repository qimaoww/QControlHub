package core

import (
	"testing"
	"time"
)

func TestDashboardProbeHistoryBucketsAndGaps(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	hop := 1
	avg := 210.0
	ok := &DashboardProbeDirectionMetrics{Reached: true, AvgMS: &avg, LossPercent: 20}
	failed := &DashboardProbeDirectionMetrics{Reached: false, AvgMS: &avg}
	pair := DashboardProbePair{ID: "example", Nodes: make([]DiagnosticEndpoint, 3)}
	result := AggregateDashboardProbeHistory(pair, "1h", &hop, now, []DashboardProbeSample{
		{SampledAt: now.Add(-time.Hour - time.Second), Hops: []DashboardProbeHopMetrics{{HopIndex: 1, Forward: ok}}},
		{SampledAt: now.Add(-time.Hour), Hops: []DashboardProbeHopMetrics{{HopIndex: 1, Forward: failed}}},
		{SampledAt: now.Add(-time.Minute), Hops: []DashboardProbeHopMetrics{{HopIndex: 0, Forward: failed}}},
		{SampledAt: now, Hops: []DashboardProbeHopMetrics{{HopIndex: 1, Forward: ok}}},
		{SampledAt: now.Add(time.Second), Hops: []DashboardProbeHopMetrics{{HopIndex: 1, Forward: ok}}},
	})
	fwd := result.Summary.Forward
	if fwd == nil || fwd.SampleCount != 2 || fwd.ReachedCount != 1 || fwd.LossPercent != 60 || fwd.AvgMS == nil || *fwd.AvgMS != avg {
		t.Fatalf("incorrect hop statistics: %+v", fwd)
	}
	if len(result.Points) != 30 || result.Points[0].Forward.AvgMS != nil ||
		result.Points[1].SampleCount != 0 || result.Points[1].Forward != nil || result.Points[29].SampleCount != 1 ||
		!result.Points[29].BucketEnd.Equal(now) {
		t.Fatalf("incorrect bucket boundaries or gaps: %+v", result.Points)
	}
}

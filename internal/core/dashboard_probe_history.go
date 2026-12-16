package core

import "time"

const DashboardProbeRetentionWindow = 7 * 24 * time.Hour

type DashboardProbeHistoryResponse struct {
	PairID        string                       `json:"pair_id"`
	Range         string                       `json:"range"`
	BucketSeconds int                          `json:"bucket_seconds"`
	From          time.Time                    `json:"from"`
	To            time.Time                    `json:"to"`
	Bidirectional bool                         `json:"bidirectional"`
	HopIndex      *int                         `json:"hop_index,omitempty"`
	Summary       DashboardProbeHistorySummary `json:"summary"`
	Points        []DashboardProbeHistoryPoint `json:"points"`
}

type DashboardProbeHistorySummary struct {
	SampleCount int                                  `json:"sample_count"`
	Forward     *DashboardProbeHistoryDirectionStats `json:"forward,omitempty"`
	Reverse     *DashboardProbeHistoryDirectionStats `json:"reverse,omitempty"`
}

type DashboardProbeHistoryDirectionStats struct {
	SampleCount  int      `json:"sample_count"`
	ReachedCount int      `json:"reached_count"`
	AvgMS        *float64 `json:"avg_ms,omitempty"`
	MinMS        *float64 `json:"min_ms,omitempty"`
	MaxMS        *float64 `json:"max_ms,omitempty"`
	LossPercent  float64  `json:"loss_percent"`
}

type DashboardProbeHistoryPoint struct {
	BucketStart time.Time `json:"bucket_start"`
	BucketEnd   time.Time `json:"bucket_end"`
	DashboardProbeHistorySummary
}

func DashboardProbeHistoryWindow(period string) (window, bucket time.Duration) {
	switch period {
	case "1h":
		return time.Hour, 2 * time.Minute
	case "6h":
		return 6 * time.Hour, 10 * time.Minute
	case "24h":
		return 24 * time.Hour, 30 * time.Minute
	case "7d":
		return DashboardProbeRetentionWindow, 3 * time.Hour
	}
	return 0, 0
}

type dashboardProbeDirectionTally struct {
	stats               DashboardProbeHistoryDirectionStats
	latencyCount        int
	latencySum, lossSum float64
}

func (t *dashboardProbeDirectionTally) add(d *DashboardProbeDirectionMetrics) {
	outcome := d.MeasurementOutcome()
	if outcome == DashboardProbeInconclusive {
		return
	}
	t.stats.SampleCount++
	if outcome == DashboardProbeUnreachable {
		t.lossSum += 100
		return
	}
	t.stats.ReachedCount++
	t.lossSum += d.LossPercent
	if d.AvgMS == nil {
		return
	}
	t.latencyCount++
	t.latencySum += *d.AvgMS
	low, high := d.AvgMS, d.AvgMS
	if d.MinMS != nil {
		low = d.MinMS
	}
	if d.MaxMS != nil {
		high = d.MaxMS
	}
	if t.stats.MinMS == nil || *low < *t.stats.MinMS {
		t.stats.MinMS = low
	}
	if t.stats.MaxMS == nil || *high > *t.stats.MaxMS {
		t.stats.MaxMS = high
	}
}

func (t dashboardProbeDirectionTally) result() *DashboardProbeHistoryDirectionStats {
	if t.stats.SampleCount == 0 {
		return nil
	}
	t.stats.LossPercent = t.lossSum / float64(t.stats.SampleCount)
	if t.latencyCount > 0 {
		avg := t.latencySum / float64(t.latencyCount)
		t.stats.AvgMS = &avg
	}
	return &t.stats
}

type dashboardProbeBucket struct {
	count            int
	forward, reverse dashboardProbeDirectionTally
}

func (b *dashboardProbeBucket) add(fwd, rev *DashboardProbeDirectionMetrics) {
	b.count++
	b.forward.add(fwd)
	b.reverse.add(rev)
}

func (b dashboardProbeBucket) result() DashboardProbeHistorySummary {
	return DashboardProbeHistorySummary{SampleCount: b.count, Forward: b.forward.result(), Reverse: b.reverse.result()}
}

// AggregateDashboardProbeHistory retains empty buckets and averages per-run loss
// (end-to-end loss is not the sum of packet counters from individual hops).
func AggregateDashboardProbeHistory(pair DashboardProbePair, period string, hop *int, now time.Time, samples []DashboardProbeSample) DashboardProbeHistoryResponse {
	history := NewDashboardProbeHistory(pair, period, hop, now)
	for _, sample := range samples {
		history.Add(sample)
	}
	return history.Result()
}

// DashboardProbeHistory keeps one tally per output bucket, not one object per
// measurement. Callers can discard each decoded sample immediately after Add.
type DashboardProbeHistory struct {
	response  DashboardProbeHistoryResponse
	bucket    time.Duration
	singleHop bool
	buckets   []dashboardProbeBucket
	summary   dashboardProbeBucket
}

func NewDashboardProbeHistory(pair DashboardProbePair, period string, hop *int, now time.Time) *DashboardProbeHistory {
	window, bucket := DashboardProbeHistoryWindow(period)
	now = now.UTC()
	history := &DashboardProbeHistory{
		response: DashboardProbeHistoryResponse{
			PairID: pair.ID, Range: period, HopIndex: hop, Bidirectional: pair.Bidirectional,
			BucketSeconds: int(bucket / time.Second), From: now.Add(-window), To: now,
		},
		bucket: bucket, singleHop: len(pair.Nodes) <= 2,
	}
	if bucket > 0 {
		history.buckets = make([]dashboardProbeBucket, int(window/bucket))
	}
	return history
}

func (h *DashboardProbeHistory) Add(sample DashboardProbeSample) {
	if h.bucket == 0 || sample.SampledAt.Before(h.response.From) || sample.SampledAt.After(h.response.To) {
		return
	}
	forward, reverse := sample.Forward, sample.Reverse
	if hop := h.response.HopIndex; hop != nil && (!h.singleHop || len(sample.Hops) != 0) {
		forward, reverse = nil, nil
		for _, segment := range sample.Hops {
			if segment.HopIndex == *hop {
				forward, reverse = segment.Forward, segment.Reverse
				break
			}
		}
	}
	if !h.response.Bidirectional {
		reverse = nil
	}
	if h.response.HopIndex != nil && forward == nil && reverse == nil {
		return
	}
	index := min(len(h.buckets)-1, int(sample.SampledAt.Sub(h.response.From)/h.bucket))
	h.buckets[index].add(forward, reverse)
	h.summary.add(forward, reverse)
}

func (h *DashboardProbeHistory) Result() DashboardProbeHistoryResponse {
	result := h.response
	result.Summary = h.summary.result()
	result.Points = make([]DashboardProbeHistoryPoint, len(h.buckets))
	for i, tally := range h.buckets {
		start := result.From.Add(time.Duration(i) * h.bucket)
		result.Points[i] = DashboardProbeHistoryPoint{BucketStart: start, BucketEnd: start.Add(h.bucket), DashboardProbeHistorySummary: tally.result()}
	}
	return result
}

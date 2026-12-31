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
	Stats               DashboardProbeHistoryDirectionStats
	LatencyCount        int
	LatencySum, LossSum float64
}

func (t *dashboardProbeDirectionTally) add(d *DashboardProbeDirectionMetrics) {
	outcome := d.MeasurementOutcome()
	if outcome == DashboardProbeInconclusive {
		return
	}
	t.Stats.SampleCount++
	if outcome == DashboardProbeUnreachable {
		t.LossSum += 100
		return
	}
	t.Stats.ReachedCount++
	t.LossSum += d.LossPercent
	if d.AvgMS == nil {
		return
	}
	t.LatencyCount++
	t.LatencySum += *d.AvgMS
	low, high := d.AvgMS, d.AvgMS
	if d.MinMS != nil {
		low = d.MinMS
	}
	if d.MaxMS != nil {
		high = d.MaxMS
	}
	t.addBounds(low, high)
}

func (t *dashboardProbeDirectionTally) merge(other dashboardProbeDirectionTally) {
	t.Stats.SampleCount += other.Stats.SampleCount
	t.Stats.ReachedCount += other.Stats.ReachedCount
	t.LatencyCount += other.LatencyCount
	t.LatencySum += other.LatencySum
	t.LossSum += other.LossSum
	if other.LatencyCount > 0 {
		t.addBounds(other.Stats.MinMS, other.Stats.MaxMS)
	}
}

func (t *dashboardProbeDirectionTally) addBounds(low, high *float64) {
	if t.Stats.MinMS == nil || *low < *t.Stats.MinMS {
		t.Stats.MinMS = low
	}
	if t.Stats.MaxMS == nil || *high > *t.Stats.MaxMS {
		t.Stats.MaxMS = high
	}
}

func (t dashboardProbeDirectionTally) result() *DashboardProbeHistoryDirectionStats {
	if t.Stats.SampleCount == 0 {
		return nil
	}
	t.Stats.LossPercent = t.LossSum / float64(t.Stats.SampleCount)
	if t.LatencyCount > 0 {
		avg := t.LatencySum / float64(t.LatencyCount)
		t.Stats.AvgMS = &avg
	}
	return &t.Stats
}

// DashboardProbeHistoryTally stores additive measurements, not averages of
// averages. Probes with missing latency still contribute to loss and reachability.
type DashboardProbeHistoryTally struct {
	Count            int
	Forward, Reverse dashboardProbeDirectionTally
}

func (b *DashboardProbeHistoryTally) merge(other DashboardProbeHistoryTally) {
	b.Count += other.Count
	b.Forward.merge(other.Forward)
	b.Reverse.merge(other.Reverse)
}

func (b *DashboardProbeHistoryTally) Add(sample DashboardProbeSample, hop *int, singleHop, bidirectional bool) {
	fwd, rev := sample.Forward, sample.Reverse
	if hop != nil && (!singleHop || len(sample.Hops) != 0) {
		fwd, rev = nil, nil
		for _, segment := range sample.Hops {
			if segment.HopIndex == *hop {
				fwd, rev = segment.Forward, segment.Reverse
				break
			}
		}
	}
	if !bidirectional {
		rev = nil
	}
	if hop != nil && fwd == nil && rev == nil {
		return
	}
	b.Count++
	b.Forward.add(fwd)
	b.Reverse.add(rev)
}

func (b DashboardProbeHistoryTally) result() DashboardProbeHistorySummary {
	return DashboardProbeHistorySummary{SampleCount: b.Count, Forward: b.Forward.result(), Reverse: b.Reverse.result()}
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
	buckets   []DashboardProbeHistoryTally
	summary   DashboardProbeHistoryTally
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
		history.buckets = make([]DashboardProbeHistoryTally, int(window/bucket))
	}
	return history
}

func (h *DashboardProbeHistory) Add(sample DashboardProbeSample) {
	if h.bucket == 0 || sample.SampledAt.Before(h.response.From) || sample.SampledAt.After(h.response.To) {
		return
	}
	var tally DashboardProbeHistoryTally
	tally.Add(sample, h.response.HopIndex, h.singleHop, h.response.Bidirectional)
	h.AddTally(sample.SampledAt, tally)
}

// AddTally accepts a span known to fit wholly within one output bucket.
func (h *DashboardProbeHistory) AddTally(at time.Time, tally DashboardProbeHistoryTally) {
	index := min(len(h.buckets)-1, int(at.Sub(h.response.From)/h.bucket))
	h.buckets[index].merge(tally)
	h.summary.merge(tally)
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

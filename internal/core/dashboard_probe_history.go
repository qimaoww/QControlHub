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
	window, bucket := DashboardProbeHistoryWindow(period)
	now = now.UTC()
	result := DashboardProbeHistoryResponse{PairID: pair.ID, Range: period, HopIndex: hop, BucketSeconds: int(bucket / time.Second), To: now, From: now.Add(-window), Bidirectional: pair.Bidirectional, Points: []DashboardProbeHistoryPoint{}}
	if bucket == 0 {
		return result
	}
	buckets := make([]dashboardProbeBucket, int(window/bucket))
	var summary dashboardProbeBucket
	for _, s := range samples {
		if s.SampledAt.Before(result.From) || s.SampledAt.After(now) {
			continue
		}
		fwd, rev := s.Forward, s.Reverse
		if hop != nil {
			fwd, rev = nil, nil
			for _, h := range s.Hops {
				if h.HopIndex == *hop {
					fwd, rev = h.Forward, h.Reverse
					break
				}
			}
			if fwd == nil && rev == nil && len(pair.Nodes) <= 2 && len(s.Hops) == 0 {
				fwd, rev = s.Forward, s.Reverse
			}
		}
		if !pair.Bidirectional {
			rev = nil
		}
		if hop != nil && fwd == nil && rev == nil {
			continue
		}
		index := min(len(buckets)-1, int(s.SampledAt.Sub(result.From)/bucket))
		buckets[index].add(fwd, rev)
		summary.add(fwd, rev)
	}
	result.Summary = summary.result()
	for i, tally := range buckets {
		start := result.From.Add(time.Duration(i) * bucket)
		result.Points = append(result.Points, DashboardProbeHistoryPoint{BucketStart: start, BucketEnd: start.Add(bucket), DashboardProbeHistorySummary: tally.result()})
	}
	return result
}

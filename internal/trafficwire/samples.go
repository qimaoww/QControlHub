package trafficwire

import (
	"slices"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

// A mixed delta may contain thousands of wide records. Track positions until
// the final size is known instead of growing and copying the records. The
// common all/none cases borrow the entire snapshot or allocate nothing.
type sampleSelection struct {
	prefix int
	rest   []int
}

func (s *sampleSelection) add(i int) {
	if i == s.prefix {
		s.prefix++
	} else {
		s.rest = append(s.rest, i)
	}
}

func (s *sampleSelection) rows(current []core.PortTrafficUsage) []core.PortTrafficUsage {
	if s.prefix == len(current) {
		return current
	}
	if s.prefix == 0 && len(s.rest) == 0 {
		return nil
	}
	// Do not retain a large previous collection for a short prefix.
	out := make([]core.PortTrafficUsage, s.prefix+len(s.rest))
	copy(out, current[:s.prefix])
	for i, index := range s.rest {
		out[s.prefix+i] = current[index]
	}
	return out
}

// ChangedUsage compares sorted, immutable snapshots from TrafficManager. The
// common cases (same sample, or all ports sampled again) need no new slice.
func ChangedUsage(previous, current []core.PortTrafficUsage) []core.PortTrafficUsage {
	if len(previous) == 0 || len(current) == 0 {
		return current
	}
	if len(previous) == len(current) && &previous[0] == &current[0] {
		return nil
	}
	var changed sampleSelection
	for i := range current {
		for len(previous) > 0 && previous[0].PolicyID < current[i].PolicyID {
			previous = previous[1:]
		}
		if len(previous) > 0 && previous[0].CollectedAt.Equal(current[i].CollectedAt) && previous[0].SameReading(&current[i]) {
			continue
		}
		changed.add(i)
	}
	return changed.rows(current)
}

// CompactSamples encodes one synchronized collection. Keep explicit rows for
// counter changes, errors and enforcement transitions. A changed policy set or
// nonuniform clock uses the existing wire format, including its batch limits.
func CompactSamples(previous, current []core.PortTrafficUsage) ([]core.PortTrafficUsage, time.Time) {
	if len(current) == 0 || len(previous) != len(current) {
		return current, time.Time{}
	}
	at := current[0].CollectedAt
	var changed sampleSelection
	for i := range current {
		before, next := &previous[i], &current[i]
		if before.PolicyID != next.PolicyID || !at.Equal(next.CollectedAt) || !at.After(before.CollectedAt) {
			return current, time.Time{}
		}
		if reusable(before) && before.SameReading(next) {
			continue
		}
		changed.add(i)
	}
	if changed.prefix == len(current) {
		return current, time.Time{}
	}
	return changed.rows(current), at
}

func reusable(row *core.PortTrafficUsage) bool {
	return !row.CollectedAt.IsZero() && row.CounterEpoch != "" && row.EnforcementAvailable &&
		row.EnforcementError == "" && !row.Blocked && row.ReceiveBPS == 0 && row.SendBPS == 0
}

// ExpandSamples never infers a port from database state. The ordered policy
// set belongs to this connection, and every restored row still goes through
// the normal generation, accounting, period and sample-time checks in Store.
func ExpandSamples(previous, changed []core.PortTrafficUsage, at time.Time) ([]core.PortTrafficUsage, bool) {
	if len(previous) == 0 || len(changed) >= len(previous) {
		return nil, false
	}
	result := slices.Clone(previous)
	for i := range result {
		row := &result[i]
		if !at.After(row.CollectedAt) {
			return nil, false
		}
		if len(changed) > 0 && changed[0].PolicyID == row.PolicyID {
			if !changed[0].CollectedAt.Equal(at) {
				return nil, false
			}
			*row = changed[0]
			changed = changed[1:]
		} else if reusable(row) {
			row.CollectedAt = at
		} else {
			return nil, false
		}
	}
	if len(changed) != 0 {
		return nil, false
	}
	return result, true
}

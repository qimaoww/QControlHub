package trafficwire

import (
	"slices"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

// CompactSamples encodes one synchronized collection. Keep explicit rows for
// counter changes, errors and enforcement transitions. A changed policy set or
// nonuniform clock uses the existing wire format, including its batch limits.
func CompactSamples(previous, current []core.PortTrafficUsage) ([]core.PortTrafficUsage, time.Time) {
	if len(current) == 0 || len(previous) != len(current) {
		return current, time.Time{}
	}
	at := current[0].CollectedAt
	var changed []core.PortTrafficUsage
	for i := range current {
		before, next := &previous[i], &current[i]
		if before.PolicyID != next.PolicyID || !at.Equal(next.CollectedAt) || !at.After(before.CollectedAt) {
			return current, time.Time{}
		}
		if reusable(before) && before.SameReading(next) {
			continue
		}
		if len(changed) == i {
			changed = current[: i+1 : i+1]
		} else {
			changed = append(changed, *next)
		}
	}
	if len(changed) == len(current) {
		return current, time.Time{}
	}
	return changed, at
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

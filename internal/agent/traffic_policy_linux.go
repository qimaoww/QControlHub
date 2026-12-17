package agent

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func (manager *TrafficManager) settledSnapshot(ctx context.Context, task core.Task) ([]core.PortTrafficUsage, bool) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	err := manager.collectLocked(ctx, false)
	settled := err == nil
	// The result owns this immutable sample, not the next telemetry baseline.
	// Later collections publish new slices even while delivery is blocked.
	snapshot := manager.publishedSnapshot()
	for _, usage := range snapshot {
		record := manager.records[usage.PolicyID]
		if record != nil && record.Policy.Engine == task.Engine &&
			sharedQuotaID(record.Policy.SharedQuota) == task.SharedTrafficID && !usage.EnforcementAvailable {
			settled = false
		}
	}
	return snapshot, settled
}

func (manager *TrafficManager) refreshSnapshotLocked(ids []string, available bool, message string) {
	previous := manager.publishedSnapshot()
	result := make([]core.PortTrafficUsage, 0, len(ids))
	for i, id := range ids {
		record := manager.records[id]
		shareID := sharedQuotaID(record.Policy.SharedQuota)
		// Reuse only immutable nested values for the same binding and epoch.
		// Membership changes can shift sorted positions; a miss just copies.
		var prior *core.PortTrafficUsage
		if i < len(previous) && previous[i].PolicyID == id && previous[i].ShareID == shareID &&
			previous[i].ResetGeneration == record.Policy.ResetGeneration && previous[i].CounterEpoch == record.CounterEpoch {
			prior = &previous[i]
		}
		var accounting *core.TrafficAccounting
		if prior != nil && trafficAccountingPersistedEqual(prior.Accounting, record.Accounting) {
			accounting = prior.Accounting
		} else {
			accounting = cloneTrafficAccounting(record.Accounting)
		}
		healthMessage := message
		if record.AccountingError != "" {
			if healthMessage != "" {
				healthMessage += "; "
			}
			healthMessage += "dual accounting unavailable: " + record.AccountingError
		}
		if len(healthMessage) > 500 {
			healthMessage = string([]rune(healthMessage)[:min(500, len([]rune(healthMessage)))])
		}
		var process *core.SharedProcessUsage
		if record.Process.Epoch != "" {
			if prior != nil && prior.ProcessUsage != nil && *prior.ProcessUsage == record.Process.SharedProcessUsage {
				process = prior.ProcessUsage
			} else {
				sample := record.Process.SharedProcessUsage
				process = &sample
			}
		}
		result = append(result, core.PortTrafficUsage{ProcessUsage: process,
			PolicyID: id, ResetGeneration: record.Policy.ResetGeneration,
			ReceivedBytes: record.ReceivedBytes, SentBytes: record.SentBytes,
			UsedBytes: trafficUsed(record), ReceiveBPS: record.ReceiveBPS, SendBPS: record.SendBPS,
			PeriodStart: record.PeriodStart, PeriodEnd: record.PeriodEnd, Blocked: record.Blocked,
			EnforcementAvailable: available && !(record.AccountingError != "" && (record.Policy.SharedQuota != nil || accounting != nil && accounting.Source != "listener")), EnforcementError: healthMessage,
			CollectedAt: record.LastCollectedAt, CounterEpoch: record.CounterEpoch,
			LifetimeReceivedBytes: record.LifetimeReceivedBytes, LifetimeSentBytes: record.LifetimeSentBytes,
			Accounting: accounting,
			ShareID:    shareID, ShareUsedBytes: record.ShareUsedBytes,
		})
	}
	manager.snapshot.Store(&result)
}

func cloneTrafficAccounting(accounting *core.TrafficAccounting) *core.TrafficAccounting {
	if accounting == nil {
		return nil
	}
	clone := *accounting
	clone.Counters = maps.Clone(accounting.Counters)
	clone.Outbounds = slices.Clone(accounting.Outbounds)
	return &clone
}

func sameTrafficCounter(left, right core.PortTrafficPolicy) bool {
	return left.Engine == right.Engine && left.Port == right.Port && left.Protocol == right.Protocol && left.Cycle == right.Cycle &&
		core.UTCDate(left.CycleAnchor).Equal(core.UTCDate(right.CycleAnchor)) && left.ResetGeneration == right.ResetGeneration
}

func sharedQuotaID(quota *core.SharedTrafficQuota) string {
	if quota == nil {
		return ""
	}
	return quota.ID
}

func sameSharedQuota(left, right *core.SharedTrafficQuota) bool {
	return left == nil && right == nil || left != nil && right != nil &&
		left.ProcessMetering == right.ProcessMetering && reflect.DeepEqual(left.ProcessAck, right.ProcessAck) && left.ProxyIngressRevision == right.ProxyIngressRevision && reflect.DeepEqual(left.ProxyIngresses, right.ProxyIngresses) && left.ID == right.ID && left.LimitBytes == right.LimitBytes && left.UsedBytes == right.UsedBytes &&
		left.PortUsedBytes == right.PortUsedBytes && left.CounterEpoch == right.CounterEpoch &&
		left.LifetimeReceivedBytes == right.LifetimeReceivedBytes && left.LifetimeSentBytes == right.LifetimeSentBytes && left.Revoked == right.Revoked && slices.Equal(left.Engines, right.Engines)
}

// Each listener contributes its own unacknowledged bytes. Listeners on the
// same private engine repeat the same process sample and the same share total.
func sharedTrafficTotals(records map[string]*trafficRecord) map[string]uint64 {
	type instance struct {
		share  string
		engine core.Engine
	}
	totals := make(map[string]uint64)
	portPending := make(map[string]uint64)
	processPending := make(map[instance]uint64)
	for _, record := range records {
		q := record.Policy.SharedQuota
		if q == nil {
			continue
		}
		totals[q.ID] = max(totals[q.ID], q.UsedBytes)
		if record.ShareUsedBytes > q.PortUsedBytes {
			portPending[q.ID] = saturatedTrafficAdd(portPending[q.ID], record.ShareUsedBytes-q.PortUsedBytes)
		}
		if record.Process.Epoch == "" {
			continue
		}
		var settled uint64
		if ack := q.ProcessAck; ack != nil && ack.Epoch == record.Process.Epoch {
			settled = ack.Bytes
		}
		if record.Process.Bytes > settled {
			key := instance{q.ID, record.Policy.Engine}
			processPending[key] = max(processPending[key], record.Process.Bytes-settled)
		}
	}
	for id, bytes := range portPending {
		totals[id] = saturatedTrafficAdd(totals[id], bytes)
	}
	for key, bytes := range processPending {
		totals[key.share] = saturatedTrafficAdd(totals[key.share], bytes)
	}
	return totals
}

func (manager *TrafficManager) authorizeSharedDeployment(ctx context.Context, shareID string, endpoints []core.PortTrafficEndpoint, requireRetainedAccounting bool) error {
	if manager == nil || !core.ValidAgentShareID(shareID) || len(endpoints) == 0 {
		return errors.New("shared traffic manager or allocation is unavailable")
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if err := manager.collectLocked(ctx, false); err != nil {
		return fmt.Errorf("shared traffic enforcement is unavailable: %w", err)
	}
	used := sharedTrafficTotals(manager.records)[shareID]
	for _, endpoint := range endpoints {
		var matched bool
		for _, record := range manager.records {
			quota := record.Policy.SharedQuota
			if quota != nil && quota.ID == shareID && record.Policy.Port == endpoint.Port && record.Policy.Engine == endpoint.Engine {
				if !quota.AllowsEngine(endpoint.Engine) || record.Blocked || (quota.LimitBytes > 0 && used >= quota.LimitBytes) {
					return errors.New("shared Agent access is revoked or its cumulative allowance is exhausted")
				}
				if manager.processSource != nil && (!quota.ProcessMetering || record.Process.GroupInode == 0) {
					return errors.New("shared process quota enforcement is not ready")
				}
				if (requireRetainedAccounting || quota.ProcessMetering) && record.AccountingError != "" {
					return fmt.Errorf("shared port %d accounting is unavailable: %s", endpoint.Port, record.AccountingError)
				}
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("shared port %d has no enforced allocation", endpoint.Port)
		}
	}
	return nil
}

func sortedTrafficRecordIDs(records map[string]*trafficRecord) []string {
	ids := make([]string, 0, len(records))
	for id := range records {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func policyKernelCounters(counters map[string]uint64, policy core.PortTrafficPolicy) (uint64, uint64) {
	var received, sent uint64
	for _, protocol := range trafficProtocols(policy.Protocol) {
		received = saturatedTrafficAdd(received, counters[trafficRuleComment(policy.ID, "in", protocol)])
		sent = saturatedTrafficAdd(sent, counters[trafficRuleComment(policy.ID, "out", protocol)])
	}
	return received, sent
}

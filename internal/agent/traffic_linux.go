package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

const (
	trafficTableName          = "qcontrolhub"
	trafficCollectionEvery    = time.Second
	trafficMaxIdleCollect     = 5 * time.Second
	trafficEmptyCollectEvery  = 30 * time.Second
	trafficCheckpointInterval = 15 * time.Second
	trafficStateMaxBytes      = (2 << 20) * (core.MaxTrafficPorts/core.LegacyTrafficPorts + 1)
)

type trafficCounterBackend interface {
	Counters(context.Context) (map[string]uint64, bool, error)
	Replace(context.Context, string) error
}

type trafficRecord struct {
	Process               processCheckpoint       `json:"process,omitzero"`
	ShareUsedBytes        uint64                  `json:"share_used_bytes,omitempty"`
	Accounting            *core.TrafficAccounting `json:"accounting,omitempty"`
	AccountingError       string                  `json:"-"`
	Policy                core.PortTrafficPolicy  `json:"policy"`
	ReceivedBytes         uint64                  `json:"received_bytes,omitempty"`
	SentBytes             uint64                  `json:"sent_bytes,omitempty"`
	LastKernelReceived    uint64                  `json:"last_kernel_received,omitempty"`
	LastKernelSent        uint64                  `json:"last_kernel_sent,omitempty"`
	PeriodStart           time.Time               `json:"period_start"`
	PeriodEnd             time.Time               `json:"period_end"`
	Blocked               bool                    `json:"blocked,omitempty"`
	ReceiveBPS            uint64                  `json:"-"`
	SendBPS               uint64                  `json:"-"`
	LastCollectedAt       time.Time               `json:"-"`
	ListenerEpoch         string                  `json:"listener_epoch,omitempty"`
	CounterEpoch          string                  `json:"counter_epoch,omitempty"`
	LifetimeReceivedBytes uint64                  `json:"lifetime_received_bytes,omitempty"`
	LifetimeSentBytes     uint64                  `json:"lifetime_sent_bytes,omitempty"`
	QuotaBaselineBytes    uint64                  `json:"quota_baseline_bytes,omitempty"`
	NeedsServerQuotaSync  bool                    `json:"needs_server_quota_sync,omitempty"`
	KernelCounters        map[string]uint64       `json:"kernel_counters,omitempty"`
}

type trafficState struct {
	Records map[string]*trafficRecord `json:"records"`
	BootID  string                    `json:"boot_id,omitempty"`
}

type TrafficManager struct {
	releaseProcess        func(context.Context, core.Engine, string) error
	processPorts          func(context.Context, core.Engine, string) (nativeAccountingSnapshot, error)
	processSource         func(context.Context, core.Engine, string) (nativeAccountingSnapshot, error)
	nativeSource          func(context.Context, core.Engine) (nativeAccountingSnapshot, error)
	sharedSource          func(context.Context, core.Engine, string) (nativeAccountingSnapshot, error)
	haltShared            func(context.Context, core.Engine) error
	haltReason            string // Set under mu before invoking the stop callbacks.
	haltLegacyShared      func(context.Context, core.Engine, []int) error
	inspectProxyIngresses func(context.Context, core.Engine, string, []core.ProxyIngress) (bool, error)
	haltShare             func(context.Context, core.Engine, string) error
	mu                    sync.Mutex
	statePath             string
	backend               trafficCounterBackend
	records               map[string]*trafficRecord
	snapshot              atomic.Pointer[[]core.PortTrafficUsage] // immutable after publication
	dirty                 bool
	urgentDirty           bool
	rulesDirty            bool
	bootID                string
	now                   func() time.Time
	checkpointEvery       time.Duration
	metricsInterval       time.Duration
	lastPersistedAt       time.Time
	wakeCh                chan struct{}
	awaitingPolicies      bool
	recoveryEngines       []core.Engine
	recoveryPorts         map[core.Engine][]int
}

func NewTrafficManager(agentStatePath string) *TrafficManager {
	return NewTrafficManagerForServiceManager(agentStatePath, defaultSystemdServiceManager())
}

var trafficBootIDReader = readKernelBootID

func rotateLostTrafficEpoch(record *trafficRecord) error {
	epoch, err := randomSuffix(16)
	if err != nil {
		return err
	}
	record.QuotaBaselineBytes = saturatedTrafficAdd(record.QuotaBaselineBytes, trafficUsed(record))
	record.CounterEpoch = epoch
	record.ListenerEpoch = ""
	record.ReceivedBytes, record.SentBytes = 0, 0
	record.LifetimeReceivedBytes, record.LifetimeSentBytes = 0, 0
	record.LastKernelReceived, record.LastKernelSent = 0, 0
	record.KernelCounters = make(map[string]uint64)
	record.Accounting = nil
	record.NeedsServerQuotaSync = true
	return nil
}

func NewTrafficManagerForServiceManager(agentStatePath string, serviceManager *ServiceManager) *TrafficManager {
	manager := &TrafficManager{
		statePath:       filepath.Join(filepath.Dir(agentStatePath), "traffic-state.json"),
		backend:         newNFTBackendForServiceManager(serviceManager),
		records:         make(map[string]*trafficRecord),
		now:             time.Now,
		checkpointEvery: trafficCheckpointInterval,
		metricsInterval: trafficCollectionEvery,
		wakeCh:          make(chan struct{}, 1),
	}
	if bootID, err := trafficBootIDReader(); err == nil {
		manager.bootID = bootID
	}
	state, err := loadTrafficState(manager.statePath)
	validState := false
	if err == nil {
		if err := validateLoadedTrafficState(state, manager.now().UTC()); err == nil {
			validState = true
			manager.records = state.Records
			if state.BootID != "" && state.BootID != manager.bootID {
				for _, id := range sortedTrafficRecordIDs(manager.records) {
					if err := rotateLostTrafficEpoch(manager.records[id]); err != nil {
						slog.Warn("rotate port traffic epoch after boot change", "policy_id", id, "error", err)
					}
				}
				manager.dirty = true
				manager.urgentDirty = true
				manager.rulesDirty = true
			}
		} else {
			slog.Warn("ignore invalid port traffic state", "error", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		slog.Warn("load port traffic state", "error", err)
	}
	guard, guardErr := loadTrafficState(manager.sharedGuardPath())
	validGuard := guardErr == nil && validateLoadedTrafficState(guard, manager.now().UTC()) == nil
	if !validState || (validGuard && !sharedTrafficGuardMatches(state, guard)) || (!validGuard && !errors.Is(guardErr, os.ErrNotExist)) {
		// The activation guard is written before changing enforcement. A
		// missing, corrupt, or older checkpoint must not undo that policy
		// transition while the control plane is unreachable.
		manager.awaitingPolicies = true
		if validState {
			manager.recoverSharedEngines(manager.records)
		}
		if validGuard {
			manager.recoverSharedEngines(guard.Records)
		} else if !errors.Is(guardErr, os.ErrNotExist) || (err != nil && !errors.Is(err, os.ErrNotExist)) || (err == nil && !validState) {
			manager.recoveryEngines = core.AllEngines()
		}
	}
	if manager.records == nil {
		manager.records = make(map[string]*trafficRecord)
	}
	return manager
}

func (manager *TrafficManager) SetMetricsInterval(interval time.Duration) {
	if manager == nil {
		return
	}
	if interval <= 0 {
		interval = trafficCollectionEvery
	}
	manager.mu.Lock()
	changed := manager.metricsInterval != interval
	manager.metricsInterval = interval
	manager.mu.Unlock()
	if changed {
		manager.notifyCollect()
	}
}

func (manager *TrafficManager) notifyCollect() {
	if manager == nil || manager.wakeCh == nil {
		return
	}
	select {
	case manager.wakeCh <- struct{}{}:
	default:
	}
}

func (manager *TrafficManager) nextCollectIntervalLocked(now time.Time) time.Duration {
	if len(manager.records) == 0 && !manager.rulesDirty && !manager.awaitingPolicies {
		return trafficEmptyCollectEvery
	}
	if manager.awaitingPolicies || manager.rulesDirty || manager.urgentDirty {
		return trafficCollectionEvery
	}
	target := manager.metricsInterval
	if target <= 0 {
		target = trafficCollectionEvery
	} else if target > trafficMaxIdleCollect {
		target = trafficMaxIdleCollect
	}
	if target <= trafficCollectionEvery {
		return trafficCollectionEvery
	}
	var sharedUsedByQuota map[string]uint64
	for _, record := range manager.records {
		if record.AccountingError != "" {
			return trafficCollectionEvery
		}
		if !record.PeriodEnd.IsZero() && record.PeriodEnd.Sub(now) <= 30*time.Second {
			return trafficCollectionEvery
		}
		if (record.ReceiveBPS + record.SendBPS) >= 512<<10 {
			return trafficCollectionEvery
		}
		if record.Policy.AutoBlock {
			used := saturatedTrafficAdd(trafficUsed(record), record.QuotaBaselineBytes)
			if nearTrafficQuotaLimit(used, record.Policy.LimitBytes) {
				return trafficCollectionEvery
			}
		}
		if quota := record.Policy.SharedQuota; quota != nil && quota.LimitBytes > 0 {
			if sharedUsedByQuota == nil {
				sharedUsedByQuota = sharedTrafficTotals(manager.records)
			}
			if nearTrafficQuotaLimit(sharedUsedByQuota[quota.ID], quota.LimitBytes) {
				return trafficCollectionEvery
			}
		}
	}
	return target
}

func nearTrafficQuotaLimit(used, limit uint64) bool {
	if limit == 0 || limit <= 50<<20 || used >= limit || limit-used < 16<<20 {
		return true
	}
	return used >= (limit/4)*3
}

func (manager *TrafficManager) Start(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	if manager == nil {
		close(done)
		return done
	}
	if manager.wakeCh == nil {
		manager.wakeCh = make(chan struct{}, 1)
	}
	go func() {
		defer close(done)
		// nftables is a required Agent runtime dependency, even when no quota
		// exists yet. Older nodes may have received binary-only Agent upgrades
		// that never reran install-agent.sh, so repair the package at every Agent
		// start instead of waiting for the first traffic policy.
		if backend, ok := manager.backend.(*nftBackend); ok {
			if err := backend.ensureAvailable(ctx); err != nil {
				slog.Warn("ensure required nftables dependency", "error", err)
			}
		}
		manager.collect(ctx, true)
		manager.mu.Lock()
		initialInterval := manager.nextCollectIntervalLocked(manager.now().UTC())
		manager.mu.Unlock()
		timer := time.NewTimer(initialInterval)
		defer timer.Stop()
		resetTimer := func(d time.Duration) {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(d)
		}
		for {
			select {
			case <-ctx.Done():
				// The parent context is already cancelled. Finish one bounded
				// collection and checkpoint without removing enforcement rules.
				shutdown, cancel := context.WithTimeout(context.Background(), 6*time.Second)
				manager.mu.Lock()
				_ = manager.collectLocked(shutdown, false)
				if err := manager.saveWithForceLocked(true); err != nil {
					slog.Warn("persist final port traffic counters", "error", err)
				}
				manager.mu.Unlock()
				cancel()
				return
			case <-timer.C:
				manager.collect(ctx, false)
			case <-manager.wakeCh:
				manager.collect(ctx, false)
			}
			manager.mu.Lock()
			nextInterval := manager.nextCollectIntervalLocked(manager.now().UTC())
			manager.mu.Unlock()
			resetTimer(nextInterval)
		}
	}()
	return done
}

func (manager *TrafficManager) SetPolicies(ctx context.Context, policies []core.PortTrafficPolicy, agentID string) error {
	if manager == nil {
		return errors.New("traffic manager is unavailable")
	}
	if len(policies) > core.MaxTrafficPorts {
		return errors.New("control plane returned too many traffic policies")
	}
	seenIDs := make(map[string]struct{}, len(policies))
	seenPorts := make(map[int]struct{}, len(policies))
	policies = append([]core.PortTrafficPolicy(nil), policies...)
	groups := make(map[string]core.SharedTrafficQuota)
	now := manager.now().UTC()
	for index := range policies {
		policy := &policies[index]
		if !policy.SharedQuota.Valid() {
			return errors.New("control plane returned an invalid shared traffic allocation")
		}
		if policy.SharedQuota != nil {
			quota := *policy.SharedQuota
			quota.Engines = append([]core.Engine(nil), quota.Engines...)
			quota.ProxyIngresses = slices.Clone(quota.ProxyIngresses)
			policy.SharedQuota = &quota
			if policy.Protocol != core.TrafficProtocolBoth {
				return errors.New("shared traffic requires both listener transports")
			}
			group := quota
			group.ProcessAck = nil
			group.PortUsedBytes = 0
			group.CounterEpoch = ""
			group.LifetimeReceivedBytes, group.LifetimeSentBytes = 0, 0
			if previous, exists := groups[quota.ID]; exists && !sameSharedQuota(&previous, &group) {
				return errors.New("control plane returned inconsistent shared allocation totals")
			}
			groups[quota.ID] = group
			// The wire carries zero/auto-block for fail-closed compatibility
			// with old Agents. Shared quotas replace per-port calendar limits.
			policy.LimitBytes, policy.AutoBlock = math.MaxInt64, false
		}
		if !core.ValidPortTrafficPolicyID(policy.ID) || policy.AgentID != agentID {
			return errors.New("control plane returned a traffic policy for an invalid identity")
		}
		if _, exists := seenIDs[policy.ID]; exists {
			return errors.New("control plane returned duplicate traffic policy IDs")
		}
		if _, exists := seenPorts[policy.Port]; exists {
			return errors.New("control plane returned duplicate traffic policy ports")
		}
		seenIDs[policy.ID] = struct{}{}
		seenPorts[policy.Port] = struct{}{}
		autoBlock := policy.AutoBlock
		normalized, err := core.NormalizePortTrafficPolicyRequest(core.PortTrafficPolicyRequest{
			AgentID: policy.AgentID, Name: policy.Name, Engine: policy.Engine, Port: policy.Port,
			Protocol: policy.Protocol, Cycle: policy.Cycle, CycleAnchor: policy.CycleAnchor, LimitBytes: policy.LimitBytes,
			AutoBlock: &autoBlock,
		}, now)
		if err != nil {
			return fmt.Errorf("control plane returned an invalid traffic policy: %w", err)
		}
		if policy.ResetGeneration == 0 || policy.ResetGeneration > math.MaxInt64 {
			return errors.New("control plane returned an invalid traffic policy generation")
		}
		policy.Name, policy.CycleAnchor = normalized.Name, normalized.CycleAnchor
	}

	manager.mu.Lock()
	defer manager.mu.Unlock()
	// Records and their activation guard survive reconnects/restarts. An older
	// policy for the same allocation cannot replace a completed withdrawal or
	// regrant, even when it arrives after a newer heartbeat snapshot.
	for _, record := range manager.records {
		if prior := record.Policy.SharedQuota; prior != nil {
			if incoming, exists := groups[prior.ID]; exists && incoming.ProxyIngressRevision < prior.ProxyIngressRevision {
				return errors.New("shared proxy authorization policy is stale; waiting for current policy")
			}
		}
	}
	unchanged := len(policies) == len(manager.records)
	for _, policy := range policies {
		record := manager.records[policy.ID]
		if record == nil || record.NeedsServerQuotaSync || !sameTrafficCounter(record.Policy, policy) || record.Policy.AgentID != policy.AgentID ||
			record.Policy.Name != policy.Name || record.Policy.Engine != policy.Engine ||
			record.Policy.ConfigID != policy.ConfigID || record.Policy.ConfigVersion != policy.ConfigVersion || record.Policy.InboundTag != policy.InboundTag ||
			record.Policy.LimitBytes != policy.LimitBytes || record.Policy.AutoBlock != policy.AutoBlock ||
			!sameSharedQuota(record.Policy.SharedQuota, policy.SharedQuota) {
			unchanged = false
			break
		}
	}
	if unchanged && !manager.rulesDirty && !manager.awaitingPolicies {
		return nil
	}
	_ = manager.collectLocked(ctx, false)
	next := make(map[string]*trafficRecord, len(policies))
	for _, policy := range policies {
		record := manager.records[policy.ID]
		sharedUsed := uint64(0)
		if record != nil && record.Policy.SharedQuota != nil && policy.SharedQuota != nil && record.Policy.SharedQuota.ID == policy.SharedQuota.ID {
			sharedUsed = record.ShareUsedBytes
		}
		if record == nil || !sameTrafficCounter(record.Policy, policy) {
			record = &trafficRecord{KernelCounters: make(map[string]uint64)}
			// The control plane already billed these bytes. Use them only for
			// recovered quota enforcement, never as new lifetime increments.
			start, end, _ := core.TrafficPeriodAt(policy.CycleAnchor, policy.Cycle, now)
			if policy.PeriodStart != nil && policy.PeriodEnd != nil && policy.PeriodStart.Equal(start) && policy.PeriodEnd.Equal(end) {
				record.QuotaBaselineBytes = saturatedTrafficAdd(policy.ReceivedBytes, policy.SentBytes)
				record.PeriodStart, record.PeriodEnd = start, end
			}
		} else {
			// Do not partially mutate the current policy snapshot if writing
			// the activation guard fails.
			copy := *record
			record = &copy
		}
		needsQuotaSync := record.NeedsServerQuotaSync
		sameServerPeriod := false
		if needsQuotaSync {
			start, end, periodErr := core.TrafficPeriodAt(policy.CycleAnchor, policy.Cycle, now)
			if periodErr == nil && policy.PeriodStart != nil && policy.PeriodEnd != nil &&
				policy.PeriodStart.Equal(start) && policy.PeriodEnd.Equal(end) {
				sameServerPeriod = true
				serverUsed := saturatedTrafficAdd(policy.ReceivedBytes, policy.SentBytes)
				if serverUsed > record.QuotaBaselineBytes {
					record.QuotaBaselineBytes = serverUsed
				}
				record.PeriodStart, record.PeriodEnd = start, end
			}
			record.NeedsServerQuotaSync = false
		}
		if policy.SharedQuota != nil {
			record.ShareUsedBytes = max(sharedUsed, policy.SharedQuota.PortUsedBytes)
			quota := policy.SharedQuota
			if quota.CounterEpoch != "" && record.CounterEpoch == quota.CounterEpoch {
				var pendingRX, pendingTX uint64
				if record.LifetimeReceivedBytes > quota.LifetimeReceivedBytes {
					pendingRX = record.LifetimeReceivedBytes - quota.LifetimeReceivedBytes
				}
				if record.LifetimeSentBytes > quota.LifetimeSentBytes {
					pendingTX = record.LifetimeSentBytes - quota.LifetimeSentBytes
				}
				record.ShareUsedBytes = saturatedTrafficAdd(quota.PortUsedBytes, saturatedTrafficAdd(pendingRX, pendingTX))
			} else if needsQuotaSync && sameServerPeriod {
				record.ShareUsedBytes = max(sharedUsed, saturatedTrafficAdd(quota.PortUsedBytes, trafficUsed(record)))
			}
		} else {
			record.ShareUsedBytes = 0
		}
		record.Policy = policy
		next[policy.ID] = record
	}
	type instanceKey struct {
		shareID string
		engine  core.Engine
	}
	authorized := map[instanceKey]map[int]bool{}
	toStop := map[instanceKey]string{}
	legacyStopPorts := map[core.Engine][]int{}
	addLegacyPort := func(engine core.Engine, port int) {
		if !slices.Contains(legacyStopPorts[engine], port) {
			legacyStopPorts[engine] = append(legacyStopPorts[engine], port)
		}
	}
	for _, record := range next {
		if quota := record.Policy.SharedQuota; quota != nil {
			key := instanceKey{quota.ID, record.Policy.Engine}
			if quota.AllowsEngine(record.Policy.Engine) &&
				(quota.LimitBytes == 0 || quota.UsedBytes < quota.LimitBytes) {
				if authorized[key] == nil {
					authorized[key] = map[int]bool{}
				}
				authorized[key][record.Policy.Port] = true
			} else {
				toStop[key] = "共享授权已失效或内核权限已收回，请联系节点所有者"
				if quota.LimitBytes > 0 && quota.UsedBytes >= quota.LimitBytes {
					toStop[key] = "共享额度已耗尽，实例已停止；请联系节点所有者调整额度"
				}
				addLegacyPort(record.Policy.Engine, record.Policy.Port)
			}
		}
	}
	if manager.inspectProxyIngresses != nil {
		for key := range authorized {
			q := groups[key.shareID]
			revoked, err := manager.inspectProxyIngresses(ctx, key.engine, key.shareID, q.ProxyIngresses)
			if err != nil {
				return err
			}
			if revoked {
				toStop[key] = proxyIngressRevocationReason()
			}
		}
	}
	for _, record := range manager.records {
		if quota := record.Policy.SharedQuota; quota != nil {
			key := instanceKey{quota.ID, record.Policy.Engine}
			if !authorized[key][record.Policy.Port] {
				// A settled deployment may retire a port while keeping this
				// allocation active on its replacement. Independently verify
				// the protected local mapping before treating removal as safe.
				if len(authorized[key]) > 0 && (manager.sharedSource != nil || quota.ProcessMetering && manager.processPorts != nil) {
					source := manager.sharedSource
					if quota.ProcessMetering && manager.processPorts != nil {
						source = manager.processPorts
					}
					snapshot, err := source(ctx, key.engine, key.shareID)
					if errors.Is(err, errSharedAccountingTransition) {
						// The session retries this policy snapshot after the queued
						// deployment. Keep both old rules and its activation guard
						// until the replacement can be independently verified.
						return fmt.Errorf("shared port retirement awaiting deployment: %w", err)
					}
					oldPresent, newPresent := false, false
					if err == nil && (snapshot.Plan.Source == "nft-dual" || snapshot.Plan.Source == "process") {
						for _, port := range snapshot.Plan.Ports {
							oldPresent = oldPresent || port.Port == record.Policy.Port
							newPresent = newPresent || authorized[key][port.Port]
						}
						if !oldPresent && newPresent {
							continue
						}
					}
				}
				if toStop[key] == "" {
					toStop[key] = "原有监听端口已收回，实例已停止；请核对已分配端口后重新部署"
				}
				addLegacyPort(record.Policy.Engine, record.Policy.Port)
			}
		}
	}
	guard := trafficState{Records: make(map[string]*trafficRecord)}
	for id, record := range next {
		if record.Policy.SharedQuota != nil {
			guard.Records[id] = record
		}
	}
	if len(guard.Records) > 0 || len(manager.recoveryEngines) > 0 || hasSharedTraffic(manager.records) {
		if err := saveTrafficState(manager.sharedGuardPath(), guard); err != nil {
			manager.awaitingPolicies = true
			manager.recoverSharedEngines(next)
			return manager.setUnavailableLocked(fmt.Errorf("persist shared traffic activation guard: %w", err))
		}
	}
	// Stop removed, revoked, or exhausted instances while the old nftables
	// rules still protect their listener ports.
	if manager.haltShare != nil {
		for instance, reason := range toStop {
			manager.haltReason = reason
			if err := manager.haltShare(ctx, instance.engine, instance.shareID); err != nil {
				manager.awaitingPolicies = true
				manager.recoverSharedEngines(next)
				return manager.setUnavailableLocked(fmt.Errorf("stop revoked shared instance: %w", err))
			}
		}
	}
	if manager.haltLegacyShared != nil {
		for engine, ports := range legacyStopPorts {
			if err := manager.haltLegacyShared(ctx, engine, ports); err != nil {
				manager.awaitingPolicies = true
				manager.recoverSharedEngines(next)
				return manager.setUnavailableLocked(fmt.Errorf("stop legacy shared core before changing enforcement: %w", err))
			}
		}
	}
	// Transfer the process baseline even when every listener policy was replaced.
	previousProcesses := make(map[string]processCheckpoint)
	for _, r := range manager.records {
		if r.Policy.SharedQuota != nil && r.Process.Epoch != "" {
			previousProcesses[processCounterPrefix(r)] = r.Process
		}
	}
	for _, r := range next {
		if r.Policy.SharedQuota != nil && r.Policy.SharedQuota.ProcessMetering {
			r.Process = previousProcesses[processCounterPrefix(r)]
		} else {
			r.Process = processCheckpoint{}
		}
	}
	previousRecords := manager.records
	manager.records = next
	manager.awaitingPolicies = false
	manager.recoveryEngines = nil
	manager.recoveryPorts = nil
	manager.dirty = true
	manager.urgentDirty = true
	if err := manager.collectLocked(ctx, true); err != nil {
		slog.Warn("apply port traffic policies", "error", err)
		if len(groups) > 0 {
			manager.notifyCollect()
			return err // Never execute a shared task without working enforcement.
		}
	}
	manager.notifyCollect()
	return manager.releaseUnusedProcessGroups(ctx, previousRecords)
}

func (manager *TrafficManager) ClearPolicies(ctx context.Context) error {
	if manager == nil {
		return errors.New("traffic manager is unavailable")
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	manager.haltReason = "Agent 身份或节点授权已失效，共享实例已停止"
	engines := make(map[core.Engine]bool)
	for _, engine := range manager.recoveryEngines {
		engines[engine] = true
	}
	for _, record := range manager.records {
		if record.Policy.SharedQuota != nil {
			engines[record.Policy.Engine] = true
		}
	}
	for engine := range engines {
		if manager.haltShared == nil {
			return errors.New("cannot clear shared enforcement before stopping its core")
		}
		stopErr := manager.haltShared(ctx, engine)
		if manager.haltLegacyShared != nil {
			stopErr = errors.Join(stopErr, manager.haltLegacyShared(ctx, engine, manager.sharedPortsForEngine(engine)))
		}
		if stopErr != nil {
			return fmt.Errorf("stop shared core before clearing enforcement: %w", stopErr)
		}
	}
	_ = manager.collectLocked(ctx, false)
	if len(engines) > 0 {
		if err := saveTrafficState(manager.sharedGuardPath(), trafficState{Records: map[string]*trafficRecord{}}); err != nil {
			manager.awaitingPolicies = true
			return manager.setUnavailableLocked(fmt.Errorf("clear shared traffic activation guard: %w", err))
		}
	}
	manager.awaitingPolicies = false
	manager.recoveryEngines = nil
	manager.recoveryPorts = nil
	previousRecords := manager.records
	manager.records = make(map[string]*trafficRecord)
	manager.dirty = true
	manager.urgentDirty = true
	defer manager.notifyCollect()
	if err := manager.collectLocked(ctx, true); err != nil {
		return err
	}
	return manager.releaseUnusedProcessGroups(ctx, previousRecords)
}

func (manager *TrafficManager) Snapshot() []core.PortTrafficUsage {
	result := slices.Clone(manager.publishedSnapshot())
	for i := range result {
		result[i].Accounting = cloneTrafficAccounting(result[i].Accounting)
		if usage := result[i].ProcessUsage; usage != nil {
			copyUsage := *usage
			result[i].ProcessUsage = &copyUsage
		}
	}
	return result
}

// publishedSnapshot is sorted by policy ID and immutable, including nested
// accounting data. The outbox can retain it across subsequent collections.
func (manager *TrafficManager) publishedSnapshot() []core.PortTrafficUsage {
	if manager == nil {
		return nil
	}
	if snapshot := manager.snapshot.Load(); snapshot != nil {
		return *snapshot
	}
	return nil
}

func (manager *TrafficManager) collect(ctx context.Context, forceRules bool) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if err := manager.collectLocked(ctx, forceRules); err != nil && len(manager.records) > 0 {
		slog.Debug("collect port traffic", "error", err)
	}
}

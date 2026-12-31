//go:build linux

package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/store"
)

func janitor(ctx context.Context, dataStore *store.Store) {
	ticker := time.NewTicker(store.MetricSampleInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			operationContext, cancel := context.WithTimeout(ctx, 15*time.Second)
			if err := dataStore.ExpireDiagnosticSessions(operationContext); err != nil {
				slog.Error("expire network diagnostics", "error", err)
			}
			if err := dataStore.MaintainAccountData(operationContext, time.Now().UTC(), false); err != nil {
				slog.Error("maintain account data", "error", err)
			}
			if err := dataStore.CleanupNonces(operationContext); err != nil {
				slog.Error("clean signed-request nonces", "error", err)
			}
			if _, err := dataStore.CleanupExpiredEnrollmentTokens(operationContext); err != nil {
				slog.Error("clean expired enrollment credentials", "error", err)
			}
			// Inserting a log row without a matching partition is an error, so
			// the daily partitions are kept a few days ahead on every tick. The
			// statement is idempotent and normally creates nothing.
			if err := dataStore.EnsureCoreLogPartitions(operationContext, time.Now().UTC()); err != nil {
				slog.Error("ensure core log partitions", "error", err)
			}
			if err := dataStore.QueueDueIPQualityChecks(operationContext, time.Now().UTC()); err != nil {
				slog.Error("queue daily IP quality checks", "error", err)
			}
			cancel()
		}
	}
}

// Retention can span many accounts and partitions. Keep it single-flight
// with its own deadline so lease recovery and scheduled jobs still run.
func pruneAccountHistory(ctx context.Context, dataStore *store.Store) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pruneCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			err := dataStore.PruneAccountData(pruneCtx, time.Now().UTC())
			cancel()
			if err != nil && ctx.Err() == nil {
				slog.Error("prune account history", "error", err)
			}
		}
	}
}

// Hourly pruning must not consume the recorder's deadline or delay its next tick.
func recordAgentMetricSamples(ctx context.Context, dataStore *store.Store) {
	ticker := time.NewTicker(store.MetricSampleInterval)
	defer ticker.Stop()
	// Preserve the last real report across a restart rather than waiting a
	// full interval for the first tick. The report timestamp deduplicates it.
	for ctx.Err() == nil {
		saved, err := dataStore.RecordCurrentAgentMetricSamples(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Warn("record agent metric samples", "saved", saved, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Run independently of other maintenance so large deletion jobs cannot delay
// heartbeats, scheduled checks or retention. Drain persisted jobs on startup.
func cleanDeletedAgents(ctx context.Context, dataStore *store.Store) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		if err := dataStore.CleanupDeletedAgents(ctx); err != nil && ctx.Err() == nil {
			slog.Error("clean deleted agents", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func runDashboardProbes(ctx context.Context, dataStore *store.Store) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			if err := dataStore.RunDueDashboardProbes(probeCtx, time.Now().UTC()); err != nil && ctx.Err() == nil {
				slog.Error("run due dashboard probes", "error", err)
			}
			cancel()
		}
	}
}

// Existing retained logs are indexed independently of requests and maintenance.
func backfillClientConnectionLogs(ctx context.Context, dataStore *store.Store) {
	for ctx.Err() == nil {
		operationContext, cancel := context.WithTimeout(ctx, 15*time.Second)
		done, err := dataStore.BackfillClientConnectionLogs(operationContext)
		if err == nil && done {
			done, err = dataStore.BackfillClientConnectionPorts(operationContext)
		}
		cancel()
		if err == nil {
			if done {
				return
			}
			continue
		}
		if ctx.Err() != nil {
			return
		}
		slog.Error("backfill client IPs from panel logs", "error", err)
		timer := time.NewTimer(15 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func maintainTrafficRollups(ctx context.Context, dataStore *store.Store) {
	maintainHistoryRollups(ctx, "traffic", dataStore.BuildTrafficRollup)
}

func maintainClientConnectionRollups(ctx context.Context, dataStore *store.Store) {
	maintainHistoryRollups(ctx, "client connection", dataStore.BuildClientConnectionRollup)
}

func maintainClientConnectionHours(ctx context.Context, dataStore *store.Store) {
	maintainHistoryRollups(ctx, "client connection hour", dataStore.BuildClientConnectionHour)
}

func maintainProbeRollups(ctx context.Context, dataStore *store.Store) {
	maintainHistoryRollups(ctx, "dashboard probe", dataStore.BuildDashboardProbeRollup)
}

// Prepare closed UTC intervals independently of dashboard requests. Dirty or
// partially covered intervals remain readable directly from the observation table.
func maintainHistoryRollups(ctx context.Context, name string, build func(context.Context) (bool, error)) {
	for ctx.Err() == nil {
		start := time.Now()
		idle, err := build(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Warn("prepare history", "category", name, "error", err)
		}
		// Yield between batches according to the work just done.
		// This also allows ingestion and foreground reads to drain on upgrades.
		delay := time.Minute
		if !idle && err == nil {
			delay = min(time.Since(start), delay)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

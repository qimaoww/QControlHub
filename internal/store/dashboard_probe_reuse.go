package store

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

// Use stable resource IDs and addresses, not mutable node names. Endpoints are
// ordered: a reverse measurement cannot stand in for the forward measurement.
type dashboardProbeHop struct {
	source   core.DiagnosticEndpoint
	target   core.DiagnosticEndpoint
	bind     string
	protocol string
	port     int
}

func dashboardHopOf(c core.DiagnosticCommand, d core.DiagnosticSession) dashboardProbeHop {
	c.Source.Name, c.Target.Name = "", ""
	c.Source.UseNodeIP, c.Target.UseNodeIP = false, false
	c.Source.Port, c.Target.Port = 0, 0
	proto := c.Parameters.Protocol
	if proto == "" {
		proto = "icmp"
	}
	port := 0
	if proto == "tcp" {
		port = c.Parameters.Port
	}
	return dashboardProbeHop{
		source:   c.Source,
		target:   c.Target,
		bind:     diagnosticBindAddress(d, c.Source),
		protocol: proto,
		port:     port,
	}
}

func sameProbeReuseParameters(a, b core.DiagnosticParameters) bool {
	pa, pb := a.Protocol, b.Protocol
	if pa == "" {
		pa = "icmp"
	}
	if pb == "" {
		pb = "icmp"
	}
	if a.Tool != b.Tool || pa != pb || a.Count != b.Count || a.IntervalMS != b.IntervalMS || a.TimeoutMS != b.TimeoutMS {
		return false
	}
	if pa == "icmp" && a.Size != b.Size {
		return false
	}
	return true
}

// Reuse fresh physical receipts from another monitoring group. A direction
// with a valid receipt can be shared even if a different hop failed. The
// caller has already authorized and locked the endpoints. Never wait for an
// in-progress group or use receipts from other owners or keys.
func reuseDashboardProbeHops(ctx context.Context, tx pgx.Tx, d *core.DiagnosticSession, pairID, keyID string, agentIDs []string) error {
	rows, err := tx.Query(ctx, dashboardProbeReuseSQL, d.OwnerID, pairID, keyID, d.CreatedAt, agentIDs,
		int(dashboardProbeHopReuseWindow.Seconds()), int(dashboardProbeBusyRetryDelay.Seconds()))
	if err != nil {
		return err
	}
	defer rows.Close()

	needed := make(map[dashboardProbeHop]string)
	for _, target := range plannedDiagnosticCommands(*d) {
		needed[dashboardHopOf(target, *d)] = target.ID
	}
	for rows.Next() {
		var raw []byte
		var freshnessSeconds int
		if err := rows.Scan(&raw, &freshnessSeconds); err != nil {
			return err
		}
		var previous core.DiagnosticSession
		if err := json.Unmarshal(raw, &previous); err != nil {
			return err
		}
		if !sameProbeReuseParameters(previous.Request.Parameters, d.Request.Parameters) {
			continue
		}
		since := d.CreatedAt.Add(-time.Duration(freshnessSeconds) * time.Second)
		for _, cmd := range plannedDiagnosticCommands(previous) {
			id, matches := needed[dashboardHopOf(cmd, previous)]
			if !matches || !slices.Contains(previous.DispatchedHops, cmd.ID) {
				continue
			}
			result := previous.Results[cmd.ID]
			if result.State != "succeeded" || !result.Cleaned ||
				!result.At.After(since) || result.At.After(d.CreatedAt) ||
				!result.At.After(d.Results[id].At) {
				continue
			}
			if extractPingDirectionMetrics(result, true, previous.State, cmd.Parameters).Outcome == core.DashboardProbeInconclusive {
				continue
			}
			// Preserve the original measurement timestamp. Reused IDs are not
			// dispatched or eligible as sources for another reuse.
			result.ID = id
			d.Results[id] = result
		}
	}
	return rows.Err()
}

// Keep the indexed lookups in group -> fresh samples -> session order, including
// cached generic plans. OFFSET 0 preserves each dependency without discarding
// any eligible receipt. A flat join can instead walk every retained session and
// repeatedly scan each group's history to match its session ID.
const dashboardProbeReuseSQL = `
	SELECT ds.document, freshness.seconds
	FROM dashboard_probe_pairs p
	CROSS JOIN LATERAL (
		SELECT CASE WHEN p.auto_enabled THEN GREATEST($6, p.auto_interval_seconds+$7) ELSE $6 END AS seconds
	) freshness
	CROSS JOIN LATERAL (
		SELECT session_id FROM dashboard_probe_samples
		WHERE pair_id=p.id
		  AND sampled_at>$4::timestamptz-make_interval(secs=>freshness.seconds)
		OFFSET 0
	) sample
	CROSS JOIN LATERAL (
		SELECT document FROM network_diagnostic_sessions
		WHERE id=sample.session_id AND owner_id=$1 AND api_key_id=$3
		  AND state IN ('succeeded','failed') AND node_ids && $5::text[]
		OFFSET 0
	) ds
	WHERE p.owner_id=$1 AND p.id<>$2`

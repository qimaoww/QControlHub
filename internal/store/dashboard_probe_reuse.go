package store

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

// Use stable resource IDs and addresses, not mutable node names. Endpoints are
// ordered: a reverse measurement cannot stand in for the forward measurement.
type dashboardProbeHop struct {
	source core.DiagnosticEndpoint
	target core.DiagnosticEndpoint
	bind   string
}

func dashboardHopOf(c core.DiagnosticCommand, d core.DiagnosticSession) dashboardProbeHop {
	c.Source.Name, c.Target.Name = "", ""
	c.Source.UseNodeIP, c.Target.UseNodeIP = false, false
	return dashboardProbeHop{source: c.Source, target: c.Target, bind: d.BindAddresses[c.Source.AgentID]}
}

// Reuse only fresh physical receipts from another completed dashboard run.
// The caller has already authorized every endpoint and locked the nodes. A
// concurrent scheduled run waits for those locks via the normal busy retry;
// unrelated diagnostics and other owners/keys never supply these receipts.
func reuseDashboardProbeHops(ctx context.Context, tx pgx.Tx, d *core.DiagnosticSession, pairID, keyID string, agentIDs []string) error {
	since := d.CreatedAt.Add(-dashboardProbeHopReuseWindow)
	rows, err := tx.Query(ctx, `
		SELECT ds.document
		FROM dashboard_probe_pairs p
		JOIN dashboard_probe_samples sample ON sample.pair_id=p.id
		JOIN network_diagnostic_sessions ds ON ds.id=sample.session_id
		WHERE p.owner_id=$1 AND p.id<>$2 AND ds.owner_id=p.owner_id
		  AND ds.api_key_id=$3 AND sample.sampled_at>$4 AND ds.state='succeeded'
		  AND ds.node_ids && $5::text[]`, d.OwnerID, pairID, keyID, since, agentIDs)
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
		if err := rows.Scan(&raw); err != nil {
			return err
		}
		var previous core.DiagnosticSession
		if err := json.Unmarshal(raw, &previous); err != nil {
			return err
		}
		if previous.Request.Parameters != d.Request.Parameters {
			continue
		}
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
			// Preserve the original measurement timestamp. Reused IDs are not
			// dispatched or eligible as sources for another reuse.
			result.ID = id
			d.Results[id] = result
		}
	}
	return rows.Err()
}

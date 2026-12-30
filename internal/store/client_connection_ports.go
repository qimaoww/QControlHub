package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
)

// Resolve only an explicitly named inbound against the configuration deployed
// at the observation time. A source port or remote destination is never a
// listener port. Missing history and unnamed/ambiguous inbounds remain unset.
func (s *Store) resolveClientConnectionPorts(ctx context.Context, tx pgx.Tx, records []core.ClientConnectionRecord) error {
	type lookup struct {
		Index     int         `json:"idx"`
		AgentID   string      `json:"agent_id"`
		Engine    core.Engine `json:"engine"`
		FirstSeen time.Time   `json:"first_seen"`
		LastSeen  time.Time   `json:"last_seen"`
	}
	var wanted []lookup
	for i, r := range records {
		if r.LocalPort == 0 && r.Inbound != "" {
			wanted = append(wanted, lookup{i, r.AgentID, r.Engine, r.FirstSeen, r.LastSeen})
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	payload, err := json.Marshal(wanted)
	if err != nil {
		return err
	}
	// Read deployment history once per node/engine, not per connection. Keep
	// failed and in-progress tasks in the timeline: they end the preceding
	// deployment's validity even when they cannot supply a port themselves.
	rows, err := tx.Query(ctx, `WITH observed AS MATERIALIZED (
		SELECT * FROM jsonb_to_recordset($1::jsonb) AS o(idx integer,agent_id text,engine text,first_seen timestamptz,last_seen timestamptz)
	), bounds AS (
		SELECT agent_id,engine,min(last_seen) AS earliest,max(last_seen) AS latest
		FROM observed GROUP BY agent_id,engine
	), deployments AS MATERIALIZED (
		-- All tasks at or before the earliest observation compete for one
		-- slot. Retain intervening changes and break simultaneous ties by ID.
		SELECT b.agent_id,b.engine,history.*
		FROM bounds b CROSS JOIN LATERAL (
			SELECT DISTINCT ON (GREATEST(b.earliest,COALESCE(t.started_at,t.finished_at)))
				t.config_id,t.config_version,t.status,t.finished_at,COALESCE(t.started_at,t.finished_at) AS effective_at
			FROM tasks t WHERE t.agent_id=b.agent_id AND t.engine=b.engine
				AND t.action IN ('deploy','import-existing') AND t.status<>'canceled'
				AND COALESCE(t.started_at,t.finished_at)<=b.latest
			ORDER BY GREATEST(b.earliest,COALESCE(t.started_at,t.finished_at)),
				COALESCE(t.started_at,t.finished_at) DESC,t.id DESC
		) history
	), matched AS (
		SELECT d.config_id,d.config_version,o.engine,array_agg(o.idx) AS indexes
		FROM observed o CROSS JOIN LATERAL (
			SELECT * FROM deployments d WHERE d.agent_id=o.agent_id AND d.engine=o.engine
				AND d.effective_at<=o.last_seen ORDER BY d.effective_at DESC LIMIT 1
		) d WHERE d.status='succeeded' AND d.finished_at<=o.first_seen
		GROUP BY d.config_id,d.config_version,o.engine
	)
	SELECT m.indexes,m.engine,CASE WHEN c.version=m.config_version THEN c.content ELSE r.content END
	FROM matched m JOIN configs c ON c.id=m.config_id AND c.deleted_at IS NULL
	LEFT JOIN config_revisions r ON r.config_id=c.id AND r.version=m.config_version
	WHERE c.version=m.config_version OR r.config_id IS NOT NULL`, payload)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var indexes []int32
		var engine core.Engine
		var content string
		if err := rows.Scan(&indexes, &engine, &content); err != nil {
			return err
		}
		plain, err := s.decryptContent(content)
		if err != nil {
			// Historical metadata must not hide source IPs.
			continue
		}
		ports := serverconfig.DiscoverTrafficPorts(engine, plain)
		for _, i := range indexes {
			records[i].LocalPort = connectionInboundPort(records[i].Inbound, ports)
		}
	}
	return rows.Err()
}

func connectionInboundPort(inbound string, ports []core.PortTrafficEndpoint) int {
	if inbound == "" || len(ports) >= 256 {
		return 0
	}
	port := 0
	for _, p := range ports {
		if p.Name != inbound {
			continue
		}
		if port != 0 && port != p.Port {
			return 0
		}
		port = p.Port
	}
	return port
}

package store

import (
	"context"
	"fmt"
)

type coreLogProjection int

const (
	coreLogEntries coreLogProjection = iota
	coreLogEntriesWithVersions
	coreLogVersions
)

const coreLogEntryColumns = "log.id,log.agent_id,log.engine,log.level,log.message,log.logged_at,log.received_at,log.instance_id,log.service,log.owner_id"

// Start with authorized instances, then take bounded index windows. Scanning a
// fleet index until an authorized line happens to appear would read all of a
// busy foreign node's history for a quiet recipient.
func authorizedCoreLogWindowStatement(ctx context.Context, query CoreLogQuery, engines []string, projection coreLogProjection) (string, []any) {
	args := []any{engines, query.Limit}
	resources := coreLogResourcesSQL(ctx, &args)
	resourceWhere := "r.engine=selected.engine"
	for _, filter := range []struct{ column, value string }{{"agent_id", query.AgentID}, {"instance_id", query.InstanceID}, {"owner_id", query.UserID}} {
		if filter.value != "" {
			args = append(args, filter.value)
			resourceWhere += fmt.Sprintf(" AND r.%s=$%d", filter.column, len(args))
		}
	}
	where := `log.agent_id=r.agent_id AND log.engine=r.engine
 AND log.node_owner_id=r.node_owner_id AND log.owner_id=r.owner_id`
	if query.Level != "" {
		args = append(args, query.Level)
		where += fmt.Sprintf(" AND log.level=$%d", len(args))
	}
	if query.Search != "" {
		args = append(args, query.Search)
		where += fmt.Sprintf(" AND position(lower($%d) in lower(log.message))>0", len(args))
	}
	if query.Before > 0 {
		args = append(args, query.Before)
		where += fmt.Sprintf(" AND log.id<$%d", len(args))
	}
	// Read main and legacy lines in one bounded stream. An independent empty
	// legacy scan used the dense main stream's statistics and could walk all
	// node/engine history. Keep shared lines separate with an explicit exclusion
	// of those dense identities, so empty shares can use the instance index.
	columns := coreLogEntryColumns
	if projection == coreLogVersions {
		// Keep exactly the same predicates, stream limits and fallback. The
		// message is only consulted for an explicit text search.
		columns = "log.id,log.agent_id,log.engine,log.received_at,log.instance_id,log.owner_id"
	}
	if projection != coreLogEntries {
		// One extra row per engine detects an ID tie straddling its LIMIT.
		args[1] = query.Limit + 1
		columns += ",log.xmin::text::bigint AS xmin,log.tableoid,log.ctid"
	}
	window := func(identity string) string {
		return "(SELECT " + columns + " FROM core_logs log WHERE " + where + " AND " + identity + " ORDER BY log.id DESC LIMIT $2)"
	}
	mainIdentity := "log.instance_id='main'"
	if query.InstanceID == "" {
		mainIdentity = "log.instance_id IN ('main','')"
	}
	streams := window("r.instance_id='main' AND " + mainIdentity)
	if query.InstanceID != "main" {
		streams += " UNION ALL " + window("r.instance_id<>'main' AND log.instance_id NOT IN ('main','') AND log.instance_id=r.instance_id")
	}
	resourceWindow := `SELECT recent.* FROM resources r
 CROSS JOIN LATERAL (` + streams + `) AS recent
 WHERE ` + resourceWhere + ` ORDER BY recent.id DESC LIMIT $2`
	if query.AgentID == "" && query.InstanceID == "" && query.UserID == "" && query.Level == "" && query.Search == "" && query.Before == 0 {
		resourceWindow = boundedFleetCoreLogWindow(columns, resourceWindow)
	}
	if projection != coreLogEntries {
		output := coreLogEntryColumns
		if projection == coreLogVersions {
			output = "log.id"
		}
		// Use one binary encoding for both reads. A tuple address is only an
		// additional discriminator (including across partitions), never a key
		// on its own. Zero marks ambiguous ordering, not a usable writer XID.
		resourceWindow = `SELECT ` + output + `,
 CASE WHEN count(*) OVER (ORDER BY log.id DESC RANGE BETWEEN CURRENT ROW AND CURRENT ROW) > 1
      THEN 0 ELSE log.xmin END AS writer,
 record_send(ROW(log.id,log.received_at,log.xmin,log.tableoid,log.ctid)) AS version_key
 FROM (` + resourceWindow + `) log ORDER BY log.id DESC LIMIT ($2::bigint - 1)`
	}
	// The live-state query doesn't need names, features or runtime JSON.
	return `WITH resources AS MATERIALIZED (SELECT agent_id,node_owner_id,instance_id,engine,owner_id FROM (` + resources + `) grants)
 SELECT logs.*
 FROM unnest($1::text[]) selected(engine)
 CROSS JOIN LATERAL (
 ` + resourceWindow + `
 ) AS logs ORDER BY logs.id DESC`, args
}

// An unfiltered fleet window can often be satisfied by one window per engine,
// rather than a window per instance across every retained partition. Use that
// bounded window only when all candidates are currently authorized. Otherwise
// the resource-first query still finds quiet instances behind foreign history.
func boundedFleetCoreLogWindow(columns, resourceWindow string) string {
	// Keep engine in the range order. A scalar equality lets the planner use
	// the global ID index and filter unrelated history for a sparse engine.
	return `WITH candidates AS MATERIALIZED (
 SELECT ` + columns + `,log.node_owner_id FROM core_logs log
 WHERE log.engine=ANY(ARRAY[selected.engine]) ORDER BY log.engine,log.id DESC LIMIT $2
 ), allowed AS MATERIALIZED (
 SELECT ` + columns + ` FROM candidates log WHERE EXISTS (
 SELECT 1 FROM resources r WHERE r.agent_id=log.agent_id AND r.engine=log.engine
 AND r.node_owner_id=log.node_owner_id AND r.owner_id=log.owner_id
 AND (r.instance_id=log.instance_id OR (r.instance_id='main' AND log.instance_id=''))
 )
 ), complete AS MATERIALIZED (
 SELECT (SELECT count(*) FROM candidates)=(SELECT count(*) FROM allowed) AS visible
 )
 SELECT * FROM allowed WHERE (SELECT visible FROM complete)
 UNION ALL
 SELECT * FROM (` + resourceWindow + `) fallback WHERE NOT (SELECT visible FROM complete)`
}

package store

import (
	"context"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

// Project only values used by the fleet displays. Runtime can contain large
// discovery reports and errors. Legacy nodes can also have JSON null here.
const monitorRuntimeSQL = `(SELECT jsonb_object_agg(engine, jsonb_build_object(
	'installed',true,'service_status',state->'service_status'))
	FROM jsonb_each(NULLIF(agents.runtime,'null'::jsonb)) AS r(engine,state)
	WHERE state->'installed'='true'::jsonb)`

const monitorLabelsSQL = `jsonb_strip_nulls(jsonb_build_object(
	'region_code',labels->'region_code','client_address',labels->'client_address',
	'public_host',labels->'public_host','public_ip',labels->'public_ip',
	'node_ip_mode',labels->'node_ip_mode','node_ip_interface',labels->'node_ip_interface'))`

// Interface addresses are inputs to ResolveNodeIPs and GeoIP only. The HTTP
// projection never includes an interface inventory or raw probe results.
const dashboardMetricsSQL = `jsonb_build_object(
	'public_ipv4',metrics->'public_ipv4','public_ipv6',metrics->'public_ipv6',
	'public_ip_bindings',metrics->'public_ip_bindings',
	'public_ipv4_source',metrics->'public_ipv4_source','public_ipv6_source',metrics->'public_ipv6_source',
	'network_interfaces',metrics->'network_interfaces','collected_at',metrics->'collected_at',
	'network_available',metrics->'network_available','network_rate_available',metrics->'network_rate_available',
	'network_rx_bps',metrics->'network_rx_bps','network_tx_bps',metrics->'network_tx_bps')`

func (s *Store) ListAgentMonitor(ctx context.Context, dashboard, withMetrics bool) ([]core.Agent, error) {
	args := []any{}
	where := agentAccessClause(ctx, "agents.id", &args)
	metadata := `arch,'',''`
	metrics := `NULLIF(metrics,'null'::jsonb) - ARRAY['bbr','clock_sync','network_sampled_at','public_ipv4_observed_at',
		'public_ipv6_observed_at','public_ipv4_changed_at','public_ipv6_changed_at','sampled_cpu_percent']`
	if dashboard {
		metadata = `'',time_zone,applied_time_zone`
		metrics = dashboardMetricsSQL
	}
	live := `'',NULL::jsonb`
	if withMetrics {
		live = `observed_public_ip,(SELECT ` + metrics + ` FROM agent_live_state WHERE agent_id=agents.id)`
	}
	rows, err := s.pool.Query(ctx, `SELECT id,name,owner_id,last_seen,`+agentOfflineThresholdSQL+`,`+
		metadata+`,`+monitorLabelsSQL+`,`+monitorRuntimeSQL+`,`+live+`,`+sharedEnginesSQL(ctx, &args)+
		agentSelectFromSQL+where+` ORDER BY enrolled_at DESC,id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := time.Now()
	agents := make([]core.Agent, 0)
	var sharedIDs []string
	shared := make(map[string]int)
	for rows.Next() {
		var a core.Agent
		var observed string
		var snapshot []byte
		var threshold int
		if err := rows.Scan(&a.ID, &a.Name, &a.OwnerID, &a.LastSeen, &threshold, &a.Arch,
			&a.TimeZone.TimeZone, &a.TimeZone.AppliedTimeZone, &a.Labels, &a.Runtime, &observed, &snapshot, &a.SharedEngines); err != nil {
			return nil, err
		}
		if err := decodeAgentMetrics(snapshot, observed, &a.Metrics); err != nil {
			return nil, err
		}
		a.Status = agentStatus(a.LastSeen, now, threshold)
		scopeAgentPresentation(ctx, &a)
		if !a.CanManage {
			a.TimeZone = core.AgentTimeZoneState{}
			// Never substitute the host service for a missing recipient instance.
			for engine, state := range a.Runtime {
				state.ServiceStatus = "unknown"
				a.Runtime[engine] = state
			}
			if a.Status == "online" && len(a.Runtime) > 0 {
				sharedIDs = append(sharedIDs, a.ID)
				shared[a.ID] = len(agents)
			}
		}
		agents = append(agents, a)
	}
	if err := rows.Err(); err != nil || len(sharedIDs) == 0 {
		return agents, err
	}
	// No configuration, task, allocation or proxy details are needed here.
	states, err := s.pool.Query(ctx, `SELECT st.agent_id, st.engine, COALESCE(st.service_status,'unknown')
		FROM agent_shared_instance_ownership st JOIN agent_shares sh ON sh.id=st.share_id
		AND sh.agent_id=st.agent_id AND sh.user_id=st.owner_id AND st.engine=ANY(sh.engines)
		WHERE st.owner_id=$1 AND st.agent_id=ANY($2::text[]) AND sh.enabled AND sh.status='accepted'
		AND st.observed_at >= $3`, scopeForConfig(ctx).OwnerID, sharedIDs, now.Add(-sharedRuntimeFreshness))
	if err != nil {
		return nil, err
	}
	defer states.Close()
	for states.Next() {
		var id, service string
		var engine core.Engine
		if err := states.Scan(&id, &engine, &service); err != nil {
			return nil, err
		}
		runtime := agents[shared[id]].Runtime
		if state, ok := runtime[engine]; ok {
			state.ServiceStatus = service
			runtime[engine] = state
		}
	}
	return agents, states.Err()
}

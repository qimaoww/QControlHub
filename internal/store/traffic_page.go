package store

import (
	"context"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

// ListTrafficAgents omits runtime, task and enrollment data. Only accounts
// with metrics access need the address inputs for automatic region lookup.
func (s *Store) ListTrafficAgents(ctx context.Context, resolveRegions bool) ([]core.Agent, error) {
	args := []any{core.AgentFeaturePortTraffic}
	where := agentAccessClause(ctx, "agents.id", &args)
	addresses := `NULL::jsonb,''`
	if resolveRegions {
		addresses = `(SELECT jsonb_build_object('public_ipv4',metrics->'public_ipv4',
			'public_ipv6',metrics->'public_ipv6','network_interfaces',metrics->'network_interfaces')
			FROM agent_live_state WHERE agent_id=agents.id),observed_public_ip`
	}
	rows, err := s.pool.Query(ctx, `SELECT id,name,owner_id,capabilities,features ? $1,
		COALESCE(labels->>'region_code',''),last_seen,`+agentOfflineThresholdSQL+`,
		`+addresses+`,`+sharedEnginesSQL(ctx, &args)+agentSelectFromSQL+where+` ORDER BY enrolled_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var agents []core.Agent
	now := time.Now()
	for rows.Next() {
		var agent core.Agent
		var traffic bool
		var region, observed string
		var threshold int
		var metrics []byte
		if err := rows.Scan(&agent.ID, &agent.Name, &agent.OwnerID, &agent.Capabilities, &traffic,
			&region, &agent.LastSeen, &threshold, &metrics, &observed, &agent.SharedEngines); err != nil {
			return nil, err
		}
		if err := decodeAgentMetrics(metrics, observed, &agent.Metrics); err != nil {
			return nil, err
		}
		agent.Features = []string{}
		if traffic {
			agent.Features = []string{core.AgentFeaturePortTraffic}
		}
		agent.Labels = map[string]string{"region_code": region}
		agent.Status = "offline"
		if agent.LastSeen.After(now.Add(-time.Duration(threshold) * time.Second)) {
			agent.Status = "online"
		}
		scopeAgentPresentation(ctx, &agent)
		agents = append(agents, agent)
	}
	return agents, rows.Err()
}

func (c trafficConfiguration) endpoints(content string, version int) []core.PortTrafficEndpoint {
	endpoints := configurationTrafficEndpoints(c.Config, content, version, c.ShareID)
	for i := range endpoints {
		endpoints[i].TrafficOwnership = c.Ownership
		endpoints[i].ServiceStatus = c.ServiceStatus
	}
	return endpoints
}

// The current page and every mutation target use the same confirmed instance
// identity. ListPortTrafficPolicies remains the historical/accounting read.
func (s *Store) CurrentPortTrafficPolicies(ctx context.Context) ([]core.PortTrafficPolicy, error) {
	policies, err := s.ListPortTrafficPolicies(ctx)
	if err != nil {
		return nil, err
	}
	if len(policies) == 0 {
		return policies, nil
	}
	endpoints, err := s.AppliedTrafficEndpoints(ctx)
	if err != nil {
		return nil, err
	}
	return confirmedTrafficPolicies(policies, endpoints), nil
}

func confirmedTrafficPolicies(policies []core.PortTrafficPolicy, endpoints []core.PortTrafficEndpoint) []core.PortTrafficPolicy {
	// Each (agent, port) has at most one policy. Keep the first matching
	// endpoint for legacy unbound policies and preserve the SQL list order.
	type portKey struct {
		agent string
		port  int
	}
	byPort := make(map[portKey]*core.PortTrafficPolicy, len(policies))
	for i := range policies {
		p := &policies[i]
		byPort[portKey{p.AgentID, p.Port}] = p
	}
	for _, ep := range endpoints {
		p := byPort[portKey{ep.AgentID, ep.Port}]
		if p != nil && !p.DeploymentConfirmed && trafficPolicyMatchesEndpoint(*p, ep) {
			p.TrafficOwnership = ep.TrafficOwnership
			p.ServiceStatus = ep.ServiceStatus
			p.DeploymentConfirmed = true
		}
	}
	result := policies[:0]
	for _, p := range policies {
		if p.DeploymentConfirmed {
			result = append(result, p)
		}
	}
	return result
}

func trafficPolicyMatchesEndpoint(p core.PortTrafficPolicy, ep core.PortTrafficEndpoint) bool {
	return p.AgentID == ep.AgentID && p.Engine == ep.Engine && p.Port == ep.Port && p.ShareID == ep.ShareID &&
		(p.ConfigID == "" || p.ConfigID == ep.ConfigID && p.ConfigVersion == ep.ConfigVersion)
}

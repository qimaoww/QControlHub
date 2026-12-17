package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

func trafficPoliciesForAgent(policies []core.PortTrafficPolicy) []core.PortTrafficPolicy {
	prepared := append([]core.PortTrafficPolicy(nil), policies...)
	for index := range prepared {
		if prepared[index].SharedQuota != nil {
			// Fail closed on downgraded Agents that ignore shared_quota.
			// Supporting Agents recognize this envelope and enforce the group.
			prepared[index].LimitBytes = 0
			prepared[index].AutoBlock = true
			continue
		}
		if !prepared[index].QuotaEnabled || !prepared[index].AutoBlock {
			// Older Agents ignore the auto_block JSON field and always enforce
			// LimitBytes. Sending an unreachable limit keeps monitor-only
			// policies fail-safe until those Agents are upgraded.
			prepared[index].LimitBytes = math.MaxInt64
		}
	}
	return prepared
}

func trafficPoliciesForSession(policies []core.PortTrafficPolicy, heartbeatVerified bool) []core.PortTrafficPolicy {
	prepared := trafficPoliciesForAgent(policies)
	if !heartbeatVerified {
		for index := range prepared {
			if prepared[index].SharedQuota != nil {
				quota := *prepared[index].SharedQuota
				quota.Revoked = true
				prepared[index].SharedQuota = &quota
			}
		}
	}
	return prepared
}

func trafficPolicyHello(policies []core.PortTrafficPolicy, verified, watermarks bool) core.WireMessage {
	return core.WireMessage{
		Type:                   core.WireHello,
		TrafficPolicies:        trafficPoliciesForSession(policies, verified),
		TrafficPoliciesPending: !verified && hasSharedTrafficPolicies(policies),
		CompactTelemetry:       true,
		TrafficWatermarks:      verified && watermarks,
		TopologyProbeReceipts:  true,
	}
}

func hasSharedTrafficPolicies(policies []core.PortTrafficPolicy) bool {
	for _, policy := range policies {
		if policy.SharedQuota != nil {
			return true
		}
	}
	return false
}

// Never let a malformed escape silently remove a filter, or let a second
// value change the meaning of a single-valued parameter across clients.
func validQueryText(query url.Values, keys ...string) bool {
	for _, key := range keys {
		value := query.Get(key)
		if len(query[key]) > 1 || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return false
		}
	}
	return true
}

func (s *Server) listPortTrafficUsage(w http.ResponseWriter, request *http.Request) {
	query, err := url.ParseQuery(request.URL.RawQuery)
	if err != nil || !validQueryText(query, "view", "month", "agent_id", "policy_id") {
		writeError(w, http.StatusBadRequest, "流量查询参数无效")
		return
	}
	view := query.Get("view")
	if view != "" && view != "summary" && view != "dashboard" {
		writeError(w, http.StatusBadRequest, "流量查询视图无效")
		return
	}
	monthValue := strings.TrimSpace(query.Get("month"))
	if monthValue == "" {
		monthValue = time.Now().UTC().Format("2006-01")
	}
	month, err := time.Parse("2006-01", monthValue)
	if err != nil {
		writeError(w, http.StatusBadRequest, "month must use YYYY-MM")
		return
	}
	agentID := strings.TrimSpace(query.Get("agent_id"))
	policyID := strings.TrimSpace(query.Get("policy_id"))
	if len(agentID) > 100 {
		writeError(w, http.StatusBadRequest, "agent_id is invalid")
		return
	}
	if policyID != "" && !core.ValidPortTrafficPolicyID(policyID) {
		writeError(w, http.StatusBadRequest, "policy_id is invalid")
		return
	}
	if view != "" {
		days, err := s.store.TrafficSummary(request.Context(), agentID, policyID, month, view == "dashboard")
		if err != nil {
			writeInternalError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"month": monthValue, "timezone": "UTC", "days": days})
		return
	}
	// Keep the panel's existing single JSON document without buffering both
	// the full month of Go structs and a second copy of the encoded response.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	var chunk bytes.Buffer
	chunk.WriteString(`{"month":` + strconv.Quote(monthValue) + `,"timezone":"UTC","days":[`)
	encoder := json.NewEncoder(&chunk)
	first, started := true, false
	err = s.store.VisitPortTrafficDailyUsage(request.Context(), agentID, policyID, month, func(item core.PortTrafficDailyUsage) error {
		if !first {
			chunk.WriteByte(',')
		}
		first = false
		if err := encoder.Encode(&item); err != nil {
			return err
		}
		if chunk.Len() < 32<<10 {
			return nil
		}
		started = true
		_, err := chunk.WriteTo(w)
		return err
	})
	if err != nil {
		// Key responses are still buffered for redaction. Otherwise abort an
		// open stream rather than delivering a valid but incomplete month.
		if key, ok := w.(*apiKeyResponseWriter); ok {
			key.body.Reset()
			key.status = 0
		} else if started {
			slog.Error("stream traffic usage", "error", safeInternalDiagnostic(err))
			panic(http.ErrAbortHandler)
		}
		writeInternalError(w, err)
		return
	}
	chunk.WriteString("]}\n")
	_, _ = chunk.WriteTo(w)
}

func (s *Server) listPortTrafficPolicies(w http.ResponseWriter, request *http.Request) {
	// Deployment receipts and Agent reconnects reconcile monitors. A polling
	// request must never lock the fleet or change accounting generations.
	policies, err := s.store.CurrentPortTrafficPolicies(request.Context())
	if err != nil {
		writeInternalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if request.URL.Query().Get("view") == "page" {
		// Traffic visibility is independent of agents.read. Supply only the
		// node metadata needed to display and manage this authorized scope.
		agents, err := s.store.ListTrafficAgents(request.Context(), s.sessionAllows(request, core.PermissionMetricsRead))
		if err != nil {
			writeInternalError(w, err)
			return
		}
		s.resolveAgentRegions(request, agents)
		type trafficAgent struct {
			ID           string        `json:"id"`
			Name         string        `json:"name"`
			Status       string        `json:"status"`
			CanManage    bool          `json:"can_manage"`
			Capabilities []core.Engine `json:"capabilities"`
			Features     []string      `json:"features"`
			RegionCode   string        `json:"region_code"`
		}
		sources := make([]trafficAgent, 0, len(agents))
		for _, agent := range agents {
			sources = append(sources, trafficAgent{agent.ID, agent.Name, agent.Status, agent.CanManage, agent.Capabilities, agent.Features, agent.RegionCode})
		}
		writeJSON(w, http.StatusOK, map[string]any{"policies": policies, "agents": sources})
		return
	}
	writeJSON(w, http.StatusOK, policies)
}

func (s *Server) reconcilePortTrafficEndpoints(ctx context.Context, prune bool) ([]core.PortTrafficEndpoint, []string, error) {
	configs, err := s.store.AgentConfigsForMonitoring(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	endpoints := trafficEndpointsFromConfigs(configs)
	changedAgents, err := s.store.ReconcilePortTrafficEndpoints(ctx, endpoints, prune)
	if err != nil {
		return endpoints, nil, err
	}
	return endpoints, changedAgents, nil
}

func (s *Server) refreshPortTrafficMonitoring(ctx context.Context, connectedAgentID string) {
	changed, err := s.store.RepairAppliedTrafficPolicies(ctx, connectedAgentID)
	if err != nil {
		slog.Warn("repair applied traffic monitors", "error", err)
		return
	}
	for _, agentID := range changed {
		s.refreshAgentTrafficPolicies(agentID)
	}
	if connectedAgentID != "" {
		configs, err := s.store.AgentConfigsForMonitoring(ctx, connectedAgentID)
		if err == nil {
			_, err = s.store.ReconcileAgentPortTrafficEndpoints(ctx, connectedAgentID, trafficEndpointsFromConfigs(configs), false)
		}
		if err != nil {
			slog.Warn("reconcile connected Agent traffic endpoints", "agent_id", connectedAgentID, "error", err)
		}
		return
	}
	// Reconnect and save refreshes use confirmed applied revisions. Retirement
	// happens only after a settled deployment result.
	_, changedAgents, err := s.reconcilePortTrafficEndpoints(ctx, false)
	if err != nil {
		// Listener accounting is best-effort and must never make configuration
		// management or an authenticated Agent session unavailable.
		slog.Warn("reconcile discovered traffic endpoints", "error", err)
		return
	}
	for _, agentID := range changedAgents {
		if agentID != connectedAgentID {
			s.refreshAgentTrafficPolicies(agentID)
		}
	}
}

func (s *Server) refreshSavedAgentTrafficMonitoring(ctx context.Context, agentID string) {
	if store.AfterRequestCommit(ctx, func() { s.refreshSavedAgentTrafficMonitoring(store.WithoutRequestTransaction(ctx), agentID) }) {
		return
	}
	// The authorized save has already committed. Reconciliation is fleet
	// maintenance and must preserve all users' monitors on this same Agent,
	// including owner-hidden nodes that a request principal cannot observe.
	ctx = store.WithSystemScope(ctx)
	configs, err := s.store.AgentConfigsForMonitoring(ctx, agentID)
	if err != nil {
		slog.Warn("load saved node traffic endpoints", "agent_id", agentID, "error", err)
		return
	}
	changed, err := s.store.ReconcileAgentPortTrafficEndpoints(ctx, agentID, trafficEndpointsFromConfigs(configs), false)
	if err != nil {
		slog.Warn("reconcile saved node traffic endpoints", "agent_id", agentID, "error", err)
		return
	}
	for _, id := range changed {
		s.refreshAgentTrafficPolicies(id)
	}
}

func (s *Server) listPortTrafficEndpoints(w http.ResponseWriter, request *http.Request) {
	endpoints, err := s.store.AppliedTrafficEndpoints(request.Context())
	if err != nil {
		writeInternalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, endpoints)
}

func (s *Server) syncPortTrafficEndpoints(w http.ResponseWriter, request *http.Request) {
	var input struct {
		Snapshot   string                      `json:"snapshot"`
		Selections []core.TrafficSyncSelection `json:"selections"`
	}
	if err := decodeJSON(w, request, &input, 512<<10); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	changed, err := s.store.SyncPortTrafficSnapshot(request.Context(), input.Snapshot, input.Selections)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	for _, id := range changed {
		s.refreshAgentTrafficPolicies(id)
	}
	s.recordAudit(request, "traffic_endpoints.synced", "", "selected ports: "+strconv.Itoa(len(input.Selections))+", changed agents: "+strconv.Itoa(len(changed)))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"changed_agents": changed})
}

func (s *Server) previewPortTrafficSync(w http.ResponseWriter, request *http.Request) {
	preview, err := s.store.PreviewPortTrafficSync(request.Context())
	if err != nil {
		writeInternalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, preview)
}

func trafficEndpointsFromConfigs(configs []core.Config) []core.PortTrafficEndpoint {
	result := make([]core.PortTrafficEndpoint, 0)
	seen := make(map[string]struct{})
	for _, config := range configs {
		if config.AgentID == "" || !config.Engine.Valid() {
			continue
		}
		for _, endpoint := range serverconfig.DiscoverTrafficPorts(config.Engine, config.Content) {
			endpoint.AgentID = config.AgentID
			endpoint.ConfigID = config.ID
			endpoint.ConfigVersion = config.Version
			endpoint.ConfigUpdatedAt = config.UpdatedAt
			key := endpoint.AgentID + "\x00" + string(endpoint.Engine) + "\x00" + strconv.Itoa(endpoint.Port) + "\x00" + string(endpoint.Protocol) + "\x00" + endpoint.Name
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			result = append(result, endpoint)
		}
	}
	sort.SliceStable(result, func(left, right int) bool {
		if result[left].AgentID != result[right].AgentID {
			return result[left].AgentID < result[right].AgentID
		}
		if result[left].Port != result[right].Port {
			return result[left].Port < result[right].Port
		}
		if result[left].Engine != result[right].Engine {
			return result[left].Engine < result[right].Engine
		}
		return result[left].Name < result[right].Name
	})
	return result
}

func (s *Server) createPortTrafficPolicy(w http.ResponseWriter, request *http.Request) {
	var input core.PortTrafficPolicyRequest
	if err := decodeJSON(w, request, &input, 16<<10); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	policy, err := s.store.CreatePortTrafficPolicy(request.Context(), input)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	afterRequestCommit(request.Context(), func() { s.DisconnectAgent(policy.AgentID) })
	s.recordAudit(request, "traffic_policy.created", policy.ID, trafficPolicyAuditDetail(policy))
	writeJSON(w, http.StatusCreated, policy)
}

func (s *Server) updatePortTrafficPolicy(w http.ResponseWriter, request *http.Request) {
	var input core.PortTrafficPolicyRequest
	if err := decodeJSON(w, request, &input, 16<<10); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	policy, err := s.store.UpdatePortTrafficPolicy(request.Context(), request.PathValue("id"), input)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	afterRequestCommit(request.Context(), func() { s.DisconnectAgent(policy.AgentID) })
	s.recordAudit(request, "traffic_policy.updated", policy.ID, trafficPolicyAuditDetail(policy))
	writeJSON(w, http.StatusOK, policy)
}

func (s *Server) resetPortTrafficPolicy(w http.ResponseWriter, request *http.Request) {
	policy, err := s.store.ResetPortTrafficPolicy(request.Context(), request.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	afterRequestCommit(request.Context(), func() { s.DisconnectAgent(policy.AgentID) })
	s.recordAudit(request, "traffic_policy.reset", policy.ID, trafficPolicyAuditDetail(policy))
	writeJSON(w, http.StatusOK, policy)
}

func (s *Server) deletePortTrafficPolicy(w http.ResponseWriter, request *http.Request) {
	agentID, err := s.store.DeletePortTrafficPolicy(request.Context(), request.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	afterRequestCommit(request.Context(), func() { s.DisconnectAgent(agentID) })
	s.recordAudit(request, "traffic_policy.quota_removed", request.PathValue("id"), "monitoring continues for discovered ports")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deletePortTrafficMonitoring(w http.ResponseWriter, request *http.Request) {
	agentID, err := s.store.DeletePortTrafficMonitoring(request.Context(), request.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	afterRequestCommit(request.Context(), func() { s.DisconnectAgent(agentID) })
	s.recordAudit(request, "traffic_monitor.deleted", request.PathValue("id"), "monitoring record and daily history deleted")
	w.WriteHeader(http.StatusNoContent)
}

func trafficPolicyAuditDetail(policy core.PortTrafficPolicy) string {
	return string(policy.Engine) + " port " + strconv.Itoa(policy.Port) + "/" + string(policy.Protocol)
}

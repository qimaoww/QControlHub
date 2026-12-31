package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/netpolicy"
)

const topologyProbeRequestPrefix = "dpr"
const legacyTopologyProbeRequestPattern = "^" + topologyProbeRequestPrefix + "_[0-9a-f]{16}$"

// Older topology sessions used a generated request ID, even after the
// originating monitoring group or its samples were deleted.
var legacyTopologyProbeRequestID = regexp.MustCompile(legacyTopologyProbeRequestPattern)

const diagnosticIsTopologyProbe = `COALESCE((document->>'topology_probe')::boolean, request_id ~ '` + legacyTopologyProbeRequestPattern + `')`

func isTopologyProbe(d core.DiagnosticSession) bool {
	if d.TopologyProbe != nil {
		return *d.TopologyProbe
	}
	return legacyTopologyProbeRequestID.MatchString(d.Request.RequestID)
}

func (s *Store) UpdateDiagnosticCapabilities(ctx context.Context, id string, c *core.DiagnosticCapabilities) error {
	if c == nil {
		return nil
	}
	b, e := json.Marshal(c)
	if e != nil || len(b) > 16384 {
		return ErrInvalid
	}
	_, e = s.pool.Exec(ctx, `INSERT INTO network_diagnostic_capabilities(agent_id,capabilities) VALUES($1,$2)
 ON CONFLICT(agent_id) DO UPDATE SET capabilities=EXCLUDED.capabilities,updated_at=now()
 WHERE network_diagnostic_capabilities.capabilities IS DISTINCT FROM EXCLUDED.capabilities`, id, b)
	return e
}

func diagnosticEndpointAccess(ctx context.Context, ex storeExecutor, endpoint core.DiagnosticEndpoint) error {
	if err := requireAgentAccess(ctx, ex, endpoint.AgentID); err != nil {
		return err
	}
	scope := scopeForConfig(ctx)
	var owner string
	if err := ex.QueryRow(ctx, `SELECT owner_id FROM agents WHERE id=$1 AND revoked_at IS NULL`, endpoint.AgentID).Scan(&owner); err != nil {
		return mapError(err)
	}
	if endpoint.InstanceID == "" {
		if scope.Admin || owner == scope.OwnerID || strings.HasPrefix(scope.OwnerID, "token_") {
			return nil
		}
		return ErrForbidden
	}
	var allowed bool
	if err := ex.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM agent_shares sh JOIN network_diagnostic_grants g ON g.share_id=sh.id
 WHERE sh.id=$1 AND sh.agent_id=$2 AND sh.user_id=$3 AND sh.enabled AND sh.status='accepted' AND cardinality(sh.engines)>0 AND g.enabled)`, endpoint.InstanceID, endpoint.AgentID, scope.OwnerID).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return fmt.Errorf("%w: 共享实例未获节点网络诊断授权", ErrForbidden)
	}
	return nil
}

type diagnosticEndpointKey struct {
	agentID, instanceID string
}

type diagnosticEndpointData struct {
	node            core.DiagnosticNode
	granted         bool
	hasDiagFeat     bool
	hasCapabilities bool
	independentPing bool
	hasTCPProbe     bool
	region          string
	metrics         core.HostMetrics
}

// A nil selection lists the caller's default instance on each visible host.
// Saved probe paths instead require the exact (agent, instance) pair, even
// when the caller can also access a different instance on the same host.
func loadDiagnosticEndpoints(ctx context.Context, ex requestExecutor, selection map[diagnosticEndpointKey]struct{}) ([]diagnosticEndpointData, error) {
	scope := scopeForConfig(ctx)
	args := []any{scope.OwnerID, scope.Admin, core.AgentFeatureNetworkDiagnostics, core.AgentFeatureIndependentTopologyPing, core.AgentFeatureTopologyTCPProbe}
	instance := `CASE WHEN $2 OR a.owner_id=$1 THEN '' ELSE COALESCE(sh.id,'') END`
	join := ""
	if selection != nil {
		if len(selection) == 0 {
			return nil, nil
		}
		agents := make([]string, 0, len(selection))
		instances := make([]string, 0, len(selection))
		for key := range selection {
			agents = append(agents, key.agentID)
			instances = append(instances, key.instanceID)
		}
		args = append(args, agents, instances)
		join = ` JOIN unnest($6::text[], $7::text[]) requested(agent_id,instance_id) ON requested.agent_id=a.id `
		instance = `requested.instance_id`
	}
	where := agentAccessClause(ctx, "a.id", &args)
	rows, err := ex.Query(ctx, `
		SELECT a.id, ep.instance_id, permitted.granted, a.name, a.labels, a.features ? $3, a.features ? $4, a.features ? $5,
		       a.last_seen, `+agentOfflineThresholdForOwnerSQL("a.owner_id", rootOfflineThresholdSQL)+`,
		       c.capabilities, ls.metrics, a.observed_public_ip
		FROM agents a `+join+`
		LEFT JOIN agent_shares sh ON sh.agent_id=a.id AND sh.user_id=$1 AND sh.enabled AND sh.status='accepted'
		LEFT JOIN network_diagnostic_grants g ON g.share_id=sh.id AND g.enabled AND cardinality(sh.engines)>0
		CROSS JOIN LATERAL (SELECT `+instance+` AS instance_id) ep
		CROSS JOIN LATERAL (SELECT CASE WHEN ep.instance_id='' THEN $2 OR a.owner_id=$1 OR starts_with($1,'token_')
		                            ELSE COALESCE(g.share_id=ep.instance_id,false) END AS granted) permitted
		LEFT JOIN agent_live_state ls ON ls.agent_id=a.id AND permitted.granted
		LEFT JOIN network_diagnostic_capabilities c ON c.agent_id=a.id AND permitted.granted
		WHERE a.revoked_at IS NULL`+where+` ORDER BY a.enrolled_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []diagnosticEndpointData
	now := time.Now()
	for rows.Next() {
		var item diagnosticEndpointData
		var labelsJSON, capsJSON, metricsJSON []byte
		var observed, name string
		var lastSeen time.Time
		var threshold int
		node := &item.node
		if err := rows.Scan(&node.AgentID, &node.InstanceID, &item.granted, &name, &labelsJSON, &item.hasDiagFeat, &item.independentPing, &item.hasTCPProbe,
			&lastSeen, &threshold, &capsJSON, &metricsJSON, &observed); err != nil {
			return nil, err
		}
		if !item.granted {
			// A withdrawn grant is distinct from a missing node. Return identity only.
			result = append(result, diagnosticEndpointData{node: *node})
			continue
		}
		labels, metrics, err := probeNodeAddressData(labelsJSON, metricsJSON, observed)
		if err != nil {
			return nil, err
		}
		item.metrics = metrics
		item.region = strings.ToUpper(strings.TrimSpace(labels["region_code"]))
		node.Name = name
		node.Online = lastSeen.After(now.Add(-time.Duration(threshold) * time.Second))
		// Diagnostic peers must use the Agent's verified egress addresses.
		// Client access labels and local interface IPs are not probe results.
		node.NodeIPs = netpolicy.ResolveNodeIPs(metrics, map[string]string{core.NodeIPModeLabel: core.NodeIPModeProbe})
		node.Context = "节点网络"
		item.hasCapabilities = len(capsJSON) > 0
		if item.hasCapabilities {
			if !item.hasDiagFeat {
				capsJSON = []byte(`{"tools":{},"providers":{},"addresses":[]}`)
			}
			if err := json.Unmarshal(capsJSON, &node.Capabilities); err != nil {
				return nil, err
			}
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func selectedDiagnosticEndpoints(ctx context.Context, ex requestExecutor, selection map[diagnosticEndpointKey]struct{}) (map[diagnosticEndpointKey]diagnosticEndpointData, error) {
	endpoints, err := loadDiagnosticEndpoints(ctx, ex, selection)
	if err != nil {
		return nil, err
	}
	result := make(map[diagnosticEndpointKey]diagnosticEndpointData, len(endpoints))
	for _, endpoint := range endpoints {
		result[diagnosticEndpointKey{endpoint.node.AgentID, endpoint.node.InstanceID}] = endpoint
	}
	return result, nil
}

func (data diagnosticEndpointData) checkAccess() error {
	if data.node.AgentID == "" {
		return ErrNotFound
	}
	if data.granted {
		return nil
	}
	if data.node.InstanceID == "" {
		return ErrForbidden
	}
	return fmt.Errorf("%w: 共享实例未获节点网络诊断授权", ErrForbidden)
}

func (s *Store) DiagnosticNodes(ctx context.Context) ([]core.DiagnosticNode, error) {
	if err := requireTaskPermission(ctx, s.pool, core.ActionStatus, false); err != nil {
		return nil, err
	}
	endpoints, err := loadDiagnosticEndpoints(ctx, s.pool, nil)
	if err != nil {
		return nil, err
	}
	result := make([]core.DiagnosticNode, 0, len(endpoints))
	for _, endpoint := range endpoints {
		if endpoint.granted {
			result = append(result, endpoint.node)
		}
	}
	return result, nil
}

// An explicit grant permits bounded diagnostics in the node's host network;
// it conveys no shell, firewall, configuration or other user's data access.
func (s *Store) SetDiagnosticGrant(ctx context.Context, agentID, shareID string, enabled bool, revision int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = lockAgentUser(ctx, tx); err != nil {
		return err
	}
	if err = requireAgentAdministration(ctx, tx, agentID); err != nil {
		return err
	}
	var belongs bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM agent_shares WHERE id=$1 AND agent_id=$2)`, shareID, agentID).Scan(&belongs); err != nil {
		return err
	}
	if !belongs {
		return ErrNotFound
	}
	var affected int64
	if revision == 0 {
		command, e := tx.Exec(ctx, `INSERT INTO network_diagnostic_grants(share_id,enabled) VALUES($1,$2) ON CONFLICT DO NOTHING`, shareID, enabled)
		err = e
		affected = command.RowsAffected()
	} else {
		command, e := tx.Exec(ctx, `UPDATE network_diagnostic_grants SET enabled=$2,revision=revision+1,updated_at=now() WHERE share_id=$1 AND revision=$3`, shareID, enabled, revision)
		err = e
		affected = command.RowsAffected()
	}
	if err == nil && affected == 0 {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
func (s *Store) DiagnosticGrants(ctx context.Context, agentID string) (map[string]core.DiagnosticGrant, error) {
	if err := requireAgentAdministration(ctx, s.pool, agentID); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT sh.id,COALESCE(g.enabled,false),COALESCE(g.revision,0) FROM agent_shares sh LEFT JOIN network_diagnostic_grants g ON g.share_id=sh.id WHERE sh.agent_id=$1`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]core.DiagnosticGrant{}
	for rows.Next() {
		var id string
		var b core.DiagnosticGrant
		if err = rows.Scan(&id, &b.Enabled, &b.Revision); err != nil {
			return nil, err
		}
		out[id] = b
	}
	return out, rows.Err()
}

func (s *Store) CreateDiagnostic(ctx context.Context, in core.DiagnosticRequest) (core.DiagnosticSession, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return core.DiagnosticSession{}, err
	}
	defer tx.Rollback(ctx)
	now := time.Now().UTC()
	session, err := createDiagnosticTx(ctx, tx, in, now, now.Add(10*time.Minute), "")
	if err != nil {
		return core.DiagnosticSession{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return core.DiagnosticSession{}, err
	}
	s.signalDiagnosticRequestParticipantsAfterCommit(ctx, session.Request)
	session.BindAddresses = nil
	return session, nil
}

func sameDiagnosticRequest(a, b core.DiagnosticRequest) bool {
	if a.TargetMode != b.TargetMode || a.RequestID != b.RequestID || a.Parameters != b.Parameters || a.Bidirectional != b.Bidirectional {
		return false
	}
	return slices.EqualFunc(a.PathEndpoints(), b.PathEndpoints(), func(a, b core.DiagnosticEndpoint) bool {
		a.Name, b.Name = "", ""
		return a == b
	})
}

func createDiagnosticTx(ctx context.Context, tx pgx.Tx, in core.DiagnosticRequest, now, deadline time.Time, dashboardPairID string) (core.DiagnosticSession, error) {
	return createDiagnosticTxWithRoute(ctx, tx, in, now, deadline, dashboardPairID, nil)
}

func createDiagnosticTxWithRoute(ctx context.Context, tx pgx.Tx, in core.DiagnosticRequest, now, deadline time.Time, dashboardPairID string, routeCtx *core.TopologyRouteContext) (core.DiagnosticSession, error) {
	fail := func(e error) (core.DiagnosticSession, error) { return core.DiagnosticSession{}, e }
	if err := lockAgentUser(ctx, tx); err != nil {
		return fail(err)
	}
	if err := requireTaskPermission(ctx, tx, core.ActionStatus, false); err != nil {
		return fail(err)
	}
	if in.RequestID == "" || len(in.RequestID) > 80 || strings.ContainsAny(in.RequestID, "\n\r\x00") {
		return fail(ErrInvalid)
	}
	if in.TargetMode != "" && in.TargetMode != "ip" {
		return fail(ErrInvalid)
	}
	if len(in.Nodes) == 1 {
		return fail(ErrInvalid)
	}
	path := slices.Clone(in.PathEndpoints())
	if dashboardPairID == "" && slices.ContainsFunc(path, func(ep core.DiagnosticEndpoint) bool {
		return ep.NextAddress != "" || ep.NextUseNodeIP
	}) {
		return fail(fmt.Errorf("%w: 仅拓扑中继节点可指定第二个探测地址", ErrInvalid))
	}
	if in.TargetMode == "ip" {
		if len(path) != 2 || path[1].AgentID != "" || path[1].InstanceID != "" || path[1].UseNodeIP || in.Bidirectional {
			return fail(fmt.Errorf("%w: 自定义 IP 不支持多跳、双向执行或关联节点", ErrInvalid))
		}
		ip, e := core.DiagnosticAddress(path[1].Address)
		if e != nil {
			return fail(fmt.Errorf("%w: %v", ErrInvalid, e))
		}
		path[1].Address = ip.String()
		path[1].Name = ip.String()
		if path[0].Address == path[1].Address {
			return fail(fmt.Errorf("%w: 目标 IP 不能与源地址相同", ErrInvalid))
		}
		in.Node1 = path[0]
		in.Node2 = path[1]
		if len(in.Nodes) > 0 {
			in.Nodes = path
		}
	} else {
		if len(path) < 2 || len(path) > core.DashboardProbeMaxHops {
			return fail(fmt.Errorf("%w: 全程监测需配置 2 至 %d 个节点", ErrInvalid, core.DashboardProbeMaxHops))
		}
		if len(path) > 2 && in.Parameters.Tool != "ping" {
			return fail(fmt.Errorf("%w: 多跳链路仅支持 ping 工具", ErrInvalid))
		}
		seen := map[string]bool{}
		for i, ep := range path {
			if ep.AgentID == "" {
				return fail(fmt.Errorf("%w: 请选择第 %d 跳托管节点", ErrInvalid, i+1))
			}
			if seen[ep.AgentID] {
				return fail(fmt.Errorf("%w: 同一诊断链路不能包含重复节点", ErrInvalid))
			}
			seen[ep.AgentID] = true
		}
		in.Node1 = path[0]
		in.Node2 = path[len(path)-1]
		if len(in.Nodes) > 0 {
			in.Nodes = path
		}
	}
	// Serialize capacity reservations in stable node order, including overlapping
	// multi-hop or reversed chains.
	ids := []string{}
	endpoints := []*core.DiagnosticEndpoint{}
	if len(in.Nodes) >= 2 {
		for i := range in.Nodes {
			if in.TargetMode == "ip" && i == len(in.Nodes)-1 {
				continue
			}
			ids = append(ids, in.Nodes[i].AgentID)
			endpoints = append(endpoints, &in.Nodes[i])
		}
	} else {
		ids = append(ids, in.Node1.AgentID)
		endpoints = append(endpoints, &in.Node1)
		if in.TargetMode != "ip" {
			ids = append(ids, in.Node2.AgentID)
			endpoints = append(endpoints, &in.Node2)
		}
	}
	slices.Sort(ids)
	// Lock agents FOR KEY SHARE so concurrent revocations (which lock FOR UPDATE)
	// still serialize, without conflicting with high-frequency last_seen updates
	// or core log uploads. Serialize diagnostic concurrency reservations separately
	// with transaction-scoped advisory locks in sorted node order.
	locked, err := tx.Exec(ctx, `SELECT id FROM agents WHERE id=ANY($1::text[]) AND revoked_at IS NULL ORDER BY id FOR KEY SHARE`, ids)
	if err != nil {
		return fail(err)
	}
	if locked.RowsAffected() != int64(len(ids)) {
		return fail(ErrNotFound)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('qch:diag-agent:' || id, 0)) FROM unnest($1::text[]) WITH ORDINALITY AS t(id, ord) ORDER BY ord`, ids); err != nil {
		return fail(err)
	}
	// Read grants and live state after acquiring all locks. Replays must be
	// authorized too, but need not have currently healthy endpoints.
	selection := make(map[diagnosticEndpointKey]struct{}, len(endpoints))
	for _, ep := range endpoints {
		selection[diagnosticEndpointKey{ep.AgentID, ep.InstanceID}] = struct{}{}
	}
	byEndpoint, err := selectedDiagnosticEndpoints(ctx, tx, selection)
	if err != nil {
		return fail(err)
	}
	for _, ep := range endpoints {
		if err := byEndpoint[diagnosticEndpointKey{ep.AgentID, ep.InstanceID}].checkAccess(); err != nil {
			return fail(err)
		}
	}
	topologyProbe := dashboardPairID != "" || routeCtx != nil
	var existing []byte
	if err = tx.QueryRow(ctx, `SELECT document FROM network_diagnostic_sessions WHERE owner_id=$1 AND request_id=$2`, scopeForConfig(ctx).OwnerID, in.RequestID).Scan(&existing); err == nil {
		var old core.DiagnosticSession
		if err = json.Unmarshal(existing, &old); err != nil {
			return fail(err)
		}
		sameRoute := old.TopologyRoute == nil && routeCtx == nil ||
			old.TopologyRoute != nil && routeCtx != nil && *old.TopologyRoute == *routeCtx
		if old.ID == "" || isTopologyProbe(old) != topologyProbe || !sameRoute || !sameDiagnosticRequest(old.Request, in) {
			return fail(fmt.Errorf("%w: 请求标识已用于其他参数", ErrConflict))
		}
		if routeCtx != nil {
			var current bool
			if err := tx.QueryRow(ctx, `SELECT $2::timestamptz >= `+probeSeriesStartSQL+` FROM dashboard_probe_pairs WHERE id=$1`, routeCtx.PairID, old.CreatedAt).Scan(&current); err != nil {
				return fail(err)
			}
			if !current {
				return fail(fmt.Errorf("%w: 请求标识已用于之前的监测配置", ErrConflict))
			}
		}
		return old, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return fail(err)
	}
	metas := make([]probeEndpointMeta, len(path))
	regions := map[string]string{}
	independentPingAgents := map[string]bool{}
	var firstIs6 bool
	for idx, ep := range endpoints {
		data := byEndpoint[diagnosticEndpointKey{ep.AgentID, ep.InstanceID}]
		if !data.hasCapabilities {
			return fail(fmt.Errorf("%w: 节点需要支持网络诊断的 Agent", ErrConflict))
		}
		if !data.hasDiagFeat {
			return fail(fmt.Errorf("%w: 请升级 Agent 后执行网络诊断", ErrConflict))
		}
		if !data.node.Online {
			return fail(fmt.Errorf("%w: 节点离线", ErrConflict))
		}
		ep.Name = data.node.Name
		independentPingAgents[ep.AgentID] = data.independentPing
		c := data.node.Capabilities
		metas[idx].addresses = c.Addresses
		if dashboardPairID == "" {
			if code := AgentRegionCode(core.Agent{Labels: map[string]string{"region_code": data.region}}); code != "" {
				regions[ep.AgentID] = code
			}
		}
		if topologyProbe || ep.UseNodeIP {
			metas[idx].metrics = data.metrics
			metas[idx].nodeIPs = data.node.NodeIPs
		}
		// A one-off request must run against the literal the caller saw. Only
		// saved monitoring groups follow a changed address between executions.
		if !topologyProbe || (dashboardPairID != "" && in.TargetMode == "ip") {
			if ep.UseNodeIP && !topologyProbe && currentProbeAddress(*ep, metas[idx].nodeIPs) != ep.Address {
				return fail(fmt.Errorf("%w: 节点公网 IP 已变化，请刷新地址后重试", ErrInvalid))
			}
			if !ep.UseNodeIP && !slices.Contains(c.Addresses, ep.Address) {
				return fail(fmt.Errorf("%w: 地址未分配到所选节点", ErrInvalid))
			}
		}
		ip, e := core.DiagnosticAddress(ep.Address)
		if e != nil {
			return fail(fmt.Errorf("%w: %v", ErrInvalid, e))
		}
		if idx == 0 {
			firstIs6 = ip.Is6()
		} else {
			previous, err := core.DiagnosticAddress(endpoints[idx-1].SegmentEndpoint(true).Address)
			if dashboardPairID == "" && ip == previous {
				return fail(fmt.Errorf("%w: 两端 IP 地址不能相同", ErrInvalid))
			}
			if err != nil || ip.Is6() != previous.Is6() {
				return fail(fmt.Errorf("%w: 第 %d 段两端必须使用同一地址族", ErrInvalid, idx))
			}
		}
		if e = in.Parameters.Validate(ip.Is6()); e != nil {
			return fail(fmt.Errorf("%w: %v", ErrInvalid, e))
		}
		tool := in.Parameters.Tool
		if tool == "mtr" || tool == "traceroute" {
			tool = "nexttrace"
		}
		if tool == "ping" && in.Parameters.Protocol == "tcp" {
			sender := idx == 0 || in.Bidirectional || idx < len(path)-1
			if sender && !data.hasTCPProbe {
				return fail(fmt.Errorf("%w: %s：当前 Agent 未上报 TCP 探测能力，请升级或改用 ICMP", ErrConflict, ep.Name))
			}
		} else if routeCtx != nil && tool == "nexttrace" && idx > 0 && !in.Bidirectional {
			// Single-direction topology route traces only execute NextTrace on the
			// source endpoint; the passive target node does not run NextTrace.
		} else {
			t, ok := c.Tools[tool]
			if idx == 0 && in.Parameters.Reverse && !t.Reverse {
				return fail(fmt.Errorf("%w: 来源节点未上报 iperf3 反向测速能力", ErrConflict))
			}
			if !ok || !t.AutoInstall && (t.Error != "" || t.Version == "") {
				return fail(fmt.Errorf("%w: %s：%s", ErrConflict, ep.Name, t.Error))
			}
			if tool == "nexttrace" {
				reason, ok := c.Providers[in.Parameters.Provider]
				if !ok || reason != "" {
					return fail(fmt.Errorf("%w: %s 查询提供方不可用：%s", ErrConflict, ep.Name, reason))
				}
			}
		}
		if ep.InstanceID != "" && in.Parameters.Tool == "iperf3" {
			var allowed bool
			budget := in.Parameters.TrafficReservation()
			// Reserve a conservative upper bound immediately. The reservation remains
			// charged on interrupted/unknown tests instead of allowing quota bypass.
			if err = tx.QueryRow(ctx, `SELECT ($4 OR sh.ports_unrestricted OR EXISTS(SELECT 1 FROM agent_share_ports p WHERE p.share_id=sh.id AND p.port=$2)) AND (sh.limit_bytes=0 OR sh.used_bytes+$3<=sh.limit_bytes) FROM agent_shares sh WHERE sh.id=$1 FOR UPDATE`, ep.InstanceID, in.Parameters.Port, budget, ep.AgentID != in.Node2.AgentID).Scan(&allowed); err != nil {
				return fail(err)
			}
			if !allowed {
				return fail(fmt.Errorf("%w: 共享实例端口未授权或剩余额度不足", ErrForbidden))
			}
		}
	}
	snapshot, err := resolveProbePath(in.PathEndpoints(), metas, in.Bidirectional || in.Parameters.Tool == "iperf3", in.TargetMode == "ip")
	if err != nil {
		return fail(err)
	}
	in.Node1, in.Node2 = snapshot.nodes[0], snapshot.nodes[len(snapshot.nodes)-1]
	if len(in.Nodes) >= 2 {
		in.Nodes = snapshot.nodes
	}
	if in.TargetMode == "ip" {
		b, _ := core.DiagnosticAddress(in.Node2.Address)
		if b.Is6() != firstIs6 {
			return fail(fmt.Errorf("%w: 两端必须使用同一地址族", ErrInvalid))
		}
	}
	if in.Bidirectional && in.Parameters.Tool != "ping" && in.Parameters.Tool != "mtr" && in.Parameters.Tool != "traceroute" {
		return fail(ErrInvalid)
	}
	id, err := core.NewID("ndg")
	if err != nil {
		return fail(err)
	}
	now = now.UTC()
	deadline = deadline.UTC()
	session := core.DiagnosticSession{Regions: regions, TopologyProbe: &topologyProbe, TopologyRoute: routeCtx, ID: id, OwnerID: scopeForConfig(ctx).OwnerID, Request: in, State: "preparing", Results: map[string]core.DiagnosticResult{}, CreatedAt: now, Deadline: deadline, BindAddresses: snapshot.bindings}
	if in.Parameters.Tool == "iperf3" && in.Parameters.Protocol == "tcp" && in.Parameters.Bandwidth == 0 {
		for _, ep := range endpoints {
			if ep.InstanceID != "" {
				session.ByteLimit = in.Parameters.TrafficReservation() / 2 / int64(in.Parameters.Streams)
				break
			}
		}
	}
	keyID := ""
	if key, ok := ctx.Value(apiKeyAuthContextKey{}).(apiKeyAuth); ok {
		keyID = key.ID
	}
	if dashboardPairID != "" {
		if err := reuseDashboardProbeHops(ctx, tx, &session, dashboardPairID, keyID, ids); err != nil {
			return fail(err)
		}
		diagnosticComplete(&session)
	}
	if session.State == "preparing" {
		reserve := ids
		limit := 1
		if routeCtx != nil {
			// Only the source executes NextTrace. The target remains part of
			// authorization and address validation, not execution capacity.
			session.ReservedAgents = []string{in.Node1.AgentID}
			reserve = session.ReservedAgents
		}
		if topologyProbe && in.Parameters.Tool == "ping" {
			session.IndependentTopologyPing = true
			for _, command := range plannedDiagnosticCommands(session) {
				if session.Results[command.ID].Terminal() {
					continue
				}
				id := command.Source.AgentID
				session.IndependentTopologyPing = session.IndependentTopologyPing && independentPingAgents[id]
				if !slices.Contains(session.ReservedAgents, id) {
					session.ReservedAgents = append(session.ReservedAgents, id)
				}
			}
			reserve = session.ReservedAgents
			if session.IndependentTopologyPing {
				limit = core.MaxConcurrentTopologyPings
			}
		}
		var busy bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM unnest($1::text[]) AS endpoint(id)
			JOIN network_diagnostic_sessions ds ON COALESCE(ds.document->'reserved_agents' ? endpoint.id,
				ds.node1=endpoint.id OR ds.node2=endpoint.id OR endpoint.id=ANY(ds.node_ids))
			WHERE ds.state IN ('preparing','running','stopping','cleanup_pending')
			AND COALESCE((ds.document->>'independent_topology_ping')::boolean,false)=$2
			GROUP BY endpoint.id HAVING COUNT(*) >= $3)`, reserve, session.IndependentTopologyPing, limit).Scan(&busy); err != nil {
			return fail(err)
		}
		if busy {
			if session.IndependentTopologyPing {
				return fail(fmt.Errorf("%w: 节点拓扑探测并发已满，请稍后重试", ErrConflict))
			}
			return fail(fmt.Errorf("%w: 节点已有未完成诊断或待确认的资源清理", ErrConflict))
		}
	}
	if !topologyProbe {
		if _, err = tx.Exec(ctx, `INSERT INTO tasks(id,agent_id,owner_id,api_key_id,action,engine,status,attempt,created_at,started_at,output) VALUES($1,NULL,$2,$3,'network-diagnostic','','running',1,$4,$4,$5)`, id, session.OwnerID, keyID, now, "网络诊断 · "+in.Parameters.Tool); err != nil {
			return fail(err)
		}
	}
	raw, _ := json.Marshal(session)
	if _, err = tx.Exec(ctx, `INSERT INTO network_diagnostic_sessions(id,owner_id,owner_admin,api_key_id,request_id,node1,node2,node_ids,document,state,deadline,created_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, id, session.OwnerID, scopeForConfig(ctx).Admin, keyID, in.RequestID, in.Node1.AgentID, in.Node2.AgentID, ids, raw, session.State, deadline, now); err != nil {
		return fail(err)
	}
	if err = recordAPIKeyWork(ctx, tx, "network-diagnostic", id); err != nil {
		return fail(err)
	}
	if in.Parameters.Tool == "iperf3" {
		for _, ep := range endpoints {
			if ep.InstanceID != "" {
				budget := in.Parameters.TrafficReservation()
				if _, err = tx.Exec(ctx, `UPDATE agent_shares SET used_bytes=used_bytes+$2 WHERE id=$1`, ep.InstanceID, budget); err != nil {
					return fail(err)
				}
			}
		}
	}
	return session, nil
}

func (s *Store) GetDiagnostic(ctx context.Context, id string) (core.DiagnosticSession, error) {
	var b []byte
	args := []any{id, scopeForConfig(ctx).OwnerID}
	err := s.pool.QueryRow(ctx, `SELECT document FROM network_diagnostic_sessions WHERE id=$1 AND owner_id=$2 AND document ? 'id'`, args...).Scan(&b)
	if err != nil {
		return core.DiagnosticSession{}, mapError(err)
	}
	var d core.DiagnosticSession
	if err = json.Unmarshal(b, &d); err != nil {
		return d, err
	}
	if err = requireTaskPermission(ctx, s.pool, core.ActionStatus, false); err != nil {
		return d, err
	}
	for _, ep := range diagnosticEndpoints(d.Request) {
		if err = diagnosticEndpointAccess(ctx, s.pool, ep); err != nil {
			return core.DiagnosticSession{}, err
		}
	}
	return diagnosticView(d, time.Now()), nil
}

func diagnosticView(d core.DiagnosticSession, now time.Time) core.DiagnosticSession {
	if d.TopologyProbe == nil {
		topologyProbe := isTopologyProbe(d)
		d.TopologyProbe = &topologyProbe
	}
	if now.After(d.Deadline) && slices.Contains([]string{"preparing", "running", "stopping"}, d.State) {
		d.State = "cleanup_pending"
	}
	d.BindAddresses = nil
	return d
}

// Expiry requests cleanup. The Agent receipts still determine the terminal outcome.
func (s *Store) ExpireDiagnosticSessions(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `WITH due AS (
		SELECT id FROM network_diagnostic_sessions WHERE deadline<=now() AND state IN ('preparing','running','stopping')
		ORDER BY deadline,id LIMIT 100 FOR UPDATE SKIP LOCKED)
		UPDATE network_diagnostic_sessions d SET state='cleanup_pending',document=jsonb_set(document,'{state}','"cleanup_pending"')
		FROM due WHERE d.id=due.id`)
	return err
}

func (s *Store) ListDiagnostics(ctx context.Context) ([]core.DiagnosticSession, error) {
	return s.ListDiagnosticsForTool(ctx, "", false)
}
func (s *Store) ListDiagnosticsForTool(ctx context.Context, tool string, excludeTopologyProbes bool) ([]core.DiagnosticSession, error) {
	return s.QueryDiagnostics(ctx, DiagnosticFilter{Tool: tool, ExcludeTopologyProbes: excludeTopologyProbes})
}

type DiagnosticFilter struct {
	Tool                  string
	ExcludeTopologyProbes bool
	ActivityOnly          bool
	Summary               bool
	KnownTerminalIDs      []string
}

func (s *Store) QueryDiagnostics(ctx context.Context, filter DiagnosticFilter) ([]core.DiagnosticSession, error) {
	var sessions []core.DiagnosticSession
	err := s.withReadOnlyNoJIT(ctx, "", func(reader requestExecutor) error {
		var err error
		sessions, err = readDiagnostics(ctx, reader, filter)
		return err
	})
	return sessions, err
}

// Completed diagnostic results are immutable. Omit only the known result maps,
// never the grants, membership or state checks that determine the current list.
func readDiagnostics(ctx context.Context, reader requestExecutor, filter DiagnosticFilter) ([]core.DiagnosticSession, error) {
	if err := requireTaskPermission(ctx, reader, core.ActionStatus, false); err != nil {
		return nil, err
	}
	args := []any{filter.ActivityOnly, filter.KnownTerminalIDs, filter.Summary}
	where := `ds.document ? 'id'`
	// A generic plan cannot use the tool index key through an optional OR.
	if filter.Tool != "" {
		args = append(args, filter.Tool)
		where += ` AND ds.document#>>'{request,parameters,tool}'=$4`
	}
	where += " AND " + diagnosticSessionAccessClause(ctx, &args)
	if filter.ExcludeTopologyProbes {
		where += " AND NOT " + diagnosticIsTopologyProbe
	}
	// Apply grants before the history limit. Active reservations must never
	// disappear behind a burst of newer, already completed measurements.
	rows, err := reader.Query(ctx, `WITH visible AS NOT MATERIALIZED (
		SELECT id, created_at, state, document FROM network_diagnostic_sessions ds WHERE `+where+`
	), recent AS (
		SELECT * FROM visible WHERE NOT $1::boolean AND state IN ('succeeded','failed','canceled') AND created_at>now()-interval '7 days'
		ORDER BY created_at DESC, id DESC LIMIT 30
	)
	SELECT CASE WHEN $1 OR (state IN ('succeeded','failed','canceled') AND id=ANY($2::text[]))
		THEN jsonb_set(document, '{results}', '{}'::jsonb)
		WHEN $3::boolean AND state IN ('succeeded','failed','canceled') THEN `+diagnosticPickerDocument+`
		ELSE document END FROM (
		SELECT * FROM visible WHERE state IN ('preparing','running','stopping','cleanup_pending')
		UNION ALL SELECT * FROM recent
	) sessions ORDER BY created_at DESC, id DESC`, args...)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (core.DiagnosticSession, error) {
		var session core.DiagnosticSession
		err := row.Scan(&session)
		return diagnosticView(session, now), err
	})
}

func (s *Store) StopDiagnostic(ctx context.Context, id string) error {
	session, err := s.GetDiagnostic(ctx, id)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE network_diagnostic_sessions SET state='stopping',document=jsonb_set(document,'{state}','"stopping"') WHERE id=$1 AND owner_id=$2 AND deadline>now() AND state IN ('preparing','running')`, id, scopeForConfig(ctx).OwnerID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		s.signalDiagnosticRequestParticipantsAfterCommit(ctx, session.Request)
	}
	return nil
}

func plannedDiagnosticCommands(d core.DiagnosticSession) []core.DiagnosticCommand {
	p := d.Request.Parameters
	path := d.Request.PathEndpoints()
	makeCommand := func(suffix, role string, source, target core.DiagnosticEndpoint) core.DiagnosticCommand {
		topologyPing := d.TopologyProbe != nil && *d.TopologyProbe && p.Tool == "ping"
		cmdParams := p
		if p.Tool == "ping" && p.Protocol == "tcp" {
			if target.Port > 0 {
				cmdParams.Port = target.Port
			} else if cmdParams.Port <= 0 {
				cmdParams.Port = core.DashboardProbeDefaultPort
			}
		}
		return core.DiagnosticCommand{TopologyPing: topologyPing, IndependentTopologyPing: d.IndependentTopologyPing, ID: d.ID + suffix, SessionID: d.ID, Role: role, Source: source, Target: target, Parameters: cmdParams, Deadline: d.Deadline, ByteLimit: d.ByteLimit}
	}
	if p.Tool != "iperf3" {
		if len(path) >= 3 && d.Request.TargetMode != "ip" {
			commands := make([]core.DiagnosticCommand, 0, (len(path)-1)*2)
			for i := 0; i < len(path)-1; i++ {
				left, right := path[i].SegmentEndpoint(true), path[i+1].SegmentEndpoint(false)
				commands = append(commands, makeCommand(fmt.Sprintf("-f%d", i), "probe", left, right))
				if d.Request.Bidirectional && path[i+1].AgentID != "" {
					commands = append(commands, makeCommand(fmt.Sprintf("-r%d", i), "probe", right, left))
				}
			}
			return commands
		}
		a, b := path[0], path[len(path)-1]
		commands := []core.DiagnosticCommand{makeCommand("-forward", "probe", a, b)}
		if d.Request.Bidirectional {
			commands = append(commands, makeCommand("-reverse", "probe", b, a))
		}
		return commands
	}
	a, b := d.Request.Node1, d.Request.Node2
	if d.Request.TargetMode == "ip" {
		return []core.DiagnosticCommand{makeCommand("-client", "client", a, b)}
	}
	commands := []core.DiagnosticCommand{makeCommand("-server", "server", b, a)}
	if r := d.Results[d.ID+"-server"]; r.State == "ready" || d.ClientDispatched || d.State == "stopping" || d.State == "cleanup_pending" {
		commands = append(commands, makeCommand("-client", "client", a, b))
	} else if _, ok := d.Results[d.ID+"-client"]; ok {
		commands = append(commands, makeCommand("-client", "client", a, b))
	}
	return commands
}

func diagnosticCommands(d core.DiagnosticSession) []core.DiagnosticCommand {
	planned := plannedDiagnosticCommands(d)
	path := d.Request.PathEndpoints()
	if len(path) < 3 || d.Request.TargetMode == "ip" || d.Request.Parameters.Tool == "iperf3" {
		return planned
	}
	// Each agent runs at most one command at a time; emit already-dispatched
	// incomplete commands first and schedule at most one next hop per free agent.
	active := make([]core.DiagnosticCommand, 0, len(planned))
	busyAgent := map[string]bool{}
	started := map[string]bool{}
	for _, c := range planned {
		r, received := d.Results[c.ID]
		if received || slices.Contains(d.DispatchedHops, c.ID) {
			started[c.ID] = true
			if !r.Terminal() || !r.Cleaned {
				active = append(active, c)
				busyAgent[c.Source.AgentID] = true
			}
		}
	}
	if d.State != "stopping" && d.State != "cleanup_pending" {
		for _, c := range planned {
			if started[c.ID] {
				continue
			}
			if !busyAgent[c.Source.AgentID] {
				active = append(active, c)
				busyAgent[c.Source.AgentID] = true
			}
		}
	}
	return active
}

func diagnosticComplete(d *core.DiagnosticSession) {
	planned := plannedDiagnosticCommands(*d)
	path := d.Request.PathEndpoints()
	isMultiHop := len(path) >= 3 && d.Request.TargetMode != "ip" && d.Request.Parameters.Tool != "iperf3"
	if isMultiHop && (d.State == "stopping" || d.State == "cleanup_pending") {
		for _, c := range planned {
			if slices.Contains(d.RevokedAgents, c.Source.AgentID) {
				continue
			}
			r, received := d.Results[c.ID]
			if (received || slices.Contains(d.DispatchedHops, c.ID)) && (!r.Terminal() || !r.Cleaned) {
				return
			}
		}
		if len(d.RevokedAgents) > 0 {
			d.State = "failed"
		} else {
			d.State = "canceled"
		}
		return
	}
	all, failed, canceled := true, false, false
	for _, c := range planned {
		if slices.Contains(d.RevokedAgents, c.Source.AgentID) {
			continue
		}
		r, ok := d.Results[c.ID]
		if !ok || !r.Terminal() || !r.Cleaned {
			all = false
		}
		failed = failed || r.State == "failed"
		// Stopping the peer is cleanup, not a user cancellation. Keep the
		// outcome of the command that triggered it in either direction.
		if r.State == "canceled" {
			serverCleanup := c.Role == "server" && d.Results[d.ID+"-client"].State == "succeeded"
			clientCleanup := c.Role == "client" && d.Request.TargetMode != "ip" && d.Results[d.ID+"-server"].State == "failed"
			canceled = canceled || (!serverCleanup && !clientCleanup)
		}
	}
	if len(d.RevokedAgents) == 0 && d.Request.Parameters.Tool == "iperf3" && d.Request.TargetMode != "ip" {
		_, client := d.Results[d.ID+"-client"]
		if !client {
			server := d.Results[d.ID+"-server"]
			if !server.Terminal() {
				all = false
			}
			failed = true
		}
	}
	if all {
		if len(d.RevokedAgents) > 0 {
			d.State = "failed"
		} else if d.State == "stopping" || canceled {
			d.State = "canceled"
		} else if failed {
			d.State = "failed"
		} else {
			d.State = "succeeded"
		}
	}
}

type diagnosticCommandSig struct {
	id   string
	role string
}

func effectiveDiagnosticAgentCommands(d core.DiagnosticSession) map[string][]diagnosticCommandSig {
	if slices.Contains([]string{"succeeded", "failed", "canceled"}, d.State) {
		return nil
	}
	commands := diagnosticCommands(d)
	clientDone := d.Results[d.ID+"-client"].Terminal()
	serverResult := d.Results[d.ID+"-server"]
	serverFailed := serverResult.State == "failed" || serverResult.State == "canceled" || serverResult.Terminal() && time.Since(serverResult.At) > 10*time.Second
	out := make(map[string][]diagnosticCommandSig)
	for _, c := range commands {
		if c.Source.AgentID == "" {
			continue
		}
		r := d.Results[c.ID]
		if r.Terminal() && r.Cleaned {
			continue
		}
		role := c.Role
		if d.State == "stopping" || d.State == "cleanup_pending" || c.Role == "server" && clientDone || c.Role == "client" && d.Request.TargetMode != "ip" && serverFailed {
			role = "stop"
		}
		out[c.Source.AgentID] = append(out[c.Source.AgentID], diagnosticCommandSig{id: c.ID, role: role})
	}
	return out
}

const agentDiagnosticSessionsBaseSQL = `SELECT ds.document,ds.owner_admin,ds.api_key_id,
		COALESCE((SELECT features ? $2 FROM agents WHERE id=$1), false),
		CASE
			WHEN ds.owner_id<>'' AND NOT starts_with(ds.owner_id,'token_')
				THEN COALESCE((SELECT u.role='admin' FROM panel_users u WHERE u.id=ds.owner_id), false)
			ELSE ds.owner_admin
		END,
		(
			(ds.owner_id='' OR starts_with(ds.owner_id,'token_')
				OR EXISTS(SELECT 1 FROM panel_users u WHERE u.id=ds.owner_id AND NOT u.disabled
					AND (u.role='admin' OR u.permissions @> '["tasks.execute","tasks.read","agents.read"]'::jsonb)))
			AND (ds.api_key_id=''
				OR EXISTS(SELECT 1 FROM admin_api_keys k WHERE k.id=ds.api_key_id
					AND NOT k.disabled AND k.revoked_at IS NULL
					AND (k.expires_at IS NULL OR k.expires_at>now())
					AND k.mode='read_write'
					AND k.permissions @> '["tasks.execute","tasks.read","agents.read"]'::jsonb))
			AND NOT EXISTS(SELECT 1 FROM api_key_work w WHERE w.kind='network-diagnostic' AND w.work_id=ds.id
				AND NOT EXISTS(SELECT 1 FROM admin_api_keys k WHERE k.id=w.api_key_id
					AND NOT k.disabled AND k.revoked_at IS NULL
					AND (k.expires_at IS NULL OR k.expires_at>clock_timestamp())
					AND k.mode='read_write' AND k.permissions @> w.permissions
					AND ((k.creator_type='environment' AND EXISTS(SELECT 1 FROM api_key_environment_creators e WHERE e.id=k.creator_id))
						OR EXISTS(SELECT 1 FROM panel_users u WHERE u.id=k.creator_id AND NOT u.disabled
							AND (u.role='admin' OR u.permissions @> (w.permissions - ARRAY['certificates.read','certificates.manage','certificates.grant','preferences.read','preferences.write','agent-access.read','agent-access.write']::text[]))))))
		)
		FROM network_diagnostic_sessions ds
		WHERE (ds.node1=$1 OR ds.node2=$1 OR $1=ANY(ds.node_ids))
		AND ds.state IN ('preparing','running','stopping','cleanup_pending')
		ORDER BY ds.id`

const agentDiagnosticEndpointsBatchSQL = `SELECT req.idx,
		(
			EXISTS(
				SELECT 1 FROM agents a
				WHERE a.id=req.agent_id AND a.revoked_at IS NULL
				  AND (NOT a.admin_hidden OR a.owner_id=req.owner_id
				       OR (NOT req.is_admin AND EXISTS(
				           SELECT 1 FROM agent_shares vs
				           WHERE vs.user_id=req.owner_id AND vs.agent_id=a.id
				             AND vs.enabled AND vs.status='accepted' AND cardinality(vs.engines)>0)))
				  AND (req.is_admin OR starts_with(req.owner_id,'token_')
				       OR EXISTS(
				           SELECT 1 FROM panel_users au
				           WHERE au.id=req.owner_id AND NOT au.disabled
				             AND (a.owner_id=req.owner_id
				                  OR EXISTS(
				                      SELECT 1 FROM agent_shares as_sh
				                      WHERE as_sh.user_id=au.id AND as_sh.agent_id=a.id
				                        AND as_sh.enabled AND as_sh.status='accepted' AND cardinality(as_sh.engines)>0))))
				  AND (
				      (req.instance_id='' AND (req.is_admin OR a.owner_id=req.owner_id OR starts_with(req.owner_id,'token_')))
				      OR (req.instance_id<>'' AND EXISTS(
				          SELECT 1 FROM agent_shares sh
				          JOIN network_diagnostic_grants g ON g.share_id=sh.id
				          WHERE sh.id=req.instance_id AND sh.agent_id=a.id AND sh.user_id=req.owner_id
				            AND sh.enabled AND sh.status='accepted' AND cardinality(sh.engines)>0 AND g.enabled))
				  )
			)
			AND (
				NOT req.check_iperf3
				OR EXISTS(
					SELECT 1 FROM agent_shares sh
					WHERE sh.id=req.instance_id
					  AND (sh.limit_bytes=0 OR sh.used_bytes<=sh.limit_bytes)
					  AND (req.skip_port_check OR sh.ports_unrestricted
					       OR EXISTS(SELECT 1 FROM agent_share_ports sp WHERE sp.share_id=sh.id AND sp.port=req.iperf3_port))
				)
			)
		)
		FROM unnest($1::int[],$2::text[],$3::boolean[],$4::text[],$5::text[],$6::boolean[],$7::int[],$8::boolean[])
		     AS req(idx,owner_id,is_admin,agent_id,instance_id,check_iperf3,iperf3_port,skip_port_check)`

// Every reconciliation rechecks the creator and both allocations, even for
// work dispatched on the other node. Cleanup commands bypass revoked grants.
// Idle polls and steady-state renewals execute lock-free; FOR UPDATE is only
// acquired when a session actually needs a persisted state or dispatch update.
func (s *Store) AgentDiagnosticCommands(ctx context.Context, agentID string) ([]core.DiagnosticCommand, error) {
	if ctx.Value(requestTransactionKey{}) == nil {
		result, mutated, err := s.reconcileAgentDiagnosticCommands(ctx, s.pool, agentID, false)
		if err != nil || !mutated {
			return result, err
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	result, _, err := s.reconcileAgentDiagnosticCommands(ctx, tx, agentID, true)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Store) reconcileAgentDiagnosticCommands(ctx context.Context, ex requestExecutor, agentID string, write bool) ([]core.DiagnosticCommand, bool, error) {
	query := agentDiagnosticSessionsBaseSQL
	if write {
		query += " FOR UPDATE"
	}
	rows, err := ex.Query(ctx, query, agentID, core.AgentFeatureIndependentTopologyPing)
	if err != nil {
		return nil, false, err
	}
	type pending struct {
		d               core.DiagnosticSession
		admin           bool
		key             string
		independentPing bool
		currentAdmin    bool
		principalValid  bool
	}
	list := []pending{}
	for rows.Next() {
		var b []byte
		var p pending
		if err = rows.Scan(&b, &p.admin, &p.key, &p.independentPing, &p.currentAdmin, &p.principalValid); err != nil {
			rows.Close()
			return nil, false, err
		}
		if err = json.Unmarshal(b, &p.d); err != nil {
			rows.Close()
			return nil, false, err
		}
		list = append(list, p)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, false, err
	}
	if len(list) == 0 {
		return []core.DiagnosticCommand{}, false, nil
	}

	// Batch all endpoint authorization and shared-quota checks across active
	// sessions in one round trip instead of N*2 per-endpoint queries.
	sessionEndpointsAllowed := make([]bool, len(list))
	for i := range sessionEndpointsAllowed {
		sessionEndpointsAllowed[i] = true
	}
	var epIdxs []int32
	var epOwners, epAgents, epInstances []string
	var epAdmins, epCheckIperf3, epSkipPort []bool
	var epPorts []int32
	for i, p := range list {
		for _, ep := range diagnosticEndpoints(p.d.Request) {
			epIdxs = append(epIdxs, int32(i))
			epOwners = append(epOwners, p.d.OwnerID)
			epAdmins = append(epAdmins, p.currentAdmin)
			epAgents = append(epAgents, ep.AgentID)
			epInstances = append(epInstances, ep.InstanceID)
			checkIperf3 := p.d.Request.Parameters.Tool == "iperf3" && ep.InstanceID != ""
			epCheckIperf3 = append(epCheckIperf3, checkIperf3)
			epPorts = append(epPorts, int32(p.d.Request.Parameters.Port))
			epSkipPort = append(epSkipPort, ep.AgentID != p.d.Request.Node2.AgentID)
		}
	}
	if len(epIdxs) > 0 {
		epRows, err := ex.Query(ctx, agentDiagnosticEndpointsBatchSQL,
			epIdxs, epOwners, epAdmins, epAgents, epInstances, epCheckIperf3, epPorts, epSkipPort)
		if err != nil {
			return nil, false, err
		}
		for epRows.Next() {
			var idx int32
			var allowed bool
			if err = epRows.Scan(&idx, &allowed); err != nil {
				epRows.Close()
				return nil, false, err
			}
			if !allowed && int(idx) >= 0 && int(idx) < len(sessionEndpointsAllowed) {
				sessionEndpointsAllowed[idx] = false
			}
		}
		err = epRows.Err()
		epRows.Close()
		if err != nil {
			return nil, false, err
		}
	}

	tx, _ := ex.(pgx.Tx)
	result := []core.DiagnosticCommand{}
	anyMutated := false
	now := time.Now()
	for i, p := range list {
		d := p.d
		origState := d.State
		origClientDispatched := d.ClientDispatched
		origDispatchedCount := len(d.DispatchedHops)

		// A downgraded Agent must not start commands admitted to a separate
		// lane. End the affected run; later runs use the current features.
		if d.IndependentTopologyPing && !p.independentPing && slices.Contains(d.ReservedAgents, agentID) && d.State != "cleanup_pending" {
			d.State = "stopping"
		}
		if !p.principalValid || !sessionEndpointsAllowed[i] {
			d.State = "stopping"
		}
		if now.After(d.Deadline) {
			d.State = "cleanup_pending"
		}
		commands := diagnosticCommands(d)
		before := len(result)
		// A completed client immediately releases its dedicated server.
		clientDone := d.Results[d.ID+"-client"].Terminal()
		serverResult := d.Results[d.ID+"-server"]
		serverFailed := serverResult.State == "failed" || serverResult.State == "canceled" || serverResult.Terminal() && time.Since(serverResult.At) > 10*time.Second
		for _, c := range commands {
			if c.Source.AgentID != agentID {
				continue
			}
			r := d.Results[c.ID]
			if r.Terminal() && r.Cleaned {
				continue
			}
			if d.State == "stopping" || d.State == "cleanup_pending" || c.Role == "server" && clientDone || c.Role == "client" && d.Request.TargetMode != "ip" && serverFailed {
				c.Role = "stop"
			}
			if c.Role == "client" {
				d.ClientDispatched = true
			}
			if c.Role == "probe" && !slices.Contains(d.DispatchedHops, c.ID) {
				d.DispatchedHops = append(d.DispatchedHops, c.ID)
			}
			c.Source.UseNodeIP, c.Target.UseNodeIP = false, false
			if bind := diagnosticBindAddress(d, c.Source); bind != "" {
				c.Source.Address = bind
			}
			result = append(result, c)
		}
		if d.State == "preparing" && len(result) > before {
			d.State = "running"
		}
		diagnosticComplete(&d)
		sessionMutated := d.State != origState || d.ClientDispatched != origClientDispatched || len(d.DispatchedHops) != origDispatchedCount
		if sessionMutated {
			anyMutated = true
			if write && tx != nil {
				b, _ := json.Marshal(d)
				if err = syncDiagnosticOutcome(ctx, tx, d); err != nil {
					return nil, false, err
				}
				if _, err = tx.Exec(ctx, `UPDATE network_diagnostic_sessions SET document=$2,state=$3 WHERE id=$1 AND document IS DISTINCT FROM $2`, d.ID, b, d.State); err != nil {
					return nil, false, err
				}
			}
		}
	}
	return result, anyMutated, nil
}
func (s *Store) CompleteDiagnosticCommand(ctx context.Context, agentID string, r core.DiagnosticResult) error {
	return s.completeDiagnosticCommand(ctx, agentID, r, false)
}

func (s *Store) CompleteTopologyProbeReceipt(ctx context.Context, agentID string, r core.DiagnosticResult) error {
	if !r.Terminal() || !r.Cleaned || r.Sequence == 0 {
		return ErrInvalid
	}
	return s.completeDiagnosticCommand(ctx, agentID, r, true)
}

func (s *Store) completeDiagnosticCommand(ctx context.Context, agentID string, r core.DiagnosticResult, topologyReceipt bool) error {
	if (r.Stage != "" && r.Stage != "installing") || len(r.ID) > 100 || len(r.Output) > 512<<10 || len(r.Stderr) > core.MaxDiagnosticStderrBytes || len(r.Error) > 8192 || !slices.Contains([]string{"ready", "running", "succeeded", "failed", "canceled"}, r.State) {
		return ErrInvalid
	}
	parts := strings.Split(r.ID, "-")
	if len(parts) != 2 {
		return ErrInvalid
	}
	id := parts[0]
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var b []byte
	if err = tx.QueryRow(ctx, `SELECT document FROM network_diagnostic_sessions WHERE id=$1 FOR UPDATE`, id).Scan(&b); err != nil {
		return mapError(err)
	}
	var d core.DiagnosticSession
	if err = json.Unmarshal(b, &d); err != nil {
		return err
	}
	if slices.Contains(d.RevokedAgents, agentID) {
		return ErrForbidden
	}
	old, exists := d.Results[r.ID]
	commands := diagnosticCommands(d)
	// A multi-hop dispatch list excludes completed directions. Validate
	// retransmissions against the issued command, not today's runnable subset.
	dispatched := slices.Contains(d.DispatchedHops, r.ID)
	if dispatched {
		commands = plannedDiagnosticCommands(d)
	}
	valid := slices.ContainsFunc(commands, func(c core.DiagnosticCommand) bool {
		return c.ID == r.ID && c.Source.AgentID == agentID && (!topologyReceipt || c.TopologyPing && dispatched)
	})
	if !valid {
		return ErrForbidden
	}
	if slices.Contains([]string{"succeeded", "failed", "canceled"}, d.State) {
		return tx.Commit(ctx)
	}
	if exists {
		if old.Sequence > r.Sequence {
			// The Agent only evicts terminal, cleaned entries. A clean stop for
			// an unknown external process is not sufficient until both the
			// execution deadline and the last possible lease have elapsed.
			stopping := d.State == "stopping" || d.State == "cleanup_pending"
			expired := !d.Deadline.IsZero() && time.Now().After(d.Deadline.Add(core.DiagnosticCommandLease))
			if !stopping || (d.Request.Parameters.Tool != "ping" && !expired) ||
				r.Sequence != 0 || r.State != "canceled" || !r.Cleaned || len(r.Output) != 0 || r.Error != "" || r.Stderr != "" {
				return tx.Commit(ctx)
			}
			// This receipt attests cleanup only, not a new measurement.
			r = old
			r.Cleaned = true
			if !r.Terminal() {
				r.State, r.Stage = "canceled", ""
			}
		}
		if old.Terminal() && old.Cleaned {
			return tx.Commit(ctx)
		}
		if old.State == "ready" && r.State == "running" {
			return tx.Commit(ctx)
		}
		// JSONB may reorder keys in Output. A repeated sequenced snapshot
		// identifies the same progress even when its JSON bytes differ.
		if r.Sequence != 0 && old.Sequence == r.Sequence && old.State == r.State && old.Cleaned == r.Cleaned {
			return tx.Commit(ctx)
		}
		incoming := r
		incoming.At = old.At
		oldJSON, _ := json.Marshal(old)
		incomingJSON, _ := json.Marshal(incoming)
		if string(oldJSON) == string(incomingJSON) {
			return tx.Commit(ctx)
		}
		// A cleanup-only receipt ends the command but is not a replacement
		// for route observations already streamed by the Agent.
		if d.TopologyRoute != nil && len(old.Output) > 0 && (r.State == "canceled" || r.State == "failed") {
			hops, _, _, _, _ := parseNextTraceRouteOutput(d.Request, r.Output)
			if len(hops) == 0 {
				r.Output = old.Output
			}
		}
	}
	beforeSignals := effectiveDiagnosticAgentCommands(d)
	r.Stderr = core.DiagnosticText(r.Stderr)
	r.Error = core.DiagnosticText(r.Error)
	r.At = time.Now().UTC()
	d.Results[r.ID] = r
	diagnosticComplete(&d)
	afterSignals := effectiveDiagnosticAgentCommands(d)
	if err = syncDiagnosticOutcome(ctx, tx, d); err != nil {
		return err
	}
	b, _ = json.Marshal(d)
	// Non-terminal progress snapshots are superseded by the terminal receipt;
	// skip per-progress WAL fsync when standalone while keeping terminal and
	// readiness transitions synchronous.
	asyncProgress := ctx.Value(requestTransactionKey{}) == nil && r.State == "running" && !slices.Contains([]string{"succeeded", "failed", "canceled"}, d.State)
	if _, err = tx.Exec(ctx, `UPDATE network_diagnostic_sessions SET document=$2,state=$3 WHERE id=$1 AND (NOT $4 OR set_config('synchronous_commit','off',true) IS NOT NULL)`, id, b, d.State, asyncProgress); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	// A progress receipt is an answer to a poll, not a reason to poll
	// participants again. Only wake agents whose effective command list
	// actually changed (e.g. iperf3 client unlock, server stop, or next hop);
	// a completed session needs no wake-up at all.
	if (r.State == "ready" || r.Terminal()) && (r.State != old.State || r.Cleaned != old.Cleaned) && len(afterSignals) > 0 {
		agentsToSignal := make([]string, 0, len(afterSignals))
		for participant, cmds := range afterSignals {
			if len(cmds) > 0 && !slices.Equal(beforeSignals[participant], cmds) {
				agentsToSignal = append(agentsToSignal, participant)
			}
		}
		slices.Sort(agentsToSignal)
		for _, participant := range agentsToSignal {
			s.signalDiagnosticReadyAfterCommit(ctx, participant)
		}
	}
	s.captureProbeAnomalyAfterCommit(ctx, d)
	return nil
}

// A revoked Agent cannot acknowledge cleanup again. Keep its actual receipts
// and wait for every remaining executor before releasing the healthy nodes.
func (s *Store) retireAgentDiagnostics(ctx context.Context, tx pgx.Tx, agentID string) error {
	rows, err := tx.Query(ctx, `SELECT document FROM network_diagnostic_sessions
		WHERE (node1=$1 OR node2=$1 OR $1=ANY(node_ids)) AND state IN ('preparing','running','stopping','cleanup_pending')
		ORDER BY id FOR UPDATE`, agentID)
	if err != nil {
		return err
	}
	sessions, err := pgx.CollectRows(rows, pgx.RowTo[core.DiagnosticSession])
	if err != nil {
		return err
	}
	for _, d := range sessions {
		if !slices.Contains(d.RevokedAgents, agentID) {
			d.RevokedAgents = append(d.RevokedAgents, agentID)
		}
		d.State = "cleanup_pending"
		diagnosticComplete(&d)
		if err := syncDiagnosticOutcome(ctx, tx, d); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE network_diagnostic_sessions SET document=$2,state=$3 WHERE id=$1`, d.ID, d, d.State); err != nil {
			return err
		}
	}
	return nil
}

func syncDiagnosticOutcome(ctx context.Context, tx pgx.Tx, d core.DiagnosticSession) error {
	if !slices.Contains([]string{"succeeded", "failed", "canceled"}, d.State) {
		return nil
	}
	if d.TopologyRoute != nil {
		return syncDashboardProbeRouteSnapshotTx(ctx, tx, d)
	}
	if isTopologyProbe(d) {
		// Only a run already in progress at upgrade has a task to retire.
		// Its terminal time still governs the original retention link.
		if _, err := tx.Exec(ctx, `UPDATE tasks SET status=$2,finished_at=now()
			WHERE id=$1 AND legacy_topology_probe AND status='running'`, d.ID, d.State); err != nil {
			return err
		}
		return syncDashboardProbeSampleTx(ctx, tx, d)
	}
	// Keep manual task polling compact. Full results belong to the session.
	summary := map[string]core.DiagnosticResult{}
	for id, result := range d.Results {
		result.Output = nil
		result.Stderr = ""
		summary[id] = result
	}
	b, _ := json.Marshal(summary)
	failures := []string{}
	if len(d.RevokedAgents) > 0 {
		failures = append(failures, "参与节点已删除，保留已收到的执行与清理回执")
	}
	for _, r := range d.Results {
		if r.Error != "" {
			failures = append(failures, r.Error)
		}
	}
	if d.State == "failed" && len(failures) == 0 {
		failures = append(failures, "测量未完成；请查看分方向结果")
	}
	detail := strings.Join(failures, "\n")
	_, err := tx.Exec(ctx, `UPDATE tasks SET status=$2,finished_at=now(),output=$3,error=$4 WHERE id=$1 AND status='running'`, d.ID, d.State, string(b), detail)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO task_diagnostics(task_id,attempt,output,error,source) VALUES($1,1,$2,$3,'network-diagnostic') ON CONFLICT DO NOTHING`, d.ID, string(b), detail); err != nil {
		return err
	}
	return nil
}

func diagnosticTaskAccessClause(ctx context.Context, args *[]any) string {
	// A session ID is unique. A scalar lookup keeps PostgreSQL from hashing
	// the entire diagnostic archive to authorize one manual task.
	return `(SELECT ` + diagnosticSessionAccessClause(ctx, args) + ` FROM network_diagnostic_sessions ds
		WHERE ds.id=tasks.id AND (` + diagnosticIsTopologyProbe + `) IS NOT TRUE) IS TRUE`
}

func diagnosticSessionAccessClause(ctx context.Context, args *[]any) string {
	scope := scopeForConfig(ctx)
	if key, ok := ctx.Value(apiKeyAuthContextKey{}).(apiKeyAuth); ok && !core.HasPermission(key.Effective, core.PermissionTasksExecute) {
		return "false"
	}
	*args = append(*args, scope.OwnerID)
	owner := fmt.Sprintf("$%d", len(*args))
	clause := `ds.owner_id=` + owner + ` AND NOT EXISTS(SELECT 1 FROM panel_users du WHERE du.id=` + owner + ` AND (du.disabled OR (du.role<>'admin' AND NOT du.permissions @> '["tasks.execute","tasks.read","agents.read"]'::jsonb)))`
	for i, name := range []string{"node1", "node2"} {
		col := "ds." + name
		condition := `EXISTS(SELECT 1 FROM agents diag_agent WHERE diag_agent.id=` + col + ` AND diag_agent.revoked_at IS NULL` + agentAccessClause(ctx, "diag_agent.id", args) + `)`
		instance := fmt.Sprintf("COALESCE(ds.document #>> '{request,node%d,instance_id}','')", i+1)
		own := `EXISTS(SELECT 1 FROM agents diag_owner WHERE diag_owner.id=` + col + ` AND diag_owner.owner_id=` + owner + `)`
		if scope.Admin || strings.HasPrefix(scope.OwnerID, "token_") {
			own = "true"
		}
		condition += ` AND ((` + instance + `='' AND ` + own + `) OR EXISTS(SELECT 1 FROM agent_shares sh JOIN network_diagnostic_grants g ON g.share_id=sh.id WHERE sh.id=` + instance + ` AND sh.agent_id=` + col + ` AND sh.user_id=` + owner + ` AND sh.enabled AND sh.status='accepted' AND cardinality(sh.engines)>0 AND g.enabled))`
		if i == 1 {
			condition = `((ds.document #>> '{request,target_mode}'='ip' AND ds.node2='') OR (` + condition + `))`
		}
		clause += ` AND (` + condition + `)`
	}
	ownChain := `EXISTS(SELECT 1 FROM agents diag_owner WHERE diag_owner.id=(chain_ep->>'agent_id') AND diag_owner.owner_id=` + owner + `)`
	if scope.Admin || strings.HasPrefix(scope.OwnerID, "token_") {
		ownChain = "true"
	}
	clause += ` AND NOT EXISTS(SELECT 1 FROM jsonb_array_elements(COALESCE(ds.document#>'{request,nodes}','[]'::jsonb)) WITH ORDINALITY AS t(chain_ep, ord) WHERE COALESCE(ds.document #>> '{request,target_mode}','')<>'ip' AND NOT (EXISTS(SELECT 1 FROM agents diag_agent WHERE diag_agent.id=(chain_ep->>'agent_id') AND diag_agent.revoked_at IS NULL` + agentAccessClause(ctx, "diag_agent.id", args) + `) AND ((COALESCE(chain_ep->>'instance_id','')='' AND ` + ownChain + `) OR EXISTS(SELECT 1 FROM agent_shares sh JOIN network_diagnostic_grants g ON g.share_id=sh.id WHERE sh.id=(chain_ep->>'instance_id') AND sh.agent_id=(chain_ep->>'agent_id') AND sh.user_id=` + owner + ` AND sh.enabled AND sh.status='accepted' AND cardinality(sh.engines)>0 AND g.enabled))))`
	return clause
}

func diagnosticEndpoints(r core.DiagnosticRequest) []core.DiagnosticEndpoint {
	path := r.PathEndpoints()
	out := make([]core.DiagnosticEndpoint, 0, len(path))
	for i, ep := range path {
		if r.TargetMode == "ip" && i == len(path)-1 {
			continue
		}
		out = append(out, ep)
	}
	return out
}

func (s *Store) signalDiagnosticRequestParticipantsAfterCommit(ctx context.Context, r core.DiagnosticRequest) {
	for _, endpoint := range diagnosticEndpoints(r) {
		if endpoint.AgentID != "" {
			s.signalDiagnosticReadyAfterCommit(ctx, endpoint.AgentID)
		}
	}
}

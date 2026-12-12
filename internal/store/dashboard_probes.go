package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/netpolicy"
)

const (
	dashboardProbeMaxRetainedSamples = 45000
	dashboardProbeBusyRetryDelay     = 5 * time.Second
	dashboardProbeHopReuseWindow     = 30 * time.Second
)

func dashboardProbeDeadline(now time.Time, params core.DiagnosticParameters, hopCount int) time.Time {
	count := max(1, params.Count)
	perProbeMS := max(params.IntervalMS, params.TimeoutMS)
	// A middle node can emit two sequential directions. Allow each
	// direction enough time for the bounded confirmation pass.
	rounds := min(max(1, hopCount), 2)
	probes := count + core.TopologyPingConfirmationCount(count)
	span := time.Duration(probes*perProbeMS*rounds)*time.Millisecond + 30*time.Second
	return now.Add(max(span, 60*time.Second))
}

func pairEndpoints(pair core.DashboardProbePair) []core.DiagnosticEndpoint {
	if len(pair.Nodes) >= 2 {
		out := make([]core.DiagnosticEndpoint, len(pair.Nodes))
		copy(out, pair.Nodes)
		return out
	}
	return []core.DiagnosticEndpoint{pair.Node1, pair.Node2}
}

func endpointsEqual(a, b []core.DiagnosticEndpoint) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !sameProbeEndpointSetting(a[i], b[i]) {
			return false
		}
	}
	return true
}

type probeEndpointMeta struct {
	exists      bool
	name        string
	region      string
	ownerID     string
	online      bool
	granted     bool
	hasDiagFeat bool
	hasPing     bool
	pingError   string
	addresses   []string
	nodeIPs     []core.NodeIP
	metrics     core.HostMetrics
}

func loadProbeEndpointMeta(ctx context.Context, ex storeExecutor, agentID, instanceID string, now time.Time) (probeEndpointMeta, error) {
	if agentID == "" {
		return probeEndpointMeta{}, nil
	}
	var meta probeEndpointMeta
	var labelsJSON, featuresJSON, capsJSON, metricsJSON []byte
	var observed string
	var lastSeen time.Time
	var offlineThreshold int
	err := ex.QueryRow(ctx, `
		SELECT a.name, a.owner_id, a.labels, a.features, a.last_seen, `+strings.ReplaceAll(agentOfflineThresholdSQL, "agents.", "a.")+`, COALESCE(c.capabilities, '{}'::jsonb), COALESCE(ls.metrics,'{}'::jsonb), a.observed_public_ip
		FROM agents a
		LEFT JOIN agent_live_state ls ON ls.agent_id=a.id
		LEFT JOIN network_diagnostic_capabilities c ON c.agent_id = a.id
		WHERE a.id = $1 AND a.revoked_at IS NULL`, agentID).Scan(
		&meta.name, &meta.ownerID, &labelsJSON, &featuresJSON, &lastSeen, &offlineThreshold, &capsJSON, &metricsJSON, &observed,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return meta, nil
	}
	if err != nil {
		return meta, err
	}
	meta.exists = true
	meta.online = lastSeen.After(now.Add(-time.Duration(offlineThreshold) * time.Second))
	labels, metrics, err := probeNodeAddressData(labelsJSON, metricsJSON, observed)
	if err != nil {
		return meta, err
	}
	meta.metrics = metrics
	meta.nodeIPs = netpolicy.ResolveNodeIPs(metrics, labels)
	meta.region = strings.ToUpper(strings.TrimSpace(labels["region_code"]))
	var features []string
	if len(featuresJSON) > 0 {
		_ = json.Unmarshal(featuresJSON, &features)
	}
	meta.hasDiagFeat = slices.Contains(features, core.AgentFeatureNetworkDiagnostics)
	var caps core.DiagnosticCapabilities
	if len(capsJSON) > 0 {
		_ = json.Unmarshal(capsJSON, &caps)
	}
	meta.addresses = caps.Addresses
	if pingTool, ok := caps.Tools["ping"]; ok {
		if pingTool.Error == "" && (pingTool.Version != "" || pingTool.AutoInstall) {
			meta.hasPing = true
		} else {
			meta.pingError = pingTool.Error
		}
	}
	if accessErr := diagnosticEndpointAccess(ctx, ex, core.DiagnosticEndpoint{AgentID: agentID, InstanceID: instanceID}); accessErr == nil {
		meta.granted = true
	} else if !errors.Is(accessErr, ErrForbidden) && !errors.Is(accessErr, ErrNotFound) {
		return meta, accessErr
	}
	return meta, nil
}

func evaluateDashboardProbeAvailability(pair *core.DashboardProbePair, metas []probeEndpointMeta) {
	avail := core.DashboardProbeAvailability{
		Running: pair.ActiveState != "" && slices.Contains([]string{"preparing", "running", "stopping", "cleanup_pending"}, pair.ActiveState),
	}
	eps := pairEndpoints(*pair)
	chain := make([]core.DashboardProbeNodeStatus, len(eps))
	isMultiHop := len(eps) > 2

	var reason string
	for i := range eps {
		ep := &eps[i]
		if pair.TargetMode == "ip" && i == len(eps)-1 {
			ep.Name = ep.Address
			chain[i] = core.DashboardProbeNodeStatus{
				Name:    ep.Address,
				Address: ep.Address,
				Online:  true,
				Granted: true,
				Ping:    true,
			}
			continue
		}
		var m probeEndpointMeta
		if i < len(metas) {
			m = metas[i]
		}
		if m.exists && m.name != "" {
			ep.Name = m.name
		}
		address := currentProbeAddress(*ep, m.nodeIPs)
		pingReady := m.hasDiagFeat && m.hasPing
		chain[i] = core.DashboardProbeNodeStatus{
			AgentID:    ep.AgentID,
			InstanceID: ep.InstanceID,
			Name:       ep.Name,
			Region:     m.region,
			Address:    address,
			Online:     m.online,
			Granted:    m.granted,
			Ping:       pingReady,
		}
		if reason != "" {
			continue
		}
		hopLabel := fmt.Sprintf("第 %d 跳节点", i+1)
		if !isMultiHop {
			if i == 0 {
				hopLabel = "源节点"
			} else {
				hopLabel = "目标节点"
			}
		} else if ep.Name != "" {
			hopLabel = fmt.Sprintf("第 %d 跳 (%s)", i+1, ep.Name)
		}
		switch {
		case !m.exists:
			reason = hopLabel + "已删除或不可访问"
		case !m.granted:
			if ep.InstanceID != "" {
				reason = hopLabel + "共享实例未获网络诊断授权"
			} else {
				reason = "当前账号无权探测" + hopLabel
			}
		case !m.hasDiagFeat:
			reason = hopLabel + " Agent 需升级后支持网络诊断"
		case !m.online:
			reason = hopLabel + "当前离线"
		case !m.hasPing:
			if m.pingError != "" {
				reason = core.RedactDiagnostic(m.pingError)
			} else {
				reason = hopLabel + "缺少 ping 检测能力"
			}
		default:
			if pair.TargetMode == "ip" {
				if !slices.Contains(m.addresses, ep.Address) {
					reason = hopLabel + "探测地址已变更或未分配"
				}
			} else if err := validateTopologyAddress(*ep, m.addresses, m.nodeIPs, m.metrics, pair.Bidirectional || i < len(eps)-1); err != nil {
				reason = hopLabel + "：" + strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": ")
			} else if i > 0 && probeHopSharesAddress(eps[i-1], *ep, chain[i-1].Address, address) {
				reason = hopLabel + "：" + sharedProbeAddressReason
			}
		}
	}

	pair.Nodes = eps
	pair.Chain = chain
	if len(eps) > 0 {
		pair.Node1 = eps[0]
		if len(metas) > 0 && metas[0].exists {
			pair.Node1Name = metas[0].name
			pair.Node1Region = metas[0].region
			avail.Node1Online = metas[0].online
			avail.Node1Granted = metas[0].granted
			avail.Node1Ping = metas[0].hasDiagFeat && metas[0].hasPing
		}
	}
	if len(eps) > 1 {
		lastIdx := len(eps) - 1
		pair.Node2 = eps[lastIdx]
		if pair.TargetMode == "ip" {
			pair.Node2Name = eps[lastIdx].Address
			pair.Node2Region = ""
		} else if lastIdx < len(metas) && metas[lastIdx].exists {
			mLast := metas[lastIdx]
			pair.Node2Name = mLast.name
			pair.Node2Region = mLast.region
			avail.Node2Online = mLast.online
			avail.Node2Granted = mLast.granted
			avail.Node2Ping = mLast.hasDiagFeat && mLast.hasPing
		}
	}

	avail.Reason = reason
	avail.Ready = reason == ""
	pair.Availability = avail
}

func validateDashboardProbeEndpointWritableTx(ctx context.Context, ex storeExecutor, ep core.DiagnosticEndpoint, checkAddress, managed, needsBind bool) error {
	if err := diagnosticEndpointAccess(ctx, ex, ep); err != nil {
		return err
	}
	m, err := loadProbeEndpointMeta(ctx, ex, ep.AgentID, ep.InstanceID, time.Now())
	if err != nil {
		return err
	}
	if !m.hasDiagFeat {
		return fmt.Errorf("%w: 所选节点 Agent 需升级后支持网络诊断", ErrConflict)
	}
	if !checkAddress {
		return nil
	}
	if !managed {
		if !slices.Contains(m.addresses, ep.Address) {
			return fmt.Errorf("%w: 所选源地址未分配给该节点", ErrInvalid)
		}
		return nil
	}
	return validateTopologyAddress(ep, m.addresses, m.nodeIPs, m.metrics, needsBind)
}

// CreateDashboardProbePair creates a persistent dashboard A/B probe pair for the caller.
func (s *Store) CreateDashboardProbePair(ctx context.Context, req core.DashboardProbePairRequest) (core.DashboardProbePair, error) {
	if err := req.NormalizeAndValidate(); err != nil {
		return core.DashboardProbePair{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return core.DashboardProbePair{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockAgentUser(ctx, tx); err != nil {
		return core.DashboardProbePair{}, err
	}
	if err := requireTaskPermission(ctx, tx, core.ActionStatus, false); err != nil {
		return core.DashboardProbePair{}, err
	}
	ownerID := scopeForConfig(ctx).OwnerID
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 81083))`, ownerID); err != nil {
		return core.DashboardProbePair{}, err
	}
	var conflictID string
	if err := tx.QueryRow(ctx, `SELECT id FROM dashboard_probe_pairs WHERE owner_id=$1 AND group_name=$2 LIMIT 1`, ownerID, req.GroupName).Scan(&conflictID); err == nil {
		return core.DashboardProbePair{}, fmt.Errorf("%w: 监测分组“%s”已存在链路，每个分组仅允许配置一条链路", ErrConflict, req.GroupName)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return core.DashboardProbePair{}, err
	}
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM dashboard_probe_pairs WHERE owner_id=$1`, ownerID).Scan(&count); err != nil {
		return core.DashboardProbePair{}, err
	}
	if count >= core.DashboardProbeMaxPairsPerOwner {
		return core.DashboardProbePair{}, fmt.Errorf("%w: 每个账号最多配置 %d 个监测分组", ErrConflict, core.DashboardProbeMaxPairsPerOwner)
	}
	for i, ep := range req.Nodes {
		if req.TargetMode == "ip" && i == len(req.Nodes)-1 {
			continue
		}
		if err := validateDashboardProbeEndpointWritableTx(ctx, tx, ep, true, req.TargetMode != "ip", req.Bidirectional || i < len(req.Nodes)-1); err != nil {
			return core.DashboardProbePair{}, err
		}
	}
	id, err := core.NewID("dpb")
	if err != nil {
		return core.DashboardProbePair{}, err
	}
	paramsRaw, _ := json.Marshal(req.Parameters)
	nodesRaw, _ := json.Marshal(req.Nodes)
	now := time.Now().UTC()
	var nextRunAt *time.Time
	if req.AutoEnabled {
		next := now
		nextRunAt = &next
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO dashboard_probe_pairs(
			id, owner_id, name, group_name, target_mode,
			node1_agent_id, node1_instance_id, node1_address,
			node2_agent_id, node2_instance_id, node2_address,
			nodes, bidirectional, parameters, auto_enabled, auto_interval_seconds,
			last_session_id, next_run_at, revision, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,'',$17,1,$18,$18)`,
		id, ownerID, req.Name, req.GroupName, req.TargetMode,
		req.Node1.AgentID, req.Node1.InstanceID, req.Node1.Address,
		req.Node2.AgentID, req.Node2.InstanceID, req.Node2.Address,
		nodesRaw, req.Bidirectional, paramsRaw, req.AutoEnabled, req.AutoIntervalSeconds,
		nextRunAt, now,
	); err != nil {
		return core.DashboardProbePair{}, mapError(err)
	}
	if err := recordAPIKeyWork(ctx, tx, "dashboard-probe", id); err != nil {
		return core.DashboardProbePair{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return core.DashboardProbePair{}, err
	}
	return s.GetDashboardProbePair(ctx, id)
}

// UpdateDashboardProbePair updates an existing probe pair/chain with optimistic concurrency.
func (s *Store) UpdateDashboardProbePair(ctx context.Context, id string, req core.DashboardProbePairRequest) (core.DashboardProbePair, error) {
	if err := req.NormalizeAndValidate(); err != nil {
		return core.DashboardProbePair{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return core.DashboardProbePair{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockAgentUser(ctx, tx); err != nil {
		return core.DashboardProbePair{}, err
	}
	if err := requireTaskPermission(ctx, tx, core.ActionStatus, false); err != nil {
		return core.DashboardProbePair{}, err
	}
	ownerID := scopeForConfig(ctx).OwnerID
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 81083))`, ownerID); err != nil {
		return core.DashboardProbePair{}, err
	}
	var curRevision int64
	var curGroupName, curTargetMode, curN1ID, curN1Inst, curN1Addr, curN2ID, curN2Inst, curN2Addr, curLastSessionID string
	var curNodesJSON []byte
	var curBidirectional, curAutoEnabled bool
	var curLastRunAt, curNextRunAt *time.Time
	err = tx.QueryRow(ctx, `
		SELECT revision, group_name, target_mode, node1_agent_id, node1_instance_id, node1_address,
		       node2_agent_id, node2_instance_id, node2_address, nodes, bidirectional, auto_enabled, last_session_id, last_run_at, next_run_at
		FROM dashboard_probe_pairs
		WHERE id=$1 AND owner_id=$2
		FOR UPDATE`, id, ownerID).Scan(
		&curRevision, &curGroupName, &curTargetMode, &curN1ID, &curN1Inst, &curN1Addr,
		&curN2ID, &curN2Inst, &curN2Addr, &curNodesJSON, &curBidirectional, &curAutoEnabled, &curLastSessionID, &curLastRunAt, &curNextRunAt,
	)
	if err != nil {
		return core.DashboardProbePair{}, mapError(err)
	}
	if req.Revision <= 0 || req.Revision != curRevision {
		return core.DashboardProbePair{}, fmt.Errorf("%w: 探测配置已更新，请刷新后重试", ErrConflict)
	}
	if req.GroupName != curGroupName {
		var conflictID string
		if err := tx.QueryRow(ctx, `SELECT id FROM dashboard_probe_pairs WHERE owner_id=$1 AND group_name=$2 AND id<>$3 LIMIT 1`, ownerID, req.GroupName, id).Scan(&conflictID); err == nil {
			return core.DashboardProbePair{}, fmt.Errorf("%w: 监测分组“%s”已存在链路，每个分组仅允许配置一条链路", ErrConflict, req.GroupName)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return core.DashboardProbePair{}, err
		}
	}
	var curNodes []core.DiagnosticEndpoint
	if len(curNodesJSON) > 0 {
		_ = json.Unmarshal(curNodesJSON, &curNodes)
	}
	if len(curNodes) < 2 {
		curNodes = []core.DiagnosticEndpoint{
			{AgentID: curN1ID, InstanceID: curN1Inst, Address: curN1Addr},
			{AgentID: curN2ID, InstanceID: curN2Inst, Address: curN2Addr},
		}
	}
	curByKey := map[string]core.DiagnosticEndpoint{}
	for _, ep := range curNodes {
		if ep.AgentID != "" {
			curByKey[ep.AgentID+"\x00"+ep.InstanceID] = ep
		}
	}
	nodesChanged := req.TargetMode != curTargetMode || !endpointsEqual(curNodes, req.Nodes)
	for i, ep := range req.Nodes {
		if req.TargetMode == "ip" && i == len(req.Nodes)-1 {
			continue
		}
		prev, existed := curByKey[ep.AgentID+"\x00"+ep.InstanceID]
		epChanged := !existed || !sameProbeEndpointSetting(prev, ep)
		if req.AutoEnabled || epChanged {
			if err := validateDashboardProbeEndpointWritableTx(ctx, tx, ep, epChanged || req.AutoEnabled, req.TargetMode != "ip", req.Bidirectional || i < len(req.Nodes)-1); err != nil {
				return core.DashboardProbePair{}, err
			}
		} else if err := diagnosticEndpointAccess(ctx, tx, ep); err != nil {
			return core.DashboardProbePair{}, err
		}
	}

	now := time.Now().UTC()
	nextRunAt := curNextRunAt
	if !req.AutoEnabled {
		nextRunAt = nil
	} else if !curAutoEnabled || nodesChanged {
		next := now
		nextRunAt = &next
	} else if curLastRunAt != nil {
		next := curLastRunAt.Add(time.Duration(req.AutoIntervalSeconds) * time.Second)
		if next.Before(now) {
			next = now
		}
		nextRunAt = &next
	} else if nextRunAt == nil {
		next := now
		nextRunAt = &next
	}
	topologyChanged := nodesChanged || req.Bidirectional != curBidirectional
	nextLastSessionID := curLastSessionID
	var stopOldReq *core.DiagnosticRequest
	if topologyChanged && curLastSessionID != "" {
		var oldDoc []byte
		var oldState string
		if err := tx.QueryRow(ctx, `SELECT document, state FROM network_diagnostic_sessions WHERE id=$1 AND owner_id=$2 FOR UPDATE`, curLastSessionID, ownerID).Scan(&oldDoc, &oldState); err == nil {
			if oldState == "preparing" || oldState == "running" {
				var oldSess core.DiagnosticSession
				if json.Unmarshal(oldDoc, &oldSess) == nil {
					stopOldReq = &oldSess.Request
				}
				if _, err := tx.Exec(ctx, `
					UPDATE network_diagnostic_sessions
					SET state='stopping', document=jsonb_set(document,'{state}','"stopping"')
					WHERE id=$1 AND owner_id=$2 AND state IN ('preparing','running')`,
					curLastSessionID, ownerID,
				); err != nil {
					return core.DashboardProbePair{}, err
				}
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return core.DashboardProbePair{}, err
		}
		nextLastSessionID = ""
	}
	paramsRaw, _ := json.Marshal(req.Parameters)
	nodesRaw, _ := json.Marshal(req.Nodes)
	if _, err := tx.Exec(ctx, `
		UPDATE dashboard_probe_pairs
		SET name=$3, group_name=$4, target_mode=$5,
		    node1_agent_id=$6, node1_instance_id=$7, node1_address=$8,
		    node2_agent_id=$9, node2_instance_id=$10, node2_address=$11,
		    nodes=$12, bidirectional=$13, parameters=$14, auto_enabled=$15, auto_interval_seconds=$16,
		    last_session_id=$17, next_run_at=$18, revision=revision+1, updated_at=$19
		WHERE id=$1 AND owner_id=$2`,
		id, ownerID, req.Name, req.GroupName, req.TargetMode,
		req.Node1.AgentID, req.Node1.InstanceID, req.Node1.Address,
		req.Node2.AgentID, req.Node2.InstanceID, req.Node2.Address,
		nodesRaw, req.Bidirectional, paramsRaw, req.AutoEnabled, req.AutoIntervalSeconds,
		nextLastSessionID, nextRunAt, now,
	); err != nil {
		return core.DashboardProbePair{}, mapError(err)
	}
	if err := recordAPIKeyWork(ctx, tx, "dashboard-probe", id); err != nil {
		return core.DashboardProbePair{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return core.DashboardProbePair{}, err
	}
	if stopOldReq != nil {
		s.signalDiagnosticRequestParticipantsAfterCommit(ctx, *stopOldReq)
	}
	return s.GetDashboardProbePair(ctx, id)
}

// DeleteDashboardProbePair deletes an owner's probe pair and requests stop if active.
func (s *Store) DeleteDashboardProbePair(ctx context.Context, id string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockAgentUser(ctx, tx); err != nil {
		return err
	}
	if err := requireTaskPermission(ctx, tx, core.ActionStatus, false); err != nil {
		return err
	}
	ownerID := scopeForConfig(ctx).OwnerID
	var lastSessionID string
	if err := tx.QueryRow(ctx, `SELECT last_session_id FROM dashboard_probe_pairs WHERE id=$1 AND owner_id=$2 FOR UPDATE`, id, ownerID).Scan(&lastSessionID); err != nil {
		return mapError(err)
	}
	var stopOldReq *core.DiagnosticRequest
	if lastSessionID != "" {
		var oldDoc []byte
		var oldState string
		if err := tx.QueryRow(ctx, `SELECT document, state FROM network_diagnostic_sessions WHERE id=$1 AND owner_id=$2 FOR UPDATE`, lastSessionID, ownerID).Scan(&oldDoc, &oldState); err == nil {
			if oldState == "preparing" || oldState == "running" {
				var oldSess core.DiagnosticSession
				if json.Unmarshal(oldDoc, &oldSess) == nil {
					stopOldReq = &oldSess.Request
				}
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE network_diagnostic_sessions
			SET state='stopping', document=jsonb_set(document,'{state}','"stopping"')
			WHERE id=$1 AND owner_id=$2 AND state IN ('preparing','running')`,
			lastSessionID, ownerID,
		); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM api_key_work WHERE kind='dashboard-probe' AND work_id=$1`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM dashboard_probe_pairs WHERE id=$1 AND owner_id=$2`, id, ownerID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if stopOldReq != nil {
		s.signalDiagnosticRequestParticipantsAfterCommit(ctx, *stopOldReq)
	}
	return nil
}

// RunDashboardProbePair starts one manual probe run for the configured A/B pair.
func (s *Store) RunDashboardProbePair(ctx context.Context, id string) (core.DashboardProbePair, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return core.DashboardProbePair{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockAgentUser(ctx, tx); err != nil {
		return core.DashboardProbePair{}, err
	}
	if err := requireTaskPermission(ctx, tx, core.ActionStatus, false); err != nil {
		return core.DashboardProbePair{}, err
	}
	pair, err := scanDashboardProbePairTx(ctx, tx, id, scopeForConfig(ctx).OwnerID, " FOR NO KEY UPDATE")
	if err != nil {
		return core.DashboardProbePair{}, err
	}
	if pair.LastSessionID != "" {
		var active bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM network_diagnostic_sessions WHERE id=$1 AND state IN ('preparing','running','stopping','cleanup_pending'))`, pair.LastSessionID).Scan(&active); err != nil {
			return core.DashboardProbePair{}, err
		}
		if active {
			return core.DashboardProbePair{}, fmt.Errorf("%w: 该探测对已有正在进行的测量", ErrConflict)
		}
	}
	requestID, err := core.NewID(topologyProbeRequestPrefix)
	if err != nil {
		return core.DashboardProbePair{}, err
	}
	now := time.Now().UTC()
	eps := pairEndpoints(pair)
	diagReq := core.DiagnosticRequest{
		RequestID:     requestID,
		TargetMode:    pair.TargetMode,
		Node1:         eps[0],
		Node2:         eps[len(eps)-1],
		Nodes:         eps,
		Bidirectional: pair.Bidirectional,
		Parameters:    pair.Parameters,
	}
	session, err := createDiagnosticTx(ctx, tx, diagReq, now, dashboardProbeDeadline(now, pair.Parameters, max(1, len(eps)-1)), pair.ID)
	if err != nil {
		return core.DashboardProbePair{}, err
	}
	var nextRunAt *time.Time
	if pair.AutoEnabled {
		next := now.Add(time.Duration(pair.AutoIntervalSeconds) * time.Second)
		nextRunAt = &next
	}
	if err := attachDashboardProbeSession(ctx, tx, pair.ID, session, nextRunAt); err != nil {
		return core.DashboardProbePair{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return core.DashboardProbePair{}, err
	}
	s.signalDiagnosticRequestParticipantsAfterCommit(ctx, session.Request)
	return s.GetDashboardProbePair(ctx, id)
}

// StopDashboardProbePair cancels the in-flight probe session belonging to a pair.
func (s *Store) StopDashboardProbePair(ctx context.Context, id string) (core.DashboardProbePair, error) {
	if err := requireTaskPermission(ctx, s.pool, core.ActionStatus, false); err != nil {
		return core.DashboardProbePair{}, err
	}
	ownerID := scopeForConfig(ctx).OwnerID
	var lastSessionID string
	if err := s.pool.QueryRow(ctx, `SELECT last_session_id FROM dashboard_probe_pairs WHERE id=$1 AND owner_id=$2`, id, ownerID).Scan(&lastSessionID); err != nil {
		return core.DashboardProbePair{}, mapError(err)
	}
	if lastSessionID != "" {
		if err := s.StopDiagnostic(ctx, lastSessionID); err != nil && !errors.Is(err, ErrNotFound) {
			return core.DashboardProbePair{}, err
		}
	}
	return s.GetDashboardProbePair(ctx, id)
}

// GetDashboardProbePair returns a single caller-owned probe pair with samples and readiness.
func (s *Store) GetDashboardProbePair(ctx context.Context, id string) (core.DashboardProbePair, error) {
	pairs, err := s.listDashboardProbePairs(ctx, id)
	if err != nil {
		return core.DashboardProbePair{}, err
	}
	if len(pairs) == 0 {
		return core.DashboardProbePair{}, ErrNotFound
	}
	return pairs[0], nil
}

// ListDashboardProbePairs lists all caller-owned A/B probe pairs with recent samples and availability.
func (s *Store) ListDashboardProbePairs(ctx context.Context) ([]core.DashboardProbePair, error) {
	return s.listDashboardProbePairs(ctx, "")
}

func scanDashboardProbePairTx(ctx context.Context, q storeExecutor, id, ownerID, lockClause string) (core.DashboardProbePair, error) {
	var pair core.DashboardProbePair
	var paramsJSON, nodesJSON []byte
	err := q.QueryRow(ctx, `
		SELECT id, name, group_name, target_mode,
		       node1_agent_id, node1_instance_id, node1_address,
		       node2_agent_id, node2_instance_id, node2_address,
		       nodes, bidirectional, parameters, auto_enabled, auto_interval_seconds,
		       last_session_id, last_run_at, next_run_at, revision, created_at, updated_at
		FROM dashboard_probe_pairs
		WHERE id=$1 AND owner_id=$2`+lockClause, id, ownerID).Scan(
		&pair.ID, &pair.Name, &pair.GroupName, &pair.TargetMode,
		&pair.Node1.AgentID, &pair.Node1.InstanceID, &pair.Node1.Address,
		&pair.Node2.AgentID, &pair.Node2.InstanceID, &pair.Node2.Address,
		&nodesJSON, &pair.Bidirectional, &paramsJSON, &pair.AutoEnabled, &pair.AutoIntervalSeconds,
		&pair.LastSessionID, &pair.LastRunAt, &pair.NextRunAt, &pair.Revision, &pair.CreatedAt, &pair.UpdatedAt,
	)
	if err != nil {
		return core.DashboardProbePair{}, mapError(err)
	}
	if len(paramsJSON) > 0 {
		_ = json.Unmarshal(paramsJSON, &pair.Parameters)
	}
	if len(nodesJSON) > 0 {
		_ = json.Unmarshal(nodesJSON, &pair.Nodes)
	}
	pair.Nodes = pairEndpoints(pair)
	return pair, nil
}

func (s *Store) listDashboardProbePairs(ctx context.Context, filterID string) ([]core.DashboardProbePair, error) {
	ownerID := scopeForConfig(ctx).OwnerID
	rows, err := s.pool.Query(ctx, `
		SELECT p.id, p.name, p.group_name, p.target_mode,
		       p.node1_agent_id, p.node1_instance_id, p.node1_address,
		       p.node2_agent_id, p.node2_instance_id, p.node2_address,
		       p.nodes, p.bidirectional, p.parameters, p.auto_enabled, p.auto_interval_seconds,
		       p.last_session_id, COALESCE(ds.state, ''), p.last_run_at, p.next_run_at,
		       p.revision, p.created_at, p.updated_at
		FROM dashboard_probe_pairs p
		LEFT JOIN network_diagnostic_sessions ds ON ds.id = p.last_session_id
		WHERE p.owner_id = $1 AND ($2 = '' OR p.id = $2)
		ORDER BY p.created_at ASC, p.id ASC`, ownerID, filterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	pairs := []core.DashboardProbePair{}
	pairIDs := []string{}
	for rows.Next() {
		var pair core.DashboardProbePair
		var paramsJSON, nodesJSON []byte
		if err := rows.Scan(
			&pair.ID, &pair.Name, &pair.GroupName, &pair.TargetMode,
			&pair.Node1.AgentID, &pair.Node1.InstanceID, &pair.Node1.Address,
			&pair.Node2.AgentID, &pair.Node2.InstanceID, &pair.Node2.Address,
			&nodesJSON, &pair.Bidirectional, &paramsJSON, &pair.AutoEnabled, &pair.AutoIntervalSeconds,
			&pair.LastSessionID, &pair.ActiveState, &pair.LastRunAt, &pair.NextRunAt,
			&pair.Revision, &pair.CreatedAt, &pair.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if len(paramsJSON) > 0 {
			_ = json.Unmarshal(paramsJSON, &pair.Parameters)
		}
		if len(nodesJSON) > 0 {
			_ = json.Unmarshal(nodesJSON, &pair.Nodes)
		}
		pair.Nodes = pairEndpoints(pair)
		pairs = append(pairs, pair)
		pairIDs = append(pairIDs, pair.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(pairs) == 0 {
		return pairs, nil
	}

	sampleRows, err := s.pool.Query(ctx, `
		SELECT pair_id, id, session_id, state, forward, reverse, hops, error, sampled_at
		FROM unnest($1::text[]) AS pairs(pid)
		CROSS JOIN LATERAL (
			SELECT pair_id, id, session_id, state, forward, reverse, hops, error, sampled_at
			FROM dashboard_probe_samples
			WHERE pair_id = pairs.pid
			ORDER BY sampled_at DESC, id DESC
			LIMIT $2
		) recent
		ORDER BY sampled_at ASC, id ASC`, pairIDs, core.DashboardProbeHistoryLimit)
	if err != nil {
		return nil, err
	}
	defer sampleRows.Close()

	samplesByPair := map[string][]core.DashboardProbeSample{}
	for sampleRows.Next() {
		var pairID string
		var sample core.DashboardProbeSample
		var fwdRaw, revRaw, hopsRaw []byte
		if err := sampleRows.Scan(&pairID, &sample.ID, &sample.SessionID, &sample.State, &fwdRaw, &revRaw, &hopsRaw, &sample.Error, &sample.SampledAt); err != nil {
			return nil, err
		}
		if len(fwdRaw) > 0 && string(fwdRaw) != "null" {
			var dir core.DashboardProbeDirectionMetrics
			if json.Unmarshal(fwdRaw, &dir) == nil {
				sample.Forward = &dir
			}
		}
		if len(revRaw) > 0 && string(revRaw) != "null" {
			var dir core.DashboardProbeDirectionMetrics
			if json.Unmarshal(revRaw, &dir) == nil {
				sample.Reverse = &dir
			}
		}
		if len(hopsRaw) > 0 && string(hopsRaw) != "null" {
			var hops []core.DashboardProbeHopMetrics
			if json.Unmarshal(hopsRaw, &hops) == nil {
				sample.Hops = hops
			}
		}
		sample.NormalizeOutcomes()
		samplesByPair[pairID] = append(samplesByPair[pairID], sample)
	}
	if err := sampleRows.Err(); err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	metaCache := map[string]probeEndpointMeta{}
	getMeta := func(agentID, instanceID string) (probeEndpointMeta, error) {
		if agentID == "" {
			return probeEndpointMeta{}, nil
		}
		key := agentID + "\x00" + instanceID
		if cached, ok := metaCache[key]; ok {
			return cached, nil
		}
		meta, metaErr := loadProbeEndpointMeta(ctx, s.pool, agentID, instanceID, now)
		if metaErr != nil {
			return meta, metaErr
		}
		metaCache[key] = meta
		return meta, nil
	}

	for index := range pairs {
		p := &pairs[index]
		if list := samplesByPair[p.ID]; len(list) > 0 {
			p.History = list
			latest := list[len(list)-1]
			p.Latest = &latest
			// A terminal receipt can commit between the pair and sample reads.
			if latest.SessionID == p.LastSessionID {
				p.ActiveState = latest.State
			}
		}
		eps := pairEndpoints(*p)
		metas := make([]probeEndpointMeta, len(eps))
		for i, ep := range eps {
			if p.TargetMode == "ip" && i == len(eps)-1 {
				continue
			}
			m, err := getMeta(ep.AgentID, ep.InstanceID)
			if err != nil {
				return nil, err
			}
			metas[i] = m
		}
		evaluateDashboardProbeAvailability(p, metas)
	}
	return pairs, nil
}

func extractPingDirectionMetrics(res core.DiagnosticResult, ok bool, sessionState string, count int) *core.DashboardProbeDirectionMetrics {
	out := &core.DashboardProbeDirectionMetrics{
		State:   res.State,
		Outcome: core.DashboardProbeInconclusive,
		Error:   core.RedactDiagnostic(strings.TrimSpace(res.Error)),
	}
	if out.State == "" {
		out.State = sessionState
	}
	if !ok || len(res.Output) == 0 {
		return out
	}
	var parsed struct {
		Sent         int      `json:"sent"`
		Received     *int     `json:"received"`
		Unreachable  int      `json:"unreachable"`
		VerifiedLoss bool     `json:"verified_loss"`
		MinMS        *float64 `json:"min_ms"`
		AvgMS        *float64 `json:"avg_ms"`
		MaxMS        *float64 `json:"max_ms"`
		StdevMS      *float64 `json:"stdev_ms"`
	}
	if json.Unmarshal(res.Output, &parsed) != nil || parsed.Sent <= 0 || parsed.Received == nil ||
		*parsed.Received < 0 || *parsed.Received > parsed.Sent || parsed.Unreachable < 0 || parsed.Unreachable > parsed.Sent-*parsed.Received {
		return out
	}
	out.Sent, out.Received = parsed.Sent, *parsed.Received
	// A loss check can extend a completed round only after at least one miss.
	confirmedRound := out.Sent == count+core.TopologyPingConfirmationCount(count) && out.Received < out.Sent
	if (out.Sent != count && !confirmedRound) || (parsed.VerifiedLoss && out.Received != 0) {
		return out
	}
	complete := res.State == "succeeded" && out.Error == ""
	icmpUnreachable := res.State == "failed" && res.Error == core.DiagnosticPingUnreachableError &&
		parsed.Unreachable > 0
	if out.Received == 0 && parsed.VerifiedLoss && confirmedRound &&
		(complete || icmpUnreachable) {
		out.Outcome, out.LossPercent = core.DashboardProbeUnreachable, 100
	} else if out.Received == 0 && (complete || icmpUnreachable) {
		out.Error = "探测未收响应，尚未完成复核"
	} else if out.Received > 0 && res.State == "succeeded" {
		// Successful older Agents can attach advisory text. A recorded echo
		// reply is positive evidence; proving loss still requires a clean run.
		out.Outcome, out.Reached = core.DashboardProbeReachable, true
		out.LossPercent = 100 * float64(out.Sent-out.Received) / float64(out.Sent)
		if parsed.AvgMS != nil && *parsed.AvgMS >= 0 {
			out.AvgMS = parsed.AvgMS
			if parsed.MinMS != nil && *parsed.MinMS >= 0 && *parsed.MinMS <= *parsed.AvgMS {
				out.MinMS = parsed.MinMS
			}
			if parsed.MaxMS != nil && *parsed.MaxMS >= *parsed.AvgMS {
				out.MaxMS = parsed.MaxMS
			}
			if parsed.StdevMS != nil && *parsed.StdevMS >= 0 {
				out.StdevMS = parsed.StdevMS
			}
		}
	}
	return out
}

func aggregateChainDirectionMetrics(dirs []*core.DashboardProbeDirectionMetrics, path []core.DiagnosticEndpoint, reverseOrder bool, sessionState string) *core.DashboardProbeDirectionMetrics {
	if len(dirs) == 0 {
		return nil
	}
	outcome := core.DashboardProbeReachable
	allHaveAvg := true
	allHaveMinMax := true
	var minSum, avgSum, maxSum, stdevSqSum float64
	allHaveStdev := true
	survival := 1.0
	var totalSent, totalRecv int
	state := "succeeded"
	var errs []string

	stepCount := len(dirs)
	for step := 0; step < stepCount; step++ {
		idx := step
		if reverseOrder {
			idx = stepCount - 1 - step
		}
		d := dirs[idx]
		fromEp, toEp := path[idx], path[idx+1]
		if reverseOrder {
			fromEp, toEp = path[idx+1], path[idx]
		}
		fromLabel := fromEp.Name
		if fromLabel == "" {
			fromLabel = fromEp.AgentID
		}
		toLabel := toEp.Name
		if toLabel == "" {
			toLabel = toEp.AgentID
			if toLabel == "" {
				toLabel = toEp.Address
			}
		}
		if d == nil {
			d = &core.DashboardProbeDirectionMetrics{State: sessionState}
		}
		totalSent += d.Sent
		totalRecv += d.Received
		if d.State == "failed" {
			state = "failed"
		} else if d.State == "canceled" && state != "failed" {
			state = "canceled"
		} else if d.State != "succeeded" && state == "succeeded" {
			state = d.State
		}
		switch d.MeasurementOutcome() {
		case core.DashboardProbeUnreachable:
			outcome = core.DashboardProbeUnreachable
			survival = 0
		case core.DashboardProbeInconclusive:
			if outcome != core.DashboardProbeUnreachable {
				outcome = core.DashboardProbeInconclusive
			}
		case core.DashboardProbeReachable:
			loss := math.Max(0, math.Min(100, d.LossPercent))
			survival *= (1.0 - loss/100.0)
		}
		if d.AvgMS != nil {
			avgSum += *d.AvgMS
		} else {
			allHaveAvg = false
		}
		if d.MinMS != nil && d.MaxMS != nil {
			minSum += *d.MinMS
			maxSum += *d.MaxMS
		} else {
			allHaveMinMax = false
		}
		if d.StdevMS != nil {
			stdevSqSum += (*d.StdevMS) * (*d.StdevMS)
		} else {
			allHaveStdev = false
		}
		if d.Error != "" {
			errs = append(errs, fmt.Sprintf("[%s→%s] %s", fromLabel, toLabel, d.Error))
		}
	}
	if state == "" {
		state = sessionState
	}
	var combinedLoss float64
	if outcome == core.DashboardProbeUnreachable {
		combinedLoss = 100
	} else if outcome == core.DashboardProbeReachable {
		// Rounding must not turn weak, positive evidence into a total outage.
		combinedLoss = min(99.99, math.Round((1-survival)*10000)/100)
	}
	allReached := outcome == core.DashboardProbeReachable
	out := &core.DashboardProbeDirectionMetrics{
		State:       state,
		Outcome:     outcome,
		Sent:        totalSent,
		Received:    totalRecv,
		LossPercent: combinedLoss,
		Reached:     allReached,
		Error:       strings.Join(errs, "; "),
	}
	if allReached && allHaveAvg {
		v := math.Round(avgSum*100) / 100
		out.AvgMS = &v
	}
	if allReached && allHaveMinMax {
		vMin := math.Round(minSum*100) / 100
		vMax := math.Round(maxSum*100) / 100
		out.MinMS = &vMin
		out.MaxMS = &vMax
	}
	if allReached && allHaveStdev {
		vStd := math.Round(math.Sqrt(stdevSqSum)*100) / 100
		out.StdevMS = &vStd
	}
	return out
}

// syncDashboardProbeSampleTx persists a compact latency/loss sample whenever a
// network diagnostic session referenced by any dashboard probe pair finishes.
func syncDashboardProbeSampleTx(ctx context.Context, tx pgx.Tx, d core.DiagnosticSession) error {
	if !slices.Contains([]string{"succeeded", "failed", "canceled"}, d.State) {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT id FROM dashboard_probe_pairs WHERE last_session_id=$1`, d.ID)
	if err != nil {
		return err
	}
	pairIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(pairIDs) == 0 {
		return nil
	}

	path := d.Request.PathEndpoints()
	var forward, reverse *core.DashboardProbeDirectionMetrics
	var hops []core.DashboardProbeHopMetrics
	var errs []string

	if len(path) >= 3 && d.Request.TargetMode != "ip" {
		hopCount := len(path) - 1
		hops = make([]core.DashboardProbeHopMetrics, 0, hopCount)
		fwdDirs := make([]*core.DashboardProbeDirectionMetrics, 0, hopCount)
		revDirs := make([]*core.DashboardProbeDirectionMetrics, 0, hopCount)
		for i := 0; i < hopCount; i++ {
			fRes, fOK := d.Results[fmt.Sprintf("%s-f%d", d.ID, i)]
			fwd := extractPingDirectionMetrics(fRes, fOK, d.State, d.Request.Parameters.Count)
			var rev *core.DashboardProbeDirectionMetrics
			if d.Request.Bidirectional && path[i+1].AgentID != "" {
				rRes, rOK := d.Results[fmt.Sprintf("%s-r%d", d.ID, i)]
				rev = extractPingDirectionMetrics(rRes, rOK, d.State, d.Request.Parameters.Count)
				revDirs = append(revDirs, rev)
			}
			fwdDirs = append(fwdDirs, fwd)
			toID := path[i+1].AgentID
			if toID == "" {
				toID = path[i+1].Address
			}
			hops = append(hops, core.DashboardProbeHopMetrics{
				HopIndex: i,
				From:     path[i].AgentID,
				To:       toID,
				Forward:  fwd,
				Reverse:  rev,
			})
		}
		forward = aggregateChainDirectionMetrics(fwdDirs, path, false, d.State)
		if d.Request.Bidirectional && len(revDirs) == hopCount {
			reverse = aggregateChainDirectionMetrics(revDirs, path, true, d.State)
		}
	} else {
		fwdRes, fwdOK := d.Results[d.ID+"-forward"]
		if !fwdOK {
			fwdRes, fwdOK = d.Results[d.ID]
		}
		forward = extractPingDirectionMetrics(fwdRes, fwdOK, d.State, d.Request.Parameters.Count)
		if d.Request.Bidirectional {
			revRes, revOK := d.Results[d.ID+"-reverse"]
			reverse = extractPingDirectionMetrics(revRes, revOK, d.State, d.Request.Parameters.Count)
		}
		toID := path[len(path)-1].AgentID
		if toID == "" {
			toID = path[len(path)-1].Address
		}
		hops = []core.DashboardProbeHopMetrics{{
			HopIndex: 0,
			From:     path[0].AgentID,
			To:       toID,
			Forward:  forward,
			Reverse:  reverse,
		}}
	}

	if forward != nil && forward.Error != "" {
		errs = append(errs, forward.Error)
	}
	if reverse != nil && reverse.Error != "" {
		errs = append(errs, reverse.Error)
	}
	errSummary := strings.Join(errs, "; ")
	fwdRaw, _ := json.Marshal(forward)
	revRaw, _ := json.Marshal(reverse)
	hopsRaw, _ := json.Marshal(hops)
	sampledAt := time.Now().UTC()
	for _, pairID := range pairIDs {
		sampleID, err := core.NewID("dps")
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dashboard_probe_samples(id, pair_id, session_id, state, forward, reverse, hops, error, sampled_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
			ON CONFLICT (pair_id, session_id) DO NOTHING`,
			sampleID, pairID, d.ID, d.State, fwdRaw, revRaw, hopsRaw, errSummary, sampledAt,
		); err != nil {
			return err
		}
	}
	return nil
}

// RunDueDashboardProbes expires timed-out probe sessions and launches due
// automated A/B ping sessions without colliding with active node locks.
func (s *Store) RunDueDashboardProbes(ctx context.Context, now time.Time) error {
	now = now.UTC()
	if err := s.expireStaleDashboardProbeSessions(ctx, now); err != nil {
		slog.Warn("expire stale dashboard probe sessions", "error", err)
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, owner_id
		FROM dashboard_probe_pairs
		WHERE auto_enabled AND (next_run_at IS NULL OR next_run_at <= $1)
		ORDER BY next_run_at NULLS FIRST, id
		LIMIT 32`, now)
	if err != nil {
		return err
	}
	type candidate struct{ id, ownerID string }
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.ownerID); err != nil {
			rows.Close()
			return err
		}
		candidates = append(candidates, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var failures []error
	for _, item := range candidates {
		if ctx.Err() != nil {
			return errors.Join(append(failures, ctx.Err())...)
		}
		if err := s.runScheduledDashboardProbe(ctx, item.id, item.ownerID, now); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (s *Store) expireStaleDashboardProbeSessions(ctx context.Context, now time.Time) error {
	// Ping commands are bounded by their deadline and the Agent lease and
	// leave no listener. Reap expired topology runs even if editing or
	// deleting their group detached the session before the Agent replied.
	rows, err := s.pool.Query(ctx, `
		SELECT ds.id FROM network_diagnostic_sessions ds
		WHERE ds.state IN ('preparing','running','stopping','cleanup_pending')
		  AND ds.deadline <= $1 AND ds.document->'request'->'parameters'->>'tool' = 'ping'
		  AND `+diagnosticIsTopologyProbe+`
		  AND (ds.deadline <= $2 OR NOT (
			ds.document->'dispatched_hops'->>0 IS NOT NULL
			AND EXISTS (SELECT 1 FROM dashboard_probe_pairs p WHERE p.last_session_id=ds.id)
		  ))
		ORDER BY ds.deadline, ds.id
		LIMIT 32`, now, now.Add(-core.TopologyProbeReceiptGrace))
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return err
		}
		var doc []byte
		if err := tx.QueryRow(ctx, `
			SELECT document FROM network_diagnostic_sessions
			WHERE id=$1 AND state IN ('preparing','running','stopping','cleanup_pending') AND deadline <= $2
			FOR UPDATE SKIP LOCKED`, id, now).Scan(&doc); err != nil {
			_ = tx.Rollback(ctx)
			continue
		}
		var d core.DiagnosticSession
		if json.Unmarshal(doc, &d) != nil {
			_ = tx.Rollback(ctx)
			continue
		}
		if d.Results == nil {
			d.Results = map[string]core.DiagnosticResult{}
		}
		for _, cmd := range plannedDiagnosticCommands(d) {
			if r, ok := d.Results[cmd.ID]; !ok || !r.Terminal() {
				d.Results[cmd.ID] = core.DiagnosticResult{
					ID:    cmd.ID,
					State: "failed",
					Error: "探测超时或节点离线",
					At:    now,
				}
			}
		}
		d.State = "failed"
		nextDoc, _ := json.Marshal(d)
		if _, err := tx.Exec(ctx, `UPDATE network_diagnostic_sessions SET document=$2, state=$3 WHERE id=$1`, d.ID, nextDoc, d.State); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		if err := syncDiagnosticTask(ctx, tx, d); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) runScheduledDashboardProbe(ctx context.Context, pairID, ownerID string, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	admin, authorized := ownerID == "", true
	if ownerID != "" && !strings.HasPrefix(ownerID, "token_") {
		var role core.Role
		var disabled bool
		var permRaw []byte
		err := tx.QueryRow(ctx, `SELECT role, disabled, permissions FROM panel_users WHERE id=$1 FOR SHARE`, ownerID).Scan(&role, &disabled, &permRaw)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		admin = err == nil && role == core.RoleAdmin
		authorized = err == nil && !disabled
		if authorized && !admin {
			var perms []core.Permission
			_ = json.Unmarshal(permRaw, &perms)
			authorized = core.HasPermission(perms, core.PermissionAgentsRead) &&
				core.HasPermission(perms, core.PermissionTasksRead) &&
				core.HasPermission(perms, core.PermissionTasksExecute)
		}
	}
	scoped := WithConfigScope(ctx, ownerID, admin)
	if authorized {
		if keyCtx, keyErr := apiKeyWorkContext(scoped, tx, "dashboard-probe", pairID); keyErr != nil {
			if !errors.Is(keyErr, ErrForbidden) {
				return keyErr
			}
			authorized = false
		} else {
			scoped = keyCtx
		}
	}

	// Scheduling changes no group keys. Let sample inserts take their foreign
	// key locks, and leave groups being edited or run elsewhere for the next tick.
	pair, err := scanDashboardProbePairTx(ctx, tx, pairID, ownerID, " FOR NO KEY UPDATE SKIP LOCKED")
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	if !pair.AutoEnabled || (pair.NextRunAt != nil && pair.NextRunAt.After(now)) {
		return nil
	}
	if !authorized {
		if _, err := tx.Exec(ctx, `UPDATE dashboard_probe_pairs SET auto_enabled=false, updated_at=$2 WHERE id=$1`, pair.ID, now); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}

	if pair.LastSessionID != "" {
		var active bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM network_diagnostic_sessions WHERE id=$1 AND state IN ('preparing','running','stopping','cleanup_pending'))`, pair.LastSessionID).Scan(&active); err != nil {
			return err
		}
		if active {
			next := now.Add(5 * time.Second)
			_, err := tx.Exec(ctx, `UPDATE dashboard_probe_pairs SET next_run_at=$2, updated_at=$3 WHERE id=$1`, pair.ID, next, now)
			if err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
	}

	requestID, err := core.NewID(topologyProbeRequestPrefix)
	if err != nil {
		return err
	}
	eps := pairEndpoints(pair)
	diagReq := core.DiagnosticRequest{
		RequestID:     requestID,
		TargetMode:    pair.TargetMode,
		Node1:         eps[0],
		Node2:         eps[len(eps)-1],
		Nodes:         eps,
		Bidirectional: pair.Bidirectional,
		Parameters:    pair.Parameters,
	}
	session, createErr := createDiagnosticTx(scoped, tx, diagReq, now, dashboardProbeDeadline(now, pair.Parameters, max(1, len(eps)-1)), pair.ID)
	if createErr != nil {
		if errors.Is(createErr, ErrConflict) || errors.Is(createErr, ErrForbidden) || errors.Is(createErr, ErrNotFound) || errors.Is(createErr, ErrInvalid) {
			backoff := time.Duration(pair.AutoIntervalSeconds) * time.Second
			if strings.Contains(createErr.Error(), "已有未完成诊断") || strings.Contains(createErr.Error(), "拓扑探测并发已满") {
				backoff = dashboardProbeBusyRetryDelay
			}
			if _, err := tx.Exec(ctx, `UPDATE dashboard_probe_pairs SET next_run_at=$2, updated_at=$3 WHERE id=$1`, pair.ID, now.Add(backoff), now); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
		return createErr
	}

	next := now.Add(time.Duration(pair.AutoIntervalSeconds) * time.Second)
	if err := attachDashboardProbeSession(ctx, tx, pair.ID, session, &next); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.signalDiagnosticRequestParticipantsAfterCommit(ctx, session.Request)
	return nil
}

// A run made entirely from fresh hop results is already terminal. Attach it
// before syncing so its task and independent route history complete together.
func attachDashboardProbeSession(ctx context.Context, tx pgx.Tx, pairID string, d core.DiagnosticSession, nextRunAt *time.Time) error {
	if _, err := tx.Exec(ctx, `
		UPDATE dashboard_probe_pairs
		SET last_session_id=$2, last_run_at=$3, next_run_at=COALESCE($4, next_run_at), updated_at=$3
		WHERE id=$1`, pairID, d.ID, d.CreatedAt, nextRunAt); err != nil {
		return err
	}
	return syncDiagnosticTask(ctx, tx, d)
}

func truncateRunes(value string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(value) <= maxRunes {
		return value
	}
	var b strings.Builder
	count := 0
	for _, r := range value {
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

func cleanProbeGroupCandidate(raw string) string {
	cleaned := strings.NewReplacer("\n", " ", "\r", " ", "\x00", "").Replace(strings.TrimSpace(raw))
	return strings.TrimSpace(cleaned)
}

// migrateDashboardProbeGroupsTx assigns deterministic, non-empty, unique
// group_name values per owner before schemaSQL adds the unique constraint,
// preserving all existing links and probe history samples without loss.
func migrateDashboardProbeGroupsTx(ctx context.Context, tx pgx.Tx) error {
	var tableExists bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('dashboard_probe_pairs') IS NOT NULL`).Scan(&tableExists); err != nil {
		return err
	}
	if !tableExists {
		return nil
	}
	rows, err := tx.Query(ctx, `
		SELECT id, owner_id, name, group_name, node1_address, node2_address
		FROM dashboard_probe_pairs
		ORDER BY owner_id ASC, created_at ASC, id ASC
		FOR UPDATE`)
	if err != nil {
		return err
	}
	type probeGroupRow struct {
		id        string
		ownerID   string
		name      string
		groupName string
		addr1     string
		addr2     string
	}
	var allRows []probeGroupRow
	for rows.Next() {
		var r probeGroupRow
		if err := rows.Scan(&r.id, &r.ownerID, &r.name, &r.groupName, &r.addr1, &r.addr2); err != nil {
			rows.Close()
			return err
		}
		allRows = append(allRows, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	usedByOwner := map[string]map[string]bool{}
	for _, row := range allRows {
		used := usedByOwner[row.ownerID]
		if used == nil {
			used = map[string]bool{}
			usedByOwner[row.ownerID] = used
		}
		norm := cleanProbeGroupCandidate(row.groupName)
		base := norm
		if base == "" {
			base = cleanProbeGroupCandidate(row.name)
		}
		if base == "" {
			if row.addr1 != "" && row.addr2 != "" {
				base = fmt.Sprintf("%s->%s", row.addr1, row.addr2)
			} else {
				base = "默认监测组"
			}
		}
		base = truncateRunes(base, 40)
		candidate := base
		if used[candidate] {
			for seq := 2; ; seq++ {
				suffix := fmt.Sprintf(" (%d)", seq)
				prefix := strings.TrimSpace(truncateRunes(base, 40-utf8.RuneCountInString(suffix)))
				if prefix == "" {
					prefix = "分组"
				}
				candidate = prefix + suffix
				if !used[candidate] {
					break
				}
			}
		}
		used[candidate] = true
		if candidate != row.groupName {
			if _, err := tx.Exec(ctx, `UPDATE dashboard_probe_pairs SET group_name=$2, updated_at=now() WHERE id=$1`, row.id, candidate); err != nil {
				return err
			}
		}
	}
	return nil
}

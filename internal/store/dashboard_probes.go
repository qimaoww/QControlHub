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
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

const (
	dashboardProbeMaxRetainedSamples = 45000
	dashboardProbeBusyRetryDelay     = 5 * time.Second
	dashboardProbeHopReuseWindow     = 30 * time.Second
)

// Keep the series boundary with the saved probe settings, not in the public
// command sent to Agents. Unedited groups retain their entire legacy history.
type storedProbeParameters struct {
	core.DiagnosticParameters
	SeriesStart *time.Time `json:"series_start,omitempty"`
}

const probeSeriesStartSQL = `COALESCE((parameters->>'series_start')::timestamptz, '-infinity'::timestamptz)`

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

type probeEndpointMeta struct {
	exists         bool
	name           string
	region         string
	online         bool
	granted        bool
	hasDiagFeat    bool
	hasPing        bool
	pingError      string
	hasTCPProbe    bool
	hasNextTrace   bool
	nextTraceError string
	addresses      []string
	nodeIPs        []core.NodeIP
	metrics        core.HostMetrics
}

func (endpoint diagnosticEndpointData) probeMeta() probeEndpointMeta {
	node := endpoint.node
	meta := probeEndpointMeta{
		exists: node.AgentID != "", granted: endpoint.granted, name: node.Name, online: node.Online,
		region: endpoint.region, hasDiagFeat: endpoint.hasDiagFeat, hasTCPProbe: endpoint.hasTCPProbe,
		metrics: endpoint.metrics, nodeIPs: node.NodeIPs, addresses: node.Capabilities.Addresses,
	}
	if ping, ok := node.Capabilities.Tools["ping"]; ok {
		meta.hasPing = ping.Error == "" && (ping.Version != "" || ping.AutoInstall)
		meta.pingError = ping.Error
	}
	if nt, ok := node.Capabilities.Tools["nexttrace"]; ok {
		meta.hasNextTrace = nt.Error == "" && (nt.Version != "" || nt.AutoInstall)
		meta.nextTraceError = nt.Error
	}
	return meta
}

func evaluateDashboardProbeAvailability(pair *core.DashboardProbePair, metas []probeEndpointMeta) {
	avail := core.DashboardProbeAvailability{
		Running: pair.ActiveState != "" && slices.Contains([]string{"preparing", "running", "stopping", "cleanup_pending"}, pair.ActiveState),
	}
	eps := pairEndpoints(*pair)
	chain := make([]core.DashboardProbeNodeStatus, len(eps))
	isMultiHop := len(eps) > 2

	snapshot, addressErr := resolveProbePath(eps, metas, pair.Bidirectional, pair.TargetMode == "ip")
	var reason string
	for i := range eps {
		ep := &eps[i]
		if pair.TargetMode == "ip" && i == len(eps)-1 {
			ep.Name = ep.Address
			chain[i] = core.DashboardProbeNodeStatus{
				Name:     ep.Address,
				Address:  ep.Address,
				Port:     ep.Port,
				Online:   true,
				Granted:  true,
				Ping:     true,
				TCPProbe: true,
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
		pingReady := m.hasDiagFeat && m.hasPing
		tcpReady := m.hasDiagFeat && m.hasTCPProbe
		nextTraceReady := m.hasDiagFeat && m.hasNextTrace
		chain[i] = core.DashboardProbeNodeStatus{
			AgentID:          ep.AgentID,
			InstanceID:       ep.InstanceID,
			Name:             ep.Name,
			Region:           m.region,
			Address:          snapshot.nodes[i].Address,
			Port:             ep.Port,
			NextAddress:      snapshot.nodes[i].NextAddress,
			NextAddressError: snapshot.segmentIssues[i],
			Online:           m.online,
			Granted:          m.granted,
			Ping:             pingReady,
			TCPProbe:         tcpReady,
			NextTrace:        nextTraceReady,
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
		isTCP := pair.Parameters.Protocol == "tcp"
		isSender := i == 0 || pair.Bidirectional || i < len(eps)-1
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
		case isTCP && isSender && !m.hasTCPProbe:
			reason = hopLabel + "当前 Agent 未上报 TCP 探测能力，请升级或改用 ICMP"
		case !isTCP && !m.hasPing:
			if m.pingError != "" {
				reason = core.RedactDiagnostic(m.pingError)
			} else {
				reason = hopLabel + "缺少 ping 检测能力"
			}
		}
	}
	if reason == "" && addressErr != nil {
		reason = strings.TrimPrefix(addressErr.Error(), ErrInvalid.Error()+": ")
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
			avail.Node1TCPProbe = metas[0].hasDiagFeat && metas[0].hasTCPProbe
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
			avail.Node2TCPProbe = mLast.hasDiagFeat && mLast.hasTCPProbe
		}
	}

	avail.Reason = reason
	avail.Ready = reason == ""
	pair.Availability = avail
}

func validateDashboardProbePathTx(ctx context.Context, tx pgx.Tx, req core.DashboardProbePairRequest, checkAddresses bool, previous []core.DiagnosticEndpoint) (bool, error) {
	nodes := req.Nodes
	if req.TargetMode == "ip" {
		nodes = nodes[:1]
	}
	if !checkAddresses {
		for _, ep := range nodes {
			if err := diagnosticEndpointAccess(ctx, tx, ep); err != nil {
				return false, err
			}
		}
		return false, nil
	}
	selection := make(map[diagnosticEndpointKey]struct{}, len(nodes))
	for _, ep := range nodes {
		selection[diagnosticEndpointKey{ep.AgentID, ep.InstanceID}] = struct{}{}
	}
	byEndpoint, err := selectedDiagnosticEndpoints(ctx, tx, selection)
	if err != nil {
		return false, err
	}
	metas := make([]probeEndpointMeta, len(req.Nodes))
	for i, ep := range nodes {
		data := byEndpoint[diagnosticEndpointKey{ep.AgentID, ep.InstanceID}]
		if err := data.checkAccess(); err != nil {
			return false, err
		}
		m := data.probeMeta()
		if !m.hasDiagFeat {
			return false, fmt.Errorf("%w: 所选节点 Agent 需升级后支持网络诊断", ErrConflict)
		}
		if req.TargetMode == "ip" && !ep.UseNodeIP && !slices.Contains(m.addresses, ep.Address) {
			return false, fmt.Errorf("%w: 所选源地址未分配给该节点", ErrInvalid)
		}
		metas[i] = m
	}
	custom := req.TargetMode == "ip"
	current, err := resolveProbePath(req.Nodes, metas, req.Bidirectional, custom)
	if err != nil || len(previous) != len(req.Nodes) {
		return true, err
	}
	if slices.EqualFunc(previous, req.Nodes, sameProbeEndpointSetting) {
		return false, nil
	}
	// Updating a stale literal to the address already in use is not a new
	// topology. Switching between two live addresses of one family is.
	for i, old := range previous {
		next := req.Nodes[i]
		if old.AgentID != next.AgentID || old.InstanceID != next.InstanceID {
			return true, nil
		}
	}
	old, _ := resolveProbePath(previous, metas, req.Bidirectional, custom)
	return !slices.EqualFunc(old.nodes, current.nodes, sameProbeEndpointSetting), nil
}

func loadAgentNamesTx(ctx context.Context, tx pgx.Tx, agentIDs []string) (map[string]string, error) {
	result := make(map[string]string, len(agentIDs))
	if len(agentIDs) == 0 {
		return result, nil
	}
	rows, err := tx.Query(ctx, `SELECT id, name FROM agents WHERE id = ANY($1)`, agentIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		result[id] = name
	}
	return result, rows.Err()
}

func probeEndpointDisplayLabels(endpoints []core.DiagnosticEndpoint, targetMode string, agentNames map[string]string) []string {
	labels := make([]string, 0, len(endpoints))
	for i, ep := range endpoints {
		if targetMode == "ip" && i == len(endpoints)-1 {
			labels = append(labels, ep.Address)
			continue
		}
		label := strings.TrimSpace(agentNames[ep.AgentID])
		if label == "" {
			label = strings.TrimSpace(ep.Name)
		}
		if label == "" {
			label = strings.TrimSpace(ep.Address)
		}
		labels = append(labels, label)
	}
	return labels
}

func resolveAutoProbeGroupNameTx(ctx context.Context, tx pgx.Tx, ownerID, excludeID string, req core.DashboardProbePairRequest) (string, error) {
	seenIDs := make(map[string]struct{}, len(req.Nodes))
	agentIDs := make([]string, 0, len(req.Nodes))
	for i, ep := range req.Nodes {
		if req.TargetMode == "ip" && i == len(req.Nodes)-1 {
			continue
		}
		if ep.AgentID != "" {
			if _, ok := seenIDs[ep.AgentID]; !ok {
				seenIDs[ep.AgentID] = struct{}{}
				agentIDs = append(agentIDs, ep.AgentID)
			}
		}
	}
	agentNames, err := loadAgentNamesTx(ctx, tx, agentIDs)
	if err != nil {
		return "", err
	}
	base := core.FormatDefaultDashboardProbeGroupName(
		probeEndpointDisplayLabels(req.Nodes, req.TargetMode, agentNames),
		req.TargetMode,
		req.Bidirectional,
	)
	rows, err := tx.Query(ctx, `SELECT group_name FROM dashboard_probe_pairs WHERE owner_id=$1 AND ($2='' OR id<>$2)`, ownerID, excludeID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	used := map[string]bool{}
	for rows.Next() {
		var existing string
		if err := rows.Scan(&existing); err != nil {
			return "", err
		}
		used[existing] = true
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return core.DeduplicateDashboardProbeGroupName(base, used), nil
}

func syncAutoDashboardProbeGroupNamesTx(ctx context.Context, tx pgx.Tx, agentID string) error {
	ownerRows, err := tx.Query(ctx, `
		SELECT DISTINCT owner_id
		FROM dashboard_probe_pairs
		WHERE group_name_auto = true
		  AND (node1_agent_id = $1 OR node2_agent_id = $1 OR EXISTS (
			  SELECT 1 FROM jsonb_array_elements(nodes) AS ep WHERE ep->>'agent_id' = $1
		  ))
		ORDER BY owner_id ASC`, agentID)
	if err != nil {
		return err
	}
	var owners []string
	for ownerRows.Next() {
		var ownerID string
		if err := ownerRows.Scan(&ownerID); err != nil {
			ownerRows.Close()
			return err
		}
		owners = append(owners, ownerID)
	}
	ownerRows.Close()
	if err := ownerRows.Err(); err != nil {
		return err
	}
	if len(owners) == 0 {
		return nil
	}

	type pairRow struct {
		id            string
		groupName     string
		groupNameAuto bool
		targetMode    string
		bidirectional bool
		nodes         []core.DiagnosticEndpoint
		affected      bool
	}
	type nameChange struct {
		id      string
		oldName string
		newName string
	}

	for _, ownerID := range owners {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 81083))`, ownerID); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			SELECT id, group_name, group_name_auto, target_mode,
			       node1_agent_id, node1_address, node2_agent_id, node2_address,
			       nodes, bidirectional
			FROM dashboard_probe_pairs
			WHERE owner_id=$1
			ORDER BY created_at ASC, id ASC
			FOR UPDATE`, ownerID)
		if err != nil {
			return err
		}
		var list []pairRow
		neededAgents := map[string]struct{}{}
		for rows.Next() {
			var r pairRow
			var n1ID, n1Addr, n2ID, n2Addr string
			var nodesJSON []byte
			if err := rows.Scan(&r.id, &r.groupName, &r.groupNameAuto, &r.targetMode, &n1ID, &n1Addr, &n2ID, &n2Addr, &nodesJSON, &r.bidirectional); err != nil {
				rows.Close()
				return err
			}
			if len(nodesJSON) > 0 {
				_ = json.Unmarshal(nodesJSON, &r.nodes)
			}
			if len(r.nodes) < 2 {
				r.nodes = []core.DiagnosticEndpoint{
					{AgentID: n1ID, Address: n1Addr},
					{AgentID: n2ID, Address: n2Addr},
				}
			}
			if r.groupNameAuto {
				for i, ep := range r.nodes {
					if r.targetMode == "ip" && i == len(r.nodes)-1 {
						continue
					}
					if ep.AgentID == agentID {
						r.affected = true
						break
					}
				}
			}
			if r.affected {
				for i, ep := range r.nodes {
					if r.targetMode == "ip" && i == len(r.nodes)-1 {
						continue
					}
					if ep.AgentID != "" {
						neededAgents[ep.AgentID] = struct{}{}
					}
				}
			}
			list = append(list, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(neededAgents) == 0 {
			continue
		}
		agentIDs := make([]string, 0, len(neededAgents))
		for id := range neededAgents {
			agentIDs = append(agentIDs, id)
		}
		agentNames, err := loadAgentNamesTx(ctx, tx, agentIDs)
		if err != nil {
			return err
		}

		used := map[string]bool{}
		allOccupied := map[string]bool{}
		for _, r := range list {
			allOccupied[r.groupName] = true
			if !r.affected {
				used[r.groupName] = true
			}
		}

		var changes []nameChange
		for _, r := range list {
			if !r.affected {
				continue
			}
			base := core.FormatDefaultDashboardProbeGroupName(
				probeEndpointDisplayLabels(r.nodes, r.targetMode, agentNames),
				r.targetMode,
				r.bidirectional,
			)
			next := core.DeduplicateDashboardProbeGroupName(base, used)
			used[next] = true
			if next != r.groupName {
				changes = append(changes, nameChange{id: r.id, oldName: r.groupName, newName: next})
			}
		}
		if len(changes) == 0 {
			continue
		}
		for idx, ch := range changes {
			tmp := "~" + ch.id
			for seq := 0; allOccupied[tmp] || used[tmp]; seq++ {
				tmp = truncateRunes(fmt.Sprintf("~%d_%d_%s", idx, seq, ch.id), core.DashboardProbeGroupNameMax)
			}
			allOccupied[tmp] = true
			if _, err := tx.Exec(ctx, `UPDATE dashboard_probe_pairs SET group_name=$2 WHERE id=$1 AND owner_id=$3`, ch.id, tmp, ownerID); err != nil {
				return err
			}
		}
		renameMap := make(map[string]string, len(changes))
		for _, ch := range changes {
			if _, err := tx.Exec(ctx, `UPDATE dashboard_probe_pairs SET group_name=$2, updated_at=now() WHERE id=$1 AND owner_id=$3`, ch.id, ch.newName, ownerID); err != nil {
				return err
			}
			renameMap[ch.oldName] = ch.newName
		}
		if err := syncProbeGroupPreferencesTx(ctx, tx, ownerID, renameMap); err != nil {
			return err
		}
	}
	return nil
}

func syncProbeGroupPreferencesTx(ctx context.Context, tx pgx.Tx, ownerID string, renames map[string]string) error {
	if len(renames) == 0 {
		return nil
	}
	account := NodeOrderAccount(ownerID)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 81082))`, account); err != nil {
		return err
	}
	var raw []byte
	var revision int64
	err := tx.QueryRow(ctx, `SELECT choices, revision FROM account_ui_preferences WHERE account_id=$1`, account).Scan(&raw, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(raw) == 0 {
		return nil
	}
	values := map[string]map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil
	}
	updated := false
	for _, target := range [][2]string{{"topology", "selected_group"}, {"dashboard", "topo_group"}} {
		section := values[target[0]]
		if section == nil {
			continue
		}
		rawVal, ok := section[target[1]]
		if !ok {
			continue
		}
		var current string
		if json.Unmarshal(rawVal, &current) != nil {
			continue
		}
		next, found := renames[current]
		if !found || next == current {
			continue
		}
		encoded, err := json.Marshal(next)
		if err != nil {
			return err
		}
		section[target[1]] = encoded
		updated = true
	}
	if !updated {
		return nil
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		return err
	}
	if len(encoded) > 32768 {
		return nil
	}
	_, err = tx.Exec(ctx, `UPDATE account_ui_preferences SET choices=$2, revision=$3 WHERE account_id=$1`, account, encoded, revision+1)
	return err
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
	groupNameAuto := req.WantsAutoGroupName()
	if !groupNameAuto {
		var conflictID string
		if err := tx.QueryRow(ctx, `SELECT id FROM dashboard_probe_pairs WHERE owner_id=$1 AND group_name=$2 LIMIT 1`, ownerID, req.GroupName).Scan(&conflictID); err == nil {
			return core.DashboardProbePair{}, fmt.Errorf("%w: 监测分组“%s”已存在链路，每个分组仅允许配置一条链路", ErrConflict, req.GroupName)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return core.DashboardProbePair{}, err
		}
	}
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM dashboard_probe_pairs WHERE owner_id=$1`, ownerID).Scan(&count); err != nil {
		return core.DashboardProbePair{}, err
	}
	if count >= core.DashboardProbeMaxPairsPerOwner {
		return core.DashboardProbePair{}, fmt.Errorf("%w: 每个账号最多配置 %d 个监测分组", ErrConflict, core.DashboardProbeMaxPairsPerOwner)
	}
	if _, err := validateDashboardProbePathTx(ctx, tx, req, true, nil); err != nil {
		return core.DashboardProbePair{}, err
	}
	if groupNameAuto {
		resolved, err := resolveAutoProbeGroupNameTx(ctx, tx, ownerID, "", req)
		if err != nil {
			return core.DashboardProbePair{}, err
		}
		req.GroupName = resolved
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
			id, owner_id, name, group_name, group_name_auto, target_mode,
			node1_agent_id, node1_instance_id, node1_address,
			node2_agent_id, node2_instance_id, node2_address,
			nodes, bidirectional, capture_route_on_anomaly, parameters, auto_enabled, auto_interval_seconds,
			last_session_id, next_run_at, revision, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,'',$19,1,$20,$20)`,
		id, ownerID, req.Name, req.GroupName, groupNameAuto, req.TargetMode,
		req.Node1.AgentID, req.Node1.InstanceID, req.Node1.Address,
		req.Node2.AgentID, req.Node2.InstanceID, req.Node2.Address,
		nodesRaw, req.Bidirectional, req.CaptureRouteOnAnomaly, paramsRaw, req.AutoEnabled, req.AutoIntervalSeconds,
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
	var curParams storedProbeParameters
	var curBidirectional, curAutoEnabled bool
	var curLastRunAt, curNextRunAt *time.Time
	err = tx.QueryRow(ctx, `
		SELECT revision, group_name, parameters, target_mode, node1_agent_id, node1_instance_id, node1_address,
		       node2_agent_id, node2_instance_id, node2_address, nodes, bidirectional, auto_enabled, last_session_id, last_run_at, next_run_at
		FROM dashboard_probe_pairs
		WHERE id=$1 AND owner_id=$2
		FOR UPDATE`, id, ownerID).Scan(
		&curRevision, &curGroupName, &curParams, &curTargetMode, &curN1ID, &curN1Inst, &curN1Addr,
		&curN2ID, &curN2Inst, &curN2Addr, &curNodesJSON, &curBidirectional, &curAutoEnabled, &curLastSessionID, &curLastRunAt, &curNextRunAt,
	)
	if err != nil {
		return core.DashboardProbePair{}, mapError(err)
	}
	if req.Revision <= 0 || req.Revision != curRevision {
		return core.DashboardProbePair{}, fmt.Errorf("%w: 探测配置已更新，请刷新后重试", ErrConflict)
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
	if curParams.Protocol == "" {
		curParams.Protocol = core.DashboardProbeDefaultProtocol
	}
	topologyChanged := req.TargetMode != curTargetMode ||
		req.Bidirectional != curBidirectional || req.Parameters.Protocol != curParams.Protocol ||
		req.Parameters.Protocol == "tcp" && req.Parameters.Port != curParams.Port
	pathEdited := !slices.EqualFunc(curNodes, req.Nodes, sameProbeEndpointSetting)
	pathChanged, err := validateDashboardProbePathTx(ctx, tx, req, req.AutoEnabled || topologyChanged || pathEdited, curNodes)
	if err != nil {
		return core.DashboardProbePair{}, err
	}
	topologyChanged = topologyChanged || pathChanged
	groupNameAuto := req.WantsAutoGroupName()
	if groupNameAuto {
		resolved, err := resolveAutoProbeGroupNameTx(ctx, tx, ownerID, id, req)
		if err != nil {
			return core.DashboardProbePair{}, err
		}
		req.GroupName = resolved
	} else if req.GroupName != curGroupName {
		var conflictID string
		if err := tx.QueryRow(ctx, `SELECT id FROM dashboard_probe_pairs WHERE owner_id=$1 AND group_name=$2 AND id<>$3 LIMIT 1`, ownerID, req.GroupName, id).Scan(&conflictID); err == nil {
			return core.DashboardProbePair{}, fmt.Errorf("%w: 监测分组“%s”已存在链路，每个分组仅允许配置一条链路", ErrConflict, req.GroupName)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return core.DashboardProbePair{}, err
		}
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	nextRunAt := curNextRunAt
	if !req.AutoEnabled {
		nextRunAt = nil
	} else if !curAutoEnabled || topologyChanged {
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
	nextLastSessionID := curLastSessionID
	var stopOldReq *core.DiagnosticRequest
	var stopRouteReqs []core.DiagnosticRequest
	if topologyChanged {
		var err error
		stopRouteReqs, err = stopActiveDashboardProbeRouteSessionsTx(ctx, tx, ownerID, id)
		if err != nil {
			return core.DashboardProbePair{}, err
		}
	}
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
	if topologyChanged {
		// Take the boundary after waiting for earlier terminal receipts.
		curParams.SeriesStart = new(time.Now().UTC().Truncate(time.Microsecond))
		curLastRunAt = nil
	}
	curParams.DiagnosticParameters = req.Parameters
	paramsRaw, _ := json.Marshal(curParams)
	nodesRaw, _ := json.Marshal(req.Nodes)
	if _, err := tx.Exec(ctx, `
		UPDATE dashboard_probe_pairs
		SET name=$3, group_name=$4, group_name_auto=$5, target_mode=$6,
		    node1_agent_id=$7, node1_instance_id=$8, node1_address=$9,
		    node2_agent_id=$10, node2_instance_id=$11, node2_address=$12,
		    nodes=$13, bidirectional=$14, capture_route_on_anomaly=$15, parameters=$16, auto_enabled=$17, auto_interval_seconds=$18,
		    last_session_id=$19, next_run_at=$20, revision=revision+1, updated_at=$21, last_run_at=$22
		WHERE id=$1 AND owner_id=$2`,
		id, ownerID, req.Name, req.GroupName, groupNameAuto, req.TargetMode,
		req.Node1.AgentID, req.Node1.InstanceID, req.Node1.Address,
		req.Node2.AgentID, req.Node2.InstanceID, req.Node2.Address,
		nodesRaw, req.Bidirectional, req.CaptureRouteOnAnomaly, paramsRaw, req.AutoEnabled, req.AutoIntervalSeconds,
		nextLastSessionID, nextRunAt, now, curLastRunAt,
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
	for _, routeReq := range stopRouteReqs {
		s.signalDiagnosticRequestParticipantsAfterCommit(ctx, routeReq)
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
	stopRouteReqs, err := stopActiveDashboardProbeRouteSessionsTx(ctx, tx, ownerID, id)
	if err != nil {
		return err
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
	for _, routeReq := range stopRouteReqs {
		s.signalDiagnosticRequestParticipantsAfterCommit(ctx, routeReq)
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
	s.dashboardProbeStartedAfterCommit(ctx, session)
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
		SELECT id, name, group_name, group_name_auto, target_mode,
		       node1_agent_id, node1_instance_id, node1_address,
		       node2_agent_id, node2_instance_id, node2_address,
		       nodes, bidirectional, capture_route_on_anomaly, parameters, auto_enabled, auto_interval_seconds,
		       last_session_id, last_run_at, next_run_at, revision, created_at, updated_at
		FROM dashboard_probe_pairs
		WHERE id=$1 AND owner_id=$2`+lockClause, id, ownerID).Scan(
		&pair.ID, &pair.Name, &pair.GroupName, &pair.GroupNameAuto, &pair.TargetMode,
		&pair.Node1.AgentID, &pair.Node1.InstanceID, &pair.Node1.Address,
		&pair.Node2.AgentID, &pair.Node2.InstanceID, &pair.Node2.Address,
		&nodesJSON, &pair.Bidirectional, &pair.CaptureRouteOnAnomaly, &paramsJSON, &pair.AutoEnabled, &pair.AutoIntervalSeconds,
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
		SELECT p.id, p.name, p.group_name, p.group_name_auto, p.target_mode,
		       p.node1_agent_id, p.node1_instance_id, p.node1_address,
		       p.node2_agent_id, p.node2_instance_id, p.node2_address,
		       p.nodes, p.bidirectional, p.capture_route_on_anomaly, p.parameters, p.auto_enabled, p.auto_interval_seconds,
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
			&pair.ID, &pair.Name, &pair.GroupName, &pair.GroupNameAuto, &pair.TargetMode,
			&pair.Node1.AgentID, &pair.Node1.InstanceID, &pair.Node1.Address,
			&pair.Node2.AgentID, &pair.Node2.InstanceID, &pair.Node2.Address,
			&nodesJSON, &pair.Bidirectional, &pair.CaptureRouteOnAnomaly, &paramsJSON, &pair.AutoEnabled, &pair.AutoIntervalSeconds,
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
		SELECT recent.*
		FROM dashboard_probe_pairs p
		CROSS JOIN LATERAL (
			SELECT pair_id, id, session_id, state, forward, reverse, hops, error, sampled_at
			FROM dashboard_probe_samples
			WHERE pair_id = p.id AND sampled_at >= `+probeSeriesStartSQL+`
			ORDER BY sampled_at DESC, id DESC
			LIMIT $2
		) recent
		WHERE p.id = ANY($1::text[])
		ORDER BY sampled_at ASC, recent.id ASC`, pairIDs, core.DashboardProbeHistoryLimit)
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

	selection := make(map[diagnosticEndpointKey]struct{})
	for _, pair := range pairs {
		for i, ep := range pair.Nodes {
			if ep.AgentID != "" && !(pair.TargetMode == "ip" && i == len(pair.Nodes)-1) {
				selection[diagnosticEndpointKey{ep.AgentID, ep.InstanceID}] = struct{}{}
			}
		}
	}
	byEndpoint, err := selectedDiagnosticEndpoints(ctx, s.pool, selection)
	if err != nil {
		return nil, err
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
		eps := p.Nodes
		metas := make([]probeEndpointMeta, len(eps))
		for i, ep := range eps {
			if p.TargetMode == "ip" && i == len(eps)-1 {
				continue
			}
			metas[i] = byEndpoint[diagnosticEndpointKey{ep.AgentID, ep.InstanceID}].probeMeta()
		}
		evaluateDashboardProbeAvailability(p, metas)
	}
	return pairs, nil
}

func extractPingDirectionMetrics(res core.DiagnosticResult, ok bool, sessionState string, params core.DiagnosticParameters) *core.DashboardProbeDirectionMetrics {
	count := params.Count
	proto := params.Protocol
	if proto == "" {
		proto = "icmp"
	}
	out := &core.DashboardProbeDirectionMetrics{
		State:    res.State,
		Outcome:  core.DashboardProbeInconclusive,
		Protocol: proto,
		Error:    core.RedactDiagnostic(strings.TrimSpace(res.Error)),
	}
	if proto == "tcp" {
		out.Port = params.Port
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
		Refused      int      `json:"refused"`
		Protocol     string   `json:"protocol"`
		Port         int      `json:"port"`
		TCPStatus    string   `json:"tcp_status"`
		VerifiedLoss bool     `json:"verified_loss"`
		MinMS        *float64 `json:"min_ms"`
		AvgMS        *float64 `json:"avg_ms"`
		MaxMS        *float64 `json:"max_ms"`
		P95MS        *float64 `json:"p95_ms"`
		StdevMS      *float64 `json:"stdev_ms"`
	}
	if json.Unmarshal(res.Output, &parsed) != nil || parsed.Sent <= 0 || parsed.Received == nil ||
		*parsed.Received < 0 || *parsed.Received > parsed.Sent || parsed.Unreachable < 0 || parsed.Unreachable > parsed.Sent-*parsed.Received ||
		parsed.Refused < 0 || parsed.Refused > parsed.Sent-*parsed.Received {
		return out
	}
	// Older Agents omit the protocol and port. Explicit fields, however,
	// must identify the command that was actually issued.
	if parsed.Protocol != "" && parsed.Protocol != proto {
		return out
	}
	if proto == "tcp" {
		if (parsed.Port != 0 && parsed.Port != out.Port) || parsed.Unreachable != 0 {
			return out
		}
	} else if parsed.Refused != 0 || parsed.TCPStatus != "" {
		return out
	}
	out.Sent, out.Received, out.Refused = parsed.Sent, *parsed.Received, parsed.Refused
	if parsed.TCPStatus == "error" {
		out.TCPStatus = "error"
		return out
	}
	// A loss check can extend a completed round only after at least one miss.
	confirmedRound := out.Sent == count+core.TopologyPingConfirmationCount(count) && out.Received < out.Sent
	if (out.Sent != count && !confirmedRound) || (parsed.VerifiedLoss && (out.Received != 0 || out.Refused != 0)) {
		return out
	}
	complete := res.State == "succeeded" && out.Error == ""
	icmpUnreachable := proto == "icmp" && res.State == "failed" && res.Error == core.DiagnosticPingUnreachableError &&
		parsed.Unreachable > 0
	if parsed.TCPStatus != "" {
		expected := "timeout"
		if out.Received > 0 {
			expected = "connected"
		} else if out.Refused > 0 {
			expected = "refused"
		}
		if parsed.TCPStatus != expected {
			return out
		}
	}
	if out.Received == 0 && out.Refused > 0 && (complete || res.State == "failed" && res.Error == core.DiagnosticTCPRefusedError) {
		// Explicit target RST proves host reachability but closed port: never mark green!
		out.Outcome, out.LossPercent, out.TCPStatus = core.DashboardProbeUnreachable, 100, "refused"
		out.Error = core.DiagnosticTCPRefusedError
	} else if out.Received == 0 && parsed.VerifiedLoss && confirmedRound &&
		(complete || icmpUnreachable) {
		out.Outcome, out.LossPercent = core.DashboardProbeUnreachable, 100
		if out.Protocol == "tcp" {
			out.TCPStatus = "timeout"
			if out.Port > 0 {
				out.Error = fmt.Sprintf("TCP %d 超时", out.Port)
			} else {
				out.Error = "TCP 超时"
			}
		}
	} else if out.Received == 0 && (complete || icmpUnreachable) {
		out.Error = "探测未收响应，尚未完成复核"
	} else if out.Received > 0 && res.State == "succeeded" {
		// Successful older Agents can attach advisory text. A recorded echo
		// reply is positive evidence; proving loss still requires a clean run.
		out.Outcome, out.Reached = core.DashboardProbeReachable, true
		if out.Protocol == "tcp" {
			out.TCPStatus = "connected"
		}
		out.LossPercent = 100 * float64(out.Sent-out.Received) / float64(out.Sent)
		if parsed.AvgMS != nil && *parsed.AvgMS >= 0 {
			out.AvgMS = parsed.AvgMS
			if parsed.MinMS != nil && *parsed.MinMS >= 0 && *parsed.MinMS <= *parsed.AvgMS {
				out.MinMS = parsed.MinMS
			}
			if parsed.MaxMS != nil && *parsed.MaxMS >= *parsed.AvgMS {
				out.MaxMS = parsed.MaxMS
			}
			if parsed.P95MS != nil && *parsed.P95MS >= 0 {
				out.P95MS = parsed.P95MS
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
	var totalSent, totalRecv, totalRefused int
	var protocol, tcpStatus string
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
		if protocol == "" && d.Protocol != "" {
			protocol = d.Protocol
		}
		totalSent += d.Sent
		totalRecv += d.Received
		totalRefused += d.Refused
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
			// A timeout on any segment is a harder failure than a closed
			// port elsewhere, regardless of the traversal direction.
			if tcpStatus != "timeout" {
				tcpStatus = d.TCPStatus
			}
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
	if protocol == "tcp" && allReached {
		tcpStatus = "connected"
	}
	out := &core.DashboardProbeDirectionMetrics{
		State:       state,
		Outcome:     outcome,
		Protocol:    protocol,
		TCPStatus:   tcpStatus,
		Sent:        totalSent,
		Received:    totalRecv,
		Refused:     totalRefused,
		LossPercent: combinedLoss,
		Reached:     allReached,
		Error:       strings.Join(errs, "; "),
	}
	// Never sum per-hop P95 across multiple segments into a fake end-to-end P95.
	if allReached && len(dirs) == 1 && dirs[0] != nil && dirs[0].P95MS != nil {
		v := math.Round(*dirs[0].P95MS*100) / 100
		out.P95MS = &v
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

// A recovered command closes the execution but is not a measurement. A
// sample represents the whole run, even when another direction finished.
func dashboardProbeInterrupted(d core.DiagnosticSession) bool {
	if d.State == "succeeded" {
		return false
	}
	for _, result := range d.Results {
		if result.State == "failed" && result.Error == core.DiagnosticRestartError {
			return true
		}
	}
	return false
}

func syncDashboardProbeSampleTx(ctx context.Context, tx pgx.Tx, d core.DiagnosticSession) error {
	if !slices.Contains([]string{"succeeded", "failed", "canceled"}, d.State) || dashboardProbeInterrupted(d) {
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

	hopParams := func(target core.DiagnosticEndpoint) core.DiagnosticParameters {
		p := d.Request.Parameters
		if p.Protocol == "tcp" {
			if target.Port > 0 {
				p.Port = target.Port
			} else if p.Port <= 0 {
				p.Port = core.DashboardProbeDefaultPort
			}
		}
		return p
	}
	if len(path) >= 3 && d.Request.TargetMode != "ip" {
		hopCount := len(path) - 1
		hops = make([]core.DashboardProbeHopMetrics, 0, hopCount)
		fwdDirs := make([]*core.DashboardProbeDirectionMetrics, 0, hopCount)
		revDirs := make([]*core.DashboardProbeDirectionMetrics, 0, hopCount)
		for i := 0; i < hopCount; i++ {
			fRes, fOK := d.Results[fmt.Sprintf("%s-f%d", d.ID, i)]
			fwd := extractPingDirectionMetrics(fRes, fOK, d.State, hopParams(path[i+1]))
			var rev *core.DashboardProbeDirectionMetrics
			if d.Request.Bidirectional && path[i+1].AgentID != "" {
				rRes, rOK := d.Results[fmt.Sprintf("%s-r%d", d.ID, i)]
				rev = extractPingDirectionMetrics(rRes, rOK, d.State, hopParams(path[i]))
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
		forward = extractPingDirectionMetrics(fwdRes, fwdOK, d.State, hopParams(path[len(path)-1]))
		if d.Request.Bidirectional {
			revRes, revOK := d.Results[d.ID+"-reverse"]
			reverse = extractPingDirectionMetrics(revRes, revOK, d.State, hopParams(path[0]))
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

// Take one due group from each account before considering its second group.
// Resume after the previous batch even when more than 32 accounts stay due.
// This is only a read: the pair lock and due-time recheck remain authoritative.
const dueDashboardProbesSQL = `
 SELECT id,owner_id FROM (
    SELECT id,owner_id,row_number() OVER
        (PARTITION BY owner_id ORDER BY next_run_at NULLS FIRST,id) AS position
    FROM dashboard_probe_pairs
    WHERE auto_enabled AND (next_run_at IS NULL OR next_run_at <= $1)
 ) due ORDER BY position,owner_id <= $2,owner_id LIMIT 32`

type dueProbe struct{ id, ownerID string }

func (s *Store) dueDashboardProbes(ctx context.Context, now time.Time) ([]dueProbe, error) {
	last, _ := s.probeLastOwner.Load().(string)
	rows, err := s.pool.Query(ctx, dueDashboardProbesSQL, now, last)
	if err != nil {
		return nil, err
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (dueProbe, error) {
		var pair dueProbe
		err := row.Scan(&pair.id, &pair.ownerID)
		return pair, err
	})
	if err == nil && len(candidates) != 0 {
		s.probeLastOwner.Store(candidates[len(candidates)-1].ownerID)
	}
	return candidates, err
}

// RunDueDashboardProbes expires timed-out probe sessions and launches due
// automated A/B ping sessions without colliding with active node locks.
func (s *Store) RunDueDashboardProbes(ctx context.Context, now time.Time) error {
	now = now.UTC()
	if err := s.expireStaleDashboardProbeSessions(ctx, now); err != nil {
		slog.Warn("expire stale dashboard probe sessions", "error", err)
	}
	candidates, err := s.dueDashboardProbes(ctx, now)
	if err != nil {
		return err
	}
	// Each group gets its own transaction. A busy host should not consume
	// the whole tick while unrelated groups wait behind it. Never parallelize
	// on a caller's pinned connection or transaction.
	workers := min(4, len(candidates), max(1, int(s.pool.Stat().MaxConns())/2))
	if UsesSingleConnection(ctx) {
		workers = 1
	}
	jobs := make(chan int, len(candidates))
	for i := range candidates {
		jobs <- i
	}
	close(jobs)
	failures := make([]error, len(candidates))
	var group sync.WaitGroup
	for range workers {
		group.Go(func() {
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				item := candidates[i]
				failures[i] = s.runScheduledDashboardProbe(ctx, item.id, item.ownerID, now)
			}
		})
	}
	group.Wait()
	return errors.Join(append(failures, ctx.Err())...)
}

func (s *Store) expireStaleDashboardProbeSessions(ctx context.Context, now time.Time) error {
	// Ping commands are bounded by their deadline and the Agent lease and
	// leave no listener. Reap expired topology runs even if editing or
	// deleting their group detached the session before the Agent replied.
	// External route tools need a cleanup receipt unless never dispatched.
	rows, err := s.pool.Query(ctx, `
		SELECT ds.id FROM network_diagnostic_sessions ds
		WHERE ds.state IN ('preparing','running','stopping','cleanup_pending')
		  AND ds.deadline <= $1 AND `+diagnosticIsTopologyProbe+`
		  AND (
		    (ds.document->'request'->'parameters'->>'tool' = 'ping' AND (
		      ds.deadline <= $2 OR ds.document->'dispatched_hops'->>0 IS NULL
		      OR NOT EXISTS (SELECT 1 FROM dashboard_probe_pairs p WHERE p.last_session_id=ds.id)
		    )) OR (
		      ds.document->'topology_route'->>'pair_id' IS NOT NULL
		      AND ds.document->'dispatched_hops'->>0 IS NULL
		      AND COALESCE(ds.document->'results','{}') IN ('{}','null')
		    )
		  )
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
		// A source poll may have won the row lock after candidate selection.
		if d.TopologyRoute != nil && (len(d.DispatchedHops) != 0 || len(d.Results) != 0) {
			_ = tx.Rollback(ctx)
			continue
		}
		if d.Results == nil {
			d.Results = map[string]core.DiagnosticResult{}
		}
		for _, cmd := range plannedDiagnosticCommands(d) {
			if r, ok := d.Results[cmd.ID]; !ok || !r.Terminal() {
				d.Results[cmd.ID] = core.DiagnosticResult{
					ID:      cmd.ID,
					State:   "failed",
					Cleaned: d.TopologyRoute != nil,
					Error:   "探测超时或节点离线",
					At:      now,
				}
			}
		}
		d.State = "failed"
		nextDoc, _ := json.Marshal(d)
		if _, err := tx.Exec(ctx, `UPDATE network_diagnostic_sessions SET document=$2, state=$3 WHERE id=$1`, d.ID, nextDoc, d.State); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		if err := syncDiagnosticOutcome(ctx, tx, d); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		s.captureProbeAnomalyAfterCommit(ctx, d)
	}
	return nil
}

func dashboardProbeWorkContext(ctx context.Context, db storeExecutor, pairID, ownerID string) (context.Context, error) {
	admin := ownerID == ""
	if ownerID != "" && !strings.HasPrefix(ownerID, "token_") {
		var role core.Role
		var disabled bool
		var perms []core.Permission
		err := db.QueryRow(ctx, `SELECT role, disabled, permissions FROM panel_users WHERE id=$1 FOR SHARE`, ownerID).Scan(&role, &disabled, &perms)
		if errors.Is(err, pgx.ErrNoRows) || disabled {
			return ctx, ErrForbidden
		}
		if err != nil {
			return ctx, err
		}
		admin = role == core.RoleAdmin
		if !admin && (!core.HasPermission(perms, core.PermissionAgentsRead) ||
			!core.HasPermission(perms, core.PermissionTasksRead) || !core.HasPermission(perms, core.PermissionTasksExecute)) {
			return ctx, ErrForbidden
		}
	}
	return apiKeyWorkContext(WithConfigScope(ctx, ownerID, admin), db, "dashboard-probe", pairID)
}

func (s *Store) runScheduledDashboardProbe(ctx context.Context, pairID, ownerID string, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	scoped, err := dashboardProbeWorkContext(ctx, tx, pairID, ownerID)
	authorized := !errors.Is(err, ErrForbidden)
	if err != nil && authorized {
		return err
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
	s.dashboardProbeStartedAfterCommit(ctx, session)
	return nil
}

// Reused hops already have cleaned results. Only wake agents that have a
// command to pick up, including when a scheduled run is entirely reused.
func (s *Store) dashboardProbeStartedAfterCommit(ctx context.Context, session core.DiagnosticSession) {
	for agentID := range effectiveDiagnosticAgentCommands(session) {
		s.signalDiagnosticReadyAfterCommit(ctx, agentID)
	}
	s.captureProbeAnomalyAfterCommit(ctx, session)
}

// A run made entirely from fresh hop results is already terminal. Attach it
// before syncing so the sample can resolve its own route.
func attachDashboardProbeSession(ctx context.Context, tx pgx.Tx, pairID string, d core.DiagnosticSession, nextRunAt *time.Time) error {
	if _, err := tx.Exec(ctx, `
		UPDATE dashboard_probe_pairs
		SET last_session_id=$2, last_run_at=$3, next_run_at=COALESCE($4, next_run_at), updated_at=$3
		WHERE id=$1`, pairID, d.ID, d.CreatedAt, nextRunAt); err != nil {
		return err
	}
	return syncDiagnosticOutcome(ctx, tx, d)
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

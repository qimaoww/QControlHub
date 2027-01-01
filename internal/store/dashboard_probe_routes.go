package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

const anomalyRouteCaptureCooldown = 5 * time.Minute

type routeSnapshotDocument struct {
	SourceAgentID string                        `json:"source_agent_id,omitempty"`
	SourceName    string                        `json:"source_name,omitempty"`
	SourceRegion  string                        `json:"source_region,omitempty"`
	SourceAddress string                        `json:"source_address,omitempty"`
	TargetAgentID string                        `json:"target_agent_id,omitempty"`
	TargetName    string                        `json:"target_name,omitempty"`
	TargetRegion  string                        `json:"target_region,omitempty"`
	TargetAddress string                        `json:"target_address,omitempty"`
	Hops          []core.DashboardProbeRouteHop `json:"hops"`
}

// DashboardProbeRoutes returns saved route snapshots and any active live trace
// session for a caller-owned monitoring group segment and direction.
func (s *Store) DashboardProbeRoutes(ctx context.Context, pairID string, hopIndex int, direction string) (core.DashboardProbeRouteHistoryResponse, error) {
	if hopIndex < 0 || hopIndex >= core.DashboardProbeMaxHops {
		return core.DashboardProbeRouteHistoryResponse{}, fmt.Errorf("%w: 跳段索引无效", ErrInvalid)
	}
	if direction == "" {
		direction = "forward"
	}
	if direction != "forward" && direction != "reverse" {
		return core.DashboardProbeRouteHistoryResponse{}, fmt.Errorf("%w: 方向必须为 forward 或 reverse", ErrInvalid)
	}
	ownerID := scopeForConfig(ctx).OwnerID
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return core.DashboardProbeRouteHistoryResponse{}, err
	}
	defer tx.Rollback(ctx)
	pair, err := scanDashboardProbePairTx(ctx, tx, pairID, ownerID, "")
	if err != nil {
		return core.DashboardProbeRouteHistoryResponse{}, err
	}
	eps := pairEndpoints(pair)
	if hopIndex >= len(eps)-1 {
		return core.DashboardProbeRouteHistoryResponse{}, fmt.Errorf("%w: 跳段超出链路范围", ErrInvalid)
	}
	if direction == "reverse" && (!pair.Bidirectional || pair.TargetMode == "ip") {
		return core.DashboardProbeRouteHistoryResponse{}, fmt.Errorf("%w: 当前链路不支持回程路由", ErrInvalid)
	}

	// Snapshots and live sessions both include addresses and node metadata.
	// Owning the group does not preserve a revoked diagnostic grant.
	for _, ep := range eps[hopIndex : hopIndex+2] {
		if ep.AgentID != "" {
			if err := diagnosticEndpointAccess(ctx, tx, ep); err != nil {
				return core.DashboardProbeRouteHistoryResponse{}, err
			}
		}
	}
	rows, err := tx.Query(ctx, `
		SELECT id, pair_id, hop_index, direction, mode, protocol, port, trigger_kind, session_id,
		       path_fingerprint, backbone, hop_count, reached, stop_reason, target_avg_ms, target_loss_percent,
		       changed_from_previous, previous_backbone, previous_hop_count, previous_avg_ms, document, captured_at
		FROM dashboard_probe_route_snapshots
		WHERE pair_id=$1 AND owner_id=$2 AND hop_index=$3 AND direction=$4
		  AND captured_at >= (SELECT `+probeSeriesStartSQL+` FROM dashboard_probe_pairs WHERE id=$1)
		ORDER BY captured_at DESC, id DESC
		LIMIT $5`, pairID, ownerID, hopIndex, direction, core.DashboardProbeRouteMaxSnapshotsPerDir)
	if err != nil {
		return core.DashboardProbeRouteHistoryResponse{}, err
	}
	defer rows.Close()

	snapshots := []core.DashboardProbeRouteSnapshot{}
	for rows.Next() {
		var item core.DashboardProbeRouteSnapshot
		var docRaw []byte
		if err := rows.Scan(
			&item.ID, &item.PairID, &item.HopIndex, &item.Direction, &item.Mode, &item.Protocol, &item.Port, &item.Trigger, &item.SessionID,
			&item.PathFingerprint, &item.Backbone, &item.HopCount, &item.Reached, &item.StopReason, &item.TargetAvgMS, &item.TargetLossPercent,
			&item.ChangedFromPrevious, &item.PreviousBackbone, &item.PreviousHopCount, &item.PreviousAvgMS, &docRaw, &item.CapturedAt,
		); err != nil {
			return core.DashboardProbeRouteHistoryResponse{}, err
		}
		var doc routeSnapshotDocument
		if len(docRaw) > 0 {
			_ = json.Unmarshal(docRaw, &doc)
		}
		item.SourceAgentID, item.SourceName, item.SourceRegion, item.SourceAddress = doc.SourceAgentID, doc.SourceName, doc.SourceRegion, doc.SourceAddress
		item.TargetAgentID, item.TargetName, item.TargetRegion, item.TargetAddress = doc.TargetAgentID, doc.TargetName, doc.TargetRegion, doc.TargetAddress
		if doc.Hops != nil {
			item.Hops = doc.Hops
		} else {
			item.Hops = []core.DashboardProbeRouteHop{}
		}
		// Older snapshots copied the last relay's metrics to the destination.
		if !item.Reached {
			item.TargetAvgMS, item.TargetLossPercent = nil, 0
			if len(snapshots) > 0 {
				snapshots[len(snapshots)-1].PreviousAvgMS = nil
			}
		}
		snapshots = append(snapshots, item)
	}
	if err := rows.Err(); err != nil {
		return core.DashboardProbeRouteHistoryResponse{}, err
	}

	resp := core.DashboardProbeRouteHistoryResponse{
		PairID:    pairID,
		HopIndex:  hopIndex,
		Direction: direction,
		Snapshots: snapshots,
	}

	// Surface any currently active live trace session for this exact hop/direction.
	var activeRaw []byte
	err = tx.QueryRow(ctx, `
		SELECT document FROM network_diagnostic_sessions
		WHERE owner_id=$1
		  AND created_at >= (SELECT `+probeSeriesStartSQL+` FROM dashboard_probe_pairs WHERE id=$2)
		  AND state IN ('preparing','running','stopping','cleanup_pending')
		  AND document->'topology_route'->>'pair_id'=$2
		  AND (document->'topology_route'->>'hop_index')::int=$3
		  AND document->'topology_route'->>'direction'=$4
		ORDER BY created_at DESC LIMIT 1`, ownerID, pairID, hopIndex, direction).Scan(&activeRaw)
	if err == nil && len(activeRaw) > 0 {
		var active core.DiagnosticSession
		if json.Unmarshal(activeRaw, &active) == nil {
			viewed := diagnosticView(active, time.Now())
			resp.ActiveSession = &viewed
		}
	} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return core.DashboardProbeRouteHistoryResponse{}, err
	}
	return resp, tx.Commit(ctx)
}

// StartDashboardProbeRouteTrace launches an on-demand NextTrace MTR or single
// traceroute session scoped to one monitoring group segment and direction.
func (s *Store) StartDashboardProbeRouteTrace(ctx context.Context, pairID string, req core.DashboardProbeRouteTraceRequest) (core.DiagnosticSession, error) {
	if err := req.NormalizeAndValidate(); err != nil {
		return core.DiagnosticSession{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return s.startDashboardProbeRouteTrace(ctx, pairID, req, "")
}

func (s *Store) startDashboardProbeRouteTrace(ctx context.Context, pairID string, req core.DashboardProbeRouteTraceRequest, anomalySessionID string) (core.DiagnosticSession, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return core.DiagnosticSession{}, err
	}
	defer tx.Rollback(ctx)
	ownerID := scopeForConfig(ctx).OwnerID
	if anomalySessionID != "" {
		ctx, err = dashboardProbeWorkContext(ctx, tx, pairID, ownerID)
		if err != nil {
			return core.DiagnosticSession{}, err
		}
	}
	if err := lockAgentUser(ctx, tx); err != nil {
		return core.DiagnosticSession{}, err
	}
	if err := requireTaskPermission(ctx, tx, core.ActionStatus, false); err != nil {
		return core.DiagnosticSession{}, err
	}
	// Serialize admission with manual traces, other captures and group edits.
	pair, err := scanDashboardProbePairTx(ctx, tx, pairID, ownerID, " FOR NO KEY UPDATE")
	if err != nil {
		return core.DiagnosticSession{}, err
	}
	trigger := "manual"
	if anomalySessionID != "" {
		if !pair.CaptureRouteOnAnomaly || pair.LastSessionID != anomalySessionID {
			return core.DiagnosticSession{}, ErrConflict
		}
		trigger = "anomaly"
	}
	eps := pairEndpoints(pair)
	if req.HopIndex < 0 || req.HopIndex >= len(eps)-1 {
		return core.DiagnosticSession{}, fmt.Errorf("%w: 跳段索引超出链路范围", ErrInvalid)
	}
	if req.Direction == "reverse" && (!pair.Bidirectional || pair.TargetMode == "ip") {
		return core.DiagnosticSession{}, fmt.Errorf("%w: 当前监测组不支持回程路由追踪", ErrInvalid)
	}

	left := eps[req.HopIndex].SegmentEndpoint(true)
	right := eps[req.HopIndex+1].SegmentEndpoint(false)
	source, target := left, right
	isCustomTarget := pair.TargetMode == "ip" && req.HopIndex == len(eps)-2
	if req.Direction == "reverse" {
		source, target = right, left
		isCustomTarget = false
	}

	// A retry still has to pass the endpoint and request identity checks below.
	var activeCount int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM network_diagnostic_sessions
		WHERE owner_id=$1 AND request_id<>$3
		  AND state IN ('preparing','running','stopping','cleanup_pending')
		  AND document->'topology_route'->>'pair_id'=$2`, ownerID, pairID, req.RequestID).Scan(&activeCount); err != nil {
		return core.DiagnosticSession{}, err
	}
	if activeCount > 0 {
		return core.DiagnosticSession{}, fmt.Errorf("%w: 当前链路已有正在进行的路由追踪", ErrConflict)
	}

	// Resolve live node IP addresses for the selected endpoints.
	selection := map[diagnosticEndpointKey]struct{}{
		{source.AgentID, source.InstanceID}: {},
	}
	if !isCustomTarget && target.AgentID != "" {
		selection[diagnosticEndpointKey{target.AgentID, target.InstanceID}] = struct{}{}
	}
	byEndpoint, err := selectedDiagnosticEndpoints(ctx, tx, selection)
	if err != nil {
		return core.DiagnosticSession{}, err
	}
	srcData := byEndpoint[diagnosticEndpointKey{source.AgentID, source.InstanceID}]
	if err := srcData.checkAccess(); err != nil {
		return core.DiagnosticSession{}, err
	}
	metas := []probeEndpointMeta{srcData.probeMeta(), {}}
	if !isCustomTarget && target.AgentID != "" {
		dstData := byEndpoint[diagnosticEndpointKey{target.AgentID, target.InstanceID}]
		if err := dstData.checkAccess(); err != nil {
			return core.DiagnosticSession{}, err
		}
		metas[1] = dstData.probeMeta()
	}
	resolved, err := resolveProbePath([]core.DiagnosticEndpoint{source, target}, metas, false, isCustomTarget)
	if err != nil {
		return core.DiagnosticSession{}, err
	}
	source, target = resolved.nodes[0], resolved.nodes[1]

	protocol := req.Protocol
	if protocol == "" {
		protocol = pair.Parameters.Protocol
		if protocol != "tcp" {
			protocol = "icmp"
		}
	}
	port := req.Port
	if port == 0 {
		if target.Port > 0 {
			port = target.Port
		} else if pair.Parameters.Port > 0 {
			port = pair.Parameters.Port
		} else {
			port = core.DashboardProbeDefaultPort
		}
	}
	requestID := req.RequestID
	if requestID == "" {
		requestID, err = core.NewID("dprt")
		if err != nil {
			return core.DiagnosticSession{}, err
		}
	}
	targetMode := ""
	if isCustomTarget {
		targetMode = "ip"
	}
	intervalMS := 1000
	if req.Mode == "traceroute" {
		intervalMS = 300
	}
	provider := req.Provider
	if provider == "" {
		provider = "NextTrace-API"
		if providers := srcData.node.Capabilities.Providers; len(providers) > 0 {
			for _, candidate := range []string{"NextTrace-API", "IP.SB", "IPInfo", "IPAPI.com", "IPInsight", "disable-geoip"} {
				if reason, ok := providers[candidate]; ok && reason == "" {
					provider = candidate
					break
				}
			}
		}
	}
	params := core.DiagnosticParameters{
		Tool:       req.Mode,
		Protocol:   protocol,
		Provider:   provider,
		Count:      req.Count,
		IntervalMS: intervalMS,
		TimeoutMS:  2000,
		MaxHops:    30,
		Size:       64, // Satisfies IPv4/IPv6 + ICMP/TCP NextTrace minimums (max min = 64 for IPv6 TCP)
		Port:       port,
		Duration:   5,
		Streams:    1,
	}
	diagReq := core.DiagnosticRequest{
		RequestID:     requestID,
		TargetMode:    targetMode,
		Node1:         source,
		Node2:         target,
		Bidirectional: false,
		Parameters:    params,
	}
	now := time.Now().UTC()
	ttl := 90 * time.Second
	if req.Mode == "mtr" {
		ttl = max(90*time.Second, time.Duration(req.Count)*2*time.Second+30*time.Second)
	}
	routeCtx := &core.TopologyRouteContext{
		PairID:    pairID,
		HopIndex:  req.HopIndex,
		Direction: req.Direction,
		Trigger:   trigger,
	}
	session, err := createDiagnosticTxWithRoute(ctx, tx, diagReq, now, now.Add(ttl), "", routeCtx)
	if err != nil {
		return core.DiagnosticSession{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return core.DiagnosticSession{}, err
	}
	s.signalDiagnosticRequestParticipantsAfterCommit(ctx, session.Request)
	session.BindAddresses = nil
	return session, nil
}

// StopDashboardProbeRouteTrace requests stop for any active topology route
// trace session belonging to the caller's monitoring group.
func (s *Store) StopDashboardProbeRouteTrace(ctx context.Context, pairID string) error {
	if err := requireTaskPermission(ctx, s.pool, core.ActionStatus, false); err != nil {
		return err
	}
	ownerID := scopeForConfig(ctx).OwnerID
	if _, err := scanDashboardProbePairTx(ctx, s.pool, pairID, ownerID, ""); err != nil {
		return err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id FROM network_diagnostic_sessions
		WHERE owner_id=$1
		  AND state IN ('preparing','running')
		  AND document->'topology_route'->>'pair_id'=$2`, ownerID, pairID)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, sessionID := range ids {
		if err := s.StopDiagnostic(ctx, sessionID); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

func stopActiveDashboardProbeRouteSessionsTx(ctx context.Context, tx pgx.Tx, ownerID, pairID string) ([]core.DiagnosticRequest, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, document FROM network_diagnostic_sessions
		WHERE owner_id=$1
		  AND state IN ('preparing','running')
		  AND document->'topology_route'->>'pair_id'=$2
		ORDER BY id FOR UPDATE`, ownerID, pairID)
	if err != nil {
		return nil, err
	}
	type activeRoute struct {
		id  string
		doc []byte
	}
	var active []activeRoute
	for rows.Next() {
		var item activeRoute
		if err := rows.Scan(&item.id, &item.doc); err != nil {
			rows.Close()
			return nil, err
		}
		active = append(active, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(active) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(active))
	reqs := make([]core.DiagnosticRequest, 0, len(active))
	for _, item := range active {
		ids = append(ids, item.id)
		var sess core.DiagnosticSession
		if json.Unmarshal(item.doc, &sess) == nil {
			reqs = append(reqs, sess.Request)
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE network_diagnostic_sessions
		SET state='stopping', document=jsonb_set(document,'{state}','"stopping"')
		WHERE id=ANY($1::text[]) AND owner_id=$2 AND state IN ('preparing','running')`,
		ids, ownerID,
	); err != nil {
		return nil, err
	}
	return reqs, nil
}

func syncDashboardProbeRouteSnapshotTx(ctx context.Context, tx pgx.Tx, d core.DiagnosticSession) error {
	rc := d.TopologyRoute
	if rc == nil || rc.PairID == "" {
		return nil
	}
	// A trace stopped by a topology edit may still deliver a final report.
	var params storedProbeParameters
	if err := tx.QueryRow(ctx, `SELECT parameters FROM dashboard_probe_pairs WHERE id=$1 AND owner_id=$2`, rc.PairID, d.OwnerID).Scan(&params); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	if params.SeriesStart != nil && d.CreatedAt.Before(*params.SeriesStart) {
		return nil
	}
	res, ok := d.Results[d.ID+"-forward"]
	if !ok {
		for _, candidate := range d.Results {
			if len(candidate.Output) > 0 {
				res, ok = candidate, true
				break
			}
		}
	}
	if !ok || len(res.Output) == 0 {
		return nil
	}
	hops, reached, stopReason, targetAvgMS, targetLoss := parseNextTraceRouteOutput(d.Request, res.Output)
	if len(hops) == 0 {
		return nil
	}
	fingerprint := computeRouteFingerprint(hops)
	backbone := detectRouteBackbone(hops)
	hopCount := hops[len(hops)-1].TTL
	if hopCount <= 0 {
		hopCount = len(hops)
	}

	var prevFingerprint, prevBackbone string
	var prevHopCount int
	var prevAvgMS *float64
	hasPrev := false
	err := tx.QueryRow(ctx, `
		SELECT path_fingerprint, backbone, hop_count, CASE WHEN reached THEN target_avg_ms END
		FROM dashboard_probe_route_snapshots
		WHERE pair_id=$1 AND hop_index=$2 AND direction=$3
		  AND ($4::timestamptz IS NULL OR captured_at >= $4)
		ORDER BY captured_at DESC, id DESC
		LIMIT 1`, rc.PairID, rc.HopIndex, rc.Direction, params.SeriesStart).Scan(&prevFingerprint, &prevBackbone, &prevHopCount, &prevAvgMS)
	if err == nil {
		hasPrev = true
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	changed := hasPrev && fingerprint != "" && prevFingerprint != "" && fingerprint != prevFingerprint

	doc := routeSnapshotDocument{
		SourceAgentID: d.Request.Node1.AgentID,
		SourceName:    d.Request.Node1.Name,
		SourceRegion:  d.Regions[d.Request.Node1.AgentID],
		SourceAddress: d.Request.Node1.Address,
		TargetAgentID: d.Request.Node2.AgentID,
		TargetName:    d.Request.Node2.Name,
		TargetRegion:  d.Regions[d.Request.Node2.AgentID],
		TargetAddress: d.Request.Node2.Address,
		Hops:          hops,
	}
	docRaw, _ := json.Marshal(doc)
	snapID, err := core.NewID("drs")
	if err != nil {
		return err
	}
	mode := d.Request.Parameters.Tool
	if mode != "traceroute" {
		mode = "mtr"
	}
	protocol := d.Request.Parameters.Protocol
	if protocol != "tcp" {
		protocol = "icmp"
	}
	port := 0
	if protocol == "tcp" {
		port = d.Request.Parameters.Port
	}
	trigger := rc.Trigger
	if trigger != "anomaly" {
		trigger = "manual"
	}
	capturedAt := time.Now().UTC()
	if _, err := tx.Exec(ctx, `
		INSERT INTO dashboard_probe_route_snapshots(
			id, pair_id, owner_id, hop_index, direction, mode, protocol, port, trigger_kind, session_id,
			path_fingerprint, backbone, hop_count, reached, stop_reason, target_avg_ms, target_loss_percent,
			changed_from_previous, previous_backbone, previous_hop_count, previous_avg_ms, document, captured_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23)
		ON CONFLICT (pair_id, session_id, hop_index, direction) WHERE session_id <> '' DO NOTHING`,
		snapID, rc.PairID, d.OwnerID, rc.HopIndex, rc.Direction, mode, protocol, port, trigger, d.ID,
		fingerprint, backbone, hopCount, reached, stopReason, targetAvgMS, targetLoss,
		changed, prevBackbone, prevHopCount, prevAvgMS, docRaw, capturedAt,
	); err != nil {
		return err
	}
	// Retain bounded history per (pair_id, hop_index, direction).
	_, err = tx.Exec(ctx, `
		DELETE FROM dashboard_probe_route_snapshots
		WHERE id IN (
			SELECT id FROM dashboard_probe_route_snapshots
			WHERE pair_id=$1 AND hop_index=$2 AND direction=$3
			ORDER BY captured_at DESC, id DESC
			OFFSET $4
		)`, rc.PairID, rc.HopIndex, rc.Direction, core.DashboardProbeRouteMaxSnapshotsPerDir)
	return err
}

func parseNextTraceRouteOutput(req core.DiagnosticRequest, raw json.RawMessage) ([]core.DashboardProbeRouteHop, bool, string, *float64, float64) {
	target, _ := netip.ParseAddr(req.Node2.Address)
	if req.Parameters.Tool == "traceroute" {
		return parseTracerouteOutput(raw, target)
	}
	return parseMTROutput(raw, target)
}

type nextTracePathEnd struct {
	Hop    int    `json:"hop"`
	Reason string `json:"reason"`
}

func (end nextTracePathEnd) isDestination(ttl int, ip string, target netip.Addr) bool {
	if end.Reason != "destination_reached" || end.Hop > 0 && end.Hop != ttl {
		return false
	}
	addr, err := netip.ParseAddr(ip)
	return err == nil && addr.Unmap() == target
}

type nextTraceGeoJSON struct {
	Asnumber string `json:"asnumber"`
	ASN      string `json:"asn"`
	Country  string `json:"country"`
	Prov     string `json:"prov"`
	City     string `json:"city"`
	Owner    string `json:"owner"`
	ISP      string `json:"isp"`
	Whois    string `json:"whois"`
}

func formatGeoASN(g *nextTraceGeoJSON) string {
	if g == nil {
		return ""
	}
	raw := strings.TrimSpace(g.Asnumber)
	if raw == "" {
		raw = strings.TrimSpace(g.ASN)
	}
	raw = strings.TrimPrefix(strings.TrimPrefix(raw, "AS"), "as")
	if raw == "" || raw == "0" {
		return ""
	}
	return "AS" + raw
}

func formatGeoTag(g *nextTraceGeoJSON, ip string) string {
	asn := formatGeoASN(g)
	whois := ""
	if g != nil {
		whois = strings.ToUpper(strings.TrimSpace(g.Whois))
	}
	switch {
	case asn == "AS4809" || strings.HasPrefix(ip, "59.43."):
		return "CN2"
	case asn == "AS9929" || asn == "AS10099" || strings.Contains(whois, "CUG-BACKBONE"):
		return "9929"
	case asn == "AS58807" || strings.Contains(whois, "CMIN2"):
		return "CMIN2"
	case asn == "AS23764" || strings.Contains(whois, "CTG-CN"):
		return "CTG"
	case asn == "AS58453":
		return "CMI"
	case asn == "AS4134":
		return "163"
	case asn == "AS4837":
		return "4837"
	}
	return ""
}

func formatGeoSummary(g *nextTraceGeoJSON) string {
	if g == nil {
		return ""
	}
	parts := []string{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && s != "—" && !slices.Contains(parts, s) {
			parts = append(parts, s)
		}
	}
	add(formatGeoASN(g))
	add(g.Country)
	add(g.City)
	if g.City == "" {
		add(g.Prov)
	}
	add(g.Owner)
	if g.Owner == "" {
		add(g.ISP)
	}
	return strings.Join(parts, " · ")
}

func parseMTROutput(raw json.RawMessage, target netip.Addr) ([]core.DashboardProbeRouteHop, bool, string, *float64, float64) {
	var parsed struct {
		Stats []struct {
			TTL         int               `json:"ttl"`
			IP          string            `json:"ip"`
			Host        string            `json:"host"`
			Snt         int               `json:"snt"`
			Received    int               `json:"received"`
			LossPercent *float64          `json:"loss_percent"`
			AvgMS       float64           `json:"avg_ms"`
			BestMS      float64           `json:"best_ms"`
			WrstMS      float64           `json:"wrst_ms"`
			Geo         *nextTraceGeoJSON `json:"geo"`
		} `json:"stats"`
		PathEnd nextTracePathEnd `json:"path_end"`
		Reached bool             `json:"reached"`
	}
	if json.Unmarshal(raw, &parsed) != nil || len(parsed.Stats) == 0 {
		return nil, false, "", nil, 0
	}
	if parsed.PathEnd.Reason == "" && parsed.Reached {
		parsed.PathEnd.Reason = "destination_reached"
	}
	hops := make([]core.DashboardProbeRouteHop, 0, len(parsed.Stats))
	var targetAvg *float64
	var targetLoss float64
	for _, st := range parsed.Stats {
		if st.TTL <= 0 {
			continue
		}
		ip := strings.TrimSpace(st.IP)
		if ip == "" {
			ip = "*"
		}
		var loss float64
		if st.LossPercent != nil {
			loss = *st.LossPercent
		} else if st.Snt > 0 && st.Received >= 0 && st.Received <= st.Snt {
			loss = 100 * float64(st.Snt-st.Received) / float64(st.Snt)
		}
		hop := core.DashboardProbeRouteHop{
			TTL:         st.TTL,
			IP:          ip,
			Host:        strings.TrimSpace(st.Host),
			ASN:         formatGeoASN(st.Geo),
			NetworkTag:  formatGeoTag(st.Geo, ip),
			Geo:         formatGeoSummary(st.Geo),
			LossPercent: math.Round(loss*100) / 100,
			Sent:        st.Snt,
			Received:    st.Received,
			Reached:     st.Received > 0 && parsed.PathEnd.isDestination(st.TTL, ip, target),
		}
		if st.Received > 0 && ip != "*" {
			avg := math.Round(st.AvgMS*100) / 100
			minV := math.Round(st.BestMS*100) / 100
			maxV := math.Round(st.WrstMS*100) / 100
			hop.AvgMS, hop.MinMS, hop.MaxMS = &avg, &minV, &maxV
			if hop.Reached {
				targetAvg, targetLoss = hop.AvgMS, hop.LossPercent
			}
		}
		hops = append(hops, hop)
	}
	return hops, targetAvg != nil, parsed.PathEnd.Reason, targetAvg, targetLoss
}

func parseTracerouteOutput(raw json.RawMessage, target netip.Addr) ([]core.DashboardProbeRouteHop, bool, string, *float64, float64) {
	var parsed struct {
		Hops [][]struct {
			Success  bool              `json:"Success"`
			TTL      int               `json:"TTL"`
			RTT      float64           `json:"RTT"` // nanoseconds
			Hostname string            `json:"Hostname"`
			Address  json.RawMessage   `json:"Address"`
			Geo      *nextTraceGeoJSON `json:"Geo"`
		} `json:"Hops"`
		StopReason nextTracePathEnd `json:"StopReason"`
	}
	if json.Unmarshal(raw, &parsed) != nil || len(parsed.Hops) == 0 {
		return nil, false, "", nil, 0
	}
	extractAddr := func(raw json.RawMessage) string {
		var s string
		if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
		var obj struct {
			IP string `json:"IP"`
		}
		if json.Unmarshal(raw, &obj) == nil {
			return strings.TrimSpace(obj.IP)
		}
		return ""
	}
	hops := []core.DashboardProbeRouteHop{}
	var targetAvg *float64
	var targetLoss float64
	for _, group := range parsed.Hops {
		if len(group) == 0 {
			continue
		}
		ttl := 0
		primaryIP := "*"
		primaryHost := ""
		var primaryGeo *nextTraceGeoJSON
		seenIPs := map[string]bool{}
		rtts := make([]string, 0, len(group))
		var sumMS, minMS, maxMS, targetSumMS float64
		targetRecv := 0
		recv := 0
		sent := len(group)
		for _, item := range group {
			if item.TTL > 0 {
				ttl = item.TTL
			}
			ip := ""
			if item.Success {
				ip = extractAddr(item.Address)
			}
			if ip == "" {
				rtts = append(rtts, "*")
				continue
			}
			seenIPs[ip] = true
			ms := item.RTT / 1e6
			destination := parsed.StopReason.isDestination(item.TTL, ip, target)
			if destination {
				targetRecv++
				targetSumMS += ms
			}
			if primaryIP == "*" || destination && primaryIP != ip {
				primaryIP = ip
				primaryHost = strings.TrimSpace(item.Hostname)
				primaryGeo = item.Geo
			} else if primaryIP == ip && primaryGeo == nil && item.Geo != nil {
				primaryGeo = item.Geo
			}
			rtts = append(rtts, fmt.Sprintf("%.1f", ms))
			recv++
			sumMS += ms
			if recv == 1 || ms < minMS {
				minMS = ms
			}
			if ms > maxMS {
				maxMS = ms
			}
		}
		if ttl <= 0 {
			continue
		}
		lossPct := 100.0
		if sent > 0 {
			lossPct = math.Round(100*float64(sent-recv)/float64(sent)*100) / 100
		}
		hop := core.DashboardProbeRouteHop{
			TTL:            ttl,
			IP:             primaryIP,
			Host:           primaryHost,
			ASN:            formatGeoASN(primaryGeo),
			NetworkTag:     formatGeoTag(primaryGeo, primaryIP),
			Geo:            formatGeoSummary(primaryGeo),
			LossPercent:    lossPct,
			Sent:           sent,
			Received:       recv,
			RTTs:           rtts,
			MultiPathCount: len(seenIPs),
			Reached:        targetRecv > 0,
		}
		if recv > 0 {
			avg := math.Round((sumMS/float64(recv))*100) / 100
			minR := math.Round(minMS*100) / 100
			maxR := math.Round(maxMS*100) / 100
			hop.AvgMS, hop.MinMS, hop.MaxMS = &avg, &minR, &maxR
		}
		if hop.Reached {
			// A single TTL may include replies from both a relay and the target.
			avg := math.Round(targetSumMS/float64(targetRecv)*100) / 100
			targetAvg = &avg
			targetLoss = math.Round(10000*float64(sent-targetRecv)/float64(sent)) / 100
		}
		hops = append(hops, hop)
	}
	return hops, targetAvg != nil, parsed.StopReason.Reason, targetAvg, targetLoss
}

func computeRouteFingerprint(hops []core.DashboardProbeRouteHop) string {
	parts := make([]string, 0, len(hops))
	for _, h := range hops {
		if h.IP != "" && h.IP != "*" {
			parts = append(parts, fmt.Sprintf("%d:%s", h.TTL, h.IP))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:8])
}

func detectRouteBackbone(hops []core.DashboardProbeRouteHop) string {
	priority := []string{"CN2", "9929", "CMIN2", "CTG", "CMI", "4837", "163"}
	seen := map[string]bool{}
	for _, h := range hops {
		if h.NetworkTag != "" {
			seen[h.NetworkTag] = true
		}
	}
	for _, tag := range priority {
		if seen[tag] {
			return tag
		}
	}
	return ""
}

// Reused probes can finish on admission, and an expired run may still have
// conclusive results for other hops. Always inspect the committed sample.
func (s *Store) captureProbeAnomalyAfterCommit(ctx context.Context, d core.DiagnosticSession) {
	if !isTopologyProbe(d) || d.Request.Parameters.Tool != "ping" ||
		(d.State != "succeeded" && d.State != "failed") || dashboardProbeInterrupted(d) {
		return
	}
	runAfterCommit(ctx, func() {
		// Resolve the group's current owner and key, not the receipt sender's
		// identity or a request transaction which has already been committed.
		checkCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.maybeTriggerAnomalyRouteCapture(checkCtx, d)
	})
}

func (s *Store) maybeTriggerAnomalyRouteCapture(ctx context.Context, d core.DiagnosticSession) {
	var pairID string
	var hops []core.DashboardProbeHopMetrics
	if err := s.pool.QueryRow(ctx, `
		SELECT p.id, s.hops FROM dashboard_probe_pairs p
		JOIN dashboard_probe_samples s ON s.pair_id=p.id AND s.session_id=p.last_session_id
		WHERE p.last_session_id=$1 AND p.owner_id=$2 AND p.capture_route_on_anomaly`, d.ID, d.OwnerID).Scan(&pairID, &hops); err != nil {
		return
	}
	type segment struct {
		hop       int
		direction string
	}
	var targets []segment
	for _, hop := range hops {
		if isAnomalousDirection(hop.Forward) {
			targets = append(targets, segment{hop.HopIndex, "forward"})
		}
		if isAnomalousDirection(hop.Reverse) {
			targets = append(targets, segment{hop.HopIndex, "reverse"})
		}
	}
	if len(targets) == 0 {
		return
	}

	// Only one trace may run per group. Prefer the least recently captured
	// direction so sustained loss on the first hop cannot starve later hops.
	// A failed trace without usable output must also respect the cooldown.
	rows, err := s.pool.Query(ctx, `
		SELECT hop_index, direction, max(captured_at) FROM (
			SELECT hop_index, direction, captured_at FROM dashboard_probe_route_snapshots
			WHERE pair_id=$1 AND owner_id=$2
			UNION ALL
			SELECT (document->'topology_route'->>'hop_index')::int,
			       document->'topology_route'->>'direction', created_at
			FROM network_diagnostic_sessions
			WHERE owner_id=$2 AND state IN ('succeeded','failed','canceled') AND created_at >= $3
			  AND document->'topology_route'->>'pair_id'=$1 AND document->'topology_route'->>'trigger'='anomaly'
		) attempts
		WHERE captured_at >= (SELECT `+probeSeriesStartSQL+` FROM dashboard_probe_pairs WHERE id=$1)
		GROUP BY hop_index, direction`, pairID, d.OwnerID, time.Now().Add(-anomalyRouteCaptureCooldown))
	if err != nil {
		return
	}
	defer rows.Close()
	last := make(map[segment]time.Time)
	for rows.Next() {
		var key segment
		var at time.Time
		if rows.Scan(&key.hop, &key.direction, &at) != nil {
			return
		}
		last[key] = at
	}
	if rows.Err() != nil {
		return
	}
	slices.SortStableFunc(targets, func(a, b segment) int { return last[a].Compare(last[b]) })
	scoped := WithConfigScope(ctx, d.OwnerID, d.OwnerID == "")
	for _, target := range targets {
		if time.Since(last[target]) < anomalyRouteCaptureCooldown || ctx.Err() != nil {
			return
		}
		req := core.DashboardProbeRouteTraceRequest{
			HopIndex: target.hop, Direction: target.direction,
			Mode: "traceroute", Count: core.DashboardProbeRouteDefaultTraceCount,
		}
		if _, err := s.startDashboardProbeRouteTrace(scoped, pairID, req, d.ID); err == nil || errors.Is(err, ErrForbidden) {
			return
		}
	}
}

func isAnomalousDirection(dir *core.DashboardProbeDirectionMetrics) bool {
	switch dir.MeasurementOutcome() {
	case core.DashboardProbeUnreachable:
		return true
	case core.DashboardProbeReachable:
		// Match isHighLatency and isHighJitter in dashboard-model.js.
		if dir.LossPercent > 0 || dir.AvgMS != nil && *dir.AvgMS >= 600 {
			return true
		}
		if dir.StdevMS != nil {
			jitter := *dir.StdevMS
			return jitter >= 50 || jitter >= 15 && dir.AvgMS != nil && *dir.AvgMS > 0 && jitter / *dir.AvgMS >= 0.35
		}
	}
	return false
}

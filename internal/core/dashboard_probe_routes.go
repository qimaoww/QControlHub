package core

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	DashboardProbeRouteMaxSnapshotsPerDir = 24
	DashboardProbeRouteDefaultMTRCount    = 30
	DashboardProbeRouteDefaultTraceCount  = 3
)

// TopologyRouteContext links a NextTrace diagnostic session to a specific
// monitoring group hop and direction so completion persists a route snapshot.
type TopologyRouteContext struct {
	PairID    string `json:"pair_id"`
	HopIndex  int    `json:"hop_index"`
	Direction string `json:"direction"` // forward, reverse
	Trigger   string `json:"trigger"`   // manual, anomaly
}

// DashboardProbeRouteHop represents a normalized per-TTL hop entry saved inside
// a topology route snapshot (covering both MTR and single Traceroute modes).
type DashboardProbeRouteHop struct {
	TTL            int      `json:"ttl"`
	IP             string   `json:"ip"`
	Host           string   `json:"host,omitempty"`
	ASN            string   `json:"asn,omitempty"`
	NetworkTag     string   `json:"network_tag,omitempty"`
	Geo            string   `json:"geo,omitempty"`
	AvgMS          *float64 `json:"avg_ms,omitempty"`
	MinMS          *float64 `json:"min_ms,omitempty"`
	MaxMS          *float64 `json:"max_ms,omitempty"`
	LossPercent    float64  `json:"loss_percent"`
	Sent           int      `json:"sent,omitempty"`
	Received       int      `json:"received,omitempty"`
	Reached        bool     `json:"reached,omitempty"`
	RTTs           []string `json:"rtts,omitempty"`
	MultiPathCount int      `json:"multi_path_count,omitempty"`
}

// DashboardProbeRouteSnapshot persists a single route observation for one
// topology segment and direction, keeping path identity separate from
// observation timestamps so A -> B -> A route changes remain visible.
type DashboardProbeRouteSnapshot struct {
	ID                  string                   `json:"id"`
	PairID              string                   `json:"pair_id"`
	HopIndex            int                      `json:"hop_index"`
	Direction           string                   `json:"direction"` // forward, reverse
	Mode                string                   `json:"mode"`      // mtr, traceroute
	Protocol            string                   `json:"protocol"`  // icmp, tcp
	Port                int                      `json:"port,omitempty"`
	Trigger             string                   `json:"trigger"` // manual, anomaly
	SessionID           string                   `json:"session_id,omitempty"`
	SourceAgentID       string                   `json:"source_agent_id,omitempty"`
	SourceName          string                   `json:"source_name,omitempty"`
	SourceRegion        string                   `json:"source_region,omitempty"`
	SourceAddress       string                   `json:"source_address,omitempty"`
	TargetAgentID       string                   `json:"target_agent_id,omitempty"`
	TargetName          string                   `json:"target_name,omitempty"`
	TargetRegion        string                   `json:"target_region,omitempty"`
	TargetAddress       string                   `json:"target_address,omitempty"`
	PathFingerprint     string                   `json:"path_fingerprint,omitempty"`
	Backbone            string                   `json:"backbone,omitempty"`
	HopCount            int                      `json:"hop_count"`
	Reached             bool                     `json:"reached"`
	StopReason          string                   `json:"stop_reason,omitempty"`
	TargetAvgMS         *float64                 `json:"target_avg_ms,omitempty"`
	TargetLossPercent   float64                  `json:"target_loss_percent"`
	ChangedFromPrevious bool                     `json:"changed_from_previous,omitempty"`
	PreviousBackbone    string                   `json:"previous_backbone,omitempty"`
	PreviousHopCount    int                      `json:"previous_hop_count,omitempty"`
	PreviousAvgMS       *float64                 `json:"previous_avg_ms,omitempty"`
	Hops                []DashboardProbeRouteHop `json:"hops"`
	CapturedAt          time.Time                `json:"captured_at"`
}

// DashboardProbeRouteHistoryResponse returns saved route snapshots and any
// active live NextTrace session for a monitoring group segment and direction.
type DashboardProbeRouteHistoryResponse struct {
	PairID        string                        `json:"pair_id"`
	HopIndex      int                           `json:"hop_index"`
	Direction     string                        `json:"direction"`
	Snapshots     []DashboardProbeRouteSnapshot `json:"snapshots"`
	ActiveSession *DiagnosticSession            `json:"active_session,omitempty"`
}

// DashboardProbeRouteTraceRequest starts an on-demand NextTrace MTR or single
// traceroute session scoped to one monitoring group segment and direction.
type DashboardProbeRouteTraceRequest struct {
	HopIndex  int    `json:"hop_index"`
	Direction string `json:"direction"`
	Mode      string `json:"mode"`
	Protocol  string `json:"protocol"`
	Port      int    `json:"port,omitempty"`
	Provider  string `json:"provider,omitempty"`
	Count     int    `json:"count,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

func (r *DashboardProbeRouteTraceRequest) NormalizeAndValidate() error {
	if r.HopIndex < 0 || r.HopIndex >= DashboardProbeMaxHops {
		return errors.New("跳段索引无效")
	}
	r.Direction = strings.TrimSpace(r.Direction)
	if r.Direction == "" {
		r.Direction = "forward"
	}
	if r.Direction != "forward" && r.Direction != "reverse" {
		return errors.New("追踪方向必须为 forward 或 reverse")
	}
	r.Mode = strings.TrimSpace(r.Mode)
	if r.Mode == "" {
		r.Mode = "mtr"
	}
	if r.Mode != "mtr" && r.Mode != "traceroute" {
		return errors.New("追踪模式必须为 mtr 或 traceroute")
	}
	r.Protocol = strings.TrimSpace(r.Protocol)
	if r.Protocol != "" && r.Protocol != "icmp" && r.Protocol != "tcp" {
		return errors.New("追踪协议必须为 icmp 或 tcp")
	}
	if r.Port < 0 || r.Port > 65535 {
		return errors.New("追踪端口需在 1 至 65535 之间")
	}
	r.Provider = strings.TrimSpace(r.Provider)
	switch r.Provider {
	case "", "NextTrace-API", "IP.SB", "IPInfo", "IPInsight", "IPAPI.com", "IPInfoLocal", "ipdb.one", "chunzhen", "DN42", "disable-geoip":
	default:
		return errors.New("IP 查询提供方无效")
	}
	if r.Count == 0 {
		if r.Mode == "mtr" {
			r.Count = DashboardProbeRouteDefaultMTRCount
		} else {
			r.Count = DashboardProbeRouteDefaultTraceCount
		}
	}
	if r.Mode == "mtr" && (r.Count < 1 || r.Count > 100) {
		return fmt.Errorf("MTR 追踪轮数需在 1 至 100 之间")
	}
	if r.Mode == "traceroute" && (r.Count < 1 || r.Count > 5) {
		return fmt.Errorf("单次路由探测次数需在 1 至 5 之间")
	}
	r.RequestID = strings.TrimSpace(r.RequestID)
	if len(r.RequestID) > 80 || strings.ContainsAny(r.RequestID, "\n\r\x00") {
		return errors.New("请求标识无效")
	}
	return nil
}

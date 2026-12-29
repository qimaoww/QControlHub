package core

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	DashboardProbeMaxPairsPerOwner = 24
	DashboardProbeMaxHops          = 10
	DashboardProbeGroupNameMax     = 40
	DashboardProbeHistoryLimit     = 20
	DashboardProbeMinIntervalSec   = 15
	DashboardProbeMaxIntervalSec   = 3600
	DashboardProbeDefaultProtocol  = "icmp"
	DashboardProbeDefaultCount     = 5
	DashboardProbeDefaultInterval  = 1000
	DashboardProbeDefaultTimeout   = 1500
	DashboardProbeDefaultSize      = 56
	DashboardProbeDefaultPort      = 443
)

// ShortProbeNodeName returns the compact identifier portion of a node display
// name (e.g. "东京 · JP-03" -> "JP-03", "DataWave HK" -> "DataWave HK").
func ShortProbeNodeName(name string) string {
	full := strings.TrimSpace(strings.NewReplacer("\n", " ", "\r", " ", "\x00", "").Replace(name))
	if full == "" {
		return ""
	}
	parts := strings.FieldsFunc(full, func(r rune) bool {
		return r == '·' || r == '|'
	})
	for i := len(parts) - 1; i >= 0; i-- {
		if trimmed := strings.TrimSpace(parts[i]); trimmed != "" {
			return trimmed
		}
	}
	return full
}

func truncateProbeGroupRunes(value string, maxRunes int) string {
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

func ellipsisProbeGroupRunes(value string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(value) <= maxRunes {
		return value
	}
	if maxRunes == 1 {
		return "…"
	}
	prefix := strings.TrimRight(truncateProbeGroupRunes(value, maxRunes-1), " \t")
	if prefix == "" {
		return "…"
	}
	return prefix + "…"
}

func fitProbeEndpointPair(first, last string, budget int) (string, string) {
	la := utf8.RuneCountInString(first)
	lb := utf8.RuneCountInString(last)
	if la+lb <= budget {
		return first, last
	}
	halfA := budget / 2
	halfB := budget - halfA
	if la <= halfA {
		return first, ellipsisProbeGroupRunes(last, budget-la)
	}
	if lb <= halfB {
		return ellipsisProbeGroupRunes(first, budget-lb), last
	}
	return ellipsisProbeGroupRunes(first, halfA), ellipsisProbeGroupRunes(last, halfB)
}

// FormatDefaultDashboardProbeGroupName derives the default group name from the
// ordered endpoint labels and link direction (e.g. "DataWave HK ⇄ Datawave SG"
// or "DataWave HK → 1.1.1.1"), guaranteed non-empty and within 40 runes.
func FormatDefaultDashboardProbeGroupName(nodeNames []string, targetMode string, bidirectional bool) string {
	labels := make([]string, 0, len(nodeNames))
	for i, raw := range nodeNames {
		var label string
		if targetMode == "ip" && i == len(nodeNames)-1 {
			label = strings.TrimSpace(strings.NewReplacer("\n", " ", "\r", " ", "\x00", "").Replace(raw))
		} else {
			label = ShortProbeNodeName(raw)
		}
		if label != "" {
			labels = append(labels, label)
		}
	}
	if len(labels) == 0 {
		return "默认监测组"
	}
	arrow := " → "
	if bidirectional && targetMode != "ip" {
		arrow = " ⇄ "
	}
	joined := strings.Join(labels, arrow)
	if utf8.RuneCountInString(joined) <= DashboardProbeGroupNameMax {
		return joined
	}
	if len(labels) == 1 {
		return ellipsisProbeGroupRunes(labels[0], DashboardProbeGroupNameMax)
	}
	first := labels[0]
	last := labels[len(labels)-1]
	if len(labels) > 2 {
		mid := arrow + "…" + arrow
		compressed := first + mid + last
		if utf8.RuneCountInString(compressed) <= DashboardProbeGroupNameMax {
			return compressed
		}
		budget := DashboardProbeGroupNameMax - utf8.RuneCountInString(mid)
		a, b := fitProbeEndpointPair(first, last, budget)
		return a + mid + b
	}
	budget := DashboardProbeGroupNameMax - utf8.RuneCountInString(arrow)
	a, b := fitProbeEndpointPair(first, last, budget)
	return a + arrow + b
}

// DeduplicateDashboardProbeGroupName guarantees a non-empty unique group name
// within 40 runes by appending " (2)", " (3)", ... when base is already used.
func DeduplicateDashboardProbeGroupName(base string, used map[string]bool) string {
	cleaned := strings.TrimSpace(strings.NewReplacer("\n", " ", "\r", " ", "\x00", "").Replace(base))
	if cleaned == "" {
		cleaned = "默认监测组"
	}
	cleaned = strings.TrimSpace(truncateProbeGroupRunes(cleaned, DashboardProbeGroupNameMax))
	if cleaned == "" {
		cleaned = "默认监测组"
	}
	if !used[cleaned] {
		return cleaned
	}
	for seq := 2; ; seq++ {
		suffix := fmt.Sprintf(" (%d)", seq)
		prefix := strings.TrimSpace(truncateProbeGroupRunes(cleaned, DashboardProbeGroupNameMax-utf8.RuneCountInString(suffix)))
		if prefix == "" {
			prefix = "分组"
		}
		candidate := prefix + suffix
		if !used[candidate] {
			return candidate
		}
	}
}

type DashboardProbeOutcome string

const (
	DashboardProbeReachable        DashboardProbeOutcome = "reachable"
	DashboardProbeUnreachable      DashboardProbeOutcome = "unreachable"
	DashboardProbeInconclusive     DashboardProbeOutcome = "inconclusive"
	DiagnosticPingUnreachableError                       = "目标返回 ICMP 不可达"
	DiagnosticTCPRefusedError                            = "已响应 · 拒绝连接"
)

// DashboardProbeDirectionMetrics holds parsed latency and packet-loss counters
// for one probe direction (A -> B or B -> A).
type DashboardProbeDirectionMetrics struct {
	State       string                `json:"state"`
	Outcome     DashboardProbeOutcome `json:"outcome,omitempty"`
	Protocol    string                `json:"protocol,omitempty"`
	Port        int                   `json:"port,omitempty"`
	TCPStatus   string                `json:"tcp_status,omitempty"`
	Sent        int                   `json:"sent,omitempty"`
	Received    int                   `json:"received,omitempty"`
	Refused     int                   `json:"refused,omitempty"`
	LossPercent float64               `json:"loss_percent"`
	MinMS       *float64              `json:"min_ms,omitempty"`
	AvgMS       *float64              `json:"avg_ms,omitempty"`
	MaxMS       *float64              `json:"max_ms,omitempty"`
	P95MS       *float64              `json:"p95_ms,omitempty"`
	StdevMS     *float64              `json:"stdev_ms,omitempty"`
	Reached     bool                  `json:"reached"`
	Error       string                `json:"error,omitempty"`
}

// MeasurementOutcome supports historical rows that predate the outcome field.
func (d *DashboardProbeDirectionMetrics) MeasurementOutcome() DashboardProbeOutcome {
	if d == nil {
		return DashboardProbeInconclusive
	}
	if d.Outcome != "" {
		return d.Outcome
	}
	if d.State == "succeeded" || d.State == "" {
		if d.Reached {
			return DashboardProbeReachable
		}
	}
	return DashboardProbeInconclusive
}

// DashboardProbeHopMetrics holds per-segment forward and reverse latency/loss
// metrics for one hop (Nodes[hop_index] <-> Nodes[hop_index+1]).
type DashboardProbeHopMetrics struct {
	HopIndex int                             `json:"hop_index"`
	From     string                          `json:"from"`
	To       string                          `json:"to"`
	Forward  *DashboardProbeDirectionMetrics `json:"forward,omitempty"`
	Reverse  *DashboardProbeDirectionMetrics `json:"reverse,omitempty"`
}

// DashboardProbeNodeStatus carries live resolved name, region, and probe
// readiness for each hop node in an ordered monitoring chain.
type DashboardProbeNodeStatus struct {
	NextAddress      string `json:"next_address,omitempty"`
	NextAddressError string `json:"next_address_error,omitempty"`
	AgentID          string `json:"agent_id,omitempty"`
	InstanceID       string `json:"instance_id,omitempty"`
	Name             string `json:"name,omitempty"`
	Region           string `json:"region,omitempty"`
	Address          string `json:"address"`
	Port             int    `json:"port,omitempty"`
	Online           bool   `json:"online"`
	Granted          bool   `json:"granted"`
	Ping             bool   `json:"ping"`
	TCPProbe         bool   `json:"tcp_probe,omitempty"`
	NextTrace        bool   `json:"nexttrace,omitempty"`
}

// DashboardProbeSample summarizes a single completed chain/pair probe run.
type DashboardProbeSample struct {
	ID        string                          `json:"id"`
	SessionID string                          `json:"session_id"`
	State     string                          `json:"state"`
	Forward   *DashboardProbeDirectionMetrics `json:"forward,omitempty"`
	Reverse   *DashboardProbeDirectionMetrics `json:"reverse,omitempty"`
	Hops      []DashboardProbeHopMetrics      `json:"hops,omitempty"`
	Error     string                          `json:"error,omitempty"`
	SampledAt time.Time                       `json:"sampled_at"`
}

// NormalizeOutcomes repairs historical interpretations without changing the
// recorded execution state. A sum of packets across hops is not proof that
// every hop was measured, or that any specific hop lost all its packets.
func (s *DashboardProbeSample) NormalizeOutcomes() {
	normalize := func(dir *DashboardProbeDirectionMetrics, hops []*DashboardProbeDirectionMetrics) {
		if dir == nil {
			return
		}
		if dir.Outcome == "" && len(hops) > 1 {
			dir.Outcome = DashboardProbeReachable
			for _, hop := range hops {
				outcome := hop.MeasurementOutcome()
				if outcome == DashboardProbeUnreachable {
					dir.Outcome = outcome
					break
				}
				if outcome == DashboardProbeInconclusive {
					dir.Outcome = outcome
				}
			}
		} else {
			dir.Outcome = dir.MeasurementOutcome()
		}
		if dir.Outcome == DashboardProbeInconclusive {
			dir.Reached, dir.LossPercent = false, 0
			dir.MinMS, dir.AvgMS, dir.MaxMS, dir.P95MS, dir.StdevMS = nil, nil, nil, nil, nil
		}
	}
	var forward, reverse []*DashboardProbeDirectionMetrics
	for i := range s.Hops {
		hop := &s.Hops[i]
		normalize(hop.Forward, nil)
		normalize(hop.Reverse, nil)
		if len(s.Hops) > 1 {
			forward, reverse = append(forward, hop.Forward), append(reverse, hop.Reverse)
		}
	}
	normalize(s.Forward, forward)
	normalize(s.Reverse, reverse)
}

// DashboardProbeAvailability describes live execution readiness for a saved
// A/B probe pair without mutating stored configuration.
type DashboardProbeAvailability struct {
	Ready         bool   `json:"ready"`
	Reason        string `json:"reason,omitempty"`
	Running       bool   `json:"running,omitempty"`
	Node1Online   bool   `json:"node1_online"`
	Node1Ping     bool   `json:"node1_ping"`
	Node1TCPProbe bool   `json:"node1_tcp_probe,omitempty"`
	Node1Granted  bool   `json:"node1_granted"`
	Node2Online   bool   `json:"node2_online,omitempty"`
	Node2Ping     bool   `json:"node2_ping,omitempty"`
	Node2TCPProbe bool   `json:"node2_tcp_probe,omitempty"`
	Node2Granted  bool   `json:"node2_granted,omitempty"`
}

// DashboardProbePair represents one persistent dashboard latency/loss probe
// target pair or multi-hop chain (A-B-C-D...) with latest result, history, and
// availability metadata.
type DashboardProbePair struct {
	ID                    string                     `json:"id"`
	Name                  string                     `json:"name"`
	GroupName             string                     `json:"group_name"`
	GroupNameAuto         bool                       `json:"group_name_auto"`
	TargetMode            string                     `json:"target_mode"`
	Node1                 DiagnosticEndpoint         `json:"node1"`
	Node2                 DiagnosticEndpoint         `json:"node2"`
	Nodes                 []DiagnosticEndpoint       `json:"nodes,omitempty"`
	Chain                 []DashboardProbeNodeStatus `json:"chain,omitempty"`
	Node1Name             string                     `json:"node1_name,omitempty"`
	Node1Region           string                     `json:"node1_region,omitempty"`
	Node2Name             string                     `json:"node2_name,omitempty"`
	Node2Region           string                     `json:"node2_region,omitempty"`
	Bidirectional         bool                       `json:"bidirectional"`
	CaptureRouteOnAnomaly bool                       `json:"capture_route_on_anomaly,omitempty"`
	Parameters            DiagnosticParameters       `json:"parameters"`
	AutoEnabled           bool                       `json:"auto_enabled"`
	AutoIntervalSeconds   int                        `json:"auto_interval_seconds"`
	LastSessionID         string                     `json:"last_session_id,omitempty"`
	ActiveState           string                     `json:"active_state,omitempty"`
	LastRunAt             *time.Time                 `json:"last_run_at,omitempty"`
	NextRunAt             *time.Time                 `json:"next_run_at,omitempty"`
	Revision              int64                      `json:"revision"`
	CreatedAt             time.Time                  `json:"created_at"`
	UpdatedAt             time.Time                  `json:"updated_at"`
	Latest                *DashboardProbeSample      `json:"latest,omitempty"`
	History               []DashboardProbeSample     `json:"history,omitempty"`
	Availability          DashboardProbeAvailability `json:"availability"`
}

// DashboardProbeListResponse wraps the caller's dashboard A/B probe pairs.
type DashboardProbeListResponse struct {
	Pairs []DashboardProbePair `json:"pairs"`
}

// DashboardProbePairRequest validates dashboard A/B or multi-hop chain creation/
// update payloads using the same address and parameter constraints as network_diagnostics.
type DashboardProbePairRequest struct {
	Name                  string               `json:"name"`
	GroupName             string               `json:"group_name,omitempty"`
	GroupNameAuto         *bool                `json:"group_name_auto,omitempty"`
	TargetMode            string               `json:"target_mode"`
	Node1                 DiagnosticEndpoint   `json:"node1"`
	Node2                 DiagnosticEndpoint   `json:"node2"`
	Nodes                 []DiagnosticEndpoint `json:"nodes,omitempty"`
	Bidirectional         bool                 `json:"bidirectional"`
	CaptureRouteOnAnomaly bool                 `json:"capture_route_on_anomaly,omitempty"`
	Parameters            DiagnosticParameters `json:"parameters"`
	AutoEnabled           bool                 `json:"auto_enabled"`
	AutoIntervalSeconds   int                  `json:"auto_interval_seconds"`
	Revision              int64                `json:"revision,omitempty"`
}

// WantsAutoGroupName reports whether this request opts into automatic
// node-following group naming (either via group_name_auto=true or omitting an
// explicit group_name).
func (r DashboardProbePairRequest) WantsAutoGroupName() bool {
	if r.GroupNameAuto != nil {
		return *r.GroupNameAuto
	}
	return strings.TrimSpace(r.GroupName) == ""
}

// NormalizeAndValidate fills default Ping/interval bounds and validates every
// address, family, chain uniqueness, and target constraint cleanly.
func (r *DashboardProbePairRequest) NormalizeAndValidate() error {
	r.Name = strings.TrimSpace(r.Name)
	if strings.ContainsAny(r.Name, "\n\r\x00") {
		return errors.New("链路备注包含无效字符")
	}
	if utf8.RuneCountInString(r.Name) > 80 {
		return errors.New("链路备注不能超过 80 个字符")
	}
	rawGroupName := r.GroupName
	if strings.ContainsAny(rawGroupName, "\n\r\x00") {
		return errors.New("监测分组名称包含无效字符")
	}
	r.GroupName = strings.TrimSpace(rawGroupName)
	if utf8.RuneCountInString(r.GroupName) > DashboardProbeGroupNameMax {
		return errors.New("监测分组名称不能超过 40 个字符")
	}
	if r.GroupNameAuto != nil {
		if *r.GroupNameAuto && r.GroupName != "" {
			return errors.New("自动跟随节点名称时不能同时指定自定义名称")
		}
		if !*r.GroupNameAuto && r.GroupName == "" {
			return errors.New("请输入监测分组名称")
		}
	} else {
		auto := r.GroupName == ""
		r.GroupNameAuto = &auto
	}
	if r.TargetMode != "" && r.TargetMode != "ip" {
		return errors.New("目标模式无效")
	}

	if r.Node1.NextAddress != "" || r.Node2.NextAddress != "" || r.Node1.NextUseNodeIP || r.Node2.NextUseNodeIP {
		return errors.New("仅中继节点可指定第二个探测地址")
	}
	if r.TargetMode == "ip" && r.Node2.UseNodeIP {
		return errors.New("自定义目标须使用固定 IP")
	}
	var firstIs6 bool
	if len(r.Nodes) > 0 {
		if len(r.Nodes) < 2 {
			return errors.New("全程监测至少需要 2 个节点")
		}
		if len(r.Nodes) > DashboardProbeMaxHops {
			return fmt.Errorf("单条全程监测链路最多支持 %d 个节点", DashboardProbeMaxHops)
		}
		if r.TargetMode == "ip" && len(r.Nodes) != 2 {
			return errors.New("自定义 IP 目标仅支持单跳探测")
		}
		seenAgents := map[string]bool{}
		var previousIs6 bool
		for i := range r.Nodes {
			ep := &r.Nodes[i]
			if r.TargetMode == "ip" && i > 0 && ep.UseNodeIP {
				return errors.New("自定义目标须使用固定 IP")
			}
			ep.AgentID = strings.TrimSpace(ep.AgentID)
			ep.InstanceID = strings.TrimSpace(ep.InstanceID)
			ep.Address = strings.TrimSpace(ep.Address)
			ep.Name = strings.TrimSpace(ep.Name)
			ip, err := DiagnosticAddress(ep.Address)
			if err != nil {
				return fmt.Errorf("第 %d 跳节点地址无效: %w", i+1, err)
			}
			ep.Address = ip.String()
			if i == 0 {
				firstIs6 = ip.Is6()
			} else if ip.Is6() != previousIs6 {
				return fmt.Errorf("第 %d 段两端必须使用相同 IP 地址族", i)
			}
			previousIs6 = ip.Is6()
			ep.NextAddress = strings.TrimSpace(ep.NextAddress)
			if ep.NextAddress != "" || ep.NextUseNodeIP {
				if i == 0 || i == len(r.Nodes)-1 {
					return errors.New("仅中继节点可指定第二个探测地址")
				}
				next, err := DiagnosticAddress(ep.NextAddress)
				if err != nil {
					return fmt.Errorf("中继 %d 的第二个探测地址无效: %w", i, err)
				}
				ep.NextAddress, previousIs6 = next.String(), next.Is6()
			}
			isLastCustomIP := r.TargetMode == "ip" && i == len(r.Nodes)-1
			if isLastCustomIP {
				if r.Bidirectional || ep.AgentID != "" || ep.InstanceID != "" {
					return errors.New("自定义 IP 目标仅支持单向探测且不可绑定托管目标节点")
				}
				if r.Nodes[0].Address == ep.Address {
					return errors.New("目标 IP 不能与源地址相同")
				}
			} else {
				if ep.AgentID == "" {
					return fmt.Errorf("请选择第 %d 跳托管节点", i+1)
				}
				if seenAgents[ep.AgentID] {
					return errors.New("同一监测链路中不可重复选择相同节点")
				}
				seenAgents[ep.AgentID] = true
			}
		}
		r.Node1 = r.Nodes[0]
		r.Node2 = r.Nodes[len(r.Nodes)-1]
	} else {
		r.Node1.AgentID = strings.TrimSpace(r.Node1.AgentID)
		r.Node1.InstanceID = strings.TrimSpace(r.Node1.InstanceID)
		r.Node1.Address = strings.TrimSpace(r.Node1.Address)
		r.Node2.AgentID = strings.TrimSpace(r.Node2.AgentID)
		r.Node2.InstanceID = strings.TrimSpace(r.Node2.InstanceID)
		r.Node2.Address = strings.TrimSpace(r.Node2.Address)

		if r.Node1.AgentID == "" {
			return errors.New("请选择源节点 A")
		}
		a, err := DiagnosticAddress(r.Node1.Address)
		if err != nil {
			return fmt.Errorf("源节点地址无效: %w", err)
		}
		b, err := DiagnosticAddress(r.Node2.Address)
		if err != nil {
			return fmt.Errorf("目标地址无效: %w", err)
		}
		firstIs6 = a.Is6()
		r.Node1.Address = a.String()
		r.Node2.Address = b.String()
		if a.Is6() != b.Is6() {
			return errors.New("源地址与目标地址必须使用相同 IP 地址族")
		}
		if r.TargetMode == "ip" && r.Node1.Address == r.Node2.Address {
			return errors.New("目标 IP 不能与源地址相同")
		}
		if r.TargetMode == "ip" {
			if r.Bidirectional || r.Node2.AgentID != "" || r.Node2.InstanceID != "" {
				return errors.New("自定义 IP 目标仅支持单向探测且不可绑定托管目标节点")
			}
		} else {
			if r.Node2.AgentID == "" {
				return errors.New("请选择目标节点 B")
			}
			if r.Node1.AgentID == r.Node2.AgentID {
				return errors.New("源节点与目标节点不能相同")
			}
		}
		r.Nodes = []DiagnosticEndpoint{r.Node1, r.Node2}
	}

	if r.Parameters.Tool == "" {
		r.Parameters.Tool = "ping"
	}
	if r.Parameters.Tool != "ping" {
		return errors.New("仪表盘延迟探测仅支持 ping 工具")
	}
	if r.Parameters.Protocol == "" {
		r.Parameters.Protocol = DashboardProbeDefaultProtocol
	}
	if r.Parameters.Protocol != "icmp" && r.Parameters.Protocol != "tcp" {
		return errors.New("探测协议仅支持 icmp 或 tcp")
	}
	for i := range r.Nodes {
		if r.Nodes[i].Port < 0 || r.Nodes[i].Port > 65535 {
			return fmt.Errorf("第 %d 跳节点端口需在 1 至 65535 之间", i+1)
		}
		if r.Parameters.Protocol != "tcp" {
			r.Nodes[i].Port = 0
		}
	}
	r.Node1 = r.Nodes[0]
	r.Node2 = r.Nodes[len(r.Nodes)-1]
	if r.Parameters.Provider == "" {
		r.Parameters.Provider = "disable-geoip"
	}
	if r.Parameters.Count == 0 {
		r.Parameters.Count = DashboardProbeDefaultCount
	}
	if r.Parameters.IntervalMS == 0 {
		r.Parameters.IntervalMS = DashboardProbeDefaultInterval
	}
	if r.Parameters.TimeoutMS == 0 {
		r.Parameters.TimeoutMS = DashboardProbeDefaultTimeout
	}
	if r.Parameters.MaxHops == 0 {
		r.Parameters.MaxHops = 30
	}
	if r.Parameters.Size == 0 {
		r.Parameters.Size = DashboardProbeDefaultSize
	}
	if r.Parameters.Port == 0 {
		r.Parameters.Port = DashboardProbeDefaultPort
	}
	if r.Parameters.Duration == 0 {
		r.Parameters.Duration = 5
	}
	if r.Parameters.Streams == 0 {
		r.Parameters.Streams = 1
	}
	if err := r.Parameters.Validate(firstIs6); err != nil {
		return err
	}
	if r.AutoIntervalSeconds == 0 {
		r.AutoIntervalSeconds = 60
	}
	if r.AutoIntervalSeconds < DashboardProbeMinIntervalSec || r.AutoIntervalSeconds > DashboardProbeMaxIntervalSec {
		return fmt.Errorf("自动探测周期需在 %d 至 %d 秒之间", DashboardProbeMinIntervalSec, DashboardProbeMaxIntervalSec)
	}
	return nil
}

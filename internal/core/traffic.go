package core

import (
	"encoding/json"
	"errors"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	LegacyTrafficPorts         = 256
	MaxTrafficPorts            = math.MaxUint16
	AgentFeatureTrafficBatches = "traffic-batches-v1"
	TrafficUpgradeRequired     = "此节点的流量监控超过旧版 Agent 的 256 个端口上限，请升级 Agent 后重试"
)

type TrafficProtocol string

const (
	TrafficProtocolTCP  TrafficProtocol = "tcp"
	TrafficProtocolUDP  TrafficProtocol = "udp"
	TrafficProtocolBoth TrafficProtocol = "both"
)

func (protocol TrafficProtocol) Valid() bool {
	return protocol == TrafficProtocolTCP || protocol == TrafficProtocolUDP || protocol == TrafficProtocolBoth
}

type TrafficCycle string

const (
	TrafficCycleMonthly TrafficCycle = "monthly"
	TrafficCycleYearly  TrafficCycle = "yearly"
)

func (cycle TrafficCycle) Valid() bool {
	return cycle == TrafficCycleMonthly || cycle == TrafficCycleYearly
}

// TrafficOwnership is derived from the authenticated configuration and instance owner.
type TrafficOwnership struct {
	OwnerID       string `json:"owner_id"`
	OwnerName     string `json:"owner_name"`
	IsCurrentUser bool   `json:"is_current_user"`
}

// PortTrafficPolicy is the control-plane definition and latest Agent-reported
// state for one listening port. Every discovered listener is monitored even
// when QuotaEnabled is false; LimitBytes and AutoBlock only take effect after
// an operator enables a quota.
type PortTrafficPolicy struct {
	TrafficOwnership
	ServiceStatus        string              `json:"service_status,omitempty"`
	DeploymentConfirmed  bool                `json:"deployment_confirmed"`
	ConfigID             string              `json:"config_id,omitempty"`
	ConfigVersion        int                 `json:"config_version,omitempty"`
	InboundTag           string              `json:"inbound_tag,omitempty"`
	SharedQuota          *SharedTrafficQuota `json:"shared_quota,omitempty"`
	ShareID              string              `json:"-"` // Durable binding, never supplied by a panel request.
	ShareUsedBytes       uint64              `json:"-"`
	ID                   string              `json:"id"`
	AgentID              string              `json:"agent_id"`
	Name                 string              `json:"name"`
	Engine               Engine              `json:"engine"`
	Port                 int                 `json:"port"`
	Protocol             TrafficProtocol     `json:"protocol"`
	Cycle                TrafficCycle        `json:"cycle"`
	CycleAnchor          time.Time           `json:"cycle_anchor"`
	LimitBytes           uint64              `json:"limit_bytes"`
	AutoBlock            bool                `json:"auto_block"`
	QuotaEnabled         bool                `json:"quota_enabled"`
	MonitoringEnabled    bool                `json:"monitoring_enabled"`
	Discovered           bool                `json:"discovered"`
	MetadataManaged      bool                `json:"-"` // Explicit operator edits must survive listener discovery.
	ResetGeneration      uint64              `json:"reset_generation"`
	ReceivedBytes        uint64              `json:"received_bytes"`
	SentBytes            uint64              `json:"sent_bytes"`
	UsedBytes            uint64              `json:"used_bytes"`
	ReceiveBPS           uint64              `json:"receive_bps"`
	SendBPS              uint64              `json:"send_bps"`
	PeriodStart          *time.Time          `json:"period_start,omitempty"`
	PeriodEnd            *time.Time          `json:"period_end,omitempty"`
	Blocked              bool                `json:"blocked"`
	EnforcementAvailable bool                `json:"enforcement_available"`
	EnforcementError     string              `json:"enforcement_error,omitempty"`
	LastReportedAt       *time.Time          `json:"last_reported_at,omitempty"`
	LastCollectedAt      *time.Time          `json:"last_collected_at,omitempty"`
	Accounting           *TrafficAccounting  `json:"accounting,omitempty"`
	CreatedAt            time.Time           `json:"created_at"`
	UpdatedAt            time.Time           `json:"updated_at"`
}

// UnmarshalJSON preserves the original enforcement behavior when an older
// control plane or persisted Agent state does not contain auto_block.
func (policy *PortTrafficPolicy) UnmarshalJSON(data []byte) error {
	type wirePolicy PortTrafficPolicy
	decoded := wirePolicy{AutoBlock: true, MonitoringEnabled: true}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*policy = PortTrafficPolicy(decoded)
	return nil
}

type PortTrafficPolicyRequest struct {
	AgentID     string          `json:"agent_id"`
	Name        string          `json:"name"`
	Engine      Engine          `json:"engine"`
	Port        int             `json:"port"`
	Protocol    TrafficProtocol `json:"protocol"`
	Cycle       TrafficCycle    `json:"cycle"`
	CycleAnchor time.Time       `json:"cycle_anchor"`
	LimitBytes  uint64          `json:"limit_bytes"`
	AutoBlock   *bool           `json:"auto_block,omitempty"`
}

// PortTrafficEndpoint is a listener discovered in a node-owned core
// configuration. It is deliberately separate from PortTrafficPolicy: a
// configured listener exists before an operator decides whether to attach a
// quota to it.
type PortTrafficEndpoint struct {
	TrafficOwnership
	ServiceStatus   string          `json:"service_status,omitempty"`
	AgentID         string          `json:"agent_id"`
	Name            string          `json:"name"`
	Engine          Engine          `json:"engine"`
	Port            int             `json:"port"`
	Protocol        TrafficProtocol `json:"protocol"`
	ConfigID        string          `json:"config_id,omitempty"`
	ShareID         string          `json:"share_id,omitempty"`
	ConfigVersion   int             `json:"config_version"`
	ConfigUpdatedAt time.Time       `json:"config_updated_at"`
}

// TrafficSyncSelection identifies a port without trusting client metadata.
type TrafficSyncSelection struct {
	AgentID string `json:"agent_id"`
	Port    int    `json:"port"`
}

type TrafficSyncCandidate struct {
	PortTrafficEndpoint
	Kind             string `json:"kind"` // new, changed, removed, unchanged or deleted
	PreviousPort     int    `json:"previous_port,omitempty"`
	DeploymentStatus string `json:"deployment_status"`
	BlockedReason    string `json:"blocked_reason,omitempty"`
}

type PortTrafficUsage struct {
	ProcessUsage   *SharedProcessUsage `json:"process_usage,omitempty"`
	ShareID        string              `json:"share_id,omitempty"`
	ShareUsedBytes uint64              `json:"share_used_bytes,omitempty"`
	Accounting     *TrafficAccounting  `json:"accounting,omitempty"`
	// CollectedAt identifies the actual sample, not the heartbeat or network
	// arrival. CounterEpoch changes only when the local accounting is reset.
	CollectedAt           time.Time `json:"collected_at,omitzero"`
	CounterEpoch          string    `json:"counter_epoch,omitempty"`
	LifetimeReceivedBytes uint64    `json:"lifetime_received_bytes,omitempty"`
	LifetimeSentBytes     uint64    `json:"lifetime_sent_bytes,omitempty"`
	PolicyID              string    `json:"policy_id"`
	ResetGeneration       uint64    `json:"reset_generation"`
	ReceivedBytes         uint64    `json:"received_bytes"`
	SentBytes             uint64    `json:"sent_bytes"`
	UsedBytes             uint64    `json:"used_bytes"`
	ReceiveBPS            uint64    `json:"receive_bps"`
	SendBPS               uint64    `json:"send_bps"`
	PeriodStart           time.Time `json:"period_start"`
	PeriodEnd             time.Time `json:"period_end"`
	Blocked               bool      `json:"blocked"`
	EnforcementAvailable  bool      `json:"enforcement_available"`
	EnforcementError      string    `json:"enforcement_error,omitempty"`
}

func equalAccounting(a, b *TrafficAccounting) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Source == b.Source &&
		a.Inbound == b.Inbound &&
		a.Mark == b.Mark &&
		a.ProcessEpoch == b.ProcessEpoch &&
		a.ClientReceived == b.ClientReceived &&
		a.ClientSent == b.ClientSent &&
		a.TargetReceived == b.TargetReceived &&
		a.TargetSent == b.TargetSent &&
		slices.Equal(a.Outbounds, b.Outbounds) &&
		maps.Equal(a.Counters, b.Counters)
}

// SameReading compares every traffic field except collection time. Both ends
// of an incremental session must agree, including on shared process counters.
func (a *PortTrafficUsage) SameReading(b *PortTrafficUsage) bool {
	return a.PolicyID == b.PolicyID &&
		(a.ProcessUsage == b.ProcessUsage || a.ProcessUsage != nil && b.ProcessUsage != nil && *a.ProcessUsage == *b.ProcessUsage) &&
		a.ShareID == b.ShareID &&
		a.ShareUsedBytes == b.ShareUsedBytes &&
		a.ResetGeneration == b.ResetGeneration &&
		a.ReceivedBytes == b.ReceivedBytes &&
		a.SentBytes == b.SentBytes &&
		a.UsedBytes == b.UsedBytes &&
		a.LifetimeReceivedBytes == b.LifetimeReceivedBytes &&
		a.LifetimeSentBytes == b.LifetimeSentBytes &&
		a.ReceiveBPS == b.ReceiveBPS &&
		a.SendBPS == b.SendBPS &&
		a.Blocked == b.Blocked &&
		a.EnforcementAvailable == b.EnforcementAvailable &&
		a.EnforcementError == b.EnforcementError &&
		a.CounterEpoch == b.CounterEpoch &&
		a.PeriodStart.Equal(b.PeriodStart) &&
		a.PeriodEnd.Equal(b.PeriodEnd) &&
		equalAccounting(a.Accounting, b.Accounting)
}

// TrafficAccounting records the actual attribution and cumulative components
// of one counter epoch. Network-layer and proxy-payload measurements must not
// be presented as interchangeable or backfilled into legacy listener history.
type TrafficAccounting struct {
	Source         string            `json:"source"`
	Inbound        string            `json:"inbound,omitempty"`
	Outbounds      []string          `json:"outbounds,omitempty"`
	Mark           uint32            `json:"mark,omitempty"`
	ProcessEpoch   string            `json:"process_epoch,omitempty"`
	ClientReceived uint64            `json:"client_received"`
	ClientSent     uint64            `json:"client_sent"`
	TargetReceived uint64            `json:"target_received"`
	TargetSent     uint64            `json:"target_sent"`
	Counters       map[string]uint64 `json:"counters,omitempty"`
}

func (value *TrafficAccounting) Valid() bool {
	if value == nil {
		return true
	}
	if value.Source != "listener" && value.Source != "core-api" && value.Source != "nft-dual" {
		return false
	}
	if len(value.Inbound) > 100 || len(value.ProcessEpoch) > 200 || len(value.Outbounds) > 64 || len(value.Counters) > 260 {
		return false
	}
	if value.ClientReceived > math.MaxInt64 || value.ClientSent > math.MaxInt64 || value.TargetReceived > math.MaxInt64 || value.TargetSent > math.MaxInt64 {
		return false
	}
	for _, tag := range append([]string{value.Inbound, value.ProcessEpoch}, value.Outbounds...) {
		if len(tag) > 200 || strings.ContainsAny(tag, "\x00\r\n") {
			return false
		}
	}
	for key, count := range value.Counters {
		if len(key) > 512 || strings.ContainsRune(key, '\x00') || count > math.MaxInt64 {
			return false
		}
	}
	return true
}

func ValidTrafficCounterEpoch(value string) bool {
	if len(value) != 32 {
		return false
	}
	for _, character := range value {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}

// PortTrafficDailyUsage is the durable UTC-day aggregate for one monitored
// port. It keeps a policy metadata snapshot so history remains meaningful
// after a policy is edited or removed.
type PortTrafficDailyUsage struct {
	PolicyID             string          `json:"policy_id"`
	AgentID              string          `json:"agent_id"`
	Name                 string          `json:"name"`
	Engine               Engine          `json:"engine"`
	Port                 int             `json:"port"`
	Protocol             TrafficProtocol `json:"protocol"`
	Day                  string          `json:"day"`
	ReceivedBytes        uint64          `json:"received_bytes"`
	SentBytes            uint64          `json:"sent_bytes"`
	UsedBytes            uint64          `json:"used_bytes"`
	UndatedSince         string          `json:"undated_since,omitempty"`
	UndatedReceivedBytes uint64          `json:"undated_received_bytes,omitempty"`
	UndatedSentBytes     uint64          `json:"undated_sent_bytes,omitempty"`
	// Subset of the undated bytes whose bounds prove the calendar month.
	MonthUndatedReceivedBytes uint64    `json:"month_undated_received_bytes,omitempty"`
	MonthUndatedSentBytes     uint64    `json:"month_undated_sent_bytes,omitempty"`
	PeakSampled               bool      `json:"peak_sampled"`
	PeakReceiveBPS            uint64    `json:"peak_receive_bps"`
	PeakSendBPS               uint64    `json:"peak_send_bps"`
	SampleCount               uint64    `json:"sample_count"`
	FirstReportedAt           time.Time `json:"first_reported_at"`
	LastReportedAt            time.Time `json:"last_reported_at"`
}

func ValidPortTrafficPolicyID(value string) bool {
	if len(value) != 20 || !strings.HasPrefix(value, "trf_") {
		return false
	}
	for _, character := range value[4:] {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}

func NormalizePortTrafficPolicyRequest(request PortTrafficPolicyRequest, now time.Time) (PortTrafficPolicyRequest, error) {
	request.AgentID = strings.TrimSpace(request.AgentID)
	request.Name = strings.TrimSpace(request.Name)
	request.CycleAnchor = UTCDate(request.CycleAnchor)
	if request.AgentID == "" {
		return PortTrafficPolicyRequest{}, errors.New("agent_id is required")
	}
	if request.Name == "" || utf8.RuneCountInString(request.Name) > 100 {
		return PortTrafficPolicyRequest{}, errors.New("name is required and must not exceed 100 characters")
	}
	if !request.Engine.Valid() {
		return PortTrafficPolicyRequest{}, errors.New("engine must be mihomo, xray, sing-box, or ss-rust")
	}
	if request.Port < 1 || request.Port > 65535 {
		return PortTrafficPolicyRequest{}, errors.New("port must be between 1 and 65535")
	}
	if !request.Protocol.Valid() {
		return PortTrafficPolicyRequest{}, errors.New("protocol must be tcp, udp, or both")
	}
	if !request.Cycle.Valid() {
		return PortTrafficPolicyRequest{}, errors.New("cycle must be monthly or yearly")
	}
	if request.CycleAnchor.IsZero() {
		return PortTrafficPolicyRequest{}, errors.New("cycle_anchor is required")
	}
	if request.CycleAnchor.After(UTCDate(now)) {
		return PortTrafficPolicyRequest{}, errors.New("cycle_anchor cannot be in the future")
	}
	// A zero limit marks a monitoring-only policy (no quota). The Agent never
	// sees this raw value: trafficPoliciesForAgent replaces it with a safe
	// unreachable limit before sending monitor-only policies over the wire.
	if request.LimitBytes > math.MaxInt64 {
		return PortTrafficPolicyRequest{}, errors.New("limit_bytes must not exceed 9223372036854775807")
	}
	if request.AutoBlock == nil {
		enabled := true
		request.AutoBlock = &enabled
	}
	return request, nil
}

func UTCDate(value time.Time) time.Time {
	if value.IsZero() {
		return time.Time{}
	}
	value = value.UTC()
	return time.Date(value.Year(), value.Month(), value.Day(), 0, 0, 0, 0, time.UTC)
}

// TrafficPeriodAt returns the calendar period containing now. The anchor day
// is retained across months and years, clamping only when a calendar period
// has fewer days (for example, January 31 resets on February 28/29).
func TrafficPeriodAt(anchor time.Time, cycle TrafficCycle, now time.Time) (time.Time, time.Time, error) {
	anchor = UTCDate(anchor)
	now = now.UTC()
	if anchor.IsZero() || !cycle.Valid() {
		return time.Time{}, time.Time{}, errors.New("invalid traffic period")
	}
	if now.Before(anchor) {
		return anchor, addTrafficPeriods(anchor, cycle, 1), nil
	}
	periods := now.Year() - anchor.Year()
	if cycle == TrafficCycleMonthly {
		periods = periods*12 + int(now.Month()-anchor.Month())
	}
	start := addTrafficPeriods(anchor, cycle, periods)
	if start.After(now) {
		periods--
		start = addTrafficPeriods(anchor, cycle, periods)
	}
	return start, addTrafficPeriods(anchor, cycle, periods+1), nil
}

func addTrafficPeriods(anchor time.Time, cycle TrafficCycle, periods int) time.Time {
	year, month := anchor.Year(), anchor.Month()
	if cycle == TrafficCycleMonthly {
		monthIndex := year*12 + int(month) - 1 + periods
		year = monthIndex / 12
		month = time.Month(monthIndex%12 + 1)
	} else {
		year += periods
	}
	day := anchor.Day()
	lastDay := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
	if day > lastDay {
		day = lastDay
	}
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

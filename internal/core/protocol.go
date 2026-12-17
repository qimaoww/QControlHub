package core

import "time"

type HeartbeatRequest struct {
	ManagedProxies      map[string]ProxyStatus  `json:"managed_proxies,omitempty"`
	Diagnostics         *DiagnosticCapabilities `json:"diagnostics,omitempty"`
	ProxyIngressReports []ProxyIngressReport    `json:"proxy_ingress_reports,omitempty"`
	Version             string                  `json:"version,omitempty"`
	OS                  string                  `json:"os,omitempty"`
	Arch                string                  `json:"arch,omitempty"`
	Runtime             map[Engine]RuntimeState `json:"runtime,omitempty"`
	Metrics             *HostMetrics            `json:"metrics,omitempty"`
	TrafficUsage        []PortTrafficUsage      `json:"traffic_usage,omitempty"`
	SharedInstances     []SharedInstanceStatus  `json:"shared_instances,omitempty"`
	Features            []string                `json:"features,omitempty"`
}

// HostPortObservation contains socket metadata only; it never transfers configuration ownership.
type HostPortObservation struct {
	ObservedAt time.Time `json:"observed_at"`
	Ports      []int     `json:"ports"`
}

type SharedInstanceStatus struct {
	ConfigID      string    `json:"config_id,omitempty"`
	ConfigVersion int       `json:"config_version,omitempty"`
	AppliedTaskID string    `json:"applied_task_id,omitempty"`
	TaskID        string    `json:"task_id,omitempty"`
	ObservedAt    time.Time `json:"observed_at,omitempty"`
	Reason        string    `json:"reason,omitempty"`
	Engine        Engine    `json:"engine"`
	ShareID       string    `json:"share_id"`
	Status        string    `json:"status"`
	CoreLogStatus string    `json:"core_log_status,omitempty"`
	CoreLogError  string    `json:"core_log_error,omitempty"`
	// CoreLogSource and CoreLogLastAt report the shared instance's transport and
	// its last delivered line, so per-instance health is attributable.
	CoreLogSource string     `json:"core_log_source,omitempty"`
	CoreLogLastAt *time.Time `json:"core_log_last_at,omitempty"`
}

const (
	WireHello                     = "hello"
	WireManagedCertificateSources = "managed_certificate_sources"
	WireManagedCertificateReport  = "managed_certificate_report"
	WireCertificateChallenges     = "certificate_challenges"
	WirePublicIPProbe             = "public_ip_probe"
	WireAgentPolicy               = "agent_policy"
	WireAgentTimeZone             = "agent_time_zone"
	WireAgentTimeZoneResult       = "agent_time_zone_result"
	WireHeartbeat                 = "heartbeat"
	WireMetrics                   = "metrics"
	WireTelemetryResync           = "telemetry_resync"
	WireTLSRecoveryQuery          = "tls_recovery_query"
	WireTLSRecoveryResult         = "tls_recovery_result"
	WireTask                      = "task"
	WireResult                    = "result"
	WireResultAck                 = "result_ack"
	WireCoreLogs                  = "core_logs"
	WireCoreLogsAck               = "core_logs_ack"
	WireError                     = "error"
)

type TaskResultEnvelope struct {
	TaskID string            `json:"task_id"`
	Result TaskResultRequest `json:"result"`
}

type WireMessage struct {
	TopologyProbeReceipts     bool                       `json:"topology_probe_receipts,omitempty"`
	TopologyProbeAck          *TopologyProbeAck          `json:"topology_probe_ack,omitempty"`
	TrafficOffset             int                        `json:"traffic_offset,omitempty"`
	TrafficTotal              int                        `json:"traffic_total,omitempty"`
	TLSRecovery               *TLSMigrationResult        `json:"tls_recovery,omitempty"`
	TLSProgress               *TLSMigrationProgress      `json:"tls_progress,omitempty"`
	Diagnostics               []DiagnosticCommand        `json:"diagnostics,omitempty"`
	DiagnosticResult          *DiagnosticResult          `json:"diagnostic_result,omitempty"`
	ManagedCertificateSources []ManagedCertificateSource `json:"managed_certificate_sources,omitempty"`
	ManagedCertificateReport  *ManagedCertificateReport  `json:"managed_certificate_report,omitempty"`
	CertificateChallenges     []HTTPChallenge            `json:"certificate_challenges,omitempty"`
	Type                      string                     `json:"type"`
	Heartbeat                 *HeartbeatRequest          `json:"heartbeat,omitempty"`
	Metrics                   *HostMetrics               `json:"metrics,omitempty"`
	TrafficUsage              []PortTrafficUsage         `json:"traffic_usage,omitempty"`
	Task                      *Task                      `json:"task,omitempty"`
	Result                    *TaskResultEnvelope        `json:"result,omitempty"`
	CoreLogs                  *CoreLogBatch              `json:"core_logs,omitempty"`
	TrafficPolicies           []PortTrafficPolicy        `json:"traffic_policies,omitempty"`
	// Preserve verified local enforcement until the initial heartbeat arrives.
	TrafficPoliciesPending bool `json:"traffic_policies_pending,omitempty"`
	// CompactTelemetry lets the control plane advertise on WireHello that it
	// preserves omitted static host snapshots (network_interfaces, bbr,
	// clock_sync) across incremental WireMetrics frames.
	CompactTelemetry bool `json:"compact_telemetry,omitempty"`
	// TrafficWatermarks on hello negotiates TrafficSampledAt on metrics.
	// A watermark reuses the last nonempty traffic section of this session,
	// replacing explicit rows and advancing the collection time of the rest.
	TrafficWatermarks   bool                  `json:"traffic_watermarks,omitempty"`
	TrafficSampledAt    time.Time             `json:"traffic_sampled_at,omitzero"`
	TelemetryFullSync   bool                  `json:"telemetry_full_sync,omitempty"`
	PublicIPProbe       *PublicIPProbeConfig  `json:"public_ip_probe,omitempty"`
	AgentPolicy         *AgentPolicy          `json:"agent_policy,omitempty"`
	AgentTimeZone       *AgentTimeZoneCommand `json:"agent_time_zone,omitempty"`
	AgentTimeZoneResult *AgentTimeZoneResult  `json:"agent_time_zone_result,omitempty"`
	TaskID              string                `json:"task_id,omitempty"`
	BatchID             string                `json:"batch_id,omitempty"`
	Error               string                `json:"error,omitempty"`
}

type AgentTimeZoneCommand struct {
	Revision int64  `json:"revision"`
	TimeZone string `json:"time_zone"`
}

type AgentTimeZoneResult struct {
	Revision int64  `json:"revision"`
	TimeZone string `json:"time_zone"`
	Error    string `json:"error,omitempty"`
}

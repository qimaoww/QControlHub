package core

import (
	"time"
)

const AgentBinaryDownloadTimeout = 6 * time.Minute

// Leave time for candidate validation, package activation and task reporting.
const AgentUpgradeLeaseTimeout = AgentBinaryDownloadTimeout + ManagedTLSOperationTimeout + 2*time.Minute

func (s TaskStatus) Valid() bool {
	switch s {
	case TaskPending, TaskRunning, TaskSucceeded, TaskFailed, TaskCanceled:
		return true
	default:
		return false
	}
}

type Action string

const (
	ActionValidate          Action = "validate"
	ActionDeploy            Action = "deploy"
	ActionStart             Action = "start"
	ActionStop              Action = "stop"
	ActionRestart           Action = "restart"
	ActionStatus            Action = "status"
	ActionInstall           Action = "install"
	ActionUninstall         Action = "uninstall"
	ActionReadConfig        Action = "read-config"
	ActionReadManagedConfig Action = "read-managed-config"
	ActionImportExisting    Action = "import-existing"
	ActionCheckNginx        Action = "check-nginx"
	ActionUpdateNginx       Action = "update-nginx"
	ActionCheckCaddy        Action = "check-caddy"
	ActionUpdateCaddy       Action = "update-caddy"
	ActionUpgradeAgent      Action = "upgrade-agent"
	ActionEnableBBR         Action = "enable-bbr"
	ActionDisableBBR        Action = "disable-bbr"
	ActionConfigureTCP      Action = "configure-tcp"
	ActionIPQuality         Action = "ip-quality"
	ActionNetworkDiagnostic Action = "network-diagnostic"
)

func (a Action) Valid() bool {
	switch a {
	case ActionMigrateTLS, ActionCheckNginx, ActionUpdateNginx, ActionCheckCaddy, ActionUpdateCaddy, ActionNetworkDiagnostic, ActionValidate, ActionDeploy, ActionStart, ActionStop, ActionRestart, ActionStatus, ActionInstall, ActionUninstall, ActionReadConfig, ActionReadManagedConfig, ActionImportExisting, ActionUpgradeAgent, ActionEnableBBR, ActionDisableBBR, ActionConfigureTCP, ActionIPQuality:
		return true
	default:
		return false
	}
}

func (a Action) SystemBBR() bool {
	return a == ActionEnableBBR || a == ActionDisableBBR || a == ActionConfigureTCP
}

func (a Action) AgentLevel() bool {
	return a == ActionMigrateTLS || a.ProxyComponent() != "" || a == ActionUpgradeAgent || a.SystemBBR() || a == ActionIPQuality || a == ActionNetworkDiagnostic
}

func (a Action) RequiresAgentManagement() bool {
	return (a.ProxyComponent() != "" && !a.ChecksProxy()) || a.SystemBBR() || a == ActionIPQuality
}

func (a Action) SharedInstanceOperation() bool {
	switch a {
	case ActionStart, ActionStop, ActionRestart, ActionStatus, ActionReadConfig, ActionReadManagedConfig:
		return true
	}
	return false
}

func (a Action) ChangesInstance() bool {
	return a == ActionDeploy || a == ActionStart || a == ActionStop || a == ActionRestart
}

type TaskStatus string

// CapabilityTransition exposes the last service action behind each node switch.
type CapabilityTransition struct {
	TaskID  string     `json:"task_id"`
	Status  TaskStatus `json:"status"`
	Enabled bool       `json:"enabled"`
}

const (
	TaskPending   TaskStatus = "pending"
	TaskRunning   TaskStatus = "running"
	TaskSucceeded TaskStatus = "succeeded"
	TaskFailed    TaskStatus = "failed"
	TaskCanceled  TaskStatus = "canceled"
)

type Task struct {
	IPQualityOptions       *IPQualityOptions       `json:"ip_quality_options,omitempty"`
	ForwardChain           bool                    `json:"forward_chain,omitempty"`
	ForwardOperationID     string                  `json:"forward_operation_id,omitempty"`
	TLSMigration           *TLSMigration           `json:"tls_migration,omitempty"`
	SubmissionID           string                  `json:"submission_id,omitempty"`
	ExistingSourceID       string                  `json:"existing_source_id,omitempty"`
	ImportSourceDigest     string                  `json:"import_source_digest,omitempty"`
	CertificateSync        bool                    `json:"-"`
	ManagedTLSCleanup      bool                    `json:"-"`
	Certificates           []DeploymentCertificate `json:"certificates,omitempty"`
	TLSFrontends           []TLSFrontend           `json:"tls_frontends,omitempty"`
	CNIPSource             *CNIPSource             `json:"cnip_source,omitempty"`
	SharedTrafficID        string                  `json:"shared_traffic_id,omitempty"`
	SharedInstance         bool                    `json:"shared_instance,omitempty"`
	TCPSettings            TCPSettings             `json:"tcp_settings,omitempty"`
	ID                     string                  `json:"id"`
	AgentID                string                  `json:"agent_id"`
	Action                 Action                  `json:"action"`
	Engine                 Engine                  `json:"engine"`
	ConfigID               string                  `json:"config_id,omitempty"`
	ConfigVersion          int                     `json:"config_version,omitempty"`
	ConfigContent          string                  `json:"config_content,omitempty"`
	MainlandAccessPolicies []MainlandAccessPolicy  `json:"mainland_access_policies,omitempty"`
	CoreVersion            string                  `json:"core_version,omitempty"`
	CoreSource             string                  `json:"core_source,omitempty"`
	InstallIfMissing       bool                    `json:"install_if_missing,omitempty"`
	Status                 TaskStatus              `json:"status"`
	Attempt                int                     `json:"attempt"`
	LeaseID                string                  `json:"lease_id,omitempty"`
	Output                 string                  `json:"output,omitempty"`
	Error                  string                  `json:"error,omitempty"`
	Reused                 bool                    `json:"reused,omitempty"`
	CreatedAt              time.Time               `json:"created_at"`
	StartedAt              *time.Time              `json:"started_at,omitempty"`
	FinishedAt             *time.Time              `json:"finished_at,omitempty"`
}

type TaskRequest struct {
	IPQualityOptions      IPQualityOptions `json:"-"`
	ExpectedTCPParameters TCPSettings      `json:"expected_tcp_parameters,omitempty"`
	ExistingSourceID      string           `json:"existing_source_id,omitempty"`
	// Optional comparison guard; the authenticated allocation still determines
	// the target. An empty value pins the main instance.
	ExpectedInstanceID *string `json:"expected_instance_id,omitempty"`
	// Reserved for atomic configuration submissions; never decoded from task JSON.
	MutationTaskID string `json:"-"`
	// The server's bundled Agent build, set only for conditional upgrade requests.
	SkipUpgradeVersion string `json:"-"`
	// Chain deployments require an installed core even if the heartbeat changed after preview.
	RequireInstalled bool `json:"-"`
	// Only controlled configuration submissions and their retries may request installation.
	InstallIfMissing      bool        `json:"-"`
	ExpectedConfigVersion int         `json:"expected_config_version,omitempty"`
	TCPSettings           TCPSettings `json:"tcp_settings,omitempty"`
	AgentID               string      `json:"agent_id"`
	Action                Action      `json:"action"`
	Engine                Engine      `json:"engine"`
	ConfigID              string      `json:"config_id,omitempty"`
	CoreVersion           string      `json:"core_version,omitempty"`
	CoreSource            string      `json:"core_source,omitempty"`
}

type ImportDependency struct {
	Field       string `json:"field"`
	Source      string `json:"source"`
	Resolved    string `json:"resolved"`
	Destination string `json:"destination"`
	Kind        string `json:"kind"`
}

type TaskResultRequest struct {
	TLSMigration       *TLSMigrationResult   `json:"tls_migration,omitempty"`
	ImportDependencies []ImportDependency    `json:"import_dependencies,omitempty"`
	ImportSourceDigest string                `json:"import_source_digest,omitempty"`
	ExecutedAttempt    int                   `json:"executed_attempt,omitempty"`
	DiagnosticDigest   string                `json:"diagnostic_digest,omitempty"`
	HostPorts          *HostPortObservation  `json:"host_ports,omitempty"`
	InstanceStatus     *SharedInstanceStatus `json:"instance_status,omitempty"`
	LeaseID            string                `json:"lease_id"`
	Success            bool                  `json:"success"`
	Output             string                `json:"output,omitempty"`
	Error              string                `json:"error,omitempty"`
	TrafficSettled     bool                  `json:"traffic_settled,omitempty"`
	IPQuality          *IPQualityResult      `json:"ip_quality,omitempty"`
}

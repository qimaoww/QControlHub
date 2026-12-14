package core

import (
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

type PanelSettings struct {
	CNIPSource                     *CNIPSource `json:"cnip_source"`
	ACMEEmail                      string      `json:"acme_email"`
	DefaultAgentEngines            []Engine    `json:"default_agent_engines"`
	Revision                       int64       `json:"revision"`
	PanelName                      string      `json:"panel_name"`
	PanelDescription               string      `json:"panel_description"`
	TimeZone                       string      `json:"time_zone"`
	TimeDisplay                    string      `json:"time_display"`
	UIFontScale                    int         `json:"ui_font_scale"`
	DefaultConfigEditor            string      `json:"default_config_editor"`
	TaskPageSize                   int         `json:"task_page_size"`
	TaskPollIntervalMS             int         `json:"task_poll_interval_ms"`
	AgentHeartbeatIntervalSeconds  int         `json:"agent_heartbeat_interval_seconds"`
	AgentMetricsIntervalSeconds    int         `json:"agent_metrics_interval_seconds"`
	AgentOfflineThresholdSeconds   int         `json:"agent_offline_threshold_seconds"`
	TaskStaleTimeoutSeconds        int         `json:"task_stale_timeout_seconds"`
	InstallTaskStaleTimeoutSeconds int         `json:"install_task_stale_timeout_seconds"`
	TaskMaxAttempts                int         `json:"task_max_attempts"`
	PublicIPProbeIntervalSeconds   int         `json:"public_ip_probe_interval_seconds"`
	CoreLogMinimumLevel            string      `json:"core_log_minimum_level"`
	ClientConnectionRetentionDays  int         `json:"client_connection_retention_days"`
	CoreLogRetentionDays           int         `json:"core_log_retention_days"`
	AgentCoreLogMaxMiB             int         `json:"agent_core_log_max_mib"`
	AgentCoreLogRotateCount        int         `json:"agent_core_log_rotate_count"`
	MetricRetentionDays            int         `json:"metric_retention_days"`
	AuditRetentionDays             int         `json:"audit_retention_days"`
	IPQualityRetentionDays         int         `json:"ip_quality_retention_days"`
	ToolRecordRetentionDays        int         `json:"tool_record_retention_days"`
	TaskRetentionDays              int         `json:"task_retention_days"`
	ConfigRevisionRetention        int         `json:"config_revision_retention"`
	WebhookURL                     string      `json:"webhook_url"`
	NotifyTaskFailed               bool        `json:"notify_task_failed"`
	NotifyAgentOffline             bool        `json:"notify_agent_offline"`
	NotifyAgentOnline              bool        `json:"notify_agent_online"`
	NotifyTrafficQuota             bool        `json:"notify_traffic_quota"`
	UpdatedAt                      time.Time   `json:"updated_at"`
}

func DefaultPanelSettings() PanelSettings {
	return PanelSettings{
		DefaultAgentEngines:            AllEngines(),
		Revision:                       1,
		PanelName:                      "QControlHub",
		PanelDescription:               "可信远程编排",
		TimeZone:                       "browser",
		TimeDisplay:                    "absolute-relative",
		UIFontScale:                    100,
		DefaultConfigEditor:            "structured",
		TaskPageSize:                   100,
		TaskPollIntervalMS:             600,
		AgentHeartbeatIntervalSeconds:  15,
		AgentMetricsIntervalSeconds:    1,
		AgentOfflineThresholdSeconds:   45,
		TaskStaleTimeoutSeconds:        120,
		InstallTaskStaleTimeoutSeconds: 360,
		TaskMaxAttempts:                3,
		PublicIPProbeIntervalSeconds:   300,
		CoreLogMinimumLevel:            "debug",
		CoreLogRetentionDays:           7,
		ClientConnectionRetentionDays:  30,
		AgentCoreLogMaxMiB:             16,
		AgentCoreLogRotateCount:        1,
		MetricRetentionDays:            7,
		AuditRetentionDays:             90,
		NotifyTaskFailed:               true,
		NotifyAgentOffline:             true,
		NotifyAgentOnline:              true,
		NotifyTrafficQuota:             true,
	}
}

func (settings PanelSettings) Validate() error {
	options := PanelSettingOptions()
	if err := ValidateACMEEmail(settings.ACMEEmail); err != nil {
		return err
	}
	if settings.CNIPSource != nil {
		if err := settings.CNIPSource.Validate(); err != nil {
			return err
		}
	}
	if err := ValidateEngineCapabilities(settings.DefaultAgentEngines); err != nil {
		return err
	}
	if settings.PanelName == "" {
		return errors.New("panel name is required")
	}
	if utf8.RuneCountInString(settings.PanelName) > 40 {
		return errors.New("panel name must not exceed 40 characters")
	}
	if utf8.RuneCountInString(settings.PanelDescription) > 120 {
		return errors.New("panel description must not exceed 120 characters")
	}
	if !oneOfString(settings.TimeZone, "browser", "Asia/Shanghai", "UTC") {
		return errors.New("unsupported time zone")
	}
	if !oneOfString(settings.TimeDisplay, "absolute-relative", "absolute") {
		return errors.New("unsupported time display")
	}
	if !oneOf(settings.UIFontScale, options["ui_font_scale"]...) {
		return errors.New("unsupported UI font scale")
	}
	if !oneOfString(settings.DefaultConfigEditor, "structured", "source") {
		return errors.New("unsupported default config editor")
	}
	if !oneOf(settings.TaskPageSize, options["task_page_size"]...) {
		return errors.New("unsupported task page size")
	}
	if !oneOf(settings.TaskPollIntervalMS, options["task_poll_interval_ms"]...) {
		return errors.New("unsupported task polling interval")
	}
	if !oneOf(settings.AgentHeartbeatIntervalSeconds, options["agent_heartbeat_interval_seconds"]...) || !oneOf(settings.AgentMetricsIntervalSeconds, options["agent_metrics_interval_seconds"]...) {
		return errors.New("unsupported agent reporting interval")
	}
	if !oneOf(settings.AgentOfflineThresholdSeconds, options["agent_offline_threshold_seconds"]...) || settings.AgentOfflineThresholdSeconds < settings.AgentHeartbeatIntervalSeconds*3 {
		return errors.New("offline threshold must be at least three heartbeat intervals")
	}
	if !oneOf(settings.TaskStaleTimeoutSeconds, options["task_stale_timeout_seconds"]...) || !oneOf(settings.InstallTaskStaleTimeoutSeconds, options["install_task_stale_timeout_seconds"]...) || !oneOf(settings.TaskMaxAttempts, options["task_max_attempts"]...) {
		return errors.New("unsupported task recovery policy")
	}
	if !oneOf(settings.PublicIPProbeIntervalSeconds, options["public_ip_probe_interval_seconds"]...) {
		return errors.New("unsupported public IP probe interval")
	}
	if !oneOfString(settings.CoreLogMinimumLevel, "debug", "info", "warning", "error", "critical", "off") {
		return errors.New("unsupported core log minimum level")
	}
	if !oneOf(settings.CoreLogRetentionDays, options["core_log_retention_days"]...) || !oneOf(settings.AgentCoreLogMaxMiB, options["agent_core_log_max_mib"]...) || !oneOf(settings.AgentCoreLogRotateCount, options["agent_core_log_rotate_count"]...) {
		return errors.New("unsupported core log retention policy")
	}
	if settings.ClientConnectionRetentionDays < 0 || settings.ClientConnectionRetentionDays > 3650 {
		return errors.New("client IP history retention must be between 0 and 3650 days")
	}
	if !oneOf(settings.IPQualityRetentionDays, options["ip_quality_retention_days"]...) ||
		!oneOf(settings.ToolRecordRetentionDays, options["tool_record_retention_days"]...) ||
		!oneOf(settings.MetricRetentionDays, options["metric_retention_days"]...) || !oneOf(settings.AuditRetentionDays, options["audit_retention_days"]...) || !oneOf(settings.TaskRetentionDays, options["task_retention_days"]...) || !oneOf(settings.ConfigRevisionRetention, options["config_revision_retention"]...) {
		return errors.New("unsupported database retention policy")
	}
	settings.WebhookURL = strings.TrimSpace(settings.WebhookURL)
	if settings.WebhookURL != "" {
		if utf8.RuneCountInString(settings.WebhookURL) > 500 {
			return errors.New("webhook URL must not exceed 500 characters")
		}
		parsed, err := url.Parse(settings.WebhookURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return errors.New("webhook URL must be an absolute http(s) URL")
		}
	}
	return nil
}

func oneOf(value int, allowed ...int) bool {
	for _, candidate := range allowed {
		if value == candidate {
			return true
		}
	}
	return false
}

func oneOfString(value string, allowed ...string) bool {
	for _, candidate := range allowed {
		if value == candidate {
			return true
		}
	}
	return false
}

package api

import (
	"net/http"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

func panelSettingsResponse(settings core.PanelSettings) core.PanelSettings { return settings }

func (s *Server) getSettings(w http.ResponseWriter, request *http.Request) {
	settings, err := s.store.PanelSettings(request.Context())
	if err != nil {
		writeInternalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, panelSettingsResponse(settings))
}

func (s *Server) putSettings(w http.ResponseWriter, request *http.Request) {
	previous, previousErr := s.store.PanelSettings(request.Context())
	if previousErr != nil {
		writeInternalError(w, previousErr)
		return
	}
	var input struct {
		core.PanelSettings
		IPQualityRetentionDays        *int    `json:"ip_quality_retention_days"`
		ToolRecordRetentionDays       *int    `json:"tool_record_retention_days"`
		ACMEEmail                     *string `json:"acme_email"`
		ClientConnectionRetentionDays *int    `json:"client_connection_retention_days"`
	}
	if err := decodeJSON(w, request, &input, 16<<10); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	settings := input.PanelSettings
	settings.IPQualityRetentionDays = previous.IPQualityRetentionDays
	settings.ToolRecordRetentionDays = previous.ToolRecordRetentionDays
	if input.IPQualityRetentionDays != nil {
		settings.IPQualityRetentionDays = *input.IPQualityRetentionDays
	}
	if input.ToolRecordRetentionDays != nil {
		settings.ToolRecordRetentionDays = *input.ToolRecordRetentionDays
	}
	settings.ACMEEmail = previous.ACMEEmail
	if input.ACMEEmail != nil {
		settings.ACMEEmail = *input.ACMEEmail
	}
	settings.ClientConnectionRetentionDays = previous.ClientConnectionRetentionDays
	if input.ClientConnectionRetentionDays != nil {
		settings.ClientConnectionRetentionDays = *input.ClientConnectionRetentionDays
	}
	ids, err := s.store.OwnedAgentIDs(request.Context())
	if err != nil {
		writeInternalError(w, err)
		return
	}
	if _, key := requestAPIKey(request); key && settings.Revision < 1 {
		writeError(w, 400, "Key 更新设置必须提供当前 revision")
		return
	}
	expectedRevision := settings.Revision
	var saved core.PanelSettings
	if expectedRevision > 0 {
		saved, err = s.store.SavePanelSettingsRevision(request.Context(), settings, expectedRevision)
	} else {
		// Cached pre-v37 frontends do not send revision or any newly introduced
		// policy fields. The store preserves those fields as one compatibility
		// unit while the new UI gets optimistic concurrency protection.
		saved, err = s.store.SavePanelSettings(request.Context(), settings)
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	s.recordAudit(request, "settings.saved", "", "api")
	if agentPolicyChanged(previous, saved) {
		refresh := func() {
			for _, id := range ids {
				s.RefreshAgentPolicy(id)
			}
		}
		if !store.AfterRequestCommit(request.Context(), refresh) {
			refresh()
		}
	}
	writeJSON(w, http.StatusOK, panelSettingsResponse(saved))
}

func agentPolicyChanged(left, right core.PanelSettings) bool {
	return left.AgentHeartbeatIntervalSeconds != right.AgentHeartbeatIntervalSeconds ||
		left.AgentMetricsIntervalSeconds != right.AgentMetricsIntervalSeconds ||
		left.AgentOfflineThresholdSeconds != right.AgentOfflineThresholdSeconds ||
		left.PublicIPProbeIntervalSeconds != right.PublicIPProbeIntervalSeconds ||
		left.AgentCoreLogMaxMiB != right.AgentCoreLogMaxMiB ||
		left.AgentCoreLogRotateCount != right.AgentCoreLogRotateCount
}

func (s *Server) getDeploymentSettings(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"control_plane_version":        s.controlPlaneVersion,
		"agent_package_version":        s.agentVersion,
		"secure_transport":             s.secureTransport,
		"database_tls_verified":        s.databaseTLSVerified,
		"config_encryption_configured": s.configEncryptionConfigured,
		"webhook_signing_configured":   s.webhookSigningConfigured,
		"trusted_proxy_count":          len(s.trustedProxies),
	})
}

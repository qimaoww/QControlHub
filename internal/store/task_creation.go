package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
)

func (s *Store) CreateTask(ctx context.Context, request core.TaskRequest) (core.Task, error) {
	return s.createTask(ctx, request, 0)
}

func (s *Store) createTask(ctx context.Context, request core.TaskRequest, readCacheMaxAge time.Duration) (core.Task, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return core.Task{}, err
	}
	defer tx.Rollback(ctx)
	task, err := s.createTaskTx(ctx, tx, request, readCacheMaxAge)
	if err != nil {
		return core.Task{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return core.Task{}, err
	}
	if !task.Reused {
		s.signalTaskReadyAfterCommit(ctx, task.AgentID)
	}
	return task, nil
}

// The caller commits before notifying the Agent. This also allows a preset
// revision and its exact task snapshot to be published in one transaction.
func (s *Store) createTaskTx(ctx context.Context, tx pgx.Tx, request core.TaskRequest, readCacheMaxAge time.Duration, certificateSyncVersion ...int) (core.Task, error) {
	if request.ExistingSourceID != "" && (request.Action != core.ActionReadConfig || !core.ValidExistingSourceID(request.ExistingSourceID)) {
		return core.Task{}, fmt.Errorf("%w: invalid existing source selection", ErrInvalid)
	}
	if request.Action == core.ActionMigrateTLS {
		return core.Task{}, fmt.Errorf("%w: use the TLS frontend migration endpoint", ErrInvalid)
	}
	if request.Action == core.ActionNetworkDiagnostic {
		return core.Task{}, fmt.Errorf("%w: use network-diagnostics API", ErrInvalid)
	}
	scope := scopeForConfig(ctx)
	var configIDs []string
	if scope.Admin && request.ConfigID != "" {
		configIDs = append(configIDs, request.ConfigID)
	}
	if err := lockAgentUser(ctx, tx, configIDs...); err != nil {
		return core.Task{}, err
	}
	if err := requireTaskPermission(ctx, tx, request.Action, false); err != nil {
		return core.Task{}, err
	}
	if err := requireAgentAccess(ctx, tx, request.AgentID); err != nil {
		return core.Task{}, err
	}
	sharedRecipient, err := sharedInstanceRecipient(ctx, tx, request.AgentID)
	if err != nil {
		return core.Task{}, err
	}
	if request.Action != core.ActionInstall && request.Action != core.ActionDeploy && request.Action != core.ActionValidate &&
		!(sharedRecipient && request.Action.SharedInstanceOperation()) && request.Action != core.ActionStatus {
		if err := requireAgentAdministration(ctx, tx, request.AgentID); err != nil {
			return core.Task{}, err
		}
	}
	if request.InstallIfMissing && (request.Action != core.ActionValidate && request.Action != core.ActionDeploy ||
		request.ExpectedConfigVersion < 1 || request.CoreVersion != "" || request.CoreSource != "") {
		return core.Task{}, fmt.Errorf("%w: automatic installation requires an exact configuration revision and validate or deploy intent", ErrInvalid)
	}
	if request.ExpectedConfigVersion < 0 || (request.ExpectedConfigVersion != 0 && request.Action != core.ActionDeploy && request.Action != core.ActionValidate && request.Action != core.ActionImportExisting) {
		return core.Task{}, fmt.Errorf("%w: expected configuration version requires a configuration task", ErrInvalid)
	}
	if expected := request.ExpectedTCPParameters; expected != nil {
		if request.Action != core.ActionConfigureTCP || len(expected) != len(request.TCPSettings) {
			return core.Task{}, fmt.Errorf("%w: expected_tcp_parameters must match configure-tcp settings", ErrInvalid)
		}
		for key := range request.TCPSettings {
			if strings.TrimSpace(expected[key]) == "" || len(expected[key]) > 100 {
				return core.Task{}, fmt.Errorf("%w: missing or invalid TCP baseline", ErrInvalid)
			}
		}
	}
	if request.Action == core.ActionConfigureTCP {
		settings, err := core.NormalizeTCPSettings(request.TCPSettings)
		if err != nil {
			return core.Task{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		request.TCPSettings = settings
	} else if len(request.TCPSettings) != 0 {
		return core.Task{}, fmt.Errorf("%w: TCP settings are only accepted by configure-tcp", ErrInvalid)
	}
	if !request.Action.Valid() {
		return core.Task{}, fmt.Errorf("%w: unsupported action %q", ErrInvalid, request.Action)
	}
	if request.Action.AgentLevel() {
		if request.Engine != "" || request.ConfigID != "" || request.CoreVersion != "" {
			return core.Task{}, fmt.Errorf("%w: agent-level tasks cannot reference an engine, configuration, or core version", ErrInvalid)
		}
	} else if !request.Engine.Valid() {
		return core.Task{}, fmt.Errorf("%w: unsupported engine %q", ErrInvalid, request.Engine)
	}
	if !request.Action.AgentLevel() {
		if err := requireAgentEngineAccess(ctx, tx, request.AgentID, request.Engine); err != nil {
			return core.Task{}, err
		}
	}
	if request.Action == core.ActionInstall {
		normalizedVersion, versionErr := core.NormalizeCoreVersionSelector(request.CoreVersion)
		if versionErr != nil {
			return core.Task{}, fmt.Errorf("%w: %v", ErrInvalid, versionErr)
		}
		request.CoreVersion = normalizedVersion
		source, sourceErr := core.NormalizeCoreSource(request.Engine, normalizedVersion, request.CoreSource)
		if sourceErr != nil {
			return core.Task{}, fmt.Errorf("%w: %v", ErrInvalid, sourceErr)
		}
		request.CoreSource = source
		if request.ConfigID != "" {
			return core.Task{}, fmt.Errorf("%w: install tasks cannot reference a configuration", ErrInvalid)
		}
	} else {
		if request.Action == core.ActionUninstall && (request.ConfigID != "" || request.CoreVersion != "" || request.CoreSource != "") {
			return core.Task{}, fmt.Errorf("%w: uninstall tasks cannot reference a configuration, core version, or source", ErrInvalid)
		}
		if request.CoreSource != "" {
			return core.Task{}, fmt.Errorf("%w: core source is only applicable to Mihomo development installs", ErrInvalid)
		}
		request.CoreSource = ""
		request.CoreVersion = ""
	}
	var capabilitiesJSON, supportedJSON, featuresJSON, runtimeJSON []byte
	var agentVersion string
	if err := tx.QueryRow(ctx, `SELECT capabilities,COALESCE(supported_capabilities,capabilities),features,runtime,version
		FROM agents WHERE id=$1 AND revoked_at IS NULL FOR UPDATE`, request.AgentID).
		Scan(&capabilitiesJSON, &supportedJSON, &featuresJSON, &runtimeJSON, &agentVersion); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return core.Task{}, fmt.Errorf("agent: %w", ErrNotFound)
		}
		return core.Task{}, err
	}
	if err := rejectPendingTLSMigration(ctx, tx, request.AgentID); err != nil {
		return core.Task{}, err
	}
	if request.ExpectedInstanceID != nil {
		instanceID := ""
		if sharedRecipient {
			if err := tx.QueryRow(ctx, `SELECT id FROM agent_shares
				WHERE user_id=$1 AND agent_id=$2 AND enabled AND status='accepted' AND $3=ANY(engines)`,
				scope.OwnerID, request.AgentID, request.Engine).Scan(&instanceID); err != nil {
				return core.Task{}, mapError(err)
			}
		}
		if *request.ExpectedInstanceID != instanceID {
			return core.Task{}, fmt.Errorf("%w: target instance changed; select the node again", ErrConflict)
		}
	}
	var capabilities []core.Engine
	if err := json.Unmarshal(capabilitiesJSON, &capabilities); err != nil {
		return core.Task{}, err
	}
	var supported []core.Engine
	if err := json.Unmarshal(supportedJSON, &supported); err != nil {
		return core.Task{}, err
	}
	var features []string
	if err := json.Unmarshal(featuresJSON, &features); err != nil {
		return core.Task{}, err
	}
	var runtime map[core.Engine]core.RuntimeState
	if err := json.Unmarshal(runtimeJSON, &runtime); err != nil {
		return core.Task{}, err
	}
	if (!sharedRecipient && (request.Action == core.ActionReadConfig || request.Action == core.ActionReadManagedConfig)) || request.Action == core.ActionImportExisting {
		if err := requireHostConfigRead(ctx, tx, request.AgentID, request.Engine); err != nil {
			return core.Task{}, err
		}
	}
	if request.Action == core.ActionUpgradeAgent {
		if !containsFeature(features, core.AgentFeatureSelfUpgrade) {
			return core.Task{}, fmt.Errorf("%w: this Agent does not support remote upgrades; run the current one-click installation once", ErrConflict)
		}
		if request.SkipUpgradeVersion != "" && agentVersion == request.SkipUpgradeVersion {
			return core.Task{}, ErrAgentAlreadyCurrent
		}
	}
	if request.Action.ProxyComponent() != "" && !containsFeature(features, core.AgentFeatureManagedProxies) {
		return core.Task{}, fmt.Errorf("%w: 需升级 QAgent", ErrConflict)
	}
	if mode := request.Action.ProxyComponent(); mode != "" {
		keyID, _ := apiKeyTaskIdentity(ctx)
		// The agent row is locked. Reuse the same submitter's identical task
		// below, and exclude competing operations on this component.
		var busy bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE agent_id=$1
			AND action IN ($2,$3) AND status IN ('pending','running')
			AND (action<>$4 OR owner_id<>$5 OR api_key_id<>$6))`, request.AgentID,
			"check-"+mode, "update-"+mode, request.Action, scope.OwnerID, keyID).Scan(&busy); err != nil {
			return core.Task{}, err
		}
		if busy {
			return core.Task{}, fmt.Errorf("%w: 此组件已有检查或更新任务，请等待任务结束", ErrConflict)
		}
	}
	if request.Action.SystemBBR() && !containsFeature(features, core.AgentFeatureSystemBBR) {
		return core.Task{}, fmt.Errorf("%w: upgrade this Agent before managing system BBR", ErrConflict)
	}
	if request.Action == core.ActionIPQuality {
		if err := s.checkIPQualityTaskTx(ctx, tx, request.AgentID, features, request.IPQualityOptions); err != nil {
			return core.Task{}, err
		}
	}
	if request.Action.SystemBBR() {
		if err := checkSystemTCPTask(ctx, tx, request, scope.OwnerID); err != nil {
			return core.Task{}, err
		}
	}
	if !request.Action.AgentLevel() {
		if err := rejectPendingCapabilityTransition(ctx, tx, request.AgentID, request.Engine); err != nil {
			return core.Task{}, err
		}
		// A disabled capability may still have an installed binary. Its owner
		// must be able to remove that binary without starting the service again.
		uninstallDisabled := request.Action == core.ActionUninstall &&
			containsEngine(supported, request.Engine) && runtime[request.Engine].Installed
		if !containsEngine(capabilities, request.Engine) && !uninstallDisabled {
			if !containsEngine(supported, request.Engine) {
				return core.Task{}, fmt.Errorf("%w: engine is not supported by this Agent", ErrInvalid)
			}
			return core.Task{}, fmt.Errorf("%w: engine capability is disabled on this Agent", ErrConflict)
		}
		if request.RequireInstalled && !runtime[request.Engine].Installed {
			return core.Task{}, fmt.Errorf("%w: 内核未安装或状态未知", ErrConflict)
		}
		if reason := strings.TrimSpace(runtime[request.Engine].ManagedBlockReason(features, sharedRecipient)); reason != "" {
			return core.Task{}, fmt.Errorf("%w: %s managed target cannot execute this operation: %s", ErrConflict, request.Engine, reason)
		}
	}
	if !sharedRecipient && (request.Action == core.ActionReadConfig || request.Action == core.ActionImportExisting) && runtime[request.Engine].ExistingConfigUnsupportedReason != "" {
		return core.Task{}, fmt.Errorf("%w: 导入来源不可用：%s", ErrConflict, runtime[request.Engine].ExistingConfigUnsupportedReason)
	}
	if (request.Action == core.ActionValidate || request.Action == core.ActionDeploy) &&
		!containsFeature(features, core.AgentFeatureIndependentEgress) {
		return core.Task{}, fmt.Errorf("%w: upgrade the Agent before validating or deploying independent exits", ErrConflict)
	}
	if request.InstallIfMissing && !containsFeature(features, core.AgentFeaturePresetAutoInstall) {
		return core.Task{}, fmt.Errorf("%w: upgrade the Agent before automatically installing a stable core with an inbound", ErrConflict)
	}
	if request.Action == core.ActionReadManagedConfig && !containsFeature(features, core.AgentFeatureManagedConfigRead) {
		return core.Task{}, fmt.Errorf("%w: this Agent cannot read the managed configuration independently; upgrade the Agent through the panel first", ErrConflict)
	}
	if request.Action == core.ActionUninstall {
		if !containsFeature(features, core.AgentFeatureCoreUninstall) {
			return core.Task{}, fmt.Errorf("%w: upgrade this Agent before uninstalling a managed core", ErrConflict)
		}
		var shared bool
		if err := tx.QueryRow(ctx, `SELECT
			EXISTS(SELECT 1 FROM agent_shares WHERE agent_id=$1 AND enabled AND $2=ANY(engines))
			OR EXISTS(SELECT 1 FROM agent_shared_instance_ownership WHERE agent_id=$1 AND engine=$2 AND (running OR uncertain))`,
			request.AgentID, request.Engine).Scan(&shared); err != nil {
			return core.Task{}, err
		}
		if shared {
			return core.Task{}, fmt.Errorf("%w: remove enabled shared allocations and stop shared core instances before uninstalling this core", ErrConflict)
		}
	}
	if !sharedRecipient && (request.Action == core.ActionStart || request.Action == core.ActionRestart) {
		if err := requireSafeEngineStart(ctx, tx, request.AgentID, request.Engine); err != nil {
			return core.Task{}, err
		}
	}
	if request.Action == core.ActionInstall && request.Engine == core.EngineMihomo &&
		request.CoreVersion == core.CoreVersionDevelopment &&
		request.CoreSource == string(core.CoreSourceMirror) &&
		!containsFeature(features, core.AgentFeatureMihomoDevelopmentSource) {
		return core.Task{}, fmt.Errorf("%w: this Agent does not support the Mihomo Alpha mirror source; upgrade the Agent through the panel first", ErrConflict)
	}
	if request.Action == core.ActionReadConfig && !sharedRecipient && len(runtime[request.Engine].ExistingSources) > 1 && request.ExistingSourceID == "" {
		return core.Task{}, fmt.Errorf("%w: select an existing system service", ErrInvalid)
	}
	if request.ExistingSourceID != "" && !containsFeature(features, core.AgentFeatureImportDependencies) {
		return core.Task{}, fmt.Errorf("%w: upgrade Agent before selecting existing services", ErrConflict)
	}
	if request.ExistingSourceID != "" {
		if sharedRecipient {
			return core.Task{}, ErrForbidden
		}
		found := false
		for _, source := range runtime[request.Engine].ExistingSources {
			if source.ID == request.ExistingSourceID {
				found = true
			}
		}
		if !found {
			return core.Task{}, fmt.Errorf("%w: discovered source changed; refresh the node", ErrConflict)
		}
		readCacheMaxAge = 0
	}
	if readCacheMaxAge > 0 && !sharedRecipient {
		// Cache reuse is a task-creation optimization, never an authorization or
		// validation shortcut. The Agent lock also serializes it with dispatch
		// and snapshot invalidation.
		recent, err := s.recentReadTask(ctx, tx, request.AgentID, request.Engine, request.Action, readCacheMaxAge)
		if err == nil {
			recent.Reused = true
			return recent, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return core.Task{}, err
		}
	}

	task := core.Task{
		IPQualityOptions: request.IPQualityOptions.NonDefault(),
		ExistingSourceID: request.ExistingSourceID,
		InstallIfMissing: request.InstallIfMissing,
		TCPSettings:      request.TCPSettings,
		AgentID:          request.AgentID, Action: request.Action, Engine: request.Engine,
		ConfigID: request.ConfigID, CoreVersion: request.CoreVersion, CoreSource: request.CoreSource,
		Status: core.TaskPending, CreatedAt: time.Now().UTC(),
	}
	if task.TCPSettings == nil {
		task.TCPSettings = core.TCPSettings{}
	}
	if sharedRecipient && task.Action.SharedInstanceOperation() {
		if err := s.prepareSharedInstanceOperationTx(ctx, tx, &task, features); err != nil {
			return core.Task{}, err
		}
		if readCacheMaxAge > 0 {
			recent, err := s.recentReadTask(ctx, tx, request.AgentID, request.Engine, request.Action, readCacheMaxAge)
			if err == nil {
				recent.Reused = true
				return recent, nil
			}
			if !errors.Is(err, ErrNotFound) {
				return core.Task{}, err
			}
		}
	}
	if task.Action == core.ActionInstall {
		if err := prepareCoreInstallScopeTx(ctx, tx, &task, features); err != nil {
			return core.Task{}, err
		}
	}
	if request.Action == core.ActionDeploy || request.Action == core.ActionValidate || request.Action == core.ActionImportExisting {
		var configEngine core.Engine
		var configAgentID, configOwnerID string
		configArgs := []any{request.ConfigID}
		configWhere := ownerClause(ctx, "owner_id", &configArgs)
		err := tx.QueryRow(ctx, `SELECT engine,content,version,COALESCE(agent_id,''),owner_id FROM configs WHERE id=$1 AND deleted_at IS NULL`+configWhere+` FOR UPDATE`, configArgs...).Scan(&configEngine, &task.ConfigContent, &task.ConfigVersion, &configAgentID, &configOwnerID)
		if errors.Is(err, pgx.ErrNoRows) {
			return core.Task{}, fmt.Errorf("configuration: %w", ErrNotFound)
		}
		if err != nil {
			return core.Task{}, err
		}
		if configEngine != request.Engine {
			return core.Task{}, fmt.Errorf("%w: task engine does not match configuration engine", ErrInvalid)
		}
		if request.ExpectedConfigVersion != 0 && task.ConfigVersion != request.ExpectedConfigVersion {
			return core.Task{}, fmt.Errorf("%w: configuration changed after saving; no task was submitted, reload before deployment", ErrConflict)
		}
		if len(certificateSyncVersion) > 0 {
			if request.Action != core.ActionDeploy {
				return core.Task{}, ErrInvalid
			}
			appliedVersion := certificateSyncVersion[0]
			// The latest revision guard above remains in force. Only this internal
			// maintenance path may select the confirmed deployed snapshot.
			if task.ConfigVersion != appliedVersion {
				if err = tx.QueryRow(ctx, `SELECT content FROM config_revisions WHERE config_id=$1 AND version=$2`, task.ConfigID, appliedVersion).Scan(&task.ConfigContent); err != nil {
					return core.Task{}, mapError(err)
				}
			}
			task.ConfigVersion, task.CertificateSync = appliedVersion, true
			if err = validateCertificateSyncTargetTx(ctx, tx, task, configOwnerID); err != nil {
				return core.Task{}, err
			}
		}
		if request.Action == core.ActionImportExisting && configAgentID != request.AgentID {
			return core.Task{}, fmt.Errorf("%w: existing service migration requires this agent's saved snapshot", ErrInvalid)
		}
		if configAgentID != "" && configAgentID != request.AgentID {
			return core.Task{}, fmt.Errorf("%w: node-owned configuration cannot be deployed to another agent", ErrInvalid)
		}
		task.ConfigContent, err = s.decryptContent(task.ConfigContent)
		if err != nil {
			return core.Task{}, err
		}
		processMode, err := configUsesProcessMetering(ctx, tx, task.AgentID, configOwnerID)
		if err != nil {
			return core.Task{}, err
		}
		task.ConfigContent, err = s.compileConfigManagementRuntime(ctx, tx, task.ConfigID, task.ConfigVersion, task.Engine, task.ConfigContent, processMode)
		if err != nil {
			return core.Task{}, err
		}
		settings, settingsErr := s.panelSettingsForOwner(ctx, tx, scopeForConfig(ctx).OwnerID)
		if settingsErr != nil {
			return core.Task{}, settingsErr
		}
		if settings.CNIPSource != nil && settings.CNIPSource.Custom() && request.Action != core.ActionImportExisting {
			if !containsFeature(features, core.AgentFeatureCNIPSource) {
				return core.Task{}, fmt.Errorf("%w: 请先升级 Agent，以支持自定义 CN IP 数据源", ErrConflict)
			}
			source := *settings.CNIPSource
			task.CNIPSource = &source
		}
		if configAgentID != "" && !task.CertificateSync && (task.Action == core.ActionValidate || task.Action == core.ActionDeploy) {
			if err := s.validateForwardDeployment(ctx, tx, task, configOwnerID); err != nil {
				return core.Task{}, err
			}
		}
		if request.Action == core.ActionValidate || request.Action == core.ActionDeploy {
			planner := serverconfig.PrepareIndependentEgress
			if processMode {
				planner = serverconfig.SharedProcessPlan
			}
			plan, err := planner(task.Engine, task.ConfigContent)
			if err != nil {
				return core.Task{}, fmt.Errorf("%w: 独立出口校验失败：%v", ErrInvalid, err)
			}
			// Snapshot the actual compiled plan; the saved revision stays editable.
			task.ConfigContent = plan.Content
		}
		task.TLSFrontends, err = s.managedTLSFrontendsTx(ctx, tx, task.ConfigID, task.ConfigVersion, task.Engine, task.ConfigContent)
		if err != nil {
			return core.Task{}, err
		}
		if task.Engine == core.EngineMihomo && !containsFeature(features, core.AgentFeatureXHTTPTLS) {
			for _, input := range serverconfig.ParseAll(task.Engine, task.ConfigContent) {
				if input.Protocol == serverconfig.ProtocolXHTTPTLS {
					return core.Task{}, fmt.Errorf("%w: 请先升级 Agent，以校验 Mihomo XHTTP TLS 服务端能力（%s）", ErrConflict, core.AgentFeatureXHTTPTLS)
				}
			}
		}
		if task.Engine == core.EngineXray && len(task.TLSFrontends) > 0 && !containsFeature(features, core.AgentFeatureXHTTP) {
			return core.Task{}, fmt.Errorf("%w: XHTTP 组合需要新版 Agent（xhttp-presets-v1），请先升级 Agent", ErrInvalid)
		}
		if len(task.TLSFrontends) > 0 && (!containsFeature(features, core.AgentFeatureManagedTLS) || request.Action == core.ActionImportExisting) {
			return core.Task{}, fmt.Errorf("%w: 请先升级 Agent，以支持面板托管 TLS 反代", ErrConflict)
		}
		if len(task.TLSFrontends) > 0 {
			// Defaults belong to the configuration owner, including a shared
			// recipient or a configuration submitted by an administrator.
			ownerSettings, err := s.panelSettingsForOwner(ctx, tx, configOwnerID)
			if err != nil {
				return core.Task{}, err
			}
			for i := range task.TLSFrontends {
				if f := &task.TLSFrontends[i]; f.UsesACME() && f.ACMEEmail == "" {
					f.ACMEEmail = ownerSettings.ACMEEmail
				}
			}
		}
		for _, frontend := range task.TLSFrontends {
			if frontend.Transport == "xhttp" && !frontend.LocalOnly && !containsFeature(features, core.AgentFeatureXHTTPTLS) {
				return core.Task{}, fmt.Errorf("%w: 请先升级 Agent，以支持独立 XHTTP TLS（%s）", ErrConflict, core.AgentFeatureXHTTPTLS)
			}
			if frontend.AutomaticCertificate && !containsFeature(features, core.AgentFeatureNginxACME) {
				return core.Task{}, fmt.Errorf("%w: 请先升级 Agent，以支持 Nginx 独立申请和续期证书（%s）", ErrConflict, core.AgentFeatureNginxACME)
			}
			if frontend.Transport == "http" && !containsFeature(features, core.AgentFeatureManagedTLSH2) {
				return core.Task{}, fmt.Errorf("%w: 请先升级 Agent 以支持 Caddy HTTP/H2 托管反代（managed-tls-h2-v1）", ErrConflict)
			}
			if frontend.ACMEEmail != "" && !containsFeature(features, core.AgentFeatureACMEFallback) {
				return core.Task{}, fmt.Errorf("%w: 请先升级 Agent，以支持 Let’s Encrypt → ZeroSSL 自动回退", ErrConflict)
			}
		}
		if err := s.prepareSharedTaskTx(ctx, tx, &task, configOwnerID, features, runtime[request.Engine]); err != nil {
			return core.Task{}, err
		}
		if task.InstallIfMissing && task.SharedTrafficID == "" {
			if err := requireAgentAdministration(ctx, tx, task.AgentID); err != nil {
				return core.Task{}, err
			}
		}
		if err := s.prepareTLSFrontendPortsTx(ctx, tx, &task, configOwnerID); err != nil {
			return core.Task{}, err
		}
		if request.Engine == core.EngineShadowsocksRust {
			rows, policyErr := tx.Query(ctx, `SELECT agent_id,engine,tag,kind,port,config_version,block_mainland_destination,block_mainland_source
				FROM mainland_access_policies WHERE config_id=$1 AND config_version=$2 ORDER BY port,tag`, request.ConfigID, task.ConfigVersion)
			if policyErr != nil {
				return core.Task{}, policyErr
			}
			for rows.Next() {
				var policy core.MainlandAccessPolicy
				if policyErr = rows.Scan(&policy.AgentID, &policy.Engine, &policy.Tag, &policy.Kind, &policy.Port, &policy.ConfigVersion,
					&policy.BlockMainlandDestination, &policy.BlockMainlandSource); policyErr != nil {
					rows.Close()
					return core.Task{}, policyErr
				}
				task.MainlandAccessPolicies = append(task.MainlandAccessPolicies, policy)
			}
			policyErr = rows.Err()
			rows.Close()
			if policyErr != nil {
				return core.Task{}, policyErr
			}
			if task.SharedInstance && task.Action == core.ActionDeploy {
				for _, policy := range task.MainlandAccessPolicies {
					if policy.BlockMainlandDestination || policy.BlockMainlandSource {
						return core.Task{}, fmt.Errorf("%w: shared Shadowsocks Rust instances do not support host-wide mainland access policies", ErrConflict)
					}
				}
			}
		}
		if task.ConfigContent != "" && (task.Action == core.ActionDeploy || task.Action == core.ActionValidate) {
			if err := s.bindTaskCertificatesTx(ctx, tx, task, configOwnerID, features); err != nil {
				return core.Task{}, err
			}
		}

	} else if !task.SharedInstance {
		task.ConfigID = ""
	}
	if err := s.prepareRetainedHostPortsTx(ctx, tx, &task); err != nil {
		return core.Task{}, err
	}
	if err := s.prepareStatusSnapshotTx(ctx, tx, &task, features); err != nil {
		return core.Task{}, err
	}
	if err := s.prepareManagedTLSCleanupTx(ctx, tx, &task, features); err != nil {
		return core.Task{}, err
	}
	if err := s.checkTaskPortUseTx(ctx, tx, &task, false); err != nil {
		return core.Task{}, err
	}
	reuseBinding := ctx.Value(unchangedBindingTaskKey{}) == true
	sharedDeployRuns := false
	if reuseBinding && task.SharedInstance && task.Action == core.ActionDeploy {
		endpoints, err := serverconfig.SharedTrafficEndpoints(task.Engine, task.ConfigContent)
		if err != nil {
			return core.Task{}, err
		}
		sharedDeployRuns = len(endpoints) > 0
	}
	existing, existingErr := scanTask(tx.QueryRow(ctx, `
		SELECT id,agent_id,action,engine,COALESCE(config_id,''),COALESCE(config_version,0),COALESCE(core_version,''),COALESCE(core_source,''),status,attempt,
		       COALESCE(output,''),COALESCE(error,''),created_at,started_at,finished_at,tcp_settings,ip_quality_options,install_if_missing,shared_instance,shared_traffic_id,'',false
		FROM tasks existing
		WHERE agent_id=$1 AND (action=$2 OR ($2 IN ('enable-bbr','disable-bbr','configure-tcp') AND action IN ('enable-bbr','disable-bbr','configure-tcp'))) AND engine=$3
		  AND COALESCE(config_id,'')=$4 AND COALESCE(config_version,0)=$5 AND COALESCE(core_version,'')=$6
		  AND (CASE WHEN $2='install' AND $3='mihomo' AND $6='development' AND COALESCE($7,'') IN ('','official')
		            THEN 'official' ELSE COALESCE($7,'') END)
		    = (CASE WHEN action='install' AND engine='mihomo' AND core_version='development' AND COALESCE(core_source,'') IN ('','official')
		            THEN 'official' ELSE COALESCE(core_source,'') END)
		  AND api_key_id=$12 AND owner_id=$8 AND install_if_missing=$9
		  AND (status IN ('pending','running') OR ($13 AND status='succeeded' AND
		    ($2='validate' OR (NOT $11 AND EXISTS(SELECT 1 FROM agent_engine_ownership o WHERE o.agent_id=$1 AND o.engine=$3 AND o.owner_id=$8 AND o.config_id=$4 AND o.config_version=$5 AND NOT o.config_uncertain AND NOT o.uncertain))
		      OR ($11 AND EXISTS(SELECT 1 FROM agent_shared_instance_ownership o WHERE o.agent_id=$1 AND o.engine=$3 AND o.owner_id=$8 AND o.share_id=$10 AND o.config_id=$4 AND o.config_version=$5 AND NOT o.config_uncertain AND NOT o.uncertain
		        AND o.desired_running=$14 AND o.service_status=CASE WHEN $14 THEN 'active' ELSE 'inactive' END)))))
		  AND shared_traffic_id=$10 AND shared_instance=$11
		  AND ($2 NOT IN ('read-config','read-managed-config') OR NOT EXISTS(
		      SELECT 1 FROM tasks mutation
		      WHERE mutation.agent_id=existing.agent_id AND mutation.engine=existing.engine
		        AND (mutation.action IN ('deploy','install','uninstall','import-existing') OR mutation.install_if_missing)
		        AND mutation.status IN ('pending','running') AND mutation.created_at>existing.created_at))
		ORDER BY created_at DESC LIMIT 1`,
		task.AgentID, task.Action, task.Engine, task.ConfigID, task.ConfigVersion, task.CoreVersion, task.CoreSource, scope.OwnerID, task.InstallIfMissing, task.SharedTrafficID, task.SharedInstance, func() string { id, _ := apiKeyTaskIdentity(ctx); return id }(), reuseBinding, sharedDeployRuns), false)
	if existingErr == nil {
		if task.Action.SystemBBR() && (existing.Action != task.Action || !maps.Equal(existing.TCPSettings, task.TCPSettings)) {
			return core.Task{}, fmt.Errorf("%w: another system TCP task is pending or running", ErrConflict)
		}
		if task.Action == core.ActionReadConfig && !task.SharedInstance {
			var stored string
			if err := tx.QueryRow(ctx, `SELECT COALESCE(config_content,'') FROM tasks WHERE id=$1`, existing.ID).Scan(&stored); err != nil {
				return core.Task{}, err
			}
			plain, err := s.decryptContent(stored)
			if err != nil {
				return core.Task{}, err
			}
			if core.ImportSnapshotSource(plain) != task.ExistingSourceID {
				return core.Task{}, fmt.Errorf("%w: another source read is still pending or running", ErrConflict)
			}
		}
		existing.Reused = true
		existing.SharedTrafficID = task.SharedTrafficID
		return existing, nil
	}
	if !errors.Is(existingErr, pgx.ErrNoRows) {
		return core.Task{}, existingErr
	}
	if task.SharedInstance && (task.Action == core.ActionStop || task.Action == core.ActionDeploy) {
		// An explicit target can supersede recovery until the Agent claims it.
		if _, err := tx.Exec(ctx, `UPDATE tasks SET status='canceled',finished_at=now(),config_content=NULL,
			error='Automatic start superseded by a newer instance operation'
			WHERE agent_id=$1 AND engine=$2 AND shared_traffic_id=$3 AND shared_auto_start AND status='pending'`,
			task.AgentID, task.Engine, task.SharedTrafficID); err != nil {
			return core.Task{}, err
		}
	}
	if task.SharedInstance && (task.Action.ChangesInstance() || task.Action == core.ActionInstall) {
		var busy bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE agent_id=$1 AND engine=$2
			AND shared_traffic_id=$3 AND shared_instance AND status IN ('pending','running')
			AND action IN ('deploy','start','stop','restart','install'))`, task.AgentID, task.Engine, task.SharedTrafficID).Scan(&busy); err != nil {
			return core.Task{}, err
		}
		if busy {
			return core.Task{}, fmt.Errorf("%w: 本人实例已有部署或启停任务，请等待完成后再操作", ErrConflict)
		}
	}
	task.ID = request.MutationTaskID
	if task.ID != "" {
		var reserved bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM config_binding_receipts WHERE submission_id=$1)`, task.ID).Scan(&reserved); err != nil {
			return core.Task{}, err
		}
		if reserved {
			return core.Task{}, ErrConflict
		}
	}
	if task.ID == "" {
		task.ID, err = core.NewID("tsk")
		if err != nil {
			return core.Task{}, err
		}
	}
	snapshot, err := core.EncodeExecutionSnapshot(task.ConfigContent, task.TLSFrontends, task.CertificateSync, task.ManagedTLSCleanup)
	if err != nil {
		return core.Task{}, err
	}
	if task.ExistingSourceID != "" {
		snapshot, err = core.EncodeImportSnapshot(task.ConfigContent, "", task.ExistingSourceID)
		if err != nil {
			return core.Task{}, err
		}
	}
	task.TLSFrontends = nil
	storedConfigContent, err := s.encryptContent(snapshot)
	if err != nil {
		return core.Task{}, err
	}
	mainlandPoliciesJSON, err := json.Marshal(task.MainlandAccessPolicies)
	if err != nil {
		return core.Task{}, err
	}
	if key, ok := ctx.Value(apiKeyAuthContextKey{}).(apiKeyAuth); ok {
		key.Permissions = core.NormalizePermissions(append(key.Permissions, taskAPIKeyPermissions(request.Action, false)...))
		ctx = context.WithValue(ctx, apiKeyAuthContextKey{}, key)
	}
	apiKeyID, apiKeyPermissions := apiKeyTaskIdentity(ctx)
	_, err = tx.Exec(ctx, `
			INSERT INTO tasks (id,agent_id,action,engine,config_id,config_version,config_content,mainland_access_policies,core_version,core_source,status,attempt,created_at,tcp_settings,owner_id,shared_traffic_id,cnip_source,install_if_missing,shared_instance,api_key_id,api_key_permissions,existing_source_id,ip_quality_options)
			VALUES ($1,$2,$3,$4,NULLIF($5,''),NULLIF($6,0),NULLIF($7,''),$8,NULLIF($9,''),NULLIF($10,''),$11,0,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22)`,
		task.ID, task.AgentID, task.Action, task.Engine, task.ConfigID, task.ConfigVersion, storedConfigContent, mainlandPoliciesJSON, task.CoreVersion, task.CoreSource, task.Status, task.CreatedAt, task.TCPSettings, scope.OwnerID, task.SharedTrafficID, task.CNIPSource, task.InstallIfMissing, task.SharedInstance, apiKeyID, apiKeyPermissions, task.ExistingSourceID, task.IPQualityOptions)
	if err != nil {
		return core.Task{}, taskInsertError(err, task)
	}
	return task, nil
}

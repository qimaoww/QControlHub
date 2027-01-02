package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

func (s *Server) newServerPlan(w http.ResponseWriter, request *http.Request) {
	engine, agent, ok := s.agentEngineFromPath(w, request)
	if !ok {
		return
	}
	var input struct {
		Protocol           string              `json:"protocol"`
		ListenMode         string              `json:"listen_mode"`
		AddWireGuardClient bool                `json:"add_wireguard_client"`
		GeneratePort       bool                `json:"generate_port"`
		Input              *serverconfig.Input `json:"input"`
	}
	if err := decodeJSON(w, request, &input, core.MaxConfigEnvelopeBytes); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	protocol, found := serverconfig.FindProtocol(engine, strings.TrimSpace(input.Protocol))
	if !found {
		writeError(w, http.StatusBadRequest, "unknown server inbound protocol")
		return
	}
	if input.Input != nil && input.Input.BlockUDP443 != nil && !protocol.SupportsUDP443Block {
		writeError(w, http.StatusBadRequest, "拦截 UDP 443 仅适用于 Mihomo VLESS-Vision-uTLS-REALITY 入站")
		return
	}
	var (
		plan serverconfig.Input
		err  error
	)
	if input.AddWireGuardClient {
		if !protocol.UsesWireGuard || input.Input == nil || input.Input.Protocol != protocol.Key {
			writeError(w, http.StatusBadRequest, "请选择 WireGuard 入站后添加客户端")
			return
		}
		plan, err = serverconfig.AddWireGuardClient(engine, *input.Input)
	} else if input.Input == nil {
		plan, err = serverconfig.NewPlan(protocol)
		if err == nil && engine == core.EngineShadowsocksRust {
			config, configErr := s.store.AgentConfig(request.Context(), agent.ID, engine)
			if configErr == nil {
				plan = serverconfig.InheritShadowsocksRustGlobals(plan, config.Content)
			} else if !errors.Is(configErr, store.ErrNotFound) {
				writeStoreError(w, configErr)
				return
			}
		}
	} else {
		input.Input.Protocol = protocol.Key
		plan, err = serverconfig.RegeneratePlan(protocol, *input.Input)
	}
	if err != nil {
		if errors.Is(err, serverconfig.ErrInvalidPlanInput) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeInternalError(w, err)
		return
	}
	if input.GeneratePort && protocol.SupportsUDP443Block {
		plan.Port, err = serverconfig.RandomListenPort()
		if err != nil {
			writeInternalError(w, err)
			return
		}
	}
	if mode := strings.TrimSpace(input.ListenMode); mode != "" {
		if plan.TLSMode == "caddy" || plan.TLSMode == "nginx" || plan.TLSMode == "external" {
			writeError(w, http.StatusBadRequest, "托管反代入站的监听地址固定为 127.0.0.1，不支持修改监听地址模式")
			return
		}
		if mode != serverconfig.ListenModeWildcard {
			if engine == core.EngineSingBox && protocol.UsesWireGuard {
				writeError(w, http.StatusBadRequest, "sing-box WireGuard 端点监听所有接口，不支持自定义监听地址")
				return
			}
			if !s.sessionAllows(request, core.PermissionMetricsRead) {
				writeError(w, http.StatusForbidden, "复用节点 IP 作为监听地址需要 metrics.read 权限")
				return
			}
		}
		resolvedListen, listenErr := serverconfig.ResolveListenMode(agent, protocol, mode)
		if listenErr != nil {
			writeError(w, http.StatusBadRequest, listenErr.Error())
			return
		}
		plan.Listen = resolvedListen
	}
	if protocol.SupportsManagedTLS && !agent.CanManage && (plan.TLSMode == "caddy" || plan.TLSMode == "nginx") {
		if input.Input == nil {
			plan.TLSPublicPort, err = s.sharedManagedTLSPublicPort(request.Context(), s.configOwnerID(request), agent.ID, engine, &plan)
			if err != nil {
				writeStoreError(w, err)
				return
			}
		}
		plan.Port, err = s.sharedManagedTLSPlanPort(request.Context(), s.configOwnerID(request), agent.ID, engine, plan, input.Input)
		if err != nil {
			writeStoreError(w, err)
			return
		}
	}
	if !agent.CanManage && (plan.Protocol == serverconfig.ProtocolXHTTPFive || plan.Protocol == serverconfig.ProtocolXHTTPTLSReality || plan.Protocol == serverconfig.ProtocolXHTTPRealityTLS) {
		if err = s.sharedXHTTPGroupPlan(request.Context(), s.configOwnerID(request), agent.ID, engine, &plan, input.Input); err != nil {
			writeStoreError(w, err)
			return
		}
	}
	s.recordAudit(request, "agent_config.plan_created", agent.ID, string(engine)+" "+protocol.Key)
	writeJSON(w, http.StatusCreated, plan)
}

func (s *Server) saveServerInbound(w http.ResponseWriter, request *http.Request) {
	engine, agent, ok := s.agentEngineFromPath(w, request)
	if !ok {
		return
	}
	var input struct {
		ExpectedInstanceID    *string             `json:"expected_instance_id,omitempty"`
		Operation             string              `json:"operation"`
		InstallIfMissing      bool                `json:"install_if_missing"`
		PreserveSSRustGlobals bool                `json:"preserve_ss_rust_globals"`
		OriginalTag           string              `json:"original_tag"`
		ExpectedVersion       *int                `json:"expected_version"`
		DisableMutableAPI     bool                `json:"disable_mutable_api"`
		Name                  string              `json:"name"`
		Description           string              `json:"description"`
		Intent                string              `json:"intent"`
		Fragment              *string             `json:"fragment"`
		SnapshotTaskID        string              `json:"snapshot_task_id"`
		Input                 *serverconfig.Input `json:"input"`
	}
	// Existing clients omit the version on first creation. Explicit null is invalid.
	input.ExpectedVersion = new(int)
	mutationError := func(message string) {
		if input.Operation == "delete" && !strings.HasPrefix(message, "删除入站失败") {
			message = "删除入站失败：" + message
		}
		writeError(w, http.StatusBadRequest, message)
	}
	if err := decodeJSON(w, request, &input, core.MaxConfigEnvelopeBytes); err != nil {
		mutationError(err.Error())
		return
	}
	if input.Operation != "add" && input.Operation != "modify" && input.Operation != "delete" {
		mutationError("operation must be add, modify, or delete")
		return
	}
	if input.ExpectedVersion == nil || *input.ExpectedVersion < 0 {
		mutationError("expected_version 必须是非负整数")
		return
	}
	expectedVersion := *input.ExpectedVersion
	if input.Fragment != nil && input.Input != nil {
		mutationError("fragment 与 input 不能同时提交")
		return
	}
	if input.Input == nil {
		if input.Fragment == nil && input.Operation != "delete" {
			mutationError("结构化新增和修改需要 input")
			return
		}
		input.Input = &serverconfig.Input{}
	}
	if input.Intent != "validate" && input.Intent != "deploy" {
		mutationError("intent must be validate or deploy")
		return
	}
	if input.Operation == "add" && input.OriginalTag != "" {
		mutationError("新增入站不能携带原入站标识")
		return
	}
	if input.Fragment != nil {
		if input.Operation != "modify" || input.DisableMutableAPI || input.OriginalTag == "" {
			mutationError("原生入站编辑仅支持修改当前入站")
			return
		}
		current, err := s.store.AgentConfig(request.Context(), agent.ID, engine)
		if err != nil && !(errors.Is(err, store.ErrNotFound) && input.SnapshotTaskID != "") {
			writeStoreError(w, err)
			return
		}
		if current.ID == "" {
			current.AgentID, current.Engine, current.Name = agent.ID, engine, agent.Name+" · "+string(engine)
		}
		if current.Version != expectedVersion {
			writeStoreError(w, store.ErrConflict)
			return
		}
		source := current.Content
		if input.SnapshotTaskID != "" {
			if !s.sessionAllows(request, core.PermissionTasksRead) {
				writeError(w, http.StatusForbidden, "没有读取配置快照的权限")
				return
			}
			source, err = s.store.ReadWorkspaceTaskConfigSnapshot(request.Context(), input.SnapshotTaskID, agent.ID, engine)
			if err != nil {
				writeStoreError(w, err)
				return
			}
		}
		s.saveInboundSource(w, request, current, source, input.OriginalTag, *input.Fragment, input.Intent, input.ExpectedInstanceID, input.InstallIfMissing, snapshotMetadataReset(input.SnapshotTaskID))
		return
	}
	if _, found := serverconfig.FindProtocol(engine, input.Input.Protocol); !found && input.Operation != "delete" {
		mutationError("unknown server inbound protocol")
		return
	}
	if input.Operation != "delete" && input.Input.ForwardTarget != nil {
		if input.Input.Protocol != serverconfig.ProtocolPortForward {
			mutationError("只有端口转发可以选择目标入站")
			return
		}
		if !s.sessionAllows(request, core.PermissionAgentConfigRead) {
			writeError(w, http.StatusForbidden, "没有读取目标入站的权限")
			return
		}
		// Generate normalizes a copy. Bind the metadata to the exact native
		// endpoint too, or a spelling difference silently drops the target.
		address, err := serverconfig.NormalizeClientAddress(input.Input.TargetAddress)
		if err != nil {
			mutationError("转发目标必须是有效域名或 IP 地址")
			return
		}
		input.Input.TargetAddress = address
	}
	if input.Operation != "delete" && input.Input.PanelCertificateID != "" {
		if input.Input.TLSMode == "external" {
			mutationError("外部反代请自行配置证书")
			return
		}
		if err := s.store.ResolveCertificatePlan(request.Context(), input.Input.PanelCertificateID, engine, input.Input); err != nil {
			writeStoreError(w, err)
			return
		}
	}
	// Validate local parameters before any DNS/TLS I/O. Invalid credentials
	// should fail immediately rather than waiting for the camouflage target.
	var generated string
	var err error
	if input.Operation == "add" {
		generated, err = serverconfig.Generate(engine, *input.Input)
		if err != nil {
			mutationError(err.Error())
			return
		}
	}
	// Reject already-stale drafts before network probes or full-config
	// planning. The transactional save still checks again to close races.
	current, currentErr := s.store.AgentConfig(request.Context(), agent.ID, engine)
	if currentErr != nil && !errors.Is(currentErr, store.ErrNotFound) {
		writeStoreError(w, currentErr)
		return
	}
	if expectedVersion != current.Version {
		writeStoreError(w, store.ErrConflict)
		return
	}
	if errors.Is(currentErr, store.ErrNotFound) && input.Operation != "add" && input.SnapshotTaskID == "" {
		writeError(w, http.StatusConflict, "no saved configuration exists for this operation")
		return
	}
	if input.SnapshotTaskID != "" {
		if !s.sessionAllows(request, core.PermissionTasksRead) {
			writeError(w, http.StatusForbidden, "没有读取配置快照的权限")
			return
		}
		var snapshot string
		snapshot, err = s.store.ReadWorkspaceTaskConfigSnapshot(request.Context(), input.SnapshotTaskID, agent.ID, engine)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		current.AgentID, current.Engine = agent.ID, engine
		current.Content, err = s.accountingUpdateSource(request.Context(), current, snapshot)
		if err != nil {
			mutationError(err.Error())
			return
		}
		currentErr = nil
	}
	if currentErr == nil && input.Operation != "add" {
		inventory, err := serverconfig.DiscoverNativeInbounds(engine, current.Content)
		if err != nil {
			mutationError(err.Error())
			return
		}
		var projections []serverconfig.Input
		if input.Operation == "modify" {
			projections = serverconfig.ParseAll(engine, current.Content)
		}
		rows := workspaceInboundRows(inventory, projections)
		if len(projections) > 0 && current.ID != "" && input.SnapshotTaskID == "" {
			if err := s.hydrateClientMetadata(request.Context(), current, projections, rows); err != nil {
				writeInternalError(w, err)
				return
			}
		}
		var selected *configInboundRowResource
		for i, row := range rows {
			if row.TargetTag != "" && row.TargetTag == input.OriginalTag {
				selected = &rows[i]
			}
			if input.Operation == "modify" && input.Input.Tag != input.OriginalTag && row.Tag == input.Input.Tag {
				mutationError("入站名称已存在")
				return
			}
		}
		if selected == nil {
			mutationError("入站不存在、名称不唯一或由系统管理，请使用完整入站配置")
			return
		}
		if input.Operation == "modify" {
			if selected.ProjectionIndex == nil || !serverconfig.CanEditNativePreset(engine, projections[*selected.ProjectionIndex]) {
				mutationError("此配置无法安全使用预设，请使用完整入站配置")
				return
			}
			generated, err = serverconfig.GenerateNativePresetEdit(engine, *input.Input, projections[*selected.ProjectionIndex])
			if err != nil {
				mutationError(err.Error())
				return
			}
		}
	}
	content := generated
	var existingShadowsocksRustPolicies []core.MainlandAccessPolicy
	if engine == core.EngineShadowsocksRust {
		existingShadowsocksRustPolicies, err = s.store.ListMainlandAccessPolicies(request.Context(), agent.ID)
		if err != nil {
			writeInternalError(w, err)
			return
		}
	}
	if currentErr == nil {
		if input.DisableMutableAPI {
			if input.Operation != "delete" {
				mutationError("API service migration requires an inbound deletion")
				return
			}
			current.Content, err = serverconfig.DisableXrayMutableAPI(engine, current.Content)
			if err != nil {
				mutationError(err.Error())
				return
			}
		}
		current.Content, err = s.presetAccountingSource(request.Context(), current)
		if err != nil {
			prefix := "无法安全更新独立出口配置："
			if input.Operation == "delete" {
				prefix = "删除入站失败："
			}
			mutationError(prefix + err.Error())
			return
		}
		if input.Operation == "delete" {
			content, err = serverconfig.DeletePresetInbound(engine, current.Content, input.OriginalTag)
		} else if engine == core.EngineShadowsocksRust && input.PreserveSSRustGlobals {
			content, err = serverconfig.MutateSSRustPort(current.Content, generated, input.OriginalTag, input.Operation)
		} else {
			if engine == core.EngineMihomo {
				// Policies are applied to the merged document below. Copying
				// providers from this generated scaffold while retaining the
				// current rules would create apparently unowned resources.
				generated, err = serverconfig.RemoveMainlandAccessPolicy(engine, generated, input.Input.Tag)
				if err != nil {
					mutationError(err.Error())
					return
				}
			}
			content, err = serverconfig.MutateGenerated(engine, current.Content, generated, input.OriginalTag, input.Operation)
		}
		if err != nil {
			mutationError(err.Error())
			return
		}
	} else if engine == core.EngineShadowsocksRust && input.PreserveSSRustGlobals {
		content, err = serverconfig.MutateGenerated(engine, "{}", generated, "", "add")
		if err != nil {
			mutationError(err.Error())
			return
		}
	}
	if engine == core.EngineShadowsocksRust && input.Operation != "delete" && input.Input.BlockMainlandDestination && len(serverconfig.DiscoverMainlandAccessPolicies(engine, content)) > 1 {
		mutationError("Shadowsocks Rust 的 ACL 由单个 ssserver 进程统一加载；多端口配置请拆分为单独进程后再启用目标限制")
		return
	}
	if engine == core.EngineMihomo || engine == core.EngineXray || engine == core.EngineSingBox || engine == core.EngineShadowsocksRust {
		if currentErr == nil && input.OriginalTag != "" {
			if engine != core.EngineShadowsocksRust {
				content, err = serverconfig.RemoveMainlandAccessPolicy(engine, content, input.OriginalTag)
				if err != nil {
					mutationError(err.Error())
					return
				}
			}
		}
		if input.Operation != "delete" && engine != core.EngineShadowsocksRust {
			content, err = serverconfig.ApplyMainlandAccessPolicyWithPrefixes(engine, content, serverconfig.MainlandAccessPolicy{
				Tag: input.Input.Tag, Port: input.Input.Port, Engine: engine,
				BlockMainlandDestination: input.Input.BlockMainlandDestination,
				BlockMainlandSource:      input.Input.BlockMainlandSource,
			}, nil)
			if err != nil {
				mutationError(err.Error())
				return
			}
		}
	}
	if input.Operation != "add" {
		next := input.Input.Tag
		if input.Operation == "delete" {
			next = ""
		}
		content, err = serverconfig.ReconcilePresetInboundReferences(engine, content, input.OriginalTag, next)
		if err != nil {
			mutationError(err.Error())
			return
		}
	}
	// Reject unsupported attribution before saving a version or queuing a task.
	// Deleting the last inbound must remain possible.
	if _, err := s.planWorkspaceAccounting(request.Context(), agent.ID, engine, content); err != nil {
		mutationError("预设配置无法建立独立出口归属，未保存或部署：" + err.Error())
		return
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = agent.Name + " · " + string(engine)
	}
	var clientMetadata string
	var formMetadata serverconfig.PublicPresetMetadata
	if input.Operation != "delete" {
		var previous string
		if current.ID != "" && input.SnapshotTaskID == "" {
			values, metadataErr := s.store.ConfigClientMetadata(request.Context(), current.ID, current.Version)
			if metadataErr != nil {
				writeStoreError(w, metadataErr)
				return
			}
			previous = serverconfig.PreviousManagedTLSMetadata(*input.Input, values, input.OriginalTag)
		}
		clientMetadata, formMetadata, err = serverconfig.MarshalPresetMetadata(engine, *input.Input, previous)
		if err != nil {
			mutationError(err.Error())
			return
		}
	}
	metadata := store.ConfigClientMetadataMutation{
		OriginalTag: input.OriginalTag, Tag: input.Input.Tag, Content: clientMetadata, FormMetadata: formMetadata,
		Delete: input.Operation == "delete", ReplaceAll: input.SnapshotTaskID != "",
	}
	if metadata.Delete {
		metadata.Tag = ""
	}
	var desired []core.MainlandAccessPolicy
	if engine == core.EngineShadowsocksRust {
		entries := serverconfig.DiscoverMainlandAccessPolicies(engine, content)
		destination := false
		for _, policy := range existingShadowsocksRustPolicies {
			destination = destination || policy.BlockMainlandDestination
		}
		canonicalTag := input.Input.Tag
		applySelection := input.Operation != "delete"
		if applySelection {
			if input.Operation != "add" || len(entries) == 1 {
				destination = input.Input.BlockMainlandDestination
			}
			for _, entry := range entries {
				if entry.Port == input.Input.Port && (entry.Tag == canonicalTag || len(entries) == 1) {
					canonicalTag = entry.Tag
					break
				}
			}
		}
		if destination && len(entries) > 1 {
			mutationError("当前 SS Rust 已启用进程级目标限制，请先关闭目标限制或拆分进程后再新增端口")
			return
		}
		desired = reconcileShadowsocksRustPolicies(entries, existingShadowsocksRustPolicies, agent.ID, expectedVersion+1,
			destination, canonicalTag, input.Input.Port, input.Input.BlockMainlandSource, applySelection)
	}
	// Reality credentials and target syntax are checked by Generate. Remote
	// DNS/TLS reachability from the panel is not a configuration validity test.
	saved, task, err := s.store.SaveAgentConfigAndTask(request.Context(), core.Config{
		AgentID: agent.ID, Name: name, Description: input.Description, Engine: engine, Content: content,
	}, expectedVersion, store.ConfigMutationOptions{
		ForwardTarget:      input.Input.ForwardTarget,
		ExpectedInstanceID: input.ExpectedInstanceID, TaskID: request.Header.Get("X-Config-Task-ID"), Action: core.Action(input.Intent), ClientMetadata: &metadata, MainlandPolicies: desired,
		InstallIfMissing: input.InstallIfMissing && !agent.Runtime[engine].Installed,
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	task.ConfigContent = ""
	s.refreshSavedAgentTrafficMonitoring(request.Context(), saved.AgentID)
	s.recordAudit(request, "agent_config.server_saved", saved.ID, input.Operation+" "+input.Input.Protocol+" "+agent.ID)
	writeJSON(w, http.StatusOK, configMutationResult{Config: saved, Task: task})
}

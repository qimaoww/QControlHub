package api

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

type forwardInstance struct {
	AllowedPorts    []int                                 `json:"allowed_ports,omitempty"`
	Unavailable     string                                `json:"unavailable,omitempty"`
	AgentID         string                                `json:"agent_id"`
	AgentName       string                                `json:"agent_name"`
	AgentStatus     string                                `json:"agent_status"`
	RegionCode      string                                `json:"region_code"`
	Engine          core.Engine                           `json:"engine"`
	InstanceID      string                                `json:"instance_id"`
	Address         string                                `json:"address"`
	ListenAddresses []serverconfig.ListenAddressCandidate `json:"listen_addresses"`
	Version         int                                   `json:"version"`
	Ports           []int                                 `json:"ports"`
}

type forwardNode struct {
	AgentID         string      `json:"agent_id"`
	Engine          core.Engine `json:"engine"`
	InstanceID      string      `json:"instance_id"`
	ExpectedVersion int         `json:"expected_version"`
	Tag             string      `json:"tag"`
	Listen          string      `json:"listen"`
	Port            int         `json:"port"`
}

type forwardDraft struct {
	Nodes         []forwardNode               `json:"nodes"`
	Network       string                      `json:"network"`
	Target        *serverconfig.ForwardTarget `json:"target,omitempty"`
	TargetAddress string                      `json:"target_address"`
	TargetPort    int                         `json:"target_port"`
}

type forwardSubmission struct {
	Draft       forwardDraft `json:"draft"`
	PlanID      string       `json:"plan_id"`
	OperationID string       `json:"operation_id"`
}

type forwardChange struct {
	Node          forwardNode `json:"node"`
	AgentName     string      `json:"agent_name"`
	TargetAddress string      `json:"target_address"`
	TargetPort    int         `json:"target_port"`
}

type forwardPreview struct {
	PlanID     string          `json:"plan_id"`
	Changes    []forwardChange `json:"changes"`
	References []forwardOption `json:"references"`
}

type forwardWorkspace struct {
	agent    core.Agent
	config   store.ForwardConfig
	instance forwardInstance
}

type forwardKey struct {
	agentID string
	engine  core.Engine
}

func (s *Server) forwardWorkspaces(r *http.Request, nodes []forwardNode) ([]forwardWorkspace, error) {
	var ids []string
	for _, node := range nodes {
		ids = append(ids, node.AgentID)
	}
	var agents []core.Agent
	var err error
	if nodes == nil {
		agents, err = s.store.ListAgents(r.Context())
	} else {
		agents, err = s.store.ListAgentsByID(r.Context(), ids)
	}
	if err != nil {
		return nil, err
	}
	if nodes == nil {
		s.resolveAgentRegions(r, agents)
	}
	var configs []store.ForwardConfig
	if nodes == nil {
		configs, err = s.store.ForwardInstanceConfigs(r.Context())
	} else {
		configs, err = s.store.ForwardConfigs(r.Context(), ids...)
	}
	if err != nil {
		return nil, err
	}
	return buildForwardWorkspaces(agents, configs, s.sessionAllows(r, core.PermissionMetricsRead)), nil
}

func buildForwardWorkspaces(agents []core.Agent, configs []store.ForwardConfig, allowMetrics bool) []forwardWorkspace {
	byKey := make(map[forwardKey]store.ForwardConfig, len(configs))
	for _, item := range configs {
		byKey[forwardKey{item.Config.AgentID, item.Config.Engine}] = item
	}
	var workspaces []forwardWorkspace
	for _, agent := range agents {
		listenSource := agent
		if !allowMetrics {
			listenSource.Metrics = core.HostMetrics{}
			listenSource.NodeIPs = nil
		}
		listenAddresses := serverconfig.ListenAddressCandidates(listenSource)
		for _, engine := range agent.Capabilities {
			item := byKey[forwardKey{agent.ID, engine}]
			if protocol, ok := serverconfig.FindProtocol(engine, serverconfig.ProtocolPortForward); !ok || !protocol.PortForward {
				continue
			}
			instance := forwardInstance{
				AgentID: agent.ID, AgentName: agent.Name, AgentStatus: agent.Status, RegionCode: agent.RegionCode,
				Engine: engine, Version: item.Config.Version, Ports: []int{}, ListenAddresses: listenAddresses,
			}
			runtime := agent.Runtime[engine]
			instance.Unavailable = runtime.ManagedBlockReason(agent.Features, agent.SharedAllocation != nil)
			if !runtime.Installed && instance.Unavailable == "" {
				instance.Unavailable = "内核未安装或状态未知"
			}
			if !slices.Contains(agent.Features, core.AgentFeatureIndependentEgress) {
				instance.Unavailable = "请先升级节点"
			}
			if share := agent.SharedAllocation; share != nil {
				instance.InstanceID = share.ID
				instance.AllowedPorts = share.Ports
				if len(share.Ports) == 0 || (share.LimitBytes > 0 && share.UsedBytes >= share.LimitBytes) {
					instance.Unavailable = "共享实例暂无可用端口或额度"
				}
			}
			instance.Address, _, _ = serverconfig.ClientDialAddress(engine, serverconfig.Input{}, serverconfig.ClientAddressCandidates(agent), agent.Labels)
			if item.NativePorts != nil {
				instance.Ports = item.NativePorts
			} else if item.Config.ID != "" {
				inventory, err := serverconfig.DiscoverNativeInbounds(engine, item.Config.Content)
				if err != nil {
					continue
				}
				for _, row := range inventory {
					if row.Port != 0 {
						instance.Ports = append(instance.Ports, row.Port)
					}
				}
			} else {
				item.Config = core.Config{Engine: engine, AgentID: agent.ID, Name: agent.Name + " · " + string(engine)}
			}
			workspaces = append(workspaces, forwardWorkspace{agent, item, instance})
		}
	}
	return workspaces
}

type forwardEditor struct {
	Instances []forwardInstance `json:"instances"`
	Targets   []forwardOption   `json:"targets"`
}

func (s *Server) listForwardInstances(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	view := query.Get("view")
	if err != nil || !validQueryText(query, "view") || (view != "" && view != "editor") {
		writeError(w, http.StatusBadRequest, "转发实例查询参数无效")
		return
	}
	var workspaces []forwardWorkspace
	var targets []forwardOption
	if view == "editor" {
		agents, configs, listeners, err := s.store.ForwardEditor(r.Context())
		if err != nil {
			writeStoreError(w, err)
			return
		}
		s.resolveAgentRegions(r, agents)
		workspaces = buildForwardWorkspaces(agents, configs, s.sessionAllows(r, core.PermissionMetricsRead))
		targets = forwardTargetOptions(agents, listeners)
	} else {
		workspaces, err = s.forwardWorkspaces(r, nil)
		if err != nil {
			writeStoreError(w, err)
			return
		}
	}
	var instances []forwardInstance = make([]forwardInstance, 0, len(workspaces))
	for _, workspace := range workspaces {
		instances = append(instances, workspace.instance)
	}
	w.Header().Set("Cache-Control", "no-store")
	if view == "editor" {
		writeJSON(w, http.StatusOK, forwardEditor{Instances: instances, Targets: targets})
		return
	}
	writeJSON(w, http.StatusOK, instances)
}

func forwardHash(value any) string {
	data, _ := json.Marshal(value)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (s *Server) previewForwardChain(w http.ResponseWriter, r *http.Request) {
	var input forwardDraft
	if err := decodeJSON(w, r, &input, core.MaxConfigEnvelopeBytes); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	preview, _, _, err := s.prepareForwardChain(r, input)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, preview)
}

var forwardOperationID = regexp.MustCompile(`^fwd_[0-9a-f]{16}$`)

func (s *Server) submitForwardChain(w http.ResponseWriter, r *http.Request) {
	var input forwardSubmission
	if err := decodeJSON(w, r, &input, core.MaxConfigEnvelopeBytes); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if !forwardOperationID.MatchString(input.OperationID) || input.PlanID == "" {
		writeError(w, 400, "请提供预览标识和有效的操作标识")
		return
	}
	hash := forwardHash(input)
	chain, err := s.store.ForwardChain(r.Context(), input.OperationID)
	if err == nil {
		if chain.RequestHash != hash {
			writeStoreError(w, store.ErrConflict)
			return
		}
		writeJSON(w, http.StatusOK, chain)
		return
	}
	if !errors.Is(err, store.ErrNotFound) {
		writeStoreError(w, err)
		return
	}
	preview, writes, versions, err := s.prepareForwardChain(r, input.Draft)
	if err != nil {
		// A concurrent identical submit can commit between the receipt lookup
		// and planning, making our original expected versions look stale.
		if saved, lookupErr := s.store.ForwardChain(r.Context(), input.OperationID); lookupErr == nil && saved.RequestHash == hash {
			writeJSON(w, http.StatusOK, saved)
			return
		}
		writeStoreError(w, err)
		return
	}
	if input.PlanID != preview.PlanID {
		writeError(w, 409, "转发链路已变化，请重新预览")
		return
	}
	chain, err = s.store.SaveForwardChain(r.Context(), input.OperationID, hash, writes, versions)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if chain.Reused {
		writeJSON(w, http.StatusOK, chain)
		return
	}
	// A queued revision does not change the applied listeners. The successful
	// deployment transaction reconciles them, including shared allocations.
	entries := make([]core.AuditLogEntry, 0, len(chain.Steps))
	for _, step := range chain.Steps {
		entries = append(entries, s.auditEntry(r, "agent_config.server_saved", step.ConfigID, "add port-forward "+step.AgentID+" "+input.OperationID))
	}
	s.recordAuditEntries(r, entries)
	w.Header().Set("Location", "/api/v1/port-forward-chains/"+chain.OperationID)
	writeJSON(w, http.StatusAccepted, chain)
}

func (s *Server) getForwardChain(w http.ResponseWriter, r *http.Request) {
	chain, err := s.store.ForwardChain(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, chain)
}

func (s *Server) retryForwardChain(w http.ResponseWriter, r *http.Request) {
	var input struct {
		FailedTaskID string `json:"failed_task_id"`
	}
	if err := decodeJSON(w, r, &input, 4096); err != nil || input.FailedTaskID == "" {
		writeError(w, 400, "请提供失败的任务标识")
		return
	}
	chain, err := s.store.RetryForwardChain(r.Context(), r.PathValue("id"), input.FailedTaskID)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	s.recordAudit(r, "agent_config.forward_retry", chain.OperationID, input.FailedTaskID)
	w.Header().Set("Location", "/api/v1/port-forward-chains/"+chain.OperationID)
	writeJSON(w, http.StatusAccepted, chain)
}

func (s *Server) prepareForwardChain(r *http.Request, draft forwardDraft) (forwardPreview, []store.ForwardWrite, map[string]int, error) {
	preview := forwardPreview{References: []forwardOption{}}
	if len(draft.Nodes) == 0 || (draft.Network != "tcp" && draft.Network != "udp" && draft.Network != "tcp,udp") {
		return preview, nil, nil, fmt.Errorf("%w: 请选择入口和网络", store.ErrInvalid)
	}
	workspaces, err := s.forwardWorkspaces(r, draft.Nodes)
	if err != nil {
		return preview, nil, nil, err
	}
	index := make(map[forwardKey]forwardWorkspace, len(workspaces))
	for _, ws := range workspaces {
		index[forwardKey{ws.agent.ID, ws.instance.Engine}] = ws
	}
	seen := map[string]bool{}
	for _, node := range draft.Nodes {
		if seen[node.AgentID] {
			return preview, nil, nil, fmt.Errorf("%w: 转发链不能重复经过同一节点", store.ErrInvalid)
		}
		seen[node.AgentID] = true
		ws, ok := index[forwardKey{node.AgentID, node.Engine}]
		if !ok {
			return preview, nil, nil, store.ErrNotFound
		}
		if ws.instance.InstanceID != node.InstanceID || ws.instance.Version != node.ExpectedVersion || ws.instance.AgentStatus != "online" {
			return preview, nil, nil, fmt.Errorf("%w: 节点离线或实例、配置已变化", store.ErrConflict)
		}
		if ws.instance.Unavailable != "" {
			return preview, nil, nil, fmt.Errorf("%w: %s", store.ErrConflict, ws.instance.Unavailable)
		}
		if ports := ws.instance.AllowedPorts; node.InstanceID != "" && !slices.Contains(ports, 0) && !slices.Contains(ports, node.Port) {
			return preview, nil, nil, &store.PortConflictError{Cause: fmt.Errorf("%w: 监听端口不在共享授权范围内", store.ErrConflict), Port: node.Port, Reason: "not_allocated", Field: "port"}
		}
		if node.Tag != strings.TrimSpace(node.Tag) || node.Listen == "" {
			return preview, nil, nil, fmt.Errorf("%w: 请核对入站名称、监听地址和端口", store.ErrInvalid)
		}
	}
	last := draft.Nodes[len(draft.Nodes)-1]
	address, err := serverconfig.NormalizeClientAddress(draft.TargetAddress)
	if err != nil {
		return preview, nil, nil, fmt.Errorf("%w: 转发目标必须是有效域名或 IP 地址", store.ErrInvalid)
	}
	input := serverconfig.Input{
		Protocol: serverconfig.ProtocolPortForward, Transport: "raw", Tag: last.Tag, Port: last.Port,
		Network: draft.Network, ForwardTarget: draft.Target, TargetAddress: address, TargetPort: draft.TargetPort,
	}
	writes := make([]store.ForwardWrite, len(draft.Nodes))
	preview.Changes = make([]forwardChange, len(draft.Nodes))
	for i := len(draft.Nodes) - 1; i >= 0; i-- {
		node := draft.Nodes[i]
		ws := index[forwardKey{node.AgentID, node.Engine}]
		input.Tag, input.Listen, input.Port = node.Tag, node.Listen, node.Port
		address, _, _ := serverconfig.ClientDialAddress(node.Engine, input, serverconfig.ClientAddressCandidates(ws.agent), serverconfig.CloneClientLabels(ws.agent.Labels, ws.config.Preferences))
		localTarget := i == len(draft.Nodes)-1 && (strings.EqualFold(draft.TargetAddress, "localhost") || net.ParseIP(draft.TargetAddress).IsLoopback())
		if draft.Target == nil && draft.TargetPort == node.Port && (localTarget || strings.EqualFold(address, draft.TargetAddress) || draft.TargetAddress == node.Listen) {
			return preview, nil, nil, fmt.Errorf("%w: 转发目标不能回到本链路的监听端口", store.ErrInvalid)
		}
		cfg, err := s.forwardConfig(r, ws.config.Config, input)
		if err != nil {
			return preview, nil, nil, err
		}
		writes[i] = store.ForwardWrite{Config: cfg, Input: input, InstanceID: node.InstanceID, Address: address}
		preview.Changes[i] = forwardChange{Node: node, AgentName: ws.agent.Name, TargetAddress: input.TargetAddress, TargetPort: input.TargetPort}
		if i == 0 {
			break
		}
		address, err = serverconfig.NormalizeClientAddress(address)
		if err != nil {
			return preview, nil, nil, fmt.Errorf("%w: 中转节点缺少接入地址", store.ErrInvalid)
		}
		input.TargetAddress, input.TargetPort = address, node.Port
		input.ForwardTarget = &serverconfig.ForwardTarget{
			AgentID: node.AgentID, Engine: node.Engine, InstanceID: node.InstanceID,
			Tag: node.Tag, Port: node.Port, Protocol: serverconfig.ProtocolPortForward, ConfigID: cfg.ID,
		}
	}
	references, versions, err := s.store.PreviewForwardTargets(r.Context(), writes)
	if err != nil {
		return preview, nil, nil, err
	}
	referenceIDs := make([]string, 0, len(references))
	for _, ref := range references {
		if seen[ref.Target.AgentID] {
			return preview, nil, nil, fmt.Errorf("%w: 转发链不能引用本次写入的节点", store.ErrInvalid)
		}
		referenceIDs = append(referenceIDs, ref.Target.AgentID)
	}
	referenceAgents, err := s.store.ListAgentsByID(r.Context(), referenceIDs)
	if err != nil {
		return preview, nil, nil, err
	}
	agents := make(map[string]core.Agent, len(referenceAgents))
	for _, agent := range referenceAgents {
		agents[agent.ID] = agent
	}
	for i := range references {
		o := &references[i]
		agent, ok := agents[o.Target.AgentID]
		if !ok || !slices.Contains(agent.Capabilities, o.Target.Engine) {
			return preview, nil, nil, store.ErrConflict
		}
		o.AgentName, o.AgentStatus, o.RegionCode = agent.Name, agent.Status, agent.RegionCode
	}
	preview.References = references
	preview.PlanID = forwardHash([]any{draft, preview.Changes, versions})
	return preview, writes, versions, nil
}

func (s *Server) forwardConfig(r *http.Request, cfg core.Config, in serverconfig.Input) (core.Config, error) {
	generated, err := serverconfig.Generate(cfg.Engine, in)
	if err != nil {
		return cfg, fmt.Errorf("%w: %v", store.ErrInvalid, err)
	}
	if cfg.ID != "" {
		inventory, err := serverconfig.DiscoverNativeInbounds(cfg.Engine, cfg.Content)
		if err != nil {
			return cfg, store.ErrConflict
		}
		for _, row := range inventory {
			if row.Tag == in.Tag {
				return cfg, fmt.Errorf("%w: 入站名称已存在", store.ErrConflict)
			}
			if row.Port == in.Port {
				return cfg, &store.PortConflictError{Cause: fmt.Errorf("%w: 监听端口 %d 已占用", store.ErrConflict, in.Port), Port: in.Port, Reason: "occupied", Field: "port"}
			}
		}
		source, err := s.presetAccountingSource(r.Context(), cfg)
		if err != nil {
			return cfg, fmt.Errorf("%w: %v", store.ErrInvalid, err)
		}
		generated, err = serverconfig.MutateGenerated(cfg.Engine, source, generated, "", "add")
		if err != nil {
			return cfg, fmt.Errorf("%w: %v", store.ErrInvalid, err)
		}
	}
	if _, err := s.planWorkspaceAccounting(r.Context(), cfg.AgentID, cfg.Engine, generated); err != nil {
		return cfg, fmt.Errorf("%w: %v", store.ErrInvalid, err)
	}
	cfg.Content = generated
	return cfg, nil
}

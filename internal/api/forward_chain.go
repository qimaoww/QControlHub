package api

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

type forwardInstance struct {
	AllowedPorts []int       `json:"allowed_ports,omitempty"`
	Unavailable  string      `json:"unavailable,omitempty"`
	AgentID      string      `json:"agent_id"`
	AgentName    string      `json:"agent_name"`
	AgentStatus  string      `json:"agent_status"`
	RegionCode   string      `json:"region_code"`
	Engine       core.Engine `json:"engine"`
	InstanceID   string      `json:"instance_id"`
	Address      string      `json:"address"`
	Version      int         `json:"version"`
	Ports        []int       `json:"ports"`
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

func (s *Server) forwardWorkspaces(r *http.Request, display bool) ([]forwardWorkspace, []forwardHop, error) {
	agents, err := s.store.ListAgents(r.Context())
	if err != nil {
		return nil, nil, err
	}
	if display {
		s.resolveAgentRegions(r, agents)
	}
	configs, err := s.store.ForwardConfigs(r.Context())
	if err != nil {
		return nil, nil, err
	}
	byKey := make(map[forwardKey]store.ForwardConfig, len(configs))
	for _, item := range configs {
		byKey[forwardKey{item.Config.AgentID, item.Config.Engine}] = item
	}
	var workspaces []forwardWorkspace
	var hops []forwardHop
	for _, agent := range agents {
		for _, engine := range agent.Capabilities {
			item := byKey[forwardKey{agent.ID, engine}]
			if !display && item.Config.ID != "" {
				hops = append(hops, workspaceForwardHops(agent, item)...)
			}
			if protocol, ok := serverconfig.FindProtocol(engine, serverconfig.ProtocolPortForward); !ok || !protocol.PortForward {
				continue
			}
			instance := forwardInstance{
				AgentID: agent.ID, AgentName: agent.Name, AgentStatus: agent.Status, RegionCode: agent.RegionCode,
				Engine: engine, Version: item.Config.Version, Ports: []int{},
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
			instance.Address, _, _ = clientDialAddress(engine, serverconfig.Input{}, clientAddressCandidates(agent), agent.Labels)
			if item.Config.ID != "" {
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
	return workspaces, hops, nil
}

func (s *Server) listForwardInstances(w http.ResponseWriter, r *http.Request) {
	workspaces, _, err := s.forwardWorkspaces(r, true)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	var instances []forwardInstance = make([]forwardInstance, 0, len(workspaces))
	for _, workspace := range workspaces {
		instances = append(instances, workspace.instance)
	}
	w.Header().Set("Cache-Control", "no-store")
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
	for _, step := range chain.Steps {
		s.refreshSavedAgentTrafficMonitoring(r.Context(), step.AgentID)
		s.recordAudit(r, "agent_config.server_saved", step.ConfigID, "add port-forward "+step.AgentID+" "+input.OperationID)
	}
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
	chain, err := s.store.ForwardChain(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	versions, err := s.checkForwardRetry(r, chain)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	chain, err = s.store.RetryForwardChain(r.Context(), chain.OperationID, input.FailedTaskID, versions)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	s.recordAudit(r, "agent_config.forward_retry", chain.OperationID, input.FailedTaskID)
	w.Header().Set("Location", "/api/v1/port-forward-chains/"+chain.OperationID)
	writeJSON(w, http.StatusAccepted, chain)
}

func (s *Server) checkForwardRetry(r *http.Request, chain store.ForwardChain) (map[string]int, error) {
	hops, err := s.forwardHops(r, false)
	if err != nil {
		return nil, err
	}
	// The entry itself need not have a public address. Read its exact saved
	// binding, then recheck all referenced endpoints before dispatching again.
	first := chain.Steps[0]
	config, err := s.store.AgentConfig(r.Context(), first.AgentID, first.Engine)
	if err != nil {
		return nil, err
	}
	if config.ID != first.ConfigID || config.Version != first.ConfigVersion {
		return nil, store.ErrConflict
	}
	metadata, err := s.store.ConfigClientMetadata(r.Context(), config.ID, config.Version)
	if err != nil {
		return nil, err
	}
	for _, in := range serverconfig.ParseAll(first.Engine, config.Content) {
		if in.Tag != first.Tag || in.Port != first.Port || in.Protocol != serverconfig.ProtocolPortForward {
			continue
		}
		if err := serverconfig.ApplyClientMetadata(&in, metadata[first.Tag]); err != nil {
			return nil, store.ErrConflict
		}
		versions, err := resolveForwardTarget(hops, first.AgentID, first.Engine, first.Tag, &in)
		if err != nil {
			return nil, store.ErrConflict
		}
		versions[first.ConfigID] = first.ConfigVersion
		for _, step := range chain.Steps {
			if versions[step.ConfigID] != step.ConfigVersion {
				return nil, store.ErrConflict
			}
			if step.Status == core.TaskSucceeded {
				deployed, err := s.store.ConfigManagementDeployment(r.Context(), step.ConfigID, step.ConfigVersion)
				if err != nil {
					return nil, err
				}
				if deployed.State != "applied" {
					return nil, store.ErrConflict
				}
			}
		}
		return versions, nil
	}
	return nil, store.ErrConflict
}

func (s *Server) prepareForwardChain(r *http.Request, draft forwardDraft) (forwardPreview, []store.ForwardWrite, map[string]int, error) {
	preview := forwardPreview{References: []forwardOption{}}
	if len(draft.Nodes) == 0 || (draft.Network != "tcp" && draft.Network != "udp" && draft.Network != "tcp,udp") {
		return preview, nil, nil, fmt.Errorf("%w: 请选择入口和网络", store.ErrInvalid)
	}
	workspaces, hops, err := s.forwardWorkspaces(r, false)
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
	versions, err := resolveForwardTarget(hops, last.AgentID, last.Engine, "", &input)
	if errors.Is(err, store.ErrConflict) {
		return preview, nil, nil, err
	}
	if err != nil {
		return preview, nil, nil, fmt.Errorf("%w: %v", store.ErrInvalid, err)
	}
	byTarget := make(map[serverconfig.ForwardTarget]forwardHop, len(hops))
	for _, hop := range hops {
		byTarget[hop.option.Target] = hop
	}
	endAddress, endPort := input.TargetAddress, input.TargetPort
	for target := draft.Target; target != nil; {
		if seen[target.AgentID] {
			return preview, nil, nil, fmt.Errorf("%w: 转发链不能引用本次写入的节点", store.ErrInvalid)
		}
		hop := byTarget[*target]
		preview.References = append(preview.References, hop.option)
		endAddress, endPort = hop.nextAddress, hop.nextPort
		target = hop.next
	}
	writes := make([]store.ForwardWrite, len(draft.Nodes))
	preview.Changes = make([]forwardChange, len(draft.Nodes))
	for i := len(draft.Nodes) - 1; i >= 0; i-- {
		node := draft.Nodes[i]
		ws := index[forwardKey{node.AgentID, node.Engine}]
		input.Tag, input.Listen, input.Port = node.Tag, node.Listen, node.Port
		address, _, _ := clientDialAddress(node.Engine, input, clientAddressCandidates(ws.agent), cloneClientLabels(ws.agent.Labels, ws.config.Preferences))
		localTarget := i == len(draft.Nodes)-1 && draft.Target == nil && (strings.EqualFold(endAddress, "localhost") || net.ParseIP(endAddress).IsLoopback())
		if endPort == node.Port && (localTarget || strings.EqualFold(address, endAddress) || endAddress == node.Listen) {
			return preview, nil, nil, fmt.Errorf("%w: 转发目标不能回到本链路的监听端口", store.ErrInvalid)
		}
		cfg, err := s.forwardConfig(r, ws.config.Config, input)
		if err != nil {
			return preview, nil, nil, err
		}
		writes[i] = store.ForwardWrite{Config: cfg, Input: input, InstanceID: node.InstanceID}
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

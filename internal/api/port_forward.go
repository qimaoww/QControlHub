package api

import (
	"errors"
	"net/http"
	"slices"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

// Only the selected listener's public endpoint and identity cross the API.
// In particular the picker never needs a client profile or its credentials.
type forwardOption struct {
	Transport    string                      `json:"transport,omitempty"`
	Next         *serverconfig.ForwardTarget `json:"next,omitempty"`
	Target       serverconfig.ForwardTarget  `json:"target"`
	AgentName    string                      `json:"agent_name"`
	AgentStatus  string                      `json:"agent_status"`
	RegionCode   string                      `json:"region_code"`
	ProtocolName string                      `json:"protocol_name"`
	Address      string                      `json:"address"`
	Port         int                         `json:"port"`
	Network      string                      `json:"network"`
}

type forwardHop struct {
	option      forwardOption
	version     int
	next        *serverconfig.ForwardTarget
	nextAddress string
	nextPort    int
}

func (s *Server) listPortForwardTargets(w http.ResponseWriter, r *http.Request) {
	hops, err := s.forwardHops(r, true)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	var options []forwardOption = make([]forwardOption, 0, len(hops))
	visible := make(map[serverconfig.ForwardTarget]bool, len(hops))
	for _, hop := range hops {
		visible[hop.option.Target] = true
	}
	for _, hop := range hops {
		if hop.next != nil && visible[*hop.next] {
			hop.option.Next = hop.next
		}
		options = append(options, hop.option)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, options)
}

func (s *Server) forwardHops(r *http.Request, display bool) ([]forwardHop, error) {
	agents, err := s.store.ListAgents(r.Context())
	if err != nil {
		return nil, err
	}
	if display {
		s.resolveAgentRegions(r, agents)
	}
	byID := make(map[string]core.Agent, len(agents))
	for _, agent := range agents {
		byID[agent.ID] = agent
	}
	configs, err := s.store.ForwardConfigs(r.Context())
	if err != nil {
		return nil, err
	}
	var hops []forwardHop
	for _, item := range configs {
		if agent, ok := byID[item.Config.AgentID]; ok {
			hops = append(hops, workspaceForwardHops(agent, item)...)
		}
	}
	return hops, nil
}

func workspaceForwardHops(agent core.Agent, item store.ForwardConfig) []forwardHop {
	config := item.Config
	inventory, err := serverconfig.DiscoverNativeInbounds(config.Engine, config.Content)
	if err != nil {
		return nil
	}
	inputs := serverconfig.ParseAll(config.Engine, config.Content)
	instance := ""
	if agent.SharedAllocation != nil {
		instance = agent.SharedAllocation.ID
	}
	labels := cloneClientLabels(agent.Labels, item.Preferences)
	candidates := clientAddressCandidates(agent)
	var hops []forwardHop
	for _, row := range workspaceInboundRows(inventory, inputs) {
		if row.Port < 1 || row.TargetTag == "" || slices.Contains(item.Management.Disabled, serverconfig.ManagedResource{Section: row.Section, Tag: row.TargetTag}) {
			continue
		}
		input := serverconfig.Input{Tag: row.TargetTag, Port: row.Port, Listen: row.Listen, Protocol: row.ProtocolLabel}
		name := row.ProtocolLabel
		if row.ProjectionIndex != nil {
			input = inputs[*row.ProjectionIndex]
			if err := serverconfig.ApplyClientMetadata(&input, item.Metadata[row.TargetTag]); err != nil {
				continue
			}
			if protocol, found := serverconfig.FindProtocol(config.Engine, input.Protocol); found {
				name = protocol.Name
			}
		}
		address, _, _ := clientDialAddress(config.Engine, input, candidates, labels)
		address, err = serverconfig.NormalizeClientAddress(address)
		if err != nil || input.Protocol == "" {
			continue
		}
		port := input.ClientDialPort()
		if port < 1 || port > 65535 {
			continue
		}
		network := "tcp,udp"
		switch row.Network {
		case "TCP":
			network = "tcp"
		case "UDP":
			network = "udp"
		}
		if input.Protocol == serverconfig.ProtocolPortForward {
			network = input.Network
		}
		target := serverconfig.ForwardTarget{AgentID: agent.ID, ConfigID: config.ID, Engine: config.Engine, InstanceID: instance,
			Tag: row.TargetTag, Port: row.Port, Protocol: input.Protocol}
		option := forwardOption{Target: target, AgentName: agent.Name, AgentStatus: agent.Status, RegionCode: agent.RegionCode,
			ProtocolName: name, Transport: input.Transport, Address: address, Port: port, Network: network}
		hops = append(hops, forwardHop{option: option, version: config.Version, next: input.ForwardTarget, nextAddress: input.TargetAddress, nextPort: input.TargetPort})
	}
	return hops
}

// Walk references iteratively. Store only the first hop in native source: a
// relay targeting another relay must not bypass it and dial the last peer.
func resolveForwardTarget(hops []forwardHop, agentID string, engine core.Engine, originalTag string, input *serverconfig.Input) (map[string]int, error) {
	byTarget := make(map[serverconfig.ForwardTarget]forwardHop, len(hops))
	for _, hop := range hops {
		byTarget[hop.option.Target] = hop
	}
	versions := make(map[string]int)
	seen := make(map[serverconfig.ForwardTarget]bool)
	address, port := input.TargetAddress, input.TargetPort
	for target := input.ForwardTarget; target != nil; {
		if seen[*target] || target.AgentID == agentID && target.Engine == engine && (target.Tag == originalTag || target.Tag == input.Tag || target.Port == input.Port) {
			return nil, errors.New("转发链不能指向自身或形成循环")
		}
		seen[*target] = true
		hop, found := byTarget[*target]
		if !found || address != hop.option.Address || port != hop.option.Port {
			return nil, store.ErrConflict
		}
		if hop.option.Network != "tcp,udp" && input.Network != hop.option.Network {
			return nil, errors.New("所选网络与转发链的目标入站不兼容")
		}
		versions[target.ConfigID] = hop.version
		address, port, target = hop.nextAddress, hop.nextPort, hop.next
	}
	return versions, nil
}

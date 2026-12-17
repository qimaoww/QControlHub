package api

import (
	"net/http"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

type forwardOption = store.ForwardOption

func (s *Server) listPortForwardTargets(w http.ResponseWriter, r *http.Request) {
	agents, err := s.store.ListAgentChoices(r.Context(), false)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	s.resolveAgentRegions(r, agents)
	listeners, err := s.store.ForwardOptions(r.Context())
	if err != nil {
		writeStoreError(w, err)
		return
	}
	var options []forwardOption = forwardTargetOptions(agents, listeners)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, options)
}

func forwardTargetOptions(agents []core.Agent, listeners []store.ForwardOption) []forwardOption {
	byID := make(map[string]core.Agent, len(agents))
	for _, agent := range agents {
		byID[agent.ID] = agent
	}
	var options []forwardOption = make([]forwardOption, 0, len(listeners))
	for _, option := range listeners {
		if agent, ok := byID[option.Target.AgentID]; ok {
			option.AgentName, option.AgentStatus, option.RegionCode = agent.Name, agent.Status, agent.RegionCode
			options = append(options, option)
		}
	}
	return options
}

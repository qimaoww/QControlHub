package api

import (
	"net/http"
)

func (s *Server) overview(w http.ResponseWriter, request *http.Request) {
	excludeTopologyProbes := request.URL.Query().Get("exclude_topology_probes") == "true"
	result, err := s.store.OverviewForView(request.Context(), excludeTopologyProbes)
	if err != nil {
		writeInternalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

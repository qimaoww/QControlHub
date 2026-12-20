package api

import (
	"net/http"
	"strings"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func (s *Server) latestSystemTCPTasks(w http.ResponseWriter, request *http.Request) {
	tasks, err := s.store.LatestSystemTCPTasks(request.Context(), strings.TrimSpace(request.URL.Query().Get("agent_id")))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tasks)
}

// The generic task create/retry routes must not bypass node-management
// authorization for system-wide network changes.
func (s *Server) authorizeSystemBBR(w http.ResponseWriter, request *http.Request) bool {
	if !s.sessionAllows(request, core.PermissionAgentsManage) {
		writeError(w, http.StatusForbidden, "system BBR requires agents.manage and tasks.execute")
		return false
	}
	// The store checks agent administration and online state under the task lock.
	return true
}

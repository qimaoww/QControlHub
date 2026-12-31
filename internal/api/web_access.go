package api

import (
	"net/http"
	"strings"

	"github.com/qimaoww/qcontrolhub/internal/authn"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

// Installation, signed Agent traffic and service probes must continue to
// work when a node has no address yet or reconnects from a new address.
func requiresWebAccess(path string) bool {
	switch path {
	case "/healthz", "/readyz", "/agent/v1/enroll", "/agent/v1/connect", "/agent/v1/public-ip", "/agent/v1/binary",
		"/api/v1/agent-installer", "/api/v1/agent-binary":
		return false
	}
	if rest, ok := strings.CutPrefix(path, "/agent/v1/tasks/"); ok {
		if id, ok := strings.CutSuffix(rest, "/diagnostics"); ok && id != "" && !strings.Contains(id, "/") {
			return false
		}
	}
	return true
}

func (s *Server) getWebAccess(w http.ResponseWriter, r *http.Request) {
	access, err := s.store.WebAccess(r.Context())
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, access)
}

func (s *Server) putWebAccess(w http.ResponseWriter, r *http.Request) {
	var input struct {
		NodeIPOnly *bool `json:"node_ip_only"`
		Revision   int64 `json:"revision"`
	}
	if err := decodeJSON(w, r, &input, 1024); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if input.NodeIPOnly == nil || input.Revision < 1 {
		writeError(w, http.StatusBadRequest, "请提供访问限制开关和当前设置版本。")
		return
	}
	saved, err := s.store.SaveWebAccess(r.Context(), store.WebAccess{NodeIPOnly: *input.NodeIPOnly, Revision: input.Revision}, authn.VerifiedWebIP(r, s.trustedProxies))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	s.recordAudit(r, "settings.web_access.saved", "", "api")
	writeJSON(w, http.StatusOK, saved)
}

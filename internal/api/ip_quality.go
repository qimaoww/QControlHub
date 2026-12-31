package api

import (
	"net/http"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func (s *Server) ipQualityHistory(w http.ResponseWriter, request *http.Request) {
	// Omitting date returns the latest check and available report for each node.
	values := request.URL.Query()
	date, timezone := values.Get("date"), values.Get("timezone")
	if timezone == "" {
		timezone = "UTC"
	}
	w.Header().Set("Cache-Control", "no-store")
	if view := values.Get("view"); view != "" {
		if view != "dashboard" || len(values) != 1 || len(values["view"]) != 1 {
			writeError(w, http.StatusBadRequest, "invalid IP quality view")
			return
		}
		records, err := s.store.IPQualityDashboard(request.Context())
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, core.IPQualityHistory{Timezone: timezone, Dates: []string{}, Records: records, Schedules: []core.IPQualitySchedule{}})
		return
	}
	w.Header().Set("Vary", "Cookie, Authorization")
	var tag string
	var notModified bool
	var match func(string) bool
	if _, key := requestAPIKey(request); !key {
		session, _ := s.sessionForRequest(request)
		match = func(revision string) bool {
			tag = `W/"` + connectionScopeDigest([]any{"ip-quality-v1", date, timezone, connectionSessionAuthority(session), request.Header.Get("Authorization"), revision}) + `"`
			// A wildcard is not evidence of a previously validated date.
			notModified = request.Header.Get("If-None-Match") == tag
			return notModified
		}
	}
	history, err := s.store.ReadIPQualityHistory(request.Context(), date, timezone, match)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if tag != "" {
		w.Header().Set("ETag", tag)
		if notModified {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	// Printed text is only used by the panel's archive renderer.
	for _, record := range history.Records {
		if record.Result != nil {
			record.Result.ReportsText = nil
		}
	}
	writeJSON(w, http.StatusOK, history)
}

func (s *Server) createIPQualityCheck(w http.ResponseWriter, request *http.Request) {
	var input struct {
		AgentID string                `json:"agent_id"`
		Options core.IPQualityOptions `json:"options,omitempty"`
	}
	if err := decodeJSON(w, request, &input, 4<<10); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	task, err := s.store.CreateTask(request.Context(), core.TaskRequest{AgentID: input.AgentID, Action: core.ActionIPQuality, IPQualityOptions: input.Options})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	status := http.StatusCreated
	if task.Reused {
		status = http.StatusOK
	} else {
		s.recordAudit(request, "ip-quality.created", task.ID, task.AgentID)
	}
	writeJSON(w, status, task)
}

func (s *Server) putIPQualitySchedule(w http.ResponseWriter, request *http.Request) {
	var input struct {
		Enabled *bool                  `json:"enabled"`
		Options *core.IPQualityOptions `json:"options,omitempty"`
	}
	if err := decodeJSON(w, request, &input, 4<<10); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if input.Enabled == nil {
		writeError(w, http.StatusBadRequest, "enabled is required")
		return
	}
	schedule, err := s.store.SetIPQualityScheduleOptions(request.Context(), request.PathValue("id"), *input.Enabled, input.Options)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	s.recordAudit(request, "ip-quality.schedule.updated", schedule.AgentID, "")
	writeJSON(w, http.StatusOK, schedule)
}

func (s *Server) authorizeIPQuality(w http.ResponseWriter, request *http.Request) bool {
	if !s.sessionAllows(request, core.PermissionAgentsManage) {
		writeError(w, http.StatusForbidden, "IPQuality requires agents.manage and tasks.execute")
		return false
	}
	return true
}

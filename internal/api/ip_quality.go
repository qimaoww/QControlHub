package api

import (
	"net/http"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func (s *Server) ipQualityHistory(w http.ResponseWriter, request *http.Request) {
	// Omitting date returns the latest check and available report for each node.
	date, timezone := request.URL.Query().Get("date"), request.URL.Query().Get("timezone")
	if timezone == "" {
		timezone = "UTC"
	}
	records, err := s.store.ListIPQualityRecords(request.Context(), date, timezone)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	// The printed text is the panel's own render input, so the history response
	// carries only the structured reports and the archive metadata. Agents still
	// send the text on the WSS result path.
	for index := range records {
		if records[index].Result != nil {
			records[index].Result.ReportsText = nil
		}
	}
	dates, err := s.store.ListIPQualityDates(request.Context(), timezone)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	schedules, err := s.store.ListIPQualitySchedules(request.Context())
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, core.IPQualityHistory{Date: date, Timezone: timezone, Dates: dates, Records: records, Schedules: schedules})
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

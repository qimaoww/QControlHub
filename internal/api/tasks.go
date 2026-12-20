package api

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

func (s *Server) listTasks(w http.ResponseWriter, request *http.Request) {
	query := request.URL.Query()
	limit := core.DefaultPanelSettings().TaskPageSize
	if rawLimit := query.Get("limit"); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed < 1 {
			writeError(w, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
		if parsed > 500 {
			parsed = 500
		}
		limit = parsed
	}
	status := core.TaskStatus(query.Get("status"))
	if status != "" && !status.Valid() {
		writeError(w, http.StatusBadRequest, "invalid task status filter")
		return
	}
	action := core.Action(query.Get("action"))
	if action != "" && !action.Valid() && action != core.ActionPanelFailure {
		writeError(w, http.StatusBadRequest, "invalid task action filter")
		return
	}
	filter := store.TaskFilter{
		AgentID: query.Get("agent_id"), Status: status, Action: action, Limit: limit,
		ExcludeTopologyProbes: query.Get("exclude_topology_probes") == "true",
		View:                  query.Get("view"),
	}
	if filter.View != "" && filter.View != "summary" && filter.View != "status" {
		writeError(w, http.StatusBadRequest, "不支持的任务视图")
		return
	}
	if !utf8.ValidString(filter.AgentID) || strings.ContainsRune(filter.AgentID, 0) {
		writeError(w, http.StatusBadRequest, "invalid agent_id filter")
		return
	}
	if raw := query.Get("task_ids"); raw != "" {
		filter.IDs = strings.Split(raw, ",")
		if len(filter.IDs) > 100 {
			writeError(w, http.StatusBadRequest, "at most 100 task IDs per request")
			return
		}
		for _, id := range filter.IDs {
			if id == "" || len(id) > 128 || !utf8.ValidString(id) || strings.ContainsRune(id, 0) || strings.TrimSpace(id) != id {
				writeError(w, http.StatusBadRequest, "invalid task ID")
				return
			}
		}
		if query.Get("limit") == "" {
			filter.Limit = len(filter.IDs)
		}
	}
	tasks, err := s.store.QueryTasks(request.Context(), filter)
	if err != nil {
		writeInternalError(w, err)
		return
	}
	if !s.sessionAllows(request, core.PermissionAgentConfigRead) {
		for i := range tasks {
			tasks[i].ForwardOperationID = ""
		}
	}
	writeJSON(w, http.StatusOK, tasks)
}

// Automatic page entry may reuse an already validated encrypted task snapshot.
// Deployment preflight deliberately omits prefer_cached. It is an early drift
// check, not an atomic compare-and-swap of the Agent's configuration.
const automaticConfigReadCacheTTL = 600 * time.Second

func (s *Server) authorizeProxyTask(w http.ResponseWriter, r *http.Request, action core.Action) bool {
	if action.ProxyComponent() == "" {
		return true
	}
	if !s.sessionAllows(r, core.PermissionAgentsRead) || (!action.ChecksProxy() && !s.sessionAllows(r, core.PermissionAgentsManage)) {
		writeError(w, http.StatusForbidden, "无节点代理操作权限")
		return false
	}
	return true
}

func (s *Server) getTaskBatch(w http.ResponseWriter, request *http.Request) {
	query, err := url.ParseQuery(request.URL.RawQuery)
	agentID := query.Get("agent_id")
	if err != nil || !utf8.ValidString(agentID) || strings.ContainsRune(agentID, 0) || len(query["agent_id"]) > 1 {
		writeError(w, http.StatusBadRequest, "invalid agent_id filter")
		return
	}
	items, err := s.store.TaskBatch(request.Context(), request.PathValue("id"), agentID, s.sessionAllows(request, core.PermissionConfigsRead))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) createTask(w http.ResponseWriter, request *http.Request) {
	var input struct {
		core.TaskRequest
		BatchID       string `json:"batch_id,omitempty"`
		PreferCached  bool   `json:"prefer_cached,omitempty"`
		SkipIfCurrent bool   `json:"skip_if_current,omitempty"`
	}
	if err := decodeJSON(w, request, &input, 64<<10); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if input.ExpectedTCPParameters != nil && !s.sessionAllows(request, core.PermissionMetricsRead) {
		writeError(w, http.StatusForbidden, "TCP baseline comparison requires metrics.read")
		return
	}
	if input.BatchID != "" && (input.PreferCached || input.ConfigID != "" || input.Action == core.ActionDeploy || input.Action == core.ActionValidate) {
		writeError(w, http.StatusBadRequest, "use the configuration execution endpoint for batched configurations")
		return
	}
	if input.PreferCached && input.Action != core.ActionReadConfig && input.Action != core.ActionReadManagedConfig {
		writeError(w, http.StatusBadRequest, "prefer_cached is only supported for configuration read tasks")
		return
	}
	if input.SkipIfCurrent && input.Action != core.ActionUpgradeAgent {
		writeError(w, http.StatusBadRequest, "仅更新 Agent 的任务支持跳过最新版。")
		return
	}
	if input.SkipIfCurrent {
		input.SkipUpgradeVersion = s.agentUpgradePackageVersion()
	}
	if !s.authorizeProxyTask(w, request, input.Action) {
		return
	}
	if input.Action.SystemBBR() && !s.authorizeSystemBBR(w, request) {
		return
	}
	if input.Action == core.ActionIPQuality && !s.authorizeIPQuality(w, request) {
		return
	}
	var task core.Task
	var err error
	if input.PreferCached {
		task, err = s.store.CreateTaskWithReadCache(request.Context(), input.TaskRequest, automaticConfigReadCacheTTL)
	} else {
		task, err = s.store.CreateBatchTask(request.Context(), input.TaskRequest, store.BatchTaskOptions{ID: input.BatchID, SkipIfCurrent: input.SkipIfCurrent, CanReadTasks: s.sessionAllows(request, core.PermissionTasksRead)})
	}
	if err != nil {
		if errors.Is(err, store.ErrAgentAlreadyCurrent) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeStoreError(w, err)
		return
	}
	task.ConfigContent = ""
	if !s.sessionAllows(request, core.PermissionAgentConfigRead) {
		task.ForwardOperationID = ""
	}
	if !task.Reused || (input.BatchID == "" && task.Status != core.TaskSucceeded) {
		s.recordAudit(request, "task.created", task.ID, string(task.Action)+" "+string(task.Engine)+" "+task.AgentID)
	}
	status := http.StatusCreated
	if task.Reused {
		status = http.StatusOK
	}
	writeJSON(w, status, task)
}

func (s *Server) getTask(w http.ResponseWriter, request *http.Request) {
	read := s.store.GetTask
	switch request.URL.Query().Get("view") {
	case "status":
		read = s.store.GetTaskState
	case "":
	default:
		writeError(w, http.StatusBadRequest, "不支持的任务视图")
		return
	}
	task, err := read(request.Context(), request.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if !s.sessionAllows(request, core.PermissionAgentConfigRead) {
		task.ForwardOperationID = ""
	}
	writeJSON(w, http.StatusOK, task)
}

func (s *Server) getTaskConfigSnapshot(w http.ResponseWriter, request *http.Request) {
	task, err := s.store.GetTask(request.Context(), request.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if err := s.store.CheckAgentAccess(request.Context(), task.AgentID, !task.SharedInstance); err != nil {
		writeStoreError(w, err)
		return
	}
	if (task.Action != core.ActionReadConfig && task.Action != core.ActionReadManagedConfig) || task.Status != core.TaskSucceeded {
		writeStoreError(w, store.ErrNotFound)
		return
	}
	content, dependencies, err := s.store.ReadTaskSnapshotDetails(request.Context(), task.ID, task.AgentID, task.Engine)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"content": content, "dependencies": dependencies})
}

func (s *Server) cancelTask(w http.ResponseWriter, request *http.Request) {
	if err := s.store.CancelTask(request.Context(), request.PathValue("id")); err != nil {
		writeStoreError(w, err)
		return
	}
	s.recordAudit(request, "task.canceled", request.PathValue("id"), "")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) retryTask(w http.ResponseWriter, request *http.Request) {
	previous, err := s.store.GetTaskState(request.Context(), request.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if !s.authorizeProxyTask(w, request, previous.Action) {
		return
	}
	if previous.Action.SystemBBR() && !s.authorizeSystemBBR(w, request) {
		return
	}
	if previous.Action == core.ActionIPQuality && !s.authorizeIPQuality(w, request) {
		return
	}
	task, err := s.store.RetryTask(request.Context(), request.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	task.ConfigContent = ""
	s.recordAudit(request, "task.retried", task.ID, "")
	writeJSON(w, http.StatusCreated, task)
}

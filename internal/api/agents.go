package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

// An empty region_code tells list clients to wait for a later list read instead
// of starting a per-node lookup when the shared resolution budget expires.
type agentListItem struct {
	core.Agent
	RegionCode    string `json:"region_code"`
	AgentUpToDate *bool  `json:"agent_up_to_date,omitempty"`
}

type agentChoiceMetrics struct {
	BBR *core.SystemBBRStatus `json:"bbr"`
}

type agentChoice struct {
	ID           string              `json:"id"`
	Name         string              `json:"name"`
	RegionCode   string              `json:"region_code"`
	Status       string              `json:"status"`
	OS           string              `json:"os,omitempty"`
	Arch         string              `json:"arch,omitempty"`
	CanManage    bool                `json:"can_manage"`
	Capabilities []core.Engine       `json:"capabilities"`
	Features     []string            `json:"features,omitempty"`
	Metrics      *agentChoiceMetrics `json:"metrics,omitempty"`
}

func (s *Server) listAgentChoices(w http.ResponseWriter, request *http.Request, withTCP bool) {
	withTCP = withTCP && s.sessionAllows(request, core.PermissionMetricsRead)
	agents, err := s.store.ListAgentChoices(request.Context(), withTCP)
	if err != nil {
		writeInternalError(w, err)
		return
	}
	s.resolveAgentRegions(request, agents)
	items := make([]agentChoice, len(agents))
	for i, a := range agents {
		items[i] = agentChoice{ID: a.ID, Name: a.Name, Status: a.Status, RegionCode: a.RegionCode, CanManage: a.CanManage, Capabilities: a.Capabilities, Features: a.Features}
		if withTCP && a.CanManage {
			items[i].OS, items[i].Arch = a.OS, a.Arch
			if a.Metrics.BBR != nil {
				items[i].Metrics = &agentChoiceMetrics{BBR: a.Metrics.BBR}
			}
		}
	}
	writeJSON(w, http.StatusOK, items)
}

type agentRates struct {
	CollectedAt          time.Time `json:"collected_at"`
	NetworkAvailable     bool      `json:"network_available"`
	NetworkRateAvailable *bool     `json:"network_rate_available,omitempty"`
	NetworkRXBPS         uint64    `json:"network_rx_bps"`
	NetworkTXBPS         uint64    `json:"network_tx_bps"`
}

type agentMonitorMetrics struct {
	agentRates
	CPUCores         int32   `json:"cpu_cores,omitempty"`
	CPUAvailable     bool    `json:"cpu_available"`
	CPUPercent       float64 `json:"cpu_percent"`
	MemoryAvailable  bool    `json:"memory_available"`
	MemoryUsedBytes  uint64  `json:"memory_used_bytes"`
	MemoryTotalBytes uint64  `json:"memory_total_bytes"`
	DiskAvailable    bool    `json:"disk_available"`
	DiskUsedBytes    uint64  `json:"disk_used_bytes"`
	DiskTotalBytes   uint64  `json:"disk_total_bytes"`
	NetworkRXBytes   uint64  `json:"network_rx_bytes"`
	NetworkTXBytes   uint64  `json:"network_tx_bytes"`
}

type agentMonitorItem struct {
	ID         string                            `json:"id"`
	Name       string                            `json:"name"`
	CanManage  bool                              `json:"can_manage"`
	RegionCode string                            `json:"region_code"`
	Status     string                            `json:"status"`
	Labels     map[string]string                 `json:"labels,omitempty"`
	NodeIPs    []core.NodeIP                     `json:"node_ips,omitzero"`
	Runtime    map[core.Engine]core.RuntimeState `json:"runtime,omitempty"`
}

type dashboardAgent struct {
	agentMonitorItem
	Geo      *core.AgentGeo          `json:"geo,omitempty"`
	TimeZone core.AgentTimeZoneState `json:"time_zone,omitzero"`
	Metrics  *agentRates             `json:"metrics,omitempty"`
}

type monitorAgent struct {
	agentMonitorItem
	Arch     string               `json:"arch"`
	LastSeen time.Time            `json:"last_seen"`
	Metrics  *agentMonitorMetrics `json:"metrics,omitempty"`
}

func monitorItems(agents []core.Agent, dashboard, withMetrics bool) []any {
	items := make([]any, len(agents))
	for i, a := range agents {
		item := agentMonitorItem{ID: a.ID, Name: a.Name, CanManage: a.CanManage, RegionCode: a.RegionCode,
			Status: a.Status, Runtime: a.Runtime, Labels: a.Labels}
		m := a.Metrics
		rates := agentRates{m.CollectedAt, m.NetworkAvailable, m.NetworkRateAvailable, m.NetworkRXBPS, m.NetworkTXBPS}
		if withMetrics {
			item.NodeIPs = a.NodeIPs
		}
		if dashboard {
			row := dashboardAgent{agentMonitorItem: item, TimeZone: a.TimeZone}
			if withMetrics {
				row.Geo, row.Metrics = a.Geo, &rates
			}
			items[i] = row
		} else {
			row := monitorAgent{agentMonitorItem: item, Arch: a.Arch, LastSeen: a.LastSeen}
			if withMetrics {
				row.Metrics = &agentMonitorMetrics{rates, m.CPUCores, m.CPUAvailable, m.CPUPercent,
					m.MemoryAvailable, m.MemoryUsedBytes, m.MemoryTotalBytes, m.DiskAvailable, m.DiskUsedBytes,
					m.DiskTotalBytes, m.NetworkRXBytes, m.NetworkTXBytes}
			}
			items[i] = row
		}
	}
	return items
}

func (s *Server) listAgents(w http.ResponseWriter, request *http.Request) {
	query := request.URL.Query()
	var agents []core.Agent
	var err error
	enrollment := s.sessionAllows(request, core.PermissionEnrollmentManage)
	switch view := query.Get("view"); view {
	case "picker", "tcp":
		s.listAgentChoices(w, request, view == "tcp")
		return
	case "dashboard", "monitor":
		dashboard := view == "dashboard"
		metrics := s.sessionAllows(request, core.PermissionMetricsRead)
		agents, err := s.store.ListAgentMonitor(request.Context(), dashboard, metrics)
		if err != nil {
			writeInternalError(w, err)
			return
		}
		s.resolveAgentRegions(request, agents)
		writeJSON(w, http.StatusOK, monitorItems(agents, dashboard, metrics))
		return
	case "detail":
		id := query.Get("agent_id")
		if len(query["agent_id"]) != 1 || id == "" || len(id) > 128 || !utf8.ValidString(id) || strings.ContainsRune(id, 0) || strings.TrimSpace(id) != id {
			writeError(w, http.StatusBadRequest, "节点 ID 无效")
			return
		}
		agents, err = s.store.ListAgentsByID(request.Context(), []string{id})
		if err == nil && enrollment && len(agents) == 1 {
			var available map[string]bool
			available, err = s.store.ListEnrollmentCommandAvailability(request.Context(), []string{id})
			agents[0].EnrollmentCommandAvailable = available[id]
		}
	case "":
		list := s.store.ListAgents
		if enrollment {
			list = s.store.ListAgentsWithEnrollmentCommands
		}
		agents, err = list(request.Context())
	default:
		writeError(w, http.StatusBadRequest, "不支持的节点视图")
		return
	}
	if err != nil {
		writeInternalError(w, err)
		return
	}
	// Resolve derived display data before the metrics redaction below: region
	// detection reads the public address out of those metrics.
	s.resolveAgentRegions(request, agents)
	for index := range agents {
		s.redactAgentMetrics(request, &agents[index])
	}
	items := make([]agentListItem, len(agents))
	packageVersion := s.agentUpgradePackageVersion()
	for index, agent := range agents {
		items[index] = agentListItem{Agent: agent, RegionCode: agent.RegionCode}
		if agent.CanManage && packageVersion != "" && agent.Version != "" && agent.Version != "dev" {
			current := agent.Version == packageVersion
			items[index].AgentUpToDate = &current
		}
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) redactAgentMetrics(request *http.Request, agent *core.Agent) {
	if !s.sessionAllows(request, core.PermissionMetricsRead) {
		agent.Metrics = core.HostMetrics{}
		agent.NodeIPs = nil
	}
}

// Instance metadata can refresh without loading or decrypting configuration
// bodies, including for accounts without fleet permission.
func (s *Server) agentConfigState(w http.ResponseWriter, request *http.Request) {
	agent, err := s.store.GetAgent(request.Context(), request.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	engine := core.Engine(request.PathValue("engine"))
	allowed := false
	for _, enabled := range agent.Capabilities {
		allowed = allowed || enabled == engine
	}
	if !allowed {
		writeError(w, http.StatusNotFound, "内核未授权或已关闭")
		return
	}
	s.redactAgentMetrics(request, &agent)
	writeJSON(w, http.StatusOK, agent)
}

func (s *Server) putAgentName(w http.ResponseWriter, request *http.Request) {
	var input struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(w, request, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if err := s.store.SetAgentName(request.Context(), request.PathValue("id"), input.Name); err != nil {
		writeStoreError(w, err)
		return
	}
	s.recordAudit(request, "agent.renamed", request.PathValue("id"), input.Name)
	writeJSON(w, http.StatusOK, input)
}

func (s *Server) deleteAgent(w http.ResponseWriter, request *http.Request) {
	agentID := request.PathValue("id")
	if err := s.store.DeleteAgent(request.Context(), agentID); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			slog.Error("agent deletion timed out", "agent_id", agentID, "error", err)
			writeError(w, http.StatusGatewayTimeout, "删除节点超时，请刷新确认节点状态后再重试；若持续超时，请管理员查看服务日志。")
			return
		}
		writeStoreError(w, err)
		return
	}
	if !store.AfterRequestCommit(request.Context(), func() { s.DisconnectAgent(agentID) }) {
		s.DisconnectAgent(agentID)
	}
	s.recordAudit(request, "agent.deleted", agentID, "")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) putAgentClientAddress(w http.ResponseWriter, request *http.Request) {
	var input struct {
		Address     *string                `json:"address"`
		Name        *string                `json:"name"`
		AddressMode *string                `json:"address_mode"`
		IPSource    *string                `json:"ip_source"`
		IPInterface string                 `json:"ip_interface"`
		Profile     *clientProfileSelector `json:"profile"`
	}
	if err := decodeJSON(w, request, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var address *string
	if input.Address != nil {
		value := strings.TrimSpace(*input.Address)
		address = &value
	}
	if address != nil && *address != "" {
		var err error
		value, err := serverconfig.NormalizeClientAddress(*address)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		address = &value
	}
	var name *string
	if input.Name != nil {
		value := strings.TrimSpace(*input.Name)
		if value != "" && (utf8.RuneCountInString(value) > 100 || strings.ContainsAny(value, "\r\n")) {
			writeError(w, http.StatusBadRequest, "客户端节点名称不能超过 100 个字符")
			return
		}
		name = &value
	}
	var addressMode *string
	if input.AddressMode != nil {
		value := strings.TrimSpace(*input.AddressMode)
		if value != core.SubStoreAddressModeAuto && value != core.SubStoreAddressModeIPv4 && value != core.SubStoreAddressModeIPv6 {
			writeError(w, http.StatusBadRequest, "客户端地址协议栈必须是 auto、ipv4 或 ipv6")
			return
		}
		addressMode = &value
	}
	if input.IPSource != nil {
		source := *input.IPSource
		valid := source == core.NodeIPModeAuto || source == core.NodeIPModeProbe || source == core.NodeIPModeInterface
		if !valid || input.Profile != nil || address != nil && *address != "" ||
			(source == core.NodeIPModeInterface) != (input.IPInterface != "") ||
			len(input.IPInterface) > 64 || strings.ContainsAny(input.IPInterface, "/\\\x00\n\r") {
			writeError(w, http.StatusBadRequest, "节点地址来源或网卡无效")
			return
		}
		// Non-manual modes replace the prior manual connection setting.
		empty := ""
		address = &empty
	} else if input.IPInterface != "" {
		writeError(w, http.StatusBadRequest, "指定网卡需要选择网卡取址")
		return
	}
	if address == nil && name == nil && addressMode == nil && input.IPSource == nil {
		writeError(w, http.StatusBadRequest, "至少需要提供一个客户端显示参数")
		return
	}
	var saveErr error
	if input.Profile != nil {
		label, err := s.clientProfileNameLabel(request.Context(), request.PathValue("id"), *input.Profile)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		saveErr = s.store.SetConfigClientPreferences(request.Context(), request.PathValue("id"), label, address, name, addressMode)
	} else {
		saveErr = s.store.SetAgentAddressPreferences(request.Context(), request.PathValue("id"), address, name, addressMode, input.IPSource, input.IPInterface)
	}
	if err := saveErr; err != nil {
		writeStoreError(w, err)
		return
	}
	s.recordAudit(request, "agent.client_display.updated", request.PathValue("id"), "client display preferences updated")
	result := map[string]string{}
	if address != nil {
		result["address"] = *address
	}
	if name != nil {
		result["name"] = *name
	}
	if addressMode != nil {
		result["address_mode"] = *addressMode
	}
	if input.IPSource != nil {
		result["ip_source"] = *input.IPSource
		if input.IPInterface != "" {
			result["ip_interface"] = input.IPInterface
		}
	}
	writeJSON(w, http.StatusOK, result)
}

package api

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

func (s *Server) listMeasurementRecords(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || !slices.Contains([]string{"", "true", "false"}, query.Get("hide_ip")) ||
		!validQueryText(query, "date", "tool", "node", "status", "timezone", "anchor", "before", "after", "page", "limit", "hide_ip") {
		writeError(w, 400, "测量记录筛选或分页参数无效")
		return
	}
	input := store.MeasurementQuery{
		Date: query.Get("date"), Tool: query.Get("tool"), Node: query.Get("node"), Status: query.Get("status"),
		Timezone: query.Get("timezone"), Anchor: query.Get("anchor"), Before: query.Get("before"), After: query.Get("after"),
		Page: 1, Limit: 10,
	}
	if v := query.Get("page"); v != "" {
		input.Page, _ = strconv.Atoi(v)
	}
	if v := query.Get("limit"); v != "" {
		input.Limit, _ = strconv.Atoi(v)
	}
	if input.Page < 1 || input.Page > 1000000 || input.Limit < 1 || input.Limit > 100 || len(input.Node) > 100 || len(input.Anchor) > 100 ||
		!slices.Contains([]string{"", "ping", "traceroute", "mtr", "iperf3", "iperf3-tcp", "iperf3-udp"}, input.Tool) ||
		!slices.Contains([]string{"", "succeeded", "failed", "canceled", "unreached"}, input.Status) {
		writeError(w, 400, "测量记录筛选或分页参数无效")
		return
	}
	page, err := s.store.MeasurementRecords(r.Context(), input)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	s.measurementRegions(r, page.Records)
	if query.Get("hide_ip") == "true" {
		writeMaskedMeasurement(w, page)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// Use the same region policy as the nodes page for older records and for
// endpoints without a manual region at execution. Automatic location is
// never persisted into a session readable without metrics.read.
func (s *Server) measurementRegions(r *http.Request, records []core.MeasurementRecord) {
	ids := map[string]bool{}
	for _, record := range records {
		for _, ep := range []core.DiagnosticEndpoint{record.Node1, record.Node2} {
			if ep.AgentID != "" && record.Regions[ep.AgentID] == "" {
				ids[ep.AgentID] = true
			}
		}
	}
	if len(ids) == 0 {
		return
	}
	agents, err := s.store.ListAgentsByID(r.Context(), slices.Collect(maps.Keys(ids)))
	if err != nil {
		return
	}
	s.resolveAgentRegions(r, agents)
	regions := make(map[string]string, len(agents))
	for _, agent := range agents {
		regions[agent.ID] = agent.RegionCode
	}
	for i := range records {
		record := &records[i]
		for _, id := range []string{record.Node1.AgentID, record.Node2.AgentID} {
			if regions[id] == "" || record.Regions[id] != "" {
				continue
			}
			if record.Regions == nil {
				record.Regions = make(map[string]string)
			}
			record.Regions[id] = regions[id]
		}
	}
}

func (s *Server) getMeasurementRecord(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || !slices.Contains([]string{"", "true", "false"}, query.Get("hide_ip")) || !validQueryText(query, "hide_ip") || !validDiagnosticID(r.PathValue("id")) {
		writeError(w, 400, "测量记录 ID 无效")
		return
	}
	session, err := s.store.GetDiagnostic(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if session.TopologyProbe != nil && *session.TopologyProbe || !slices.Contains([]string{"succeeded", "failed", "canceled"}, session.State) {
		writeStoreError(w, store.ErrNotFound)
		return
	}
	if query.Get("hide_ip") == "true" {
		writeMaskedMeasurement(w, session)
		return
	}
	writeJSON(w, http.StatusOK, session)
}

// Mask free-form diagnostics as well as endpoint fields. Decode numbers without
// rounding counters, and never modify the stored document or its raw outputs.
func writeMaskedMeasurement(w http.ResponseWriter, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		writeInternalError(w, err)
		return
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		writeInternalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, maskMeasurement(value))
}

func maskMeasurement(value any) any {
	switch v := value.(type) {
	case string:
		return ipQualityAddressToken.ReplaceAllStringFunc(v, func(token string) string {
			ip, err := netip.ParseAddr(token)
			if err != nil {
				return token
			}
			ip = ip.Unmap()
			if ip.Is4() {
				parts := strings.Split(ip.String(), ".")
				return parts[0] + "." + parts[1] + ".*.*"
			}
			parts := strings.Split(ip.String(), ":")
			return parts[0] + ":****::" + parts[len(parts)-1]
		})
	case []any:
		for i, item := range v {
			v[i] = maskMeasurement(item)
		}
	case map[string]any:
		masked := make(map[string]any, len(v))
		for key, item := range v {
			masked[maskMeasurement(key).(string)] = maskMeasurement(item)
		}
		return masked
	}
	return value
}

func (s *Server) pruneMeasurements(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Revision int64 `json:"revision"`
	}
	if err := decodeJSON(w, r, &input, 1024); err != nil || input.Revision < 1 {
		writeError(w, 400, "请提供当前设置版本")
		return
	}
	counts, err := s.store.PruneMeasurementHistory(r.Context(), time.Now().UTC(), input.Revision)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	s.recordAudit(r, "settings.measurements.pruned", "", "api")
	writeJSON(w, http.StatusOK, counts)
}

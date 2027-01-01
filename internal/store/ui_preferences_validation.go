package store

import (
	"encoding/json"
	"net/netip"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/geoip"
)

type preferenceRule struct {
	valid  func(json.RawMessage) bool
	schema map[string]any
}

func preferenceString(raw json.RawMessage) (string, bool) {
	var value string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	return value, true
}
func preferenceText(max int) preferenceRule {
	return preferenceRule{func(raw json.RawMessage) bool {
		value, ok := preferenceString(raw)
		return ok && utf8.RuneCountInString(value) <= max && !strings.ContainsRune(value, 0)
	}, map[string]any{"type": "string", "maxLength": max}}
}
func preferenceEnum(values ...string) preferenceRule {
	return preferenceRule{func(raw json.RawMessage) bool {
		value, ok := preferenceString(raw)
		if !ok {
			return false
		}
		for _, allowed := range values {
			if value == allowed {
				return true
			}
		}
		return false
	}, map[string]any{"type": "string", "enum": values}}
}
func preferencePattern(pattern string, max int) preferenceRule {
	compiled := regexp.MustCompile(pattern)
	return preferenceRule{func(raw json.RawMessage) bool {
		value, ok := preferenceString(raw)
		return ok && len(value) <= max && compiled.MatchString(value)
	}, map[string]any{"type": "string", "pattern": pattern, "maxLength": max}}
}

func preferenceProbeOrder() preferenceRule {
	// Stored pairs can predate the current 16-hex suffix and use segmented IDs.
	const maxIDLength = 100
	id := regexp.MustCompile(`^dpb_[A-Za-z0-9]+(?:_[A-Za-z0-9]+)*$`)
	return preferenceRule{func(raw json.RawMessage) bool {
		var ids []string
		if json.Unmarshal(raw, &ids) != nil || ids == nil || len(ids) > core.DashboardProbeMaxPairsPerOwner {
			return false
		}
		seen := make(map[string]bool, len(ids))
		for _, value := range ids {
			if len(value) > maxIDLength || !id.MatchString(value) || seen[value] {
				return false
			}
			seen[value] = true
		}
		return true
	}, map[string]any{
		"type": "array", "maxItems": core.DashboardProbeMaxPairsPerOwner, "uniqueItems": true,
		"items":       map[string]any{"type": "string", "pattern": id.String(), "maxLength": maxIDLength},
		"description": "手动排序的监测组 ID，按显示顺序排列。忽略已删除的组，未列出的组按默认顺序追加。",
	}}
}

func preferenceCalendar(layout string, empty bool) preferenceRule {
	format := "date"
	pattern := `^\d{4}-\d{2}-\d{2}$`
	if layout == "2006-01" {
		format = ""
		pattern = `^\d{4}-\d{2}$`
	}
	if empty {
		pattern = "^(?:" + strings.Trim(pattern, "^$") + "|)$"
	}
	schema := map[string]any{"type": "string", "pattern": pattern, "maxLength": len(layout)}
	// Empty strings represent the latest-date selection.
	if format != "" && !empty {
		schema["format"] = format
	}
	return preferenceRule{func(raw json.RawMessage) bool {
		value, ok := preferenceString(raw)
		if !ok {
			return false
		}
		if empty && value == "" {
			return true
		}
		_, err := time.Parse(layout, value)
		return err == nil
	}, schema}
}

var preferenceBool = preferenceRule{func(raw json.RawMessage) bool { return string(raw) == "true" || string(raw) == "false" }, map[string]any{"type": "boolean"}}

func preferenceIntRange(minVal, maxVal int) preferenceRule {
	return preferenceRule{func(raw json.RawMessage) bool {
		s := strings.TrimSpace(string(raw))
		if s == "" || strings.ContainsAny(s, ".eE\" ") {
			return false
		}
		var value int
		if json.Unmarshal(raw, &value) != nil {
			return false
		}
		return value >= minVal && value <= maxVal
	}, map[string]any{"type": "integer", "minimum": minVal, "maximum": maxVal}}
}

// Pickers can return agents enrolled before IDs were fixed-width hex.
const preferenceAgentMax = 100 // measurement and connection filter limit
const preferenceInstanceMax = 20

var preferenceAgent = preferencePattern(`^(?:`+storedAgentIDPattern+`|)$`, preferenceAgentMax)
var preferenceInstance = preferencePattern(`^(?:main|shr_[0-9a-f]{16}|)$`, preferenceInstanceMax)
var preferenceTarget = preferencePattern(`^(?:sst_[0-9a-f]{16}|sst_default|)$`, 20)
var preferenceDate = preferenceCalendar("2006-01-02", true)
var preferenceCount = preferencePattern(`^(?:[1-9][0-9]?|[1-4][0-9]{2}|500)$`, 3)
var preferenceIP = preferenceRule{func(raw json.RawMessage) bool {
	value, ok := preferenceString(raw)
	if !ok {
		return false
	}
	if value == "" {
		return true
	}
	address, err := netip.ParseAddr(value)
	return err == nil && address.Zone() == ""
}, map[string]any{"type": "string", "maxLength": 45, "description": "IPv4 or IPv6 address, or an empty filter"}}
var preferenceCountry = preferenceRule{func(raw json.RawMessage) bool {
	value, ok := preferenceString(raw)
	return ok && (value == "" || geoip.ValidRegionCode(value))
}, map[string]any{"type": "string", "maxLength": 2, "description": "Supported country code, or an empty filter"}}

func taskActionPreference() preferenceRule {
	values := []string{""}
	for _, action := range core.TaskFilterActions() {
		values = append(values, string(action))
	}
	return preferenceEnum(values...)
}

func enginePreference() preferenceRule {
	values := []string{""}
	for _, engine := range core.AllEngines() {
		values = append(values, string(engine))
	}
	return preferenceEnum(values...)
}

func diagnosticPreferenceRules() map[string]preferenceRule {
	tools := []string{"ping", "traceroute", "mtr", "iperf3"}
	rules := map[string]preferenceRule{"tool": preferenceEnum(tools...), "advanced": preferenceBool, "mask_export": preferenceBool}
	rules["section"] = preferenceEnum("live", "records")
	rules["archive_date"] = preferenceCalendar("2006-01-02", true)
	rules["archive_tool"] = preferenceEnum("", "ping", "traceroute", "mtr", "iperf3-tcp", "iperf3-udp")
	rules["archive_node"] = preferenceAgent
	rules["archive_status"] = preferenceEnum("", "succeeded", "failed", "canceled", "unreached")
	rules["mtr_view"] = preferenceEnum("graph", "data")
	rules["family"] = preferenceEnum("IPv4", "IPv6")
	rules["target_mode"] = preferenceEnum("", "ip")
	rules["provider"] = preferenceEnum("NextTrace-API", "IP.SB", "IPInfo", "IPInsight", "IPAPI.com", "IPInfoLocal", "ipdb.one", "chunzhen", "DN42", "disable-geoip")
	endpoint := preferencePattern(`^(?:`+storedAgentIDPattern+`/(?:shr_[0-9a-f]{16})?|)$`, preferenceAgentMax+1+preferenceInstanceMax)
	rules["node1"], rules["node2"] = endpoint, endpoint
	rules["protocol_traceroute"] = preferenceEnum("icmp", "tcp", "udp")
	rules["protocol_mtr"] = rules["protocol_traceroute"]
	rules["protocol_iperf3"] = preferenceEnum("tcp", "udp")
	id := preferencePattern(`^(?:ndg_[0-9a-f]{16}|)$`, 20)
	for _, tool := range tools {
		for _, name := range []string{"record", "reverse", "parameters"} {
			rules[name+"_"+tool] = id
		}
	}
	return rules
}

var uiPreferenceRules = map[string]map[string]preferenceRule{
	"dashboard": {
		"traffic_month":         preferenceCalendar("2006-01", false),
		"traffic_period":        preferenceEnum("today", "week", "month"),
		"traffic_rank_period":   preferenceEnum("month", "cycle"),
		"traffic_rank_limit":    preferenceEnum("5", "10", "all"),
		"traffic_rank_scope":    preferenceEnum("all", "current"),
		"topo_history_range":    preferenceEnum("1h", "6h", "24h", "7d"),
		"topo_group":            preferenceText(40),
		"topo_view_mode":        preferenceEnum("flow", "map"),
		"topo_show_history":     preferenceBool,
		"topo_groups_collapsed": preferenceBool,
	},
	"topology": {
		"history_range":                    preferenceEnum("1h", "6h", "24h", "7d"),
		"view_mode":                        preferenceEnum("flow", "map", "focus", "overview"),
		"domain_group":                     preferenceEnum("", "all", "domain:multihop", "domain:apac", "domain:emea", "domain:amer", "domain:cross", "domain:external"),
		"selected_group":                   preferenceText(40),
		"focus_viz":                        preferenceEnum("flow", "map"),
		"status_filter":                    preferenceEnum("all", "abnormal", "running", "multihop", "paused"),
		"sort_by":                          preferenceEnum("default", "manual", "abnormal", "latency_desc", "loss_desc", "name_asc"),
		"group_order":                      preferenceProbeOrder(),
		"metric_dir":                       preferenceEnum("both", "forward", "reverse"),
		"route_mode":                       preferenceEnum("mtr", "traceroute"),
		"route_protocol":                   preferenceEnum("icmp", "tcp"),
		"route_mask_ip":                    preferenceBool,
		"route_direction":                  preferenceEnum("forward", "reverse"),
		"default_protocol":                 preferenceEnum("icmp", "tcp"),
		"default_count":                    preferenceIntRange(1, 100),
		"default_interval_ms":              preferenceIntRange(200, 5000),
		"default_timeout_ms":               preferenceIntRange(100, 5000),
		"default_port":                     preferenceIntRange(1, 65535),
		"default_size":                     preferenceIntRange(0, 1400),
		"default_auto_enabled":             preferenceBool,
		"default_auto_interval_seconds":    preferenceIntRange(15, 3600),
		"default_bidirectional":            preferenceBool,
		"default_capture_route_on_anomaly": preferenceBool,
	},
	"node-region":    {"region_search": preferenceText(200)},
	"notifications":  {"tab": preferenceEnum("channels", "rules", "templates", "deliveries", "service"), "template_event": preferenceEnum("task.failed", "agent.offline", "agent.online", "traffic.quota", "traffic.warning", "speed.high", "speed.low", "speed.recovered", "panel.update")},
	"shell":          {"collapsed": preferenceBool},
	"nodes":          {"search": preferenceText(200)},
	"certificates":   {"search": preferenceText(200), "tab": preferenceEnum("list", "orders", "accounts", "bindings")},
	"users":          {"query": preferenceText(200), "role": preferenceEnum("", "admin", "user")},
	"themes":         {"motion": preferenceBool},
	"settings":       {"tab": preferenceEnum("basics", "engines", "agents", "tasks", "retention", "cleanup", "certificates", "proxies", "api")},
	"traffic":        {"month": preferenceCalendar("2006-01", false), "search": preferenceText(200), "scope": preferenceEnum("current", "all"), "agent": preferenceAgent, "engine": enginePreference(), "status": preferenceEnum("", "active", "metering", "blocked", "waiting", "stopped", "offline", "error"), "view": preferenceEnum("cards", "list"), "advanced": preferenceBool, "manage": preferenceBool},
	"tasks":          {"status": preferenceEnum("", "pending", "running", "succeeded", "failed", "canceled"), "agent_id": preferenceAgent, "action": taskActionPreference(), "limit": preferenceCount},
	"logs":           {"agent_id": preferenceAgent, "instance_id": preferenceInstance, "engine": enginePreference(), "level": preferenceEnum("", "info", "warning", "error"), "q": preferenceText(120), "limit": preferenceEnum("100", "200", "500", "1000", "2000"), "automatic": preferenceBool},
	"connections":    {"agent_id": preferenceAgent, "date": preferenceCalendar("2006-01-02", false), "time_mode": preferenceEnum("today", "month", "absolute"), "period": preferenceEnum("day", "month"), "client_ip": preferenceIP, "country_code": preferenceCountry, "engine": enginePreference(), "include_non_public": preferenceBool},
	"client-access":  {"search": preferenceText(200), "agent": preferenceAgent, "format": preferenceEnum("url", "mihomo", "sing-box", "xray"), "group_by": preferenceEnum("flat", "node", "protocol")},
	"substore":       {"search": preferenceText(200), "agent": preferenceAgent, "target": preferenceTarget},
	"api":            {"tab": preferenceEnum("keys", "docs"), "status": preferenceEnum("", "active", "revoked"), "api-filter": preferenceText(200), "api-group": preferenceEnum("", "配置", "节点与共享", "任务与部署", "证书", "流量与日志", "客户端与订阅", "设置与用户", "认证与接入")},
	"access-control": {"agent": preferenceAgent, "search": preferenceText(200), "scope": preferenceEnum("all", "limited", "source")},
	"ip-quality": {
		"family": preferenceEnum("all", "4", "6"), "agent": preferenceAgent, "date": preferenceDate, "mask_ip": preferenceBool,
		"check_family": preferenceEnum("0", "4", "6"), "all_ips": preferenceBool, "language": preferenceEnum("cn", "en"),
		"timeout_seconds": preferenceEnum("30", "60", "120", "180", "300", "600"),
	},
	"tcp":            {"agent": preferenceAgent, "expanded": preferenceAgent, "algorithm": preferenceText(64), "status": preferenceEnum("", "bbr", "managed", "attention", "offline"), "search": preferenceText(200)},
	"archive-config": {"search": preferenceText(200), "agent": preferenceAgent, "engine": enginePreference()},
	"network-tools":  diagnosticPreferenceRules(),
	"live-config":    {"agent": preferenceAgent, "engine": enginePreference(), "view": preferenceEnum("objects", "source")},
}

// UIPreferenceSchema is generated from the same field definitions used for
// validation, so the published contract cannot silently accept extra fields.
func UIPreferenceSchema() map[string]any {
	pages := map[string]any{}
	for page, fields := range uiPreferenceRules {
		properties := map[string]any{}
		for key, rule := range fields {
			properties[key] = rule.schema
		}
		pages[page] = map[string]any{"type": "object", "properties": properties, "additionalProperties": false, "minProperties": 1, "maxProperties": len(fields)}
	}
	return map[string]any{"type": "object", "properties": pages, "additionalProperties": false, "minProperties": 1, "maxProperties": len(pages)}
}

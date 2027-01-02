package apidoc

import (
	"math"
	"strings"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"

	"github.com/qimaoww/qcontrolhub/internal/store"
)

// These annotations describe validation and protocol semantics that cannot be
// inferred from a Go field type. Route existence and Key access remain derived
// exclusively from registrations and the capability registry.
func (g *generator) annotateField(name string, field object) {
	switch name {
	case "task_retention_days", "ip_quality_retention_days", "tool_record_retention_days":
		field["enum"] = core.PanelSettingOptions()[name]
		field["default"] = 0
		field["description"] = "当前账号独立保留天数，0 永久保留。IP 质量与工具记录设置省略或 null 时保持原值。"
	case "agent_metrics_interval_seconds":
		field["enum"] = core.PanelSettingOptions()[name]
		field["description"] = "节点指标上报间隔（秒）；只影响当前账号所属的节点。不支持 2 或 3 秒的旧版 Agent 使用 5 秒，不改变保存值。"
	case "fallback_tags":
		field["type"] = []string{"array", "null"}
		field["uniqueItems"] = true
		field["description"] = "绑定入站时按优先级传备用出口标签，不含主出口。Mihomo 支持多个，内置 DIRECT 可作为主出口或备用出口。Xray 需配置 observatory 或 burstObservatory，最多一个备用出口。绑定时省略、null 或空数组均仅保留主出口。"
	case "wireguard_additional_clients":
		field["description"] = "首个客户端使用既有 wireguard_client_* 字段。此列表保存额外设备，每个公钥及隧道地址须唯一。修改多客户端入站时传完整列表，空数组移除全部额外设备。"
	case "add_wireguard_client":
		field["description"] = "传入当前 WireGuard input，在草稿中追加一个独立客户端，保留监听参数和已有密钥。"
	case "listen_mode":
		field["enum"] = []string{"", "wildcard", "agent", "agent_ipv4", "agent_ipv6"}
		field["default"] = ""
		field["description"] = "入站监听地址模式。省略、空值或 wildcard 默认使用协议全监听（0.0.0.0 或 ::；托管反代固定 127.0.0.1）；agent、agent_ipv4、agent_ipv6 直接复用读取到的节点可绑定 IP（需要 metrics.read 权限，且不支持托管反代或 sing-box WireGuard）。修改现有入站传 input 且省略 listen_mode 时保留原 listen。"
	case "listen_addresses":
		field["description"] = "从节点读取并去重后的可绑定监听地址列表（优先本机网卡地址，NAT 场景保留 local address 并在 public_address 标注对应公网出口）；缺少 metrics.read 权限时不返回主机指标地址。"
	case "tls_mode":
		field["enum"] = []string{"", "native", "nginx", "caddy", "external"}
		field["description"] = "空或 native 使用原生配置。Xray/Mihomo 独立 VLESS XHTTP TLS 支持 native、nginx、caddy。sing-box TLS WebSocket/HTTPUpgrade 支持托管或 external，HTTP/H2 托管仅 Caddy。托管后端绑定 127.0.0.1，不支持 REALITY；external 自行管理证书。面板证书按引用授权。"
	case "proxy_ingresses":
		field["description"] = "按 Nginx/Caddy 类型共享反代，每种类型一项，使用 scope=type 且不填写 port。省略/null 保留，空数组撤销；旧 mode+port 请求按类型归并。代次及升级兼容凭据由服务端生成，客户端值不授予执行权限。新增授权要求 shared-proxy-ingress-v2 Agent。"
	case "page_size":
		field["enum"] = []int{30, 50, 100, 200}
		field["default"] = 30
	case "expires_at":
		field["description"] = "RFC3339 或 null；null/省略表示不过期。更新按完整设置替换。"
	case "ip_allowlist":
		field["maxItems"] = 100
		field["description"] = "IP 或 CIDR 数组；空数组/省略为不限制，按可信代理后的来源校验。"
	case "expected_version", "expected_config_version", "revision", "version":
		field["minimum"] = 1
	case "expected_instance_id":
		field["description"] = "必须提供实际目标实例；配置任务主实例用空字符串，共享实例用实际 shr_… ID；不自动选择。"
	case "permissions":
		field["description"] = "显式业务权限数组。Key 至少一项；创建/更新不得超过调用者当前可授予权限。"
	case "content":
		field["description"] = "完整配置。Key 编辑时省略/null保留；字符串替换，空字符串仍需通过内核校验。原位脱敏占位符只能保留原值；须带当前并发标识。"
	case "owner_id", "creator_id", "role":
		field["description"] = "身份与资源归属由服务端决定；API Key 不得修改账户身份或指定其他所有者。"
	case "secrets":
		field["description"] = "读取省略。更新时省略未修改键以保留；空字符串明确清空；禁止回传脱敏占位符。"
	case "prefer_cached":
		field["default"] = false
		field["description"] = "仅 read-config/read-managed-config 可用；允许复用最近验证快照，部署前核对不要使用。"
	case "agent_up_to_date":
		field["description"] = "上报版本与面板实际提供的 Agent 安装包版本是否一致。无主机管理权限或任一版本未知时省略。"
	case "skip_if_current":
		field["type"] = []string{"boolean", "null"}
		field["default"] = false
		field["description"] = "仅 upgrade-agent 可设为 true。按创建任务时的上报版本检查；与面板安装包版本一致时返回 204，不创建任务。版本未知时不跳过。省略、null 或 false 保留手动更新行为。"
	case "install_if_missing":
		field["default"] = false
		field["description"] = "仅配置专用任务入口允许；须指定当前配置和目标实例，并满足安装权限。"
	}
}

func (g *generator) annotateModel(name string, schema object) {
	fields, ok := schema["properties"].(object)
	if !ok {
		return
	}
	states := []string{"succeeded", "failed", "rolled_back", "recovery_incomplete"}
	switch name {
	case "core.IPQualityOptions":
		fields["family"] = object{"enum": []any{0, 4, 6, nil}, "default": 0, "description": "省略、null 或 0 为自动双栈，4 或 6 为单一地址族。"}
		fields["all_ips"] = object{"type": []string{"boolean", "null"}, "default": false, "description": "仅 true 逐一检测执行时 Agent 已验证的所选族公网出口；无可用出口则失败。"}
		fields["language"] = object{"enum": []any{"", "cn", "en", nil}, "default": "cn", "description": "报告语言；空、null 或省略为中文。"}
		fields["timeout_seconds"] = object{"anyOf": []object{{"enum": []any{0, nil}}, {"type": "integer", "minimum": 30, "maximum": 600}}, "description": "单次执行上限（秒），省略、null 或 0 为 600；整批共享 600 秒总预算。"}
	case "core.IPQualityArchiveInfo":
		fields["index"] = object{"type": "integer", "minimum": 0, "maximum": core.MaxIPQualityFamilyReports - 1, "default": 0, "description": "同族序号，省略为第一份。"}
	case "core.IPQualityFailure":
		fields["reason"] = object{"type": "string", "enum": []string{"failed", "timeout", "mismatch", "size"}}
	case "core.IPQualityResult":
		delete(fields, "reports_text")
	case "core.APIKey", "core.APIKeyInput":
		fields["mode"].(object)["default"] = "read_only"
		fields["mode"].(object)["description"] = "省略为 read_only；读写模式不自动增加业务权限。"
	case "core.DashboardProbeRouteTraceRequest":
		fields["hop_index"] = object{"type": "integer", "minimum": 0, "maximum": core.DashboardProbeMaxHops - 2, "default": 0}
		fields["direction"] = object{"type": "string", "enum": []string{"", "forward", "reverse"}, "default": "forward"}
		fields["mode"] = object{"type": "string", "enum": []string{"", "mtr", "traceroute"}, "default": "mtr"}
		fields["protocol"] = object{"type": "string", "enum": []string{"", "icmp", "tcp"}, "description": "省略或为空时沿用监测组协议。"}
		fields["provider"] = object{"type": "string", "enum": []string{"", "NextTrace-API", "IP.SB", "IPInfo", "IPInsight", "IPAPI.com", "IPInfoLocal", "ipdb.one", "chunzhen", "DN42", "disable-geoip"}, "description": "省略或为空时按源节点能力选择。"}
		fields["port"] = object{"type": "integer", "minimum": 0, "maximum": 65535, "description": "TCP 目标端口；0 或省略时依次使用目标节点、监测组或系统默认端口。"}
		fields["count"] = object{"type": "integer", "minimum": 0, "maximum": 100, "description": "MTR 为 1 至 100 轮，单次 Traceroute 为 1 至 5 次。0 或省略时分别默认 30 轮和 3 次。"}
		fields["request_id"] = object{"type": "string", "maxLength": 80, "description": "最多 80 字节，不能含换行或 NUL；空值由服务端生成。"}
	case "core.DashboardProbeRouteSnapshot":
		fields["mode"] = object{"type": "string", "enum": []string{"mtr", "traceroute"}}
		fields["target_loss_percent"].(object)["description"] = "仅 reached 为 true 时表示终点丢包率。"
	case "core.Task":
		fields["engine"] = object{"anyOf": []any{g.named("core.Engine"), object{"const": ""}}, "description": "主机级操作返回空字符串。"}
	case "core.Certificate":
		fields["version"].(object)["minimum"] = 0
	case "store.TaskBatchItem":
		schema["required"] = []string{"batch_id", "agent_id", "instance_id", "action", "status"}
		fields["batch_id"] = object{"type": "string", "pattern": "^[0-9a-f]{32}$"}
		fields["status"] = object{"type": "string", "enum": []string{"pending", "running", "succeeded", "failed", "canceled", "skipped", "unknown"}}
		fields["applied"] = object{"type": "boolean", "description": "仅成功部署返回，表示当前实例仍有相同归属、配置和版本的已确认部署。校验不是部署；不证明业务可达。"}
	case "store.CertificateOperation":
		schema["required"] = []string{"operation_id", "certificate_id", "status"}
		fields["operation_id"] = object{"type": "string", "pattern": "^[0-9a-f]{32}$"}
		fields["status"] = object{"type": "string", "enum": []string{"queued", "running", "retrying", "waiting_dns", "validating", "canceling", "succeeded", "failed", "canceled", "issued", "unknown"}}
	case "serverconfig.ListenAddressCandidate":
		schema["required"] = []string{"address", "family", "source"}
		fields["family"] = object{"type": "string", "enum": []string{"ipv4", "ipv6"}}
		fields["source"] = object{"type": "string", "enum": []string{"interface", "probe", "manual"}}
		fields["interface"].(object)["description"] = "来源为本机网卡时的接口名称。"
		fields["public_address"].(object)["description"] = "该监听地址对应的已核实公网出口地址（NAT 节点与本机监听 IP 不同时用于参考及自动推导客户端接入地址）。"
	case "serverconfig.ForwardTarget":
		schema["required"] = []string{"agent_id", "config_id", "engine", "tag", "protocol", "port"}
		fields["instance_id"].(object)["description"] = "主实例为空或省略，共享实例须与目标的实际分配 ID 一致。"
		fields["port"] = object{"type": "integer", "minimum": 1, "maximum": 65535, "description": "入站监听端口，可能不同于实际接入端口。"}
	case "api.forwardNode":
		schema["required"] = []string{"agent_id", "engine", "tag", "listen", "port"}
		fields["instance_id"].(object)["description"] = "主实例为空、null 或省略；共享实例须提供分配 ID。"
		fields["expected_version"].(object)["description"] = "来自 /port-forward-instances。无配置为 0；省略或 null 按 0 校验。"
		fields["port"] = object{"type": "integer", "minimum": 1, "maximum": 65535}
	case "api.forwardDraft":
		schema["required"] = []string{"nodes", "network", "target_address", "target_port"}
		fields["nodes"].(object)["minItems"] = 1
		fields["network"] = object{"type": "string", "enum": []string{"tcp", "udp", "tcp,udp"}}
		fields["target_port"] = object{"type": "integer", "minimum": 1, "maximum": 65535}
		fields["target"].(object)["description"] = "原样使用 /port-forward-targets 的 target，地址、端口使用该行外层 address、port。省略或 null 为手动目标。"
	case "api.forwardSubmission":
		schema["required"] = []string{"draft", "operation_id", "plan_id"}
		fields["operation_id"] = object{"type": "string", "pattern": "^fwd_[0-9a-f]{16}$"}
		fields["plan_id"] = object{"type": "string", "pattern": "^[0-9a-f]{64}$"}
	case "store.ForwardStep":
		fields["status"] = object{"type": "string", "enum": []string{"pending", "running", "succeeded", "failed", "canceled"}}
		fields["blocked"].(object)["description"] = "pending 且 blocked 时尚待下游生效。下游失败后未执行的上游任务为 canceled。"
	case "store.ForwardOption":
		fields["network"] = object{"type": "string", "enum": []string{"tcp", "udp", "tcp,udp"}}
		fields["port"] = object{"type": "integer", "minimum": 1, "maximum": 65535, "description": "下一跳接入端口，含客户端或 TLS 公网端口覆盖。"}
	case "api.sessionInfo":
		fields["expires_at"].(object)["description"] = "浏览器会话到期时间（RFC3339）。"
		fields["permissions"].(object)["description"] = "登录账号当前有效的业务权限。"
		fields["permissions"].(object)["type"] = []string{"array", "null"}
		fields["time_zone"].(object)["description"] = "当前登录账号的面板显示时区；browser 表示跟随浏览器。"
		fields["time_display"].(object)["description"] = "当前登录账号的面板时间显示模式；absolute-relative 同时显示相对时间。"
	case "core.DiagnosticSession":
		delete(fields, "bind_addresses")
		fields["topology_probe"].(object)["description"] = "是否来自网络拓扑监测组；手动工具测量为 false。"
		fields["independent_topology_ping"].(object)["description"] = "此轮拓扑 Ping 使用独立于工具测量和部署任务的执行队列；只有实际执行节点均支持时启用。"
		fields["reserved_agents"].(object)["description"] = "拓扑测量实际需要执行未复用跳段的节点标识。"
	case "core.DiagnosticEndpoint":
		fields["use_node_ip"].(object)["description"] = "托管端点使用 Agent 探测到的公网 IP。工具测量须提供当前诊断节点 node_ips 中的 address，变更后需刷新；拓扑优先保留所选 IP，失效时跟随同族探测结果。省略或 false 固定地址。自定义 IP 目标不可启用。"
		fields["next_address"].(object)["description"] = "仅拓扑 nodes 中间节点：连接下一节点使用的本端 IP。省略时沿用 address 和 use_node_ip。每段两端地址族须一致，前后两段可不同。"
		fields["next_use_node_ip"].(object)["description"] = "仅指定 next_address 时有效：优先使用所选 IP，失效时跟随 Agent 探测的同族公网地址，否则固定使用 next_address。"
	case "core.DashboardProbeNodeStatus":
		fields["next_address_error"].(object)["description"] = "从当前节点到下一节点的选址错误；不影响其他段的地址解析。"
		fields["next_address"].(object)["description"] = "中继连接下一节点的实际地址；两侧共用同一地址时可省略。"
	case "core.DiagnosticNode":
		fields["node_ips"].(object)["description"] = "Agent 探测到的公网 IP，同族可有多个，默认出口在前；无结果时不回退到网卡、手动地址或连接来源。"
	case "core.Agent":
		fields["node_ips"].(object)["description"] = "节点设置解析出的当前公网 IP，同族可有多个，默认出口在前；未获得对应地址时不返回该地址族。"
	case "core.DashboardProbeDirectionMetrics":
		fields["loss_percent"].(object)["description"] = "有效测量的丢包百分比。outcome 为 inconclusive 时未测得丢包率，请勿使用该值。"
	case "core.DashboardProbeHistoryDirectionStats":
		fields["sample_count"].(object)["description"] = "该方向有有效测量的次数。不计入取消、未下发或未取得有效测量的探测。"
	case "api.apiKeyAuthorization":
		fields["mode"] = g.named("core.APIKeyMode")
		fields["expires_at"].(object)["description"] = "凭据的到期时间，null 表示无到期时间。"
		fields["permissions"] = object{"type": "array", "items": g.named("core.Permission"), "description": "当前有效权限。"}
		fields["ip_allowlist"] = object{"type": []string{"array", "null"}, "items": object{"type": "string"}}
		fields["endpoints"].(object)["description"] = "满足此 Key 模式与权限的 METHOD /path 模板。访问具体资源时仍验证归属。"
		schema["required"] = []string{"id", "name", "mode", "prefix", "permissions", "ip_allowlist", "expires_at", "workspace_id", "user_id", "source_ip", "endpoints"}
	case "store.TLSFrontendPreview":
		fields["status"].(object)["enum"] = []string{"blocked", "runtime_evidence_required"}
		fields["target_mode"].(object)["enum"] = []string{"nginx", "caddy"}
		fields["plan_id"].(object)["pattern"] = "^[0-9a-f]{64}$"
	case "store.TLSPortSummary":
		fields["state"].(object)["enum"] = []string{"unconfirmed", "partial", "visible_in_use", "observed_free"}
	case "store.TLSMigrationOperation":
		fields["state"].(object)["enum"] = append(states, "pending", "running", "verifying", "rolling_back", "canceled", "unchanged")
		schema["required"] = []string{"state", "plan"}
	case "store.TLSMigrationReceipt":
		fields["state"].(object)["enum"] = states
		fields["step"].(object)["enum"] = []string{"preflight", "handoff", "verify", "restore", "complete"}
		schema["required"] = []string{"state", "step", "paths"}
	case "store.TLSPathResult":
		for _, field := range []string{"candidate", "recovery"} {
			fields[field] = object{"type": "string", "enum": []string{"unknown", "failed", "succeeded"}}
		}
		schema["required"] = []string{"candidate", "recovery", "config_id", "instance_id", "engine", "tag", "path"}
	}
	if name != "core.ProxyIngress" {
		return
	}
	fields["mode"] = object{"type": "string", "enum": []string{"nginx", "caddy"}, "description": "共享的反代类型；同一共享关系每种类型至多一项。"}
	fields["scope"] = object{"type": "string", "enum": []string{"type"}, "description": "类型授权，不分配监听端口；mode-only 请求也按此语义保存。"}
	fields["port"] = object{"type": "integer", "minimum": 1, "maximum": 65535, "description": "仅兼容旧请求或旧 Agent 策略；新共享响应省略。scope=type 时不得填写，不接受 0 或保留端口。"}
	fields["generation"].(object)["readOnly"] = true
	fields["legacy"].(object)["readOnly"] = true
	fields["legacy"].(object)["description"] = "服务端生成的精确旧租约，仅发送给 Agent；共享详情不返回，客户端提交不生效。"
	schema["required"] = []string{"mode"}
}
func (g *generator) resolve(s object) object {
	if ref, ok := s["$ref"].(string); ok {
		if value, ok := g.schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(object); ok {
			return value
		}
	}
	return s
}
func (g *generator) annotate(op object, handler, method, path string) {
	if op["x-authentication"] == "public" {
		op["x-resource-scope"] = "公开服务状态或独立的身份接入流程；不赋予业务资源访问权。"
	}
	if op["x-authentication"] == "agent_signature" {
		op["x-resource-scope"] = "仅签名认证的实际 Agent 身份及其受理任务；API Key 不得冒充。"
	}
	switch path {
	case "/api/v1/api-key":
		op["x-authentication"] = "api_key"
		op["security"] = []any{object{"apiKey": []string{}}}
		op["x-resource-scope"] = "仅返回当前请求使用的 API Key 及创建者的有效授权。"
	case "/api/v1/settings/branding":
		if method == "put" {
			op["operationId"] = "updateSiteBranding_api_v1_settings_branding"
		}
	case "/api/v1/settings/web-access":
		op["x-resource-scope"] = "全站生效，仅站点管理员或其具备 settings.manage 的读写 Key 可管理。"
		op["summary"] = "查询面板 IP 访问限制"
		op["description"] = "默认关闭。开启后，面板页面、登录和管理 API 仅接受未撤销节点最近一次已认证连接的来源 IP（含离线节点），仍需正常鉴权。节点安装、注册、连接和健康检查不受影响。"
		if method == "put" {
			op["summary"] = "设置面板 IP 访问限制"
			op["description"] = "最多 1024 字节。两个字段必填且不能为 null；true 开启、false 关闭。开启时请求来源须匹配已有节点，否则返回 400。使用 GET 读取的 revision，重复提交旧值返回 409；超时或冲突后重新查询。成功立即生效。"
			op["requestBody"] = object{"required": true, "content": object{"application/json": object{"schema": g.named("store.WebAccess")}}}
		}
	case "/api/v1/preferences/ui":
		op["summary"] = "查询界面偏好"
		if method == "patch" {
			op["summary"] = "更新界面偏好"
		}
		op["description"] = "当前认证账号的界面偏好；不接受账号参数。只保存当前值，无历史。PATCH 按页面及字段合并，须提供读取的 revision（首次为 0），冲突返回 409 后重新读取并合并当前修改。资源 ID 仅作选择提示，使用时仍须重新鉴权；实时配置仅允许 agent。请求上限 16384 字节。"
		if method == "patch" {
			op["requestBody"] = object{"required": true, "content": object{"application/json": object{"schema": object{"type": "object", "additionalProperties": false, "required": []string{"values", "revision"}, "properties": object{"revision": object{"type": "integer", "minimum": 0}, "values": store.UIPreferenceSchema()}}}}}
		}
	case "/api/v1/auth/session", "/api/v1/auth/logout":
		op["x-authentication"] = "session"
		op["security"] = []any{object{"session": []string{}}}
	case "/agent/v1/enroll":
		op["description"] = "首次注册使用单独的 enrollment_token 与 Ed25519 公钥；API Key 不能替代注册凭据。"
	case "/api/v1/agent-installer", "/api/v1/agent-binary":
		op["description"] = "安装或下载凭据使用独立的注册令牌/下载授权流程；普通 API Key 无权生成。"
	}
	if method == "get" {
		delete(op, "requestBody")
	}
	if handler == "updateConfig" || handler == "putAgentConfig" {
		op["requestBody"] = object{"required": true, "content": object{"application/json": object{"schema": g.named("core.Config")}}}
	}
	if body, ok := op["requestBody"].(object); ok {
		media := body["content"].(object)["application/json"].(object)
		schema := g.resolve(media["schema"].(object))
		copySchema := object{}
		for k, v := range schema {
			copySchema[k] = v
		}
		media["schema"] = copySchema
		if handler == "updateConfig" || handler == "putAgentConfig" {
			properties := object{}
			for key, value := range copySchema["properties"].(object) {
				properties[key] = value
			}
			properties["content"] = object{"type": []string{"string", "null"}, "description": "省略/null 保留已有配置；字符串替换，原位占位符保留敏感值。"}
			if handler == "putAgentConfig" {
				properties["version"] = object{"type": "integer", "minimum": 0, "description": "已有配置的当前并发标识；首次保存为 0，并须提供完整 content。"}
			}
			copySchema["properties"] = properties
		}
		var required []string
		const exampleID = "0123456789abcdef0123456789abcdef"
		switch handler {
		case "createTask", "createConfigExecutionTask":
			copySchema["properties"].(object)["batch_id"] = object{"type": []string{"string", "null"}, "pattern": "^([0-9a-f]{32}|)$", "description": "可选，查询或重放已受理回执需 tasks.read；省略、空串、null 保留原行为。预存 32 位小写十六进制随机值，独立节点共用；同账号、原 Key、同批每节点一项，已受理或跳过的相同输入复用，变更返回 409。断线先 GET /task-batches/{id}，缺失不是失败，禁止盲重发。"}
		case "createCertificate", "renewCertificate":
			copySchema["properties"].(object)["operation_id"] = object{"type": []string{"string", "null"}, "pattern": "^([0-9a-f]{32}|)$", "description": "预存随机操作 ID；空串、null、缺省保留原行为。创建和续期共用同账号、原 Key 的标识空间；同输入复用，冲突 409。"}
		}
		switch handler {
		case "patchUIPreferences":
			media["example"] = object{
				"revision": 0,
				"values": object{"topology": object{
					"sort_by":     "manual",
					"group_order": []string{"dpb_0000000000000002", "dpb_0000000000000001"},
				}},
			}
		case "createIPQualityCheck", "putIPQualitySchedule":
			required = []string{"agent_id"}
			example := object{"agent_id": "agt_0000000000000001", "options": object{"all_ips": true, "family": 4, "language": "cn", "timeout_seconds": 120}}
			if handler == "putIPQualitySchedule" {
				required = []string{"enabled"}
				delete(example, "agent_id")
				example["enabled"] = true
				copySchema["properties"].(object)["enabled"] = object{"type": "boolean"}
			}
			copySchema["properties"].(object)["options"] = object{"anyOf": []object{g.named("core.IPQualityOptions"), {"type": "null"}}}
			media["example"] = example
		case "putWebAccess":
			required = []string{"node_ip_only", "revision"}
			copySchema["additionalProperties"] = false
			media["example"] = store.WebAccess{NodeIPOnly: true, Revision: 1}
		case "previewForwardChain", "submitForwardChain":
			draft := object{"nodes": []object{
				{"agent_id": "agt_0000000000000001", "engine": "xray", "instance_id": "", "expected_version": 0, "tag": "entry", "listen": "0.0.0.0", "port": 21001},
				{"agent_id": "agt_0000000000000002", "engine": "sing-box", "instance_id": "", "expected_version": 1, "tag": "relay", "listen": "0.0.0.0", "port": 24443},
			}, "network": "tcp", "target_address": "destination.example.test", "target_port": 443}
			media["example"] = draft
			required = []string{"nodes", "network", "target_address", "target_port"}
			if handler == "submitForwardChain" {
				media["example"] = object{"draft": draft, "operation_id": "fwd_0123456789abcdef", "plan_id": strings.Repeat("a", 64)}
				required = []string{"draft", "operation_id", "plan_id"}
			}
		case "retryForwardChain":
			media["example"] = object{"failed_task_id": "tsk_0123456789abcdef"}
			required = []string{"failed_task_id"}
		case "submitTLSMigration", "previewTLSFrontend":
			fields := copySchema["properties"].(object)
			fields["target_mode"] = object{"type": "string", "enum": []string{"nginx", "caddy"}}
			fields["expected_instance_id"] = object{"type": "string", "description": "必填，主实例为空字符串，共享实例为实际 shr_ ID。省略和 null 均拒绝。"}
			media["example"] = object{"expected_version": 1, "expected_instance_id": "", "target_mode": "caddy"}
			required = []string{"target_mode", "expected_version", "expected_instance_id"}
			if handler == "submitTLSMigration" {
				required = append(required, "plan_id", "task_id")
				fields["plan_id"] = object{"type": "string", "pattern": "^[0-9a-f]{64}$", "description": "预览返回的计划标识。"}
				fields["task_id"] = object{"type": "string", "pattern": "^tsk_[0-9a-f]{16}$", "description": "调用方预先保存的操作 ID，用于断线查询与重复提交核对。"}
				media["example"].(object)["plan_id"] = strings.Repeat("0", 64)
				media["example"].(object)["task_id"] = "tsk_0123456789abcdef"
			}
		case "saveManagedOutbound":
			fields := copySchema["properties"].(object)
			fields["operation"] = object{"type": "string", "enum": []string{"add", "bind", "modify", "delete"}}
			fields["version"] = object{"type": "integer", "minimum": 0}
			media["example"] = object{"operation": "bind", "version": 1, "intent": "validate", "expected_instance_id": "", "inbound_tag": "http-in", "inbound_port": 8080, "tag": "DIRECT", "fallback_tags": []string{"hk-socks", "jp-vless"}}
		case "saveServerInbound":
			fields := copySchema["properties"].(object)
			fields["operation"] = object{"type": "string", "enum": []string{"add", "modify", "delete"}}
			fields["intent"] = object{"type": "string", "enum": []string{"validate", "deploy"}, "description": "两种操作均保存配置、创建版本和任务。validate 校验候选，deploy 校验并尝试部署。"}
			fields["expected_version"] = object{"type": "integer", "minimum": 0, "description": "必填，省略、null 或负数返回 400；首次创建为 0，兼容旧客户端省略时按 0 校验。null 或负数返回 400。已有配置中新增、修改或删除均提交当前保存版本，过期返回 409。"}
			fields["expected_instance_id"] = object{"type": []string{"string", "null"}, "description": "空字符串校验主实例，shr_ ID 校验共享实例。旧接口省略或 null 时按授权隐式选择。显式 ID 不匹配返回 409。"}
			fields["original_tag"].(object)["description"] = "modify 和 delete 提供当前唯一的目标标识；add 省略或为空。"
			fields["fragment"].(object)["description"] = "仅 modify 允许。原生片段替换，要求 original_tag，不与预设 input 同时提交。"
			fields["input"].(object)["description"] = "add 或结构化 modify 使用完整预设输入。port-forward 手填时省略 forward_target 或设为 null；选择已有入站时需 agent-config.read，原样传入 /port-forward-targets 的 target 及对应 address、port 作为 target_address、target_port。network 为 tcp、udp 或 tcp,udp，须与链路兼容。目标变化或不可用返回 409；循环或网络不兼容返回 400。"
			media["example"] = object{"operation": "delete", "expected_instance_id": "", "expected_version": 1, "original_tag": "retired-listener", "intent": "validate"}
			required = []string{"operation", "intent"}
		case "putPageSize":
			copySchema["properties"].(object)["revision"] = object{"type": "integer", "minimum": 0}
			required = []string{"page_size", "revision"}
		case "createAPIKey":
			required = []string{"name", "permissions"}
		case "updateAPIKey":
			required = []string{"name", "permissions", "revision"}
		case "createConfig":
			required = []string{"name", "engine", "content"}
		case "updateConfig":
			required = []string{"name", "engine", "version"}
		case "putAgentConfig":
			required = []string{"version"}
		case "createTask":
			required = []string{"agent_id", "action"}
			copySchema["properties"].(object)["engine"] = object{
				"anyOf":       []any{g.named("core.Engine"), object{"const": ""}},
				"description": "内核任务必填；主机级任务（如 upgrade-agent）省略或传空字符串。",
			}
			copySchema["properties"].(object)["expected_instance_id"] = object{"type": []string{"string", "null"}, "description": "批量内核操作必填：主实例空字符串，共享实例实际 shr_ ID。旧请求省略或 null 沿用授权实例。"}
			media["example"] = object{"agent_id": "agt_0000000000000001", "action": "upgrade-agent", "skip_if_current": true, "batch_id": exampleID}
		case "createConfigExecutionTask":
			required = []string{"agent_id", "action", "expected_config_version", "expected_instance_id"}
			fields := copySchema["properties"].(object)
			fields["action"] = object{"type": "string", "enum": []string{"validate", "deploy"}}
			fields["expected_instance_id"] = object{"type": "string", "description": "必填，主实例为空字符串，共享实例为实际 shr_ ID。省略和 null 均拒绝。"}
			fields["expected_config_version"] = object{"type": "integer", "minimum": 1, "maximum": math.MaxInt32, "description": "使用读取的配置版本；新提交须与当前保存版本一致。"}
			media["example"] = object{"agent_id": "agt_0000000000000001", "action": "validate", "expected_config_version": 1, "expected_instance_id": "", "batch_id": exampleID}
		case "restoreConfigRevision":
			required = []string{"expected_version"}
		case "editRetryTask":
			required = []string{"content", "expected_version"}
		case "putSettings":
			required = []string{"revision"}
			media["example"] = core.DefaultPanelSettings()
		case "pruneMeasurements", "putNotifications":
			required = []string{"revision"}
		case "createUser":
			required = []string{"username", "password", "role"}
		case "createCertificate":
			required = []string{"name", "source"}
			fields := copySchema["properties"].(object)
			fields["source"] = object{"type": "string", "enum": []string{"acme", "self-signed", "import"}, "description": "自签与 ACME 需 domains、key_type；ACME 需 account_id、method，dns-api 需 dns_account_id，http-01 需 agent_id。导入需 certificate 和 private_key。"}
			fields["days"] = object{"type": "integer", "description": "仅自签时必填，1 至 825 天。"}
			media["example"] = object{"name": "example", "source": "self-signed", "domains": []string{"edge.example.test"}, "days": 90, "key_type": "ecdsa256", "operation_id": exampleID}
		case "renewCertificate":
			body["required"] = false
			media["example"] = object{"operation_id": exampleID}
		case "testNotification":
			required = []string{"channel_id", "revision", "event"}
		case "previewNotification":
			required = []string{"event", "template"}
		case "importAgentConfig":
			required = []string{"snapshot_task_id", "name"}
		case "putAgentClientAddress":
			fields := copySchema["properties"].(object)
			fields["ip_source"] = object{"enum": []any{"auto", "interface", "probe", nil}, "description": "节点级取址方式，不能与 profile 或非空 address 同传。null 或省略不单独更改来源；显式 address 保留原手动/自动行为。"}
			fields["ip_interface"] = object{"type": "string", "maxLength": 64, "description": "仅 ip_source=interface 时必填；使用 Agent 上报的网卡名称。"}
			media["example"] = object{"ip_source": "interface", "ip_interface": "eth0"}
		case "createDiagnostic":
			media["example"] = object{
				"request_id": "ping-001",
				"node1":      object{"agent_id": "agt_0000000000000001", "address": "192.0.2.1", "use_node_ip": true},
				"node2":      object{"agent_id": "agt_0000000000000002", "address": "192.0.2.2", "use_node_ip": true},
				"parameters": object{"tool": "ping", "protocol": "icmp", "provider": "disable-geoip",
					"count": 5, "interval_ms": 200, "timeout_ms": 1000, "max_hops": 30, "size": 56,
					"port": 5201, "duration": 5, "streams": 1, "bandwidth": 0},
			}
		case "startDashboardProbeRouteTrace":
			media["example"] = object{"request_id": "route-001", "hop_index": 0, "direction": "forward", "mode": "mtr", "protocol": "icmp", "count": 5, "provider": "disable-geoip"}
		case "createDashboardProbePair", "updateDashboardProbePair":
			fields := copySchema["properties"].(object)
			fields["group_name"] = object{"type": "string", "maxLength": 40, "description": "监测分组名称；省略或留空时（且未显式关闭 group_name_auto）默认按所选节点名称与方向自动生成并持续跟随节点改名，超过 40 字符自动压缩、同账号重名自动追加序号后缀。传入非空值时固定为自定义名称。"}
			fields["group_name_auto"] = object{"type": "boolean", "description": "是否默认跟随节点名称。true 时必须省略或留空 group_name；false 时必须提供非空自定义 group_name；省略时由 group_name 是否为空自动判定。"}
			example := object{
				"group_name": "双栈中继", "bidirectional": true, "auto_interval_seconds": 60,
				"nodes": []any{
					object{"agent_id": "agt_0000000000000001", "address": "192.0.2.1", "use_node_ip": true},
					object{"agent_id": "agt_0000000000000002", "address": "192.0.2.2", "use_node_ip": true,
						"next_address": "2001:db8::2", "next_use_node_ip": true},
					object{"agent_id": "agt_0000000000000003", "address": "2001:db8::3", "use_node_ip": true},
				},
			}
			if handler == "updateDashboardProbePair" {
				required = []string{"revision"}
				example["revision"] = 1
			}
			media["example"] = example
		}
		if len(required) > 0 {
			copySchema["required"] = required
		}
	}
	switch handler {
	case "createIPQualityCheck":
		op["description"] = "最多 4096 字节。options 省略、null 或 {} 使用默认出口。非默认参数要求 ip-quality-options-v1。相同身份和参数复用活动任务；参数或身份冲突返回 409。超时先按节点查询检测记录并核对 task_id。受理不代表完成。"
	case "putIPQualitySchedule":
		op["description"] = "最多 4096 字节。按节点启停每日检测；options 省略或 null 保留原计划参数，{} 重置。执行时重新解析已验证的出口。非默认参数启用时需 ip-quality-options-v1。"
	case "ipQualityHistory":
		op["description"] = "按账号和节点返回最近任务。succeeded 表示有有效报告；result.failures 非空表示部分出口失败。下载按 task_id、archives.family 和同族 index 定位。last_successful 仅为旧报告。"
	case "getManagedProxies":
		op["summary"] = "读取节点 Nginx/Caddy 状态"
		op["description"] = "读取节点已上报的运行版本、磁盘版本、官方候选、检查时间和影响范围。supported=false 表示需升级 QAgent。读取缓存不会联系上游。"
	case "checkManagedProxy":
		op["summary"] = "检查节点 Nginx/Caddy 官方版本"
		op["description"] = "component 可选 nginx、caddy。创建版本查询任务，仅需节点读取权限。API Key 创建任务须使用读写模式。检查不改变节点服务。"
	case "updateManagedProxy":
		op["summary"] = "更新节点托管 Nginx/Caddy"
		op["description"] = "component 可选 nginx、caddy。更新前读取托管监听和共享实例数量。切换可能短暂断连。通过 GET /tasks/{id} 跟踪任务，再读取节点代理状态核对运行版本。"
	case "getPageSize", "putPageSize":
		op["description"] = "当前认证账号的每页条数；page 为 nodes、traffic 或 tcp。缺失值为 30，允许 30、50、100、200；保存须带当前 revision，首次为 0，并发冲突返回 409。"
		g.resolve(g.named("store.PageSizePreference"))["properties"].(object)["revision"].(object)["minimum"] = 0
	case "putNotifications":
		op["description"] = "省略 secrets 字段保留已存凭据，显式空值清空。保留未读取凭据时，修改认证目标（SMTP 主机/端口/TLS/用户名或 Webhook 地址）须具备 secrets.read；也可显式替换相关凭据。"
	case "importAgentConfig":
		op["description"] = "仅节点所有者可导入本人已完成 read-config 任务的快照；expected_version 为当前配置并发标识（尚无配置为 0）。受理不会保存配置；查询任务实际完成后才新增配置与历史。后台执行保留原始 Key 并复核授权。"
	case "editRetryTask", "taskRetryEditor":
		op["description"] = "另须配置读写权限：节点配置 agent-config.read + agent-config.write；档案 configs.read + configs.write。实际配置由原任务确定，不能替换资源。编辑后重试按新的 Key 授权重新受理。"
	case "runSubStoreSync":
		op["description"] = "向已配置 Sub-Store 同步本人选中客户端接入数据，需要独立敏感读取授权。远程写入不具备数据库回滚能力；响应丢失先查询目标和同步结果。"
	case "updateUser":
		op["description"] = "Key 只能编辑非管理员且非创建者账户的显示名称、收缩权限或停用；保留权限不能超过 Key 当前范围。增加账户权限、重新启用及身份/凭据操作需要会话，以防通过替代账号扩大能力。账户创建、删除、清理也需要会话。"
	case "putAgentSharing", "putUserAgentAccess":
		op["description"] = "Key 转授权仅允许创建者所有的节点，不能借管理员角色转授他人节点；用户授权不能操作管理员或创建者。批量与旧授权逐项复核。"
	case "submitTLSMigration":
		op["summary"] = "迁移已预览的 TLS 公网端口组"
		op["description"] = "提供预览的 plan_id、自选 tsk_ 加 16 位十六进制关联标识，及相同的实例、版本和模式。202 表示已受理。端口交接可能中断长连接和新连接，按节点 tls-migrations/{task} 查询各路径的真实数据往返和恢复结果。仅整组通过才发布新版本。无变化返回 unchanged。"
	case "getTLSPortOccupancy":
		op["summary"] = "查询节点的可见 TLS 路径数与端口占用证据"
		op["description"] = "visible_routes 仅统计当前授权实例。partial 表示存在不可见占用或检查不完整。observed_free 要求 15 秒内完成且未被后续变更失效的节点监听观测。unconfirmed 表示缺少证据。"
	case "getTLSMigration":
		op["summary"] = "查询 TLS 迁移与逐路径恢复结果"
		op["description"] = "result.paths 每行含配置 ID、实例 ID、引擎、入站标识和路径，与 plan.members 同序。succeeded 表示该路径已核实数据往返及后端归属。unknown 表示证据不足。rolled_back 要求原路径全部通过；recovery_incomplete 需要核对 step 和各路径。"
	case "previewTLSFrontend":
		op["summary"] = "预览同一节点公网端口的 TLS 前端变更"
		op["description"] = "按唯一入站定位公网端口。只读返回可见成员的当前及目标模式、保存与部署版本、阻碍和待执行阶段核验项。无保存、签发、安装或服务变更。"
	case "listForwardInstances":
		op["summary"] = "列出可用于端口转发的实例及保存版本"
		op["description"] = "仅返回当前账号可见且内核支持转发的主实例及共享实例。ports 为已保存的监听端口，不代表运行时占用情况；离线或未确认内核已安装的实例不可新增；unavailable 非空时不可写入。省略 view 或为空时返回实例数组；view=editor 同时返回同一授权快照下的 instances 和 targets 数组；重复或未知视图返回 400。"
	case "previewForwardChain":
		op["summary"] = "只读预览整条转发链"
		op["description"] = "按入口至最后一台新中转的顺序提交 nodes，不可重复节点。返回逐台新增转发、只读引用与 plan_id；不写入配置、不创建任务。运行时占用须由部署确认。"
	case "submitForwardChain":
		op["summary"] = "一次保存端口转发链并从下游开始部署"
		op["description"] = "传入原预览 draft 和 plan_id，预先保存唯一 operation_id。逐台复核版本与实例，事务保存并创建部署任务。202 仅表示已受理，断线后按操作 ID 查询；同 ID 同请求返回原操作，内容不同或版本变化返回 409。引用的已有链路不写入。"
	case "getForwardChain":
		op["summary"] = "查询转发链各实例的部署回执"
		op["description"] = "按入口至下游返回各保存版本及部署任务。所有任务 succeeded 才表示整链部署成功。无权查看任一项或回执过期返回 404，不代表未受理。"
	case "retryForwardChain":
		op["summary"] = "从转发链失败节点继续部署"
		op["description"] = "传入最靠近终点的失败或取消任务 failed_task_id。核对引用和保存版本后，仅为失败和未执行节点创建新任务，不重复保存。执行中、任务已更换或版本变化返回 409，重新查询原操作。"
	case "listPortForwardTargets":
		op["summary"] = "列出端口转发可选入站"
		op["description"] = "仅当前工作区已保存且启用、有接入地址和唯一固定端口标识的入站，不代表已经部署。target.instance_id 主实例为空，target.port 为监听端口，外层 port 为实际接入端口。target.protocol 为 port-forward 时可继续转发；每层引用下一跳，不限制层数。保存后地址和端口不会自动跟随变更。验证或部署时重新核对所选链；目标失效返回 409。手填地址仅在同一传输协议下唯一匹配时参与成环检查。"
	case "saveServerInbound":
		op["description"] = "add 创建入站，modify 编辑现有入站，delete 删除入站。validate 和 deploy 均保存配置并受理异步任务。按 task.id 查询 /tasks/{id}，终态与已部署版本需分别核对。"
	case "saveManagedOutbound", "saveConfigField", "savePresetSource":
		op["description"] = "保存当前授权工作区配置，必要时同时受理异步任务；按返回配置和任务 ID 查询结果。snapshot 引用还要求 tasks.read，不能引用他人配置/证书。"
	case "putAgentClientAddress":
		op["description"] = "保存节点级地址来源，或更新独立端口的显示参数。指定网卡/公网探测不回退到其他来源。通过 GET /agents 查询对应节点的 labels 和 node_ips；读取 node_ips 需要指标读取权限。"
	case "listMeasurementRecords":
		op["summary"] = "按日期查询测量记录"
		op["description"] = "仅当前账号仍有权访问的终态工具测量，不含拓扑探测。日期按面板时区，跟随浏览器时传 IANA timezone，默认 UTC。dates 在日期筛选前计数。可传 anchor 指定记录 ID，返回符合当前授权与筛选条件的该记录所在页及实际 page；省略、空值或找不到时按请求的 page 分页。非空页含 start_cursor、end_cursor。before=end_cursor 向旧、after=start_cursor 向新，使用同样筛选；按精确时间、ID 严格排除边界，边界删除后仍有效。游标模式 page 仅回显，不应用偏移。before、after、anchor 三者最多一个非空。每次重新授权，dates 的 membership 标记当日记录集合变化。参数限单值，非法游标、重复、NUL 或无效 UTF-8 返回 400。node 匹配任一参与节点 ID。多跳返回 nodes，各段时延不作为端到端数值；未到达时不返回目标时延。hide_ip=true 脱敏。"
	case "getMeasurementRecord":
		op["summary"] = "按记录 ID 读取完整测量结果"
		op["description"] = "仅当前账号且仍持有各端点及实例授权。hide_ip=true 脱敏，复用参数先读取未脱敏记录。"
	case "pruneMeasurements":
		op["summary"] = "立即清理当前账号已到期的 IP 质量和工具测量记录"
		op["description"] = "按已保存的独立保留天数执行。先 GET /settings 读取 revision；冲突返回 409，成功返回分别删除的条数，不清理任务。"
	case "listDiagnostics":
		op["description"] = "返回有权访问的所有未结束诊断及近 7 天内最新 30 条终态记录，按创建时间、ID 倒序排列。exclude_topology_probes=true 在截取前排除拓扑监测。view=activity 仅返回未结束诊断，results 为空对象。view=summary 保留所有活跃报告；终态记录带 summary_only=true，results 仅含选择记录所需的状态与指标，通过 GET /network-diagnostics/{id} 按需读取完整报告。常规和 summary 视图可用 known_terminal_ids 传入本账号已读取结果的终态 ID，命中时 results 返回空对象，其余记录不变。省略或传空值读取完整结果。撤权或移除的记录不再返回，不得继续展示。重复参数、非法文本或未知视图返回 400。"
	case "getTaskBatch":
		op["summary"] = "查询批次任务回执"
		op["description"] = "按 32 位小写十六进制批次 ID 或 latest-node（最近受理的节点操作批次）读取授权逐项回执；agent_id 可选，空或缺省返回全部，按节点 ID 升序。仅原账号及原 Key 可查，配置项另需 configs.read。仅有已受理和已跳过的记录；空数组不证明没有提交，unknown 保留原任务 ID。current_version 是当前保存版本；仅 applied=true 确认相同部署版本。"
	case "createConfigExecutionTask":
		op["description"] = "按配置档案当前版本和真实实例逐节点校验或部署（请求上限 64 KiB）。Key 部署另需 agent-config.write。多个独立节点可带同一 batch_id 分别提交，单项失败不撤销其他目标；依赖链必须使用转发链入口。409 后重读配置及原批次。成功受理不表示已部署。"
	case "createCertificate", "renewCertificate":
		op["description"] = "创建（上限 400 KiB）或续期（可省略正文，最多 1 KiB）。operation_id 可预存；同 ID 同有效输入不重复签发，重放读取需 certificates.read。断线按原 ID GET /certificate-operations/{id}；404 包括未确认、已删除或不可见，不代表可重新签发。受理不是签发完成。"
	case "getCertificateOperation":
		op["summary"] = "查询签发或续期回执"
		op["description"] = "按预存的 32 位小写十六进制操作 ID 读取原账号、原 Key 的签发或续期回执。ACME 始终关联原 order_id，succeeded/failed/canceled 终止，unknown 未核实；自签与导入为 issued。证书撤销共享不会授予查询申请的权限。"
	case "listTasks":
		op["description"] = "按创建时间、ID 倒序排列。拓扑监测组的定时和手动探测均不属于任务；普通网络诊断仍属于任务。forward_chain=true 的部署必须按原链路继续；仅同一所有者且具有 agent-config.read 时返回 forward_operation_id，先读取链路当前步骤，通用重试与编辑重试返回 409。"
	case "diagnosticNodes":
		op["description"] = "node_ips 仅含 Agent 探测的公网 IP，同族多出口去重后保留，可用于拓扑和工具测量；capabilities.addresses 是 Agent 本地可绑定地址，不是公网探测结果。"
	case "createDiagnostic":
		op["description"] = "托管端点可用 use_node_ip 选择 Agent 当前探测的公网 IP；固定地址请求仍可指定本地网卡地址。NAT 出站优先绑定探测该出口的本地源地址，不建立端口映射。两端地址族须一致。重复 request_id 仅可用于同一请求。"
	case "dashboardProbeHistory":
		op["summary"] = "查询链路延迟与丢包历史"
		op["x-resource-scope"] = "仅可读取当前认证所有者的监测链路；其他所有者的链路返回 404。"
		op["description"] = "UTC 时间桶按时间升序。空桶计数为 0 且无方向统计。延迟仅统计已到达样本；丢包为各样本的平均值，不可达样本按 100% 计算。"
	case "listDashboardProbeRoutes":
		op["summary"] = "查询链路跳段路由快照与实时追踪状态"
		op["x-resource-scope"] = "仅可读取当前认证所有者的监测链路，并校验该跳段托管节点的当前诊断授权；其他所有者的链路返回 404。"
		op["description"] = "返回指定跳段与方向最近保存的 NextTrace 路由快照（按捕获时间倒序）及当前实时追踪会话。仅在 reached 为 true 时读取终点延迟和丢包率；未到达时保留已观测的跳点，不能将 target_loss_percent 的默认值视为零丢包。"
	case "startDashboardProbeRouteTrace":
		op["summary"] = "启动监测链路跳段 NextTrace 实时路由追踪"
		op["x-resource-scope"] = "仅可对当前认证所有者的监测链路发起路由追踪，并校验目标节点诊断授权。"
		op["description"] = "针对指定跳段和方向启动 MTR 或单次 Traceroute（支持 ICMP / TCP），响应头 Location 指向可轮询的诊断会话；结束后保存已观测跳点。相同 request_id 重试同组、同一监测序列和相同追踪参数时返回原会话，跨组、参数变化或与另一追踪冲突时返回 409。"
	case "stopDashboardProbeRouteTrace":
		op["summary"] = "停止监测链路实时路由追踪"
		op["x-resource-scope"] = "仅可停止当前认证所有者监测链路正在进行的路由追踪。"
		op["description"] = "请求停止当前监测链路正在运行的 NextTrace 实时追踪，并在收到 Agent 收尾回执后保留已观测跳点快照。"
	case "createDashboardProbePair", "updateDashboardProbePair":
		op["description"] = "同一认证所有者下每个监测分组仅允许配置一条链路（支持 2 至 10 跳多跳链或自定义单跳 IP，协议默认 ICMP、可选 TCP 及节点端口覆写，新组默认 5 次 × 1000ms）。group_name 留空或省略（或 group_name_auto=true）时默认按当前节点名称与方向自动生成并随节点改名自动同步，同账号重名自动追加序号；自定义同名分组返回 409 冲突；group_name_auto=true 与非空 group_name 互斥、group_name_auto=false 与空 group_name 互斥（返回 400）。更新必须传入当前 revision，并发冲突返回 409。支持 capture_route_on_anomaly 在异常时自动抓拍路由快照。中继可用 next_address 单独选择连接下一节点的地址。某段两端均跟随节点 IP 时，首选地址族缺失则改用双方共有的公网地址族，恢复后优先使用原选择。"
	}
	response := op["responses"].(object)
	// Both routes return arrays outside the generator's usual writeJSON inference.
	arrayItem := map[string]string{
		"/api/v1/core-logs":             "core.CoreLogEntry",
		"/api/v1/system-tcp/parameters": "core.TCPParameterRule",
	}[path]
	if method == "get" && arrayItem != "" {
		response["200"] = object{"description": op["summary"], "content": object{"application/json": object{
			"schema": object{"type": "array", "items": g.named(arrayItem)},
		}}}
	}
	switch handler {
	case "getWebAccess", "putWebAccess":
		schema := g.named("store.WebAccess")
		model := g.resolve(schema)
		model["required"] = []string{"node_ip_only", "revision"}
		model["properties"].(object)["revision"].(object)["minimum"] = 1
		response["200"] = object{"description": "当前已生效的访问限制。", "content": object{"application/json": object{
			"schema": schema, "example": store.WebAccess{NodeIPOnly: true, Revision: 2},
		}}}
	case "listForwardInstances":
		response["200"] = object{"description": "实例数组或编辑器数据。", "content": object{"application/json": object{
			"schema":  object{"anyOf": []object{{"type": "array", "items": g.named("api.forwardInstance")}, g.named("api.forwardEditor")}},
			"example": object{"instances": []any{}, "targets": []any{}},
		}}}
	case "listPortTrafficUsage":
		op["description"] = "month 为 UTC 年月 YYYY-MM，省略或空值取当前 UTC 月。可按 agent_id 和 policy_id 筛选。各参数只能提供一次；未知视图、无效转义、非法 UTF-8 或 NUL 返回 400。省略 view 或空值完整返回每策略每日明细；view=summary 按 UTC 日期和节点合计，view=dashboard 同时给出当前账号已确认策略的 current_* 子集。无记录日期不补零；undated_* 不计入单日，月总量只另加 month_undated_*。"
		fields := object{
			"agent_id": object{"type": "string"}, "day": object{"type": "string", "format": "date"},
			"peak_sampled": object{"type": "boolean"}, "undated_since": object{"type": "string", "format": "date"},
		}
		counters := []string{
			"policy_count", "received_bytes", "sent_bytes", "used_bytes", "peak_receive_bps", "peak_send_bps", "sample_count",
			"undated_received_bytes", "undated_sent_bytes", "month_undated_received_bytes", "month_undated_sent_bytes",
		}
		for _, key := range append(counters, "current_policy_count", "current_received_bytes", "current_sent_bytes") {
			fields[key] = object{"type": "integer", "minimum": 0}
		}
		required := append([]string{"agent_id", "day", "peak_sampled"}, counters...)
		summary := object{"type": "object", "properties": fields, "required": required}
		reported := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
		day := core.PortTrafficDailyUsage{
			PolicyID: "trf_0000000000000001", AgentID: "agt_0000000000000001", Name: "edge",
			Engine: core.EngineMihomo, Port: 443, Protocol: core.TrafficProtocolTCP, Day: reported.Format(time.DateOnly),
			ReceivedBytes: 1024, SentBytes: 512, UsedBytes: 1536, SampleCount: 1, FirstReportedAt: reported, LastReportedAt: reported,
		}
		response["200"] = object{"description": "完整的授权月份。明细按日期、节点、端口和策略排序；汇总按日期和节点排序。", "content": object{"application/json": object{
			"schema": object{"type": "object", "required": []string{"month", "timezone", "days"}, "properties": object{
				"month":    object{"type": "string", "pattern": `^[0-9]{4}-(0[1-9]|1[0-2])$`},
				"timezone": object{"type": "string", "enum": []string{"UTC"}},
				"days":     object{"type": "array", "items": object{"anyOf": []object{g.named("core.PortTrafficDailyUsage"), summary}}},
			}},
			"example": object{"month": reported.Format("2006-01"), "timezone": "UTC", "days": []core.PortTrafficDailyUsage{day}},
		}}}
	case "getSettings", "putSettings":
		response["200"].(object)["content"].(object)["application/json"].(object)["example"] = core.DefaultPanelSettings()
	case "listMeasurementRecords":
		response["200"].(object)["content"].(object)["application/json"].(object)["example"] = core.MeasurementPage{Page: 1, Limit: 10, Timezone: "UTC", Records: []core.MeasurementRecord{}, Dates: []core.MeasurementDay{}}
	case "putAgentClientAddress":
		response["200"] = object{"description": "已保存；只返回本次修改字段。", "content": object{"application/json": object{
			"schema":  object{"type": "object", "additionalProperties": object{"type": "string"}},
			"example": object{"address": "", "ip_source": "interface", "ip_interface": "eth0"},
		}}}
	case "getPanelMetrics":
		now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
		rateAvailable := true
		example := core.PanelMetricsSnapshot{
			HostMetrics: core.HostMetrics{
				CollectedAt: now, CPUAvailable: true, CPUPercent: 12.5,
				MemoryAvailable: true, MemoryUsedBytes: 2147483648, MemoryTotalBytes: 8589934592,
				DiskAvailable: true, DiskUsedBytes: 10737418240, DiskTotalBytes: 107374182400,
				NetworkSampledAt: now, NetworkRateAvailable: &rateAvailable, NetworkAvailable: true,
				NetworkRXBytes: 262144, NetworkTXBytes: 131072, NetworkRXBPS: 8192, NetworkTXBPS: 4096,
			},
			History: []core.PanelMetricSample{{
				CollectedAt: now, CPUAvailable: true, CPUPercent: 12.5,
				MemoryAvailable: true, MemoryUsedBytes: 2147483648, MemoryTotalBytes: 8589934592,
				DiskAvailable: true, DiskUsedBytes: 10737418240, DiskTotalBytes: 107374182400,
				NetworkAvailable: true, NetworkRateAvailable: &rateAvailable, NetworkRXBPS: 8192, NetworkTXBPS: 4096,
			}},
			PanelRuntime: &core.PanelRuntimeStatus{
				SampleIntervalSeconds: 2, SampleWindowCount: 1, SampleWindowCapacity: 60,
				Goroutines: 24, GoVersion: "go1.27.3", ProcessUptimeSeconds: 1,
			},
		}
		response["200"] = object{"description": "面板主机指标、近期采样与运行状态。", "content": object{"application/json": object{
			"schema": g.named("core.PanelMetricsSnapshot"), "example": example,
		}}}
	case "dashboardProbeHistory":
		now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
		delay := 206.0
		example := core.AggregateDashboardProbeHistory(core.DashboardProbePair{ID: "dpb_example"}, "1h", nil, now, []core.DashboardProbeSample{
			{SampledAt: now.Add(-time.Minute), Forward: &core.DashboardProbeDirectionMetrics{Reached: true, AvgMS: &delay, LossPercent: 15}},
		})
		response["200"] = object{"description": "完整时段的时间桶和汇总。", "content": object{"application/json": object{
			"schema": g.named("core.DashboardProbeHistoryResponse"), "example": example,
		}}}
	case "listDashboardProbeRoutes":
		now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
		avg := 36.2
		example := core.DashboardProbeRouteHistoryResponse{
			PairID: "dpb_example", HopIndex: 0, Direction: "forward",
			Snapshots: []core.DashboardProbeRouteSnapshot{{
				ID: "drs_0000000000000001", PairID: "dpb_example", HopIndex: 0, Direction: "forward",
				Mode: "mtr", Protocol: "tcp", Port: 443, Trigger: "manual", Backbone: "CN2", HopCount: 7,
				Reached: true, TargetAvgMS: &avg, TargetLossPercent: 0, CapturedAt: now,
				Hops: []core.DashboardProbeRouteHop{{TTL: 7, IP: "203.0.113.10", ASN: "AS13335", AvgMS: &avg, Sent: 6, Received: 6, Reached: true}},
			}},
		}
		response["200"] = object{"description": "指定跳段与方向的路由快照列表及活跃追踪会话。", "content": object{"application/json": object{
			"schema": g.named("core.DashboardProbeRouteHistoryResponse"), "example": example,
		}}}
	case "startDashboardProbeRouteTrace":
		created := response["201"].(object)
		created["description"] = "返回新建或复用的追踪会话；按 Location 查询运行状态。"
		created["headers"] = object{"Location": object{"required": true, "schema": object{"type": "string", "format": "uri-reference"}}}
		now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
		created["content"].(object)["application/json"].(object)["example"] = core.DiagnosticSession{
			ID: "ndg_0000000000000001", OwnerID: "usr_0000000000000001", State: "preparing",
			TopologyProbe: new(true), ReservedAgents: []string{"agt_0000000000000001"},
			TopologyRoute: &core.TopologyRouteContext{PairID: "dpb_0000000000000001", Direction: "forward", Trigger: "manual"},
			Request: core.DiagnosticRequest{
				RequestID: "route-001",
				Node1:     core.DiagnosticEndpoint{AgentID: "agt_0000000000000001", Address: "192.0.2.1"},
				Node2:     core.DiagnosticEndpoint{AgentID: "agt_0000000000000002", Address: "192.0.2.2"},
				Parameters: core.DiagnosticParameters{Tool: "mtr", Protocol: "icmp", Provider: "disable-geoip", Count: 5,
					IntervalMS: 1000, TimeoutMS: 2000, MaxHops: 30, Size: 64, Port: core.DashboardProbeDefaultPort, Duration: 5, Streams: 1},
			},
			Results: map[string]core.DiagnosticResult{}, CreatedAt: now, Deadline: now.Add(90 * time.Second),
		}
	case "stopDashboardProbeRouteTrace":
		delete(response, "200")
		response["204"] = object{"description": "已请求停止或当前没有活跃追踪；按原会话查询收尾状态。"}
	case "agentConfigWorkspace":
		schema := g.named("api.agentConfigWorkspaceResource")
		if strings.HasSuffix(path, "/workspace") {
			schema = object{"anyOf": []any{schema, g.named("api.workspaceDeploymentView")}}
		}
		response["200"] = object{"description": "所选配置工作区视图。", "content": object{"application/json": object{"schema": schema}}}
	case "listAgents":
		response["200"] = object{"description": "当前账号可访问的节点。", "content": object{"application/json": object{
			"schema": object{"type": "array", "items": object{"anyOf": []any{g.named("api.agentListItem"), g.named("api.agentChoice"), g.named("api.dashboardAgent"), g.named("api.monitorAgent")}}},
			"example": []object{{"id": "agt_0000000000000001", "name": "edge", "region_code": "JP", "status": "online", "can_manage": true,
				"runtime": object{"mihomo": object{"installed": true, "service_status": "active"}},
				"metrics": object{"collected_at": "2026-11-10T12:00:00Z", "network_available": true, "network_rx_bps": 1024, "network_tx_bps": 512}}},
		}}}
	case "listCoreLogs":
		received := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
		response["200"].(object)["content"].(object)["application/json"].(object)["example"] = []core.CoreLogEntry{{
			ID: 42, AgentID: "agt_0000000000000001", InstanceID: "main", Engine: core.EngineMihomo, Level: "info", Message: "service started", LoggedAt: received, ReceivedAt: received,
		}}
	case "getAPIKeyAuthorization":
		response["200"] = object{
			"description": "当前 Key 的有效授权与可调用路由模板。具体资源仍需单独授权。",
			"content": object{"application/json": object{
				"schema": g.named("api.apiKeyAuthorization"),
				"example": object{
					"id": "key_0000000000000001", "name": "test-reader", "mode": "read_only", "prefix": "qch_key_demo",
					"permissions": []string{"agent-config.read"}, "ip_allowlist": []string{}, "expires_at": nil,
					"workspace_id": "usr_0000000000000001", "user_id": "usr_0000000000000001", "source_ip": "192.0.2.1",
					"endpoints": []string{"GET /api/v1/api-key", "GET /api/v1/openapi.json"},
				},
			}},
		}
	case "getAPIContract":
		response["200"] = object{"description": "此面板构建发布的完整 OpenAPI 文档。", "content": object{"application/json": object{"schema": object{"type": "object", "required": []string{"openapi", "info", "paths", "components"}}}}}
	case "previewForwardChain":
		response["200"] = object{"description": "本次新增的监听及只读下游", "content": object{"application/json": object{"schema": g.named("api.forwardPreview")}}}
	case "submitForwardChain", "retryForwardChain", "getForwardChain":
		content := object{"application/json": object{"schema": g.named("store.ForwardChain")}}
		if handler != "retryForwardChain" {
			response["200"] = object{"description": "已存在的操作和逐台回执", "content": content}
		}
		if handler != "getForwardChain" {
			response["202"] = object{"description": "已受理，按 Location 查询进度", "content": content, "headers": object{"Location": object{"required": true, "schema": object{"type": "string", "format": "uri-reference"}}}}
		}
	case "previewTLSFrontend", "submitTLSMigration", "getTLSMigration", "getTLSPortOccupancy":
		annotateTLSResponses(response, handler)
	case "getManagedProxies":
		response["200"] = object{"description": "节点代理上报", "content": object{"application/json": object{"schema": g.named("api.nodeProxyReport")}}}
	case "checkManagedProxy", "updateManagedProxy":
		response["202"] = object{"description": "已受理或复用的任务", "content": object{"application/json": object{"schema": g.named("core.Task")}}}
	case "deleteConfig", "deleteTemplate", "cancelTask", "deleteAgent", "revokeAPIKey", "deleteDashboardProbePair":
		response["204"] = object{"description": "操作成功，无响应体"}
		delete(response, "200")
	case "getTaskBatch":
		response["200"] = object{"description": "当前授权范围内的批次目标", "content": object{"application/json": object{
			"schema":  object{"type": "array", "items": g.named("store.TaskBatchItem")},
			"example": []object{{"batch_id": "0123456789abcdef0123456789abcdef", "agent_id": "agt_0000000000000001", "instance_id": "", "action": "validate", "engine": "mihomo", "config_id": "cfg_0000000000000001", "config_version": 1, "current_version": 1, "task_id": "tsk_0000000000000001", "status": "pending"}},
		}}}
	case "createCertificate", "getCertificateOperation", "renewCertificate":
		location := object{"Location": object{"required": handler == "renewCertificate", "description": "提供 operation_id 时返回原操作的同源查询路径；旧续期请求返回证书详情路径。", "schema": object{"type": "string", "format": "uri-reference"}}}
		receipt := g.named("store.CertificateOperation")
		example := object{"operation_id": "0123456789abcdef0123456789abcdef", "certificate_id": "crt_0000000000000001", "order_id": "cor_0000000000000001", "status": "queued"}
		response["200"] = object{"description": "原操作的回执", "content": object{"application/json": object{"schema": receipt, "example": example}}}
		if handler == "createCertificate" {
			content := object{"application/json": object{"schema": g.named("core.Certificate"), "example": object{"id": "crt_0000000000000001", "name": "example", "source": "self-signed", "status": "issued", "version": 1, "domains": []string{"edge.example.test"}, "key_type": "ecdsa256", "owned": true}}}
			response["200"] = object{"description": "返回已受理的证书，不重新签发", "headers": location, "content": content}
			response["201"] = object{"description": "已保存，ACME 仍需核对订单", "headers": location, "content": content}
		} else if handler == "renewCertificate" {
			response["200"].(object)["headers"] = location
			legacy := object{"type": "object", "properties": object{"status": object{"const": "queued"}}, "required": []string{"status"}, "additionalProperties": false}
			response["202"] = object{"description": "续期已入队，不代表签发成功", "headers": location, "content": object{"application/json": object{"schema": object{"oneOf": []object{receipt, legacy}}, "example": example}}}
		}
	case "createTask", "createConfigExecutionTask", "createIPQualityCheck":
		for _, code := range []string{"200", "201"} {
			example := object{"id": "tsk_0000000000000001", "agent_id": "agt_0000000000000001", "engine": "", "action": "upgrade-agent", "status": "pending", "attempt": 0, "created_at": "2026-11-10T12:00:00Z"}
			if handler == "createIPQualityCheck" {
				example["action"] = "ip-quality"
			}
			if handler == "createConfigExecutionTask" {
				example["engine"], example["action"] = "mihomo", "validate"
				example["config_id"], example["config_version"] = "cfg_0000000000000001", 1
			}
			description := "已受理新任务；按 id 查询直到终态"
			if code == "200" {
				example["reused"] = true
				description = "复用已有任务；核对任务状态与实际结果"
			}
			response[code] = object{"description": description, "content": object{"application/json": object{"schema": g.named("core.Task"), "example": example}}}
		}
		if handler == "createTask" {
			response["204"] = object{"description": "skip_if_current 为 true，且 Agent 已是最新版；不创建任务或失败记录。"}
		}
	case "listTasks":
		response["200"] = object{"description": "授权范围内的任务，按 view 选择输出。", "content": object{"application/json": object{
			"schema":  object{"type": "array", "items": g.named("core.Task")},
			"example": []object{{"id": "tsk_0000000000000001", "agent_id": "agt_0000000000000001", "engine": "mihomo", "action": "status", "status": "pending", "attempt": 0, "created_at": "2026-11-10T12:00:00Z"}},
		}}}
	case "getTask":
		response["200"] = object{"description": "真实任务状态及结果；view=status 省略完整内容", "content": object{"application/json": object{"schema": g.named("core.Task")}}}
	case "downloadManagementSkill", "getRegionFlag", "getIPQualityArchive", "certificatePublicChain":
		mediaType := map[string]string{
			"downloadManagementSkill": "application/zip",
			"getRegionFlag":           "image/svg+xml",
			"getIPQualityArchive":     "image/svg+xml",
			"certificatePublicChain":  "application/x-pem-file",
		}[handler]
		response["200"] = object{"description": op["summary"], "content": object{mediaType: object{"schema": object{"type": "string", "format": "binary"}}}}
	}
}

// Examples correspond to a single synthetic plan. Each stage shows the
// actual response shape, including the absence of a receipt before completion.
func annotateTLSResponses(responses object, handler string) {
	member := object{
		"config_id": "cfg_0000000000000001", "instance_id": "", "engine": "xray", "tag": "site", "version": 1,
		"deployed_version": 1, "domain": "edge.example.test", "path": "/stream", "transport": "xhttp", "backend_port": 23456,
		"from": "nginx", "to": "caddy", "certificate_id": "crt_0000000000000001", "certificate_version": 1,
	}
	plan := object{
		"agent_id": "agt_0000000000000001", "public_port": 443, "target_mode": "caddy", "plan_id": strings.Repeat("a", 64),
		"status": "runtime_evidence_required", "members": []any{member}, "blockers": []string{}, "connection_interruption_possible": true,
		"runtime_checks": []string{"agent_listener_ownership_ipv4_ipv6", "proxy_config_and_service", "original_client_round_trip", "restore_original_paths"},
	}
	taskID := "tsk_0123456789abcdef"
	set := func(status, description string, example object) {
		r := responses[status].(object)
		r["description"] = description
		r["content"].(object)["application/json"].(object)["example"] = example
	}
	row := object{"config_id": member["config_id"], "instance_id": member["instance_id"], "engine": member["engine"], "tag": member["tag"], "path": member["path"]}
	switch handler {
	case "previewTLSFrontend":
		set("200", "预览包含保存版本、部署版本、阻碍及待 Agent 核实项。", plan)
	case "submitTLSMigration":
		set("202", "已受理。根据 Location 查询原操作。", object{"task_id": taskID, "state": "pending", "plan": plan})
		responses["202"].(object)["headers"] = object{"Location": object{"required": true, "schema": object{"type": "string", "format": "uri-reference"}, "description": "同源迁移状态地址，查询需要配置读取与任务读取权限。"}}
		row["candidate"], row["recovery"] = "succeeded", "unknown"
		receipt := object{"state": "succeeded", "step": "complete", "paths": []any{row}}
		set("200", "目标已生效，或复用已有终态操作。", object{"state": "succeeded", "task_id": taskID, "plan": plan, "result": receipt})
	case "getTLSMigration":
		row["candidate"], row["recovery"] = "failed", "succeeded"
		set("200", "原操作在当前授权范围内的状态和逐路径验证结果。", object{"task_id": taskID, "state": "rolled_back", "plan": plan, "result": object{"state": "rolled_back", "step": "restore", "code": "business_validation_failed", "paths": []any{row}}})
	case "getTLSPortOccupancy":
		set("200", "可见路径数量及端口观测结论。", object{"agent_id": "agt_0000000000000001", "public_port": 443, "visible_routes": 0, "state": "partial"})
	}
}

// Package apidoc builds the shipped API contract from route registrations,
// request models and the reviewed API Key policy. No server source is needed
// to serve the resulting document.
package apidoc

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

type object = map[string]any
type model struct {
	expr ast.Expr
	pkg  string
}
type function struct {
	decl *ast.FuncDecl
	pkg  string
}
type generator struct {
	models    map[string]model
	funcs     map[string]function
	constants map[string]string
	schemas   object
	files     []*ast.File
}

func Generate(root string) ([]byte, error) {
	g := &generator{models: map[string]model{}, funcs: map[string]function{}, constants: map[string]string{}, schemas: object{}}
	for _, pkg := range []string{"core", "serverconfig", "notify", "certificates", "store", "api"} {
		entries, err := os.ReadDir(filepath.Join(root, "internal", pkg))
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, "internal", pkg, entry.Name()), nil, 0)
			if err != nil {
				return nil, err
			}
			if pkg == "api" {
				g.files = append(g.files, f)
			}
			for _, d := range f.Decls {
				switch d := d.(type) {
				case *ast.FuncDecl:
					g.funcs[pkg+"."+d.Name.Name] = function{d, pkg}
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						switch s := spec.(type) {
						case *ast.TypeSpec:
							g.models[pkg+"."+s.Name.Name] = model{s.Type, pkg}
						case *ast.ValueSpec:
							for i, name := range s.Names {
								if i < len(s.Values) {
									if value, ok := literal(s.Values[i]); ok {
										g.constants[pkg+"."+name.Name] = value
									}
								}
							}
						}
					}
				}
			}
		}
	}
	policies := g.policies()
	paths := object{}
	for _, f := range g.files {
		ast.Inspect(f, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			fn, ok := c.Fun.(*ast.SelectorExpr)
			if !ok || (fn.Sel.Name != "Handle" && fn.Sel.Name != "HandleFunc") || len(c.Args) < 2 {
				return true
			}
			pattern, ok := literal(c.Args[0])
			if !ok {
				return true
			}
			g.addRoute(paths, pattern, c.Args[1], policies)
			return true
		})
		// Certificate routes share a wrapper and use a literal dispatch table.
		ast.Inspect(f, func(n ast.Node) bool {
			kv, ok := n.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			pattern, ok := literal(kv.Key)
			if !ok || !strings.Contains(pattern, " /api/v1/certificate") {
				return true
			}
			if _, ok := kv.Value.(*ast.SelectorExpr); ok {
				g.addRoute(paths, pattern, kv.Value, policies)
			}
			return true
		})
	}
	g.schemas["APIError"] = object{"type": "object", "required": []string{"error"}, "properties": object{
		"error": object{"type": "string"}, "detail": object{"type": "string"}, "request_id": object{"type": "string"},
		"code":   object{"type": "string", "description": "稳定错误类别，例如 invalid_input、permission_denied、port_conflict、rate_limited。"},
		"reason": object{"type": "string", "description": "业务原因，例如 stale_plan、stale_version、proxy_type_conflict。"},
		"field":  object{"type": "string"}, "port": object{"type": "integer"}, "recovery_engine": object{"type": "string"}, "stage": object{"type": "string"},
		"failure_retention": object{"type": "string", "enum": []string{"not_required", "saved", "failed"}},
		"failure_task_id":   object{"type": "string"}, "failure_saved": object{"type": "boolean"},
	}}
	document := object{"openapi": "3.1.0", "info": object{"title": "QControlHub API", "version": "v1", "description": "正式业务 API。有效范围取 Key 模式、显式权限、创建者当前权限、接口策略和资源授权的交集。"}, "servers": []any{object{"url": "/"}}, "paths": paths, "components": object{"schemas": g.schemas, "responses": commonResponses(), "securitySchemes": object{"apiKey": object{"type": "http", "scheme": "bearer", "bearerFormat": "qch_key_*"}, "environmentToken": object{"type": "http", "scheme": "bearer", "description": "环境凭据；独立于委托 API Key，不能自动替换使用。"}, "session": object{"type": "apiKey", "in": "cookie", "name": "qcontrolhub_api_session_dev", "description": "浏览器会话；写操作还需 X-QControlHub-CSRF，HTTPS Cookie 为 __Host-qcontrolhub_api_session；开发 HTTP 为 qcontrolhub_api_session_dev。"}, "agentSignature": object{"type": "apiKey", "in": "header", "name": "X-QControlHub-Signature", "description": "Agent ID、时间戳、nonce 及 Ed25519 请求签名；Key 无法替代。"}}}}
	b, err := json.MarshalIndent(document, "", "  ")
	return append(b, '\n'), err
}
func literal(e ast.Expr) (string, bool) {
	b, ok := e.(*ast.BasicLit)
	if !ok {
		return "", false
	}
	if b.Kind == token.STRING {
		v, err := strconv.Unquote(b.Value)
		return v, err == nil
	}
	return b.Value, true
}
func source(e ast.Node) string {
	var b bytes.Buffer
	_ = format.Node(&b, token.NewFileSet(), e)
	return b.String()
}
func (g *generator) permission(e ast.Expr) string {
	return g.constants[strings.ReplaceAll(source(e), "core.", "core.")]
}

// Some route groups share a local []core.Permission literal. The selectors
// in that declaration are outside the handler expression walked by addRoute.
func (g *generator) localPermissions(expr ast.Expr) []string {
	ident, ok := expr.(*ast.Ident)
	if !ok || ident.Obj == nil {
		return nil
	}
	assignment, ok := ident.Obj.Decl.(*ast.AssignStmt)
	if !ok || len(assignment.Rhs) != 1 {
		return nil
	}
	list, ok := assignment.Rhs[0].(*ast.CompositeLit)
	if !ok || source(list.Type) != "[]core.Permission" {
		return nil
	}
	var permissions []string
	for _, item := range list.Elts {
		permissions = append(permissions, g.permission(item))
	}
	return permissions
}

func (g *generator) policies() map[string]object {
	result := map[string]object{}
	for _, f := range g.files {
		ast.Inspect(f, func(n ast.Node) bool {
			vs, ok := n.(*ast.ValueSpec)
			if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "apiKeyPolicies" || len(vs.Values) != 1 {
				return true
			}
			list, ok := vs.Values[0].(*ast.CompositeLit)
			if !ok {
				return false
			}
			for _, elt := range list.Elts {
				kv := elt.(*ast.KeyValueExpr)
				pattern, _ := literal(kv.Key)
				p := object{"write": false, "any": false, "permissions": []string{}}
				for _, field := range kv.Value.(*ast.CompositeLit).Elts {
					field := field.(*ast.KeyValueExpr)
					name := field.Key.(*ast.Ident).Name
					if name == "Permissions" {
						ps := []string{}
						for _, v := range field.Value.(*ast.CompositeLit).Elts {
							ps = append(ps, g.permission(v))
						}
						p["permissions"] = ps
					} else if name == "Write" {
						p["write"] = source(field.Value) == "true"
					} else if name == "Any" {
						p["any"] = source(field.Value) == "true"
					}
				}
				result[pattern] = p
			}
			return false
		})
	}
	return result
}
func (g *generator) addRoute(paths object, pattern string, expr ast.Expr, policies map[string]object) {
	parts := strings.SplitN(pattern, " ", 2)
	if len(parts) != 2 {
		return
	}
	method, path := strings.ToLower(parts[0]), parts[1]
	handler := ""
	required := []string{}
	anyOf := false
	agent := false
	authenticated := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && len(call.Args) > 0 {
			if method, ok := call.Fun.(*ast.SelectorExpr); ok && (method.Sel.Name == "requireAllPermissions" || method.Sel.Name == "requireAnyPermission") {
				required = append(required, g.localPermissions(call.Args[0])...)
			}
		}
		if s, ok := n.(*ast.SelectorExpr); ok {
			if x, ok := s.X.(*ast.Ident); ok && x.Name == "s" {
				switch s.Sel.Name {
				case "requirePermission", "requireAllPermissions", "requireAnyPermission", "requireRole":
					authenticated = true
					if s.Sel.Name == "requireAnyPermission" {
						anyOf = true
					}
				case "agent":
					agent = true
				case "subStoreMutation":
				default:
					handler = s.Sel.Name
				}
			}
			if p := g.permission(s); p != "" {
				required = append(required, p)
			}
		}
		return true
	})
	policy, keyAllowed := policies[pattern]
	security := []any{}
	auth := "public"
	if agent {
		auth = "agent_signature"
		security = append(security, object{"agentSignature": []string{}})
	} else if authenticated || strings.Contains(path, "certificate") || strings.Contains(path, "settings/api-keys") {
		auth = "session"
		security = append(security, object{"session": []string{}}, object{"environmentToken": []string{}})
	}
	if keyAllowed {
		auth = "session_or_api_key"
		security = append(security, object{"apiKey": []string{}})
	}
	op := object{"operationId": handler + "_" + strings.ReplaceAll(strings.Trim(path, "/"), "/", "_"), "summary": summarize(handler), "security": security, "x-authentication": auth, "x-api-key": keyAllowed, "x-permissions": object{"any": anyOf, "permissions": required}, "x-resource-scope": "工作区绑定创建者；配置、任务、证书按真实 owner_id 隔离。节点管理不授予他人配置或证书。共享实例须使用真实实例 ID，引用和批量目标逐项校验。", "x-effect": "read", "responses": object{}}
	if keyAllowed {
		op["x-key-policy"] = policy
		if policy["write"] == true {
			op["x-effect"] = "write"
		}
	}
	if !keyAllowed && method != "get" && method != "head" {
		op["x-effect"] = "write"
	}
	params := []any{}
	for _, segment := range strings.Split(path, "/") {
		if strings.HasPrefix(segment, "{") {
			if segment == "{component}" && strings.HasPrefix(path, "/api/v1/agents/{id}/proxies/") {
				params = append(params, object{"name": "component", "in": "path", "required": true, "schema": object{"type": "string", "enum": []string{"nginx", "caddy"}}})
				continue
			}
			params = append(params, object{"name": strings.Trim(segment, "{}"), "in": "path", "required": true, "schema": object{"type": "string", "minLength": 1}, "description": "实际资源标识，按 URL 编码；不能以名称代替 ID。"})
		}
	}
	response := op["responses"].(object)
	addQuery := func(key string) {
		if handler == "agentConfigWorkspace" && key == "view" && strings.HasSuffix(path, "/snapshots/{snapshot}") {
			return
		}
		for _, parameter := range params {
			p := parameter.(object)
			if p["in"] == "query" && p["name"] == key {
				return
			}
		}
		params = append(params, object{"name": key, "in": "query", "required": false, "schema": querySchema(path, key), "description": queryDescription(path, key)})
	}
	// Older clients still send this flag. Probe isolation is now unconditional
	// for both task reads and counts, not for diagnostic history.
	if handler == "listTasks" || handler == "overview" {
		addQuery("exclude_topology_probes")
	}
	// Resolve request bodies and direct query reads from the real handler chain.
	seen := map[string]bool{}
	var inspect func(string, int)
	inspect = func(name string, depth int) {
		if depth > 3 || seen[name] {
			return
		}
		seen[name] = true
		fn, ok := g.funcs["api."+name]
		if !ok {
			return
		}
		vars := map[string]model{}
		queryVariables := map[string]bool{}
		if fn.decl.Type.Params != nil {
			for _, parameter := range fn.decl.Type.Params.List {
				if source(parameter.Type) == "url.Values" {
					for _, name := range parameter.Names {
						queryVariables[name.Name] = true
					}
				}
			}
		}
		isQuery := func(value string) bool { return strings.Contains(value, "Query()") || queryVariables[value] }
		ast.Inspect(fn.decl.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ValueSpec:
				for _, name := range n.Names {
					vars[name.Name] = model{n.Type, "api"}
				}
			case *ast.AssignStmt:
				if len(n.Rhs) == 1 && strings.HasSuffix(source(n.Rhs[0]), ".Query()") {
					for _, lhs := range n.Lhs {
						queryVariables[source(lhs)] = true
					}
				}
				if len(n.Rhs) == 1 {
					if call, ok := n.Rhs[0].(*ast.CallExpr); ok {
						name := source(call.Fun)
						if name == "url.ParseQuery" && len(call.Args) == 1 && strings.HasSuffix(source(call.Args[0]), ".RawQuery") {
							queryVariables[source(n.Lhs[0])] = true
						}
						pkg := "api"
						if strings.HasPrefix(name, "s.store.") {
							pkg = "store"
						}
						parts := strings.Split(name, ".")
						if fn, ok := g.funcs[pkg+"."+parts[len(parts)-1]]; ok && fn.decl.Type.Results != nil {
							for i, field := range fn.decl.Type.Results.List {
								if i < len(n.Lhs) {
									if id, ok := n.Lhs[i].(*ast.Ident); ok {
										vars[id.Name] = model{field.Type, pkg}
									}
								}
							}
						}
					}
				}
			case *ast.IndexExpr:
				if isQuery(source(n.X)) {
					if key, ok := literal(n.Index); ok {
						addQuery(key)
					}
				}
			case *ast.RangeStmt:
				if n.Key == nil {
					break
				}
				usesQuery := false
				ast.Inspect(n.Body, func(child ast.Node) bool {
					if call, ok := child.(*ast.CallExpr); ok && len(call.Args) == 1 && source(call.Args[0]) == source(n.Key) {
						if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Get" && isQuery(source(selector.X)) {
							usesQuery = true
						}
					}
					return true
				})
				if values, ok := n.X.(*ast.CompositeLit); ok && usesQuery {
					for _, element := range values.Elts {
						if pair, ok := element.(*ast.KeyValueExpr); ok {
							if key, ok := literal(pair.Key); ok {
								addQuery(key)
							}
						}
					}
				}
			case *ast.CallExpr:
				call := source(n.Fun)
				if call == "decodeJSON" && len(n.Args) > 2 {
					if unary, ok := n.Args[2].(*ast.UnaryExpr); ok {
						if id, ok := unary.X.(*ast.Ident); ok && vars[id.Name].expr != nil {
							op["requestBody"] = object{"required": true, "content": object{"application/json": object{"schema": g.schema(vars[id.Name].expr, vars[id.Name].pkg)}}}
						}
					}
				}
				if selector, ok := n.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Get" && len(n.Args) == 1 && isQuery(source(selector.X)) {
					if key, ok := literal(n.Args[0]); ok {
						addQuery(key)
					}
				}
				if call == "writeError" && len(n.Args) == 3 {
					switch status := g.status(n.Args[1]); status {
					case "422", "502", "504":
						response[status] = object{"$ref": "#/components/responses/error" + status}
					}
				}
				if call == "writeJSON" && len(n.Args) == 3 {
					status := g.status(n.Args[1])
					if status != "" {
						response[status] = object{"description": "业务结果；异步受理须继续查询任务或资源状态。", "content": object{"application/json": object{"schema": g.infer(n.Args[2], "api", vars)}}}
					}
				}
				if _, ok := g.funcs["api."+call]; ok {
					inspect(call, depth+1)
				}
				if strings.HasPrefix(call, "s.") {
					other := strings.TrimPrefix(call, "s.")
					if other != handler {
						inspect(other, depth+1)
					}
				}
			}
			return true
		})
	}
	inspect(handler, 0)
	g.annotate(op, handler, method, path)
	if handler == "getTaskBatch" || handler == "getCertificateOperation" {
		pattern := "^[0-9a-f]{32}$"
		if handler == "getTaskBatch" {
			pattern = "^([0-9a-f]{32}|latest-node)$"
		}
		params[0].(object)["schema"] = object{"type": "string", "pattern": pattern}
	}
	if handler == "agentPublicIP" {
		op["summary"] = "查询签名 Agent 本次连接的公网地址"
		op["x-resource-scope"] = "仅返回当前签名请求的来源地址。需提供 Agent ID、时间戳、nonce 和签名，不支持会话或 API Key。"
		headers := object{
			"X-QControlHub-Nonce": object{"description": "原样回传本次已签名请求的 nonce，Agent 拒绝与本次请求不匹配的缓存响应。", "required": true, "schema": object{"type": "string"}},
			"CDN-Cache-Control":   object{"required": true, "schema": object{"type": "string", "const": "no-store"}},
		}
		response["200"] = object{"headers": headers, "description": "单个经验证的 IPv4 或 IPv6 地址，不可缓存。", "content": object{"text/plain": object{"schema": object{"type": "string", "maxLength": 45}, "example": "2001:db8::1"}}}
		response["204"] = object{"headers": headers, "description": "探测已关闭或无法确认公网来源，无响应体。"}
	}
	if handler == "ipQualityHistory" {
		params = append(params, object{"name": "If-None-Match", "in": "header", "required": false, "schema": object{"type": "string"},
			"description": "同一账号、日期和时区上次读取完整记录返回的 ETag。仪表盘和委托 API Key 不使用条件验证。"})
		headers := object{"ETag": object{"description": "当前授权记录、日期和检测计划的弱验证值。", "schema": object{"type": "string"}}}
		response["200"].(object)["headers"] = headers
		response["304"] = object{"description": "已重新核对可见节点和数据版本，记录未变化，无响应体。", "headers": headers}
	}
	if handler == "listCoreLogs" {
		params = append(params, object{"name": "If-None-Match", "in": "header", "required": false, "schema": object{"type": "string"},
			"description": "同一认证会话、同一原始查询上次返回的 ETag。委托 API Key 的脱敏响应不使用条件验证。"})
		headers := object{"ETag": object{"description": "当前授权日志窗口的弱验证值，委托 API Key 不返回。", "schema": object{"type": "string"}}}
		ok := response["200"].(object)
		ok["headers"] = headers
		response["304"] = object{"description": "已复核授权，条件匹配，无响应体。", "headers": headers}
		response["504"] = object{"$ref": "#/components/responses/error504"}
	}
	if handler == "listClientConnections" {
		params = append(params, object{"name": "If-None-Match", "in": "header", "required": false, "schema": object{"type": "string"},
			"description": "与同一查询的 sync_token 一起提交上次响应的 ETag。"})
		headers := object{"ETag": object{"description": "当前授权分页结果的验证值。", "schema": object{"type": "string"}}}
		if ok, found := response["200"].(object); found {
			ok["headers"] = headers
		}
		response["304"] = object{"description": "已核验权限，分页结果未变。", "headers": headers}
	}

	if len(params) > 0 {
		op["parameters"] = params
	}
	hasSuccess := false
	for status := range response {
		hasSuccess = hasSuccess || strings.HasPrefix(status, "2")
	}
	if !hasSuccess {
		response["200"] = object{"description": "成功；无内容响应为 204。"}
	}
	for _, status := range []string{"400", "401", "403", "404", "409", "429", "500"} {
		response[status] = object{"$ref": "#/components/responses/error" + status}
	}
	for status, raw := range response {
		if strings.HasPrefix(status, "2") {
			r := raw.(object)
			if content, ok := r["content"].(object); ok {
				for _, rawMedia := range content {
					media := rawMedia.(object)
					if schema, ok := media["schema"].(object); ok && media["example"] == nil && handler != "downloadManagementSkill" && handler != "getAPIContract" {
						media["example"] = g.example(schema, 0)
					}
				}
			}
		}
	}
	if body, ok := op["requestBody"].(object); ok {
		media := body["content"].(object)["application/json"].(object)
		if _, provided := media["example"]; !provided {
			media["example"] = g.example(media["schema"].(object), 0)
		}
	}

	if path == "/api/v1/tasks" && method == "post" {
		op["description"] = "创建任务；受理不代表完成。batch_id 仅支持 configure-tcp、upgrade-agent、install、start、stop、restart；内核操作必须指定 expected_instance_id。批量配置请用 /configs/{id}/tasks。按返回 id 查询 GET /api/v1/tasks/{id}，pending/running 等待，succeeded/failed/canceled 终止；结果不确定先查询，禁止盲目重复提交。configure-tcp 可附 expected_tcp_parameters（需 metrics.read），逐键提交与 tcp_settings 完全同键的已读非空值，每值最多 100 字节。省略或 null 不比较；不一致、过期或不可用返回 409，重新核对后确认。动作额外需要权限：host lifecycle / Agent 动作需要 agents.manage；read-config/read-managed-config 需要 agent-config.read；deploy/import-existing 需要 agent-config.write。"
	}
	item, _ := paths[path].(object)
	if item == nil {
		item = object{}
		paths[path] = item
	}
	item[method] = op
}
func (g *generator) status(expr ast.Expr) string {
	v := source(expr)
	if n, err := strconv.Atoi(v); err == nil {
		return strconv.Itoa(n)
	}
	for n := 100; n <= 599; n++ {
		if v == "http.Status"+strings.ReplaceAll(http.StatusText(n), " ", "") {
			return strconv.Itoa(n)
		}
	}
	return ""
}
func summarize(name string) string {
	if value, ok := operationNames[name]; ok {
		return value
	}
	for _, prefix := range []string{"get", "list", "create", "put", "update", "delete", "save", "cancel", "retry", "restore", "preview", "test", "run", "check", "grant", "revoke", "respond", "set", "sync", "replace", "renew", "continue", "export", "apply"} {
		if strings.HasPrefix(name, prefix) {
			return map[string]string{"get": "查询", "list": "列出", "create": "创建", "put": "保存", "update": "更新", "delete": "删除", "save": "保存", "cancel": "取消", "retry": "重试", "restore": "恢复", "preview": "预览", "test": "测试", "run": "执行", "check": "检查", "grant": "授权", "revoke": "撤销", "respond": "回应", "set": "设置", "sync": "同步", "replace": "替换", "renew": "续期", "continue": "继续", "export": "导出", "apply": "应用"}[prefix] + translateResource(strings.TrimPrefix(name, prefix))
		}
	}
	return name
}
func querySchema(path, key string) object {
	if path == "/api/v1/traffic-usage" {
		switch key {
		case "month":
			return object{"type": "string", "pattern": `^([0-9]{4}-(0[1-9]|1[0-2]))?$`}
		case "agent_id":
			return object{"type": "string", "maxLength": 100}
		case "policy_id":
			return object{"type": "string", "pattern": `^(trf_[0-9a-f]{16})?$`}
		}
	}
	if path == "/api/v1/agents" && key == "agent_id" {
		return object{"type": "string", "minLength": 1, "maxLength": 128}
	}
	if path == "/api/v1/network-diagnostics" {
		switch key {
		case "view":
			return object{"type": "string", "enum": []string{"", "activity", "summary"}}
		case "known_terminal_ids":
			return object{"type": "string", "description": "同一账号已缓存结果的终态记录 ID，以逗号分隔，最多 30 个，每个不超过 100 字节。"}
		}
	}
	if strings.HasPrefix(path, "/api/v1/network-diagnostics/records") {
		switch key {
		case "page":
			return object{"type": "integer", "minimum": 1, "maximum": 1000000, "default": 1}
		case "limit":
			return object{"type": "integer", "minimum": 1, "maximum": 100, "default": 10}
		case "date":
			return object{"type": "string", "pattern": `^(all|[0-9]{4}-[0-9]{2}-[0-9]{2})$`, "default": "all"}
		case "tool":
			return object{"type": "string", "enum": []string{"ping", "traceroute", "mtr", "iperf3", "iperf3-tcp", "iperf3-udp"}}
		case "status":
			return object{"type": "string", "enum": []string{"succeeded", "failed", "canceled", "unreached"}}
		case "hide_ip":
			return object{"type": "boolean", "default": false}
		case "before", "after":
			return object{"type": "string", "maxLength": 144, "pattern": `^([A-Za-z0-9_-]{12,144})?$`}
		case "node", "anchor":
			return object{"type": "string", "maxLength": 100}
		}
	}
	if path == "/api/v1/dashboard/probes/{id}/history" {
		switch key {
		case "range":
			return object{"type": "string", "enum": []string{"1h", "6h", "24h", "7d"}, "default": "1h"}
		case "hop":
			return object{"type": "integer", "minimum": 0, "maximum": 8}
		}
	}
	if path == "/api/v1/dashboard/probes/{id}/routes" {
		switch key {
		case "hop":
			return object{"type": "integer", "minimum": 0, "maximum": 8, "default": 0}
		case "direction":
			return object{"type": "string", "enum": []string{"forward", "reverse"}, "default": "forward"}
		}
	}
	s := object{"type": "string"}
	switch key {
	case "exclude_topology_probes":
		return object{"type": "boolean", "default": false}
	case "task_ids":
		return object{"type": "string", "maxLength": 12899}
	case "view":
		switch path {
		case "/api/v1/ip-quality", "/api/v1/client-connections":
			s["enum"] = []string{"", "dashboard"}
		case "/api/v1/port-forward-instances":
			s["enum"] = []string{"", "editor"}
		case "/api/v1/traffic-usage":
			s["enum"] = []string{"", "summary", "dashboard"}
		case "/api/v1/tasks":
			s["enum"] = []string{"summary", "status"}
		case "/api/v1/tasks/{id}":
			s["enum"] = []string{"status"}
		case "/api/v1/agents":
			s["enum"] = []string{"picker", "tcp", "dashboard", "monitor", "detail"}
		}
		if strings.HasSuffix(path, "/workspace") {
			s["enum"] = []string{"deployment"}
		}
		if strings.HasSuffix(path, "/revisions") {
			s["enum"] = []string{"summary"}
		}
	case "limit":
		s = object{"type": "integer", "minimum": 1}
		if path == "/api/v1/tasks" {
			s["default"] = 100
			s["maximum"] = 500
		}
		if path == "/api/v1/audit" {
			s["default"] = 50
			s["maximum"] = 200
		}
		if path == "/api/v1/core-logs" {
			s["default"], s["maximum"] = 1000, 2000
		}
		if path == "/api/v1/client-connections" {
			s["default"], s["maximum"] = 100, 200
		}
		if strings.HasPrefix(path, "/api/v1/metrics/") {
			s["default"], s["maximum"] = 1500, 5000
		}
		if strings.HasSuffix(path, "/revisions") {
			s["default"], s["maximum"] = 20, 100
		}
	case "before":
		s = object{"type": "integer", "minimum": 1}
	case "port":
		s = object{"type": "integer", "minimum": 1, "maximum": 65535}
	case "node_order":
		s = object{"type": "array", "items": object{"type": "string", "minLength": 1, "maxLength": 100}, "maxItems": 500}
	case "index":
		if strings.HasPrefix(path, "/api/v1/ip-quality/") {
			s = object{"type": "integer", "minimum": 0, "maximum": core.MaxIPQualityFamilyReports - 1, "default": 0}
		}
	case "mask_ip":
		s = object{"type": "boolean", "default": false}
	case "scope_only", "sync", "include_non_public", "timeline":
		s = object{"type": "boolean"}
		if key == "scope_only" || key == "sync" {
			s["enum"] = []bool{true}
		}
		if key == "include_non_public" {
			s["default"] = false
		}
		if key == "timeline" {
			s["default"] = true
		}
	case "locations":
		s["enum"] = []string{"cached", "only"}
	case "group_by":
		s["enum"] = []string{"ip"}
	case "bucket":
		s["enum"], s["default"] = []string{"minute", "hour", "day"}, "hour"
	case "transport":
		s["enum"] = []string{"tcp", "udp"}
	case "level":
		s["enum"] = []string{"debug", "info", "warning", "error", "critical"}
	case "status":
		s["enum"] = []string{"pending", "running", "succeeded", "failed", "canceled"}
	case "engine":
		s["enum"] = []string{"mihomo", "xray", "sing-box", "ss-rust"}
	case "since", "until":
		s["format"] = "date-time"
	}
	return s
}
func queryDescription(path, key string) string {
	if path == "/api/v1/network-diagnostics/records" {
		switch key {
		case "before":
			return "传上页 end_cursor 向旧记录翻页。省略或为空时不设边界。与 after、anchor 互斥。"
		case "after":
			return "传上页 start_cursor 向新记录翻页，结果仍倒序。省略或为空时不设边界。与 before、anchor 互斥。"
		case "page":
			return "从 1 开始。游标模式仅回显页码，anchor 命中时返回实际页码。"
		case "timezone":
			return "面板跟随浏览器时使用的 IANA 时区，省略或为空取 UTC。"
		}
	}
	if path == "/api/v1/network-diagnostics" && key == "view" {
		return "省略或为空返回完整报告；activity 仅返回活动状态，summary 仅精简终态报告。"
	}
	if path == "/api/v1/port-forward-instances" && key == "view" {
		return "省略或为空返回实例数组；editor 返回 instances、targets 两个数组。"
	}
	if path == "/api/v1/dashboard/probes/{id}/history" {
		if key == "range" {
			return "滚动时段 1h、6h、24h 或 7d，默认 1h；桶宽分别为 120、600、1800、10800 秒。"
		}
		if key == "hop" {
			return "从 0 开始的跳点索引，须小于当前链路跳数；省略时查询全链。"
		}
	}
	if path == "/api/v1/dashboard/probes/{id}/routes" {
		if key == "hop" {
			return "从 0 开始的跳段索引，须小于当前链路跳数；省略时默认 0。"
		}
		if key == "direction" {
			return "查询方向，可选 forward（去程，默认）或 reverse（回程）。"
		}
	}
	if key == "task_ids" {
		return "以逗号分隔的 1 至 100 个真实任务 ID（每个最多 128 字节），不解析提交别名。只返回仍有权限的记录，按创建时间倒序。省略或空字符串不筛选；指定时默认 limit 为 ID 个数。"
	}
	if path == "/api/v1/traffic-usage" {
		switch key {
		case "month":
			return "UTC 年月 YYYY-MM；省略或空字符串取当前 UTC 月。"
		case "view":
			return "summary 返回节点日汇总；dashboard 另含当前账号子集。省略或空值返回完整策略明细。"
		case "agent_id":
			return "可选节点 ID，最多 100 字节；省略或空字符串不筛选。"
		case "policy_id":
			return "可选策略 ID，与节点筛选同时生效；省略或空字符串不筛选。"
		}
	}
	if key == "view" && path == "/api/v1/tasks" {
		return "status 省略 output，summary 仅在失败且没有 error 时保留 output。省略时返回完整任务。"
	}
	if key == "view" && path == "/api/v1/agents" {
		return "picker 返回选择器字段；tcp 为有 metrics.read 的可管理节点额外返回系统信息和 BBR。dashboard 与 monitor 仅返回展示信息和已安装内核的授权实例状态；有 metrics.read 时附带解析地址、速率，前者含可用地理位置，后者含资源用量。detail 仅返回 agent_id 对应的完整节点（不可见时为空数组）。省略或为空返回完整列表。"
	}
	if key == "agent_id" && path == "/api/v1/agents" {
		return "仅 view=detail 时生效且必填，单个非空节点 ID，最多 128 字节，不含 NUL 和首尾空白。"
	}
	if key == "exclude_topology_probes" {
		if path == "/api/v1/tasks" || path == "/api/v1/overview" {
			return "兼容旧客户端。无论是否传入，拓扑探测都不计入任务。"
		}
		return "为 true 时，在条数上限之前排除网络拓扑监测组探测；省略或 false 保留这些探测。"
	}
	if key == "index" && strings.HasPrefix(path, "/api/v1/ip-quality/") {
		return "同一任务和地址族内的报告序号，从 0 开始，缺省读取第一份。仅传一次。"
	}
	if key == "mask_ip" {
		return "传 true 时，报告中的 IPv4 仅保留前两段，IPv6 仅保留前三段（/48）。预览和下载均生效。省略或 false 返回完整地址。无法生成脱敏图时返回 409。"
	}
	if key == "view" && path == "/api/v1/ip-quality" {
		return "dashboard 单独使用，只返回每个有检测记录的可管理节点的最新任务标识、节点标识、状态和提交时间；日期列表和计划为空。省略时返回完整历史视图。"
	}
	if key == "view" && path == "/api/v1/client-connections" {
		return "dashboard 单独使用，只返回最近 24 小时公网连接总数、独立 IP 数和 UTC 小时趋势，记录、来源和地区列表为空。省略时按普通查询参数返回。"
	}
	if key == "view" && strings.HasSuffix(path, "/workspace") {
		return "deployment 只返回授权节点、当前配置标识和版本以及部署回执。省略时返回完整工作区。"
	}
	if key == "view" && strings.HasSuffix(path, "/revisions") {
		return "summary 返回档案元数据，content 为空字符串。省略时返回完整正文。"
	}
	if key == "wireguard_client" {
		return "选择此入站内的 WireGuard 客户端公钥（标准 Base64，按 URL 编码），仅导出该设备的配置。"
	}
	if path == "/api/v1/client-connections" {
		switch key {
		case "since":
			return "RFC3339；默认最近 24 小时；until 必须晚于 since，窗口最多 32 天。"
		case "until":
			return "RFC3339；默认当前时间；与 since 的窗口最多 32 天。"
		case "node_order":
			return "重复 node_order 参数传入真实节点 ID 数组；仅影响同一授权范围内的排序。"
		case "cursor":
			return "仅 group_by=ip 可用；使用响应 next_cursor 并保留筛选、目标和排序。"
		case "before":
			return "普通记录按正整数 ID 向前分页；group_by=ip 使用 cursor，不能带 before。"
		case "sync":
			return "显式 true 请求现有同步流程；即使 GET 仍按管理行为授权。"
		}
	}
	if key == "instance_id" {
		return "main 或实际 shr_... 实例；不得猜测或混用用户实例。"
	}
	if key == "cursor" || key == "before" {
		return "按响应游标翻页，保持原筛选和资源目标。"
	}
	if key == "limit" {
		return "结果数量；各接口按约束限制，非页码。"
	}
	return "可选筛选；时间使用带时区 RFC3339，+ 须 URL 编码。"
}
func (g *generator) schema(expr ast.Expr, pkg string) object {
	switch e := expr.(type) {
	case *ast.StarExpr:
		s := g.schema(e.X, pkg)
		return object{"anyOf": []any{s, object{"type": "null"}}}
	case *ast.ArrayType:
		return object{"type": "array", "items": g.schema(e.Elt, pkg)}
	case *ast.MapType:
		return object{"type": "object", "additionalProperties": g.schema(e.Value, pkg)}
	case *ast.InterfaceType:
		return object{}
	case *ast.SelectorExpr:
		if source(e) == "time.Time" {
			return object{"type": "string", "format": "date-time"}
		}
		return g.named(source(e))
	case *ast.Ident:
		switch e.Name {
		case "string":
			return object{"type": "string"}
		case "bool":
			return object{"type": "boolean"}
		case "int", "int64", "uint64", "uint16", "int32":
			return object{"type": "integer"}
		case "float32", "float64":
			return object{"type": "number"}
		case "any":
			return object{}
		}
		return g.named(pkg + "." + e.Name)
	case *ast.StructType:
		props := object{}
		for _, f := range e.Fields.List {
			if len(f.Names) == 0 {
				embedded := g.schema(f.Type, pkg)
				if ref, ok := embedded["$ref"].(string); ok {
					if m, ok := g.schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(object); ok {
						for k, v := range m["properties"].(object) {
							props[k] = v
						}
					}
				}
				continue
			}
			if f.Tag == nil {
				continue
			}
			tag, _ := strconv.Unquote(f.Tag.Value)
			name := strings.Split(reflect.StructTag(tag).Get("json"), ",")[0]
			if name == "" || name == "-" {
				continue
			}
			field := g.schema(f.Type, pkg)
			if name == "revision" || name == "version" {
				field["description"] = "并发校验标识；编辑时回传最新读取值；不在界面展示内部编号。"
			}
			if name == "content" {
				field["description"] = "完整内核配置；Key 可原位保留脱敏占位符。省略 content 不修改，显式空字符串提交清空并接受内核校验；并发标识必需。"
			}
			g.annotateField(name, field)
			props[name] = field
		}
		return object{"type": "object", "properties": props, "additionalProperties": false}
	}
	return object{}
}
func (g *generator) named(name string) object {
	key := strings.ReplaceAll(name, ".", "_")
	if _, ok := g.schemas[key]; ok {
		return object{"$ref": "#/components/schemas/" + key}
	}
	m, ok := g.models[name]
	if !ok {
		return object{}
	}
	g.schemas[key] = object{}
	g.schemas[key] = g.schema(m.expr, m.pkg)
	g.annotateModel(name, g.schemas[key].(object))
	if s, ok := g.schemas[key].(object); ok && s["type"] == "string" {
		enums := []string{}
		prefix := strings.Split(name, ".")[0] + "."
		for c, v := range g.constants {
			if strings.HasPrefix(c, prefix) && (name == "core.APIKeyMode" && strings.HasPrefix(c, "core.APIKeyRead")) {
				enums = append(enums, v)
			}
		}
		sort.Strings(enums)
		if name == "core.DashboardProbeOutcome" {
			enums = []string{string(core.DashboardProbeReachable), string(core.DashboardProbeUnreachable), string(core.DashboardProbeInconclusive)}
			s["description"] = "inconclusive 表示未取得有效测量，不代表不可达或丢包。"
		}
		if name == "core.Engine" {
			enums = []string{"mihomo", "xray", "sing-box", "ss-rust"}
		}
		if name == "core.Action" {
			for c, v := range g.constants {
				if strings.HasPrefix(c, "core.Action") {
					enums = append(enums, v)
				}
			}
			sort.Strings(enums)
		}
		if name == "core.TaskStatus" {
			enums = []string{"pending", "running", "succeeded", "failed", "canceled"}
		}
		if name == "core.Role" {
			enums = []string{"admin", "user"}
		}
		if name == "core.Permission" {
			for c, v := range g.constants {
				if strings.HasPrefix(c, "core.Permission") {
					enums = append(enums, v)
				}
			}
			sort.Strings(enums)
		}
		if len(enums) > 0 {
			s["enum"] = enums
		}
	}
	return object{"$ref": "#/components/schemas/" + key}
}

func commonResponses() object {
	result := object{}
	for status, description := range map[string]string{"400": "参数或业务校验失败", "401": "凭据无效、停用、到期、撤销或创建者失效", "403": "模式、权限、来源或资源授权拒绝", "404": "资源不存在或不可见", "409": "并发变更或状态冲突；重新读取并保留草稿", "429": "限流；按 Retry-After 有限等待", "500": "内部错误；记录 X-Request-ID 或 request_id", "422": "配置内容无法处理（unprocessable_entity）", "502": "上游服务请求失败（bad_gateway）", "504": "上游操作超时（gateway_timeout）；重新读取状态后再决定是否重试"} {
		headers := object{"X-Request-ID": object{"description": "面板生成的排错标识，可与 JSON 的 request_id 核对。", "schema": object{"type": "string"}}}
		if status == "429" {
			headers["Retry-After"] = object{"description": "认证或注册限流的剩余等待秒数，向上取整。其他繁忙响应可能省略。", "schema": object{"type": "integer", "minimum": 1}}
		}
		result["error"+status] = object{"description": description, "headers": headers, "content": object{"application/json": object{"schema": object{"$ref": "#/components/schemas/APIError"}, "example": object{"error": description, "request_id": "req_0123456789abcdef"}}}}
	}
	return result
}
func (g *generator) infer(expr ast.Expr, pkg string, vars map[string]model) object {
	switch e := expr.(type) {
	case *ast.Ident:
		if m, ok := vars[e.Name]; ok {
			return g.schema(m.expr, m.pkg)
		}
		if e.Name == "true" || e.Name == "false" {
			return object{"type": "boolean"}
		}
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			return object{"type": "string"}
		}
		return object{"type": "number"}
	case *ast.CompositeLit:
		if _, ok := e.Type.(*ast.MapType); ok {
			props := object{}
			for _, elt := range e.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					if key, ok := literal(kv.Key); ok {
						props[key] = g.infer(kv.Value, pkg, vars)
					}
				}
			}
			return object{"type": "object", "properties": props}
		}
		return g.schema(e.Type, pkg)
	case *ast.CallExpr:
		name := source(e.Fun)
		parts := strings.Split(name, ".")
		for _, p := range []string{"store", "api", "core"} {
			if fn, ok := g.funcs[p+"."+parts[len(parts)-1]]; ok && fn.decl.Type.Results != nil && len(fn.decl.Type.Results.List) > 0 {
				return g.schema(fn.decl.Type.Results.List[0].Type, p)
			}
		}
	}
	return object{}
}
func (g *generator) example(schema object, depth int) any {
	if depth > 6 {
		return nil
	}
	if ref, ok := schema["$ref"].(string); ok {
		if resolved, ok := g.schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(object); ok {
			value := g.example(resolved, depth+1)
			if ref == "#/components/schemas/core_AgentGeo" {
				if fields, ok := value.(object); ok {
					// Geo fields are optional; omit values truncated by the
					// example depth limit rather than emitting null.
					for name, field := range fields {
						if field == nil {
							delete(fields, name)
						}
					}
				}
			}
			return value
		}
	}
	if choices, ok := schema["anyOf"].([]any); ok && len(choices) > 0 {
		return g.example(choices[0].(object), depth+1)
	}
	switch schema["type"] {
	case "object":
		result := object{}
		if properties, ok := schema["properties"].(object); ok {
			for name, property := range properties {
				// Ordinary task examples do not belong to a forwarding operation
				// or supply a compare-and-set baseline for TCP tuning.
				if name == "forward_operation_id" || name == "forward_chain" || name == "expected_tcp_parameters" {
					continue
				}
				value := g.example(property.(object), depth+1)
				if name == "id" {
					value = "resource_example"
				}
				if name == "content" {
					value = "mixed-port: 21001"
				}
				if name == "name" {
					value = "example"
				}
				result[name] = value
			}
		}
		return result
	case "array":
		if items, ok := schema["items"].(object); ok {
			return []any{g.example(items, depth+1)}
		}
		return []any{}
	case "integer", "number":
		return 1
	case "boolean":
		return false
	case "string":
		if schema["format"] == "date-time" {
			return "2026-11-10T12:00:00Z"
		}
		if values, ok := schema["enum"].([]string); ok && len(values) > 0 {
			return values[0]
		}
		return "example"
	}
	return nil
}

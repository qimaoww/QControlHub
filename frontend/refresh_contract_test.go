package frontend

import (
	"strings"
	"testing"
)

// These contracts follow the shipped runtime. The classic shell's DOM and
// request orchestration must not stand in for native refresh behavior.
func TestRefreshPathsUseStableViewsAndScopedCoordinators(t *testing.T) {
	contracts := map[string][]string{
		"analytics/app.js": {
			"const bound = state.session, data = state.data, reader = sessionReads(bound);",
			"isCurrent: () => state.session === bound && !lifetime.signal.aborted",
			"routeAbort?.abort();",
			"const signal = routeAbort.signal, epoch = ++routeEpoch;",
			"signal: options.signal || signal",
			"current: () => !signal.aborted && epoch === routeEpoch && Boolean(state.session)",
			"const epoch = routeEpoch, read = pageRefresh;",
			"if (epoch === routeEpoch && error.name !== 'AbortError')",
			"if (pending || refreshButton.disabled) return;",
			"if (context.current())",
			"motion?.resetPage(stage)",
			"if (pending) { announce(",
			"if (dirty && !await confirm(",
			"if (attempt !== navigation) return;",
			"state.session = null;",
			"state.data = {};",
			"watch.stop();",
			"box.close()",
			"box.addEventListener(\"close\", () => resolve(false)",
			"lifetime.abort(); routeAbort?.abort(); watch.stop();",
		},
		"modules/poller.js": {
			"if (work)", "return coalesce ? work : Promise.resolve()",
			"if (!enabled || !active() || epoch !== generation || waiting()) return",
			"stop() { enabled = false; generation++; cancelTimer(); queued = false; }",
			"if (!enabled || work || !active()) return", "!(visibleSignal && document.hidden)",
			"visibleSignal.addEventListener('abort', stop", "if (document.hidden) { cancelTimer(); queued = false; }",
		},
		"modules/read-coordinator.js": {
			"readers: new Set()", "if (!entry.readers.size)",
			"if (controller.signal.aborted) throw canceled()",
			"readers.map(() => structuredClone(value))",
		},
		"modules/account-request.js": {
			"headers[\"X-QControlHub-CSRF\"] = session.csrf_token",
			"credentials: \"same-origin\", cache: \"no-store\"",
			"{ isLogin: path === \"/auth/login\", isCurrent, onUnauthorized",
		},
		"modules/errors.js": {
			"if (!isCurrent()) throw Object.assign(new DOMException(\"账号已切换\", \"AbortError\"), {intentionalCancellation:true})",
			"options?.signal?.aborted",
		},
		"analytics/live-dom.js": {
			"export function patch(current, fresh)",
			"if (current.data !== fresh.data) current.data = fresh.data",
			"if (current.getAttribute(attr.name) !== attr.value)",
			"if (control) return current;",
			"current.tagName === 'DETAILS' && attr.name === 'open'",
			"const keyed = new Map(",
			"current.moveBefore(child, current.childNodes[index] || null)",
			"current.childNodes[index] !== child",
			"export function poll(ctx, run, delay = 2000)",
			"isActive: () => ctx.current()",
			"visibleSignal: ctx.signal",
			"coalesce: false",
			"poller.defer(error)",
		},
		"analytics/nodes.js": {
			"if (!ctx.current() || sequence !== loadSequence) return;",
			"if (dragging.active()) return;",
			"patch(results.firstElementChild,fresh)",
			"dialogUpdates.forEach(update => update())",
			"monitor.table(shown)",
			"poll({ ...ctx, onRefreshError: failedRefresh }",
			"if ([401,403,404].includes(error.status)",
			"clearFleet();", "agents = [];\n    history.observe([]);\n    draw(true)",
			"'data-ip-family':row.cls,'data-refresh-key':row.cls",
		},
		"analytics/node-monitor.js": {
			"'data-refresh-key':a.id",
			"'data-refresh-key':'detail-'+a.id",
		},
		"analytics/client-access.js": {
			"if (!ctx.current() || signal?.aborted || sequence !== readSequence) return;",
			"patch(result, node('div'",
			"row.key = clientAccessRecordKey(entry, item)",
			"card.dataset.refreshKey = group.agent_id",
			"entryRead.load()",
			"ctx.setDirty(true)",
		},
		"analytics/observability.js": {
			"createPoller({", "readCoreLogWindow(ctx.api, params",
			"previous: entries", "filterCoreLogEntries(entries, filters)",
			"ctx.signal.addEventListener(\"abort\"", "serial === revision",
			"if (page && anchor)", "刷新失败，保留上次数据",
		},
		"analytics/dashboard.js": {
			"export function createTelemetryStore(", "'/agents?view=dashboard'",
			"if (!ctx.current() || requests.get(key) !== controller) return;",
			"AbortSignal.any([ctx.signal, controller.signal])",
			"readings.delete(key); states.set(key, \"denied\")",
			"const changed = !sameReadValue(readings.get(key), value)", "if (changed) readings.set(key, value)",
			`if (changed || key === "agents") onSuccess?.(key, readings.get(key))`,
		},
		"analytics/operations.js": {
			"export async function dashboardPage(ctx)", "export async function topologyPage(ctx)",
			"hostController?.paint({ m, history: panelHistory, status })",
			"if (status === \"denied\") panelHistory = [];",
			"createLiveCells()", "createTrafficStage(", "createEdgeTelemetryController(",
			`read("traffic", query("/traffic-usage", { month, view: "dashboard" }), true)`,
			`sources.push(["traffic", query("/traffic-usage", { month, view: "dashboard" })])`,
			`sources.push([key, query("/traffic-usage", { month: item, view: "dashboard" })])`,
			"can(\"panel-metrics.read\")", "\"/panel-metrics\"",
			"orderNodesBySavedOrder(",
			"rowKey: row => row.taskID",
			"taskRead.stop();", "await taskRead.load({signal: request.signal})",
			"if (tasks && request.current()) ctx.state.data.taskFilters = values;",
			"view:taskTable, clear:() => draw([])", "visibleSignal: signal",
			"startPagePoller({ ...ctx, current: () => ctx.current() && !pollingDenied }",
			"() => taskRead.load({background:true}), pollDelay)",
		},
		"analytics/loading.js": {
			"const current = expected => ctx.current() && active() && expected === generation;",
			"const expected = ++generation;", "if (callerSignal) signals.push(callerSignal);",
			"if (!current(expected) || signal.aborted) return;\n      apply(value);",
			"if (signal.aborted || background)", "at(150,", "at(800,",
			"timers.forEach(clearTimeout)", "group?.reads.delete(read)",
			"if ([401, 403, 404].includes(error.status)) { ready = false; clear(); }",
			"（保留上次数据）",
		},
		"analytics/dashboard-panel.js": {
			"patch(headBadges,", "lastRenderSignature", "observedWidth",
			"采样已过期", "刷新失败", "if (renderSignature === lastRenderSignature) return;",
		},
		"analytics/traffic.js": {
			"createPoller({", "bindNodeOrdering(ctx, results",
			"if (!ctx.current() || signal.aborted || expected !== readSequence)",
			"!dragging.active() && !document.querySelector('dialog.a-dialog[open]')",
			"readController?.abort(); poller.stop();",
			"details.update(policy, byID.get(policy.agent_id))",
			"[401, 403, 404].includes(error.status)",
			"delete data.analyticsTrafficSnapshot",
			"trafficRateForDisplay(", "'auto_block'", "刷新失败，保留上次数据",
		},
		"analytics/traffic-table.js": {
			"if (card) patch(card, fresh)", "else patch(old, next)",
		},
	}
	for path, markers := range contracts {
		content := string(mustReadFrontendFile(t, path))
		for _, marker := range markers {
			if !strings.Contains(content, marker) {
				t.Errorf("%s native refresh contract is missing %q", path, marker)
			}
		}
	}
}

func TestPanelReadsAndNodeRegionsAvoidPerRenderRequests(t *testing.T) {
	app := string(mustReadFrontendFile(t, "analytics/app.js"))
	if !strings.Contains(app, "can('settings.read') && !state.data.settings") {
		t.Error("the native shell must reuse the current account's settings across route changes")
	}
	if !strings.Contains(app, "state.data = {};") {
		t.Error("authorization and login changes must invalidate the shell's account data")
	}
	// Overview is owned and polled by the dashboard, not refetched by every
	// shell render. Cache TTLs in the retired shell are no longer its contract.
	if strings.Contains(app, "api('/overview')") || strings.Contains(app, `api("/overview")`) {
		t.Error("the native shell must not fetch dashboard data for unrelated routes")
	}
	regions := string(mustReadFrontendFile(t, "analytics/node-region.js"))
	for _, marker := range []string{
		"geoRegionDetails(agent?.labels?.region_code) || geoRegionDetails(agent?.region_code)",
		"Object.hasOwn(agent, 'region_code')",
		"ctx.state.data.agentRegions ||= new Map()",
		"let entry = cache.get(key)", "cache.set(key, entry)",
		"ctx.api(`/agents/${pathID(agent.id)}/region`)",
		"ctx.current() && flag.isConnected",
		"if (cache.get(key) === entry) cache.delete(key)",
	} {
		if !strings.Contains(regions, marker) {
			t.Errorf("native region cache is missing %q", marker)
		}
	}
}

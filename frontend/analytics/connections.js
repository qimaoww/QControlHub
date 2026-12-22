import { beginRead } from './loading.js';
import { resourceField } from './resource-picker.js';
import { allEngines } from "../modules/runtime-defaults.js";
import { bindPreferenceFields } from "./preferences.js";
import { createConnectionCache, sameConnectionValue } from "../modules/client-connection-cache.js";
import { requestCoreLogJSON as boundedRead } from "../modules/core-log-read.js";
import { createPoller, createMetadataReader } from "../modules/poller.js";
import { defaultConnectionFilters, connectionQuery, connectionLocationLabel } from "../modules/client-connection-model.js";
import { savedNodeOrder, orderNodesBySavedOrder } from "../modules/node-order.js";
import { geoRegionDetails } from "../modules/region-model.js";
import { redactDiagnostic } from "../modules/errors.js";
import { node, button, actions, stack, copyText, field, badge, muted, formData } from "./ui.js";
import { summaryStrip } from "./summary-strip.js";
import { observationTable, observationFilters } from "./observability-table.js";
import { formatDate as date, panelTimeZone } from "./appearance.js";
import { connectionSources } from "./source-status.js";
import { nodeName, nodeDialogContext, regionFlag } from "./node-region.js";

const connectionPollDelay = 10_000;
// Wait for the local cache transaction before reload-sensitive boundaries
// finish without letting stalled storage freeze the interface indefinitely.
async function settleCache(operation, limitMs = 250) {
  let timeout;
  try {
    await Promise.race([operation, new Promise(resolve => { timeout = setTimeout(resolve, limitMs); })]);
  } finally { clearTimeout(timeout); }
}
const groupKeys = new WeakMap();
const connectionKey = record => {
  let key = groupKeys.get(record);
  if (!key) { key = JSON.stringify([record.agent_id, record.engine, record.client_ip]); groupKeys.set(record, key); }
  return key;
};
export function mergeConnectionUpdate(previous, update) {
  if (!update.delta) return update;
  if (!previous || !Array.isArray(update.record_keys)) throw new Error("结果需要重新读取，请重试。");
  if (!update.records.length && previous.records.length === update.record_keys.length &&
      previous.records.every((record, index) => connectionKey(record) === update.record_keys[index])) {
    return { ...update, delta: false, records: previous.records };
  }
  const records = new Map(previous.records.map(record => [connectionKey(record), record]));
  for (const record of update.records) records.set(connectionKey(record), record);
  const next = update.record_keys.map(key => records.get(key));
  if (next.some(record => !record)) throw new Error("结果需要重新读取，请重试。");
  return {...update, delta: false, records: next};
}

const engineName = value => ({ mihomo: "Mihomo", xray: "Xray", "sing-box": "sing-box", "ss-rust": "SS-Rust" })[value] || value;

export async function connectionsPage(ctx) {
  const data = ctx.state.data;
  const cache = data.analyticsConnectionCache ||= createConnectionCache();
  let scopeReady = false, pollingSuspended = false;
  const scopePending = ctx.connectionScope || boundedRead(ctx.api, "/client-connections?scope_only=true", { signal: ctx.signal });
  const scopeRestore = scopePending.then(verified => cache.restore(verified.scope, () => ctx.current() && !scopeReady));
  void scopeRestore.catch(() => {});
  const timeZone = panelTimeZone(), timeZoneKey = timeZone || Intl.DateTimeFormat().resolvedOptions().timeZone;
  const currentFilters = () => defaultConnectionFilters(Date.now(), timeZone);
  if (data.analyticsConnectionTimeZone !== timeZoneKey) {
    data.analyticsConnectionFilters = currentFilters();
    data.analyticsConnectionTimeZone = timeZoneKey;
  }
  let filters = data.analyticsConnectionFilters;
  let initializing = true, queryTouched = false;
  let initialOrder = ctx.connectionNodeOrder, nodeOrderReady = false;
  const initialNodeOrder = initialOrder || boundedRead(ctx.api, "/preferences/node-order", { signal: ctx.signal });
  void initialNodeOrder.catch(() => {});
  const absentLocations = new Map();
  // Filter changes can share the route's pending order read. Once settled,
  // later refreshes continue to read the current authenticated preference.

  let dismissReadFailure;
  let sources = [], result = null, loading = true, reading = false, failures = 0, forcePending = false, controller, serial = 0, cursor = "", cursors = [], nextCursor = "", nodeOrder = savedNodeOrder();
  const status = muted(""), summary = summaryStrip([["ips","独立 IP"],["flows","观测连接"],["sources","采集节点"],["warnings","需关注"]]);
  const collection = connectionSources(ctx);
  const view = observationTable(["客户端来源 IP", "国家 / 地区", "节点", "内核", "入站端口", "观测时间"], "客户端来源 IP 明细", "data-connection-row", { keepHeader: true, onOpen:showDetails });
  const previous = button("上一页", () => { const target = cursors.at(-1); if (target !== undefined) void load({ target, history: cursors.slice(0, -1) }); });
  const next = button("下一页", () => { if (nextCursor) void load({ target: nextCursor, history: [...cursors, cursor] }); });
  const page = muted("");
  const period = node("input", { type: "hidden", name: "period", value: filters.period });
  const segments = node("div", { className: "a-view-control", role: "group", "aria-label": "查询范围" },
    [["day", "今日"], ["month", "本月"]].map(([value, label]) => button(label, () => {
      controls.elements.date.value = currentFilters().date;
      period.value = value;
      const saved = { date: controls.elements.date.value, period: value, time_mode: value === "day" ? "today" : "month" };
      if (value === "day") { controls.elements.include_non_public.checked = false; saved.include_non_public = false; }
      preferenceFields.save(saved);
      changed();
    }, { "data-period": value })));
  const mobileFilters = observationFilters("connection-secondary-filters", [
    resourceField("节点", "agent_id", filters.agent_id, { options: [["", "全部节点"], ...(filters.agent_id ? [[filters.agent_id, "正在读取…"]] : [])] }),
    resourceField("国家 / 地区", "country_code", filters.country_code, { searchLabel: "搜索国家 / 地区", options: [["", "全部国家 / 地区"], ...(filters.country_code ? [[filters.country_code, geoRegionDetails(filters.country_code)?.name || filters.country_code]] : [])] }),
    field("内核", "engine", filters.engine, { options: [["", "全部内核"], ...allEngines.map(value => [value, engineName(value)])] }),
    field("日期", "date", filters.date, { type: "date", required: true }), segments,
    button("重置", () => {
      const cleared = { agent_id: "", engine: "", client_ip: "", country_code: "", include_non_public: false };
      for (const name of ["agent_id", "engine", "client_ip", "country_code"]) controls.elements[name].value = "";
      controls.elements.include_non_public.checked = false;
      preferenceFields.save(cleared);
      changed();
    })], () => [filters.agent_id, filters.engine, filters.country_code].filter(Boolean).length);
  const toolbar = node("div", { className: "a-connection-toolbar" },
    field("客户端来源 IP", "client_ip", filters.client_ip, { type: "search", placeholder: "搜索来源 IP" }),
    mobileFilters.toggle, mobileFilters.group);
  const controls = node("form", { className: "a-connection-filters" }, period,
    node("div", { className: "a-summary-toolbar" }, summary.element, toolbar),
    node("div", { className: "a-connection-aux" },
      collection.trigger,
      field("包含非公网地址", "include_non_public", filters.include_non_public === "true", { type: "checkbox", role: "switch" }),
      muted("基于内核日志观测（不代表实时在线会话）"), status));
  mobileFilters.update();
  function scopeLabel(separator = " ") { return filters.date + separator + (filters.period === "month" ? "所在月份" : "当天"); }
  function updateRegions() {
    const select = controls.elements.country_code, value = filters.country_code || "";
    // A pending/failed query has no new country list yet. Keep its selected
    // filter available until an authoritative response can replace it.
    const regions = ([...new Set([...(result?.country_codes || []), ...(value ? [value] : [])])]).map(geoRegionDetails).filter(Boolean).sort((a, b) => a.name.localeCompare(b.name, "zh-CN"));
    const signature = JSON.stringify(regions.map(region => region.code));
    if (select.dataset.options !== signature) {
      select.replaceChildren(node("button", { type: "button", tabindex: "-1" }, node("selectedcontent")), node("option", { value: "" }, "全部国家 / 地区"),
        ...regions.map(region => node("option", { value: region.code }, node("span", { className: "a-connection-region" }, regionFlag(region, true), node("span", {}, region.name)))));
      select.dataset.options = signature;
    }
    select.value = regions.some(region => region.code === value) ? value : "";
    select.title = geoRegionDetails(select.value)?.name || "全部国家 / 地区";
  }
  const metadata = createMetadataReader(ctx.api);
  let nodeDirectory = new Map(), directoryPending = false, directoryReadAt = -Infinity;
  function sourceAgent(id, name) {
    const agent = nodeDirectory.get(id);
    return {...agent, id, name:name || agent?.name || id};
  }
  async function readDirectory() {
    if (!ctx.can('agents.read') || directoryPending || Date.now() - directoryReadAt < 30000) return;
    directoryPending = true;
    try {
      const agents = await metadata.read('/agents', {signal:ctx.signal});
      if (!ctx.current() || !Array.isArray(agents)) return;
      nodeDirectory = new Map(agents.map(agent => [agent.id,agent]));
    } catch (error) {
      if (!ctx.current()) return;
      if (![401,403].includes(error.status)) return;
      nodeDirectory.clear();
    } finally { directoryPending = false; directoryReadAt = Date.now(); }
    paintedRecords = null; updateSources(); paint();
  }
  function updateSources() {
    const select = controls.elements.agent_id, value = filters.agent_id || "";
    const ordered = orderNodesBySavedOrder(sources.map(source => ({ ...source, id: source.agent_id })), nodeOrder);
    const available = new Set(ordered.map(source => source.agent_id));
    const options = ordered.map(source => { const a = sourceAgent(source.agent_id, source.agent_name); return [a.id, a.name, a.status, a.region_code, a.labels?.region_code]; });
    if (value && !ordered.some(source => source.agent_id === value)) options.push([value, "所选节点不可用"]);
    const signature = JSON.stringify(options);
    if (select.dataset.options !== signature) {
      select.replaceChildren(node("button", { type: "button", tabindex: "-1" }, node("selectedcontent")), node("option", { value: "" }, "全部节点"), ...options.map(([id, name, state]) => node("option", { value: id, "data-status":state }, available.has(id) ? nodeName(ctx, sourceAgent(id,name)) : name)));
      select.dataset.options = signature;
    }
    select.value = value;
  }
  function address(ip) {
    const parts = ip.split(":");
    const family = parts.length > 1 ? "IPv6" : "IPv4";
    return node("span", { className: "a-connection-address" },
      node("span", { className: "a-connection-family", "data-family": family }, family),
      node("code", { dir: "ltr" }, parts.flatMap((part, i) => i ? [":", node("wbr"), part] : [part])));
  }
  function locationCell(record) {
    const region = !record.location?.non_public && geoRegionDetails(record.location?.country_code);
    return node("span", { className: "a-connection-region" }, region && regionFlag(region, true), connectionLocationLabel(record.location));
  }
  let detailBox, detailKey;
  function observedPorts(record) {
    return [...new Set((record.endpoints?.length ? record.endpoints : [record]).map(endpoint => endpoint.local_port || 0))]
      .sort((a, b) => a - b).map(port => port || "—").join(" · ");
  }
  function showDetails(record) {
    if (detailBox?.open) return;
    const agent = sourceAgent(record.agent_id, record.agent_name), ports = observedPorts(record);
    const ip = record.client_ip;
    const copy = button("复制", async () => {
      try { await copyText(ip, () => box.open && ctx.current()); if (box.open) ctx.announce("已复制 IP 地址", "ok"); }
      catch (error) { if (box.open) ctx.announce(error.message, "error"); }
    }, { glyph: "copy" });
    const facts = [["来源地区", locationCell(record)], ["观测节点", nodeName(ctx, agent)],
      ["命中内核", badge(engineName(record.engine))], ["入站端口", node("code", {}, ports)],
      ["首次观测", date(record.first_seen)], ["最近观测", date(record.last_seen)]];
    const box = nodeDialogContext(ctx, agent).dialog("连接观测详情", stack(
      node("div", { className: "a-connection-ip-card" }, address(ip), copy),
      node("dl", { className: "a-panel-facts" }, facts.map(([name, value]) => node("div", {}, node("dt", {}, name), node("dd", {}, value)))),
      actions(button("关闭", () => box.close(), { tone: "primary" }))), { surface: "a-connection-dialog" });
    detailBox = box; detailKey = connectionKey(record);
  }
  ctx.signal.addEventListener("abort", () => detailBox?.close(), { once: true });
  function recentObservation(record) {
    const value = record.last_seen;
    const absolute = date(value);
    const calendarDay = filters.date.split("-").map(Number).join("/");
    const compact = filters.period === "day" && absolute.startsWith(calendarDay + " ") ? absolute.slice(calendarDay.length + 1) : absolute;
    return node("time", { datetime: value, title: `最近 ${absolute} · 首次 ${date(record.first_seen)}` }, compact);
  }
  let paintedRecords, paintedSettings;
  function paint() {
    mobileFilters.update();
    updateRegions();
    const records = result?.records || [], reportSources = result?.sources || [];
    const confirmed = result && !result.preview;
    const warnings = collection.update(confirmed ? reportSources : null, sourceAgent, scopeLabel(" · "));
    summary.element.toggleAttribute("data-attention", Boolean(warnings));
    summary.update(confirmed ? {ips:result.ips, flows:result.flows, sources:reportSources.length, warnings} : {});
    for (const segment of segments.children) segment.setAttribute("aria-pressed", String(segment.dataset.period === period.value && controls.elements.date.value === currentFilters().date));
    if (result?.preview) status.textContent = "结果待更新";
    if (detailBox?.open && !records.some(record => connectionKey(record) === detailKey)) detailBox.close();
    if (!result || paintedRecords !== records || paintedSettings !== data.settings || globalThis.getSelection?.()?.isCollapsed === false) {
      paintedRecords = globalThis.getSelection?.()?.isCollapsed === false ? null : records; paintedSettings = data.settings;
      view.update(records, record => {
        const agent = sourceAgent(record.agent_id, record.agent_name);
        return [address(record.client_ip), locationCell(record), nodeName(ctx, agent), badge(engineName(record.engine)),
          node("code", {}, observedPorts(record)), recentObservation(record)];
      }, result ? "暂无记录" : "读取失败，请重试", connectionKey, undefined, false, !result && loading);
    }
    page.textContent = result ? `第 ${cursors.length + 1} 页 · 本页 ${records.length} 条` : "";
    previous.disabled = !cursors.length; next.disabled = !nextCursor;
  }
  async function load({ target = "", history = [], force = false, changedScope = false, verifiedRestore = false, background = false } = {}) {
    if (force && scopeWatch.waiting()) return;
    void readDirectory();
    if (force && forcePending || reading && !changedScope && target === cursor) return;
    reading = true;
    if (force) forcePending = true;
    controller?.abort(); controller = new AbortController();
    const signal = controller.signal, revision = ++serial;
    const current = () => ctx.current() && !signal.aborted && serial === revision;
    loading = true;
    if (force && result && !result.preview) status.textContent = "上次结果 · 待更新";
    const finish = beginRead(ctx, '客户端连接', view.root, {signal, background});
    try {
      if (!current()) return;
      // Refresh the same account preference used by the node page; the API
      // controls ordering before applying its signed pagination cursor.
      if (force || initialOrder || !nodeOrderReady) {
        const pendingOrder = !force && (initializing ? initialNodeOrder : initialOrder); initialOrder = null;
        const order = await (pendingOrder || boundedRead(ctx.api, "/preferences/node-order", { signal }));
        if (!current()) return;
        if (!sameConnectionValue(nodeOrder, order.ids)) { target = ""; history = []; changedScope = true; }
        nodeOrder = order.ids; nodeOrderReady = true;
      }
      const params = connectionQuery(filters, target, nodeOrder, timeZone), key = params.toString();
      const observedAt = performance.timeOrigin + performance.now();
      const entry = scopeReady && cache.get(key), cached = Array.isArray(entry?.result?.country_codes) ? entry : null;
      const restoring = changedScope || target !== cursor;
      if (restoring) { result = cached?.result || (scopeReady ? cache.preview(params) : null); cursor = target; cursors = history; nextCursor = result?.next_cursor || ""; }

      if (!result) status.textContent = "";
      paint();
      if (verifiedRestore && cached?.historical && cached.fresh && result === cached.result) {
        // Scope already checked this route. Keep the sealed page responsive
        // and let the next authenticated poll confirm late observations.
        status.textContent = "已读取 · " + scopeLabel();
        return;
      }
      // A restored page is authorized, but not yet confirmed current. Keep
      // this distinction in the existing status slot, not a loading banner.
      if (restoring && result && !result.preview) status.textContent = "上次结果 · 待更新";
      const sync = new URLSearchParams(params);
      sync.set("sync", "true");
      if (cached?.result.sync_token) sync.set("sync_token", cached.result.sync_token);
      let etag = "";
      const path = () => `/client-connections?${sync}&locations=cached`;
      const onResponse = response => { etag = response.headers?.get("ETag") || ""; };
      let response = await boundedRead(ctx.api, path(), {
        signal, onResponse,
        ...(cached?.etag ? { conditional: { etag: cached.etag, value: cached.result } } : {}),
      });
      if (!current()) return;
      if (cache.scope && response.cache_scope !== cache.scope) {
        cache.clear(); result = null; sources = []; nextCursor = "";
      }
      // A group can enter this cursor page after another group disappears.
      // Re-read the bounded page when no local baseline contains that group.
      if (response.delta) {
        const known = new Set([...(cached?.result.records || []), ...response.records].map(connectionKey));
        if (response.record_keys?.some(key => !known.has(key))) {
          sync.delete("sync_token");
          response = await boundedRead(ctx.api, path(), { signal, onResponse });
        }
      }
      if (!current()) return;
      const previousResult = cached && cached.result.cache_scope === response.cache_scope ? cached.result : null;
      let fresh = mergeConnectionUpdate(previousResult, response);
      // Deferred geography is extra data for the exact record. Preserve its
      // retry time only while the server's geography still agrees.
      if (previousResult && fresh.records !== previousResult.records) {
        const before = new Map(previousResult.records.map(record => [connectionKey(record), record]));
        fresh = { ...fresh, records: fresh.records.map(record => {
          const prior = before.get(connectionKey(record));
          return prior?.location_retry_at && !record.location_retry_at && sameConnectionValue(record.location, prior.location)
            ? { ...record, location_retry_at: prior.location_retry_at } : record;
        }) };
      }
      // A successful history response includes every accessible selected node,
      // even when that node has no logs. Failed reads never enter this path.
      if (filters.agent_id && Array.isArray(fresh.sources) && !fresh.sources.some(source => source.agent_id === filters.agent_id)) {
        controls.elements.agent_id.value = ''; preferenceFields.save({ agent_id: '' });
        changed(); return;
      }
      const fetchedAt = Date.now();
      cache.bind(fresh.cache_scope); scopeReady = true;
      const unchanged = fresh === previousResult || Boolean(previousResult && sameConnectionValue({ ...previousResult, sync_token: undefined, record_keys: undefined },
        { ...fresh, sync_token: undefined, record_keys: undefined }));
      cache.set(key, fresh, fetchedAt, { observedAt, etag, unchanged });
      dismissReadFailure?.();
      dismissReadFailure = undefined;
      failures = 0;
      if (pollingSuspended) { pollingSuspended = false; scopeWatch.start(); }
      result = fresh;
      cursor = target; cursors = history; nextCursor = result.next_cursor || "";
      if (!filters.agent_id) sources = result.sources || [];
      else sources = sources.length ? sources.map(source => result.sources?.find(value => value.agent_id === source.agent_id) || source) : result.sources || [];
      const previousSelection = cache.selection;
      cache.select({ filters: { ...filters }, cursor, cursors, nodeOrder, timeZoneKey, sources: sources.map(source => ({ agent_id: source.agent_id, agent_name: source.agent_name })) }, observedAt);
      if (fresh.cache_scope && (!unchanged || cache.selection !== previousSelection)) {
        updateSources(); paint();
        await settleCache(cache.flush());
        if (!current()) return;
      }
      status.textContent = "已读取 · " + scopeLabel();
      for (const [ip, retryAt] of absentLocations) if (retryAt <= Date.now()) absentLocations.delete(ip);
      const missing = result.records.filter(record => !record.location?.non_public && (!record.location?.country_code || record.location.country_code === "CN" && !record.location.province)
        && Date.now() >= Math.max(Date.parse(record.location_retry_at) || 0, absentLocations.get(record.client_ip) || 0));
      if (missing.length) {
        const locationQuery = new URLSearchParams(params);
        locationQuery.set("sync", "true");
        if (result.page_cursor) locationQuery.set("cursor", result.page_cursor);
        void boundedRead(ctx.api, `/client-connections?${locationQuery}&locations=only`, { signal }).then(enriched => {
          if (!current() || !result) return;
          if (enriched.cache_scope && cache.scope && enriched.cache_scope !== cache.scope) {
            cache.clear(); result = null; sources = []; nextCursor = "";
            ctx.announce("访问范围已变化，请刷新", "error"); updateSources(); paint(); return;
          }
          const locations = new Map(enriched.records.map(record => [connectionKey(record), record]));
          const records = result.records.map(record => {
            const match = locations.get(connectionKey(record));
            if (!match) return record;
            const retryAt = Date.parse(match.location_retry_at);
            if (Number.isFinite(retryAt) && retryAt > Date.now()) absentLocations.set(record.client_ip, retryAt);
            return { ...record, location: match.location, ...(match.location_retry_at ? { location_retry_at: match.location_retry_at } : {}) };
          });
          if (sameConnectionValue(records, result.records)) return;
          result = { ...result, records };
          result.country_codes = [...new Set([...(result.country_codes || []), ...result.records.filter(record => !record.location?.non_public).map(record => record.location?.country_code).filter(Boolean)])].sort();
          // This page has data outside the original ETag. Keep the sync
          // position for real changes, but do not validate it as that entity.
          cache.set(key, result, fetchedAt, { observedAt: observedAt + 0.001 }); paint();
        }).catch(failure => {
          if (!current() || failure.name === "AbortError") return;
          if ([401, 403, 404, 409].includes(failure.status)) {
            cache.clear(); result = null; sources = []; nextCursor = ""; updateSources(); paint();
          } else {
            const nextRead = Math.max(failure.retryAt || 0, Date.now() + connectionPollDelay);
            for (const record of missing) absentLocations.set(record.client_ip, nextRead);
          }
          ctx.announce(`属地更新失败：${redactDiagnostic(failure.message)}`, "error");
        });
      }
    } catch (failure) {
      if (!current() || failure.name === "AbortError") return;
      if ([401, 403, 404, 409].includes(failure.status)) { cache.clear(); result = null; sources = []; nextCursor = ""; }

      if (failure.status === 404 && filters.agent_id) {
        // The history permission can be narrower than agents.read. Verify
        // this target against the directory returned by the same history API.
        const rejected = filters.agent_id;
        paint();
        try {
          const directory = connectionQuery({...filters,agent_id:""}, "", nodeOrder, timeZone);
          directory.set("limit","1");
          directory.set("locations","cached");
          const authorized = await boundedRead(ctx.api, "/client-connections?" + directory, {signal});
          if (!current()) return;
          if (Array.isArray(authorized.sources) && !authorized.sources.some(source => source.agent_id === rejected)) {
            sources = authorized.sources;
            controls.elements.agent_id.value = "";
            preferenceFields.save({agent_id:""});
            changed();
            return;
          }
        } catch (directoryFailure) {
          if (!current()) return;
          failure = directoryFailure;
        }
      }
      if ((!result || result.preview) && ([408, 504, 524].includes(failure.status) || failure.code === "read_timeout")) {
        // There is no complete page to confirm. Focus and timer ticks must
        // not restart a timed-out month scan. A user read can resume polling.
        result = null; nextCursor = ""; pollingSuspended = true; scopeWatch.stop();
      }
      if ([401, 403].includes(failure.status)) {
        pollingSuspended = true;
        scopeWatch.stop();
      }
      scopeWatch.defer(failure);
      failures++;
      const message = result && !result.preview ? "更新失败，保留上次结果" : "读取失败，请重试";
      if (failures === 1 || !background) {
        dismissReadFailure?.();
        dismissReadFailure = ctx.announce(`${message}：${redactDiagnostic(failure.message)}`, "error");
      }
    } finally {
      finish();
      if (force) forcePending = false;
      if (current()) {
        reading = false; loading = false; updateSources(); paint();
      }
    }
  }
  function changed() {
    clearTimeout(timer); queryTouched = true;
    if (!controls.checkValidity()) return;
    filters = { ...formData(controls), include_non_public: controls.elements.include_non_public.checked ? "true" : "" };
    data.analyticsConnectionFilters = filters;
    void load({ changedScope: true });
  }
  let timer;
  controls.addEventListener("submit", event => { event.preventDefault(); clearTimeout(timer); changed(); });
  controls.addEventListener("change", () => { clearTimeout(timer); changed(); });
  for (const event of ['input', 'change']) controls.addEventListener(event, () => { queryTouched = true; }, { capture: true });
  controls.elements.client_ip.addEventListener("input", event => { clearTimeout(timer); controller?.abort(); serial++; if (!event.isComposing) timer = setTimeout(changed, 250); });
  controls.elements.client_ip.addEventListener("compositionend", () => { clearTimeout(timer); timer = setTimeout(changed, 250); });
  // A history confirmation revalidates the session and live grants itself.
  // Avoid a separate scope request on each polling tick.
  const scopeWatch = createPoller({
    visibleSignal: ctx.signal,
    isActive: () => ctx.current() && !initializing && !pollingSuspended,
    delay: () => Math.min(120_000, connectionPollDelay * 2 ** Math.min(failures, 4)),
    run: () => load({ target: cursor, history: cursors, background:true }),
  });
  window.addEventListener("focus", () => void scopeWatch.trigger(), { signal: ctx.signal });

  ctx.signal.addEventListener("abort", () => { controller?.abort(); clearTimeout(timer); scopeWatch.stop(); cache.flush(); }, { once: true });
  ctx.onRefresh(() => {
    metadata.retryDenied();
    return load({ target: cursor, history: cursors, force: true });
  });
  updateSources(); paint();
  // Mount usable filters while the first authenticated read is pending. The
  // table owns its busy state; unknown totals and sources are never success.
  async function initialize() {
    // Preferences select the query, ordering selects its cursor, and scope
    // gates only cached data. Start all three together and cap the cache wait.
    const restoration = settleCache(scopeRestore.then(() => { scopeReady = true; }, failure => {
      if ([401, 403, 404, 409].includes(failure.status)) throw failure;
      // Cache access stays closed. The history request verifies authority independently.
    }), 500);
    try {
      const [, order] = await Promise.all([preferenceFields.ready, initialNodeOrder, restoration]);
      if (!ctx.current()) return;
      initializing = false;
      initialOrder = null; nodeOrder = order.ids; nodeOrderReady = true;
    } catch (failure) {
      if (ctx.current()) {
        initializing = false; initialOrder = null; loading = false;
        filters = { ...formData(controls), include_non_public: controls.elements.include_non_public.checked ? "true" : "" };
        if (!failure.intentionalCancellation) dismissReadFailure = ctx.announce(`读取失败，请重试：${redactDiagnostic(failure.message)}`, "error");
        paint();
      }
      return;
    }
    filters = { ...formData(controls), include_non_public: controls.elements.include_non_public.checked ? "true" : "" };
    data.analyticsConnectionFilters = filters;
    const position = scopeReady ? cache.selection : null;
    // The server owns filters. A verified same-scope cache may retain only a
    // reading position whose query still matches those restored controls.
    if (!queryTouched && position?.timeZoneKey === timeZoneKey && sameConnectionValue(position.nodeOrder, nodeOrder) && ['date', 'period', 'agent_id', 'engine', 'client_ip', 'country_code', 'include_non_public'].every(name => (position.filters[name] || '') === (filters[name] || ''))) {
      cursor = position.cursor; cursors = position.cursors; sources = position.sources;
    }
    await load({ target: cursor, history: cursors, changedScope: true, verifiedRestore: scopeReady, background:true });
    if (!ctx.current()) return;
    scopeWatch.start();
  }
  const preferenceFields = bindPreferenceFields(ctx, 'connections', [controls], {
    valid: (name, value) => {
      if (name !== 'client_ip' || !value) return true;
      if (/^(?:\d{1,3}\.){3}\d{1,3}$/.test(value)) return value.split('.').every(part => Number(part) <= 255 && String(Number(part)) === part);
      try { return !value.includes('%') && new URL(`http://[${value}]/`).hostname.startsWith('['); } catch { return false; }
    },
    normalize: saved => ({ ...saved, ...(saved.time_mode && saved.time_mode !== 'absolute' ? { date: currentFilters().date, period: saved.time_mode === 'month' ? 'month' : 'day' } : {}) }),
    restore: () => { if (!initializing) changed(); },
  });
  controls.elements.date.addEventListener('change', () => preferenceFields.save({ time_mode: 'absolute' }));
  controls.elements.period.addEventListener('change', () => {
    const mode = ctx.preferences?.get('connections').time_mode;
    if (mode && mode !== 'absolute') preferenceFields.save({ time_mode: controls.elements.period.value === 'month' ? 'month' : 'today' });
  });
  const initialized = beginRead(ctx, '客户端连接', view.root);
  void initialize().finally(initialized);
  view.root.classList.add("nm-list", "a-connection-list");
  view.root.append(node("div", { className: "a-connection-pagination" }, page, actions(previous, next)));
  return node("div", { className: "a-stack a-connection-page" }, controls, view.root);
}

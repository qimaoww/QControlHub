import { beginRead } from './loading.js';
import { resourceField, selectMenuOpen, keepOpenOptions } from './resource-picker.js';
import { allEngines as engines } from "../modules/runtime-defaults.js";
import { bindPreferenceFields } from "./preferences.js";
import { sourceStatus } from "./source-status.js";
import { redactDiagnostic } from "../modules/errors.js";
import { savedNodeOrder, orderNodesBySavedOrder } from '../modules/node-order.js';
import { coreLogFilterLimits } from "../modules/core-log-preferences.js";
import { createCoreLogSelection } from '../modules/core-log-selection.js';
import { coreLogScopeKey, normalizeCoreLogScope, coreLogSourceAgents } from "../modules/core-log-scope.js";
import { readCoreLogWindow, requestCoreLogJSON } from "../modules/core-log-read.js";
import { createCoreLogCache } from "../modules/core-log-cache.js";
import { filterCoreLogEntries, coreLogFilterCounts, levelName, coreLogStoragePolicy } from "../modules/core-log-model.js";
import { coreLogInstanceName, coreLogSourceState, coreLogSourceStatus } from "../modules/core-log-source-status.js";
import { createPoller, createMetadataReader } from "../modules/poller.js";
import { node, button, actions, stack, copyText, field, muted, formData, badge, statusBadge } from "./ui.js";
import { summaryStrip } from "./summary-strip.js";
import { observationStream, observationFilters } from "./observability-table.js";
import { nodeName } from "./node-region.js";
import { formatDate as date } from "./appearance.js";
export { connectionsPage } from "./connections.js";
const engineName = engine => ({ mihomo: "Mihomo", xray: "Xray", "sing-box": "sing-box", "ss-rust": "SS-Rust" })[engine] || engine;
const instanceLabel = source => source?.username && source.instance_id !== "main" ? `${source.username} · 共享实例` : coreLogInstanceName(source);

export async function logsPage(ctx) {
  const data = ctx.state.data;
  const selection = createCoreLogSelection({ state: ctx.state, engines });
  selection.restoreSelection();

  const target = new URLSearchParams(location.hash.split('?')[1] || '');
  if (/^agt_[0-9a-f]{16}$/.test(target.get('agent') || '') && /^shr_[0-9a-f]{16}$/.test(target.get('instance') || '')) {
    data.coreLogFilters = { ...data.coreLogFilters, agent_id: target.get('agent'), instance_id: target.get('instance'),
      engine: engines.includes(target.get('engine')) ? target.get('engine') : '' };
  }
  let filters = { limit: 1000, ...data.coreLogFilters }, automatic = data.coreLogAutoRefresh !== false;
  let initializing = true, pollingDenied = false;
  let entries = [], sources = [], page = 0, anchor = null, serial = 0, controller, pendingRead, failures = 0, incomplete = false, readState = "loading";
  let signature = data.analyticsLogAccessSignature || "", scope = "", queryFrame, cache = data.analyticsLogCache ||= createCoreLogCache();
  const metadata = createMetadataReader(ctx.api);
  let nodeOrder = savedNodeOrder(), sourceUnavailable = false;
  let agentLabels = new Map(), sourcesKnown = false;
  let lastError = "", dismissError;
  const collection = sourceStatus(ctx);
  const view = observationStream("内核日志", showDetails);
  const count = muted(""), pageLabel = muted("");
  const pageSize = 200;
  const previous = button("上一页", () => turnPage(-1));
  const next = button("下一页", () => turnPage(1));
  function turnPage(direction) {
    page += direction; anchor = null; draw();
    view.root.querySelector(".a-table-scroll").scrollTop = 0;
  }
  const summary = summaryStrip([["", "全部日志"], ["info", "信息"], ["warning", "警告", "warn"], ["error", "错误", "bad"]], level => {
    controls.elements.level.value = level;
    controls.elements.level.dispatchEvent(new Event("change", { bubbles: true }));
  });
  let automaticTouched = false;
  const live = button("自动刷新", toggleAutomatic, { className: "a-log-live", role: "switch" });
  function reflectAutomatic() {
    const checked = String(automatic);
    if (live.getAttribute("aria-checked") !== checked) live.setAttribute("aria-checked", checked);
  }
  function toggleAutomatic() {
    automaticTouched = true; automatic = !automatic;
    ctx.preferences?.patch('logs', { automatic }); remember(); reflectAutomatic();
    if (automatic) void poller.trigger(); else poller.stop();
  }
  reflectAutomatic();
  const exportLogs = button('导出日志', () => {
    const records = filterCoreLogEntries(entries, filters);
    if (!records.length) return;
    const lines = records.map(record => [record.logged_at, levelName(record.level), agentLabels.get(record.agent_id) || record.agent_id,
      record.engine, coreLogInstanceName(record), redactDiagnostic(record.message)].join('\t'));
    const url = URL.createObjectURL(new Blob([lines.join('\n')], {type:'text/plain;charset=utf-8'}));
    const download = node('a', {href:url, download:'core-logs.txt'}); download.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }, {disabled:true,className:"a-log-export"});
  const levelFilter = field("级别", "level", filters.level, { options: [["", "全部级别"], ["info", "信息"], ["warning", "警告"], ["error", "错误"]] });
  levelFilter.hidden = true;
  const mobileFilters = observationFilters("log-secondary-filters", [
    resourceField("节点", "agent_id", filters.agent_id, { options: [["", "全部获授权节点"], ...(filters.agent_id ? [[filters.agent_id, '所选节点']] : [])] }),
    field("使用用户 / 实例", "instance_id", filters.instance_id, { options: [["", "全部授权实例"], ...(filters.instance_id ? [[filters.instance_id, '所选实例']] : [])] }),
    field("内核", "engine", filters.engine, { options: [["", "全部内核"], ...engines] }),
    field("每内核上限", "limit", filters.limit, { options: coreLogFilterLimits.map(value => [String(value), `每核 ${value} 条`]) }),
    button("重置", () => {
      for (const name of ["engine", "level", "q"]) controls.elements[name].value = "";
      preferenceFields.save({ engine: '', level: '', q: '' }); changed();
    })], () => [filters.agent_id, filters.instance_id, filters.engine].filter(Boolean).length);
  const controls = node("form", { className: "a-log-toolbar", "data-log-filters": "" },
    levelFilter,
    field("关键词", "q", filters.q, { type: "search", maxlength: 120, placeholder: "搜索日志关键词…" }),
    mobileFilters.toggle, mobileFilters.group);
  collection.pending(sourceContext());
  function remember() {
    if (!ctx.current()) return;
    data.coreLogFilters = { ...filters }; data.coreLogAutoRefresh = automatic;
  }
  function options(name, values) {
    const select = controls.elements[name], value = filters[name] || "";
    const key = JSON.stringify(values);
    if (select.dataset.options !== key) {
      if (keepOpenOptions(select, values)) return;
      select.replaceChildren(node("button", { type: "button", tabindex: "-1" }, node("selectedcontent")), ...values.map(([id,text,state]) => node("option", { value:id, "data-status":state }, name === "agent_id" && id ? nodeName(ctx, {id,name:text}) : text)));
      select.dataset.options = key;
    }
    if (select.value !== value) select.value = value;
  }
  function sourceContext() {
    const scope = [controls.elements.instance_id.selectedOptions[0]?.textContent, filters.engine ? engineName(filters.engine) : "全部内核"].filter(Boolean).join(" · ");
    return {scope, policy:coreLogStoragePolicy(data.settings, ctx.can('settings.read'))};
  }
  function sourceOptions() {
    if (!sourcesKnown) return;
    const agents = orderNodesBySavedOrder(coreLogSourceAgents(sources), nodeOrder);
    agentLabels = new Map(agents.map(agent => [agent.id, agent.label]));
    options("agent_id", [["", "全部获授权节点"], ...agents.map(agent => [agent.id,agent.label,agent.status])]);
    const available = sources.filter(source => !filters.agent_id || source.agent_id === filters.agent_id);
    options("instance_id", [["", "全部授权实例"], ...new Map(available.map(source => [source.instance_id, [source.instance_id, instanceLabel(source)]])).values()]);
    options("engine", [["", "全部内核"], ...engines.filter(engine => available.some(source => source.engine === engine && (!filters.instance_id || source.instance_id === filters.instance_id))).map(engine => [engine, engine])]);
  }
  const sourceKey = record => [record.agent_id, record.instance_id || "main", record.engine].join("\0");
  const sourceByKey = new Map();
  function acceptSources(received) {
    sources = received;
    sourcesKnown = true;
    sourceByKey.clear();
    for (const source of sources) sourceByKey.set(sourceKey(source), source);
  }
  function sourceFor(record) {
    const source = sourceByKey.get(sourceKey(record));
    if (!record.owner_id || source?.owner_id === record.owner_id) return source;
  }
  let indexedWindow;
  const lastObserved = new Map();
  function updateSourceStatus(relevant) {
    if (sourceUnavailable) { collection.unavailable(sourceContext()); return; }
    if (!sourcesKnown) { collection.pending(sourceContext()); return; }
    if (indexedWindow !== entries) {
      indexedWindow = entries; lastObserved.clear();
      for (const entry of entries) {
        const key = sourceKey(entry), at = Date.parse(entry.logged_at);
        if (at > (lastObserved.get(key) || 0)) lastObserved.set(key, at);
      }
    }
    collection.update(relevant.map(source => {
      const state = coreLogSourceState(source);
      const attention = ["failed", "offline", "unsupported", "not-installed", "status-unavailable"].includes(source.status);
      const reportedAt = state.lastAt || Date.parse(source.last_log_at || source.core_log_last_at) || 0;
      const lastSeen = date(Math.max(reportedAt, lastObserved.get(sourceKey(source)) || 0)).split(" · ", 1)[0];
      return { agentID: source.agent_id, agentName: agentLabels.get(source.agent_id),
        instanceID: source.instance_id, instance: instanceLabel(source), engine: engineName(source.engine),
        state: ({ active: "采集正常", ready: "就绪，等待日志", waiting: "就绪，等待日志", failed: "读取失败" })[state.key] || state.title,
        tone: source.status === "failed" ? "bad" : attention ? "warn" : state.key === "active" ? "ok" : "",
        attention, transport: state.transport, detail: redactDiagnostic(state.detail), lastSeen };
    }), sourceContext());
  }

  let displayedLog;
  function logFields(record) {
    const source = sourceFor(record);
    const engine = engineName(record.engine);
    const agentName = agentLabels.get(record.agent_id) || record.agent_id;
    const agent = {id:record.agent_id, name:agentName};
    const instance = source ? instanceLabel(source) : coreLogInstanceName(record);
    const message = redactDiagnostic(record.message);
    const tone = ["critical", "error"].includes(record.level) ? "bad" : record.level === "warning" ? "warn" : "";
    const timestamp = date(record.logged_at);
    return {engine, agent, instance, message, tone, timestamp};
  }
  function showDetails(record) {
    if (displayedLog?.box.open) return;
    const {engine, agent, instance, message, tone, timestamp} = logFields(record);
    const meta = [["记录时间", timestamp], ["内核", engine], ["实例", instance]];
    const copyLabel = node("span", {"aria-live":"polite"}, "复制日志");
    const copy = button(copyLabel, async () => {
      try {
        await copyText(message, () => ctx.current() && box.open);
        if (box.open) ctx.announce("已复制", "ok");
      } catch (failure) { if (box.open) ctx.announce(`复制失败：${failure.message}`, "error"); }
    }, { glyph:"copy" });
    const box = ctx.dialog("日志详情", stack(node("div", {className:"a-log-dialog-content"},
      node("dl", { className:"a-log-meta" }, meta.map(([key,value]) => node("div", {}, node("dt", {}, key), node("dd", {}, value)))),
      node("div", { className:"a-log-body" }, node("h3", {}, "完整日志正文（已脱敏）"),
        node("pre", {className:"a-code a-log-full", tabindex:"0", "data-tone":tone}, message))),
      actions(copy, button("关闭", () => box.close()))
    ), { subject:actions(nodeName(ctx,agent), statusBadge(levelName(record.level), tone)), surface:"a-log-detail-dialog" });
    displayedLog = {record, box};
    box.addEventListener("close", () => { if (displayedLog?.box === box) displayedLog = null; }, {once:true});
  }
  function draw(preserveScroll = false) {
    mobileFilters.update();
    if (view.root.dataset.logWindow !== readState) view.root.dataset.logWindow = readState;
    const counts = coreLogFilterCounts(entries, engines);
    const hasWindow = entries.length > 0 || readState === "ready";
    summary.update(hasWindow ? { "": counts.total, ...counts.level } : {}, filters.level || "");
    if (!selectMenuOpen(controls.elements.engine)) {
      for (const option of controls.elements.engine.options) {
        const label = option.value ? `${engineName(option.value)} · ${counts.engine[option.value] || 0}` : `全部内核 · ${counts.total}`;
        if (option.textContent !== label) option.textContent = label;
      }
    }
    const visible = filterCoreLogEntries(entries, filters);
    exportLogs.toggleAttribute("disabled", !visible.length);
    if (page && anchor) { const position = visible.findIndex(record => record.id === anchor); if (position >= 0) page = Math.floor(position / pageSize); }
    page = Math.max(0, Math.min(page, Math.ceil(visible.length / pageSize) - 1));
    let start = page * pageSize;
    if (page && anchor) { const position = visible.findIndex(record => record.id === anchor); if (position >= 0) start = position; }
    const records = visible.slice(start, start + pageSize);
    anchor = page ? records[0]?.id : null;
    const relevant = sources.filter(source => (!filters.agent_id || source.agent_id === filters.agent_id) &&
      (!filters.instance_id || source.instance_id === filters.instance_id) && (!filters.engine || source.engine === filters.engine));
    updateSourceStatus(relevant);
    const collectionState = coreLogSourceStatus(relevant, { engineName, filtered: Boolean(filters.q || filters.level) });
    const today = date(Date.now()).split(" ")[0];
    view.update(records, record => {
      const {engine, agent, instance, message, tone, timestamp} = logFields(record);
      const [absolute] = timestamp.split(" · ");
      const time = absolute.startsWith(today + " ") ? absolute.slice(today.length + 1) : absolute;
      return [
        node("time", { datetime:record.logged_at, title:absolute }, time),
        statusBadge(levelName(record.level), tone), nodeName(ctx,agent), node('span', {className:'a-record-line',title:`${engine} · ${instance}`}, node("strong", {}, engine), muted(instance)),
        node("pre", {className:"a-log-message", tabindex:"0", "aria-label":`${agent.name} · ${engine} · 日志正文`}, message),
      ];
    }, !entries.length && readState === "failed" ? "日志读取失败" :
      entries.length ? "没有匹配日志" : sourceUnavailable ? "暂无日志" : !relevant.length ? "没有获授权的日志实例" : collectionState.emptyTitle || "暂无匹配日志", record => record.id, record => [
      record.message, record.logged_at, record.level, sourceKey(record), agentLabels.get(record.agent_id),
      sourceFor(record)?.username,
      today, date(record.logged_at).split(" · ", 1)[0],
    ].join('\0'), preserveScroll, !entries.length && readState === 'loading');
    const pagination = `第 ${page + 1} / ${Math.max(1, Math.ceil(visible.length / pageSize))} 页 · 每页 ${pageSize} 条`;
    const details = hasWindow ? `${visible.length} 条日志${visible.length !== entries.length ? ` · 已加载 ${entries.length} 条` : ""} · 信息 ${counts.level.info} · 警告 ${counts.level.warning} · 错误 ${counts.level.error}` : "—";
    if (pageLabel.textContent !== pagination) pageLabel.textContent = pagination;
    if (count.textContent !== details) count.textContent = details;
    previous.toggleAttribute("disabled", page === 0);
    next.toggleAttribute("disabled", start + pageSize >= visible.length);

  }
  function load(background = false) {
    // Initial, manual and scheduled refreshes share the current read. A target
    // change explicitly releases it below before starting the replacement.
    if (pendingRead) return pendingRead;
    if (poller.waiting()) {
      readState = "failed";
      draw();
      return Promise.resolve();
    }
    const read = readLogs(background).finally(() => { if (pendingRead === read) pendingRead = null; });
    pendingRead = read;
    return read;
  }
  function showReadFailure(failure) {
    poller.defer(failure);
    failures++; readState = "failed";
    if ([401, 403, 404].includes(failure.status)) {
      pollingDenied = true;
      poller.stop();
      entries = []; acceptSources([]); incomplete = false;
      sourceUnavailable = true;
      data.analyticsLogAccessSignature = signature = "";
      data.analyticsLogCache = cache = createCoreLogCache();
      displayedLog?.box.close(); sourceOptions();
      collection.unavailable(sourceContext(), { retain: false });
    }
    const label = entries.length ? incomplete ? "补齐失败，当前仅显示部分日志" : "刷新失败，保留上次数据" : "读取失败，请重试";
    reportError(`${label}。${redactDiagnostic(failure.message)}`);
    draw();
  }
  function reportError(message = "") {
    if (message === lastError) return;
    dismissError?.();
    dismissError = message ? ctx.announce(message, "error") : undefined;
    lastError = message;
  }
  async function readLogs(background) {
    controller?.abort(); controller = new AbortController();
    const signal = controller.signal, revision = ++serial;
    const current = () => ctx.current() && !signal.aborted && serial === revision;
    const finish = beginRead(ctx, '日志', view.root, {signal, background});
    const directoryController = new AbortController();
    const abortDirectory = () => directoryController.abort();
    signal.addEventListener("abort", abortDirectory, { once: true });
    let windowComplete = false;
    try {
      // Ordering is presentation metadata. Its latency or failure must never
      // gate an authorized log read, including on first entry and retry.
      void metadata.read('/preferences/node-order', { signal }).then(order => {
        if (current() && Array.isArray(order?.ids)) { nodeOrder = order.ids; sourceOptions(); }
      }).catch(() => {});
      const key = coreLogScopeKey(filters), candidate = cache.preview(key);
      let fresh = false, directoryReady = false, sourceFailure, denied, verifyPreview;
      const previewReady = !entries.length && candidate?.entries.length && filters.limit > 200
        ? new Promise(resolve => { verifyPreview = resolve; }) : null;
      const windowController = new AbortController();
      const abortWindow = () => windowController.abort();
      signal.addEventListener("abort", abortWindow, { once: true });
      const allowed = record => Boolean(sourceFor(record));
      const authorized = value => {
        if (!directoryReady) return value;
        return value.every(allowed) ? value : value.filter(allowed);
      };
      const display = (value, partial) => {
        if (!current() || denied || coreLogScopeKey(filters) !== key) return;
        fresh = true; scope = key; entries = authorized(value); incomplete = partial; readState = partial ? "partial" : "ready";
        if (!sourceFailure) reportError();
        draw(true);
      };
      const readWindow = () => {
        const params = new URLSearchParams({ limit: String(filters.limit) });
        for (const name of ["agent_id", "instance_id", "user_id"]) if (filters[name]) params.set(name, filters[name]);
        return readCoreLogWindow(ctx.api, params, { signal: windowController.signal, previous: entries,
          preview: !entries.length && !candidate?.entries.length && filters.limit > 200, previewReady, engines,
          onPreview(value) {
            if (entries.length >= value.length && entries.length) return;
            display(value, true);
            if (current() && directoryReady && !denied) cache.set(key, entries, { complete: false });
          } });
      };
      // Network windows carry their own live server authorization. Only reuse
      // memory snapshots after the directory verifies their current grants.
      const windowRead = readWindow().then(value => { display(value, false); return value; }, failure => {
        if (current() && [401, 403, 404].includes(failure.status)) {
          entries = []; incomplete = false; cache = data.analyticsLogCache = createCoreLogCache();
          displayedLog?.box.close(); draw();
        }
        throw failure;
      });
      // The directory verifies memory snapshots and supplies presentation
      // metadata. A network window has independent server authorization and
      // must be able to finish while this bounded request is still pending.
      const directoryRead = requestCoreLogJSON(ctx.api, "/core-log-sources", { signal: directoryController.signal, timeout: 8000 }).then(receivedSources => {
        if (!current() || directoryController.signal.aborted) return;
        const access = JSON.stringify(receivedSources.map(source => [source.agent_id, source.instance_id, source.engine, source.owner_id, source.grant_revision]));
        if (access !== signature) cache = data.analyticsLogCache = createCoreLogCache();
        data.analyticsLogAccessSignature = signature = access; acceptSources(receivedSources);
        sourceUnavailable = false; directoryReady = true;
        entries = authorized(entries);
        if (displayedLog && !allowed(displayedLog.record)) displayedLog.box.close();
        const normalized = normalizeCoreLogScope(filters, sources);
        const cleared = Object.fromEntries(['agent_id', 'instance_id', 'engine'].filter(name => normalized[name] !== filters[name]).map(name => [name, normalized[name]]));
        filters = normalized; remember(); sourceOptions();
        if (Object.keys(cleared).length) ctx.preferences?.patch('logs', cleared);
        if (coreLogScopeKey(filters) !== key) {
          entries = []; incomplete = false; readState = "loading"; abortWindow();
          if (windowComplete) void Promise.resolve(pendingRead).then(() => { if (current()) void load(); });
        }
        else if (!fresh && scope !== key) {
          const cached = cache.preview(key);
          scope = key; entries = cached?.entries || []; incomplete = cached ? !cached.complete : false; page = 0; anchor = null;
          if (entries.length) readState = incomplete ? "partial" : "ready";
        }
        if (windowComplete && coreLogScopeKey(filters) === key) {
          cache.set(key, entries);
        }
        draw(true);
      }).catch(failure => {
        if (!current() || directoryController.signal.aborted) return;
        poller.defer(failure);
        sourceFailure = failure; sourceUnavailable = true;
        if ([401, 403, 404].includes(failure.status)) {
          denied = failure; abortWindow();
          if (windowComplete) showReadFailure(failure);
        } else {
          collection.unavailable(sourceContext());
          if (windowComplete) {
            failures++; reportError(`来源状态读取失败，请刷新重试。${redactDiagnostic(failure.message)}`);
          }
        }
      }).finally(() => {
        signal.removeEventListener("abort", abortDirectory);
        verifyPreview?.(!entries.length);
      });
      let result;
      try {
        const window = await windowRead.then(value => ({ status: "fulfilled", value }), reason => ({ status: "rejected", reason }));
        // A saved or linked ID may have been deleted. Let this round's bounded
        // directory read confirm the remaining grants before abandoning it.
        if (current() && window.reason?.status === 404 && (filters.agent_id || filters.instance_id || filters.user_id)) {
          await directoryRead;
        }
        if (!current()) return;
        if (denied) throw denied;
        if (coreLogScopeKey(filters) !== key) {
          // A deleted/revoked saved target normalizes to the remaining grants.
          // Never accept the old target's late response or its validator.
          scope = ""; entries = []; incomplete = false;
          const params = new URLSearchParams({ limit: String(filters.limit) });
          for (const name of ["agent_id", "instance_id", "user_id"]) if (filters[name]) params.set(name, filters[name]);
          result = await readCoreLogWindow(ctx.api, params, { signal, preview: filters.limit > 200, engines,
            onPreview(value) {
              if (!current()) return;
              entries = authorized(value); incomplete = true; readState = "partial";
              if (!sourceFailure) reportError();
              cache.set(coreLogScopeKey(filters), entries, {complete:false}); draw();
            } });
        } else {
          if (window.status === "rejected") {
            if (fresh && incomplete && directoryReady) cache.set(key, entries, { complete: false });
            throw window.reason;
          }
          result = window.value;
        }
      } finally {
        signal.removeEventListener("abort", abortWindow);
        abortWindow();
      }
      if (!current()) return;
      windowComplete = true;
      if (pollingDenied) {
        pollingDenied = false;
        if (automatic) poller.start();
      }
      // A directory that finished after the network window may reflect a grant
      // revoked during that read. Do not retain its protected rows in memory.
      result = authorized(result);
      entries = result; incomplete = false; readState = "ready";
      scope = coreLogScopeKey(filters);
      if (directoryReady) cache.set(scope, result);
      failures = sourceFailure ? failures + 1 : 0;
      reportError(sourceFailure ? `来源状态读取失败，请刷新重试。${redactDiagnostic(sourceFailure.message)}` : "");
      draw(true);
    } catch (failure) {
      if (!current() || failure.name === "AbortError") return;
      showReadFailure(failure);
    } finally {
      finish();
      if (!windowComplete) abortDirectory();
    }
  }
  const poller = createPoller({
    visibleSignal: ctx.signal, run: () => load(true), coalesce: false,
    isActive: () => ctx.current() && automatic && !pollingDenied,
    delay: () => Math.min(60000, 10000 * 2 ** failures),
  });
  ctx.onRefresh(() => { metadata.retryDenied(); return load(); });
  function changed(restoring = false) {
    if (restoring !== true) initializing = false;
    const before = coreLogScopeKey(filters);
    filters = { ...formData(controls), limit: Number(controls.elements.limit.value) };
    page = 0; anchor = null; remember();
    if (before !== coreLogScopeKey(filters)) {
      sourceOptions(); controller?.abort(); serial++; pendingRead = null;
      scope = ""; entries = []; incomplete = false; readState = "loading";
      displayedLog?.box.close(); reportError(); draw();
      if (!initializing) void load();
    } else { sourceOptions(); draw(); }
  }
  controls.addEventListener("submit", event => { event.preventDefault(); changed(); });
  controls.addEventListener("change", changed);
  controls.elements.q.addEventListener("input", event => {
    cancelAnimationFrame(queryFrame);
    if (!event.isComposing) queryFrame = requestAnimationFrame(changed);
  });
  controls.elements.q.addEventListener("compositionstart", () => cancelAnimationFrame(queryFrame));
  controls.elements.q.addEventListener("compositionend", () => { cancelAnimationFrame(queryFrame); changed(); });
  ctx.signal.addEventListener("abort", () => { cancelAnimationFrame(queryFrame); controller?.abort(); poller.stop(); displayedLog?.box.close(); }, { once: true });
  const preferenceFields = bindPreferenceFields(ctx, 'logs', [controls], {
    explicit: target.has('agent') ? ['agent_id', 'instance_id', 'engine'] : [],
    restore: () => changed(true),
  });
  const automaticReady = ctx.preferences?.ready().then(() => {
    if (!ctx.current() || automaticTouched) return;
    const saved = ctx.preferences.get('logs');
    if (Object.hasOwn(saved, 'automatic')) {
      automatic = saved.automatic; remember(); reflectAutomatic();
      if (automatic && !initializing) poller.start(); else poller.stop();
    }
  });
  const initialized = beginRead(ctx, '日志', view.root);
  void Promise.all([preferenceFields.ready, automaticReady]).then(() => {
    if (!ctx.current()) return;
    initializing = false;
    return load(true).then(() => { if (ctx.current() && automatic) poller.start(); });
  }).finally(initialized);
  view.root.classList.add("nm-list", "a-log-list");
  view.root.append(node("div", { className:"a-log-pagination" }, count, actions(pageLabel, previous, next)));
  draw();
  return node("div", {className:"a-stack a-log-page"},
    node("div", {className:"a-log-overview"}, summary.element, actions(collection.trigger, live, exportLogs)),
    controls, view.root);
}

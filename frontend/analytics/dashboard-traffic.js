import {
  buildDashboardTrafficGrid, dashboardTrafficAxis, dashboardTrafficPeriodMonths, dashboardTrafficRange,
  niceTrafficScaleMax, rankDashboardTrafficView, summarizeDashboardTrafficRange, utcMonth,
} from "../modules/dashboard-model.js";
import { figure, progressBar, quantityParts, readout } from "./dashboard-console.js";
import { appendChartWash, createChartTooltip, createSVGEl, monotonePath } from "./dashboard-panel.js";
import { patch } from "./live-dom.js";
import { nodeRegionFlag } from "./node-region.js";
import { bindPreferenceFields } from "./preferences.js";
import { actions, button, field, link, list, node, pathID, stack, statusBadge, table } from "./ui.js";

const PERIODS = [["today", "今日"], ["week", "本周"], ["month", "本月"]];
const PERIOD_STATES = { loading: "读取中…", failed: "读取失败", denied: "无权限" };
const WEEKDAYS = ["周日", "周一", "周二", "周三", "周四", "周五", "周六"];
const BLANK = ["—", ""];
const NO_ITEMS = Object.freeze([]);
const PAD_LEFT = 74;
const PAD_RIGHT = 18;
// Leave room for half of a centered date label plus its gap from UTC.
const AXIS_LABEL_X = PAD_LEFT - 24;
const PLOT_TOP = 14;
const PLOT_BASE = 200;
const RULER_HEIGHT = 26;
const LANE_BAR = 4;
const LANE_FOLD = 5;

const el = (tag, className, ...children) => node(tag, { className }, children);
const span = (className, ...children) => el("span", className, children);
const keyed = (key, element) => { element.setAttribute("data-refresh-key", key); return element; };
const weekdayOf = (day) => new Date(`${day}T00:00:00Z`).getUTCDay();
const shortDay = (day) => day.slice(5);
const fixed = (value) => Number(value).toFixed(1);
function setAttr(element, name, value) {
  if (value == null) {
    if (element.hasAttribute(name)) element.removeAttribute(name);
  } else if (element.getAttribute(name) !== value) {
    element.setAttribute(name, value);
  }
}
const periodLabel = (value) => PERIODS.find(entry => entry[0] === value)?.[1] || "本月";
const inRange = (day, range) => day >= range.start && day <= range.end;
const MONTH_PATTERN = "[0-9]{4}-(0[1-9]|1[0-2])";
const monthPattern = new RegExp(`^${MONTH_PATTERN}$`);
const validTrafficMonth = value => monthPattern.test(value) && value <= utcMonth();

const duplex = (received, sent, bytes, suffix = "") => [
  node("span", { className: "a-flux-rx", "data-refresh-key": "rx" }, `↓ ${bytes(received)}${suffix}`),
  node("span", { className: "a-flux-tx", "data-refresh-key": "tx" }, `↑ ${bytes(sent)}${suffix}`),
];

function createPeriodTab([value, label], onSelect) {
  const input = node("input", { type: "radio", name: "flux_period", value, className: "a-flux-radio" });
  const element = node("label", { className: "a-flux-tab", "data-refresh-key": `tab-${value}` },
    input,
    span("a-flux-tab-text", label));
  input.addEventListener("change", () => { if (input.checked) onSelect(value); });
  return { value, input, element };
}

const legendKey = (mark, label) => span("a-flux-key", span(`a-flux-mark ${mark}`), label);

// Relative total for the ranked node. The dialog shows its receive/send split.
function laneBar(item, scale, rank) {
  const r = LANE_BAR / 2;
  const svg = createSVGEl("svg", { class: "a-flux-lane-bar", height: LANE_BAR, "aria-hidden": "true" });
  svg.append(createSVGEl("rect", { width: "100%", height: LANE_BAR, rx: r, class: "a-flux-lane-track" }));
  if (item.used <= 0) return svg;
  const tone = item.blocked ? "bad" : item.quotaPercent >= 80 ? "warn" : `rank-${Math.min(rank, 4)}`;
  svg.append(createSVGEl("rect", {
    width: `${100 * item.used / Math.max(scale, item.used)}%`, height: LANE_BAR, rx: r,
    class: `a-flux-lane-total is-${tone}`,
  }));
  return svg;
}

// Date marks sit on the endpoints; each hit region ends halfway to its neighbor.
function plotGeometry(count, width) {
  const inner = width - PAD_LEFT - PAD_RIGHT;
  const step = count > 1 ? inner / (count - 1) : 0;
  return {
    center: index => PAD_LEFT + (count > 1 ? index * step : inner / 2),
    edge: index => PAD_LEFT + (index === count ? inner : Math.max(0, index - 0.5) * step),
  };
}

function dayLabel(entry, bytes) {
  const head = `${entry.day} ${WEEKDAYS[weekdayOf(entry.day)]}`;
  if (!entry.rows) return `${head}，未采集`;
  return `${head}，合计 ${bytes(entry.total)}，接收 ${bytes(entry.received)}，发送 ${bytes(entry.sent)}`;
}

function gridMarks(scale, width, bytes) {
  const marks = [];
  const right = width - PAD_RIGHT;
  for (let part = 1; part <= 3; part++) {
    const y = PLOT_BASE - (part / 3) * (PLOT_BASE - PLOT_TOP);
    marks.push(createSVGEl("line", { x1: PAD_LEFT, y1: fixed(y), x2: right, y2: fixed(y), class: "a-flux-grid" }));
    marks.push(createSVGEl("text", { x: AXIS_LABEL_X, y: fixed(y), class: "a-flux-grid-label" }, bytes((scale * part) / 3)));
  }
  marks.push(createSVGEl("text", { x: AXIS_LABEL_X, y: PLOT_BASE, class: "a-flux-grid-label" }, "0"));
  return marks;
}

function visibleDays(view) {
  return view.grid.days.filter(entry => !entry.future && inRange(entry.day, view.range));
}

function rulerMarks(days, geom) {
  const marks = [createSVGEl("text", { x: AXIS_LABEL_X, y: PLOT_BASE + 18, class: "a-flux-zone" }, "UTC")];
  const last = days.length - 1;
  const labels = new Set(last >= 0 ? [0, last] : []);
  const hasRoom = index => [...labels].every(label => Math.abs(geom.center(index) - geom.center(label)) >= 34);
  days.forEach((entry, index) => {
    const x = fixed(geom.center(index));
    const monday = weekdayOf(entry.day) === 1;
    marks.push(createSVGEl("line", { x1: x, y1: PLOT_BASE, x2: x, y2: PLOT_BASE + (monday ? 5 : 2.5), class: monday ? "a-flux-tick is-week" : "a-flux-tick" }));
    if (days.length <= 10 || (monday && hasRoom(index))) labels.add(index);
  });
  // Fill the largest remaining gap first, after reserving the week boundaries.
  const spacing = 48;
  const addBalancedLabels = (left, right) => {
    if (right - left < 2 || geom.center(right) - geom.center(left) < spacing * 2) return;
    const mid = Math.round((left + right) / 2);
    if (!hasRoom(mid)) return;
    labels.add(mid);
    addBalancedLabels(left, mid);
    addBalancedLabels(mid, right);
  };
  const anchors = [...labels].sort((a, b) => a - b);
  for (let i = 1; i < anchors.length; i++) addBalancedLabels(anchors[i - 1], anchors[i]);
  for (const index of [...labels].sort((a, b) => a - b)) {
    marks.push(createSVGEl("text", {
      x: fixed(geom.center(index)), y: PLOT_BASE + 18, "text-anchor": "middle",
      class: "a-flux-tick-label", "data-day": index,
    }, shortDay(days[index].day)));
  }
  return marks;
}

function appendCurves(svg, coords, gradId) {
  if (!coords.length) return;
  if (coords.length === 1) {
    const pt = coords[0];
    for (const [direction, x, y] of [["rx", pt.rxX, pt.rxY], ["tx", pt.txX, pt.txY]]) {
      const height = Math.max(3, PLOT_BASE - y);
      svg.append(createSVGEl("rect", { x: x - 3, y: PLOT_BASE - height, width: 6, height, rx: 3, class: `a-flux-solo-${direction}` }));
    }
    return;
  }

  const rxLine = monotonePath(coords.map(pt => [pt.x, pt.rxY]), PLOT_TOP, PLOT_BASE, { flatEnds: true });
  const txLine = monotonePath(coords.map(pt => [pt.x, pt.txY]), PLOT_TOP, PLOT_BASE, { flatEnds: true });
  const firstX = fixed(coords[0].x), lastX = fixed(coords.at(-1).x);
  svg.append(
    createSVGEl("path", {
      d: `${rxLine} L${lastX} ${PLOT_BASE} L${firstX} ${PLOT_BASE} Z`,
      fill: `url(#${gradId})`, class: "a-flux-area-rx",
    }),
    createSVGEl("path", { d: txLine, class: "a-flux-line-tx" }),
    createSVGEl("path", { d: rxLine, class: "a-flux-line-rx" }),
  );
}

function hitMark(entry, index, geom, height, bytes) {
  return createSVGEl("rect", {
    x: fixed(geom.edge(index)),
    y: PLOT_TOP - 4,
    width: fixed(geom.edge(index + 1) - geom.edge(index)),
    height: height - PLOT_TOP + 2,
    class: "a-flux-hit",
    role: "button",
    tabindex: -1,
    "data-day": index,
    "data-refresh-key": entry.day,
    "aria-pressed": "false",
    "aria-label": dayLabel(entry, bytes),
  });
}

// Uncollected dates sit on the baseline; summaries still use only actual samples.
function drawPlot(view, width, bytes) {
  const days = visibleDays(view);
  const height = PLOT_BASE + RULER_HEIGHT;
  const geom = plotGeometry(days.length, width);
  const seriesPeak = days.reduce((max, day) => (day.future || !day.rows) ? max : Math.max(max, day.received || 0, day.sent || 0), 0);
  const scale = niceTrafficScaleMax(seriesPeak);
  const usableH = PLOT_BASE - PLOT_TOP;
  const gradId = "a-flux-rx-grad";

  const svg = createSVGEl("svg", {
    class: "a-flux-svg",
    viewBox: `0 0 ${width} ${height}`,
    height,
    role: "group",
    "aria-label": "每日流量趋势，深墨黑为接收，冷灰为发送",
  });

  appendChartWash(svg, gradId);

  const coords = days.map((entry, index) => {
    const x = geom.center(index);
    const hasRows = Boolean(entry.rows);
    const y = value => hasRows && scale > 0 ? PLOT_BASE - (Math.max(0, value || 0) / scale) * usableH : PLOT_BASE;
    const barOffset = days.length === 1 ? 5 : 0;
    return { x, rxX: x - barOffset, txX: x + barOffset, rxY: y(entry.received), txY: y(entry.sent) };
  });

  if (seriesPeak > 0) svg.append(...gridMarks(scale, width, bytes));
  svg.append(
    createSVGEl("line", { x1: PAD_LEFT, y1: PLOT_BASE, x2: width - PAD_RIGHT, y2: PLOT_BASE, class: "a-flux-base" }),
    ...rulerMarks(days, geom),
  );

  appendCurves(svg, coords, gradId);

  // O(1) hover / pin focus guide & monochrome hollow dots
  svg.append(
    createSVGEl("line", { x1: PAD_LEFT, y1: PLOT_TOP - 2, x2: PAD_LEFT, y2: PLOT_BASE, class: "a-flux-guide", hidden: true }),
    createSVGEl("circle", { cx: PAD_LEFT, cy: PLOT_BASE, r: "3.4", class: "a-flux-dot-tx", hidden: true }),
    createSVGEl("circle", { cx: PAD_LEFT, cy: PLOT_BASE, r: "4.2", class: "a-flux-dot-rx", hidden: true }),
  );

  days.forEach((entry, index) => { if (!entry.future) svg.append(hitMark(entry, index, geom, height, bytes)); });
  return { svg, coords, days, geom };
}

function laneTag(item) {
  const quota = item.quotaPercent;
  if (item.blocked) return keyed("tag", statusBadge("已封禁", "bad"));
  if (quota == null || quota < 80) return null;
  return keyed("tag", statusBadge(`配额 ${Math.round(quota)}%`, "warn"));
}

function quotaReadout(item, bytes) {
  if (item.quotaPercent == null) return readout("配额", "配额", BLANK, "未设置");
  const tone = item.quotaPercent >= 100 ? "bad" : item.quotaPercent >= 80 ? "warn" : "";
  const note = [progressBar(Math.min(100, item.quotaPercent), tone, "is-slim"), `${bytes(item.limitedUsedBytes)} / ${bytes(item.limitBytes)}`];
  return readout("配额", "配额", [item.quotaPercent.toFixed(1), "%"], note, tone);
}

function laneInspect(item, bytes) {
  const live = item.receiveBPS > 0 || item.sendBPS > 0;
  const rate = live ? quantityParts(bytes(item.receiveBPS + item.sendBPS), "/s") : BLANK;
  const ports = item.portCount ? [String(item.portCount), ""] : BLANK;
  return node("div", { className: "a-flux-inspect", "data-refresh-key": "inspect" },
    quotaReadout(item, bytes),
    readout("收发", "收发", quantityParts(bytes(item.used)), duplex(item.received, item.sent, bytes)),
    readout("端口速率", "端口速率", rate, live ? duplex(item.receiveBPS, item.sendBPS, bytes, "/s") : ""),
    readout("端口", "端口", ports, item.owners.join("、")));
}

// Compact 2-line leaderboard row (name + total on line 1, thin 4px share bar on line 2).
function laneNode(ctx, item, context, rank = 0) {
  const meta = item.agent || { id: item.agentID, name: item.agentID, region_code: "" };
  const name = meta.name || item.agentID || "关联节点";
  const inModal = Boolean(context.inModal);
  const rankBadge = inModal && rank > 0
    ? span(`a-flux-rank-num${rank <= 3 ? " is-top" : ""}`, String(rank))
    : null;
  const toggle = node("button", {
    type: "button",
    className: "a-flux-lane-name",
    "aria-haspopup": "dialog",
    "data-lane": item.agentID,
    title: name,
  }, rankBadge, nodeRegionFlag(ctx, meta), span("a-flux-lane-text", name));
  const bar = laneBar(item, context.scale, rank);
  const valBlock = inModal
    ? el("div", "a-flux-lane-metrics",
        el("span", "a-flux-lane-duplex", ...duplex(item.received, item.sent, context.bytes)),
        node("strong", { className: "a-flux-lane-val", "data-refresh-key": "val" }, context.bytes(item.used)))
    : node("strong", { className: "a-flux-lane-val", "data-refresh-key": "val" }, context.bytes(item.used));
  const row = el("div", "a-flux-lane-row",
    el("div", "a-flux-lane-top",
      node("div", { className: "a-flux-lane-id", "data-refresh-key": "id" }, toggle, laneTag(item)),
      valBlock),
    node("div", { className: "a-flux-lane-track-wrap", "data-refresh-key": "track" }, bar));
  return node("li", { className: "a-flux-lane", "data-refresh-key": item.agentID }, row);
}

function laneSignature(item) {
  const quota = item.quotaPercent == null ? null : Math.round(item.quotaPercent);
  return [
    item.agentID, item.used, item.received, item.sent, quota, item.blocked, item.portCount, item.hasCurrentUser, item.hasOtherUser,
    item.owners, item.agent?.name, item.agent?.region_code, item.agent?.labels?.region_code,
  ];
}

function inlineStat(key, label, valueText, noteText = "") {
  return node("div", { className: "a-flux-stat", "data-refresh-key": key },
    node("span", { className: "a-con-label", "data-refresh-key": "label" }, label),
    node("div", { className: "a-flux-stat-val", "data-refresh-key": "val" },
      node("strong", { "data-refresh-key": "num" }, valueText),
      noteText ? node("span", { className: "a-flux-stat-note", "data-refresh-key": "note" }, noteText) : null));
}

function daySummary(entry, pinned, bytes, failed) {
  const title = `${entry.day} ${WEEKDAYS[weekdayOf(entry.day)]}`;
  const tag = pinned ? keyed("pin", statusBadge("已固定")) : null;
  const status = failed ? keyed("st", statusBadge("刷新失败", "warn")) : null;
  if (!entry.rows) {
    return el("div", "a-flux-summary",
      el("div", "a-flux-summary-main",
        el("div", "a-flux-summary-ctx", span("a-con-label", title), tag, status),
        el("div", "a-flux-summary-hero", figure(BLANK, "a-con-fig a-flux-hero-fig"), span("a-con-note", "未采集"))));
  }
  return el("div", "a-flux-summary",
    el("div", "a-flux-summary-main",
      el("div", "a-flux-summary-ctx", span("a-con-label", title), tag, status),
      el("div", "a-flux-summary-hero",
        figure(quantityParts(bytes(entry.total)), "a-con-fig a-flux-hero-fig"),
        summaryDuplex(entry, bytes))));
}

function summaryDuplex(totals, bytes) {
  return el("div", "a-flux-summary-duplex",
    legendKey("is-rx", `接收 ${bytes(totals.received)}`),
    legendKey("is-tx", `发送 ${bytes(totals.sent)}`));
}

function rangeSummary(view, period, activeSource, bytes, failed) {
  const summary = summarizeDashboardTrafficRange(view.grid.days, view.range);
  const single = view.range.start === view.range.end;
  const spanText = single ? shortDay(view.range.start) : `${shortDay(view.range.start)} 至 ${shortDay(view.range.end)}`;
  const prefix = view.live ? `${periodLabel(period)}合计` : `${view.month} 合计`;
  const ctxLabel = `${prefix} · ${spanText}`;

  let statusPill = null;
  if (failed || activeSource?.state === "failed" && activeSource?.value) statusPill = keyed("st", statusBadge("刷新失败", "warn"));
  else if (activeSource?.partial) statusPill = keyed("st", statusBadge("不完整", "warn"));

  if (!activeSource?.value) {
    const waitState = PERIOD_STATES[activeSource?.state] || "读取中…";
    const tone = activeSource?.state && activeSource.state !== "loading" ? "bad" : "";
    return el("div", "a-flux-summary",
      el("div", "a-flux-summary-main",
        el("div", "a-flux-summary-ctx", span("a-con-label", ctxLabel)),
        el("div", "a-flux-summary-hero",
          figure(BLANK, "a-con-fig a-flux-hero-fig"),
          span(tone ? `a-con-note ${tone}` : "a-con-note", waitState))));
  }

  if (!summary.rows) {
    return el("div", "a-flux-summary",
      el("div", "a-flux-summary-main",
        el("div", "a-flux-summary-ctx", span("a-con-label", ctxLabel), statusPill),
        el("div", "a-flux-summary-hero",
          figure(BLANK, "a-con-fig a-flux-hero-fig"),
          span("a-con-note", "未采集"))));
  }

  const stats = [
    inlineStat("avg", "日均", bytes(summary.total / summary.collected)),
    inlineStat("peak", "峰值", bytes(summary.peakBytes), single ? "" : shortDay(summary.peakDay)),
  ];

  return node("div", { className: "a-flux-summary", role: "group", "aria-label": ctxLabel, title: ctxLabel },
    el("div", "a-flux-summary-main",
      statusPill,
      el("div", "a-flux-summary-hero",
        figure(quantityParts(bytes(summary.total)), "a-con-fig a-flux-hero-fig"),
        summaryDuplex(summary, bytes))),
    el("div", "a-flux-summary-stats", ...stats));
}

const sameItems = (left, right) => left.length === right.length && left.every((item, index) => item === right[index]);
const rowsOf = (values) => values.flatMap(value => list(value?.days));

function weekSource(sources) {
  const current = sources.at(-1), previous = sources[0];
  if (sources.length < 2 || !current.value) return current;
  if (previous.value) return { value: current.value, state: previous.state === "failed" ? "failed" : current.state };
  if (previous.state === "loading") return { value: null, state: "loading" };
  return { value: current.value, state: current.state, partial: true };
}

function activePeriodSource(view, period, periodSources) {
  if (!view.live) return view.sources.at(-1);
  if (period === "week") return weekSource(periodSources);
  return periodSources.at(-1);
}

function gridOf(stage, values, axis, now) {
  const stamp = `${axis[0]}|${axis.length}|${now.toISOString().slice(0, 10)}`;
  const cache = stage.gridCache;
  if (cache && cache.stamp === stamp && sameItems(cache.values, values)) return cache;
  if (cache?.stamp !== stamp) { stage.hover = -1; stage.pinned = -1; stage.rove = -1; }
  const rows = rowsOf(values);
  stage.gridCache = { stamp, values, rows, revision: (cache?.revision || 0) + 1, grid: buildDashboardTrafficGrid(rows, axis, now) };
  return stage.gridCache;
}

function detailRow(day, bytes) {
  if (!day.rows) return [day.day, "未采集", "—", "—", "—", "—"];
  return [day.day, bytes(day.received), bytes(day.sent), bytes(day.total), `${bytes(day.peakReceiveBPS)}/s`, `${bytes(day.peakSendBPS)}/s`];
}

function paintTabs(stage) {
  stage.tabs.forEach((tab) => {
    const active = stage.view.live && tab.value === stage.period;
    if (tab.input.checked !== active) tab.input.checked = active;
    tab.element.classList.toggle("is-active", active);
  });
}

function paintHead(stage) {
  const view = stage.view;
  const ready = Boolean(view.sources.at(-1).value);
  if (stage.detailsButton.disabled !== !ready) stage.detailsButton.disabled = !ready;
  const stamp = `${view.revision}|${ready}`;
  if (stage.detailStamp === stamp) return;
  stage.detailStamp = stamp;
  const days = ready ? view.grid.days.filter(day => !day.future) : NO_ITEMS;
  stage.detailPeriod.textContent = days.length ? `${days[0].day} 至 ${days.at(-1).day}（UTC）` : "";
  stage.detailTable.updateRows(days.map(day => detailRow(day, stage.bytes)));
}

const hitOf = (stage, index) => stage.plotHost.querySelector(`.a-flux-hit[data-day="${index}"]`);

function focusedDay(stage) {
  const element = document.activeElement;
  return element && stage.plotHost.contains(element) && element.matches(".a-flux-hit") ? Number(element.dataset.day) : -1;
}

function syncRoving(stage) {
  const days = stage.plottedDays;
  let anchor = stage.rove >= 0 && stage.rove < days.length ? stage.rove : stage.pinned;
  if (anchor < 0 || anchor >= days.length) anchor = days.findIndex(day => day.day === stage.view.today);
  if (anchor < 0) anchor = days.length - 1;
  for (const hit of stage.plotHost.querySelectorAll(".a-flux-hit")) {
    const index = Number(hit.dataset.day);
    setAttr(hit, "tabindex", index === anchor ? "0" : "-1");
    setAttr(hit, "aria-pressed", String(index === stage.pinned));
  }
}

function paintPlot(stage) {
  const view = stage.view;
  if (!stage.width) return;
  const stamp = `${view.revision}|${stage.width}|${view.range.start}|${view.range.end}`;
  if (stamp === stage.plotStamp) return;
  stage.plotStamp = stamp;
  const focused = focusedDay(stage);
  const { svg, coords, days, geom } = drawPlot(view, stage.width, stage.bytes);
  stage.geom = geom;
  stage.dayCoords = coords;
  stage.plottedDays = days;
  if (stage.hover >= days.length) stage.hover = -1;
  if (stage.pinned >= days.length) stage.pinned = -1;
  if (stage.rove >= days.length) stage.rove = -1;
  if (stage.plotHost.firstChild) patch(stage.plotHost.firstChild, svg);
  else stage.plotHost.append(svg);
  syncRoving(stage);
  if (focused >= 0 && focused < days.length && focusedDay(stage) !== focused) hitOf(stage, focused)?.focus({ preventScroll: true });
}

function rangeContextText(view, period) {
  const single = view.range.start === view.range.end;
  const spanText = single ? shortDay(view.range.start) : `${shortDay(view.range.start)} 至 ${shortDay(view.range.end)}`;
  const prefix = view.live ? periodLabel(period) : view.month;
  return `${prefix} · ${spanText}（UTC）`;
}

function rankTraffic(stage) {
  const { view, gridCache } = stage;
  const raw = stage.getPolicies(), agents = stage.getAgents(), orderIDs = stage.getOrderIDs();
  const scope = stage.scopeSelect.value || "all";
  const { start, end } = view.range;
  const prev = gridCache.liveRank, now = Date.now();
  if (prev && prev.raw === raw && prev.scope === scope && prev.start === start && prev.end === end &&
      sameItems(prev.orderIDs, orderIDs) && sameItems(prev.agents, agents) && now >= prev.at && now <= prev.validUntil) {
    return prev.result;
  }
  const policies = Array.isArray(raw) ? raw : list(raw?.policies);
  const result = rankDashboardTrafficView({
    rows: gridCache.rows, history: gridCache, month: view.month, today: view.today, range: view.range,
    agents, policies, pageAgents: Array.isArray(raw) ? NO_ITEMS : list(raw?.agents),
    scope, limit: "all", orderIDs,
  });
  gridCache.liveRank = { raw, scope, start, end, orderIDs: [...orderIDs], agents: [...agents], at: now, validUntil: result.validUntil, result };
  return result;
}

function paintRankDialog(stage) {
  if (!stage.rankDialog?.open || !stage.view) return;
  const ready = Boolean(stage.view.sources.at(-1).value);
  const ranked = rankTraffic(stage);
  const items = ready ? ranked.items : NO_ITEMS;
  const text = `${rangeContextText(stage.view, stage.period)} · 共 ${ranked.totalCount} 个节点`;
  if (stage.rankMeta.textContent !== text) stage.rankMeta.textContent = text;
  const context = { bytes: stage.bytes, scale: ranked.maxUsed, inModal: true };
  patch(stage.rankModalList, node("ol", { className: "a-flux-lane-list a-flux-rank-modal-list", "aria-label": "全部节点流量排行" },
    items.map((item, idx) => laneNode(stage.ctx, item, context, idx + 1))));
  stage.rankModalList.toggleAttribute("hidden", !items.length);
  stage.rankModalEmpty.toggleAttribute("hidden", items.length > 0);
}

function paintNodeDialog(stage) {
  if (!stage.nodeDialog?.open || !stage.view || !stage.nodeDialogID) return;
  const ranked = rankTraffic(stage);
  const item = ranked.items.find(entry => entry.agentID === stage.nodeDialogID);
  if (!item) return;
  const meta = item.agent || { id: item.agentID, name: item.agentID, region_code: "" };
  const bar = laneBar(item, ranked.maxUsed, 440);
  patch(stage.nodeDialogBody, el("div", "a-flux-node-modal-body",
    el("div", "a-flux-node-modal-head",
      el("div", "a-flux-node-modal-id",
        nodeRegionFlag(stage.ctx, meta),
        span("a-con-label", rangeContextText(stage.view, stage.period)),
        laneTag(item)),
      node("strong", { className: "a-flux-node-modal-total" }, stage.bytes(item.used))),
    el("div", "a-flux-lane-track-wrap", bar),
    laneInspect(item, stage.bytes)));
}

function paintLanes(stage) {
  const view = stage.view;
  if (!view) return;
  const ranked = rankTraffic(stage);
  const main = view.sources.at(-1);
  const ready = Boolean(main?.value);
  const mainState = main?.state;
  const trafficState = stage.trafficState();
  const items = ready ? ranked.items.slice(0, LANE_FOLD) : NO_ITEMS;
  const stamp = JSON.stringify([ready, mainState, trafficState, view.range, ranked.totalCount, ranked.maxUsed, items.map(laneSignature)]);
  if (stamp !== stage.laneStamp) {
    stage.laneStamp = stamp;
    const context = { bytes: stage.bytes, scale: ranked.maxUsed };
    patch(stage.laneList, node("ol", { className: "a-flux-lane-list", "aria-label": "节点流量排行" }, items.map((item, index) => laneNode(stage.ctx, item, context, index + 1))));
    stage.laneList.hidden = !items.length;
    stage.lanesEmpty.hidden = items.length > 0;
    if (!items.length) {
      const state = mainState || trafficState;
      stage.lanesEmpty.classList.toggle("bad", !ready && (state === "failed" || state === "denied"));
      stage.lanesEmpty.textContent = !ready
        ? (PERIOD_STATES[state] || "读取中…")
        : "当前周期暂无节点流量记录";
    }

    stage.fold.hidden = !ready || !ranked.totalCount;
    stage.fold.textContent = `全部 ${ranked.totalCount} 个`;
  }
  paintRankDialog(stage);
  paintNodeDialog(stage);
}

function applyCursor(stage) {
  const view = stage.view;
  if (!view || !stage.width) return;
  const days = stage.plottedDays;
  const active = stage.hover >= 0 && stage.hover < days.length
    ? stage.hover
    : (stage.pinned >= 0 && stage.pinned < days.length ? stage.pinned : -1);
  const guide = stage.plotHost.querySelector(".a-flux-guide");
  const dotRx = stage.plotHost.querySelector(".a-flux-dot-rx");
  const dotTx = stage.plotHost.querySelector(".a-flux-dot-tx");
  const coord = active >= 0 ? stage.dayCoords?.[active] : null;

  if (guide && dotRx && dotTx) {
    guide.toggleAttribute("hidden", !coord);
    dotRx.toggleAttribute("hidden", !coord);
    dotTx.toggleAttribute("hidden", !coord);
    if (coord) {
      const x = fixed(coord.x);
      setAttr(guide, "x1", x);
      setAttr(guide, "x2", x);
      setAttr(guide, "class", active === stage.pinned ? "a-flux-guide is-pinned" : "a-flux-guide");
      const centered = coord.rxY === coord.txY && coord.rxY === PLOT_BASE;
      setAttr(dotRx, "cx", fixed(centered ? coord.x : coord.rxX));
      setAttr(dotRx, "cy", fixed(coord.rxY));
      setAttr(dotTx, "cx", fixed(centered ? coord.x : coord.txX));
      setAttr(dotTx, "cy", fixed(coord.txY));
    }
  }

  const entry = days[active];
  const tip = stage.tooltip;
  tip.hidden = !coord;
  if (coord) {
    const title = `${entry.day} ${WEEKDAYS[weekdayOf(entry.day)]}`;
    const detail = entry.rows
      ? [span("a-flux-tip-total", `合计 ${stage.bytes(entry.total)}`),
        legendKey("is-rx", `接收 ${stage.bytes(entry.received)}`),
        legendKey("is-tx", `发送 ${stage.bytes(entry.sent)}`)]
      : [span("a-flux-tip-total", stage.bytes(0)), span("a-muted", "未采集")];
    const content = el("div", "a-flux-tip-body", node("strong", {}, title), detail);
    if (tip.firstChild) patch(tip.firstChild, content);
    else tip.append(content);
    const frame = stage.plotFrame.getBoundingClientRect();
    const card = tip.getBoundingClientRect();
    const svgBox = stage.plotHost.firstChild.getBoundingClientRect();
    const x = svgBox.left - frame.left + coord.x * svgBox.width / stage.width;
    const right = x + 12;
    const left = x - card.width - 12;
    const min = Math.max(0, 8 - frame.left);
    const max = Math.min(frame.width, document.documentElement.clientWidth - frame.left - 8) - card.width;
    const fitsBeside = right <= max || left >= min;
    const preferred = right <= max ? right : left;
    const tipLeft = Math.max(min, Math.min(max, preferred));
    const firstDot = svgBox.top - frame.top + Math.min(coord.rxY, coord.txY);
    const lastDot = svgBox.top - frame.top + Math.max(coord.rxY, coord.txY);
    const above = firstDot - card.height - 8;
    const top = fitsBeside ? firstDot - 10 : above >= 0 ? above : lastDot + 8;
    const bottom = svgBox.top - frame.top + PLOT_BASE - 3;
    stage.moveTooltip(tipLeft, Math.max(0, Math.min(bottom - card.height, top)));
  }
  for (const label of stage.plotHost.querySelectorAll(".a-flux-tick-label")) {
    label.classList.toggle("is-active", Number(label.dataset.day) === active);
  }

  const failed = stage.trafficState() === "failed";
  const fresh = active >= 0
    ? daySummary(days[active], active === stage.pinned, stage.bytes, failed)
    : rangeSummary(view, stage.period, stage.activeSource, stage.bytes, failed);
  patch(stage.summaryHost, fresh);
}

function paintStage(stage) {
  const now = new Date(), today = now.toISOString().slice(0, 10);
  const month = stage.getDisplayedMonth(), live = month === today.slice(0, 7);
  const periodSources = dashboardTrafficPeriodMonths(now).map(stage.source);
  const sources = live ? periodSources : [stage.source(month)];
  const cached = gridOf(stage, sources.map(item => item.value), dashboardTrafficAxis(month, now), now);
  stage.view = { grid: cached.grid, revision: cached.revision, range: dashboardTrafficRange(stage.period, month, now), today, month, live, sources };
  stage.activeSource = activePeriodSource(stage.view, stage.period, periodSources);
  paintTabs(stage);
  paintHead(stage);
  paintPlot(stage);
  paintLanes(stage);
  applyCursor(stage);
}

function indexAt(stage, clientX, clientY) {
  const days = stage.plottedDays;
  const frame = stage.plotHost.querySelector("svg");
  const box = frame?.getBoundingClientRect();
  if (!days.length || !box || box.width <= 0 || !stage.width) return -1;
  const x = (clientX - box.left) * stage.width / box.width;
  if (clientY < box.top + PLOT_TOP - 4 || clientY > box.bottom - 2) return -1;
  if (x < PAD_LEFT || x > stage.geom.edge(days.length)) return -1;
  return days.findIndex((_, index) => x <= stage.geom.edge(index + 1));
}

function setHover(stage, index) {
  if (stage.hover === index) return;
  stage.hover = index;
  applyCursor(stage);
}

function togglePin(stage, index) {
  if (index < 0) return;
  stage.pinned = stage.pinned === index ? -1 : index;
  syncRoving(stage);
  applyCursor(stage);
}

function focusDay(stage, target) {
  if (!target.matches?.(".a-flux-hit")) return;
  stage.rove = Number(target.dataset.day);
  syncRoving(stage);
  setHover(stage, stage.rove);
}

function plotKey(stage, event) {
  const current = focusedDay(stage);
  if (current < 0) return;
  if (event.key === "Escape" && stage.pinned >= 0) { togglePin(stage, stage.pinned); return; }
  if (event.key === "Enter" || event.key === " ") { event.preventDefault(); togglePin(stage, current); return; }
  const hits = [...stage.plotHost.querySelectorAll(".a-flux-hit")];
  const at = hits.findIndex(hit => Number(hit.dataset.day) === current);
  const moves = { ArrowLeft: at - 1, ArrowRight: at + 1, Home: 0, End: hits.length - 1 };
  if (!Object.hasOwn(moves, event.key)) return;
  event.preventDefault();
  hits[Math.max(0, Math.min(hits.length - 1, moves[event.key]))].focus({ preventScroll: true });
}

function plotClick(stage, event) {
  const hit = event.target.closest?.(".a-flux-hit");
  togglePin(stage, hit ? Number(hit.dataset.day) : indexAt(stage, event.clientX, event.clientY));
}

function openNodeDialog(stage, agentID) {
  if (!stage.view || !agentID) return;
  const ranked = rankTraffic(stage);
  const item = ranked.items.find(entry => entry.agentID === agentID);
  if (!item) return;
  const name = item.agent?.name || item.agentID || "关联节点";
  stage.nodeDialogID = agentID;
  stage.nodeDialog?.close();
  stage.nodeDialogBody = el("div", "a-flux-node-modal-body");
  const id = pathID(agentID);
  const footer = actions(link("流量", `#traffic?agent=${id}`),
    stage.canNodes && link("节点", `#node-settings?agent=${id}`), button("关闭", () => box.close()));
  const box = stage.ctx.dialog(`${name} · 流量详情`, stack(stage.nodeDialogBody, footer), { size:"lg", surface: "a-flux-dialog", fixedFooter: true });
  stage.nodeDialog = box;
  paintNodeDialog(stage);
}

function trafficDialog(stage, title, content) {
  const footer = actions(button("关闭", () => box.close()), link("流量管理", "#traffic", "primary"));
  const box = stage.ctx.dialog(title, stack(content, footer), { wide: true, size:"lg", surface: "a-flux-dialog", fixedFooter: true });
  return box;
}

function openRankDialog(stage) {
  if (stage.rankDialog?.open || !stage.view) return;
  const legend = el("div", "a-flux-legend", legendKey("is-rx", "接收"), legendKey("is-tx", "发送"));
  const head = el("div", "a-flux-rank-modal-head", stage.rankMeta, legend);
  stage.rankDialog = trafficDialog(stage, "节点流量排行", stack(head, stage.rankModalList, stage.rankModalEmpty));
  paintRankDialog(stage);
}

function laneClick(stage, event) {
  const toggle = event.target.closest?.(".a-flux-lane-row")?.querySelector("[data-lane]");
  if (!toggle) return;
  openNodeDialog(stage, toggle.dataset.lane);
}

function selectPeriod(stage, value) {
  stage.periodTouched = true;
  stage.period = value;
  stage.rove = -1;
  stage.ctx.preferences?.patch("dashboard", { traffic_period: value });
  stage.pinned = -1;
  stage.hover = -1;
  const current = utcMonth();
  if (stage.getMonth() === current) { paintStage(stage); return; }
  stage.monthInput.value = current;
  stage.monthInput.dispatchEvent(new Event("change", { bubbles: true }));
}

function changeMonth(stage) {
  if (!validTrafficMonth(stage.monthInput.value)) {
    stage.monthInput.value = stage.getMonth();
    stage.ctx.announce("请输入有效且不晚于当前月份的月份（YYYY-MM）。", "warn");
    return;
  }
  stage.pinned = -1;
  stage.hover = -1;
  stage.onMonth(stage.monthInput.value);
  paintStage(stage);
}

function openDetails(stage) {
  if (stage.dialog?.open) return;
  stage.dialog = trafficDialog(stage, "流量明细", stack(stage.detailPeriod, stage.detailTable));
}

function observeWidths(stage) {
  const applyPlot = (value) => {
    const next = Math.round(value);
    if (next <= 0 || next === stage.width) return;
    stage.width = next;
    if (stage.view) paintStage(stage);
  };
  if (typeof ResizeObserver !== "function") {
    applyPlot(stage.plotHost.clientWidth || 640);
    return;
  }
  let resizeFrame = 0;
  let pendingWidth = 0;
  const observer = new ResizeObserver(([entry]) => {
    pendingWidth = entry.contentRect.width;
    cancelAnimationFrame(resizeFrame);
    resizeFrame = requestAnimationFrame(() => {
      resizeFrame = 0;
      if (!stage.ctx.signal.aborted) applyPlot(pendingWidth);
    });
  });
  observer.observe(stage.plotHost);
  stage.ctx.signal.addEventListener("abort", () => {
    cancelAnimationFrame(resizeFrame);
    observer.disconnect();
  }, { once: true });
}

function bindStage(stage) {
  const { ctx, plotHost } = stage;
  const signal = ctx.signal;
  plotHost.addEventListener("mousedown", (event) => event.preventDefault(), { signal });
  plotHost.addEventListener("pointermove", (event) => { if (event.pointerType === "mouse") setHover(stage, indexAt(stage, event.clientX, event.clientY)); }, { signal });
  plotHost.addEventListener("pointerleave", () => setHover(stage, focusedDay(stage)), { signal });
  plotHost.addEventListener("click", (event) => plotClick(stage, event), { signal });
  plotHost.addEventListener("focusin", (event) => focusDay(stage, event.target), { signal });
  plotHost.addEventListener("focusout", () => setHover(stage, -1), { signal });
  plotHost.addEventListener("keydown", (event) => plotKey(stage, event), { signal });
  stage.laneList.addEventListener("click", (event) => laneClick(stage, event), { signal });
  stage.rankModalList.addEventListener("click", (event) => laneClick(stage, event), { signal });
  stage.fold.addEventListener("click", () => openRankDialog(stage), { signal });
  stage.monthInput.addEventListener("change", () => changeMonth(stage), { signal });
  bindPreferenceFields(ctx, "dashboard", [stage.monthField], { restore: () => changeMonth(stage), valid: (_, value) => validTrafficMonth(value) });
  stage.scopeSelect.addEventListener("change", () => paintLanes(stage), { signal });
  bindPreferenceFields(ctx, "dashboard", [stage.scopeField], { restore: () => paintLanes(stage) });
  void ctx.preferences?.ready().then(() => {
    if (!ctx.current() || stage.periodTouched) return;
    const saved = ctx.preferences.get("dashboard").traffic_period;
    if (PERIODS.some(([key]) => key === saved) && stage.period !== saved) {
      stage.period = saved;
      paintStage(stage);
    }
  });
  signal.addEventListener("abort", () => {
    stage.dialog?.close();
    stage.rankDialog?.close();
    stage.nodeDialog?.close();
  }, { once: true });
}

const DETAIL_COLUMNS = ["日期", "接收", "发送", "合计", "接收峰值", "发送峰值"];
const RANK_SCOPES = [["all", "全部用户"], ["current", "当前用户"]];

function buildStage(ctx, options) {
  const saved = ctx.preferences?.get("dashboard").traffic_period;
  const stage = {
    ctx, ...options,
    period: PERIODS.some(entry => entry[0] === saved) ? saved : "month", periodTouched: false,
    canNodes: ctx.can("agents.read"),
    width: 0, geom: null, dayCoords: [], plottedDays: [], hover: -1, pinned: -1, rove: -1,
    nodeDialogID: "",
    view: null, activeSource: null, dialog: null, rankDialog: null, nodeDialog: null, nodeDialogBody: null,
    plotStamp: "", laneStamp: "", detailStamp: "", gridCache: null,
  };
  stage.tabs = PERIODS.map(entry => createPeriodTab(entry, value => selectPeriod(stage, value)));
  stage.summaryHost = el("div", "a-flux-summary");
  stage.plotHost = el("div", "a-flux-plot");
  const { tip, overlay, move } = createChartTooltip("a-flux-tooltip");
  stage.tooltip = tip;
  stage.moveTooltip = move;
  stage.plotFrame = el("div", "a-flux-plot-frame", stage.plotHost, overlay);
  stage.mainPane = el("div", "a-flux-main", stage.summaryHost, stage.plotFrame);

  stage.fold = node("button", { type: "button", className: "a-button", "aria-haspopup": "dialog", hidden: true });
  stage.lanesHead = el("div", "a-flux-lanes-head", span("a-flux-side-title", `Top ${LANE_FOLD} 节点`), stage.fold);
  stage.laneList = node("ol", { className: "a-flux-lane-list", "aria-label": "节点流量排行" });
  stage.lanesEmpty = el("p", "a-flux-lanes-empty a-muted", "读取中…");
  stage.lanesEmpty.hidden = true;
  stage.sidePane = el("div", "a-flux-side", stage.lanesHead, stage.laneList, stage.lanesEmpty);

  stage.rankMeta = el("span", "a-muted");
  stage.rankModalList = node("ol", { className: "a-flux-lane-list a-flux-rank-modal-list", "aria-label": "全部节点流量排行" });
  stage.rankModalEmpty = el("p", "a-flux-lanes-empty a-muted", "当前周期暂无节点流量记录");
  stage.rankModalEmpty.hidden = true;
  stage.monthField = field("月份（YYYY-MM）", "traffic_month", options.getMonth(), {
    type: "text", pattern: MONTH_PATTERN, maxlength: 7, size: 7, placeholder: "YYYY-MM", required: true,
  });
  stage.monthField.classList.add("a-dash-inline-field");
  stage.monthInput = stage.monthField.querySelector("input");
  stage.scopeField = field("范围", "traffic_rank_scope", "all", { options: RANK_SCOPES, "aria-label": "排行统计范围" });
  stage.scopeField.classList.add("a-dash-inline-field");
  stage.scopeSelect = stage.scopeField.querySelector("select");
  stage.detailTable = table(DETAIL_COLUMNS, NO_ITEMS, { label: "每日流量明细", paginate: 10, rowKey: row => row[0] });
  stage.detailPeriod = el("span", "a-muted");
  stage.detailsButton = button("明细", () => openDetails(stage));

  const tools = el("div", "a-actions a-con-tools", stage.monthField, stage.scopeField, stage.detailsButton);
  const tabGroup = node("div", { className: "a-flux-tabs", role: "radiogroup", "aria-label": "统计周期" }, stage.tabs.map(t => t.element));
  const head = el("div", "a-card-head a-flux-head",
    el("div", "a-flux-head-left", node("h2", {}, "监控端口流量"), tabGroup),
    tools);
  stage.element = node("section", { className: "a-card a-flux" },
    head,
    el("div", "a-flux-split", stage.mainPane, stage.sidePane));
  return stage;
}

export function createTrafficStage(ctx, options) {
  const stage = buildStage(ctx, options);
  bindStage(stage);
  observeWidths(stage);
  return { element: stage.element, paint: () => paintStage(stage) };
}

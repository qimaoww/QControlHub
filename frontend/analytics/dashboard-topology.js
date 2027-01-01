import { sameReadValue, settleHistorySelection } from "../modules/read-coordinator.js";
import { skeletonBlock } from './loading.js';
import {
  buildProbeGroupModels,
  buildProbeTopologyModel,
  domainGroupForProbeGroup,
  filterAndSortProbeGroups,
  mergeProbeGroupOrder,
  probeDirectionOutcome,
  resolveSelectedProbeGroup,
  summarizeProbeGroups,
} from "../modules/dashboard-model.js";
import { figure, progressBar } from "./dashboard-console.js";
import {
  blendLinkCamera,
  clusterFocusCamera3D,
  compareColorClass,
  extractPublicTargets,
  fleetLinkCamera,
  linkMapCamera,
  linkMapSize,
  openingLinkCamera,
  renderFleetLinkMap,
  renderLinkMap,
  renderLinkTrace,
  rotateLinkCamera,
  sameLinkCamera,
  zoomLinkCamera,
} from "./dashboard-linkmap.js";
import {
  formatDirBadgeMetric,
  formatHopProtocolSummary,
  formatLoss,
  formatMs,
  probeHistoryRange,
  renderProbeHistory,
  renderTopologyRoutePane,
} from "./dashboard-topo-shared.js";

import { listen, patch } from "./live-dom.js";
import { bindNodeOrdering } from "./node-ordering.js";
import { button, dragHandle, empty, muted, node, notice, pathID, section, statusBadge, table } from "./ui.js";

const VALID_TOPO_DOMAINS = new Set([
  "all",
  "domain:multihop",
  "domain:apac",
  "domain:emea",
  "domain:amer",
  "domain:cross",
  "domain:external",
]);
const VALID_TOPO_FILTERS = new Set(["all", "abnormal", "running", "multihop", "paused"]);
const VALID_TOPO_SORTS = new Set(["default", "manual", "abnormal", "latency_desc", "loss_desc", "name_asc"]);
const VALID_TOPO_DIRS = new Set(["both", "forward", "reverse"]);

function normalizeDomainPref(value) {
  const s = String(value || "").trim();
  if (!s || s === "all") return "all";
  return VALID_TOPO_DOMAINS.has(s) ? s : "all";
}

function patchChildren(host, items) {
  const normalized = items.filter(Boolean);
  const fresh = node(host.tagName.toLowerCase(), { className: host.className }, ...normalized);
  for (const attr of host.attributes) {
    if (attr.name !== "class" && !fresh.hasAttribute(attr.name)) {
      fresh.setAttribute(attr.name, attr.value);
    }
  }
  patch(host, fresh);
}

const keyed = (key, el) => {
  if (el?.setAttribute) el.setAttribute("data-refresh-key", key);
  return el;
};

const keyedStatus = (text, tone, refreshKey) => keyed(refreshKey, statusBadge(text, tone));

function directionLabel(dir) {
  if (dir === "forward") return "去程";
  if (dir === "reverse") return "回程";
  return "双向";
}

function renderStageTitle(group, title, key) {
  return node("div", { className: "a-lm-stage-title", title: group?.routeText, "data-refresh-key": key },
    node("strong", { className: "a-lm-stage-name" }, group ? group.groupName : title),
    group ? node("span", { className: "a-lm-stage-count" }, `${group.nodes.length} 站 · ${group.hopCount} 跳`) : null);
}

const NBSP = String.fromCharCode(160);
const BLANK_FIGURE = Object.freeze(["—", ""]);

function latencyParts(ms) {
  if (typeof ms !== "number" || !Number.isFinite(ms)) return BLANK_FIGURE;
  return [ms.toFixed(ms >= 100 ? 0 : 1), `${NBSP}ms`];
}

function directionReading(dir, ready) {
  if (!dir || !dir.available) {
    return { parts: BLANK_FIGURE, note: ready ? "待采样" : "暂不可用" };
  }
  if (!dir.outcome) return { parts: BLANK_FIGURE, note: "待采样" };
  if (dir.outcome === "inconclusive") return { parts: BLANK_FIGURE, note: dir.error || "探测未完成" };
  if (dir.outcome === "unreachable") {
    if (dir.tcpStatus === "refused") {
      return { parts: BLANK_FIGURE, note: dir.error || "已响应 · 拒绝连接" };
    }
    return { parts: BLANK_FIGURE, note: "不可达 · 100% 丢包" };
  }
  return { parts: latencyParts(dir.avgMS) };
}

const railText = (key, className, text) => node("span", { className, "data-refresh-key": key }, text);

function inspectorFigures(readings) {
  return node("div", { className: "a-topo-inspector-metrics", "data-refresh-key": "metrics" },
    readings.map(({ label, parts, note }) => node("div", { className: "a-topo-inspector-reading", "data-refresh-key": label },
      node("span", { className: "a-con-label" }, label), figure(parts),
      note ? node("span", { className: "a-con-note" }, note) : null,
    )));
}

function lossTone(loss) {
  return loss >= 100 ? "is-bad" : loss > 0 ? "is-warn" : "";
}

function inspectorDetails(readings) {
  const sampled = readings.filter(({ dir, parts }) => dir && parts !== BLANK_FIGURE);
  if (!sampled.length) return null;
  const details = dir => {
    const hasP95 = dir.p95MS != null && Number.isFinite(dir.p95MS);
    const firstLabel = hasP95 ? "P95" : "区间";
    const firstValue = hasP95
      ? formatMs(dir.p95MS, 1)
      : (dir.minMS != null && dir.maxMS != null ? `${Math.round(dir.minMS)}–${Math.round(dir.maxMS)} ms` : "—");
    return {
      firstLabel,
      firstValue,
      jitter: formatMs(dir.stdevMS, 1),
      loss: formatLoss(dir.lossPercent),
    };
  };
  if (readings.length === 1) {
    const { dir } = sampled[0];
    const info = details(dir);
    return node("div", { className: "a-topo-detail-band", "data-refresh-key": "detail" },
      [
        [info.firstLabel, info.firstValue, ""],
        ["抖动", info.jitter, ""],
        ["丢包率", info.loss, lossTone(dir.lossPercent)],
      ].map(([label, value, tone]) => node("div", {},
        node("span", { className: "a-con-label" }, label),
        node("strong", { className: tone }, value),
      )));
  }
  return node("div", { className: "a-topo-detail-band is-dual", "data-refresh-key": "detail" },
    sampled.map(({ short, dir }) => {
      const info = details(dir);
      const lead = info.firstLabel === "P95" ? `P95 ${info.firstValue}` : info.firstValue;
      return node("div", { className: "a-topo-detail-row", "data-refresh-key": short },
        node("strong", {}, short),
        node("span", {}, `${lead} · 抖动 ${info.jitter}`),
        node("strong", { className: lossTone(dir.lossPercent) }, info.loss),
      );
    }));
}

function renderStatusDot(group, {
  active = false,
  pinnedSlot = null,
  refreshKey = undefined,
} = {}) {
  const tone = group?.overall?.statusBadge?.tone || "";
  const extra = refreshKey ? { "data-refresh-key": refreshKey } : {};
  if (pinnedSlot != null) {
    return node("span", {
      className: `a-con-link-gdot ${compareColorClass(pinnedSlot)}${tone === "bad" ? " is-bad" : ""}`,
      "aria-hidden": "true",
      ...extra,
    });
  }
  const showAccent = active && tone !== "bad" && tone !== "warn";
  return node("span", {
    className: `a-topo-dot is-${tone || "idle"}${showAccent ? " is-accent" : ""}`,
    "aria-hidden": "true",
    ...extra,
  });
}

function sampleAge(timestamp) {
  const seconds = Math.max(0, Math.floor((Date.now() - Date.parse(timestamp)) / 1000));
  if (seconds < 60) return `${seconds}秒前`;
  if (seconds < 3600) return `${Math.floor(seconds / 60)}分钟前`;
  if (seconds < 86400) return `${Math.floor(seconds / 3600)}小时前`;
  return `${Math.floor(seconds / 86400)}天前`;
}

function sampleTime(timestamp, formatDate) {
  return Number.isFinite(Date.parse(timestamp))
    ? node("time", {
        className: "a-con-link-time",
        datetime: timestamp, title: formatDate(timestamp), "data-refresh-key": "sampled",
      }, sampleAge(timestamp))
    : null;
}

function railTrace(group, metricDir) {
  const trace = renderLinkTrace(group, metricDir);
  if (!trace) return null;
  return node("div", { className: "a-con-link-trace", "data-refresh-key": "trace" },
    node("div", { className: "a-topo-inspector-head a-con-note" },
      railText("title", "", "近期波动"),
      railText("range", "", `近 ${trace.count} 次`),
    ),
    trace.svg);
}

function makeNativeSelect({ name, ariaLabel, options, value, onChange, refreshKey, refreshOptions = false, className = "" }) {
  const select = node("select", {
    name,
    "aria-label": ariaLabel,
    "data-refresh-key": refreshKey,
    "data-refresh-options": refreshOptions ? "" : undefined,
    onchange: (event) => onChange(event.currentTarget.value),
  },
    node("button", { type: "button", tabindex: "-1" }, node("selectedcontent")),
    ...options.map(([val, label]) => node("option", { value: val }, label)),
  );
  select.value = value;
  return node("div", { className: `a-field ${className}`.trim(), "data-refresh-key": `${refreshKey}-wrap` }, select);
}

function groupMetricText(group, metricDir = "both") {
  const flags = { ready: group.availability.ready };
  const { forward, reverse } = group.overall;
  if (metricDir === "reverse") {
    return group.bidirectional ? formatDirBadgeMetric(reverse, flags) : "单向";
  }
  if (metricDir === "both" && group.bidirectional && forward.outcome !== "unreachable") {
    if (reverse?.outcome === "unreachable" || (!forward.reached && reverse?.reached)) {
      return formatDirBadgeMetric(reverse, flags);
    }
    if (forward.reached && reverse?.lossPercent > (forward.lossPercent ?? 0)) {
      return formatDirBadgeMetric({ ...forward, lossPercent: reverse.lossPercent }, flags);
    }
  }
  return formatDirBadgeMetric(forward, flags);
}

export function createDashboardTopologySection(ctx, {
  date,
  getAgents,
  getOrderIDs,
  getProbes,
  getStates,
  probeController = null,
  isStandalonePage = false,
}) {
  const canReadProbes = () => ctx.can("agents.read") && ctx.can("tasks.read");
  const canViewSurface = () => (isStandalonePage ? (ctx.can("agents.read") || ctx.can("traffic.read")) : canReadProbes());
  const canExecuteProbes = () => Boolean(probeController?.canExecute && canReadProbes());
  const allowMotion = () => {
    if (document.documentElement.dataset.themeMotion === "off") return false;
    return !window.matchMedia?.("(prefers-reduced-motion: reduce)")?.matches;
  };

  let disposed = false;
  let paintScheduled = false;
  let paintForced = false;
  let lastPaintSignature;
  let observedWidth = 0;
  const historyPage = isStandalonePage ? "topology" : "dashboard";
  const historyPreference = isStandalonePage ? "history_range" : "topo_history_range";
  let historyRange = "1h";
  let historyTouched = false;
  let historyState = null;
  let historyRequest = null;
  let historyChartWidth = 248;

  const historyHop = group => {
    const [type, rawIndex] = focusedItemKey.split(":");
    const index = Number(rawIndex);
    if (type === "hop") return group.hops[index];
    if (type === "node") return group.hops[index] || group.hops[index - 1];
    return null;
  };

  const updateHistory = (group, force = false) => {
    const hop = group && historyHop(group)?.hopIndex;
    const key = group ? JSON.stringify([group.id, historyRange, hop ?? null]) : "";
    const stamp = group ? `${group.raw.revision ?? ""}|${group.overall.sampledAt ?? ""}` : undefined;
    if (!force && (historyState?.key || "") === key && historyState?.stamp === stamp) return;
    historyRequest?.abort();
    historyRequest = null;
    if (!group) { historyState = null; return; }
    const controller = new AbortController();
    historyRequest = controller;
    const switching = historyState && historyState.key !== key;
    const existing = historyState?.key === key ? historyState : {};
    const state = historyState = { ...existing, key, stamp, busy: true, error: false };
    const query = new URLSearchParams({ range: historyRange });
    if (hop != null) query.set("hop", hop);
    void (async () => {
      try {
        if (switching && !force && !await settleHistorySelection(controller.signal)) return;
        const data = await ctx.api(`/dashboard/probes/${pathID(group.id)}/history?${query}`, {
          signal: AbortSignal.any([ctx.signal, controller.signal, AbortSignal.timeout(12000)]),
        });
        if (historyState === state && ctx.current()) state.data = data;
      } catch (error) {
        if (historyState === state && !controller.signal.aborted && ctx.current() && !error.intentionalCancellation) {
          state.error = true;
          if (!existing.error || force) ctx.announce(state.data ? "历史更新失败，保留上次数据" : "历史读取失败", "error");
        }
      } finally {
        if (historyState === state && !controller.signal.aborted && ctx.current()) {
          state.busy = false;
          schedulePaint(true);
        }
      }
    })();
  };

  const changeHistoryRange = next => {
    if (next === historyRange) return;
    historyTouched = true;
    historyRange = next;
    ctx.preferences?.patch?.(historyPage, { [historyPreference]: next });
    paint(true);
  };
  const historyView = (group, showSummary) => renderProbeHistory(historyState, {
    width: historyChartWidth, height: isStandalonePage ? 104 : 88, range: historyRange, onRange: changeHistoryRange, showSummary,
    metricDir: isStandalonePage ? topoMetricDir : "both",
    gradKey: `${historyPage}-${group.id}`,
    onRetry: () => { updateHistory(group, true); paint(true); },
  });

  // Dashboard single-group preferences (page = "dashboard")
  let dashGroupName = "";
  let dashGroupTouched = false;

  // Standalone #topology workspace preferences (page = "topology")
  let topoDomainGroup = "all";
  let topoSelectedGroup = "";
  let topoStatusFilter = "all";
  let topoSortBy = "default";
  let topoGroupOrder = [];
  let orderDraft = null;
  let topoMetricDir = "both";
  let topoDomainTouched = false;
  let topoGroupTouched = false;
  let topoFilterTouched = false;
  let topoSortTouched = false;
  let topoDirTouched = false;

  // Standalone #topology route panel preferences & ephemeral live-trace state
  let routeMode = "mtr";
  let routeProtocol = "";
  let routeMaskIP = false;
  let routeDirection = "forward";
  let routeModeTouched = false;
  let routeProtocolTouched = false;
  let routeMaskTouched = false;
  let routeDirectionTouched = false;
  let routePortDraft = "";
  let routePortKey = "";
  let routeState = null;
  let routeRequest = null;
  let routePollRequest = null;
  let routePollTimer = null;
  let routePollTick = 0;

  const ACTIVE_ROUTE_STATES = new Set(["preparing", "ready", "running", "stopping"]);

  const clearRoutePoller = () => {
    if (routePollTimer) {
      clearTimeout(routePollTimer);
      routePollTimer = null;
    }
    routePollRequest?.abort();
    routePollRequest = null;
  };

  const stopActiveRouteSession = (prevState, { keepalive = false } = {}) => {
    const sess = prevState?.liveSession;
    if (!sess || !["preparing", "ready", "running"].includes(sess.state) || !canExecuteProbes()) return;
    void ctx.api(`/dashboard/probes/${pathID(prevState.pairID)}/routes/stop`, {
      method: "POST",
      ...(keepalive ? { keepalive: true } : {}),
    }).catch(() => {});
  };

  const activeRouteHopIndex = (group) => {
    if (!group?.hops?.length) return 0;
    const [type, rawIndex] = focusedItemKey.split(":");
    const index = Number(rawIndex);
    if (type === "hop" && Number.isInteger(index) && index >= 0 && index < group.hops.length) return index;
    if (type === "node" && Number.isInteger(index) && index >= 0) return Math.min(index, group.hops.length - 1);
    return 0;
  };

  const effectiveRouteDirection = (group, hopIndex) => {
    const hop = group?.hops?.[hopIndex];
    if (!hop?.bidirectional) return "forward";
    return routeDirection === "reverse" ? "reverse" : "forward";
  };

  const effectiveRouteProtocol = (group) => {
    if (routeProtocol === "icmp" || routeProtocol === "tcp") return routeProtocol;
    return group?.protocol === "tcp" ? "tcp" : "icmp";
  };

  const effectiveRoutePort = (group, hop, dir) => {
    const basePort = dir === "reverse"
      ? (hop?.reversePort || group?.port || 443)
      : (hop?.forwardPort || group?.port || 443);
    const key = `${group?.id || ""}:${hop?.hopIndex ?? 0}:${dir}`;
    if (routePortKey !== key) {
      routePortKey = key;
      routePortDraft = String(basePort);
    }
    const parsed = Number(String(routePortDraft || "").trim());
    return Number.isInteger(parsed) && parsed >= 1 && parsed <= 65535 ? parsed : basePort;
  };

  const scheduleRoutePoll = (state) => {
    clearRoutePoller();
    if (!state || routeState !== state || disposed || !ctx.current()) return;
    const sess = state.liveSession;
    if (!sess?.id || !ACTIVE_ROUTE_STATES.has(sess.state)) return;
    routePollTimer = setTimeout(() => {
      routePollTimer = null;
      if (routeState !== state || disposed || !ctx.current()) return;
      const controller = new AbortController();
      routePollRequest = controller;
      void (async () => {
        try {
          const fresh = await ctx.api(`/network-diagnostics/${pathID(sess.id)}`, {
            signal: AbortSignal.any([ctx.signal, controller.signal, AbortSignal.timeout(10000)]),
          });
          if (routeState !== state || controller.signal.aborted || !ctx.current()) return;
          state.liveSession = fresh;
          routePollTick += 1;
          if (ACTIVE_ROUTE_STATES.has(fresh.state)) {
            schedulePaint(true);
            scheduleRoutePoll(state);
          } else {
            state.stopping = false;
            clearRoutePoller();
            updateRouteHistory(lastActiveGroup, true);
            schedulePaint(true);
          }
        } catch (error) {
          if (routeState !== state || controller.signal.aborted || !ctx.current() || error.intentionalCancellation) return;
          scheduleRoutePoll(state);
        }
      })();
    }, 1000);
  };

  const updateRouteHistory = (group, force = false) => {
    if (!isStandalonePage) return;
    const hopIndex = group ? activeRouteHopIndex(group) : 0;
    const direction = group ? effectiveRouteDirection(group, hopIndex) : "forward";
    const key = group ? JSON.stringify([group.id, hopIndex, direction]) : "";
    const stamp = group ? `${group.raw.revision ?? ""}|${group.overall.sampledAt ?? ""}` : "";
    if (!force && (routeState?.key || "") === key && routeState?.stamp === stamp) return;
    const prev = routeState;
    routeRequest?.abort();
    routeRequest = null;
    if (prev && prev.key !== key) {
      clearRoutePoller();
      stopActiveRouteSession(prev);
    }
    if (!group) {
      routeState = null;
      return;
    }
    const controller = new AbortController();
    routeRequest = controller;
    const existing = prev?.key === key ? prev : {};
    const state = routeState = {
      ...existing,
      key,
      stamp,
      pairID: group.id,
      hopIndex,
      direction,
      busy: true,
      error: false,
    };
    const query = new URLSearchParams({ hop: String(hopIndex), direction });
    void (async () => {
      try {
        if (prev && prev.key !== key && !force && !await settleHistorySelection(controller.signal)) return;
        const data = await ctx.api(`/dashboard/probes/${pathID(group.id)}/routes?${query}`, {
          signal: AbortSignal.any([ctx.signal, controller.signal, AbortSignal.timeout(12000)]),
        });
        if (routeState !== state || controller.signal.aborted || !ctx.current()) return;
        state.data = data;
        const snapshots = Array.isArray(data?.snapshots) ? data.snapshots : [];
        if (state.selectedSnapshotID && !snapshots.some(s => s.id === state.selectedSnapshotID)) {
          state.selectedSnapshotID = snapshots[0]?.id || "";
        } else if (!state.selectedSnapshotID && snapshots.length) {
          state.selectedSnapshotID = snapshots[0].id;
        }
        if (data?.active_session && ACTIVE_ROUTE_STATES.has(data.active_session.state)) {
          state.liveSession = data.active_session;
          scheduleRoutePoll(state);
        } else if (!state.starting && !state.stopping) {
          state.liveSession = null;
          clearRoutePoller();
        }
      } catch (error) {
        if (routeState === state && !controller.signal.aborted && ctx.current() && !error.intentionalCancellation) {
          state.error = true;
        }
      } finally {
        if (routeState === state && !controller.signal.aborted && ctx.current()) {
          state.busy = false;
          schedulePaint(true);
        }
      }
    })();
  };

  const startRouteTrace = async (group) => {
    if (!canExecuteProbes() || !group) return;
    const hopIndex = activeRouteHopIndex(group);
    const hop = group.hops[hopIndex];
    if (!hop) return;
    const direction = effectiveRouteDirection(group, hopIndex);
    const protocol = effectiveRouteProtocol(group);
    const port = protocol === "tcp" ? effectiveRoutePort(group, hop, direction) : 0;
    const key = JSON.stringify([group.id, hopIndex, direction]);
    const state = routeState?.key === key
      ? routeState
      : (routeState = { key, stamp: "", pairID: group.id, hopIndex, direction, busy: false, error: false });
    if (state.starting || state.stopping) return;
    state.starting = true;
    state.error = false;
    schedulePaint(true);
    try {
      const session = await ctx.api(`/dashboard/probes/${pathID(group.id)}/routes/trace`, {
        method: "POST",
        body: {
          hop_index: hopIndex,
          direction,
          mode: routeMode,
          protocol,
          ...(protocol === "tcp" ? { port } : {}),
        },
        signal: ctx.signal,
      });
      if (routeState !== state || !ctx.current()) return;
      state.starting = false;
      state.liveSession = session;
      routePollTick += 1;
      if (ACTIVE_ROUTE_STATES.has(session?.state)) {
        scheduleRoutePoll(state);
      } else {
        updateRouteHistory(group, true);
      }
      schedulePaint(true);
    } catch (error) {
      if (routeState !== state || !ctx.current() || error.name === "AbortError") return;
      state.starting = false;
      ctx.announce(error.message || "启动路由追踪失败", "error");
      schedulePaint(true);
    }
  };

  const stopRouteTrace = async (group) => {
    if (!canExecuteProbes() || !group || !routeState) return;
    const state = routeState;
    if (state.stopping) return;
    state.stopping = true;
    schedulePaint(true);
    try {
      await ctx.api(`/dashboard/probes/${pathID(group.id)}/routes/stop`, {
        method: "POST",
        signal: ctx.signal,
      });
      if (routeState !== state || !ctx.current()) return;
      state.stopping = false;
      clearRoutePoller();
      updateRouteHistory(group, true);
      schedulePaint(true);
    } catch (error) {
      if (routeState !== state || !ctx.current() || error.name === "AbortError") return;
      state.stopping = false;
      ctx.announce(error.message || "停止路由追踪失败", "error");
      schedulePaint(true);
    }
  };

  // Ephemeral inspection & 3D globe state (never persisted)
  let focusedItemKey = "";
  let topoMapShowAll = true;
  let fleetHoverGroup = "";
  let fleetHoverKeepsInspector = false;
  let fleetPinnedNodeID = "";
  let lastScrolledGroupKey = "";

  // 3D sphere camera, inertia coasting & animated zoom state
  let linkCamera = null;
  let linkGoal = null;
  let linkBaseCamera = null;
  let linkWidth = 0;
  let linkSizeOpts = { minHeight: 220, maxHeight: 320, ratio: 0.36 };
  let linkGlide = 0;
  let inertiaFrame = 0;
  let globeCustom = false;
  let globeScopeSig = "";
  let fleetHoverClearTimer = null;
  let fleetHoverEnterTimer = null;
  let fleetHoverPending = "";
  let lastGlobePointer = { x: 0, y: 0, at: 0 };
  let suppressNextGlobeClick = false;
  let globeDrag = {
    active: false,
    dragging: false,
    movedDist: 0,
    pointerId: null,
    lastClient: { x: 0, y: 0 },
    vx: 0,
    vy: 0,
    lastMoveAt: 0,
    svgEl: null,
    raf: 0,
  };

  let lastActiveGroup = null;
  let lastFilteredGroups = [];
  let lastFleetModel = null;
  let lastFleetActive = false;
  let lastEffectiveDomainTitle = "全球链路全景";

  const clearFleetHoverTimer = () => {
    if (fleetHoverClearTimer) {
      clearTimeout(fleetHoverClearTimer);
      fleetHoverClearTimer = null;
    }
    if (fleetHoverEnterTimer) {
      clearTimeout(fleetHoverEnterTimer);
      fleetHoverEnterTimer = null;
    }
    fleetHoverPending = "";
  };

  const stopCameraMotion = () => {
    cancelAnimationFrame(linkGlide);
    cancelAnimationFrame(inertiaFrame);
    linkGlide = 0;
    inertiaFrame = 0;
  };

  ctx.signal.addEventListener("abort", () => {
    disposed = true;
    historyRequest?.abort();
    routeRequest?.abort();
    clearRoutePoller();
    stopActiveRouteSession(routeState, { keepalive: true });
    paintScheduled = false;
    stopCameraMotion();
    cancelAnimationFrame(globeDrag.raf);
    clearFleetHoverTimer();
    lastActiveGroup = null;
    lastFilteredGroups = [];
    lastFleetModel = null;
  }, { once: true });

  const syncSavedPreferences = ({ repaint = false } = {}) => {
    if (disposed || !ctx.preferences?.get) return;
    let changed = false;
    const savedRange = probeHistoryRange(ctx.preferences.get(historyPage)?.[historyPreference]);
    if (!historyTouched && savedRange !== historyRange) {
      historyRange = savedRange;
      changed = true;
    }

    if (!isStandalonePage) {
      const saved = ctx.preferences.get("dashboard") || {};
      if (!dashGroupTouched && typeof saved.topo_group === "string" && saved.topo_group.length <= 40 && saved.topo_group !== dashGroupName) {
        dashGroupName = saved.topo_group;
        focusedItemKey = "";
        globeCustom = false;
        changed = true;
      }
    } else {
      const saved = ctx.preferences.get("topology") || {};
      if (!topoDomainTouched && saved.domain_group !== undefined) {
        const nextDomain = normalizeDomainPref(saved.domain_group);
        if (nextDomain !== topoDomainGroup) {
          topoDomainGroup = nextDomain;
          fleetHoverGroup = "";
          fleetHoverKeepsInspector = false;
          fleetPinnedNodeID = "";
          globeCustom = false;
          changed = true;
        }
      }
      if (!topoGroupTouched && typeof saved.selected_group === "string" && saved.selected_group.length <= 40 && saved.selected_group !== topoSelectedGroup) {
        topoSelectedGroup = saved.selected_group;
        focusedItemKey = "";
        globeCustom = false;
        changed = true;
      }
      if (!topoFilterTouched && VALID_TOPO_FILTERS.has(saved.status_filter) && saved.status_filter !== topoStatusFilter) {
        topoStatusFilter = saved.status_filter;
        changed = true;
      }
      if (!topoSortTouched && VALID_TOPO_SORTS.has(saved.sort_by) && saved.sort_by !== topoSortBy) {
        topoSortBy = saved.sort_by;
        changed = true;
      }
      if (Array.isArray(saved.group_order) && !sameReadValue(saved.group_order, topoGroupOrder)) {
        topoGroupOrder = saved.group_order;
        if (topoSortBy === "manual") changed = true;
      }
      if (!topoDirTouched && VALID_TOPO_DIRS.has(saved.metric_dir) && saved.metric_dir !== topoMetricDir) {
        topoMetricDir = saved.metric_dir;
        changed = true;
      }
      if (!routeModeTouched && (saved.route_mode === "mtr" || saved.route_mode === "traceroute") && saved.route_mode !== routeMode) {
        routeMode = saved.route_mode;
        changed = true;
      }
      if (!routeProtocolTouched && (saved.route_protocol === "" || saved.route_protocol === "icmp" || saved.route_protocol === "tcp") && saved.route_protocol !== routeProtocol) {
        routeProtocol = saved.route_protocol;
        changed = true;
      }
      if (!routeMaskTouched && typeof saved.route_mask_ip === "boolean" && saved.route_mask_ip !== routeMaskIP) {
        routeMaskIP = saved.route_mask_ip;
        changed = true;
      }
      if (!routeDirectionTouched && (saved.route_direction === "forward" || saved.route_direction === "reverse") && saved.route_direction !== routeDirection) {
        routeDirection = saved.route_direction;
        changed = true;
      }
    }

    if (changed && repaint && canViewSurface() && ctx.current() && lastPaintSignature) {
      paint(true);
    }
  };

  syncSavedPreferences({ repaint: false });
  if (ctx.preferences) {
    const unsub = ctx.preferences.subscribe?.(() => syncSavedPreferences({ repaint: true }));
    if (typeof unsub === "function") {
      ctx.signal.addEventListener("abort", unsub, { once: true });
    }
    void ctx.preferences.ready?.().then(() => syncSavedPreferences({ repaint: true }));
  }

  const selectDashboardGroup = (groupName, { persist = true } = {}) => {
    const next = String(groupName || "").trim().slice(0, 40);
    dashGroupTouched = true;
    const changed = dashGroupName !== next;
    if (persist && changed) {
      ctx.preferences?.patch?.("dashboard", { topo_group: next });
    }
    dashGroupName = next;
    focusedItemKey = "";
    globeCustom = false;
    if (changed) paint(true);
  };

  const setTopoDomainGroup = (domainID) => {
    const normalized = normalizeDomainPref(domainID);
    topoDomainTouched = true;
    const changed = topoDomainGroup !== normalized;
    topoDomainGroup = normalized;
    if (changed) {
      fleetHoverGroup = "";
      fleetHoverKeepsInspector = false;
      fleetPinnedNodeID = "";
      focusedItemKey = "";
      globeCustom = false;
      ctx.preferences?.patch?.("topology", { domain_group: normalized });
      paint(true);
    }
  };

  const setTopoSelectedGroup = (groupName, { persist = true, showOverview = false } = {}) => {
    const next = String(groupName || "").trim().slice(0, 40);
    topoGroupTouched = true;
    const changed = topoSelectedGroup !== next || topoMapShowAll !== showOverview;
    topoMapShowAll = showOverview;
    if (persist && next && topoSelectedGroup !== next) {
      ctx.preferences?.patch?.("topology", { selected_group: next });
    }
    if (next) topoSelectedGroup = next;
    focusedItemKey = "";
    fleetHoverGroup = "";
    fleetHoverKeepsInspector = false;
    fleetPinnedNodeID = "";
    globeCustom = false;
    if (changed) paint(true);
  };

  const setTopoFilter = (filter) => {
    if (!VALID_TOPO_FILTERS.has(filter)) return;
    topoFilterTouched = true;
    const changed = topoStatusFilter !== filter;
    topoStatusFilter = filter;
    if (changed) {
      fleetHoverGroup = "";
      fleetHoverKeepsInspector = false;
      fleetPinnedNodeID = "";
      globeCustom = false;
      ctx.preferences?.patch?.("topology", { status_filter: filter });
      paint(true);
    }
  };

  const setTopoSort = (sortBy) => {
    if (!VALID_TOPO_SORTS.has(sortBy)) return;
    topoSortTouched = true;
    const changed = topoSortBy !== sortBy;
    topoSortBy = sortBy;
    if (changed) {
      ctx.preferences?.patch?.("topology", { sort_by: sortBy });
      paint(true);
    }
  };

  const setTopoMetricDir = (dir) => {
    if (!VALID_TOPO_DIRS.has(dir)) return;
    topoDirTouched = true;
    const changed = topoMetricDir !== dir;
    topoMetricDir = dir;
    if (changed) {
      ctx.preferences?.patch?.("topology", { metric_dir: dir });
      paint(true);
    }
  };

  const statusNode = muted("");
  statusNode.setAttribute("role", "status");
  const headerBadges = node("div", { className: "a-topo-head-badges" });
  const headerActions = node("div", { className: "a-actions a-topo-head-actions" });
  const controlsHost = isStandalonePage ? node("div", { className: "a-topo-controls", hidden: true }) : null;
  const bodyHost = node("div", { className: "a-card-body a-topo-body" });
  let cardEl = null;

  const visibleGroupIDs = () => lastFilteredGroups.map(group => group.id);
  const stageGroupOrder = (ids) => {
    const pairs = getProbes()?.pairs;
    if (orderDraft && pairs) orderDraft = mergeProbeGroupOrder(pairs, orderDraft, ids);
  };
  const groupOrdering = isStandalonePage ? bindNodeOrdering(ctx, bodyHost, {
    enabled: () => Boolean(orderDraft) && lastFilteredGroups.length > 1,
    order: visibleGroupIDs,
    save: stageGroupOrder,
    redraw: () => paint(true),
    saved: null, // Moves only change a draft. Do not cover the completion controls with a toast.
  }) : null;

  const startGroupOrder = () => {
    const pairs = getProbes()?.pairs;
    if (!pairs || lastFilteredGroups.length < 2) return;
    const keyboard = controlsHost.querySelector("select:focus-visible");
    orderDraft = mergeProbeGroupOrder(pairs, topoGroupOrder, visibleGroupIDs());
    paint(true);
    if (!keyboard) return;
    const target = bodyHost.querySelector(".a-topo-order-row .is-active")?.previousElementSibling
      || bodyHost.querySelector("[data-node-drag], select[name=topo_group_picker]");
    target?.focus({ preventScroll: true });
  };

  const finishGroupOrder = (save) => {
    const preview = groupOrdering.preview();
    if (preview) {
      if (save) stageGroupOrder(preview);
      groupOrdering.cancelPreview();
    }
    const pairs = getProbes()?.pairs;
    if (save && orderDraft && pairs?.length) {
      topoGroupOrder = mergeProbeGroupOrder(pairs, orderDraft, []);
      topoSortBy = "manual";
      topoSortTouched = true;
      ctx.preferences.patch("topology", { sort_by: topoSortBy, group_order: topoGroupOrder });
    }
    orderDraft = null;
    paint(true);
    controlsHost.querySelector('select[name="topo_sort_by"]')?.focus({ preventScroll: true });
  };

  const moveActiveGroup = (offset) => {
    const ids = visibleGroupIDs();
    const index = ids.indexOf(lastActiveGroup?.id);
    const target = index + offset;
    if (lastFleetActive || index < 0 || target < 0 || target >= ids.length) return;
    [ids[index], ids[target]] = [ids[target], ids[index]];
    stageGroupOrder(ids);
    paint(true);
  };

  // ==================== 3D Globe Drawing, Glide, Inertia & Cross-Panel Sync ====================

  const drawCurrentGlobe = () => {
    if (lastFleetActive) {
      return renderFleetLinkMap(lastFilteredGroups, {
        width: linkWidth,
        sizeOpts: linkSizeOpts,
        focusGroupName: "",
        hoverGroupName: fleetHoverGroup,
        pinnedNodeID: fleetPinnedNodeID,
        camera: linkCamera,
        metricDir: topoMetricDir,
        idPrefix: "fleet",
      });
    }
    if (!lastActiveGroup) return null;
    return renderLinkMap(lastActiveGroup, {
      width: linkWidth,
      sizeOpts: linkSizeOpts,
      focusKey: focusedItemKey,
      camera: linkCamera,
      metricDir: isStandalonePage ? topoMetricDir : "both",
      idPrefix: isStandalonePage ? "topo" : "dash",
    });
  };

  const updateZoomHUD = () => {
    const resetBtn = bodyHost.querySelector('[data-refresh-key="lm-zoom-reset"]');
    if (!resetBtn || !linkCamera || !linkBaseCamera) return;
    const pct = Math.max(25, Math.min(800, Math.round((linkCamera.radius / Math.max(1, linkBaseCamera.radius)) * 100)));
    const modified = globeCustom || Boolean(linkGlide) || !sameLinkCamera(linkCamera, linkBaseCamera);
    const label = modified ? `重置 ${pct}%` : `${pct}%`;
    if (resetBtn.textContent !== label) resetBtn.textContent = label;
    resetBtn.disabled = !modified && !focusedItemKey && !fleetPinnedNodeID;
  };

  const patchLiveGlobe = () => {
    const live = bodyHost.querySelector("svg.a-lm");
    if (!live) return;
    const next = drawCurrentGlobe();
    if (!next) return;
    next.classList.toggle("is-dragging", globeDrag.dragging);
    patch(live, next);
    updateZoomHUD();
  };

  const syncRailPeerHover = (groupName) => {
    const rail = bodyHost.querySelector(".a-con-link-list");
    if (!rail) return;
    rail.querySelectorAll(".a-con-link-item[data-group-name]").forEach((row) => {
      row.classList.toggle("is-peer-hover", Boolean(groupName) && row.getAttribute("data-group-name") === groupName);
    });
  };

  const revealActiveGroup = (scrollKey) => {
    if (scrollKey === lastScrolledGroupKey) return;
    const rail = bodyHost.querySelector(".a-con-link-list");
    const active = rail?.querySelector(".a-con-link-item.is-active");
    if (!active || !rail.clientHeight) return;
    lastScrolledGroupKey = scrollKey;
    if (rail.scrollHeight <= rail.clientHeight) return;
    // Restore the selection inside the list without scrolling the document.
    const row = active.getBoundingClientRect();
    const top = rail.getBoundingClientRect().top + rail.clientTop;
    const bottom = top + rail.clientHeight;
    if (row.top < top) rail.scrollTop += row.top - top;
    else if (row.bottom > bottom) rail.scrollTop += row.bottom - bottom;
  };

  const applyFleetHover = (nextGroup, nextKeepInspector = false) => {
    const prevKeep = fleetHoverKeepsInspector;
    fleetHoverGroup = nextGroup;
    fleetHoverKeepsInspector = Boolean(nextGroup && nextKeepInspector);
    patchLiveGlobe();
    if (!fleetHoverKeepsInspector && !(nextGroup === "" && prevKeep)) {
      patchStandaloneInspectorOnly();
    }
    syncRailPeerHover(nextGroup);
  };

  const setFleetHover = (groupName, { immediate = false, delay = 145, resetTimer = false, keepInspector = false } = {}) => {
    if (!lastFleetActive || globeDrag.active || globeDrag.dragging) return;
    if (!groupName) {
      if (fleetHoverEnterTimer) {
        clearTimeout(fleetHoverEnterTimer);
        fleetHoverEnterTimer = null;
      }
      fleetHoverPending = "";
      if (!fleetHoverGroup) return;
      if (immediate) {
        if (fleetHoverClearTimer) {
          clearTimeout(fleetHoverClearTimer);
          fleetHoverClearTimer = null;
        }
        applyFleetHover("", false);
        return;
      }
      if (!fleetHoverClearTimer) {
        fleetHoverClearTimer = setTimeout(() => {
          fleetHoverClearTimer = null;
          if (!fleetHoverGroup || disposed || globeDrag.active || globeDrag.dragging) return;
          applyFleetHover("", false);
        }, 175);
      }
      return;
    }
    if (fleetHoverClearTimer) {
      clearTimeout(fleetHoverClearTimer);
      fleetHoverClearTimer = null;
    }
    if (fleetHoverGroup === groupName && fleetHoverKeepsInspector === Boolean(keepInspector)) {
      if (fleetHoverEnterTimer) {
        clearTimeout(fleetHoverEnterTimer);
        fleetHoverEnterTimer = null;
      }
      fleetHoverPending = "";
      return;
    }
    if (immediate) {
      clearFleetHoverTimer();
      applyFleetHover(groupName, keepInspector);
      return;
    }
    if (fleetHoverPending === groupName && fleetHoverEnterTimer && !resetTimer) return;
    if (fleetHoverEnterTimer) {
      clearTimeout(fleetHoverEnterTimer);
      fleetHoverEnterTimer = null;
    }
    fleetHoverPending = groupName;
    fleetHoverEnterTimer = setTimeout(() => {
      fleetHoverEnterTimer = null;
      if (disposed || !lastFleetActive || globeDrag.active || globeDrag.dragging) return;
      if (fleetHoverPending !== groupName) return;
      fleetHoverPending = "";
      applyFleetHover(groupName, keepInspector);
    }, delay);
  };

  const glideLinkMap = (from, duration, { easeOutOnly = false } = {}) => {
    stopCameraMotion();
    const goal = linkGoal;
    let started = 0;
    const step = (now) => {
      if (disposed || goal !== linkGoal) return;
      if (!started) started = now;
      const t = Math.min(1, (now - started) / duration);
      const eased = easeOutOnly
        ? 1 - Math.pow(1 - t, 3)
        : (t < 0.5 ? 4 * t * t * t : 1 - Math.pow(2 - 2 * t, 3) / 2);
      linkCamera = t < 1 ? blendLinkCamera(from, goal, eased) : goal;
      linkGlide = t < 1 ? requestAnimationFrame(step) : 0;
      patchLiveGlobe();
    };
    linkGlide = requestAnimationFrame(step);
  };

  const zoomToCluster = (spec) => {
    if (!spec) return;
    clearFleetHoverTimer();
    fleetHoverGroup = "";
    fleetHoverKeepsInspector = false;
    syncRailPeerHover("");
    const goal = clusterFocusCamera3D(spec, linkWidth, linkSizeOpts);
    if (!goal) return;
    globeCustom = true;
    linkGoal = goal;
    if (!allowMotion()) {
      stopCameraMotion();
      linkCamera = goal;
      patchLiveGlobe();
      return;
    }
    glideLinkMap(linkCamera || linkBaseCamera || goal, 620, { easeOutOnly: true });
  };

  const coastGlobeInertia = (vx0, vy0) => {
    stopCameraMotion();
    let vx = vx0, vy = vy0;
    const step = () => {
      if (disposed || globeDrag.active || !linkCamera) {
        inertiaFrame = 0;
        return;
      }
      vx *= 0.89;
      vy *= 0.89;
      if (Math.hypot(vx, vy) < 0.28) {
        inertiaFrame = 0;
        return;
      }
      linkCamera = rotateLinkCamera(linkCamera, vx, vy);
      linkGoal = linkCamera;
      patchLiveGlobe();
      inertiaFrame = requestAnimationFrame(step);
    };
    inertiaFrame = requestAnimationFrame(step);
  };

  const aimGlobe = ({ fleet, groups, activeGroup, width, sizeOpts, scopeSig }) => {
    const resized = width !== linkWidth || sizeOpts.maxHeight !== linkSizeOpts.maxHeight;
    linkWidth = width;
    linkSizeOpts = sizeOpts;

    const goal = fleet
      ? fleetLinkCamera(groups, width, sizeOpts)
      : linkMapCamera(activeGroup, width, sizeOpts);
    const scopeChanged = scopeSig !== globeScopeSig;
    linkBaseCamera = goal;
    globeScopeSig = scopeSig;

    if (globeCustom && !scopeChanged && !resized && linkCamera) {
      return;
    }
    if (scopeChanged) globeCustom = false;
    if (!resized && sameLinkCamera(goal, linkGoal) && linkCamera) return;

    const from = linkCamera;
    linkGoal = goal;
    if (!allowMotion() || (from && resized && !scopeChanged)) {
      stopCameraMotion();
      linkCamera = goal;
      return;
    }
    linkCamera = from || openingLinkCamera(goal);
    glideLinkMap(linkCamera, from ? 740 : 1040);
  };

  const resetGlobeView = () => {
    clearFleetHoverTimer();
    globeCustom = false;
    focusedItemKey = "";
    fleetHoverGroup = "";
    fleetHoverKeepsInspector = false;
    fleetPinnedNodeID = "";
    syncRailPeerHover("");
    if (linkBaseCamera && linkCamera && allowMotion() && !sameLinkCamera(linkCamera, linkBaseCamera)) {
      linkGoal = linkBaseCamera;
      glideLinkMap(linkCamera, 520, { easeOutOnly: true });
    } else if (linkBaseCamera) {
      stopCameraMotion();
      linkCamera = linkBaseCamera;
      linkGoal = linkBaseCamera;
    }
    paint(true);
  };

  const zoomGlobeBy = (factor, { animate = false } = {}) => {
    if (!linkCamera) return;
    stopCameraMotion();
    const size = linkMapSize(linkWidth, linkSizeOpts);
    const target = zoomLinkCamera(linkCamera, factor, size);
    globeCustom = true;
    if (animate && allowMotion() && !sameLinkCamera(linkCamera, target)) {
      linkGoal = target;
      glideLinkMap(linkCamera, 220, { easeOutOnly: true });
      return;
    }
    linkCamera = target;
    linkGoal = target;
    patchLiveGlobe();
  };

  const handleGlobalGlobeMove = (event) => {
    if (!globeDrag.active) return;
    if (globeDrag.pointerId != null && event.pointerId !== globeDrag.pointerId) return;
    const liveSvg = globeDrag.svgEl?.isConnected ? globeDrag.svgEl : bodyHost.querySelector("svg.a-lm");
    if (!liveSvg || !linkCamera) return;
    const stepDx = event.clientX - globeDrag.lastClient.x;
    const stepDy = event.clientY - globeDrag.lastClient.y;
    globeDrag.lastClient = { x: event.clientX, y: event.clientY };
    globeDrag.movedDist += Math.hypot(stepDx, stepDy);
    globeDrag.vx = globeDrag.vx * 0.55 + stepDx * 0.45;
    globeDrag.vy = globeDrag.vy * 0.55 + stepDy * 0.45;
    globeDrag.lastMoveAt = performance.now();
    if (!globeDrag.dragging) {
      if (globeDrag.movedDist < 4) return;
      globeDrag.dragging = true;
      stopCameraMotion();
      liveSvg.classList.add("is-dragging");
      try { liveSvg.setPointerCapture?.(event.pointerId); } catch {}
    }
    linkCamera = rotateLinkCamera(linkCamera, stepDx, stepDy);
    linkGoal = linkCamera;
    globeCustom = true;
    if (!globeDrag.raf) {
      globeDrag.raf = requestAnimationFrame(() => {
        globeDrag.raf = 0;
        if (!disposed && globeDrag.dragging) patchLiveGlobe();
      });
    }
  };

  const handleGlobalGlobeEnd = (event) => {
    if (!globeDrag.active && !globeDrag.dragging) return;
    if (globeDrag.pointerId != null && event?.pointerId != null && event.pointerId !== globeDrag.pointerId) return;
    const liveSvg = globeDrag.svgEl?.isConnected ? globeDrag.svgEl : bodyHost.querySelector("svg.a-lm");
    const wasDragged = globeDrag.dragging && globeDrag.movedDist >= 4;
    const pointerId = globeDrag.pointerId;
    const vx = globeDrag.vx, vy = globeDrag.vy;
    const recentMove = performance.now() - globeDrag.lastMoveAt < 80;
    globeDrag.active = false;
    globeDrag.dragging = false;
    globeDrag.pointerId = null;
    globeDrag.svgEl = null;
    cancelAnimationFrame(globeDrag.raf);
    globeDrag.raf = 0;
    liveSvg?.classList?.remove("is-dragging");
    if (liveSvg && pointerId != null) {
      try { liveSvg.releasePointerCapture?.(pointerId); } catch {}
    }
    if (wasDragged) {
      suppressNextGlobeClick = true;
      setTimeout(() => { suppressNextGlobeClick = false; }, 65);
      if (allowMotion() && recentMove && Math.hypot(vx, vy) > 1.35) {
        coastGlobeInertia(Math.max(-24, Math.min(24, vx)), Math.max(-18, Math.min(18, vy)));
      } else {
        patchLiveGlobe();
      }
    }
  };

  // Track the second finger only on the embedded globe; desktop drag and the
  // standalone camera retain their existing pointer path.
  const touchPoints = new Map();
  let pinching = false;
  const pinchDistance = () => {
    const [a, b] = touchPoints.values();
    return Math.hypot(a.x - b.x, a.y - b.y);
  };
  window.addEventListener("pointermove", event => {
    if (touchPoints.has(event.pointerId)) {
      const previous = touchPoints.size === 2 ? pinchDistance() : 0;
      touchPoints.set(event.pointerId, { x: event.clientX, y: event.clientY });
      if (pinching) {
        const next = touchPoints.size === 2 ? pinchDistance() : 0;
        if (previous > 0 && next > 0) zoomGlobeBy(next / previous);
        return;
      }
    }
    handleGlobalGlobeMove(event);
  }, { signal: ctx.signal });
  const endGlobePointer = event => {
    if (touchPoints.delete(event.pointerId) && pinching) {
      if (!touchPoints.size) {
        pinching = false;
        suppressNextGlobeClick = true;
        setTimeout(() => { suppressNextGlobeClick = false; }, 65);
      }
      return;
    }
    handleGlobalGlobeEnd(event);
  };
  window.addEventListener("pointerup", endGlobePointer, { signal: ctx.signal });
  window.addEventListener("pointercancel", endGlobePointer, { signal: ctx.signal });

  listen(document, "keydown", (event) => {
    if (event.key !== "Escape") return;
    if (document.querySelector("dialog[open], .a-tooltip")) return;
    const scopeEl = cardEl || bodyHost;
    if (!scopeEl.contains(event.target) && !scopeEl.contains(document.activeElement)) return;
    if (focusedItemKey || fleetPinnedNodeID || fleetHoverGroup) {
      clearFleetHoverTimer();
      focusedItemKey = "";
      fleetPinnedNodeID = "";
      fleetHoverGroup = "";
      fleetHoverKeepsInspector = false;
      syncRailPeerHover("");
      paint(true);
    } else if (globeCustom) {
      resetGlobeView();
    }
  });

  let historyPlot = null;
  let historyResizeFrame = 0;
  const historyObserver = typeof ResizeObserver === "function" ? new ResizeObserver(([entry]) => {
    const width = entry?.contentRect.width;
    if (entry?.target !== historyPlot || !(width > 8) || width === historyChartWidth) return;
    historyChartWidth = width;
    cancelAnimationFrame(historyResizeFrame);
    historyResizeFrame = requestAnimationFrame(() => {
      historyResizeFrame = 0;
      if (canViewSurface() && ctx.current()) schedulePaint(true);
    });
  }) : null;
  ctx.signal.addEventListener("abort", () => {
    cancelAnimationFrame(historyResizeFrame);
    historyObserver?.disconnect();
  }, { once: true });

  const patchBody = children => {
    patchChildren(bodyHost, children);
    const plot = bodyHost.querySelector(".a-probe-history-plot");
    if (plot === historyPlot) return;
    historyObserver?.disconnect();
    historyPlot = plot;
    if (plot) historyObserver?.observe(plot);
  };

  if (typeof ResizeObserver === "function") {
    let resizeFrame = 0;
    const observer = new ResizeObserver((entries) => {
      if (!canViewSurface() || !ctx.current()) return;
      const next = Math.round(entries[0]?.contentRect?.width || 0);
      if (next >= 220 && Math.abs(next - observedWidth) >= 8) {
        observedWidth = next;
        cancelAnimationFrame(resizeFrame);
        resizeFrame = requestAnimationFrame(() => {
          resizeFrame = 0;
          if (canViewSurface() && ctx.current()) paint();
        });
      }
    });
    observer.observe(bodyHost);
    ctx.signal.addEventListener("abort", () => {
      cancelAnimationFrame(resizeFrame);
      observer.disconnect();
    }, { once: true });
  }

  const toggleFocus = (itemKey) => {
    focusedItemKey = focusedItemKey === itemKey ? "" : itemKey;
    paint(true);
  };

  const patchStandaloneInspectorOnly = () => {
    if (!isStandalonePage) return;
    const host = bodyHost.querySelector('[data-refresh-key="topo-inspector"]');
    if (!host) return;
    const fresh = renderStandaloneInspector(lastFilteredGroups, lastActiveGroup, lastFleetActive, lastFleetModel, lastEffectiveDomainTitle);
    patch(host, fresh);
  };

  const patchStandaloneRailOnly = () => {
    if (!isStandalonePage || groupOrdering.active()) return;
    const host = bodyHost.querySelector('[data-refresh-key="topo-rail-shell"]');
    if (!host || !lastFilteredGroups.length) return;
    const fresh = renderVerticalGroupRail(lastFilteredGroups, {
      activeGroup: lastActiveGroup,
      onSelect: (gName) => setTopoSelectedGroup(gName, { showOverview: false }),
      keyPrefix: "topo",
      metricDir: topoMetricDir,
      includeFleetOverview: lastFilteredGroups.length > 1,
      fleetActive: lastFleetActive,
      onSelectFleet: () => setTopoSelectedGroup(topoSelectedGroup, { persist: false, showOverview: true }),
      showGroupColors: true,
      onHoverGroup: setFleetHover,
    });
    patch(host, fresh);
  };

  const bindGlobeInteractions = (svg) => {
    listen(svg, "pointerdown", (event) => {
      if (event.pointerType === "mouse" && event.button !== 0) return;
      if (event.target.closest?.(".a-lm-overlay-tools")) return;
      if (!isStandalonePage && event.pointerType === "touch") {
        touchPoints.set(event.pointerId, { x: event.clientX, y: event.clientY });
        if (touchPoints.size > 1 || pinching) {
          if (globeDrag.active) handleGlobalGlobeEnd();
          stopCameraMotion();
          pinching = true;
          return;
        }
      }
      clearFleetHoverTimer();
      stopCameraMotion();
      globeDrag = {
        active: true,
        dragging: false,
        movedDist: 0,
        pointerId: event.pointerId,
        lastClient: { x: event.clientX, y: event.clientY },
        vx: 0,
        vy: 0,
        lastMoveAt: performance.now(),
        svgEl: event.currentTarget || svg,
        raf: 0,
      };
    });

    listen(svg, "wheel", (event) => {
      if (!event.ctrlKey && !event.metaKey && !event.shiftKey) return;
      event.preventDefault();
      zoomGlobeBy(event.deltaY < 0 ? 1.18 : 1 / 1.18, { animate: false });
    }, { passive: false });

    listen(svg, "dblclick", (event) => {
      if (event.target.closest?.("[data-lm-key], [data-lm-group], [data-lm-node], [data-lm-cluster]")) return;
      if (!linkCamera || !linkBaseCamera) return;
      if (linkCamera.radius >= linkBaseCamera.radius * 2.05) resetGlobeView();
      else zoomGlobeBy(1.38, { animate: true });
    });

    if (lastFleetActive) {
      // Velocity-aware hover-intent via pointermove: ignores brisk sweeps across
      // the globe and node/cluster targets, spotlighting only when cursor settles.
      listen(svg, "pointermove", (event) => {
        if (globeDrag.active || globeDrag.dragging) return;
        const now = performance.now();
        const dt = Math.max(1, now - lastGlobePointer.at);
        const speed = Math.hypot(event.clientX - lastGlobePointer.x, event.clientY - lastGlobePointer.y) / dt;
        lastGlobePointer = { x: event.clientX, y: event.clientY, at: now };
        if (event.target.closest?.("[data-lm-node], [data-lm-cluster]")) {
          setFleetHover("");
          return;
        }
        const arc = event.target.closest?.("[data-lm-group]");
        const nextHover = arc ? (arc.getAttribute("data-lm-group") || "") : "";
        if (!nextHover) {
          setFleetHover("");
          return;
        }
        const fastSweep = speed > 0.45 && nextHover !== fleetHoverGroup;
        setFleetHover(nextHover, { delay: 165, resetTimer: fastSweep });
      });
      listen(svg, "pointerleave", () => {
        clearFleetHoverTimer();
        if (fleetHoverGroup && !globeDrag.dragging) setFleetHover("", { immediate: true });
      });
      listen(svg, "click", (event) => {
        if (suppressNextGlobeClick) { suppressNextGlobeClick = false; return; }
        const chipEl = event.target.closest?.(".a-lm-cluster-chip[data-lm-cluster]");
        if (chipEl) {
          zoomToCluster(chipEl.getAttribute("data-lm-cluster") || "");
          return;
        }
        const nodeEl = event.target.closest?.("[data-lm-node]");
        if (nodeEl) {
          clearFleetHoverTimer();
          const id = nodeEl.getAttribute("data-lm-node") || "";
          fleetPinnedNodeID = fleetPinnedNodeID === id ? "" : id;
          fleetHoverGroup = "";
          fleetHoverKeepsInspector = false;
          syncRailPeerHover("");
          patchLiveGlobe();
          patchStandaloneInspectorOnly();
          patchStandaloneRailOnly();
          return;
        }
        const arc = event.target.closest?.("[data-lm-group]");
        if (arc) {
          const gName = arc.getAttribute("data-lm-group") || "";
          if (gName) setTopoSelectedGroup(gName, { showOverview: false });
          return;
        }
        const clusterEl = event.target.closest?.("[data-lm-cluster]");
        if (clusterEl) {
          zoomToCluster(clusterEl.getAttribute("data-lm-cluster") || "");
          return;
        }
        if (fleetPinnedNodeID) {
          fleetPinnedNodeID = "";
          patchLiveGlobe();
          patchStandaloneInspectorOnly();
          patchStandaloneRailOnly();
        }
      });
      listen(svg, "keydown", (event) => {
        if (event.key !== "Enter" && event.key !== " ") return;
        const clusterEl = event.target.closest?.("[data-lm-cluster]");
        if (clusterEl) {
          event.preventDefault();
          zoomToCluster(clusterEl.getAttribute("data-lm-cluster") || "");
          return;
        }
        const nodeEl = event.target.closest?.("[data-lm-node]");
        if (nodeEl) {
          event.preventDefault();
          const id = nodeEl.getAttribute("data-lm-node") || "";
          fleetPinnedNodeID = fleetPinnedNodeID === id ? "" : id;
          patchLiveGlobe();
          patchStandaloneInspectorOnly();
          patchStandaloneRailOnly();
          return;
        }
        const arc = event.target.closest?.("[data-lm-group]");
        if (arc) {
          event.preventDefault();
          const gName = arc.getAttribute("data-lm-group") || "";
          if (gName) setTopoSelectedGroup(gName, { showOverview: false });
        }
      });
    } else {
      listen(svg, "click", (event) => {
        if (suppressNextGlobeClick) { suppressNextGlobeClick = false; return; }
        const item = event.target.closest?.("[data-lm-key]");
        if (item) toggleFocus(item.getAttribute("data-lm-key"));
        else if (focusedItemKey) toggleFocus(focusedItemKey);
      });
      listen(svg, "keydown", (event) => {
        if (event.key !== "Enter" && event.key !== " ") return;
        const item = event.target.closest?.("[data-lm-key]");
        if (!item) return;
        event.preventDefault();
        toggleFocus(item.getAttribute("data-lm-key"));
      });
    }
  };

  // ==================== Shared Group Action & Rail Renderers ====================

  const settlingProbeLabel = (group) => ({ stopping: "停止中", cleanup_pending: "等待清理" }[group.activeState]);

  const railProbeButton = (group) => {
    if (!canExecuteProbes()) return null;
    const act = (kind) => (event) => void probeController.mutatePair(group.raw, event.currentTarget, kind);
    if (group.running) {
      const pending = settlingProbeLabel(group);
      return button(pending || "停止", act("stop"), { className: "a-topo-mini-btn", disabled: Boolean(pending), "data-refresh-key": `${pending ? "settling" : "stop"}-${group.id}` });
    }
    return button("立即探测", act("run"), { className: "a-topo-mini-btn", disabled: !group.availability.ready, title: group.availability.reason, "data-refresh-key": `run-${group.id}` });
  };

  const renderGroupActionButtons = (group) => {
    return [
      button(group.autoEnabled ? "暂停" : "开启", (e) => void probeController.mutatePair(group.raw, e.currentTarget, "toggle"), {
        className: "a-topo-op-btn",
        title: group.autoEnabled ? "暂停自动探测" : "开启自动探测",
        "data-refresh-key": `toggle-${group.id}`,
      }),
      button("编辑", () => probeController.openEdit(group.raw), {
        className: "a-topo-op-btn",
        title: "编辑监测组配置",
        "aria-haspopup": "dialog",
        "data-refresh-key": `edit-${group.id}`,
      }),
      button("删除", (e) => void probeController.mutatePair(group.raw, e.currentTarget, "delete"), {
        className: "a-topo-op-btn",
        tone: "danger",
        title: "删除该监测组",
        "data-refresh-key": `delete-${group.id}`,
      }),
    ];
  };

  const renderDashboardRightRail = (group) => {
    const [focusType, focusIndex] = focusedItemKey.split(":");
    const index = Number(focusIndex);
    const nodeFocus = focusType === "node" ? group.nodes[index] : null;
    const hopFocus = focusType === "hop" ? group.hops[index] : null;
    const target = hopFocus || group.overall;
    const ready = hopFocus?.ready ?? group.availability.ready;
    const status = group.running ? { label: settlingProbeLabel(group) || "探测中", tone: "warn" }
      : nodeFocus?.issue ? { label: nodeFocus.issue, tone: "bad" }
      : hopFocus ? { label: hopFocus.statusLabel || "待采样", tone: hopFocus.tone }
      : group.overall.statusBadge;
    const directions = nodeFocus ? [
      group.hops[index - 1] && ["入站延迟", group.hops[index - 1].forward, group.hops[index - 1].ready],
      group.hops[index] && ["出站延迟", group.hops[index].forward, group.hops[index].ready],
    ].filter(Boolean) : [
      ["去程延迟", target.forward, ready],
      (hopFocus?.bidirectional ?? group.bidirectional) && ["回程延迟", target.reverse, ready],
    ].filter(Boolean);
    const readings = directions.map(([label, dir, available]) => {
      const reading = directionReading(dir, available);
      return node("div", { className: "a-dash-inspector-reading", "data-refresh-key": label },
        node("span", { className: "a-con-label" }, label), figure(reading.parts),
        reading.parts === BLANK_FIGURE && reading.note ? node("span", { className: "a-con-note" }, reading.note) : null);
    });
    const detail = nodeFocus?.name || (hopFocus && `${hopFocus.from.name} → ${hopFocus.to.name}`) || "";
    const reason = nodeFocus?.issue ? "" : hopFocus?.unavailableReason || group.overall.error || (!ready && group.availability.reason);
    return node("div", { className: "a-dash-inspector", "data-refresh-key": "topo-inspect" },
      node("div", { className: "a-dash-inspector-content" },
        node("div", { className: "a-dash-inspector-head" },
          keyedStatus(status.label, status.tone, "status"), sampleTime(group.overall.sampledAt, date)),
        detail ? node("div", { className: "a-con-link-name", title: detail }, detail) : null,
        reason ? node("div", { className: "a-con-link-alert" }, reason) : null,
        node("div", { className: "a-dash-inspector-readings" }, readings),
        historyView(group, true)),
      node("div", { className: "a-dash-inspector-actions", "data-refresh-key": "foot" },
        focusedItemKey ? button("取消聚焦", () => toggleFocus(focusedItemKey), { className: "a-topo-mini-btn", "data-refresh-key": "topo-unfocus" }) : null,
        railProbeButton(group)));
  };

  const renderVerticalGroupRail = (groups, {
    activeGroup,
    onSelect,
    keyPrefix,
    metricDir = "both",
    includeFleetOverview = false,
    fleetActive = false,
    onSelectFleet = null,
    showGroupColors = false,
    onHoverGroup = null,
  }) => {
    const overviewWrap = includeFleetOverview
      ? node("div", {
          className: "a-con-link-overview",
          "data-refresh-key": `${keyPrefix}-rail-overview`,
        }, node("button", {
          type: "button",
          className: `a-con-link-item is-overview${fleetActive ? " is-active" : ""}`,
          role: "tab",
          "aria-selected": String(fleetActive),
          "data-refresh-key": `${keyPrefix}-overview`,
          onclick: () => onSelectFleet?.(),
        },
        node("span", { className: "a-con-link-item-main" },
          node("span", { className: `a-topo-dot ${fleetActive ? "is-accent" : "is-ok"}`, "aria-hidden": "true" }),
          node("span", { className: "a-con-link-item-name" }, "同图全景"),
        ),
        node("span", { className: "a-con-link-item-metric" }, `${groups.length} 组`)))
      : null;
    const rows = [];
    const pinnedSlotMap = new Map();
    if (lastFleetActive && fleetPinnedNodeID) {
      let slot = 0;
      for (const g of groups) {
        if ((g.nodes || []).some(n => n.agentID === fleetPinnedNodeID)) {
          pinnedSlotMap.set(g.groupName, slot++);
        }
      }
    }
    const editing = orderDraft && groups.length > 1;
    groups.forEach((group) => {
      const active = !fleetActive && Boolean(activeGroup && group.id === activeGroup.id);
      const status = group.overall.statusBadge;
      const metric = groupMetricText(group, metricDir);
      const pinnedSlot = pinnedSlotMap.has(group.groupName) ? pinnedSlotMap.get(group.groupName) : null;
      const rowBtn = node("button", {
        type: "button",
        className: `a-con-link-item${active ? " is-active" : ""}${fleetHoverGroup === group.groupName ? " is-peer-hover" : ""}`,
        title: group.running ? (settlingProbeLabel(group) || "探测中") : undefined,
        role: "tab",
        "aria-selected": String(active),
        "data-group-name": group.groupName,
        "data-refresh-key": `${keyPrefix}-item-${group.id}`,
        onclick: () => onSelect(group.groupName),
      },
      node("span", { className: "a-con-link-item-main" },
        editing ? null : showGroupColors
          ? renderStatusDot(group, {
              active: active || fleetHoverGroup === group.groupName,
              pinnedSlot,
            })
          : node("span", { className: `a-topo-dot is-${status.tone || "idle"}`, "aria-hidden": "true" }),
        node("span", { className: "a-con-link-item-name", title: group.groupName }, group.groupName),
      ),
      node("span", { className: `a-con-link-item-metric${status.tone ? ` is-${status.tone}` : ""}` }, metric));
      if (onHoverGroup) {
        listen(rowBtn, "pointerenter", () => onHoverGroup(group.groupName));
        listen(rowBtn, "pointerleave", () => onHoverGroup(""));
      }
      if (editing) {
        rows.push(node("div", {
          className: "a-topo-order-row",
          "data-order-row": group.id,
          "data-refresh-key": `topo-order-${group.id}`,
        }, dragHandle(group.id, group.groupName), rowBtn));
      } else {
        rows.push(rowBtn);
      }
    });

    const listEl = node("div", {
      className: "a-con-link-list",
      role: "presentation",
      "data-refresh-key": `${keyPrefix}-rail-list`,
    }, rows);

    const frameEl = node("div", {
      className: "a-topo-rail-frame",
      role: "tablist",
      "aria-orientation": "vertical",
      "aria-label": "监测分组列表",
      "data-refresh-key": `${keyPrefix}-rail-frame`,
    }, overviewWrap, listEl);

    if (onHoverGroup) {
      listen(frameEl, "pointerleave", () => onHoverGroup("", { immediate: true }));
    }

    listen(frameEl, "keydown", (event) => {
      if (!["ArrowDown", "ArrowUp", "Home", "End"].includes(event.key)) return;
      const items = [...frameEl.querySelectorAll('[role="tab"]')];
      if (!items.length) return;
      const cur = items.indexOf(event.target.closest?.('[role="tab"]'));
      if (cur < 0) return;
      event.preventDefault();
      let nextIdx = cur;
      if (event.key === "ArrowDown") nextIdx = Math.min(items.length - 1, cur + 1);
      else if (event.key === "ArrowUp") nextIdx = Math.max(0, cur - 1);
      else if (event.key === "Home") nextIdx = 0;
      else if (event.key === "End") nextIdx = items.length - 1;
      const target = items[nextIdx];
      target?.focus({ preventScroll: true });
      target?.click();
    });

    return node("div", { className: "a-topo-rail-shell", "data-refresh-key": `${keyPrefix}-rail-shell` }, frameEl);
  };

  const renderCompactGroupSelect = (groups, {
    activeGroup,
    onSelect,
    keyPrefix,
    metricDir = "both",
    includeFleetOverview = false,
    fleetActive = false,
    onSelectFleet = null,
  }) => {
    const options = [];
    const editing = orderDraft && groups.length > 1;
    const activeIndex = fleetActive ? -1 : groups.indexOf(activeGroup);
    if (includeFleetOverview) options.push(["__fleet__", `同图全景 (${groups.length} 组)`]);
    for (const [index, g] of groups.entries()) {
      const prefix = editing ? `${index + 1}. ` : "";
      options.push([g.groupName, `${prefix}${g.groupName} · ${groupMetricText(g, metricDir)}`]);
    }
    const currentVal = fleetActive ? "__fleet__" : (activeGroup?.groupName || groups[0]?.groupName || "");
    return node("div", { className: `a-con-link-picker${editing ? " is-manual" : ""}`, "data-refresh-key": `${keyPrefix}-picker` },
      makeNativeSelect({
        name: `${keyPrefix}_group_picker`,
        ariaLabel: "选择监测分组",
        options,
        value: currentVal,
        refreshKey: editing ? "topo-order-picker" : `${keyPrefix}-picker-select`,
        refreshOptions: true,
        className: "a-con-link-select-field",
        onChange: (val) => {
          if (val === "__fleet__") onSelectFleet?.();
          else onSelect(val);
        },
      }),
      editing && button("上移", () => moveActiveGroup(-1), {
        "data-topo-move": "up", "aria-label": "上移监测组", disabled: activeIndex <= 0,
      }),
      editing && button("下移", () => moveActiveGroup(1), {
        "data-topo-move": "down", "aria-label": "下移监测组", disabled: activeIndex < 0 || activeIndex === groups.length - 1,
      }),
    );
  };

  const renderGlobeOverlayTools = ({ compact = false } = {}) => {
    const pct = (linkCamera && linkBaseCamera)
      ? Math.max(25, Math.min(800, Math.round((linkCamera.radius / Math.max(1, linkBaseCamera.radius)) * 100)))
      : 100;
    const modified = globeCustom || Boolean(linkGlide) || (linkCamera && linkBaseCamera && !sameLinkCamera(linkCamera, linkBaseCamera));
    return node("div", {
      className: `a-lm-overlay-tools${compact ? " is-compact" : ""}`,
      role: "group",
      "aria-label": "3D 地球视角控制",
      "data-refresh-key": "lm-zoom-tools",
    },
      button("−", () => zoomGlobeBy(1 / 1.28, { animate: true }), { className: "a-button", title: "缩小视角", "data-refresh-key": "lm-zoom-out" }),
      button(modified ? `重置 ${pct}%` : `${pct}%`, () => resetGlobeView(), {
        className: "a-button",
        title: "恢复默认视角",
        disabled: !modified && !focusedItemKey && !fleetPinnedNodeID,
        "data-refresh-key": "lm-zoom-reset",
      }),
      button("+", () => zoomGlobeBy(1.28, { animate: true }), { className: "a-button", title: "放大视角", "data-refresh-key": "lm-zoom-in" }),
    );
  };

  // ==================== Dashboard 3-Rail Console Link Deck ====================

  const renderDashboardLinkDeck = (groups, activeGroup, renderWidth, isCompact, hasSideInspector) => {
    const rem = parseFloat(getComputedStyle(document.documentElement).fontSize) || 16;
    const css = getComputedStyle(cardEl);
    const railWidth = (token, fallback) => (parseFloat(css.getPropertyValue(token)) || fallback) * rem;
    const leftRailWidth = isCompact ? 0 : railWidth("--con-rail-l", 17.25);
    const rightRail = hasSideInspector ? (isCompact ? 13.25 * rem : railWidth("--con-rail-r", 16.5)) : 0;
    const mapWidth = Math.max(280, Math.round(renderWidth - leftRailWidth - rightRail));
    const sizeOpts = isCompact
      ? { minHeight: 300, maxHeight: 360, ratio: 0.90 }
      : { minHeight: 360, maxHeight: 430, ratio: 0.66 };

    lastFleetActive = false;
    lastActiveGroup = activeGroup;
    aimGlobe({
      fleet: false,
      groups,
      activeGroup,
      width: mapWidth,
      sizeOpts,
      scopeSig: `dash:${activeGroup.id}`,
    });

    const map = drawCurrentGlobe();
    bindGlobeInteractions(map);

    const stage = node("div", { className: "a-lm-stage", "data-refresh-key": "lm-stage" },
      node("div", { className: "a-lm-stage-head", "data-refresh-key": "lm-dash-head" },
        renderStageTitle(activeGroup, "", "lm-dash-badge"),
        renderGlobeOverlayTools({ compact: true }),
      ),
      map,
      node("span", { className: "a-lm-drag-hint", "aria-hidden": "true" },
        node("span", { className: "a-lm-mouse-hint" }, "拖拽旋转 · Ctrl+滚轮缩放"),
        node("span", { className: "a-lm-touch-hint" }, "拖拽旋转 · 双指缩放")),
    );

    const leftNav = isCompact
      ? renderCompactGroupSelect(groups, { activeGroup, onSelect: selectDashboardGroup, keyPrefix: "dash" })
      : renderVerticalGroupRail(groups, { activeGroup, onSelect: selectDashboardGroup, keyPrefix: "dash", showGroupColors: true });

    return node("div", {
      className: `a-con-link${isCompact ? " is-compact" : ""}`,
      "data-refresh-key": `single-stage-${activeGroup.id}`,
      "data-group-name": activeGroup.groupName,
    }, leftNav, stage, renderDashboardRightRail(activeGroup));
  };

  // ==================== Standalone #topology 3D Globe Console ====================

  const makeInspectorJumpRow = (g, keyPrefix, { pinnedSlot = null } = {}) => {
    const btn = node("button", {
      type: "button",
      className: "a-topo-inspector-jump",
      title: g.groupName,
      "data-refresh-key": `${keyPrefix}-${g.id}`,
      onclick: () => setTopoSelectedGroup(g.groupName, { showOverview: false }),
    },
      renderStatusDot(g, {
        active: fleetHoverGroup === g.groupName,
        pinnedSlot,
      }),
      node("span", { className: "a-topo-inspector-jump-name" }, g.groupName),
      node("span", { className: `a-topo-inspector-jump-val${g.overall.statusBadge.tone ? ` is-${g.overall.statusBadge.tone}` : ""}` }, groupMetricText(g, topoMetricDir)),
    );
    listen(btn, "pointerenter", () => setFleetHover(g.groupName, { delay: 180, keepInspector: true }));
    listen(btn, "pointerleave", () => setFleetHover(""));
    return btn;
  };

  const renderChainInspector = (group, focusKey, preview = false) => {
    const [type, indexText] = focusKey.split(":");
    const index = Number(indexText);
    const endpoint = type === "node" ? group.nodes[index] : null;
    const hop = type === "hop" ? group.hops[index] : null;
    const target = hop || group.overall;
    const ready = hop?.ready ?? group.availability.ready;
    const status = group.running
      ? { label: settlingProbeLabel(group) || "探测中", tone: "warn" }
      : group.overall.statusBadge;
    const pill = endpoint
      ? keyedStatus(endpoint.role, endpoint.issue || !endpoint.online ? "bad" : "ok", "role")
      : hop ? keyedStatus(`第 ${index + 1}/${group.hopCount} 跳`, hop.tone, "hop")
        : keyedStatus(status.label, status.tone, "status");
    const time = sampleTime(group.overall.sampledAt, date);
    const refresh = node("span", { className: "a-topo-inspector-meta", "data-refresh-key": "meta" },
      group.autoEnabled ? `自动 ${group.autoIntervalSeconds}s` : "自动已暂停", time ? " · " : null, time);
    const title = endpoint?.name || (hop && `${hop.from.name} → ${hop.to.name}`) || group.groupName;
    const subtitle = !focusKey && group.remark
      ? node("p", { className: "a-topo-inspector-route", "data-refresh-key": "route" }, group.remark)
      : null;
    const reason = endpoint ? endpoint.issue : hop ? hop.unavailableReason
      : group.overall.error || (!ready && group.availability.reason);
    const reading = (short, dir, available, label = `${short}延迟`) => ({ short, label, dir, ...directionReading(dir, available) });
    const adjacent = (neighbor, short, direction, name) => neighbor && reading(short, neighbor[direction], neighbor.ready, `${short}延迟 · ${name}`);
    const inbound = group.hops[index - 1], outbound = group.hops[index];
    const showForward = topoMetricDir !== "reverse" || !group.bidirectional;
    const readings = endpoint ? [
      showForward && adjacent(inbound, "入站", "forward", inbound?.from.name),
      showForward && adjacent(outbound, "出站", "forward", outbound?.to.name),
      !showForward && adjacent(outbound, "入站", "reverse", outbound?.to.name),
      !showForward && adjacent(inbound, "出站", "reverse", inbound?.from.name),
    ].filter(Boolean) : [
      (topoMetricDir !== "reverse" || !(hop?.bidirectional ?? group.bidirectional)) && reading("去程", target.forward, ready),
      (hop?.bidirectional ?? group.bidirectional) && topoMetricDir !== "forward" && reading("回程", target.reverse, ready),
    ].filter(Boolean);
    const protoBadge = node("span", { className: "a-badge a-topo-proto-badge", "data-refresh-key": "proto-tag" }, formatHopProtocolSummary(group, hop));
    return node("div", { className: "a-topo-inspector", "data-refresh-key": "topo-inspector" },
      node("div", { className: "a-topo-inspector-content", "data-refresh-key": "content" },
        node("div", { className: "a-topo-inspector-head", "data-refresh-key": "head" },
          node("div", { className: "a-topo-inspector-head-tags", "data-refresh-key": "head-tags" }, pill, protoBadge),
          focusKey ? button("返回全链", () => toggleFocus(focusKey), { className: "a-button a-topo-unfocus-pill", "data-refresh-key": "topo-unfocus" }) : refresh,
        ),
        node("div", { className: "a-topo-inspector-subject", "data-refresh-key": "subject" },
          railText("name", "a-con-link-name", title),
          endpoint?.address && node("code", { className: "a-dash-topo-code", "data-refresh-key": "addr" }, endpoint.address),
          endpoint?.nextAddress && endpoint.nextAddress !== endpoint.address &&
            node("code", { className: "a-dash-topo-code", "data-refresh-key": "next-addr" }, endpoint.nextAddress),
          subtitle,
        ),
        reason ? node("div", { className: "a-con-link-alert", "data-refresh-key": "reason" }, reason) : null,
        inspectorFigures(readings),
        inspectorDetails(readings),
        !focusKey ? railTrace(group, topoMetricDir) : null,
      ),
      !preview && canExecuteProbes()
        ? node("div", { className: "a-topo-inspector-foot", "data-refresh-key": "foot" },
            railProbeButton(group),
            node("div", { className: "a-topo-inspector-ops", "data-refresh-key": "ops" }, renderGroupActionButtons(group)),
          )
        : null,
    );
  };

  const renderStandaloneInspector = (groups, activeGroup, fleetActive, fleetModel, domainTitle) => {
    // 1) Fleet panoramic mode: hovered group (from globe/rail) -> pinned node -> panoramic summary
    if (fleetActive) {
      if (fleetHoverGroup && !fleetHoverKeepsInspector) {
        const hovered = groups.find(g => g.groupName === fleetHoverGroup);
        if (hovered) return renderChainInspector(hovered, "", true);
      }

      if (fleetPinnedNodeID && fleetModel) {
        const pinned = (fleetModel.nodes || []).find(n => n.id === fleetPinnedNodeID);
        if (pinned) {
          const related = groups.filter(g => g.nodes.some(n => n.agentID === pinned.id));
          const relList = node("div", { className: "a-topo-inspector-list", "data-refresh-key": "nrels" },
            node("span", { className: "a-con-label" }, `关联链路 (${related.length})`),
            ...related.slice(0, 6).map((g, idx) => makeInspectorJumpRow(g, "njump", { pinnedSlot: idx })),
          );
          listen(relList, "pointerleave", () => {
            if (fleetHoverKeepsInspector) setFleetHover("", { immediate: true });
          });
          return node("div", { className: "a-topo-inspector", "data-refresh-key": "topo-inspector" },
            node("div", { className: "a-topo-inspector-head", "data-refresh-key": "head" },
              railText("nname", "a-con-link-name", pinned.name),
              keyedStatus(pinned.isOnline ? "在线" : "离线", pinned.isOnline ? "ok" : "bad", "nstate"),
            ),
            pinned.ip ? node("code", { className: "a-dash-topo-code", "data-refresh-key": "nip" }, pinned.ip) : null,
            relList,
            node("div", { className: "a-topo-inspector-foot", "data-refresh-key": "foot" },
              button("取消聚焦", () => {
                fleetPinnedNodeID = "";
                patchLiveGlobe();
                patchStandaloneInspectorOnly();
                patchStandaloneRailOnly();
              }, { className: "a-topo-mini-btn", "data-refresh-key": "node-unpin" }),
            ),
          );
        }
      }

      const fStats = fleetModel?.stats || { total: groups.length, hopCount: 0, alertCount: 0, avgFwdMS: null, avgRevMS: null };
      const alertGroups = groups.filter(g => g.overall.statusBadge.tone === "bad" || g.overall.statusBadge.tone === "warn").slice(0, 5);
      let alertList = null;
      if (alertGroups.length) {
        alertList = node("div", { className: "a-topo-inspector-list", "data-refresh-key": "falerts" },
          node("div", { className: "a-topo-inspector-head" },
            node("strong", { className: "a-con-label" }, "需关注链路"),
            muted(`前 ${alertGroups.length} 项`),
          ),
          ...alertGroups.map(g => makeInspectorJumpRow(g, "falert")),
        );
        listen(alertList, "pointerleave", () => {
          if (fleetHoverKeepsInspector) setFleetHover("", { immediate: true });
        });
      }
      const online = fleetModel?.onlineNodes || 0;
      const total = fleetModel?.totalNodes || 0;
      const onlineRate = total ? online / total * 100 : 0;
      const mean = (label, value) => ({ label, parts: latencyParts(value), note: value == null ? "待采样" : "" });
      return node("div", { className: "a-topo-inspector is-panorama", "data-refresh-key": "topo-inspector" },
        node("div", { className: "a-topo-inspector-head", "data-refresh-key": "head" },
          railText("ftitle", "a-con-link-name", domainTitle),
          keyedStatus(fStats.alertCount ? `告警 ${fStats.alertCount}` : "正常", fStats.alertCount ? "bad" : "ok", "fstat"),
        ),
        node("div", { className: "a-topo-online", "data-refresh-key": "fnodes" },
          node("div", { className: "a-topo-inspector-head a-con-label" }, "在线节点", muted(`${fStats.total} 组 · ${fStats.hopCount} 跳`)),
          node("div", { className: "a-topo-inspector-head" }, figure([String(online), ` / ${total}`]), node("strong", {}, formatLoss(onlineRate))),
          progressBar(onlineRate),
        ),
        inspectorFigures([
          topoMetricDir !== "reverse" && mean("去程均值", fStats.avgFwdMS),
          topoMetricDir !== "forward" && mean("回程均值", fStats.avgRevMS),
        ].filter(Boolean)),
        alertList,
      );
    }
    return activeGroup ? renderChainInspector(activeGroup, focusedItemKey)
      : node("div", { className: "a-topo-inspector", "data-refresh-key": "topo-inspector" }, muted("请选择监测分组"));
  };

  // Lower analytical deck (single-group hops + history) with full-row hop focus.
  const renderStandaloneLowerDeck = (group) => {
    const hopMetric = (dir, ready) => node("span", {
      className: `a-topo-metric-cell ${dir?.status?.tone ? `is-${dir.status.tone}` : ""}`,
    }, formatDirBadgeMetric(dir, { ready }));
    const hopRows = group.hops.map((hop, idx) => {
      const key = `hop:${idx}`;
      const selected = focusedItemKey === key;
      return [
        node("button", {
          type: "button",
          className: `a-con-jump a-topo-hop-pick${selected ? " is-active" : ""}`,
          "aria-pressed": String(selected),
          "data-hop-idx": String(idx),
          onclick: (e) => { e.stopPropagation(); toggleFocus(key); },
        }, `第 ${hop.hopIndex + 1} 跳`),
        node("div", { className: "a-topo-path-cell" },
          node("span", {}, `${hop.from.name} ${hop.bidirectional ? "⇄" : "→"} ${hop.to.name}`),
          node("span", { className: "a-topo-addr-cell" },
            group.protocol === "tcp"
              ? `${hop.from.address || "—"} → ${hop.to.address || "—"} · ${formatHopProtocolSummary(group, hop)}`
              : `${hop.from.address || "—"} → ${hop.to.address || "—"}`),
        ),
        hopMetric(hop.forward, hop.ready),
        ...(group.bidirectional ? [hopMetric(hop.reverse, hop.ready)] : []),
        node("span", { title: hop.unavailableReason || null }, statusBadge(hop.statusLabel || "待采样", hop.tone || "")),
      ];
    });

    const hopsTable = table(["跳段", "路径与地址", "去程", ...(group.bidirectional ? ["回程"] : []), "状态"], hopRows, {
      label: "逐跳分段明细",
      paginate: 20,
      motion: false,
      emptyText: "暂无跳段明细",
      rowKey: (_, idx) => `${group.id}-hop-${idx}`,
    });

    const historyEntries = [...group.history]
      .sort((a, b) => Date.parse(b.sampled_at) - Date.parse(a.sampled_at));
    const sampleError = sample => [...new Set([sample.error, sample.forward?.error, sample.reverse?.error]
      .map(error => String(error || "").trim()).filter(Boolean))].join(" · ");
    const showSummary = historyEntries.some(sampleError);
    const sampleCols = ["采样时间", "状态", ...(group.bidirectional ? ["去程", "回程"] : ["去程延迟", "丢包率"])];
    if (showSummary) sampleCols.push("摘要");
    const latency = (dir, includeLoss) => {
      const outcome = probeDirectionOutcome(dir);
      let value = outcome === "unreachable" ? (dir?.tcp_status === "refused" ? "拒绝连接" : "不可达") : "—";
      if (outcome === "reachable") {
        value = formatMs(dir.avg_ms);
        if (includeLoss) value += ` (${formatLoss(dir.loss_percent)})`;
      }
      return node("span", { className: "a-topo-metric-cell" }, value);
    };
    const sampleRows = historyEntries.map(sample => {
      const forward = probeDirectionOutcome(sample.forward);
      const outcomes = group.bidirectional ? [forward, probeDirectionOutcome(sample.reverse)] : [forward];
      const dirs = group.bidirectional ? [sample.forward, sample.reverse] : [sample.forward];
      const refused = dirs.some(dir => dir?.tcp_status === "refused");
      const hardUnreachable = dirs.some(dir => probeDirectionOutcome(dir) === "unreachable" && dir?.tcp_status !== "refused");
      const complete = outcomes.every(outcome => outcome === "reachable");
      const state = hardUnreachable ? "不可达" : refused ? "拒绝连接" : complete ? "完成" : sample.state === "canceled" ? "已取消" : "探测未完成";
      const loss = forward === "reachable" || forward === "unreachable" ? sample.forward.loss_percent : null;
      return [
        node("span", { className: "a-topo-time-cell" }, date(sample.sampled_at)),
        statusBadge(state, hardUnreachable ? "bad" : complete ? "ok" : "warn"),
        latency(sample.forward, group.bidirectional),
        group.bidirectional ? latency(sample.reverse, true)
          : node("span", { className: `a-topo-metric-cell ${lossTone(loss)}` }, formatLoss(loss)),
        ...(showSummary ? [sampleError(sample) || "—"] : []),
      ];
    });

    const hopsPanel = node("section", { className: "a-topo-deck-pane a-topo-hops-pane", "data-refresh-key": `deck-hops-${group.id}` },
      node("div", { className: "a-topo-deck-pane-head" },
        node("h3", {}, "逐跳明细"),
        muted(`${group.hopCount} 跳 · ${group.bidirectional ? "双向" : "单向"}`),
      ),
      hopsTable,
    );
    listen(hopsPanel, "click", (event) => {
      if (event.target.closest?.(".a-topo-hop-pick")) return;
      const tr = event.target.closest?.("tbody tr");
      const pick = tr?.querySelector?.(".a-topo-hop-pick[data-hop-idx]");
      const idx = pick?.getAttribute("data-hop-idx");
      if (idx != null) toggleFocus(`hop:${idx}`);
    });

    const historyPanel = node("section", { className: "a-topo-deck-pane a-topo-history-pane", "data-refresh-key": `deck-hist-${group.id}` },
      node("div", { className: "a-topo-deck-pane-head" },
        node("h3", {}, "历史延迟"),
        muted(group.bidirectional ? "去/回双向" : "单向"),
      ),
      historyView(group, true),
    );

    const routeHopIndex = activeRouteHopIndex(group);
    const routeHop = group.hops[routeHopIndex] || group.hops[0];
    const routeDir = effectiveRouteDirection(group, routeHopIndex);
    const routeProto = effectiveRouteProtocol(group);
    const routePort = routeProto === "tcp" ? effectiveRoutePort(group, routeHop, routeDir) : 0;
    const routePanel = routeHop ? renderTopologyRoutePane(ctx, {
      group,
      hop: routeHop,
      direction: routeDir,
      mode: routeMode,
      protocol: routeProto,
      port: routePort,
      maskIP: routeMaskIP,
      canExecute: canExecuteProbes(),
      state: routeState,
      agents: getAgents(),
      onDirection: (nextDir) => {
        if (nextDir !== "forward" && nextDir !== "reverse") return;
        routeDirectionTouched = true;
        if (routeDirection !== nextDir) {
          routeDirection = nextDir;
          ctx.preferences?.patch?.("topology", { route_direction: nextDir });
          paint(true);
        }
      },
      onMode: (nextMode) => {
        if (nextMode !== "mtr" && nextMode !== "traceroute") return;
        routeModeTouched = true;
        if (routeMode !== nextMode) {
          routeMode = nextMode;
          ctx.preferences?.patch?.("topology", { route_mode: nextMode });
          paint(true);
        }
      },
      onProtocol: (nextProto) => {
        if (nextProto !== "icmp" && nextProto !== "tcp") return;
        routeProtocolTouched = true;
        if (routeProtocol !== nextProto) {
          routeProtocol = nextProto;
          ctx.preferences?.patch?.("topology", { route_protocol: nextProto });
          paint(true);
        }
      },
      onPortChange: (raw) => {
        routePortKey = `${group.id}:${routeHop.hopIndex}:${routeDir}`;
        routePortDraft = String(raw || "").replace(/[^\d]/g, "").slice(0, 5);
      },
      onMaskIP: (checked) => {
        routeMaskTouched = true;
        if (routeMaskIP !== checked) {
          routeMaskIP = checked;
          ctx.preferences?.patch?.("topology", { route_mask_ip: checked });
          paint(true);
        }
      },
      onSelectSnapshot: (snapID) => {
        if (routeState && snapID && routeState.selectedSnapshotID !== snapID) {
          routeState.selectedSnapshotID = snapID;
          paint(true);
        }
      },
      onStart: () => void startRouteTrace(group),
      onStop: () => void stopRouteTrace(group),
      onRetry: () => { updateRouteHistory(group, true); paint(true); },
    }) : null;

    const samplePageSize = 6;
    const sampleProtoSummary = formatHopProtocolSummary(group);
    const samplesPanel = node("section", { className: "a-topo-deck-pane a-topo-samples-pane", "data-refresh-key": `deck-samples-${group.id}` },
      node("div", { className: "a-topo-deck-pane-head" },
        node("h3", {}, "最近采样记录"),
        muted(sampleRows.length <= samplePageSize ? `${sampleProtoSummary} · 共 ${sampleRows.length} 条` : sampleProtoSummary),
      ),
      table(sampleCols, sampleRows, {
        label: "最近采样记录",
        paginate: samplePageSize,
        motion: false,
        emptyText: "暂无历史采样记录",
        rowKey: (_, idx) => {
          const sample = historyEntries[idx];
          return `${group.id}-${sample.id || sample.session_id || sample.sampled_at || idx}`;
        },
      }),
    );

    return node("div", { className: "a-topo-lower-deck", "data-refresh-key": `lower-deck-${group.id}` },
      hopsPanel, historyPanel, routePanel, samplesPanel,
    );
  };

  const buildStandaloneControlStrip = (groups, domainBuckets, effectiveDomain, domainStats) => {
    const domainOptions = [
      ["all", `全部域 (${groups.length})`],
      ...domainBuckets.map(d => [d.id, `${d.title} (${d.chains.length})`]),
    ];
    const domainSelect = makeNativeSelect({
      name: "topo_domain_select",
      ariaLabel: "按网络域筛选",
      options: domainOptions,
      value: effectiveDomain,
      refreshKey: "topo-domain-select",
      className: "a-topo-strip-select",
      onChange: (val) => setTopoDomainGroup(val),
    });

    const abnormalCount = domainStats.bad + domainStats.warn;
    const pausedCount = Math.max(0, domainStats.total - domainStats.autoEnabled);
    const filterDefs = [
      ["all", "全部", domainStats.total],
      ["abnormal", "异常", abnormalCount],
      ["multihop", "多跳", domainStats.multiHop],
      ["paused", "暂停", pausedCount],
    ];
    if (domainStats.running || topoStatusFilter === "running") filterDefs.push(["running", "探测中", domainStats.running]);

    const filterGroup = node("div", {
      className: "a-view-control a-dash-topo-filter-group",
      role: "group",
      "aria-label": "监测分组状态筛选",
      "data-refresh-key": "topo-filter-group",
    }, ...filterDefs.map(([id, label, count]) => button([
      id === "abnormal" && node("span", { className: "a-topo-dot is-bad", "aria-hidden": "true" }),
      node("span", {}, label),
      node("span", { className: "a-topo-filter-count" }, count),
    ], () => setTopoFilter(id), {
      className: "a-dash-topo-filter-btn",
      "data-filter": id,
      "aria-label": `${label} ${count}`,
      "aria-pressed": String(topoStatusFilter === id),
      "data-refresh-key": `filter-${id}`,
    })));

    const dirSwitch = node("div", {
      className: "a-view-control a-dash-topo-mode-switch",
      role: "group",
      "aria-label": "指标显示方向",
      "data-refresh-key": "topo-dir-switch",
    }, ...["both", "forward", "reverse"].map(dir => button(directionLabel(dir), () => setTopoMetricDir(dir), {
      className: "a-dash-topo-mode-btn",
      "aria-pressed": topoMetricDir === dir ? "true" : "false",
      "data-topo-dir-btn": dir,
      "data-refresh-key": `dir-${dir}`,
    })));

    const sortOptions = [
      ["default", "默认顺序"],
      ...(topoGroupOrder.length || topoSortBy === "manual" ? [["manual", "自定义"]] : []),
      ["abnormal", "异常优先"],
      ["latency_desc", "延迟降序"],
      ["loss_desc", "丢包降序"],
      ["name_asc", "名称 A–Z"],
      ...(lastFilteredGroups.length > 1 ? [["edit", "调整顺序"]] : []),
    ];
    const sortSelect = orderDraft ? node("div", {
      className: "a-topo-order-actions", "data-refresh-key": "topo-order-actions",
    },
      button("取消", () => finishGroupOrder(false), { "data-topo-order": "cancel" }),
      button("完成", () => finishGroupOrder(true), { "data-topo-order": "save", tone: "primary" }),
    ) : makeNativeSelect({
      name: "topo_sort_by",
      ariaLabel: "分组排序方式",
      options: sortOptions,
      value: topoSortBy,
      refreshKey: "topo-sort-select",
      refreshOptions: true,
      className: "a-topo-strip-select",
      onChange: (val) => val === "edit" ? startGroupOrder() : setTopoSort(val),
    });

    return node("div", { className: "a-topo-strip-bar", "data-refresh-key": "topo-controls" },
      domainSelect, filterGroup, dirSwitch, sortSelect,
    );
  };

  // ==================== Main Paint ====================

  const paint = (force = false) => {
    paintScheduled = false;
    paintForced = false;
    if (!canViewSurface() || disposed) return;
    if (groupOrdering?.preview() || (!force && globeDrag.dragging)) return;

    const states = getStates();
    const probesState = states.get("probes") || "";
    const probesData = getProbes();
    const rawPairs = Array.isArray(probesData?.pairs) ? probesData.pairs : [];
    const agents = getAgents();
    const orderIDs = getOrderIDs();

    const groups = canReadProbes()
      ? buildProbeGroupModels({ pairs: rawPairs, agents, orderIDs }).map((g, idx) => ({ ...g, colorSlot: idx }))
      : [];
    const stats = summarizeProbeGroups(groups);

    const measuredWidth = observedWidth >= 220 ? observedWidth : (bodyHost.clientWidth >= 220 ? bodyHost.clientWidth : 0);
    const fallbackWidth = Math.max(300, Math.min(1440, Math.round((window.innerWidth || 1280) - ((window.innerWidth || 1280) > 896 ? 260 : 32))));
    const renderWidth = Math.max(280, Math.round(measuredWidth > 0 ? measuredWidth : fallbackWidth));
    const rem = parseFloat(getComputedStyle(document.documentElement).fontSize) || 16;
    const layout = getComputedStyle(bodyHost).getPropertyValue("--topology-layout").trim();
    const isCompact = layout !== "wide";
    const hasSideInspector = layout !== "stacked";

    const domainMetaModel = isStandalonePage ? buildProbeTopologyModel({ groups, metricDir: topoMetricDir }) : null;
    const domainBuckets = domainMetaModel?.domainGroups || [];
    const effectiveDomain = (isStandalonePage && topoDomainGroup !== "all" && domainBuckets.some(d => d.id === topoDomainGroup))
      ? topoDomainGroup
      : "all";
    const domainBucketObj = domainBuckets.find(d => d.id === effectiveDomain) || null;
    const domainTitle = domainBucketObj ? `${domainBucketObj.title}全景` : "全球链路全景";
    lastEffectiveDomainTitle = domainTitle;

    const domainScopedGroups = effectiveDomain === "all"
      ? groups
      : groups.filter(g => domainGroupForProbeGroup(g).id === effectiveDomain);
    const domainStats = summarizeProbeGroups(domainScopedGroups);

    const filteredGroups = isStandalonePage
      ? filterAndSortProbeGroups(domainScopedGroups, {
          statusFilter: topoStatusFilter,
          sortBy: orderDraft ? "manual" : topoSortBy,
          manualOrder: orderDraft || topoGroupOrder,
          metricDir: topoMetricDir,
        })
      : groups;
    lastFilteredGroups = filteredGroups;

    const activeResolution = isStandalonePage
      ? resolveSelectedProbeGroup(filteredGroups, topoSelectedGroup)
      : resolveSelectedProbeGroup(groups, dashGroupName);
    const activeGroup = activeResolution.group;
    lastActiveGroup = activeGroup;

    if (activeGroup && focusedItemKey.startsWith("node:")) {
      const idx = Number(focusedItemKey.slice(5));
      if (!Number.isInteger(idx) || idx < 0 || idx >= activeGroup.nodes.length) focusedItemKey = "";
    } else if (activeGroup && focusedItemKey.startsWith("hop:")) {
      const idx = Number(focusedItemKey.slice(4));
      if (!Number.isInteger(idx) || idx < 0 || idx >= activeGroup.hops.length) focusedItemKey = "";
    } else if (!activeGroup) {
      focusedItemKey = "";
    }

    const fleetActive = isStandalonePage && topoMapShowAll && filteredGroups.length > 1;
    lastFleetActive = fleetActive;
    const fleetModel = fleetActive ? buildProbeTopologyModel({ groups: filteredGroups, metricDir: topoMetricDir }) : null;
    lastFleetModel = fleetModel;
    if (!fleetActive) {
      clearFleetHoverTimer();
      fleetHoverGroup = "";
      fleetHoverKeepsInspector = false;
      fleetPinnedNodeID = "";
    } else if (fleetPinnedNodeID && !(fleetModel?.nodes || []).some(n => n.id === fleetPinnedNodeID)) {
      fleetPinnedNodeID = "";
    }

    const waiting = canReadProbes() && (!states.has("probes") || probesState === "loading") && !rawPairs.length;
    const denied = !canReadProbes() || probesState === "denied";
    const failed = probesState === "failed";
    updateHistory(denied || fleetActive ? null : activeGroup);
    updateRouteHistory(denied || fleetActive ? null : activeGroup);

    let nextStatus = "";
    if (denied) nextStatus = "无诊断读取权限";
    else if (failed) nextStatus = rawPairs.length ? "刷新失败 · 保留上次记录" : "探测链路读取失败";

    const sig = [
      isStandalonePage,
      renderWidth,
      layout,
      nextStatus, waiting,
      probesState,
      dashGroupName,
      topoMapShowAll,
      effectiveDomain,
      topoSelectedGroup,
      topoStatusFilter,
      topoSortBy,
      topoGroupOrder,
      orderDraft,
      topoMetricDir,
      routeMode,
      routeProtocol,
      routeMaskIP,
      routeDirection,
      routeState?.key || "",
      Boolean(routeState?.busy),
      Boolean(routeState?.error),
      Boolean(routeState?.starting),
      Boolean(routeState?.stopping),
      routeState?.selectedSnapshotID || "",
      routeState?.data?.snapshots?.length || 0,
      routeState?.data?.snapshots?.[0]?.id || "",
      routeState?.liveSession?.id || "",
      routeState?.liveSession?.state || "",
      routePollTick,
      focusedItemKey,
      fleetPinnedNodeID,
      globeCustom,
      canExecuteProbes(),
      groups.map(g => ({
        id: g.id,
        groupName: g.groupName,
        remark: g.remark,
        running: g.running,
        activeState: g.activeState,
        revision: g.revision,
        autoEnabled: g.autoEnabled,
        autoIntervalSeconds: g.autoIntervalSeconds,
        availability: g.availability,
        nodes: g.nodes,
        hops: g.hops,
        overall: g.overall,
        history: g.history,
        latestAt: g.overall.sampledAt,
      })),
    ];
    if (!force && sameReadValue(sig, lastPaintSignature)) {
      for (const time of bodyHost.querySelectorAll("time.a-con-link-time")) {
        const age = sampleAge(time.dateTime);
        if (time.textContent !== age) time.textContent = age;
      }
      return;
    }
    lastPaintSignature = sig;

    if (statusNode.textContent !== nextStatus) {
      statusNode.textContent = nextStatus;
      if (failed) ctx.announce(nextStatus, "warn");
    }

    const blank = !groups.length && !waiting && !failed && !denied;
    if (isStandalonePage) {
      controlsHost.hidden = denied || waiting || (failed && !groups.length);
      patchChildren(controlsHost, controlsHost.hidden ? [] : [
        buildStandaloneControlStrip(groups, domainBuckets, effectiveDomain, domainStats),
      ]);
    } else {
      const alertCount = stats.bad + stats.warn;
      patchChildren(headerBadges, [alertCount ? keyedStatus(`告警 ${alertCount}`, "bad", "head-alert") : null]);
      patchChildren(headerActions, [
        node("a", { className: "a-button a-topo-mini-btn", href: "#topology", "data-refresh-key": "open-topology-page" }, "拓扑详情"),
        canExecuteProbes() && blank ? button("新建监测组", () => probeController.openCreate(), {
          className: "a-topo-mini-btn", tone: "primary", glyph: "plus", "data-refresh-key": "add-probe-group",
        }) : null,
        denied ? keyed("head-status", statusNode) : null,
      ]);
    }

    const bodyChildren = [];
    if (denied) {
      bodyChildren.push(keyed("denied-notice", notice("当前账号缺少监测链路读取权限（需节点读取与任务读取权限）。", "warn")));
      patchBody(bodyChildren);
      return;
    }

    if (!groups.length) {
      if (waiting) {
        bodyChildren.push(keyed('pending-groups', skeletonBlock(5)));
        patchBody(bodyChildren);
        return;
      }
      const msg = failed
          ? "监测分组读取失败，请点击右上角刷新重试。"
          : canExecuteProbes()
            ? "暂无监测分组，点击右上角「新建监测组」创建一条监测链路。"
            : "暂无已配置的监测分组。";
      bodyChildren.push(keyed("empty-groups", empty(msg)));
      patchBody(bodyChildren);
      return;
    }

    // ==================== #dashboard Mode ====================
    if (!isStandalonePage) {
      if (activeGroup) bodyChildren.push(renderDashboardLinkDeck(groups, activeGroup, renderWidth, isCompact, hasSideInspector));
      patchBody(bodyChildren);
      const pickerEl = bodyHost.querySelector('select[name="dash_group_picker"]');
      if (pickerEl && document.activeElement !== pickerEl && activeGroup) pickerEl.value = activeGroup.groupName;
      if (activeGroup) revealActiveGroup(`dash:${activeGroup.id}`);
      return;
    }

    // ==================== #topology Standalone Console Mode ====================


    if (!filteredGroups.length) {
      bodyChildren.push(keyed("filter-empty", node("div", { className: "a-topo-empty-box" },
        empty("当前筛选条件下无匹配的监测分组。"),
        node("div", { className: "a-actions" },
          topoStatusFilter !== "all"
            ? button("显示全部状态", () => setTopoFilter("all"), { className: "a-button", "data-refresh-key": "reset-topo-filter" })
            : null,
          effectiveDomain !== "all"
            ? button("显示全部域", () => setTopoDomainGroup("all"), { className: "a-button", "data-refresh-key": "reset-topo-domain" })
            : null,
        ),
      )));
      patchBody(bodyChildren);
      return;
    }

    const wide = renderWidth >= 1500;
    const leftRailPx = wide ? 17.5 * rem : 15.75 * rem;
    const rightRailPx = wide ? 18.5 * rem : 17 * rem;
    const leftRailWidth = isCompact ? 0 : leftRailPx;
    const rightRail = hasSideInspector ? (isCompact ? 13.25 * rem : rightRailPx) : 0;
    const mapWidth = Math.max(280, Math.round(renderWidth - leftRailWidth - rightRail));
    const sizeOpts = isCompact
      ? { minHeight: 320, maxHeight: 380, ratio: 0.95 }
      : fleetActive
        ? (wide
            ? { minHeight: 580, maxHeight: 680, ratio: 0.66 }
            : { minHeight: 540, maxHeight: 620, ratio: 0.92 })
        : (wide
            ? { minHeight: 470, maxHeight: 540, ratio: 0.56 }
            : { minHeight: 430, maxHeight: 490, ratio: 0.76 });

    const scopeSig = fleetActive
      ? `fleet:${effectiveDomain}:${topoStatusFilter}:${filteredGroups.length}`
      : `single:${activeGroup?.id || "none"}`;

    aimGlobe({
      fleet: fleetActive,
      groups: filteredGroups,
      activeGroup: activeGroup || filteredGroups[0],
      width: mapWidth,
      sizeOpts,
      scopeSig,
    });

    const globeSvg = drawCurrentGlobe();
    if (globeSvg) bindGlobeInteractions(globeSvg);

    const extTargets = fleetActive ? extractPublicTargets(filteredGroups) : [];
    const extDock = extTargets.length
      ? node("div", { className: "a-topo-ext-dock", "data-refresh-key": "topo-ext-dock" },
          node("span", { className: "a-con-label a-topo-ext-dock-label" }, "公网出口"),
          ...extTargets.map((target) => {
            const chip = node("button", {
              type: "button",
              className: `a-topo-ext-chip${target.tone ? ` is-${target.tone}` : ""}`,
              "aria-label": `${target.name} · ${target.metricText} · ${target.groupName}`,
              "data-refresh-key": `ext-chip-${target.address}`,
              onclick: () => setTopoSelectedGroup(target.groupName, { showOverview: false }),
            },
              node("span", { className: `a-topo-dot is-${target.tone || "ok"}`, "aria-hidden": "true" }),
              node("span", { className: "a-topo-ext-addr" }, target.name),
              node("span", { className: "a-topo-ext-metric" }, target.metricText),
            );
            listen(chip, "pointerenter", () => setFleetHover(target.groupName));
            listen(chip, "pointerleave", () => setFleetHover(""));
            return chip;
          }),
        )
      : null;

    const onSelectOverview = () => {
      setTopoSelectedGroup(topoSelectedGroup, { persist: false, showOverview: true });
    };
    const onSelectGroup = (gName) => {
      setTopoSelectedGroup(gName, { showOverview: false });
    };

    const dragHintText = fleetActive
      ? "拖拽旋转 · Ctrl+滚轮缩放 · 点击 +N 展开近距集群"
      : "拖拽旋转 · Ctrl+滚轮缩放 · 点击弧线或节点聚焦";

    const globeStage = node("div", { className: "a-topo-globe-stage", "data-refresh-key": "topo-globe-stage" },
      node("div", { className: "a-lm-stage", "data-refresh-key": "lm-stage" },
        node("div", { className: "a-lm-stage-head", "data-refresh-key": "lm-topo-head" },
          renderStageTitle(fleetActive ? null : activeGroup, domainTitle, "lm-topo-badge"),
          renderGlobeOverlayTools({ compact: isCompact }),
        ),
        globeSvg,
        node("span", { className: "a-lm-drag-hint", "aria-hidden": "true" }, dragHintText),
      ),
      extDock,
    );

    const leftRail = isCompact
      ? renderCompactGroupSelect(filteredGroups, {
          activeGroup,
          onSelect: onSelectGroup,
          keyPrefix: "topo",
          metricDir: topoMetricDir,
          includeFleetOverview: filteredGroups.length > 1,
          fleetActive,
          onSelectFleet: onSelectOverview,
        })
      : renderVerticalGroupRail(filteredGroups, {
          activeGroup,
          onSelect: onSelectGroup,
          keyPrefix: "topo",
          metricDir: topoMetricDir,
          includeFleetOverview: filteredGroups.length > 1,
          fleetActive,
          onSelectFleet: onSelectOverview,
          showGroupColors: true,
          onHoverGroup: setFleetHover,
        });

    const rightInspector = renderStandaloneInspector(filteredGroups, activeGroup, fleetActive, fleetModel, domainTitle);

    bodyChildren.push(
      node("div", {
        className: `a-topo-console-grid${isCompact ? " is-compact" : ""}${fleetActive ? " is-panorama" : ""}`,
        "data-refresh-key": "topo-console-grid",
      }, leftRail, globeStage, rightInspector),
    );

    if (!fleetActive && activeGroup) {
      bodyChildren.push(renderStandaloneLowerDeck(activeGroup));
    }

    patchBody(bodyChildren);

    const syncVal = (host, selector, val) => {
      const el = host.querySelector(selector);
      if (el && document.activeElement !== el && el.value !== val) el.value = val;
    };
    syncVal(controlsHost, 'select[name="topo_sort_by"]', topoSortBy);
    syncVal(controlsHost, 'select[name="topo_domain_select"]', effectiveDomain);
    syncVal(bodyHost, 'select[name="topo_group_picker"]', fleetActive ? "__fleet__" : (activeGroup?.groupName || ""));

    revealActiveGroup(fleetActive ? "topo:fleet" : `topo:${activeGroup?.id || ""}`);
  };

  const schedulePaint = (force = false) => {
    if (force) paintForced = true;
    if (paintScheduled || disposed || !canViewSurface()) return;
    paintScheduled = true;
    queueMicrotask(() => {
      if (!paintScheduled || disposed) return;
      const useForce = paintForced;
      paintScheduled = false;
      paintForced = false;
      if (ctx.current()) paint(useForce);
    });
  };

  const onProbeSaved = (saved, { isEdit = false, previousGroupName = "" } = {}) => {
    const nextName = String(saved?.group_name || "").trim();
    if (!nextName) return;
    if (!isStandalonePage) {
      if (!isEdit || dashGroupName === previousGroupName || !dashGroupName) {
        dashGroupTouched = true;
        dashGroupName = nextName;
        ctx.preferences?.patch?.("dashboard", { topo_group: nextName });
      }
    } else {
      const patchFields = {};
      if (!isEdit || topoSelectedGroup === previousGroupName || !topoMapShowAll) {
        topoGroupTouched = true;
        topoSelectedGroup = nextName;
        patchFields.selected_group = nextName;
        if (!isEdit) topoMapShowAll = false;
      }
      if (!isEdit && topoStatusFilter !== "all") {
        topoFilterTouched = true;
        topoStatusFilter = "all";
        patchFields.status_filter = "all";
      }
      if (!isEdit && topoDomainGroup !== "all") {
        topoDomainTouched = true;
        topoDomainGroup = "all";
        patchFields.domain_group = "all";
      }
      if (Object.keys(patchFields).length) {
        ctx.preferences?.patch?.("topology", patchFields);
      }
    }
  };

  const onProbeDeleted = (pair) => {
    const deletedName = String(pair?.group_name || "").trim();
    if (!deletedName) return;
    if (!isStandalonePage && dashGroupName === deletedName) {
      dashGroupName = "";
      focusedItemKey = "";
    }
    if (isStandalonePage && topoSelectedGroup === deletedName) {
      topoSelectedGroup = "";
      focusedItemKey = "";
    }
  };

  const card = canViewSurface() && (isStandalonePage
    ? node("section", { className: "a-card is-standalone", "aria-label": "监测分组拓扑" }, bodyHost)
    : section("链路延迟", bodyHost,
      node("div", { className: "a-actions a-dash-topo-tools" }, headerBadges, headerActions)));
  cardEl = card || null;
  card?.classList?.add("a-dash-topo-card");
  if (card && !isStandalonePage) card.classList.add("a-con-link-card");

  return {
    visible: Boolean(card),
    element: card,
    controls: controlsHost,
    paint,
    schedulePaint,
    onProbeSaved,
    onProbeDeleted,
  };
}

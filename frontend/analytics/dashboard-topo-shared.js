import { appendChartWash, createSVGEl, monotonePath } from "./dashboard-panel.js";
import { compactDate } from "./appearance.js";
import { isProbeRunning as isModelProbeRunning } from "../modules/dashboard-model.js";
import { listen } from "./live-dom.js";
import { positionElement } from "./motion.js";
import { latencyCeiling, tracePaths } from "./measurement-reports.js";
import { networkKind, networkName } from "./nexttrace-format.js";
import { measurementText } from "./network-tools-privacy.js";
import { nodeRegionFlag } from "./node-region.js";
import { badge, button, muted, node } from "./ui.js";
import { geoRegionDetails } from "../modules/region-model.js";
import { PACIFIC_MAP_BOUNDS, projectPacificGeo } from "./pacific-map-data.js";

export const INK_COLOR = "#18181b";
export const SOFT_INK_COLOR = "#62626b";
export const BORDER_COLOR = "#e4e4e7";
export const BAD_COLOR = "#a41a2b";
export const IDLE_FLOW_COLOR = "#a1a1aa";
export const OK_COLOR = "#155731";
export const WARN_COLOR = "#b45309";
export const RUNNING_COLOR = "#0284c7";
export const CO_LOCATED_RADIUS_PX = 5.5;

export function tonePalette(tone) {
  if (tone === "ok") {
    return {
      stroke: "#155731",
      fill: "#eef9f0",
      border: "#c9e8d2",
      ink: "#155731",
      pulse: "#22c55e",
      pulseCore: "#dcfce7",
      activeDot: "#4ade80",
    };
  }
  if (tone === "warn") {
    return {
      stroke: "#b45309",
      fill: "#fff8e9",
      border: "#efddbb",
      ink: "#754511",
      pulse: "#f59e0b",
      pulseCore: "#fef3c7",
      activeDot: "#fbbf24",
    };
  }
  if (tone === "bad") {
    return {
      stroke: "#a41a2b",
      fill: "#fff2f3",
      border: "#f2cdd2",
      ink: "#a41a2b",
      pulse: "#ef4444",
      pulseCore: "#fee2e2",
      activeDot: "#f87171",
    };
  }
  if (tone === "running") {
    return {
      stroke: "#0284c7",
      fill: "#f0f9ff",
      border: "#bae6fd",
      ink: "#0369a1",
      pulse: "#38bdf8",
      pulseCore: "#e0f2fe",
      activeDot: "#38bdf8",
    };
  }
  return {
    stroke: "#71717a",
    fill: "#f4f4f5",
    border: "#e4e4e7",
    ink: "#52525b",
    pulse: "#a1a1aa",
    pulseCore: "#f4f4f5",
    activeDot: "#a1a1aa",
  };
}

export function isProbeRunning(probe) {
  if (!probe) return false;
  if (probe.running) return true;
  return isModelProbeRunning(probe);
}

export function resolveChainTone(probe) {
  if (!probe) return "";
  if (isProbeRunning(probe)) return "running";
  const rawTone = probe.tone ?? probe.overall?.statusBadge?.tone ?? probe.overall?.tone ?? probe.status?.tone ?? "";
  if (rawTone === "ok" || rawTone === "warn" || rawTone === "bad" || rawTone === "running") {
    return rawTone;
  }
  return "";
}

export function resolveArrowMarkerID(prefix = "a-topo", tone = "", small = false) {
  const norm = tone === "ok" || tone === "warn" || tone === "bad" || tone === "running" ? tone : "idle";
  return `${prefix}-arrow-${small ? "sm-" : ""}${norm}`;
}

export function visualUnits(text) {
  let units = 0;
  for (const ch of String(text || "")) {
    units += ch.charCodeAt(0) > 255 ? 1.85 : 1;
  }
  return units;
}

export function clipLabel(text, maxUnits) {
  const value = String(text || "");
  let units = 0;
  let out = "";
  for (const ch of value) {
    const step = ch.charCodeAt(0) > 255 ? 1.85 : 1;
    if (units + step > maxUnits) return out ? `${out}…` : "…";
    units += step;
    out += ch;
  }
  return out;
}

/** Discrete CSS animation speed class for live probe pulses (strict CSP, zero inline styles). */
export function flowSpeedClass(latencyMS) {
  const ms = Number(latencyMS);
  if (!Number.isFinite(ms) || ms <= 0) return "is-speed-med";
  if (ms <= 60) return "is-speed-fast";
  if (ms <= 160) return "is-speed-med";
  return "is-speed-slow";
}

export function formatMs(ms, digits = null) {
  if (typeof ms !== "number" || !Number.isFinite(ms)) return "—";
  const d = digits != null ? digits : (ms >= 100 ? 0 : 1);
  return `${ms.toFixed(d)} ms`;
}

export function formatMsCompact(ms) {
  if (typeof ms !== "number" || !Number.isFinite(ms)) return "—";
  return `${ms.toFixed(ms >= 100 ? 0 : 1)}ms`;
}

export function formatLoss(loss) {
  if (typeof loss !== "number" || !Number.isFinite(loss)) return "—";
  return `${loss.toFixed(loss % 1 === 0 ? 0 : 1)}%`;
}

export function formatProbeProtocolTag(protocol = "icmp", port = 0) {
  const proto = String(protocol || "icmp").trim().toLowerCase();
  if (proto !== "tcp") return "ICMP";
  const numeric = Number(port);
  return Number.isInteger(numeric) && numeric > 0 ? `TCP ${numeric}` : "TCP 443";
}

export function formatHopProtocolSummary(group, hop = null) {
  if (!group || group.protocol !== "tcp") return "ICMP";
  const targetHop = hop || (group.hops?.length === 1 ? group.hops[0] : null);
  const fwdPort = targetHop?.forwardPort || group.port || 443;
  const revPort = targetHop?.bidirectional ? (targetHop.reversePort || group.port || 443) : 0;
  if (revPort && revPort !== fwdPort) {
    return `TCP · 去 ${fwdPort} / 回 ${revPort}`;
  }
  return `TCP ${fwdPort}`;
}

export function formatDirBadgeMetric(dir, { prefix = "", ready = true } = {}) {
  if (!ready && (!dir || !dir.available)) return `${prefix}暂不可用`;
  if (!dir || !dir.available) return `${prefix}待采样`;
  if (!dir.outcome) return `${prefix}待采样`;
  if (dir.outcome === "inconclusive") return `${prefix}未完成`;
  if (dir.tcpStatus === "refused") return `${prefix}拒绝连接`;
  if (dir.outcome === "unreachable") return `${prefix}不可达`;
  const rtt = formatMsCompact(dir.avgMS);
  const loss = dir.lossPercent > 0 ? ` · ${formatLoss(dir.lossPercent)}` : "";
  return `${prefix}${rtt}${loss}`;
}

export function summarizeGroupMetricLine(group, metricDir = "both") {
  if (!group) return "—";
  const { overall, bidirectional, availability } = group;
  if (!availability?.ready && !overall?.forward?.available) return availability?.reason || "暂不可用";
  if (metricDir === "reverse") {
    if (!bidirectional) return "单向链路";
    return formatDirBadgeMetric(overall.reverse, { prefix: "回 ", ready: availability?.ready });
  }
  if (metricDir === "forward" || !bidirectional) {
    return formatDirBadgeMetric(overall.forward, { prefix: bidirectional ? "去 " : "", ready: availability?.ready });
  }
  const f = formatDirBadgeMetric(overall.forward, { prefix: "去 ", ready: availability?.ready });
  const r = formatDirBadgeMetric(overall.reverse, { prefix: "回 ", ready: availability?.ready });
  return `${f} / ${r}`;
}

export function isProbeUnreachable(probe) {
  if (!probe || probe.unavailableReverse) return false;
  const mode = probe.metricDir || "both";
  const directions = [mode !== "reverse" && probe.forward, mode !== "forward" && probe.bidirectional && probe.reverse];
  return directions.some(dir => dir?.outcome === "unreachable" && dir?.tcpStatus !== "refused") && !directions.some(dir => dir?.outcome === "reachable");
}

export function buildProbePillLabel(probe, compact = false, dense = false, metricDir = null) {
  if (!probe) return "—";
  const dirMode = metricDir || probe.metricDir || "both";
  const prefix = "";
  if (isProbeRunning(probe)) return `${prefix}探测中…`;
  if (probe.unavailableReverse || (dirMode === "reverse" && !probe.bidirectional)) return `${prefix}单向`;
  if (isProbeUnreachable(probe)) {
    if (compact) return `${prefix}不可达`;
    return probe.lossPercent != null && probe.lossPercent >= 100
      ? `${prefix}不可达 · 100%`
      : `${prefix}${probe.metricLabel || "不可达"}`;
  }
  const fmtPct = (v) => Number(v).toFixed(Number(v) % 1 ? 1 : 0);
  const slash = compact || dense ? "/" : " / ";
  const hasPrimary = probe.latencyMS != null && Number.isFinite(Number(probe.latencyMS))
    && !(probe.fwdLossPercent != null && Number(probe.fwdLossPercent) >= 100 && Number(probe.latencyMS) <= 0);
  const hasRev = dirMode === "both" && Boolean(probe.bidirectional) && probe.revLatencyMS != null && Number.isFinite(Number(probe.revLatencyMS))
    && !(probe.revLossPercent != null && Number(probe.revLossPercent) >= 100 && Number(probe.revLatencyMS) <= 0);

  if (dirMode === "both" && probe.bidirectional && (hasPrimary || hasRev)) {
    const fLoss = probe.fwdLossPercent != null && Number.isFinite(Number(probe.fwdLossPercent)) ? Number(probe.fwdLossPercent) : null;
    const rLoss = probe.revLossPercent != null && Number.isFinite(Number(probe.revLossPercent)) ? Number(probe.revLossPercent) : null;
    const fUnreach = probe.forward?.outcome === "unreachable";
    const rUnreach = probe.reverse?.outcome === "unreachable";
    const isAsymLoss = (fLoss != null && rLoss != null && Math.round(fLoss * 10) !== Math.round(rLoss * 10) && (fLoss > 0 || rLoss > 0))
      || (hasPrimary !== hasRev);
    if (isAsymLoss && !dense) {
      const dirSpace = compact ? "" : " ";
      const dirSep = " / ";
      const fPart = hasPrimary
        ? `去${dirSpace}${formatMsCompact(Number(probe.latencyMS))}${fLoss != null && fLoss > 0 ? `·${fmtPct(fLoss)}%` : ""}`
        : `去${dirSpace}${fUnreach ? "×" : "—"}`;
      const rPart = hasRev
        ? `回${dirSpace}${formatMsCompact(Number(probe.revLatencyMS))}${rLoss != null && rLoss > 0 ? `·${fmtPct(rLoss)}%` : ""}`
        : `回${dirSpace}${rUnreach ? "×" : "—"}`;
      return `${prefix}${fPart}${dirSep}${rPart}`;
    }
  }

  let rtt = "";
  let dirLoss = probe.lossPercent;
  let dirJitterHigh = Boolean(probe.jitterHigh);
  let dirLatencyHigh = Boolean(probe.latencyHigh);

  if (dirMode === "reverse") {
    const revVal = probe.metricDir !== "reverse" && probe.revLatencyMS != null ? probe.revLatencyMS : probe.latencyMS;
    const revLossVal = probe.metricDir !== "reverse" && probe.revLossPercent != null ? probe.revLossPercent : probe.lossPercent;
    const revOk = revVal != null && Number.isFinite(Number(revVal))
      && !(revLossVal != null && Number(revLossVal) >= 100 && Number(revVal) <= 0);
    if (!revOk) return `${prefix}${probe.metricLabel || "待采样"}`;
    rtt = compact ? `回${formatMsCompact(Number(revVal))}` : `回 ${formatMsCompact(Number(revVal))}`;
    if (probe.metricDir !== "reverse" && probe.revLossPercent != null) dirLoss = probe.revLossPercent;
    if (probe.metricDir !== "reverse" && probe.revJitterHigh !== undefined) dirJitterHigh = Boolean(probe.revJitterHigh);
  } else if (dirMode === "forward") {
    if (!hasPrimary) return `${prefix}${probe.metricLabel || "待采样"}`;
    rtt = compact
      ? (probe.bidirectional ? `去${formatMsCompact(Number(probe.latencyMS))}` : formatMsCompact(Number(probe.latencyMS)))
      : (!probe.bidirectional ? formatMsCompact(Number(probe.latencyMS)) : `去 ${formatMsCompact(Number(probe.latencyMS))}`);
    if (probe.metricDir !== "forward" && probe.fwdLossPercent != null) dirLoss = probe.fwdLossPercent;
    if (probe.metricDir !== "forward" && probe.fwdJitterHigh !== undefined) dirJitterHigh = Boolean(probe.fwdJitterHigh);
  } else if (probe.bidirectional && (hasPrimary || hasRev)) {
    const fKnown = probe.forward?.outcome === "unreachable";
    const rKnown = probe.reverse?.outcome === "unreachable";
    const f = hasPrimary ? formatMsCompact(Number(probe.latencyMS)) : (fKnown ? "×" : "—");
    const r = hasRev ? formatMsCompact(Number(probe.revLatencyMS)) : (rKnown ? "×" : "");
    rtt = dense || !r ? f : `${f}${slash}${r}`;
  } else if (hasPrimary) {
    rtt = formatMsCompact(Number(probe.latencyMS));
  } else {
    return `${prefix}${probe.metricLabel || "待采样"}`;
  }

  if (dirLoss == null) return `${prefix}${rtt}`;
  const lossVal = Number(dirLoss);
  const lossNum = fmtPct(lossVal);
  if (lossVal > 0) {
    return compact ? `${prefix}${rtt} · ${lossNum}%` : `${prefix}${rtt} · 丢包${lossNum}%`;
  }
  const base = compact ? `${prefix}${rtt}` : `${prefix}${rtt} · 0%`;
  if (dirJitterHigh) return `${base}${compact ? " · 抖" : " · 高抖动"}`;
  if (dirLatencyHigh) return `${base}${compact ? " · 慢" : " · 高延迟"}`;
  return base;
}

export function buildProbeShortAlertLabel(probe) {
  if (!probe) return "异常";
  const prefix = "";
  if (isProbeRunning(probe)) return `${prefix}探测中…`;
  if (isProbeUnreachable(probe)) return `${prefix}不可达`;
  if (probe.lossPercent != null && probe.lossPercent > 0) {
    const lossNum = probe.lossPercent.toFixed(probe.lossPercent % 1 ? 1 : 0);
    return `${prefix}丢包${lossNum}%`;
  }
  if (probe.jitterHigh) return `${prefix}高抖动`;
  if (probe.latencyHigh) return `${prefix}高延迟`;
  return `${prefix}${probe.metricLabel || "异常"}`;
}

export function selectTopAmbientBadProbeIDs(probeLinks, { includeExternal = true, maxCount = 6 } = {}) {
  const candidates = (probeLinks || []).filter((p) => (p.tone === "bad" || p.tone === "warn") && (includeExternal || !p.isExternal));
  candidates.sort((a, b) => {
    const toneWeight = { bad: 2, warn: 1 };
    const tDiff = (toneWeight[b.tone] || 0) - (toneWeight[a.tone] || 0);
    if (tDiff !== 0) return tDiff;
    const aUnreach = isProbeUnreachable(a) ? 1 : 0;
    const bUnreach = isProbeUnreachable(b) ? 1 : 0;
    if (bUnreach !== aUnreach) return bUnreach - aUnreach;
    const lossDiff = (Number(b.lossPercent) || 0) - (Number(a.lossPercent) || 0);
    if (lossDiff !== 0) return lossDiff;
    const latDiff = (Number(b.latencyMS) || 0) - (Number(a.latencyMS) || 0);
    if (latDiff !== 0) return latDiff;
    return String(a.id || "").localeCompare(String(b.id || ""));
  });
  return new Set(candidates.slice(0, Math.max(0, maxCount)).map((p) => p.id));
}

export function buildBidirectionalPillLines(hop, metricDir = "both") {
  const prefix = "";
  const fmtPct = (v) => Number(v).toFixed(Number(v) % 1 ? 1 : 0);

  if (hop?.running) {
    const line1 = `${prefix}探测中…`;
    const line2 = hop?.bidirectional && metricDir === "both" ? "去/回检测中" : "链路检测中";
    return { line1, line2, fullLabel: `${line1} · ${line2}` };
  }

  if (hop?.unavailableReverse || (metricDir === "reverse" && !hop?.bidirectional)) {
    const line1 = `${prefix}单向链路`;
    const line2 = "无回程测量";
    return { line1, line2, fullLabel: `${line1} · ${line2}` };
  }

  const showFwd = metricDir !== "reverse";
  const showRev = Boolean(hop?.bidirectional) && metricDir !== "forward";

  const hasFwd = showFwd && hop?.latencyMS != null && Number.isFinite(Number(hop.latencyMS))
    && !(hop?.fwdLossPercent != null && Number(hop.fwdLossPercent) >= 100 && Number(hop.latencyMS) === 0);
  const hasRev = showRev && hop?.revLatencyMS != null && Number.isFinite(Number(hop.revLatencyMS))
    && !(hop?.revLossPercent != null && Number(hop.revLossPercent) >= 100 && Number(hop.revLatencyMS) === 0);
  const singleReverseVal = metricDir === "reverse" && hop?.latencyMS != null && Number.isFinite(Number(hop.latencyMS));

  const lossVal = hop?.lossPercent != null
    ? Number(hop.lossPercent)
    : (hop?.fwdLossPercent != null ? Number(hop.fwdLossPercent) : (hop?.revLossPercent != null ? Number(hop.revLossPercent) : null));

  if (!hasFwd && !hasRev && !singleReverseVal) {
    const fwdLost = showFwd && hop?.forward?.outcome === "unreachable";
    const revLost = showRev && hop?.reverse?.outcome === "unreachable";
    const direction = fwdLost && revLost ? "去/回 " : showFwd && showRev && fwdLost ? "去 " : showFwd && revLost ? "回 " : "";
    const line1 = fwdLost || revLost ? `${direction}不可达` : hop?.statusLabel || "待采样";
    const line2 = fwdLost || revLost ? "100% 丢包" : hop?.unavailableReason || "";
    return { line1, line2, fullLabel: [line1, line2].filter(Boolean).join(" · ") };
  }

  let line1 = "";
  if (metricDir === "reverse") {
    line1 = `${prefix}回 ${formatMsCompact(hop.latencyMS)}`;
  } else if (showFwd && showRev) {
    const fwdText = hasFwd ? `去 ${formatMsCompact(hop.latencyMS)}` : (hop.forward?.outcome === "unreachable" ? "去 ×" : "去 —");
    const revText = hasRev ? `回 ${formatMsCompact(hop.revLatencyMS)}` : (hop.reverse?.outcome === "unreachable" ? "回 ×" : "回 —");
    line1 = `${prefix}${fwdText} · ${revText}`;
  } else {
    line1 = `${prefix}去 ${formatMsCompact(hop.latencyMS)}`;
  }

  let line2 = "";
  if (
    showFwd && showRev
    && hop?.fwdLossPercent != null
    && hop?.revLossPercent != null
    && (Number(hop.fwdLossPercent) > 0 || Number(hop.revLossPercent) > 0)
    && Math.round(Number(hop.fwdLossPercent) * 10) !== Math.round(Number(hop.revLossPercent) * 10)
  ) {
    line2 = `去${fmtPct(hop.fwdLossPercent)}%/回${fmtPct(hop.revLossPercent)}%`;
  } else if (lossVal != null && lossVal > 0) {
    line2 = `丢包 ${fmtPct(lossVal)}%`;
  } else if (lossVal === 0) {
    line2 = "0% 丢包";
  } else {
    line2 = hop?.isExternal ? "公网出口" : (hop?.bidirectional ? "双程探测" : "单向探测");
  }

  return { line1, line2, fullLabel: `${line1} · ${line2}` };
}

const sanitizeSVGKey = (val) => String(val || "default").replace(/[^a-zA-Z0-9_-]/g, "_");

export const PROBE_HISTORY_RANGES = {
  "1h": ["1小时", "-30m"], "6h": ["6小时", "-3h"],
  "24h": ["24小时", "-12h"], "7d": ["7天", "-3.5d"],
};

export function probeHistoryRange(value) {
  return Object.hasOwn(PROBE_HISTORY_RANGES, value) ? value : "1h";
}

export function renderProbeHistory(state, { width, height = 88, range, onRange, onRetry, metricDir = "both", gradKey, showSummary = false }) {
  const data = state?.data;
  const points = data?.points || [];
  const left = 4, right = width - 4, top = 6, base = height - 28, lossBase = height - 4;
  const showReverse = data?.bidirectional && metricDir !== "forward";
  const primary = metricDir === "reverse" && showReverse ? "reverse" : "forward";
  const secondary = primary === "forward" && showReverse ? "reverse" : null;
  const xFor = i => left + (right - left) * (i + 0.5) / Math.max(1, points.length);
  const lossFor = p => {
    const a = p[primary]?.loss_percent, b = secondary ? p[secondary]?.loss_percent : undefined;
    return a == null ? b : b == null ? a : Math.max(a, b);
  };
  const valueFor = d => d?.reached_count > 0 && Number.isFinite(d.avg_ms) ? d.avg_ms : null;
  const values = points.flatMap(p => [valueFor(p[primary]), secondary ? valueFor(p[secondary]) : null]).filter(Number.isFinite);
  const min = values.length ? Math.min(...values) : 0, max = values.length ? Math.max(...values) : 0;
  const margin = Math.max((max - min) * .25, max * .06, 1);
  const low = Math.max(0, min - margin), high = max + margin;
  const yFor = v => base - 3 - (v - low) / (high - low) * (base - top - 6);
  const svg = createSVGEl("svg", { class: "a-probe-history-svg a-dash-inspector-chart a-topo-history-svg", viewBox: `0 0 ${width} ${height}`, tabindex: -1, role: "group", "aria-label": "上轨延迟，下轨丢包" });
  const wash = `a-probe-history-${sanitizeSVGKey(gradKey)}`;
  appendChartWash(svg, wash);
  for (const [y, className] of [[(top + base) / 2, "a-dash-spark-baseline"], [base, "a-dash-osc-axis"], [lossBase, "a-dash-osc-axis"]]) {
    svg.append(createSVGEl("line", { x1: 0, x2: width, y1: y, y2: y, class: className }));
  }
  const label = (x, y, text) => createSVGEl("text", { x, y, class: "a-probe-history-scale" }, text);
  if (values.length) svg.append(label(1, 11, formatMsCompact(high)), label(1, base - 3, formatMsCompact(low)));
  svg.append(label(1, base + 10, "丢包"));

  let primaryLast = null, secondaryLast = null;
  for (const dir of [secondary, primary].filter(Boolean)) {
    let segment = [], last = null;
    const flush = () => {
      if (!segment.length) return;
      const [x, y] = segment[0];
      const lineClass = dir === primary ? "a-dash-spark-line" : "a-dash-spark-secondary";
      if (segment.length === 1) {
        svg.append(createSVGEl("path", { d: `M${x - 1} ${y}h2`, class: lineClass, "vector-effect": "non-scaling-stroke" }));
      } else {
        const d = monotonePath(segment, top, base);
        if (dir === primary) svg.append(createSVGEl("path", { d: `${d} L${segment.at(-1)[0]} ${base} L${x} ${base} Z`, fill: `url(#${wash})` }));
        svg.append(createSVGEl("path", { d, class: lineClass, "vector-effect": "non-scaling-stroke" }));
      }
      last = segment.at(-1);
      segment = [];
    };
    points.forEach((p, i) => {
      const v = valueFor(p[dir]);
      if (v == null) flush();
      else segment.push([xFor(i), yFor(v)]);
    });
    flush();
    if (dir === primary) primaryLast = last;
    else secondaryLast = last;
  }
  if (primaryLast) {
    svg.append(createSVGEl("circle", { cx: primaryLast[0], cy: primaryLast[1], r: 2.5, class: "a-host-throughput-dot" }));
  } else if (secondaryLast) {
    svg.append(createSVGEl("circle", { cx: secondaryLast[0], cy: secondaryLast[1], r: 2.5, class: "a-host-throughput-dot is-secondary" }));
  }
  const finiteNumber = v => typeof v === "number" && Number.isFinite(v);
  const formatPairLoss = (a, b) => {
    const hasA = finiteNumber(a), hasB = finiteNumber(b);
    if (!secondary) return { text: hasA ? formatLoss(a) : "—", worst: hasA ? a : null, title: "" };
    if (hasA && hasB) {
      const fa = formatLoss(a), fb = formatLoss(b);
      const worst = Math.max(a, b);
      return { text: fa === fb ? fa : `去${fa}/回${fb}`, worst, title: `去程 ${fa} · 回程 ${fb}` };
    }
    if (hasA) return { text: `去 ${formatLoss(a)}`, worst: a, title: `去程 ${formatLoss(a)}` };
    if (hasB) return { text: `回 ${formatLoss(b)}`, worst: b, title: `回程 ${formatLoss(b)}` };
    return { text: "—", worst: null, title: "" };
  };
  const step = (right - left) / Math.max(1, points.length);
  const appendLossBar = (x, widthPx, loss, index, dirClass = "", direction = "") => {
    if (!finiteNumber(loss) || loss <= 0) return;
    const h = Math.min(13, 2 + loss / 8);
    const attrs = {
      x, y: lossBase - h, width: widthPx, height: h, rx: 1,
      class: `a-probe-history-loss${dirClass}${loss >= 20 ? " is-bad" : ""}`,
      "data-loss-index": index,
    };
    if (direction) attrs["data-loss-direction"] = direction;
    svg.append(createSVGEl("rect", attrs));
  };
  const pairGap = step >= 6 ? 1 : 0.5;
  const pairHalfWidth = Math.max(1.2, Math.min(2.5, (Math.min(6, step * 0.72) - pairGap) / 2));
  const singleBarWidth = Math.min(4, step * 0.58);
  points.forEach((p, i) => {
    if (secondary) {
      appendLossBar(xFor(i) - pairHalfWidth - pairGap / 2, pairHalfWidth, p[primary]?.loss_percent, i, "", primary);
      appendLossBar(xFor(i) + pairGap / 2, pairHalfWidth, p[secondary]?.loss_percent, i, " is-secondary", secondary);
      return;
    }
    appendLossBar(xFor(i) - singleBarWidth / 2, singleBarWidth, lossFor(p), i);
  });
  svg.append(
    createSVGEl("line", { class: "a-probe-history-guide", y1: 2, y2: lossBase, hidden: true }),
    ...[primary, secondary].filter(Boolean).map((dir, i) => createSVGEl("circle", { r: 2.8, class: `a-probe-history-cursor a-host-throughput-dot${i ? " is-secondary" : ""}`, "data-direction": dir, hidden: true })),
  );

  const readout = node("span", { className: "a-probe-history-readout" });
  const details = (p, includeDate = range === "7d") => {
    const time = compactDate(p.bucket_start, { includeDate });
    const metric = dir => valueFor(p[dir]) == null ? "—" : formatMsCompact(p[dir].avg_ms);
    const pair = secondary ? `去${metric(primary)}/回${metric(secondary)}` : metric(primary);
    const lossText = formatPairLoss(p[primary]?.loss_percent, secondary ? p[secondary]?.loss_percent : null).text;
    return p.sample_count ? `${time} · ${pair} · ${lossText}` : `${time} · 无采样`;
  };
  for (let i = 0; i < points.length; i++) {
    svg.append(createSVGEl("rect", { class: "a-probe-history-hit", x: left + i * step, width: step, y: 0, height: lossBase,
      tabindex: (state.rove ?? points.length - 1) === i ? 0 : -1, role: "button", "data-index": i,
      "aria-label": details(points[i], true), "aria-pressed": state.pin === i ? "true" : "false" }));
  }
  const select = (chart, index) => {
    const p = points[index], x = xFor(index);
    const guide = chart.querySelector(".a-probe-history-guide");
    if (!guide) return;
    guide.toggleAttribute("hidden", !p);
    if (p) {
      guide.setAttribute("x1", x);
      guide.setAttribute("x2", x);
    }
    for (const dot of chart.querySelectorAll(".a-probe-history-cursor[data-direction]")) {
      const v = valueFor(p?.[dot.dataset.direction]);
      dot.toggleAttribute("hidden", v == null);
      if (v == null) continue;
      dot.setAttribute("cx", x);
      dot.setAttribute("cy", yFor(v));
    }
    for (const bar of chart.querySelectorAll("[data-loss-index]")) bar.classList.toggle("is-active", Number(bar.dataset.lossIndex) === index);
    for (const hit of chart.querySelectorAll("[data-index]")) {
      hit.setAttribute("aria-pressed", String(Number(hit.dataset.index) === state?.pin));
      hit.setAttribute("tabindex", (state?.rove ?? points.length - 1) === Number(hit.dataset.index) ? "0" : "-1");
    }
    const text = p ? details(p) : data?.summary.sample_count ? `${data.summary.sample_count} 次采样` : "";
    const caption = chart.parentElement?.querySelector(".a-probe-history-readout") || readout;
    caption.textContent = text;
    caption.title = p ? details(p, true) : text;
  };
  const hitIndex = event => Number(event.target.closest?.(".a-probe-history-hit")?.dataset.index);
  listen(svg, "mousedown", event => {
    if (event.button === 0) event.preventDefault();
  });
  listen(svg, "pointermove", event => {
    const index = hitIndex(event);
    if (Number.isInteger(index) && state.pin == null && event.pointerType !== "touch") {
      state.hover = index;
      select(event.currentTarget, index);
    }
  });
  listen(svg, "pointerleave", event => {
    if (!state) return;
    state.hover = null;
    select(event.currentTarget, state.pin ?? state.focus);
  });
  listen(svg, "focusin", event => {
    const index = hitIndex(event);
    if (!Number.isInteger(index)) return;
    state.rove = index;
    state.focus = index;
    select(event.currentTarget, state.pin ?? index);
  });
  listen(svg, "focusout", event => {
    if (!state || event.currentTarget.contains(event.relatedTarget)) return;
    state.focus = null;
    select(event.currentTarget, state.pin);
  });
  const togglePin = event => {
    const index = hitIndex(event);
    if (!Number.isInteger(index)) return;
    state.pin = state.pin === index ? null : index;
    select(event.currentTarget, index);
  };
  listen(svg, "click", togglePin);
  listen(svg, "keydown", event => {
    const index = hitIndex(event);
    if (!Number.isInteger(index)) return;
    const stepByKey = { ArrowLeft: -1, ArrowRight: 1 };
    if (event.key in stepByKey) {
      event.preventDefault();
      const next = Math.min(points.length - 1, Math.max(0, index + stepByKey[event.key]));
      state.rove = next;
      state.pin = null;
      event.currentTarget.querySelector(`[data-index="${next}"]`).focus({ preventScroll: true });
      select(event.currentTarget, next);
    } else if (event.key === "Enter" || event.key === " ") {
      event.preventDefault();
      togglePin(event);
    } else if (event.key === "Escape") {
      state.pin = null;
      select(event.currentTarget, index);
    }
  });
  select(svg, state?.pin ?? state?.hover ?? state?.focus);

  const dir = data?.summary?.[primary];
  const reverse = secondary ? data?.summary?.[secondary] : null;
  const formatPairMs = (a, b, combine) => {
    const hasA = finiteNumber(a), hasB = finiteNumber(b);
    if (!secondary) return { text: hasA ? formatMs(a) : "—", title: "" };
    if (hasA && hasB) {
      const title = `去程 ${formatMs(a)} · 回程 ${formatMs(b)}`;
      if (combine === "max") return { text: formatMs(Math.max(a, b)), title };
      const fa = formatMs(a), fb = formatMs(b);
      if (fa === fb) return { text: fa, title };
      const num = ms => ms.toFixed(ms >= 100 ? 0 : 1);
      return { text: `${num(a)}/${num(b)}ms`, title };
    }
    if (hasA) return { text: `去 ${formatMs(a)}`, title: `去程 ${formatMs(a)} · 回程无有效延迟` };
    if (hasB) return { text: `回 ${formatMs(b)}`, title: `去程无有效延迟 · 回程 ${formatMs(b)}` };
    return { text: "—", title: "" };
  };
  const avgFact = formatPairMs(dir?.avg_ms, reverse?.avg_ms, "pair");
  const peakFact = formatPairMs(dir?.max_ms, reverse?.max_ms, "max");
  const lossFact = formatPairLoss(dir?.loss_percent, reverse?.loss_percent);
  const fact = (desc, value, tone = "", title = "") => node("div", {},
    node("span", { className: "a-con-label" }, desc),
    node("strong", { className: tone, ...(title ? { title } : {}) }, value));
  const tabs = Object.entries(PROBE_HISTORY_RANGES).map(([value, [text]]) => button(text, () => onRange(value), {
    "aria-pressed": String(value === range), "data-refresh-key": value,
  }));
  return node("div", { className: "a-probe-history", "data-refresh-key": "probe-history" },
    showSummary ? node("div", { className: "a-dash-inspector-facts" },
      fact(`${range} 均延迟`, avgFact.text, "", avgFact.title),
      fact("峰值", peakFact.text, "", peakFact.title),
      fact("丢包率", lossFact.text, lossFact.worst >= 20 ? "a-dash-inspector-loss is-bad" : lossFact.worst > 0 ? "a-dash-inspector-loss is-warn" : "", lossFact.title)) : null,
    node("div", { className: "a-segments a-probe-history-tabs", role: "group", "aria-label": "历史时段" }, tabs),
    node("div", { className: "a-probe-history-plot" },
      node("div", { className: "a-probe-history-head" }, node("span", {}, "延迟 · 丢包趋势"), readout),
      svg,
      node("div", { className: "a-probe-history-ticks" }, node("span", {}, `-${range}`), node("span", {}, PROBE_HISTORY_RANGES[range][1]), node("span", {}, "现在")),
      node("div", { className: "a-probe-history-notice", role: "status", hidden: data?.summary.sample_count && !state?.error && !state?.busy },
        state?.error ? button("重试", onRetry, { className: "a-topo-mini-btn" })
          : state?.busy || !data ? "正在读取…" : "所选时段暂无采样")));
}

export function bridgeArchPath(x0, yA, yB, bow, railOffset = 0) {
  const sx = x0 + Math.max(0, railOffset);
  const apexX = sx + bow;
  const yMid = (yA + yB) / 2;
  const dir = yB >= yA ? 1 : -1;
  const c1 = Math.max(20, bow * 0.64);
  const c2 = Math.max(12, Math.abs(yB - yA) * 0.24);
  const lead = railOffset > 0 ? [`M ${x0.toFixed(1)} ${yA.toFixed(1)}`, `L ${sx.toFixed(1)} ${yA.toFixed(1)}`] : [`M ${sx.toFixed(1)} ${yA.toFixed(1)}`];
  const tail = railOffset > 0 ? [`L ${x0.toFixed(1)} ${yB.toFixed(1)}`] : [`L ${sx.toFixed(1)} ${yB.toFixed(1)}`];
  const d = [
    ...lead,
    `C ${(sx + c1).toFixed(1)} ${yA.toFixed(1)}, ${apexX.toFixed(1)} ${(yMid - dir * c2).toFixed(1)}, ${apexX.toFixed(1)} ${yMid.toFixed(1)}`,
    `C ${apexX.toFixed(1)} ${(yMid + dir * c2).toFixed(1)}, ${(sx + c1).toFixed(1)} ${yB.toFixed(1)}, ${sx.toFixed(1)} ${yB.toFixed(1)}`,
    ...(railOffset > 0 ? tail : []),
  ].join(" ");
  return { d, apexX, apexY: yMid };
}

export function bridgePointAt(x0, yA, yB, bow, t = 0.5, railOffset = 0) {
  const sx = x0 + Math.max(0, railOffset);
  const apexX = sx + bow;
  const yMid = (yA + yB) / 2;
  const dir = yB >= yA ? 1 : -1;
  const c1 = Math.max(20, bow * 0.64);
  const c2 = Math.max(12, Math.abs(yB - yA) * 0.24);
  const evalSeg = (p0x, p0y, p1x, p1y, p2x, p2y, p3x, p3y, u) => {
    const mu = 1 - u;
    return {
      x: mu * mu * mu * p0x + 3 * mu * mu * u * p1x + 3 * mu * u * u * p2x + u * u * u * p3x,
      y: mu * mu * mu * p0y + 3 * mu * mu * u * p1y + 3 * mu * u * u * p2y + u * u * u * p3y,
    };
  };
  if (t <= 0.5) {
    return evalSeg(sx, yA, sx + c1, yA, apexX, yMid - dir * c2, apexX, yMid, Math.max(0, t * 2));
  }
  return evalSeg(apexX, yMid, apexX, yMid + dir * c2, sx + c1, yB, sx, yB, Math.min(1, (t - 0.5) * 2));
}

export function quadPointAt(x1, y1, cx, cy, x2, y2, t) {
  const mt = 1 - t;
  return {
    x: mt * mt * x1 + 2 * mt * t * cx + t * t * x2,
    y: mt * mt * y1 + 2 * mt * t * cy + t * t * y2,
  };
}

export function rectsOverlap(a, b, padX = 4, padY = padX) {
  return a.x - padX < b.x + b.w + padX
    && a.x + a.w + padX > b.x - padX
    && a.y - padY < b.y + b.h + padY
    && a.y + a.h + padY > b.y - padY;
}

function pointsClose(p, q, eps = 0.5) {
  return Math.abs(p.x - q.x) <= eps && Math.abs(p.y - q.y) <= eps;
}

function cross2d(o, a, b) {
  return (a.x - o.x) * (b.y - o.y) - (a.y - o.y) * (b.x - o.x);
}

function onSegment2d(p, q, r) {
  return q.x <= Math.max(p.x, r.x) + 1e-6 && q.x >= Math.min(p.x, r.x) - 1e-6
    && q.y <= Math.max(p.y, r.y) + 1e-6 && q.y >= Math.min(p.y, r.y) - 1e-6;
}

export function segmentsIntersect(a1, a2, b1, b2) {
  if (!a1 || !a2 || !b1 || !b2) return false;
  if (pointsClose(a1, b1) || pointsClose(a1, b2) || pointsClose(a2, b1) || pointsClose(a2, b2)) {
    return false;
  }
  const d1 = cross2d(b1, b2, a1);
  const d2 = cross2d(b1, b2, a2);
  const d3 = cross2d(a1, a2, b1);
  const d4 = cross2d(a1, a2, b2);

  if (((d1 > 0 && d2 < 0) || (d1 < 0 && d2 > 0)) && ((d3 > 0 && d4 < 0) || (d3 < 0 && d4 > 0))) {
    return true;
  }
  if (Math.abs(d1) < 1e-6 && onSegment2d(b1, a1, b2)) return true;
  if (Math.abs(d2) < 1e-6 && onSegment2d(b1, a2, b2)) return true;
  if (Math.abs(d3) < 1e-6 && onSegment2d(a1, b1, a2)) return true;
  if (Math.abs(d4) < 1e-6 && onSegment2d(a1, b2, a2)) return true;
  return false;
}

function nearestAnchorFor(cx, cy, anchorList) {
  let best = anchorList[0];
  let bestD = Infinity;
  for (const a of anchorList) {
    const d = Math.hypot(cx - a.x, cy - a.y);
    if (d < bestD) {
      bestD = d;
      best = a;
    }
  }
  return { anchor: best, dist: bestD };
}

export function placeCollisionFreePill(targetX, targetY, w, h, occupied, bounds, anchors = null, opts = {}) {
  const padX = opts.padX ?? 3;
  const padY = opts.padY ?? 2.5;
  const reserveW = Math.max(w, opts.reserveW ?? w);
  const reserveH = Math.max(h, opts.reserveH ?? h);
  const minCX = bounds.minX + reserveW / 2;
  const maxCX = Math.max(minCX, bounds.maxX - reserveW / 2);
  const minCY = bounds.minY + reserveH / 2;
  const maxCY = Math.max(minCY, bounds.maxY - reserveH / 2);
  const clampPoint = (px, py) => ({
    cx: Math.max(minCX, Math.min(maxCX, px)),
    cy: Math.max(minCY, Math.min(maxCY, py)),
  });
  const anchorList = Array.isArray(anchors) && anchors.length ? anchors : [{ x: targetX, y: targetY }];
  const leaderPoints = Array.isArray(opts.leaderPoints) && opts.leaderPoints.length ? opts.leaderPoints : anchorList;
  const leaderSegments = Array.isArray(opts.leaderSegments) ? opts.leaderSegments : null;
  const singleLeaderOrigin = leaderSegments && leaderPoints.length === 1 ? leaderPoints[0] : null;
  const localDx = [0, 10, -10, 22, -22, 34, -34];
  const localDy = [0, -8, 8, -16, 16];

  const boxFits = (box) => !occupied.some((o) => rectsOverlap(box, o, padX, padY));
  const leaderClear = (cx, cy) => !singleLeaderOrigin
    || !leaderSegments.some((seg) => segmentsIntersect(singleLeaderOrigin, { x: cx, y: cy }, seg.a, seg.b));

  const finalize = (chosen, fallback) => {
    const picked = chosen || fallback;
    occupied.push(picked.box);
    const { anchor: nearA, dist } = nearestAnchorFor(picked.cx, picked.cy, leaderPoints);
    if (singleLeaderOrigin && Math.hypot(picked.cx - singleLeaderOrigin.x, picked.cy - singleLeaderOrigin.y) > 4) {
      leaderSegments.push({ a: singleLeaderOrigin, b: { x: picked.cx, y: picked.cy } });
    }
    return { cx: picked.cx, cy: picked.cy, anchorX: nearA.x, anchorY: nearA.y, anchorDist: dist, shifted: dist > 18 };
  };

  let fallback = null;
  let boxOnlyMatch = null;
  for (const anchor of anchorList) {
    for (const dy of localDy) {
      for (const dx of localDx) {
        const { cx, cy } = clampPoint(anchor.x + dx, anchor.y + dy);
        const box = { x: cx - reserveW / 2, y: cy - reserveH / 2, w: reserveW, h: reserveH };
        if (!fallback) fallback = { cx, cy, box };
        if (boxFits(box)) {
          if (!boxOnlyMatch) boxOnlyMatch = { cx, cy, box };
          if (leaderClear(cx, cy)) return finalize({ cx, cy, box }, fallback);
        }
      }
    }
  }

  const spanY = Math.max(240, Math.round(maxCY - minCY));
  const stepY = Math.max(10, Math.round(reserveH * 0.55));
  const stepX = Math.max(14, Math.round(reserveW * 0.22));
  let best = null;
  let bestScore = Infinity;

  for (let absDy = 0; absDy <= spanY; absDy += stepY) {
    const dySigns = absDy === 0 ? [0] : [-absDy, absDy];
    if (best && absDy * absDy >= bestScore) break;
    for (const dy of dySigns) {
      for (const base of anchorList) {
        const py = Math.max(minCY, Math.min(maxCY, base.y + dy));
        for (let px = minCX; px <= maxCX + 0.5; px += stepX) {
          const cx = Math.min(maxCX, px);
          const cy = py;
          const box = { x: cx - reserveW / 2, y: cy - reserveH / 2, w: reserveW, h: reserveH };
          if (!boxFits(box)) continue;
          const score = Math.pow((cx - base.x) * 0.62, 2) + Math.pow(cy - base.y, 2);
          if (!boxOnlyMatch) boxOnlyMatch = { cx, cy, box };
          if (leaderClear(cx, cy) && score < bestScore) {
            bestScore = score;
            best = { cx, cy, box };
          }
        }
      }
    }
  }

  if (!best) {
    for (let cy = minCY; cy <= maxCY + 0.5; cy += 10) {
      for (let cx = minCX; cx <= maxCX + 0.5; cx += 12) {
        const clampedX = Math.min(maxCX, cx);
        const clampedY = Math.min(maxCY, cy);
        const box = { x: clampedX - reserveW / 2, y: clampedY - reserveH / 2, w: reserveW, h: reserveH };
        if (!boxFits(box)) continue;
        if (!boxOnlyMatch) boxOnlyMatch = { cx: clampedX, cy: clampedY, box };
        if (!leaderClear(clampedX, clampedY)) continue;
        const { dist } = nearestAnchorFor(clampedX, clampedY, leaderPoints);
        if (dist < bestScore) {
          bestScore = dist;
          best = { cx: clampedX, cy: clampedY, box };
        }
      }
    }
  }

  return finalize(best || boxOnlyMatch, fallback);
}

export function createTopologyDefs(prefix = "a-topo") {
  const defs = createSVGEl("defs", { "data-refresh-key": `${prefix}-defs` });
  const addArrow = (id, color, size = 5.2) => {
    const marker = createSVGEl("marker", {
      id,
      "data-refresh-key": id,
      viewBox: "0 0 10 10",
      refX: "8.2",
      refY: "5",
      markerWidth: String(size),
      markerHeight: String(size),
      orient: "auto-start-reverse",
    });
    marker.append(createSVGEl("path", { d: "M 0 1.8 L 8.5 5 L 0 8.2 z", fill: color }));
    defs.append(marker);
  };

  const tones = [
    ["ok", OK_COLOR],
    ["warn", WARN_COLOR],
    ["bad", BAD_COLOR],
    ["idle", IDLE_FLOW_COLOR],
    ["running", RUNNING_COLOR],
  ];
  for (const [name, color] of tones) {
    addArrow(`${prefix}-arrow-${name}`, color, 5.2);
    addArrow(`${prefix}-arrow-sm-${name}`, color, 4.2);
  }

  return defs;
}

/** Pure network-monitoring entity key constructors. */
export const entityKey = Object.freeze({
  node: (id) => `node:${String(id || "")}`,
  external: (id) => {
    const s = String(id || "");
    return s.startsWith("ext:") ? s : `ext:${s}`;
  },
  probe: (id) => `probe:${String(id || "")}`,
  cluster: (memberIDs) => {
    const uniqueSorted = [...new Set((memberIDs || []).map((id) => String(id || "")).filter(Boolean))].sort();
    return `cluster:${uniqueSorted.join(",")}`;
  },
});

export function buildPeerProbeTags(model) {
  const map = new Map();
  for (const n of (model?.nodes || [])) map.set(n.id, new Set());
  for (const ext of (model?.externalTargets || [])) map.set(ext.id, new Set());
  for (const p of (model?.probeLinks || [])) {
    const tag = entityKey.probe(p.id);
    const parentTag = p.probeID && p.probeID !== p.id ? entityKey.probe(p.probeID) : "";
    const fromKey = entityKey.node(p.from);
    const toKey = p.isExternal ? entityKey.external(p.to) : entityKey.node(p.to);
    map.get(p.from)?.add(tag);
    if (parentTag) map.get(p.from)?.add(parentTag);
    map.get(p.from)?.add(toKey);
    map.get(p.to)?.add(tag);
    if (parentTag) map.get(p.to)?.add(parentTag);
    map.get(p.to)?.add(fromKey);
  }
  const out = new Map();
  map.forEach((set, k) => out.set(k, [...set]));
  return out;
}

export function buildTopologySelectionIndex(model, clusters = []) {
  const peerTags = buildPeerProbeTags(model);
  const nodeMap = new Map();
  const extMap = new Map();
  const probeMap = new Map();
  const chainMap = new Map();
  const clusterMap = new Map();

  for (const n of (model?.nodes || [])) {
    const nKey = entityKey.node(n.id);
    nodeMap.set(n.id, [nKey, ...(peerTags.get(n.id) || [])]);
  }
  for (const ext of (model?.externalTargets || [])) {
    const extKey = entityKey.external(ext.id);
    extMap.set(ext.id, [extKey, ...(peerTags.get(ext.id) || [])]);
  }
  for (const ch of (model?.probeChains || [])) {
    const cKey = entityKey.probe(ch.id);
    const set = new Set([cKey]);
    for (const h of (ch.hops || [])) set.add(entityKey.probe(h.id));
    for (const ep of (ch.endpoints || [])) {
      set.add(ep.kind === "ext" ? entityKey.external(ep.id) : entityKey.node(ep.id));
    }
    chainMap.set(ch.id, [...set]);
  }
  for (const p of (model?.probeLinks || [])) {
    const pKey = entityKey.probe(p.id);
    const parentKey = p.probeID && p.probeID !== p.id ? entityKey.probe(p.probeID) : "";
    const fromKey = entityKey.node(p.from);
    const toKey = p.isExternal ? entityKey.external(p.to) : entityKey.node(p.to);
    const set = new Set([pKey, ...(parentKey ? [parentKey] : []), fromKey, toKey]);
    probeMap.set(p.id, [...set]);
  }
  for (const cl of (clusters || [])) {
    if (!cl || (cl.members || []).length <= 1) continue;
    const cKey = cl.key || entityKey.cluster(cl.members.map((m) => m.node.id));
    const cPeers = new Set([cKey]);
    for (const m of cl.members) {
      const nKey = entityKey.node(m.node.id);
      cPeers.add(nKey);
      for (const tag of (nodeMap.get(m.node.id) || [])) cPeers.add(tag);
    }
    clusterMap.set(cKey, [...cPeers]);
  }

  return {
    nodePeers: (id) => nodeMap.get(id) || [entityKey.node(id)],
    extPeers: (id) => extMap.get(id) || [entityKey.external(id)],
    probePeers: (probe) => probeMap.get(probe.id) || chainMap.get(probe.id) || [
      entityKey.probe(probe.id),
      ...(probe.from ? [entityKey.node(probe.from)] : []),
      ...(probe.to ? [probe.isExternal ? entityKey.external(probe.to) : entityKey.node(probe.to)] : []),
    ],
    chainPeers: (chainID) => chainMap.get(chainID) || probeMap.get(chainID) || [entityKey.probe(chainID)],
    clusterPeers: (clusterKey) => clusterMap.get(clusterKey) || [clusterKey],
  };
}

export function matchesActiveSelection(peers, sel) {
  if (!sel) return null;
  if (peers.includes(sel)) return true;
  if (sel.startsWith("cluster:")) {
    const memberIDs = sel.slice("cluster:".length).split(",").filter(Boolean);
    if (memberIDs.some((id) => peers.includes(`node:${id}`))) return true;
  }
  return false;
}

export function reconcileSelectionKey(key, model, { clusters = null, allowCluster = true } = {}) {
  const s = String(key || "");
  if (!s || !model || !Array.isArray(model.nodes) || !model.nodes.length) return "";
  const nodeSet = new Set(model.nodes.map((n) => n.id));
  const extSet = new Set((model.externalTargets || []).map((e) => e.id));
  const probeSet = new Set([
    ...(model.probeLinks || []).map((p) => p.id),
    ...(model.probeChains || []).map((c) => c.id),
  ]);

  if (s.startsWith("node:")) return nodeSet.has(s.slice(5)) ? s : "";
  if (s.startsWith("ext:")) return extSet.has(s) ? s : "";
  if (s.startsWith("probe:")) return probeSet.has(s.slice(6)) ? s : "";
  if (s.startsWith("cluster:")) {
    const alive = s.slice(8).split(",").filter((id) => nodeSet.has(id));
    if (!alive.length) return "";
    if (!allowCluster || alive.length === 1) return entityKey.node(alive[0]);
    const targetClusters = clusters || clusterTopologyNodes(model.nodes);
    const aliveSet = new Set(alive);
    const hitClusters = targetClusters.filter((cl) => cl.members.some((m) => aliveSet.has(m.node.id)));
    if (hitClusters.length === 1) {
      const target = hitClusters[0];
      return target.members.length > 1 ? target.key : entityKey.node(target.members[0].node.id);
    }
    if (hitClusters.length > 1) return entityKey.node(alive[0]);
    return "";
  }
  return "";
}

const HUB_GEO_KEYWORDS = Object.freeze([
  { countries: ["CN"], keys: ["上海", "shanghai", "sha", "pvg"], lat: 31.23, lon: 121.47 },
  { countries: ["CN"], keys: ["北京", "beijing", "pek", "bjs"], lat: 39.90, lon: 116.40 },
  { countries: ["CN"], keys: ["广州", "guangzhou", "can"], lat: 23.13, lon: 113.26 },
  { countries: ["CN"], keys: ["深圳", "shenzhen", "szx"], lat: 22.54, lon: 114.06 },
  { countries: ["CN"], keys: ["杭州", "hangzhou", "hgh"], lat: 30.27, lon: 120.15 },
  { countries: ["CN"], keys: ["成都", "chengdu", "ctu"], lat: 30.57, lon: 104.07 },
  { countries: ["CN"], keys: ["重庆", "chongqing", "ckg"], lat: 29.56, lon: 106.55 },
  { countries: ["CN"], keys: ["武汉", "wuhan", "wuh"], lat: 30.59, lon: 114.31 },
  { countries: ["CN"], keys: ["南京", "nanjing", "nkg"], lat: 32.06, lon: 118.80 },
  { countries: ["CN"], keys: ["西安", "xian", "xi'an", "xiy"], lat: 34.34, lon: 108.94 },
  { countries: ["CN"], keys: ["厦门", "xiamen", "xmn"], lat: 24.48, lon: 118.09 },
  { countries: ["CN"], keys: ["青岛", "qingdao", "tao"], lat: 36.07, lon: 120.38 },
  { countries: ["CN"], keys: ["天津", "tianjin", "tsn"], lat: 39.13, lon: 117.20 },
  { countries: ["CN"], keys: ["苏州", "suzhou"], lat: 31.30, lon: 120.59 },
  { countries: ["CN"], keys: ["宁波", "ningbo"], lat: 29.87, lon: 121.54 },
  { countries: ["CN"], keys: ["郑州", "zhengzhou"], lat: 34.75, lon: 113.63 },
  { countries: ["CN"], keys: ["长沙", "changsha"], lat: 28.23, lon: 112.94 },
  { countries: ["CN"], keys: ["福州", "fuzhou"], lat: 26.07, lon: 119.30 },
  { countries: ["CN"], keys: ["泉州", "quanzhou"], lat: 24.87, lon: 118.68 },
  { countries: ["CN"], keys: ["合肥", "hefei"], lat: 31.82, lon: 117.23 },
  { countries: ["CN"], keys: ["济南", "jinan"], lat: 36.65, lon: 117.12 },
  { countries: ["CN"], keys: ["大连", "dalian"], lat: 38.91, lon: 121.61 },
  { countries: ["CN"], keys: ["沈阳", "shenyang"], lat: 41.81, lon: 123.43 },
  { countries: ["CN"], keys: ["哈尔滨", "harbin"], lat: 45.80, lon: 126.53 },
  { countries: ["CN"], keys: ["昆明", "kunming"], lat: 25.04, lon: 102.72 },
  { countries: ["CN"], keys: ["贵阳", "guiyang"], lat: 26.65, lon: 106.63 },
  { countries: ["CN"], keys: ["南宁", "nanning"], lat: 22.82, lon: 108.37 },
  { countries: ["CN"], keys: ["海口", "haikou"], lat: 20.04, lon: 110.20 },
  { countries: ["CN"], keys: ["兰州", "lanzhou"], lat: 36.06, lon: 103.83 },
  { countries: ["CN"], keys: ["乌鲁木齐", "urumqi", "urumchi"], lat: 43.83, lon: 87.62 },
  { countries: ["CN"], keys: ["石家庄", "shijiazhuang"], lat: 38.04, lon: 114.51 },
  { countries: ["CN"], keys: ["太原", "taiyuan"], lat: 37.87, lon: 112.55 },
  { countries: ["CN"], keys: ["南昌", "nanchang"], lat: 28.68, lon: 115.86 },
  { countries: ["CN"], keys: ["长春", "changchun"], lat: 43.82, lon: 125.32 },
  { countries: ["CN"], keys: ["佛山", "foshan"], lat: 23.02, lon: 113.12 },
  { countries: ["CN"], keys: ["东莞", "dongguan"], lat: 23.02, lon: 113.75 },
  { countries: ["CN"], keys: ["珠海", "zhuhai"], lat: 22.27, lon: 113.58 },
  { countries: ["CN"], keys: ["无锡", "wuxi"], lat: 31.49, lon: 120.31 },
  { countries: ["TW", "CN"], keys: ["新竹", "hsinchu"], lat: 24.81, lon: 120.97 },
  { countries: ["HK", "CN"], keys: ["香港", "hong kong", "hongkong", "hkg"], prefixes: ["hk-"], lat: 22.32, lon: 114.17 },
  { countries: ["MO", "CN"], keys: ["澳门", "澳門", "macau", "macao", "mfm"], prefixes: ["mo-"], lat: 22.20, lon: 113.54 },
  { countries: ["TW", "CN"], keys: ["台北", "臺北", "taipei", "tpe"], prefixes: ["tw-"], lat: 25.03, lon: 121.57 },
  { countries: ["TW", "CN"], keys: ["高雄", "kaohsiung", "khh"], lat: 22.63, lon: 120.30 },
  { countries: ["TW", "CN"], keys: ["台中", "臺中", "taichung"], lat: 24.15, lon: 120.67 },
  { countries: ["JP"], keys: ["东京", "東京", "tokyo", "nrt", "hnd", "tyo"], prefixes: ["jp-"], lat: 35.68, lon: 139.69 },
  { countries: ["JP"], keys: ["大阪", "osaka", "kix", "itm"], lat: 34.69, lon: 135.50 },
  { countries: ["JP"], keys: ["福冈", "fukuoka", "fuk"], lat: 33.59, lon: 130.40 },
  { countries: ["JP"], keys: ["札幌", "sapporo", "cts"], lat: 43.06, lon: 141.35 },
  { countries: ["JP"], keys: ["名古屋", "nagoya", "ngo"], lat: 35.18, lon: 136.91 },
  { countries: ["JP"], keys: ["横滨", "横濱", "yokohama"], lat: 35.44, lon: 139.64 },
  { countries: ["KR"], keys: ["首尔", "仁川", "seoul", "incheon", "icn", "sel"], prefixes: ["kr-"], lat: 37.57, lon: 126.98 },
  { countries: ["KR"], keys: ["釜山", "busan", "pus"], lat: 35.18, lon: 129.08 },
  { countries: ["KR"], keys: ["春川", "chuncheon"], lat: 37.88, lon: 127.73 },
  { countries: ["SG"], keys: ["新加坡", "狮城", "singapore", "sin"], prefixes: ["sg-"], lat: 1.35, lon: 103.82 },
  { countries: ["MY"], keys: ["吉隆坡", "kuala lumpur", "kul"], prefixes: ["my-"], lat: 3.14, lon: 101.69 },
  { countries: ["MY"], keys: ["柔佛", "新山", "johor"], lat: 1.49, lon: 103.74 },
  { countries: ["TH"], keys: ["曼谷", "bangkok", "bkk"], prefixes: ["th-"], lat: 13.76, lon: 100.50 },
  { countries: ["VN"], keys: ["胡志明", "ho chi minh", "sgn"], prefixes: ["vn-"], lat: 10.82, lon: 106.63 },
  { countries: ["VN"], keys: ["河内", "hanoi", "han"], lat: 21.03, lon: 105.85 },
  { countries: ["ID"], keys: ["雅加达", "jakarta", "cgk"], prefixes: ["id-"], lat: -6.21, lon: 106.85 },
  { countries: ["PH"], keys: ["马尼拉", "manila", "mnl"], prefixes: ["ph-"], lat: 14.60, lon: 120.98 },
  { countries: ["IN"], keys: ["孟买", "mumbai", "bom"], prefixes: ["in-"], lat: 19.08, lon: 72.88 },
  { countries: ["IN"], keys: ["新德里", "delhi", "del"], lat: 28.61, lon: 77.21 },
  { countries: ["IN"], keys: ["班加罗尔", "bangalore", "bengaluru", "blr"], lat: 12.97, lon: 77.59 },
  { countries: ["IN"], keys: ["钦奈", "chennai", "maa"], lat: 13.08, lon: 80.27 },
  { countries: ["AE"], keys: ["迪拜", "dubai", "dxb"], prefixes: ["ae-"], lat: 25.20, lon: 55.27 },
  { countries: ["AE"], keys: ["阿布扎比", "abu dhabi", "auh"], lat: 24.45, lon: 54.38 },
  { countries: ["QA"], keys: ["多哈", "doha", "doh"], prefixes: ["qa-"], lat: 25.29, lon: 51.53 },
  { countries: ["SA"], keys: ["利雅得", "riyadh", "ruh"], prefixes: ["sa-"], lat: 24.71, lon: 46.68 },
  { countries: ["IL"], keys: ["特拉维夫", "tel aviv", "tlv"], prefixes: ["il-"], lat: 32.09, lon: 34.78 },
  { countries: ["TR"], keys: ["伊斯坦布尔", "istanbul", "ist"], prefixes: ["tr-"], lat: 41.01, lon: 28.98 },
  { countries: ["AU"], keys: ["悉尼", "sydney", "syd"], prefixes: ["au-"], lat: -33.87, lon: 151.21 },
  { countries: ["AU"], keys: ["墨尔本", "melbourne", "mel"], lat: -37.81, lon: 144.96 },
  { countries: ["AU"], keys: ["布里斯班", "brisbane", "bne"], lat: -27.47, lon: 153.03 },
  { countries: ["AU"], keys: ["珀斯", "perth", "per"], lat: -31.95, lon: 115.86 },
  { countries: ["NZ"], keys: ["奥克兰", "auckland", "akl"], prefixes: ["nz-"], lat: -36.85, lon: 174.76 },
  { countries: ["DE"], keys: ["法兰克福", "frankfurt", "fra"], prefixes: ["de-"], lat: 50.11, lon: 8.68 },
  { countries: ["DE"], keys: ["慕尼黑", "munich", "muc"], lat: 48.14, lon: 11.58 },
  { countries: ["DE"], keys: ["柏林", "berlin", "ber"], lat: 52.52, lon: 13.40 },
  { countries: ["DE"], keys: ["纽伦堡", "nuremberg", "nue", "falkenstein", "fsn"], lat: 49.45, lon: 11.08 },
  { countries: ["DE"], keys: ["杜塞尔多夫", "dusseldorf", "dus"], lat: 51.23, lon: 6.78 },
  { countries: ["DE"], keys: ["汉堡", "hamburg", "ham"], lat: 53.55, lon: 9.99 },
  { countries: ["GB", "UK"], keys: ["伦敦", "london", "lhr", "lon"], prefixes: ["uk-", "gb-"], lat: 51.51, lon: -0.13 },
  { countries: ["GB", "UK"], keys: ["曼彻斯特", "manchester", "man"], lat: 53.48, lon: -2.24 },
  { countries: ["NL"], keys: ["阿姆斯特丹", "amsterdam", "ams"], prefixes: ["nl-"], lat: 52.37, lon: 4.90 },
  { countries: ["FR"], keys: ["巴黎", "paris", "cdg", "par"], prefixes: ["fr-"], lat: 48.86, lon: 2.35 },
  { countries: ["FR"], keys: ["马赛", "marseille", "mrs"], lat: 43.30, lon: 5.37 },
  { countries: ["FR"], keys: ["斯特拉斯堡", "strasbourg"], lat: 48.57, lon: 7.75 },
  { countries: ["FR"], keys: ["鲁贝", "roubaix"], lat: 50.69, lon: 3.18 },
  { countries: ["FR"], keys: ["格拉沃利讷", "gravelines"], lat: 50.99, lon: 2.13 },
  { countries: ["GB", "UK"], keys: ["考文垂", "coventry"], lat: 52.41, lon: -1.51 },
  { countries: ["GB", "UK"], keys: ["爱丁堡", "edinburgh", "edi"], lat: 55.95, lon: -3.19 },
  { countries: ["IE"], keys: ["都柏林", "dublin", "dub"], prefixes: ["ie-"], lat: 53.35, lon: -6.26 },
  { countries: ["CH"], keys: ["苏黎世", "zurich", "zrh"], prefixes: ["ch-"], lat: 47.37, lon: 8.54 },
  { countries: ["CH"], keys: ["日内瓦", "geneva", "gva"], lat: 46.20, lon: 6.14 },
  { countries: ["AT"], keys: ["维也纳", "vienna", "vie"], prefixes: ["at-"], lat: 48.21, lon: 16.37 },
  { countries: ["BE"], keys: ["布鲁塞尔", "brussels", "bru"], prefixes: ["be-"], lat: 50.85, lon: 4.35 },
  { countries: ["LU"], keys: ["卢森堡", "luxembourg", "lux"], prefixes: ["lu-"], lat: 49.61, lon: 6.13 },
  { countries: ["SE"], keys: ["斯德哥尔摩", "stockholm", "arn"], prefixes: ["se-"], lat: 59.33, lon: 18.07 },
  { countries: ["FI"], keys: ["赫尔辛基", "helsinki", "hel"], prefixes: ["fi-"], lat: 60.17, lon: 24.94 },
  { countries: ["NO"], keys: ["奥斯陆", "oslo", "osl"], prefixes: ["no-"], lat: 59.91, lon: 10.75 },
  { countries: ["DK"], keys: ["哥本哈根", "copenhagen", "cph"], prefixes: ["dk-"], lat: 55.68, lon: 12.57 },
  { countries: ["PL"], keys: ["华沙", "warsaw", "waw"], prefixes: ["pl-"], lat: 52.23, lon: 21.01 },
  { countries: ["CZ"], keys: ["布拉格", "prague", "prg"], prefixes: ["cz-"], lat: 50.08, lon: 14.44 },
  { countries: ["ES"], keys: ["马德里", "madrid", "mad"], prefixes: ["es-"], lat: 40.42, lon: -3.70 },
  { countries: ["ES"], keys: ["巴塞罗那", "barcelona", "bcn"], lat: 41.39, lon: 2.17 },
  { countries: ["PT"], keys: ["里斯本", "lisbon", "lis"], prefixes: ["pt-"], lat: 38.72, lon: -9.14 },
  { countries: ["IT"], keys: ["米兰", "milan", "mxp"], prefixes: ["it-"], lat: 45.46, lon: 9.19 },
  { countries: ["IT"], keys: ["罗马", "rome", "fco"], lat: 41.90, lon: 12.50 },
  { countries: ["GR"], keys: ["雅典", "athens", "ath"], prefixes: ["gr-"], lat: 37.98, lon: 23.73 },
  { countries: ["HU"], keys: ["布达佩斯", "budapest", "bud"], lat: 47.50, lon: 19.04 },
  { countries: ["BG"], keys: ["索非亚", "索菲亚", "sofia", "sof"], lat: 42.70, lon: 23.32 },
  { countries: ["EE"], keys: ["塔林", "tallinn", "tll"], lat: 59.44, lon: 24.75 },
  { countries: ["LV"], keys: ["里加", "riga", "rix"], lat: 56.95, lon: 24.11 },
  { countries: ["LT"], keys: ["维尔纽斯", "vilnius", "vno"], lat: 54.69, lon: 25.28 },
  { countries: ["IS"], keys: ["雷克雅未克", "reykjavik", "kef"], lat: 64.15, lon: -21.94 },
  { countries: ["CY"], keys: ["利马索尔", "limassol"], lat: 34.71, lon: 33.02 },
  { countries: ["RO"], keys: ["布加勒斯特", "bucharest", "otp"], prefixes: ["ro-"], lat: 44.43, lon: 26.10 },
  { countries: ["UA"], keys: ["基辅", "kyiv", "kiev", "kbp"], prefixes: ["ua-"], lat: 50.45, lon: 30.52 },
  { countries: ["RU"], keys: ["莫斯科", "moscow", "mow", "svo"], prefixes: ["ru-"], lat: 55.76, lon: 37.62 },
  { countries: ["RU"], keys: ["圣彼得堡", "st petersburg", "led"], lat: 59.93, lon: 30.36 },
  { countries: ["RU"], keys: ["海参崴", "伯力", "vladivostok", "vvo"], lat: 43.12, lon: 131.89 },
  { countries: ["US"], state: "CA", keys: ["圣何塞", "san jose", "sjc", "硅谷", "silicon valley"], prefixes: ["us-10"], lat: 37.34, lon: -121.89 },
  { countries: ["US"], state: "CA", keys: ["旧金山", "san francisco", "sfo"], lat: 37.77, lon: -122.42 },
  { countries: ["US"], state: "CA", keys: ["洛杉矶", "los angeles", "lax"], prefixes: ["us-04"], lat: 34.05, lon: -118.24 },
  { countries: ["US"], state: "WA", keys: ["西雅图", "seattle", "sea"], lat: 47.61, lon: -122.33 },
  { countries: ["US"], state: "OR", keys: ["波特兰", "portland", "pdx", "俄勒冈", "oregon"], lat: 45.52, lon: -122.68 },
  // Approximate city reference point; not a provider-reported position.
  { countries: ["US"], state: "ME", structuredOnly: true, keys: ["波特兰（缅因州）", "portland"], lat: 43.66, lon: -70.25 },
  { countries: ["US"], state: "AZ", keys: ["凤凰城", "phoenix", "phx"], lat: 33.45, lon: -112.07 },
  { countries: ["US"], state: "NV", keys: ["拉斯维加斯", "las vegas", "las"], lat: 36.17, lon: -115.14 },
  { countries: ["US"], state: "CO", keys: ["丹佛", "denver", "den"], lat: 39.74, lon: -104.99 },
  { countries: ["US"], state: "UT", keys: ["盐湖城", "salt lake", "slc"], lat: 40.76, lon: -111.89 },
  { countries: ["US"], state: "TX", keys: ["达拉斯", "dallas", "dfw"], lat: 32.78, lon: -96.80 },
  { countries: ["US"], state: "TX", keys: ["休斯顿", "houston", "iah"], lat: 29.76, lon: -95.37 },
  { countries: ["US"], state: "NC", keys: ["夏洛特", "charlotte", "clt"], lat: 35.23, lon: -80.84 },
  { countries: ["US"], state: "TX", keys: ["奥斯汀", "austin", "aus"], lat: 30.27, lon: -97.74 },
  { countries: ["US"], state: "TX", keys: ["圣安东尼奥", "san antonio", "sat"], lat: 29.42, lon: -98.49 },
  { countries: ["US"], state: "CA", keys: ["圣迭戈", "san diego"], countryOnlyKeys: ["圣地亚哥"], lat: 32.72, lon: -117.16 },
  { countries: ["US"], state: "CA", keys: ["弗里蒙特", "fremont"], lat: 37.55, lon: -121.99 },
  { countries: ["US"], state: "CA", keys: ["萨克拉门托", "sacramento", "smf"], lat: 38.58, lon: -121.49 },
  { countries: ["US"], state: "MO", keys: ["堪萨斯城", "kansas city", "mci"], lat: 39.10, lon: -94.58 },
  { countries: ["US"], state: "MO", keys: ["圣路易斯", "st louis", "st. louis", "stl"], lat: 38.63, lon: -90.20 },
  { countries: ["US"], state: "FL", keys: ["奥兰多", "orlando", "mco"], lat: 28.54, lon: -81.38 },
  { countries: ["US"], state: "FL", keys: ["坦帕", "tampa", "tpa"], lat: 27.95, lon: -82.46 },
  { countries: ["US"], state: "NC", keys: ["罗利", "raleigh", "rdu"], lat: 35.78, lon: -78.64 },
  { countries: ["US"], state: "FL", keys: ["杰克逊维尔", "jacksonville", "jax"], lat: 30.33, lon: -81.66 },
  { countries: ["US"], state: "PA", keys: ["费城", "philadelphia", "phl"], lat: 39.95, lon: -75.17 },
  { countries: ["US"], state: "NY", keys: ["水牛城", "布法罗", "buffalo", "buf"], lat: 42.89, lon: -78.88 },
  { countries: ["US"], state: "MI", keys: ["底特律", "detroit", "dtw"], lat: 42.33, lon: -83.05 },
  { countries: ["US"], state: "MN", keys: ["明尼阿波利斯", "minneapolis", "msp"], lat: 44.98, lon: -93.27 },
  { countries: ["US"], state: "OH", keys: ["哥伦布", "columbus", "cmh"], lat: 39.96, lon: -83.00 },
  { countries: ["US"], state: "PA", keys: ["匹兹堡", "pittsburgh", "pit"], lat: 40.44, lon: -79.99 },
  { countries: ["US"], state: "NJ", keys: ["纽瓦克", "newark"], lat: 40.74, lon: -74.17 },
  { countries: ["US"], state: "NJ", keys: ["皮斯卡塔韦", "piscataway"], lat: 40.55, lon: -74.46 },
  { countries: ["US"], state: "NJ", keys: ["锡考克斯", "secaucus"], lat: 40.79, lon: -74.06 },
  { countries: ["US"], state: "UT", keys: ["奥格登", "ogden"], lat: 41.22, lon: -111.97 },
  { countries: ["US"], state: "TN", keys: ["纳什维尔", "nashville", "bna"], lat: 36.16, lon: -86.78 },
  { countries: ["US"], state: "IN", keys: ["印第安纳波利斯", "indianapolis", "ind"], lat: 39.77, lon: -86.16 },
  { countries: ["US"], state: "IL", keys: ["芝加哥", "chicago", "ord"], lat: 41.88, lon: -87.63 },
  { countries: ["US"], state: "GA", keys: ["亚特兰大", "atlanta", "atl"], lat: 33.75, lon: -84.39 },
  { countries: ["US"], state: "NY", keys: ["纽约", "new york", "nyc", "jfk", "ewr", "新泽西", "new jersey"], lat: 40.71, lon: -74.01 },
  { countries: ["US"], state: "VA", keys: ["阿什本", "ashburn", "iad", "弗吉尼亚", "virginia", "华盛顿"], lat: 39.04, lon: -77.49 },
  { countries: ["US"], state: "MA", keys: ["波士顿", "boston", "bos"], lat: 42.36, lon: -71.06 },
  { countries: ["US"], state: "FL", keys: ["迈阿密", "miami", "mia"], lat: 25.76, lon: -80.19 },
  { countries: ["US"], state: "HI", keys: ["夏威夷", "檀香山", "honolulu", "hnl"], lat: 21.31, lon: -157.86 },
  { countries: ["CA"], keys: ["多伦多", "toronto", "yyz"], prefixes: ["ca-"], lat: 43.65, lon: -79.38 },
  { countries: ["CA"], keys: ["温哥华", "vancouver", "yvr"], lat: 49.28, lon: -123.12 },
  { countries: ["CA"], keys: ["蒙特利尔", "montreal", "yul"], lat: 45.50, lon: -73.57 },
  { countries: ["CA"], keys: ["卡尔加里", "calgary", "yyc"], lat: 51.05, lon: -114.07 },
  { countries: ["CA"], keys: ["渥太华", "ottawa", "yow"], lat: 45.42, lon: -75.70 },
  { countries: ["CA"], keys: ["埃德蒙顿", "edmonton", "yeg"], lat: 53.54, lon: -113.49 },
  { countries: ["MX"], keys: ["墨西哥城", "mexico city", "mex"], prefixes: ["mx-"], lat: 19.43, lon: -99.13 },
  { countries: ["BR"], keys: ["圣保罗", "sao paulo", "são paulo", "gru"], prefixes: ["br-"], lat: -23.55, lon: -46.63 },
  { countries: ["BR"], keys: ["里约", "rio de janeiro", "gig"], lat: -22.91, lon: -43.17 },
  { countries: ["AR"], keys: ["布宜诺斯艾利斯", "buenos aires", "eze"], prefixes: ["ar-"], lat: -34.60, lon: -58.38 },
  { countries: ["CL"], keys: ["圣地亚哥", "santiago", "scl"], prefixes: ["cl-"], lat: -33.45, lon: -70.67 },
  { countries: ["CO"], keys: ["波哥大", "bogota", "bog"], prefixes: ["co-"], lat: 4.71, lon: -74.07 },
  { countries: ["PE"], keys: ["利马", "lima", "lim"], prefixes: ["pe-"], lat: -12.05, lon: -77.04 },
  { countries: ["ZA"], keys: ["约翰内斯堡", "约堡", "johannesburg", "jnb"], prefixes: ["za-"], lat: -26.20, lon: 28.05 },
  { countries: ["ZA"], keys: ["开普敦", "cape town", "cpt"], lat: -33.92, lon: 18.42 },
  { countries: ["EG"], keys: ["开罗", "cairo", "cai"], prefixes: ["eg-"], lat: 30.04, lon: 31.24 },
]);

const REGION_CENTROIDS = Object.freeze({
  CN: [31.23, 121.47], HK: [22.32, 114.17], MO: [22.20, 113.54], TW: [25.03, 121.57],
  JP: [35.68, 139.69], KR: [37.57, 126.98], SG: [1.35, 103.82], MY: [3.14, 101.69],
  TH: [13.76, 100.50], VN: [10.82, 106.63], ID: [-6.21, 106.85], PH: [14.60, 120.98],
  KH: [11.56, 104.92], LA: [17.97, 102.63], MM: [16.87, 96.20], MN: [47.92, 106.92],
  IN: [19.08, 72.88], PK: [24.86, 67.01], BD: [23.81, 90.41], LK: [6.93, 79.86], NP: [27.72, 85.32],
  KZ: [43.24, 76.89], UZ: [41.30, 69.24], AZ: [40.41, 49.87], GE: [41.72, 44.79], AM: [40.18, 44.51],
  AE: [25.20, 55.27], SA: [24.71, 46.68], QA: [25.29, 51.53], KW: [29.38, 47.98], BH: [26.23, 50.59],
  OM: [23.59, 58.38], IL: [32.09, 34.78], JO: [31.95, 35.93], TR: [41.01, 28.98], CY: [35.19, 33.38],
  RU: [55.76, 37.62], BY: [53.90, 27.57], UA: [50.45, 30.52], MD: [47.01, 28.86],
  GB: [51.51, -0.13], UK: [51.51, -0.13], IE: [53.35, -6.26], IS: [64.15, -21.94],
  DE: [50.11, 8.68], FR: [48.86, 2.35], NL: [52.37, 4.90], BE: [50.85, 4.35], LU: [49.61, 6.13],
  CH: [47.37, 8.54], AT: [48.21, 16.37], CZ: [50.08, 14.44], SK: [48.15, 17.11], HU: [47.50, 19.04],
  PL: [52.23, 21.01], LT: [54.69, 25.28], LV: [56.95, 24.11], EE: [59.44, 24.75],
  SE: [59.33, 18.07], FI: [60.17, 24.94], NO: [59.91, 10.75], DK: [55.68, 12.57],
  ES: [40.42, -3.70], PT: [38.72, -9.14], IT: [45.46, 9.19], GR: [37.98, 23.73],
  RO: [44.43, 26.10], BG: [42.70, 23.32], RS: [44.79, 20.45], HR: [45.81, 15.98], SI: [46.06, 14.51],
  AL: [41.33, 19.82], MT: [35.90, 14.51],
  US: [39.83, -98.58], CA: [43.65, -79.38], MX: [19.43, -99.13],
  PA: [8.98, -79.52], CR: [9.93, -84.09], PR: [18.47, -66.11], DO: [18.49, -69.93],
  BR: [-23.55, -46.63], AR: [-34.60, -58.38], CL: [-33.45, -70.67], CO: [4.71, -74.07],
  PE: [-12.05, -77.04], UY: [-34.90, -56.16], EC: [-0.18, -78.47], VE: [10.48, -66.90],
  AU: [-33.87, 151.21], NZ: [-36.85, 174.76],
  ZA: [-26.20, 28.05], EG: [30.04, 31.24], MA: [33.57, -7.59], TN: [36.81, 10.18],
  NG: [6.52, 3.38], KE: [-1.29, 36.82], GH: [5.60, -0.19], TZ: [-6.79, 39.21], MU: [-20.16, 57.50],
});

const GEO_REGEX_CACHE = new Map();
const escapeRegExp = (str) => str.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");

export function matchesGeoKeyword(haystack, kw) {
  const source = String(haystack || "");
  const needle = String(kw || "");
  if (!needle) return false;
  if (/[^\x00-\x7f]/.test(needle)) {
    return source.toLowerCase().includes(needle.toLowerCase());
  }
  let matchers = GEO_REGEX_CACHE.get(needle);
  if (!matchers) {
    const escaped = escapeRegExp(needle);
    if (needle.endsWith("-")) {
      matchers = [new RegExp(`(?:^|[^a-z0-9])${escaped}[a-z0-9]`, "i")];
    } else if (/^[a-z]+$/i.test(needle) && needle.length <= 3) {
      matchers = [new RegExp(`(?:^|[^a-z0-9])${escaped}(?:$|[0-9]+(?=$|[^a-z0-9])|[^a-z0-9])`, "i")];
    } else {
      const genericEnd = `(?:$|[^a-z0-9]|[0-9]+(?=$|[^a-z0-9]))`;
      matchers = [new RegExp(`(?:^|[^a-z])${escaped}${genericEnd}`, "i")];
      if (/^[a-z]{5,}$/i.test(needle)) {
        const lower = needle.toLowerCase();
        const camel = lower[0].toUpperCase() + lower.slice(1);
        const titleOrLower = [camel, lower].map(escapeRegExp).join("|");
        const taggedEnd = "(?:(?:[0-9]+[A-Z]?|[A-Z]{2})(?=$|[^a-zA-Z0-9])|(?=[A-Z][a-z]))";
        matchers.push(new RegExp(`(?:^|[^a-zA-Z])(?:${titleOrLower})${taggedEnd}`));
        matchers.push(new RegExp(`[a-z]${escapeRegExp(camel)}(?:${taggedEnd}|(?=$|[^a-zA-Z0-9]))`));
      }
    }
    GEO_REGEX_CACHE.set(needle, matchers);
  }
  return matchers.some(rx => rx.test(source));
}

const normCountryCode = (code) => {
  const c = String(code || "").trim().toUpperCase();
  return c === "UK" ? "GB" : c;
};

const GEO_US_STATES = Object.freeze({
  AZ: "arizona", CA: "california", CO: "colorado", FL: "florida", GA: "georgia",
  HI: "hawaii", IL: "illinois", IN: "indiana", MA: "massachusetts", ME: "maine",
  MI: "michigan", MN: "minnesota", MO: "missouri", NC: "north carolina", NJ: "new jersey",
  NV: "nevada", NY: "new york", OH: "ohio", OR: "oregon", PA: "pennsylvania",
  TN: "tennessee", TX: "texas", UT: "utah", VA: "virginia", WA: "washington",
});
const canonicalGeoName = value => String(value || "").normalize("NFD").replace(/\p{M}/gu, "")
  .toLowerCase().replace(/[.\s]+/g, " ").trim();
const usStateKey = value => {
  const text = canonicalGeoName(value).replace(/^us[-_\s]+/, "");
  if (/^[a-z]{2}$/.test(text)) return text.toUpperCase();
  return Object.keys(GEO_US_STATES).find(code => GEO_US_STATES[code] === text) || "";
};

// IANA zones describe a timekeeping region, not a GPS fix. Resolve only
// explicit representative cities and never use a zone to cross a known country.
const HUB_TIME_ZONES = new Map(Object.entries({
  "america/new_york": "nyc", "america/los_angeles": "lax",
  "america/chicago": "ord", "america/denver": "den", "america/phoenix": "phx",
  "america/vancouver": "yvr", "america/toronto": "yyz", "america/montreal": "yul",
  "america/sao_paulo": "gru", "america/mexico_city": "mex",
  "australia/perth": "per", "australia/sydney": "syd", "australia/melbourne": "mel", "australia/brisbane": "bne",
  "asia/vladivostok": "vvo", "europe/moscow": "svo", "europe/berlin": "ber",
  "europe/london": "lhr", "europe/paris": "cdg", "europe/amsterdam": "ams", "europe/rome": "fco",
  "asia/tokyo": "tyo", "asia/seoul": "sel", "asia/shanghai": "pvg", "asia/hong_kong": "hkg",
  "asia/taipei": "tpe", "asia/singapore": "sin", "asia/dubai": "dxb", "asia/kolkata": "bom",
  "asia/ho_chi_minh": "sgn", "asia/kuala_lumpur": "kul",
  "africa/johannesburg": "jnb", "pacific/auckland": "akl", "pacific/honolulu": "hnl",
}));

export function resolveNodeGeoPoint(node, fallbackIndex = 0) {
  const rawRC = String(node?.regionCode || node?.region_code || node?.region || "").trim().toUpperCase();
  const normRC = normCountryCode(rawRC);
  const haystack = `${node?.name || ""} ${node?.id || ""}`;
  const inCountry = hub => !normRC || hub.countries.some(c => normCountryCode(c) === normRC);
  const city = HUB_GEO_KEYWORDS.find(hub => !hub.structuredOnly && inCountry(hub)
    && (hub.keys.some(kw => matchesGeoKeyword(haystack, kw))
      || (normRC && hub.countryOnlyKeys?.some(kw => matchesGeoKeyword(haystack, kw)))));
  if (city) {
    const { lat, lon } = city;
    return { ...projectPacificGeo(lat, lon), lat, lon, matched: true, source: "city", label: city.keys[0], country: city.countries[0] };
  }

  const rawGeo = node?.geo || null;
  const geoCountry = normCountryCode(rawGeo?.country);
  const geoCountryMatches = !normRC || !geoCountry || geoCountry === normRC;
  const knownCountry = !rawRC || (normRC !== "ZZ" && Boolean(geoRegionDetails(normRC)));
  if (rawGeo && knownCountry && geoCountryMatches) {
    const latitude = rawGeo.lat ?? rawGeo.latitude;
    const longitude = rawGeo.lon ?? rawGeo.longitude;
    const hasCoords = typeof latitude === "number" && Number.isFinite(latitude)
      && latitude >= -90 && latitude <= 90
      && typeof longitude === "number" && Number.isFinite(longitude)
      && longitude >= -180 && longitude <= 180
      && !(Math.abs(latitude) < 1e-6 && Math.abs(longitude) < 1e-6);
    const geoCity = String(rawGeo.city || "").trim();
    const subdivision = String(rawGeo.subdivision || "").trim();
    // Structured city names must not match airport/state codes or substrings.
    const geoCityName = canonicalGeoName(geoCity);
    const sourceCountry = geoCountry || normRC;
    const sourceState = usStateKey(subdivision);
    const matchingHubs = geoCityName ? HUB_GEO_KEYWORDS.filter(hub => {
      if (sourceCountry && !hub.countries.some(code => normCountryCode(code) === sourceCountry)) return false;
      if (hub.state && subdivision && hub.state !== sourceState) return false;
      const englishName = hub.keys.find(key => /^[a-z][a-z .'-]{3,}$/i.test(canonicalGeoName(key)));
      return [hub.keys[0], englishName].some(name => name && canonicalGeoName(name) === geoCityName);
    }) : [];
    const geoCityHub = matchingHubs.length === 1 ? matchingHubs[0] : null;
    if (hasCoords && (geoCity || subdivision)) {
      const lat = latitude;
      const lon = longitude;
      const label = geoCityHub?.keys[0] || geoCity || subdivision;
      return { ...projectPacificGeo(lat, lon), lat, lon, matched: true, source: "geoip", label, country: normRC || geoCountry || geoCityHub?.countries[0] || "" };
    }
    if (geoCityHub) {
      const { lat, lon } = geoCityHub;
      return { ...projectPacificGeo(lat, lon), lat, lon, matched: true, source: "geoip", label: geoCityHub.keys[0], country: geoCityHub.countries[0] };
    }
  }

  const prefix = !normRC && HUB_GEO_KEYWORDS.find(hub => hub.prefixes?.some(kw => matchesGeoKeyword(haystack, kw)));
  if (prefix) {
    const { lat, lon } = prefix;
    return { ...projectPacificGeo(lat, lon), lat, lon, matched: true, source: "prefix", label: prefix.keys[0], country: prefix.countries[0] };
  }

  const zoneKey = HUB_TIME_ZONES.get(String(node?.timeZone || "").trim().toLowerCase());
  const zone = zoneKey && HUB_GEO_KEYWORDS.find(hub => inCountry(hub) && hub.keys.includes(zoneKey));
  if (zone) {
    const { lat, lon } = zone;
    return { ...projectPacificGeo(lat, lon), lat, lon, matched: true, source: "timezone", label: zone.keys[0], country: zone.countries[0] };
  }

  const centroid = REGION_CENTROIDS[normRC];
  if (centroid) {
    const [lat, lon] = centroid;
    return { ...projectPacificGeo(lat, lon), lat, lon, matched: true, source: "country", label: geoRegionDetails(rawRC)?.name || rawRC, country: normRC };
  }

  const region = rawRC ? geoRegionDetails(rawRC) : null;
  const idx = Math.max(0, Number(fallbackIndex) || 0);
  const cols = 6;
  const col = idx % cols;
  const row = Math.floor(idx / cols);
  const fallbackLon = 152 + col * 14;
  const fallbackLat = -14 - row * 11;
  const pt = projectPacificGeo(fallbackLat, fallbackLon);
  return {
    x: Math.max(PACIFIC_MAP_BOUNDS.padX + 40, Math.min(PACIFIC_MAP_BOUNDS.width - PACIFIC_MAP_BOUNDS.padX - 40, pt.x)),
    y: Math.max(120, Math.min(PACIFIC_MAP_BOUNDS.height - 46, pt.y)),
    lat: fallbackLat,
    lon: fallbackLon,
    matched: false,
    source: "fallback",
    label: region?.name || "待定位",
    country: normRC,
  };
}

export function formatMapCityLabel(name, node = null) {
  const raw = String(name || "").trim();
  if (!raw && !node) return "-";
  const baseName = raw || String(node?.name || node?.id || "");
  const parts = baseName.split(/\s*[·|]\s*/);
  if (parts.length > 1) return parts[0].trim();

  if (node) {
    const geo = resolveNodeGeoPoint(node, 0);
    if (geo.matched && geo.source === "geoip" && geo.label) {
      return geo.label;
    }
    if (geo.matched && geo.source !== "country" && /[\u4e00-\u9fff]/.test(geo.label)) {
      return geo.label;
    }
    const rc = String(node.regionCode || node.region_code || node.region || "").trim().toUpperCase();
    const region = rc ? geoRegionDetails(rc) : null;
    if (region?.name) return region.name;
  }
  return baseName;
}

export function extractCityClusterLabel(members) {
  if (!Array.isArray(members) || !members.length) return "同城节点";
  const primaryNode = members[0]?.node || members[0];
  const geo = members[0]?.geo || resolveNodeGeoPoint(primaryNode, 0);
  if (geo?.source === "geoip" && geo.label) {
    return geo.label;
  }
  if (geo?.source === "city" && /[\u4e00-\u9fff]/.test(geo.label || "")) {
    return geo.label;
  }
  const region = geoRegionDetails(primaryNode?.regionCode || primaryNode?.region_code || primaryNode?.region);
  const rawCity = formatMapCityLabel(primaryNode?.name, primaryNode);
  if (/[·|]/.test(String(primaryNode?.name || ""))) return rawCity;
  return region?.name || rawCity;
}

export function clusterTopologyNodes(nodes, { radiusPx = CO_LOCATED_RADIUS_PX, scaleX = 1, scaleY = 1, offsetX = 0, offsetY = 0, worldWrapSpan = 0, viewportWidth = PACIFIC_MAP_BOUNDS.width } = {}) {
  const wrapSpan = worldWrapSpan > 0 ? Number(worldWrapSpan) : 0;
  const wrapMod = (v) => (wrapSpan > 0 ? ((v % wrapSpan) + wrapSpan) % wrapSpan : v);
  const items = [];
  let unmatchedIdx = 0;
  for (const node of (nodes || [])) {
    const precheck = resolveNodeGeoPoint(node, 0);
    const geo = precheck.matched ? precheck : resolveNodeGeoPoint(node, unmatchedIdx++);
    const rawWx = geo.x * scaleX;
    const wx = wrapMod(rawWx);
    const wy = geo.y * scaleY;
    const geoIPCity = canonicalGeoName(node?.geo?.city);
    const geoIPSubdivision = geo.country === "US"
      ? usStateKey(node?.geo?.subdivision) || canonicalGeoName(node?.geo?.subdivision)
      : canonicalGeoName(node?.geo?.subdivision);
    const geoIPKey = geo.source === "geoip"
      ? (geoIPCity && geoIPSubdivision ? `geoip:${geo.country}:${geoIPSubdivision}:${geoIPCity}` : `geoip:${geo.country}:${geo.lat.toFixed(3)},${geo.lon.toFixed(3)}`)
      : "";
    const cityKey = geo.matched
      ? (geo.source === "country"
        ? `country:${geo.country}:${Math.round(geo.x)}:${Math.round(geo.y)}`
        : geoIPKey || `city:${geo.label}`)
      : `unmatched:${node.id}`;
    items.push({ node, geo, worldX: wx, worldY: wy, cityKey });
  }

  const n = items.length;
  const visited = new Array(n).fill(false);
  const components = [];
  const sameCityEdge = (a, b) => {
    if (!a.geo.matched || !b.geo.matched) return false;
    if (a.cityKey === b.cityKey) return true;
    const rawDx = Math.abs(a.worldX - b.worldX);
    const dx = wrapSpan > 0 ? Math.min(rawDx, Math.abs(wrapSpan - rawDx)) : rawDx;
    return Math.hypot(dx, a.worldY - b.worldY) < radiusPx;
  };

  for (let i = 0; i < n; i++) {
    if (visited[i]) continue;
    const queue = [i];
    visited[i] = true;
    const comp = [];
    while (queue.length) {
      const cur = queue.shift();
      comp.push(items[cur]);
      for (let j = 0; j < n; j++) {
        if (!visited[j] && sameCityEdge(items[cur], items[j])) {
          visited[j] = true;
          queue.push(j);
        }
      }
    }
    components.push(comp);
  }

  return components.map((comp) => {
    const members = [...comp].sort((a, b) => {
      const aOn = a.node.isOnline ? 0 : 1;
      const bOn = b.node.isOnline ? 0 : 1;
      if (aOn !== bOn) return aOn - bOn;
      return String(a.node.id).localeCompare(String(b.node.id));
    });
    const refWx = members[0].worldX;
    const unwrappedSumX = members.reduce((s, m) => {
      if (wrapSpan <= 0) return s + m.worldX;
      const d = ((((m.worldX - refWx) % wrapSpan) + wrapSpan * 1.5) % wrapSpan) - wrapSpan * 0.5;
      return s + refWx + d;
    }, 0);
    const avgWorldX = wrapMod(unwrappedSumX / members.length);
    const avgWorldY = members.reduce((s, m) => s + m.worldY, 0) / members.length;
    let sx = offsetX + avgWorldX;
    if (wrapSpan > 0) {
      const k = Math.round((viewportWidth * 0.5 - sx) / wrapSpan);
      sx += k * wrapSpan;
    }
    const sy = offsetY + avgWorldY;
    const key = members.length > 1
      ? entityKey.cluster(members.map((m) => m.node.id))
      : entityKey.node(members[0].node.id);
    const label = extractCityClusterLabel(members);
    return {
      key,
      isCluster: members.length > 1,
      primary: members[0],
      members,
      label,
      worldX: avgWorldX,
      worldY: avgWorldY,
      geoX: sx,
      geoY: sy,
      x: sx,
      y: sy,
    };
  });
}

export function findSameCityMembers(nodes, targetNodeID) {
  if (!targetNodeID || !Array.isArray(nodes) || !nodes.length) return [];
  const clusters = clusterTopologyNodes(nodes);
  const hit = clusters.find((cl) => cl.isCluster && cl.members.some((m) => m.node.id === targetNodeID));
  return hit ? hit.members.map((m) => m.node) : [];
}

/**
 * Computes deduplicated topological grid coordinates (`col`, `row`) for a monitoring
 * domain group or single-group chain using pure network-monitoring graph structure.
 */
export function planGroupTopologyGraph(group, { maxCols = 4, stacked = false } = {}) {
  const safeMaxCols = Math.max(2, Math.min(4, Number(maxCols) || 4));
  const vertexMap = new Map();
  const adj = new Map();
  const addVertex = (v) => {
    if (!vertexMap.has(v.key)) {
      vertexMap.set(v.key, v);
      adj.set(v.key, new Set());
    }
    return vertexMap.get(v.key);
  };

  for (const n of group?.nodes || []) {
    addVertex({
      key: entityKey.node(n.id),
      kind: "node",
      id: n.id,
      label: n.name || n.id,
      isOnline: Boolean(n.isOnline),
      node: n,
      ext: null,
    });
  }
  for (const e of group?.externalTargets || []) {
    const key = entityKey.external(e.id);
    addVertex({
      key,
      kind: "ext",
      id: e.id,
      label: e.name || e.address || e.id,
      isOnline: true,
      node: null,
      ext: e,
    });
  }

  const chains = group?.chains || [];
  const edges = [];
  const nodeHopStats = new Map();
  const bumpStats = (key, hop) => {
    const st = nodeHopStats.get(key) || { links: 0, bad: 0, latSum: 0, latCount: 0 };
    st.links += 1;
    if (hop.tone === "bad" || hop.tone === "warn") st.bad += 1;
    if (hop.latencyMS != null) {
      st.latSum += Number(hop.latencyMS);
      st.latCount += 1;
    }
    nodeHopStats.set(key, st);
  };

  for (const chain of chains) {
    for (const ep of chain.endpoints || []) {
      if (ep.kind === "ext") {
        addVertex({
          key: entityKey.external(ep.id),
          kind: "ext",
          id: ep.id,
          label: ep.name || ep.address || ep.id,
          isOnline: true,
          node: null,
          ext: { id: ep.id, name: ep.name || ep.address, address: ep.address || "", linkCount: 1 },
        });
      } else {
        addVertex({
          key: entityKey.node(ep.id),
          kind: "node",
          id: ep.id,
          label: ep.name || ep.id,
          isOnline: Boolean(ep.online),
          node: { id: ep.id, name: ep.name || ep.id, regionCode: ep.regionCode || "", isOnline: Boolean(ep.online), ip: ep.address || "", issue: ep.issue || "", shared: Boolean(ep.shared), role: ep.role || "" },
          ext: null,
        });
      }
    }
    for (const hop of chain.hops || []) {
      const u = entityKey.node(hop.from);
      const v = hop.isExternal ? entityKey.external(hop.to) : entityKey.node(hop.to);
      if (adj.has(u) && adj.has(v)) {
        adj.get(u).add(v);
        adj.get(v).add(u);
      }
      bumpStats(u, hop);
      bumpStats(v, hop);
      edges.push([u, v, hop]);
    }
  }

  const allVerts = [...vertexMap.values()];
  for (const v of allVerts) {
    const st = nodeHopStats.get(v.key) || { links: 0, bad: 0, latSum: 0, latCount: 0 };
    v.degree = adj.get(v.key)?.size || 0;
    v.degreeInGroup = st.links;
    v.badCount = st.bad;
    v.avgLatencyMS = st.latCount ? Math.round((st.latSum / st.latCount) * 10) / 10 : null;
  }

  const sortVertsDefault = (arr) => [...arr].sort((a, b) => (
    (b.degree - a.degree)
    || (b.degreeInGroup - a.degreeInGroup)
    || (Number(b.isOnline) - Number(a.isOnline))
    || String(a.label).localeCompare(String(b.label))
  ));

  const placements = new Map();
  if (!allVerts.length) {
    return { cols: 1, rows: 1, layout: "empty", vertices: [], placements, edgeCount: 0 };
  }

  let layout = "grid";
  let cols = 1;

  const hasMultiHop = chains.some((c) => c.isMultiHop || (c.endpoints?.length || 0) >= 3);
  const nodeVerts = allVerts.filter((v) => v.kind === "node");
  const extVerts = allVerts.filter((v) => v.kind === "ext");

  const sortColByBarycenter = (colKeys, refRowMap, fallbackAll) => {
    colKeys.sort((ka, kb) => {
      const avgOf = (k) => {
        const neighbors = [...(adj.get(k) || [])].filter((nb) => refRowMap.has(nb));
        if (!neighbors.length) return Number.MAX_SAFE_INTEGER;
        return neighbors.reduce((s, nb) => s + refRowMap.get(nb), 0) / neighbors.length;
      };
      const ba = avgOf(ka);
      const bb = avgOf(kb);
      if (ba !== bb) return ba - bb;
      return fallbackAll(vertexMap.get(ka), vertexMap.get(kb));
    });
  };

  if (stacked) {
    layout = "stack";
    cols = 1;
    const ordered = [];
    if (hasMultiHop || chains.length === 1) {
      const seen = new Set();
      for (const chain of chains) {
        for (const ep of chain.endpoints || []) {
          const k = ep.kind === "ext" ? entityKey.external(ep.id) : entityKey.node(ep.id);
          if (!seen.has(k) && vertexMap.has(k)) {
            seen.add(k);
            ordered.push(vertexMap.get(k));
          }
        }
      }
      for (const v of sortVertsDefault(allVerts)) {
        if (!seen.has(v.key)) ordered.push(v);
      }
    } else {
      ordered.push(...sortVertsDefault(nodeVerts), ...sortVertsDefault(extVerts));
    }
    ordered.forEach((v, idx) => placements.set(v.key, { col: 0, row: idx }));
  } else if (edges.length === 0) {
    layout = "grid";
    cols = Math.min(safeMaxCols, Math.max(1, Math.ceil(Math.sqrt(allVerts.length))));
    sortVertsDefault(allVerts).forEach((v, i) => {
      placements.set(v.key, { col: i % cols, row: Math.floor(i / cols) });
    });
  } else if (extVerts.length > 0 && !hasMultiHop && edges.every(([, vKey]) => vertexMap.get(vKey)?.kind === "ext" || vKey.startsWith("ext:"))) {
    layout = "bipartite";
    cols = 2;
    const left = sortVertsDefault(nodeVerts);
    const leftRows = new Map(left.map((v, idx) => [v.key, idx]));
    const rightKeys = extVerts.map((v) => v.key);
    sortColByBarycenter(rightKeys, leftRows, (a, b) => (b.degreeInGroup - a.degreeInGroup) || a.label.localeCompare(b.label));
    left.forEach((v, r) => placements.set(v.key, { col: 0, row: r }));
    rightKeys.forEach((k, r) => placements.set(k, { col: 1, row: r }));
  } else if (hasMultiHop || chains.length === 1) {
    layout = "chain";
    const rank = new Map();
    const visitOrder = [];
    const seen = new Set();
    for (const chain of chains) {
      const eps = chain.endpoints || [];
      eps.forEach((ep, idx) => {
        const k = ep.kind === "ext" ? entityKey.external(ep.id) : entityKey.node(ep.id);
        if (!vertexMap.has(k)) return;
        const prev = rank.has(k) ? rank.get(k) : -1;
        if (idx > prev) rank.set(k, idx);
        if (!seen.has(k)) {
          seen.add(k);
          visitOrder.push(k);
        }
      });
    }
    for (const v of sortVertsDefault(allVerts)) {
      if (!seen.has(v.key)) {
        rank.set(v.key, 0);
        visitOrder.push(v.key);
      }
    }
    const maxRank = Math.max(0, ...visitOrder.map((k) => rank.get(k) || 0));
    cols = Math.max(2, Math.min(safeMaxCols, maxRank + 1));

    const occupied = new Set();
    const rankBucketCount = new Map();
    for (const k of visitOrder) {
      const r = rank.get(k) || 0;
      const band = Math.floor(r / cols);
      const stepInBand = r % cols;
      const col = band % 2 === 1 ? (cols - 1 - stepInBand) : stepInBand;
      let row = band + (rankBucketCount.get(`${band}:${col}`) || 0);
      while (occupied.has(`${col}:${row}`)) row += 1;
      occupied.add(`${col}:${row}`);
      rankBucketCount.set(`${band}:${col}`, (rankBucketCount.get(`${band}:${col}`) || 0) + 1);
      placements.set(k, { col, row });
    }
  } else if (allVerts.length <= 5) {
    layout = "maxcut-2col";
    cols = 2;
    const sorted = sortVertsDefault(allVerts);
    const side = new Map();
    let count0 = 0;
    let count1 = 0;
    for (const v of sorted) {
      if (v.kind === "ext") {
        side.set(v.key, 1);
        count1 += 1;
        continue;
      }
      const nbs = [...(adj.get(v.key) || [])];
      const links0 = nbs.filter((nb) => side.get(nb) === 0).length;
      const links1 = nbs.filter((nb) => side.get(nb) === 1).length;
      const target = links0 !== links1 ? (links0 < links1 ? 0 : 1) : (count0 <= count1 ? 0 : 1);
      side.set(v.key, target);
      if (target === 0) count0 += 1;
      else count1 += 1;
    }
    const limit = Math.ceil(sorted.length / 2);
    while (count0 > limit) {
      const move = sorted.find((v) => side.get(v.key) === 0);
      if (!move) break;
      side.set(move.key, 1);
      count0 -= 1;
      count1 += 1;
    }
    while (count1 > limit) {
      const move = sorted.find((v) => side.get(v.key) === 1 && v.kind !== "ext");
      if (!move) break;
      side.set(move.key, 0);
      count1 -= 1;
      count0 += 1;
    }

    const leftKeys = sorted.filter((v) => side.get(v.key) === 0).map((v) => v.key);
    const rightKeys = sorted.filter((v) => side.get(v.key) === 1).map((v) => v.key);
    const leftMap = new Map(leftKeys.map((k, idx) => [k, idx]));
    sortColByBarycenter(rightKeys, leftMap, (a, b) => (b.degree - a.degree) || a.label.localeCompare(b.label));
    const rightMap = new Map(rightKeys.map((k, idx) => [k, idx]));
    sortColByBarycenter(leftKeys, rightMap, (a, b) => (b.degree - a.degree) || a.label.localeCompare(b.label));

    leftKeys.forEach((k, r) => placements.set(k, { col: 0, row: r }));
    rightKeys.forEach((k, r) => placements.set(k, { col: 1, row: r }));
  } else {
    layout = "hub-center-3col";
    cols = Math.min(safeMaxCols, 3);
    const sorted = sortVertsDefault(allVerts);
    const hubCount = Math.max(1, Math.min(2, Math.round(sorted.length / 4)));
    const hubs = sorted.filter((v) => v.kind !== "ext").slice(0, hubCount);
    const hubSet = new Set(hubs.map((v) => v.key));
    const satellites = sorted.filter((v) => !hubSet.has(v.key));

    const leftKeys = [];
    const rightKeys = [];
    const side = new Map();
    for (const v of satellites) {
      if (v.kind === "ext") {
        rightKeys.push(v.key);
        side.set(v.key, 2);
        continue;
      }
      const nbs = [...(adj.get(v.key) || [])];
      const satLeftLinks = nbs.filter((nb) => side.get(nb) === 0).length;
      const satRightLinks = nbs.filter((nb) => side.get(nb) === 2).length;
      const goLeft = satLeftLinks !== satRightLinks
        ? satLeftLinks < satRightLinks
        : leftKeys.length <= rightKeys.length;
      if (goLeft) {
        leftKeys.push(v.key);
        side.set(v.key, 0);
      } else {
        rightKeys.push(v.key);
        side.set(v.key, 2);
      }
    }
    while (leftKeys.length - rightKeys.length > 1) {
      rightKeys.push(leftKeys.pop());
    }
    while (rightKeys.length - leftKeys.length > 1) {
      const idx = rightKeys.findIndex((k) => vertexMap.get(k)?.kind !== "ext");
      if (idx < 0) break;
      const [k] = rightKeys.splice(idx, 1);
      leftKeys.push(k);
    }

    const centerKeys = hubs.map((h) => h.key);
    const centerMap = new Map(centerKeys.map((k, idx) => [k, idx]));
    const cmpFallback = (a, b) => (b.degree - a.degree) || a.label.localeCompare(b.label);
    sortColByBarycenter(leftKeys, centerMap, cmpFallback);
    sortColByBarycenter(rightKeys, centerMap, cmpFallback);

    const maxWingRows = Math.max(leftKeys.length, rightKeys.length);
    const centerStart = maxWingRows > centerKeys.length ? Math.floor((maxWingRows - centerKeys.length) / 2) : 0;
    leftKeys.forEach((k, r) => placements.set(k, { col: 0, row: r }));
    centerKeys.forEach((k, r) => placements.set(k, { col: 1, row: centerStart + r }));
    rightKeys.forEach((k, r) => placements.set(k, { col: 2, row: r }));
  }

  let maxRow = 0;
  for (const v of allVerts) {
    const pos = placements.get(v.key) || { col: 0, row: 0 };
    v.col = pos.col;
    v.row = pos.row;
    v.isHub = layout === "hub-center-3col" && pos.col === 1;
    if (pos.row > maxRow) maxRow = pos.row;
  }

  return {
    cols,
    rows: maxRow + 1,
    layout,
    vertices: allVerts,
    placements,
    edgeCount: edges.length,
  };
}

function normalizeRouteASN(geo) {
  const raw = String(geo?.asnumber || geo?.asn || "").trim();
  if (!raw || raw === "0") return "";
  return /^AS/i.test(raw) ? raw.toUpperCase() : `AS${raw}`;
}

function detectRouteBackbone(geo, ip = "") {
  const asn = String(geo?.asnumber || geo?.asn || "").replace(/^AS/i, "").trim();
  const whois = String(geo?.whois || "").toUpperCase();
  const addr = String(ip || "").trim();
  if (addr.startsWith("59.43.") || asn === "4809" || whois.includes("CTG-CN")) return "CN2";
  if (asn === "9929" || whois.includes("CUG-BACKBONE")) return "9929";
  if (asn === "58807" || whois.includes("CMIN2")) return "CMIN2";
  if (asn === "23764") return "CTG";
  if (asn === "10099") return "CUG";
  if (asn === "4134") return "163";
  if (asn === "4837") return "4837";
  if (asn === "9808" || asn === "58453") return "CMI";
  const net = networkName(geo);
  return net && net !== "—" ? net.replace(/^\[|\]$/g, "") : "";
}

function formatRouteGeoText(geo) {
  if (!geo) return "";
  const parts = [...new Set([geo.country, geo.prov, geo.city, geo.isp, geo.owner].map(s => String(s || "").trim()).filter(Boolean))];
  return parts.join(" · ");
}

function isHighlightBackbone(tag, ip = "") {
  const upper = String(tag || "").toUpperCase();
  if (["CN2", "9929", "CMIN2", "CTG", "CUG"].includes(upper)) return true;
  return networkKind({ asnumber: upper }, ip) === "hop";
}

function routeRangeBar(avgMS, maxMS, ceiling) {
  const safeCeiling = Math.max(ceiling || 1, 0.001);
  const safeMax = Number.isFinite(maxMS) && maxMS >= 0 ? maxMS : (Number.isFinite(avgMS) ? avgMS : 0);
  const safeAvg = Number.isFinite(avgMS) && avgMS >= 0 ? Math.min(avgMS, safeMax) : 0;
  const maxPct = Math.min(100, Math.max(0, (safeMax / safeCeiling) * 100));
  const avgPct = safeMax > 0 ? Math.min(100, Math.max(0, (safeAvg / safeMax) * 100)) : 0;
  const mean = node("i", { className: "mr-mean" });
  const extent = node("i", { className: "mr-max" }, mean);
  positionElement(extent, { width: maxPct }, "%");
  positionElement(mean, { width: avgPct }, "%");
  return node("div", { className: "mr-range a-topo-route-bar" }, extent);
}

function formatAxisNum(value) {
  if (!Number.isFinite(value)) return "0";
  return Number(value.toFixed(value >= 10 ? 0 : 1)).toString();
}

export function normalizeLiveRouteSession(session, targetIP = "") {
  if (!session) return null;
  const results = Object.values(session.results || {}).filter(r => r && !String(r.id || "").endsWith("-server"));
  const result = results[0] || null;
  const out = result?.output || null;
  const params = session.request?.parameters || {};
  const mode = params.tool === "traceroute" ? "traceroute" : "mtr";
  const protocol = String(params.protocol || "icmp").toLowerCase() === "tcp" ? "tcp" : "icmp";
  const port = Number(params.port) > 0 ? Number(params.port) : 0;
  const error = String(result?.error || out?.error || session.error || "").trim();
  const active = ["preparing", "ready", "running", "stopping"].includes(session.state);
  const hops = [];
  let backbone = "";
  let iteration = 0;
  const totalRounds = Number(params.count) || (mode === "mtr" ? 30 : 3);

  if (mode === "mtr" && Array.isArray(out?.stats)) {
    iteration = Number(out.iteration) || 0;
    for (const h of out.stats) {
      if (!h) continue;
      const ip = String(h.ip || "").trim() || "*";
      const tag = detectRouteBackbone(h.geo, ip);
      if (tag && (!backbone || isHighlightBackbone(tag, ip))) backbone = tag;
      const received = Number(h.received) || 0;
      const sent = Number(h.snt) || 0;
      hops.push({
        ttl: Number(h.ttl) || hops.length + 1,
        ip,
        host: String(h.host || "").trim(),
        asn: normalizeRouteASN(h.geo),
        network_tag: tag,
        geo: formatRouteGeoText(h.geo),
        avg_ms: received > 0 && Number.isFinite(Number(h.avg_ms)) ? Number(h.avg_ms) : null,
        min_ms: received > 0 && Number.isFinite(Number(h.best_ms)) ? Number(h.best_ms) : null,
        max_ms: received > 0 && Number.isFinite(Number(h.wrst_ms)) ? Number(h.wrst_ms) : null,
        loss_percent: Number.isFinite(Number(h.loss_percent)) ? Number(h.loss_percent) : (sent > 0 ? ((sent - received) * 100) / sent : 0),
        sent,
        received,
        reached: Boolean(targetIP && ip === targetIP),
      });
    }
  } else if (mode === "traceroute" && Array.isArray(out?.Hops)) {
    const grouped = tracePaths(out.Hops, totalRounds);
    for (const group of grouped) {
      const primary = group.paths[0];
      if (!primary) continue;
      const ip = String(primary.ip || "*").trim();
      const tag = detectRouteBackbone(primary.geo, ip);
      if (tag && (!backbone || isHighlightBackbone(tag, ip))) backbone = tag;
      const numericRTTs = (primary.times || [])
        .map(t => Number(String(t).replace(/,/g, "")))
        .filter(n => Number.isFinite(n) && n >= 0);
      const sent = (primary.times || []).filter(t => t !== "—").length || totalRounds;
      const received = numericRTTs.length;
      const avgMS = received ? numericRTTs.reduce((s, v) => s + v, 0) / received : null;
      const maxMS = received ? Math.max(...numericRTTs) : null;
      const minMS = received ? Math.min(...numericRTTs) : null;
      hops.push({
        ttl: group.ttl,
        ip,
        host: String(primary.host || "").trim(),
        asn: normalizeRouteASN(primary.geo),
        network_tag: tag,
        geo: formatRouteGeoText(primary.geo),
        avg_ms: avgMS,
        min_ms: minMS,
        max_ms: maxMS,
        loss_percent: sent > 0 ? ((sent - received) * 100) / sent : 0,
        sent,
        received,
        reached: Boolean(targetIP && ip === targetIP),
        rtts: primary.times || [],
        multi_path_count: group.paths.length,
      });
    }
  }

  return {
    id: session.id,
    state: session.state,
    active,
    mode,
    protocol,
    port,
    iteration,
    totalRounds,
    backbone,
    hops,
    hopCount: hops.length,
    error: error === "测量已停止" ? "" : error,
  };
}

function formatSnapshotOptionLabel(snap, index) {
  const kind = index === 0 ? "最新" : (snap.trigger === "anomaly" ? "异常" : "手动");
  const now = new Date();
  const captured = new Date(snap.captured_at);
  const sameDay = Number.isFinite(captured.getTime())
    && captured.getFullYear() === now.getFullYear()
    && captured.getMonth() === now.getMonth()
    && captured.getDate() === now.getDate();
  const stamp = compactDate(snap.captured_at, { includeDate: !sameDay });
  const details = [
    snap.backbone || "",
    `${snap.hop_count || (snap.hops?.length ?? 0)} 跳`,
    snap.target_avg_ms != null && Number.isFinite(Number(snap.target_avg_ms)) ? formatMsCompact(Number(snap.target_avg_ms)) : "",
  ].filter(Boolean).join(" · ");
  return `${kind} · ${stamp}${details ? ` · ${details}` : ""}`;
}

export function renderTopologyRoutePane(ctx, {
  group,
  hop,
  direction,
  mode,
  protocol,
  port,
  maskIP,
  canExecute,
  state,
  agents = [],
  onDirection,
  onMode,
  onProtocol,
  onPortChange,
  onMaskIP,
  onSelectSnapshot,
  onStart,
  onStop,
  onRetry,
}) {
  const sourceNode = direction === "reverse" ? hop.to : hop.from;
  const targetNode = direction === "reverse" ? hop.from : hop.to;
  const sourceAgent = sourceNode?.agentID ? agents.find(a => a.id === sourceNode.agentID) : null;
  const targetAgent = targetNode?.agentID ? agents.find(a => a.id === targetNode.agentID) : null;

  const endpointTag = (ep, agentObj) => {
    const label = ep.kind === "ext" ? measurementText(ep.address || ep.name, maskIP) : (ep.name || ep.address);
    if (ep.kind === "ext") {
      return node("span", { className: "a-topo-route-ep" }, label);
    }
    return node("span", { className: "a-topo-route-ep" },
      nodeRegionFlag(ctx, {
        id: ep.agentID,
        name: ep.name,
        region_code: ep.region || agentObj?.region_code || "",
        labels: agentObj?.labels,
      }),
      node("span", { className: "a-topo-route-ep-name", title: ep.name }, label),
    );
  };

  const snapshots = Array.isArray(state?.data?.snapshots) ? state.data.snapshots : [];
  const live = normalizeLiveRouteSession(state?.liveSession, targetNode?.address || "");
  const isLiveRunning = Boolean(live?.active || state?.starting);
  const isStopping = Boolean(state?.stopping || live?.state === "stopping");
  const selectedSnapshot = snapshots.find(s => s.id === state?.selectedSnapshotID) || snapshots[0] || null;
  const showingLive = Boolean(live && (live.active || (live.hops.length && !selectedSnapshot)));

  const displayMode = showingLive ? live.mode : (selectedSnapshot?.mode || mode);
  const displayProtocol = showingLive ? live.protocol : (selectedSnapshot?.protocol || protocol);
  const displayPort = showingLive ? live.port : (selectedSnapshot?.port || port);
  const displayBackbone = showingLive ? live.backbone : (selectedSnapshot?.backbone || "");
  const displayHops = showingLive ? live.hops : (Array.isArray(selectedSnapshot?.hops) ? selectedSnapshot.hops : []);
  const displayHopCount = showingLive ? live.hopCount : (selectedSnapshot?.hop_count || displayHops.length);

  // Snapshot history selector
  let snapshotSelect = null;
  if (snapshots.length) {
    const select = node("select", {
      name: "topo_route_snapshot",
      "aria-label": "历史路由快照",
      "data-refresh-key": "route-snap-select",
      onchange: (event) => onSelectSnapshot?.(event.currentTarget.value),
    },
      node("button", { type: "button", tabindex: "-1" }, node("selectedcontent")),
      ...snapshots.map((snap, idx) => node("option", { value: snap.id }, formatSnapshotOptionLabel(snap, idx))),
    );
    select.value = selectedSnapshot?.id || snapshots[0].id;
    snapshotSelect = node("div", { className: "a-field a-topo-route-snap-field", "data-refresh-key": "route-snap-wrap" }, select);
  }

  // Right header summary pill (fixed slot for progress / backbone / protocol)
  const summaryParts = [];
  if (isStopping) {
    summaryParts.push(badge("停止中…", "warn"));
  } else if (isLiveRunning) {
    const progressText = live?.mode === "mtr"
      ? `MTR ${live.iteration || 0}/${live.totalRounds} 轮`
      : "单次追踪中…";
    summaryParts.push(badge(progressText, "warn"));
  } else if (selectedSnapshot) {
    if (selectedSnapshot.trigger === "anomaly") summaryParts.push(badge("异常抓拍", "warn"));
    const metaText = [
      displayBackbone || "",
      `${displayHopCount} 跳`,
      formatProbeProtocolTag(displayProtocol, displayPort),
    ].filter(Boolean).join(" · ");
    summaryParts.push(muted(metaText));
  } else if (state?.busy) {
    summaryParts.push(muted("读取中…"));
  }

  // Toolbar controls
  const dirControl = hop.bidirectional
    ? node("div", { className: "a-view-control a-topo-route-seg", role: "group", "aria-label": "路由方向", "data-refresh-key": "route-dir" },
        button("去程", () => onDirection?.("forward"), { "aria-pressed": String(direction !== "reverse"), "data-route-dir": "forward" }),
        button("回程", () => onDirection?.("reverse"), { "aria-pressed": String(direction === "reverse"), "data-route-dir": "reverse" }),
      )
    : null;

  const modeControl = node("div", { className: "a-view-control a-topo-route-seg", role: "group", "aria-label": "追踪模式", "data-refresh-key": "route-mode" },
    button("MTR", () => onMode?.("mtr"), { "aria-pressed": String(mode !== "traceroute"), "data-route-mode": "mtr" }),
    button("单次", () => onMode?.("traceroute"), { "aria-pressed": String(mode === "traceroute"), "data-route-mode": "traceroute" }),
  );

  const protoControl = node("div", { className: "a-view-control a-topo-route-seg", role: "group", "aria-label": "路由协议", "data-refresh-key": "route-proto" },
    button("ICMP", () => onProtocol?.("icmp"), { "aria-pressed": String(protocol !== "tcp"), "data-route-proto": "icmp" }),
    button("TCP", () => onProtocol?.("tcp"), { "aria-pressed": String(protocol === "tcp"), "data-route-proto": "tcp" }),
  );

  let portControl = null;
  if (protocol === "tcp") {
    const portInput = node("input", {
      type: "text",
      inputmode: "numeric",
      maxlength: "5",
      name: "topo_route_port",
      className: "a-topo-route-port-input",
      value: String(port || 443),
      placeholder: "443",
      "aria-label": "路由追踪端口",
      "data-refresh-key": "route-port",
      oninput: (event) => onPortChange?.(event.currentTarget.value),
    });
    portControl = node("label", { className: "a-topo-route-port-wrap", "data-refresh-key": "route-port-wrap" },
      node("span", { className: "a-con-label" }, "端口"),
      portInput,
    );
  }

  const maskCheckbox = node("input", {
    type: "checkbox",
    name: "route_mask_ip",
    checked: Boolean(maskIP),
    "data-refresh-key": "route-mask-ip",
    onchange: (event) => onMaskIP?.(Boolean(event.currentTarget.checked)),
  });
  const maskControl = node("label", { className: "a-check a-topo-route-mask", "data-refresh-key": "route-mask-wrap" },
    maskCheckbox,
    node("span", {}, "隐藏 IP"),
  );

  let actionBtn = null;
  if (canExecute) {
    const sourceIssue = sourceNode?.kind !== "ext"
      ? (!sourceNode.online ? "源节点离线" : !sourceNode.granted ? "源节点未授权" : sourceNode.nextTrace === false ? "缺少 NextTrace" : "")
      : "";
    if (isLiveRunning || isStopping) {
      actionBtn = button(isStopping ? "停止中…" : "停止追踪", () => onStop?.(), {
        className: "a-topo-route-action-btn",
        tone: "danger",
        disabled: isStopping,
        "data-refresh-key": "route-stop-btn",
      });
    } else {
      actionBtn = button(mode === "traceroute" ? "单次追踪" : "开始追踪", () => onStart?.(), {
        className: "a-topo-route-action-btn",
        tone: "primary",
        disabled: Boolean(sourceIssue),
        title: sourceIssue || undefined,
        "data-refresh-key": "route-start-btn",
      });
    }
  }

  // Route change diff line (when viewing a snapshot that changed from its predecessor)
  let diffStrip = null;
  if (!showingLive && selectedSnapshot?.changed_from_previous) {
    const segs = [];
    if (selectedSnapshot.previous_backbone !== selectedSnapshot.backbone && (selectedSnapshot.previous_backbone || selectedSnapshot.backbone)) {
      segs.push(`${selectedSnapshot.previous_backbone || "未知"} → ${selectedSnapshot.backbone || "未知"}`);
    }
    if (selectedSnapshot.previous_hop_count && selectedSnapshot.previous_hop_count !== selectedSnapshot.hop_count) {
      segs.push(`${selectedSnapshot.previous_hop_count} → ${selectedSnapshot.hop_count} 跳`);
    }
    if (selectedSnapshot.previous_avg_ms != null && selectedSnapshot.target_avg_ms != null) {
      segs.push(`${formatMsCompact(Number(selectedSnapshot.previous_avg_ms))} → ${formatMsCompact(Number(selectedSnapshot.target_avg_ms))}`);
    }
    diffStrip = node("div", { className: "a-topo-route-diff", "data-refresh-key": "route-diff" },
      badge("路由变化", "warn"),
      node("span", {}, segs.length ? segs.join(" · ") : "沿途跳点路径发生变化"),
    );
  }

  // Error bar (only for persistent trace/load failure; never success feedback)
  const routeErrorText = live?.error || (state?.error ? "路由快照读取失败" : "");
  const errorBox = routeErrorText
    ? node("div", { className: "a-con-link-alert a-topo-route-alert", "data-refresh-key": "route-error" },
        node("span", {}, measurementText(routeErrorText, maskIP)),
        state?.error ? button("重试", () => onRetry?.(), { className: "a-topo-mini-btn", "data-refresh-key": "route-retry" }) : null,
      )
    : null;

  // Body content: Scheme A 8px flat-cut flush dual bars + 3-point scale
  let bodyContent = null;
  if (displayHops.length) {
    const maxima = displayHops
      .map(h => (h.max_ms != null && Number.isFinite(Number(h.max_ms)) ? Number(h.max_ms) : (h.avg_ms != null && Number.isFinite(Number(h.avg_ms)) ? Number(h.avg_ms) : null)))
      .filter(Number.isFinite);
    const ceiling = latencyCeiling(maxima);
    const hasLegend = maxima.length > 0;
    const headRow = node("div", { className: "a-topo-route-row is-head", role: "row", "data-refresh-key": "route-head-row" },
      muted("跳数"),
      muted("节点 / 归属"),
      node("div", { className: "a-topo-route-bar-head" },
        muted("延迟分布（ms）"),
        hasLegend ? node("span", { className: "mr-legend a-topo-route-legend" }, node("span", {}, "平均"), node("span", {}, "最大")) : null,
      ),
      muted(displayMode === "traceroute" ? "耗时" : "平均"),
      muted("丢包 · 发/收"),
    );

    const hopRows = displayHops.map((h, idx) => {
      const unresponsive = !h.ip || h.ip === "*";
      const hasRTT = !unresponsive && h.avg_ms != null && Number.isFinite(Number(h.avg_ms));
      const maskedIP = unresponsive ? "*" : measurementText(h.ip, maskIP);
      const tag = String(h.network_tag || "").trim();
      const highlight = tag && isHighlightBackbone(tag, h.ip);
      const asnText = String(h.asn || "").trim();
      const geoText = measurementText(String(h.geo || "").trim(), maskIP);
      const hostText = h.host && h.host !== h.ip ? measurementText(h.host, maskIP) : "";
      const subParts = unresponsive
        ? ["未响应"]
        : [asnText, geoText || hostText].filter(Boolean);
      const multiPath = Number(h.multi_path_count) > 1 ? `+${Number(h.multi_path_count) - 1} 路径` : "";
      const rttSummary = displayMode === "traceroute" && Array.isArray(h.rtts) && h.rtts.length
        ? h.rtts.filter(v => v && v !== "—").join(" / ")
        : "";
      const lossVal = Number.isFinite(Number(h.loss_percent)) ? Number(h.loss_percent) : 0;
      const lossClass = lossVal >= 20 ? "is-bad" : lossVal > 0 ? "is-warn" : "";
      const lossCountText = (h.sent > 0)
        ? `${formatLoss(lossVal)} · ${h.sent}/${h.received ?? 0}`
        : (unresponsive ? "100%" : formatLoss(lossVal));

      return node("div", {
        className: `a-topo-route-row${h.reached ? " is-target" : ""}${unresponsive ? " is-timeout" : ""}`,
        role: "row",
        "data-route-ttl": String(h.ttl ?? idx + 1),
        "data-refresh-key": `route-hop-${h.ttl ?? idx + 1}-${idx}`,
      },
        node("span", { className: "a-topo-route-ttl" }, String(h.ttl ?? idx + 1)),
        node("div", { className: "a-topo-route-host" },
          node("div", { className: "a-topo-route-host-main" },
            node("code", { className: "a-topo-route-ip" }, maskedIP),
            tag ? node("span", { className: `a-topo-route-tag${highlight ? " is-backbone" : ""}` }, tag) : null,
            multiPath ? node("span", { className: "a-topo-route-tag" }, multiPath) : null,
          ),
          node("span", { className: "a-topo-route-geo" },
            subParts.join(" · ") || "—",
            rttSummary ? ` · ${rttSummary} ms` : "",
          ),
        ),
        node("div", { className: "a-topo-route-bar-cell" },
          hasRTT
            ? routeRangeBar(Number(h.avg_ms), h.max_ms != null ? Number(h.max_ms) : Number(h.avg_ms), ceiling)
            : node("div", { className: "mr-range a-topo-route-bar is-empty", "aria-hidden": "true" }),
        ),
        node("strong", { className: "a-topo-route-avg" }, hasRTT ? formatMs(Number(h.avg_ms)) : "—"),
        node("span", { className: `a-topo-route-loss ${lossClass}`.trim() }, lossCountText),
      );
    });

    const axisRow = node("div", { className: "a-topo-route-row is-axis", "aria-hidden": "true", "data-refresh-key": "route-axis" },
      node("span", {}),
      node("span", {}),
      node("div", { className: "mr-axis mr-latency-axis a-topo-route-scale" },
        muted("0 ms"),
        muted(formatAxisNum(ceiling / 2)),
        muted(`${formatAxisNum(ceiling)} ms`),
      ),
      node("span", {}),
      node("span", {}),
    );

    bodyContent = node("div", { className: "a-topo-route-list", role: "table", "aria-label": "逐跳路由详情", "data-refresh-key": "route-list" },
      headRow,
      ...hopRows,
      axisRow,
    );
  } else if (isLiveRunning) {
    bodyContent = node("p", { className: "a-muted a-topo-route-empty", "data-refresh-key": "route-waiting" }, "正在等待首个路由跳点返回…");
  } else if (state?.busy && !state?.data) {
    bodyContent = node("p", { className: "a-muted a-topo-route-empty", "data-refresh-key": "route-loading" }, "正在读取路由记录…");
  } else {
    const emptyText = canExecute
      ? (mode === "traceroute" ? "暂无路由快照，点击「单次追踪」获取当前路径。" : "暂无路由快照，点击「开始追踪」查看实时路由。")
      : "暂无路由快照。";
    bodyContent = node("p", { className: "a-muted a-topo-route-empty", "data-refresh-key": "route-empty" }, emptyText);
  }

  return node("section", {
    className: "a-topo-deck-pane a-topo-route-pane",
    "aria-label": "实时路由与快照",
    "aria-busy": state?.busy && !displayHops.length ? "true" : undefined,
    "data-refresh-key": `deck-route-${group.id}`,
  },
    node("div", { className: "a-topo-deck-pane-head a-topo-route-head" },
      node("div", { className: "a-topo-route-head-main" },
        node("h3", {}, "路由"),
        node("div", { className: "a-topo-route-endpoints", "data-refresh-key": "route-endpoints" },
          endpointTag(sourceNode, sourceAgent),
          node("span", { className: "a-topo-route-arrow", "aria-hidden": "true" }, "→"),
          endpointTag(targetNode, targetAgent),
        ),
        snapshotSelect,
      ),
      node("div", { className: "a-topo-route-summary", "data-refresh-key": "route-summary" }, summaryParts),
    ),
    node("div", { className: "a-topo-route-toolbar", "data-refresh-key": "route-toolbar" },
      node("div", { className: "a-topo-route-controls" },
        dirControl,
        modeControl,
        protoControl,
        portControl,
        maskControl,
      ),
      actionBtn,
    ),
    diffStrip,
    errorBox,
    bodyContent,
  );
}

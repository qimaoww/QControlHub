import { panelClockTime } from "./appearance.js";
import { patch } from "./live-dom.js";
import { panelNetworkRatesValid } from "../modules/dashboard-model.js";
import { node, section, statusBadge } from "./ui.js";

const SVG_NS = "http://www.w3.org/2000/svg";

export function createSVGEl(tag, attrs = {}, text = "") {
  const element = document.createElementNS(SVG_NS, tag);
  for (const [key, value] of Object.entries(attrs)) {
    if (value != null && value !== false) element.setAttribute(key, String(value));
  }
  if (text) element.textContent = text;
  return element;
}

// Fritsch-Carlson monotone cubic Bezier path: silky smooth curves that never
// overshoot below zero or above local peaks.
export function monotonePath(points, top, bottom, { flatEnds = false } = {}) {
  const fixed = value => value.toFixed(1);
  const n = points.length;
  if (!n) return "";
  if (n === 1) return `M${fixed(points[0][0])} ${fixed(points[0][1])}`;
  if (n === 2 && !flatEnds) return `M${fixed(points[0][0])} ${fixed(points[0][1])} L${fixed(points[1][0])} ${fixed(points[1][1])}`;
  const dx = new Array(n - 1);
  const dy = new Array(n - 1);
  const slope = new Array(n - 1);
  for (let i = 0; i < n - 1; i++) {
    dx[i] = points[i + 1][0] - points[i][0];
    dy[i] = points[i + 1][1] - points[i][1];
    slope[i] = dx[i] ? dy[i] / dx[i] : 0;
  }
  const tangents = new Array(n);
  tangents[0] = flatEnds ? 0 : slope[0];
  tangents[n - 1] = flatEnds ? 0 : slope[n - 2];
  for (let i = 1; i < n - 1; i++) {
    if (slope[i - 1] * slope[i] <= 0) {
      tangents[i] = 0;
    } else {
      const w1 = 2 * dx[i] + dx[i - 1];
      const w2 = dx[i] + 2 * dx[i - 1];
      tangents[i] = (w1 + w2) / (w1 / slope[i - 1] + w2 / slope[i]);
    }
  }
  const parts = [`M${fixed(points[0][0])} ${fixed(points[0][1])}`];
  for (let i = 0; i < n - 1; i++) {
    const [x0, y0] = points[i];
    const [x1, y1] = points[i + 1];
    const h = dx[i] / 3;
    const c1y = Math.max(top, Math.min(bottom, y0 + tangents[i] * h));
    const c2y = Math.max(top, Math.min(bottom, y1 - tangents[i + 1] * h));
    parts.push(`C${fixed(x0 + h)} ${fixed(c1y)}, ${fixed(x1 - h)} ${fixed(c2y)}, ${fixed(x1)} ${fixed(y1)}`);
  }
  return parts.join(" ");
}

/**
 * Mounts an SVG whose viewBox tracks the container's real CSS pixel width so circles,
 * dash patterns and stroke weights never distort across breakpoints.
 */
export function createResponsiveSVG(hostClass, signal, { height, fallbackWidth = 300, draw }) {
  const host = node("div", { className: hostClass ? `a-dash-svg-host ${hostClass}` : "a-dash-svg-host" });
  let width = fallbackWidth;
  let observedWidth = 0;
  let currentData;
  let drawn = false;
  let lastSignature = "";

  const paintNow = () => {
    const measured = observedWidth > 0 ? observedWidth : (host.clientWidth || 0);
    if (measured > 0) width = measured;
    const renderWidth = Math.max(80, Math.round(width));
    const sig = JSON.stringify([renderWidth, currentData ?? null]);
    if (drawn && sig === lastSignature) return;
    const svg = draw({ width: renderWidth, height }, currentData);
    if (!svg) return;
    if (host.firstChild) patch(host.firstChild, svg);
    else host.append(svg);
    lastSignature = sig;
    drawn = true;
  };

  if (typeof ResizeObserver === "function") {
    let resizeFrame = 0;
    const observer = new ResizeObserver((entries) => {
      const next = Math.round(entries[0]?.contentRect?.width || 0);
      if (next > 0) {
        observedWidth = next;
        if (Math.abs(next - width) >= 2 || !drawn) {
          width = next;
          // Mutating the observed host synchronously inside ResizeObserver can
          // trigger browser "ResizeObserver loop" notifications when SVG height settles.
          cancelAnimationFrame(resizeFrame);
          resizeFrame = requestAnimationFrame(() => {
            resizeFrame = 0;
            if (!signal?.aborted) paintNow();
          });
        }
      }
    });
    observer.observe(host);
    signal?.addEventListener("abort", () => {
      cancelAnimationFrame(resizeFrame);
      observer.disconnect();
    }, { once: true });
  }

  return {
    element: host,
    update(data) {
      currentData = data;
      paintNow();
    },
  };
}

function finiteNumber(value) {
  return typeof value === "number" && Number.isFinite(value) ? value : null;
}

function finiteNonNegative(value) {
  const num = finiteNumber(value);
  return num != null && num >= 0 ? num : null;
}

function clampPercent(value) {
  const num = finiteNonNegative(value);
  if (num == null) return null;
  return Math.max(0, Math.min(100, num));
}

const NO_SAMPLE = Object.freeze(Object.create(null));
const NO_HISTORY = Object.freeze(Array.of());
const NBSP = String.fromCharCode(160);

// Compact single-resource gauge with native smooth rounded progress bar.
function createGaugeSlot(label, key) {
  const valEl = node("strong", { "data-refresh-key": "value" }, "—");
  const metaEl = node("span", { className: "a-host-gauge-meta", "data-refresh-key": "amount" }, "");
  const barEl = node("progress", { className: "a-con-progress", max: "100", value: "0", "aria-hidden": "true" });
  const element = node("div", { className: "a-host-gauge", "data-refresh-key": key },
    node("div", { className: "a-host-gauge-head" },
      node("span", { className: "a-con-label" }, label),
      valEl),
    barEl,
    metaEl);
  return {
    element,
    setPercent(pct, detail) {
      setText(valEl, pct == null ? "—" : `${pct.toFixed(1)}%`);
      setText(metaEl, detail);
      const value = pct ?? 0;
      const tone = value >= 90 ? "is-bad" : value >= 75 ? "is-warn" : "";
      const className = `a-con-progress ${tone}`.trim();
      if (barEl.value !== value) barEl.value = value;
      if (barEl.className !== className) barEl.className = className;
    },
  };
}

// Position HTML chart callouts with SVG presentation attributes, not inline CSS.
export function createChartTooltip(className) {
  const tip = node("div", { className: `a-chart-tooltip ${className}`, hidden: true, "aria-hidden": "true" });
  const anchor = createSVGEl("foreignObject", { width: "100%", height: "100%" });
  const overlay = createSVGEl("svg", { class: "a-chart-tooltip-layer", "aria-hidden": "true" });
  anchor.append(tip);
  overlay.append(anchor);
  return {
    tip, overlay,
    move(x, y) {
      anchor.setAttribute("x", String(x));
      anchor.setAttribute("y", String(y));
    },
  };
}

export function appendChartWash(svg, id) {
  const gradient = createSVGEl("linearGradient", { id, x2: "0", y2: "1" });
  gradient.append(
    createSVGEl("stop", { offset: "0%", class: "a-chart-wash", "stop-opacity": 0.06 }),
    createSVGEl("stop", { offset: "100%", class: "a-chart-wash", "stop-opacity": 0 }),
  );
  const defs = createSVGEl("defs");
  defs.append(gradient);
  svg.append(defs);
}

function chartPath(points, top, bottom, area = false) {
  const line = monotonePath(points, top, bottom);
  return area ? `${line} L${points.at(-1)[0]} ${bottom} L${points[0][0]} ${bottom} Z` : line;
}

const THROUGHPUT_SECONDS = 60;
const PLOT_HEIGHT = 48;
const PLOT_INSET = 4;
const PLOT_BASELINE = PLOT_HEIGHT - PLOT_INSET;

function readThroughput(history) {
  const end = Date.parse(history.at(-1)?.collected_at);
  const start = end - THROUGHPUT_SECONDS * 1000;
  const samples = [];
  let peak = null;
  const rates = [];
  for (const sample of history) {
    const time = Date.parse(sample.collected_at);
    if (!(time >= start && time <= end)) continue;
    const rx = finiteNonNegative(sample.network_rx_bps);
    const tx = finiteNonNegative(sample.network_tx_bps);
    if (!(sample.network_rate_valid ?? panelNetworkRatesValid(sample)) || rx == null || tx == null) {
      samples.push(null);
      continue;
    }
    const total = rx + tx;
    peak = Math.max(peak ?? 0, total);
    if (total > 0) rates.push(total);
    samples.push({ rx, tx, total, time, fraction: (time - start) / (end - start) });
  }
  // A continuous asinh scale preserves quiet variations while compressing isolated spikes.
  rates.sort((a, b) => a - b);
  const knee = rates[Math.floor(rates.length / 2)] || 1;
  return { samples, peak, knee };
}

const throughputX = (sample, width) => PLOT_INSET + sample.fraction * (width - 2 * PLOT_INSET);
const throughputY = (rate, { peak, knee }) =>
  PLOT_BASELINE - Math.asinh(rate / knee) / (Math.asinh((peak || 1) / knee)) * (PLOT_BASELINE - PLOT_INSET) * 0.9;

function drawThroughput({ width, height }, data) {
  const svg = createSVGEl("svg", { class: "a-host-throughput", viewBox: `0 0 ${width} ${height}`, "aria-hidden": "true" });
  const horizontal = (y, className) => createSVGEl("line", { x1: 0, x2: width, y1: y, y2: y, class: className });
  svg.append(horizontal(height / 2, "a-dash-spark-baseline"), horizontal(PLOT_BASELINE, "a-dash-osc-axis"));
  const washID = "a-host-throughput-wash";
  appendChartWash(svg, washID);
  const segments = [[]];
  for (const sample of data.samples) {
    if (sample) segments.at(-1).push(sample);
    else if (segments.at(-1).length) segments.push([]);
  }
  for (const series of segments) {
    if (series.length < 2) continue;
    const points = key => series.map(item => [throughputX(item, width), throughputY(item[key], data)]);
    const main = points("total");
    svg.append(
      createSVGEl("path", { d: chartPath(main, PLOT_INSET, PLOT_BASELINE, true), fill: `url(#${washID})` }),
      createSVGEl("path", { d: chartPath(points("tx"), PLOT_INSET, PLOT_BASELINE), class: "a-host-throughput-tx" }),
      createSVGEl("path", { d: chartPath(main, PLOT_INSET, PLOT_BASELINE), class: "a-host-throughput-main" }));
  }
  const last = data.samples.findLast(Boolean);
  if (last) svg.append(createSVGEl("circle", { cx: throughputX(last, width), cy: throughputY(last.total, data), r: 2.5, class: "a-host-throughput-dot" }));
  const cursor = createSVGEl("g", { class: "a-host-throughput-cursor", hidden: true, "data-refresh-key": "cursor" });
  cursor.append(
    createSVGEl("line", { y1: PLOT_INSET, y2: PLOT_BASELINE, class: "a-flux-guide" }),
    createSVGEl("circle", { r: 2.5, class: "a-flux-dot-tx" }),
    createSVGEl("circle", { r: 2.5, class: "a-host-throughput-dot" }));
  svg.append(cursor);
  return svg;
}

// "3.5 / 8 GB" when both amounts share a unit, else both in full.
function usageNote(used, total) {
  const cut = used.lastIndexOf(NBSP);
  const unit = cut > 0 ? used.slice(cut) : "";
  return unit && total.endsWith(unit) ? `${used.slice(0, cut)} / ${total}` : `${used} / ${total}`;
}

function setText(element, value) {
  if (element.textContent !== value) element.textContent = value;
}

export function createPanelHostController(ctx, { bytes, rateBytes }) {
  const headBadges = node("div", { className: "a-host-status", role: "status" });
  let lastRenderSignature = "";

  const pulse = createResponsiveSVG("a-host-spark-wrap", ctx.signal, { height: PLOT_HEIGHT, draw: drawThroughput });
  const { tip: pulseTip, overlay, move } = createChartTooltip("a-host-pulse-tip");
  const pulseFrame = node("div", { className: "a-host-pulse-frame" }, pulse.element, overlay);
  const formatRate = value => `${rateBytes(value)}/s`;
  let throughput;
  let hoverFraction = null;

  function paintPulseTip() {
    const svg = pulse.element.querySelector("svg");
    if (!svg) return;
    const cursor = svg.querySelector(".a-host-throughput-cursor");
    let sample = null;
    if (hoverFraction != null && throughput) {
      for (const item of throughput.samples) {
        if (item && (!sample || Math.abs(item.fraction - hoverFraction) < Math.abs(sample.fraction - hoverFraction))) sample = item;
      }
    }
    const visible = Boolean(sample && Math.abs(sample.fraction - hoverFraction) <= 0.1);
    pulseTip.hidden = !visible;
    cursor.toggleAttribute("hidden", !visible);
    if (!visible) return;
    const width = svg.viewBox.baseVal.width;
    const x = throughputX(sample, width);
    cursor.setAttribute("transform", `translate(${x} 0)`);
    cursor.children[1].setAttribute("cy", throughputY(sample.tx, throughput));
    cursor.children[2].setAttribute("cy", throughputY(sample.total, throughput));
    setText(pulseTip, `${panelClockTime(sample.time)} · ↓ 接收 ${formatRate(sample.rx)} · ↑ 发送 ${formatRate(sample.tx)}`);
    const card = pulseTip.offsetWidth;
    move(Math.max(0, Math.min(pulseFrame.clientWidth - card, x - card / 2)), -pulseTip.offsetHeight - 3);
  }

  pulse.element.addEventListener("pointermove", event => {
    if (event.pointerType !== "mouse") return;
    const bounds = pulse.element.getBoundingClientRect();
    hoverFraction = (event.clientX - bounds.left - PLOT_INSET) / (bounds.width - 2 * PLOT_INSET);
    paintPulseTip();
  }, { signal: ctx.signal });
  pulse.element.addEventListener("pointerleave", () => {
    hoverFraction = null;
    paintPulseTip();
  }, { signal: ctx.signal });
  const cpuGauge = createGaugeSlot("CPU", "CPU 使用率");
  const memGauge = createGaugeSlot("内存", "内存使用率");
  const diskGauge = createGaugeSlot("磁盘", "根目录磁盘");
  const rxValEl = node("strong", { "data-refresh-key": "rx", "aria-label": "网络接收速率" }, "—");
  const txValEl = node("strong", { "data-refresh-key": "tx", "aria-label": "网络发送速率" }, "—");
  const oscSummaryEl = node("span", { className: "a-host-peak" }, "");
  const rates = node("div", { className: "a-host-rates" },
    node("span", { className: "a-host-rate-item" }, "↓ ", rxValEl),
    node("span", { className: "a-host-rate-item is-tx" }, "↑ ", txValEl));
  const netBand = node("div", { className: "a-host-net" },
    node("div", { className: "a-host-net-head" },
      node("span", {}, `实时吞吐 · ${THROUGHPUT_SECONDS}s`), oscSummaryEl),
    pulseFrame,
    node("div", { className: "a-host-pulse-time", "aria-hidden": "true" },
      node("span", {}, `-${THROUGHPUT_SECONDS}s`), node("span", {}, `-${THROUGHPUT_SECONDS / 2}s`), node("span", {}, "现在")));

  const body = node("div", { className: "a-host-body" },
    node("div", { className: "a-host-gauges" }, cpuGauge.element, memGauge.element, diskGauge.element),
    netBand);

  const element = section("面板主机", body, node("div", { className: "a-host-heading" }, headBadges, rates));
  element.classList.add("a-dash-host-card");

  function paint(sample) {
    const m = sample.m || NO_SAMPLE;
    const status = sample.status || "";
    const cpuPct = m.cpu_available ? clampPercent(m.cpu_percent) : null;
    const memTotal = finiteNonNegative(m.memory_total_bytes);
    const memUsed = finiteNonNegative(m.memory_used_bytes);
    const memOK = Boolean(m.memory_available) && memTotal > 0 && memUsed != null;
    const memPct = memOK ? clampPercent((memUsed / memTotal) * 100) : null;
    const diskTotal = finiteNonNegative(m.disk_total_bytes);
    const diskUsed = finiteNonNegative(m.disk_used_bytes);
    const diskOK = Boolean(m.disk_available) && diskTotal > 0 && diskUsed != null;
    const diskPct = diskOK ? clampPercent((diskUsed / diskTotal) * 100) : null;

    const netRateOK = panelNetworkRatesValid(m);
    const rxBps = netRateOK ? finiteNonNegative(m.network_rx_bps) : null;
    const txBps = netRateOK ? finiteNonNegative(m.network_tx_bps) : null;

    const nextThroughput = readThroughput(sample.history || NO_HISTORY);
    const time = Date.parse(m.collected_at);
    const collected = Number.isFinite(time) && time > 0;
    const stale = collected && Date.now() - time > 15000;
    const renderSignature = JSON.stringify([
      status, collected, stale,
      cpuPct, memPct, memUsed, memTotal, diskPct, diskUsed, diskTotal,
      rxBps, txBps, nextThroughput,
    ]);
    if (renderSignature === lastRenderSignature) return;
    lastRenderSignature = renderSignature;

    cpuGauge.setPercent(cpuPct, "");
    memGauge.setPercent(memPct, memOK ? usageNote(bytes(memUsed), bytes(memTotal)) : "");
    diskGauge.setPercent(diskPct, diskOK ? usageNote(bytes(diskUsed), bytes(diskTotal)) : "");

    setText(rxValEl, rxBps == null ? "—" : `${rateBytes(rxBps)}/s`);
    setText(txValEl, txBps == null ? "—" : `${rateBytes(txBps)}/s`);

    throughput = nextThroughput;
    setText(oscSummaryEl, `峰值 ${throughput.peak == null ? "—" : formatRate(throughput.peak)}`);
    pulse.update(throughput);
    paintPulseTip();

    let stateBadge = statusBadge(status === "loading" ? "读取中" : "无有效采样");
    if (status === "denied") stateBadge = statusBadge("无权限", "bad");
    else if (status === "failed") stateBadge = statusBadge(collected ? "刷新失败" : "读取失败", "warn");
    else if (collected) stateBadge = statusBadge(stale ? "采样已过期" : "实时", stale ? "warn" : "ok");
    patch(headBadges, node("div", { className: "a-host-status", role: "status" }, stateBadge));
  }

  return { element, paint };
}

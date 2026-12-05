import {
  summarizeClientConnectionsPulse,
  summarizeExpiringCertificates,
  summarizeIPQualityFleet,
} from "../modules/dashboard-model.js";
import { figure } from "./dashboard-console.js";
import { createSVGEl } from "./dashboard-panel.js";
import { patch } from "./live-dom.js";
import { link, node, section, statusBadge } from "./ui.js";

// Unified edge status card (inbound connections, certificates, IP quality).
// Each row repaints independently through keyed patches so focus and scroll survive.
const NO_ITEMS = Object.freeze([]);
const BLANK = ["—", ""];
const WAIT_NOTES = { failed: "读取失败", denied: "无权限" };

// Compact 24h inbound connection pulse bars.
function pulseBars(buckets) {
  const slice = buckets.slice(-24);
  const svg = createSVGEl("svg", {
    class: "a-edge-pulse",
    viewBox: "0 0 96 28",
    preserveAspectRatio: "none",
    role: "img",
    "aria-label": "近 24 小时入站连接",
  });
  svg.append(createSVGEl("line", { x1: 0, y1: 27.5, x2: 96, y2: 27.5, class: "a-con-trace-base", "vector-effect": "non-scaling-stroke" }));
  const peak = Math.max(1, ...slice.map(item => item.flows));
  for (let index = 0; index < 24; index++) {
    const flows = slice[index - (24 - slice.length)]?.flows || 0;
    const size = flows > 0 ? Math.max(2.5, flows / peak * 24) : 1.5;
    const tone = flows <= 0 ? "is-zero" : flows === peak ? "is-peak" : "";
    svg.append(createSVGEl("rect", {
      x: index * 4,
      y: (27 - size).toFixed(1),
      width: 2.8,
      height: size.toFixed(1),
      rx: 1,
      class: `a-edge-bar ${tone}`,
    }));
  }
  return svg;
}

function edgeRowNode(model, viz = null) {
  const pillNode = model.pill ? statusBadge(model.pill.text, model.pill.tone) : null;
  if (pillNode) pillNode.dataset.refreshKey = "pill";
  const jump = link(model.hrefLabel, model.href, "a-edge-jump");
  jump.dataset.refreshKey = "jump";
  const subs = (model.subs || NO_ITEMS).map((item, idx) =>
    node("span", { className: item.tone ? `a-con-sub-item ${item.tone}` : "a-con-sub-item", "data-refresh-key": `sub-${idx}` }, item.text));
  return node("div", {
    className: "a-edge-item",
    "data-refresh-key": model.key,
    "data-state": model.state || "ready",
  },
    node("div", { className: "a-edge-item-main", "data-refresh-key": "main" },
      node("div", { className: "a-edge-item-head", "data-refresh-key": "head" },
        node("span", { className: "a-con-label", "data-refresh-key": "label" }, model.label),
        pillNode),
      figure(model.figure, "a-con-fig a-edge-fig"),
      subs.length ? node("div", { className: "a-edge-item-subs", "data-refresh-key": "subs" }, subs) : null),
    node("div", { className: "a-edge-item-viz", "data-refresh-key": "viz" }, viz),
    jump);
}

function waitingModel(key, label, href, hrefLabel, state) {
  const note = WAIT_NOTES[state] || "读取中…";
  return {
    key, label, href, hrefLabel,
    state: WAIT_NOTES[state] ? state : "loading",
    figure: BLANK,
    subs: [{ text: note, tone: WAIT_NOTES[state] ? "bad" : "" }],
  };
}

function connectionRow(data, state) {
  if (!data) return [waitingModel("connections", "入站连接", "#client-connections", "明细", state), null];
  const pulse = summarizeClientConnectionsPulse(data);
  const subs = [{ text: `${pulse.ips} IP · 24h` }];
  return [{
    key: "connections",
    label: "入站连接",
    href: "#client-connections",
    hrefLabel: "明细",
    figure: [String(pulse.flows), "\u00a0活跃流"],
    subs,
  }, pulseBars(pulse.buckets)];
}

function certificateRow(data, state) {
  if (!data) return [waitingModel("certificates", "证书", "#certificates", "管理", state), null];
  const summary = summarizeExpiringCertificates(data);
  let pill = null;
  if (summary.abnormal) pill = { text: `异常 ${summary.abnormal}`, tone: "bad" };
  else if (summary.expiringSoon) pill = { text: `14 天内到期 ${summary.expiringSoon}`, tone: "warn" };

  const subs = [];
  if (summary.expiringSoon && summary.abnormal) subs.push({ text: `14 天内到期 ${summary.expiringSoon}`, tone: "warn" });
  const urgent = summary.urgent.slice(0, 2);
  if (urgent.length) {
    for (const item of urgent) {
      subs.push({
        text: item.abnormal ? `${item.name} · 异常` : `${item.name} · ${item.daysLeft ?? 0} 天`,
        tone: item.abnormal ? "bad" : "warn",
      });
    }
  } else if (!summary.valid && !summary.abnormal) {
    subs.push({ text: "暂无托管证书" });
  }

  return [{
    key: "certificates",
    label: "证书",
    pill,
    href: "#certificates",
    hrefLabel: "管理",
    figure: [String(summary.valid), "\u00a0有效"],
    subs,
  }, null];
}

function qualityRow(data, state) {
  if (!data) return [waitingModel("ipQuality", "IP 质量", "#ip-quality", "记录", state), null];
  const summary = summarizeIPQualityFleet(data);
  const pass = summary.total ? summary.succeeded / summary.total * 100 : 0;
  const subs = [];
  if (summary.total) subs.push({ text: `通过率 ${Math.round(pass)}%`, tone: "" });
  if (summary.running) subs.push({ text: `进行中 ${summary.running}`, tone: "" });
  if (!summary.total) subs.push({ text: "暂无检测记录", tone: "" });

  const fails = summary.total ? summary.failed / summary.total * 100 : 0;
  const viz = summary.total ? createSVGEl("svg", {
    class: "a-edge-quality-viz", viewBox: "0 0 100 5", preserveAspectRatio: "none", "aria-hidden": "true",
  }) : null;
  if (viz) viz.append(
    createSVGEl("rect", { class: "a-edge-quality-track", width: 100, height: 5 }),
    createSVGEl("rect", { class: "a-edge-quality-pass", width: pass, height: 5 }),
    createSVGEl("rect", { class: "a-edge-quality-fail", x: pass, width: fails, height: 5 }),
  );

  return [{
    key: "ipQuality",
    label: "IP 质量",
    pill: summary.failed ? { text: `异常 ${summary.failed}`, tone: "bad" } : null,
    href: "#ip-quality",
    hrefLabel: "记录",
    figure: [String(summary.total), "\u00a0已检测"],
    subs,
  }, viz];
}

const EDGE_SOURCES = [
  ["connections", "core-logs.read", connectionRow],
  ["certificates", "certificates.read", certificateRow],
  ["ipQuality", "agents.read", qualityRow],
];

// Inbound connections, certificates and IP quality stacked cleanly inside one
// calm card beside Panel Host (expands gracefully if shown alone).
export function createEdgeTelemetryController(ctx, { readEdgeState }) {
  const sources = EDGE_SOURCES.filter(entry => ctx.can(entry[1]));
  const hosts = new Map(sources.map(entry => [entry[0], node("div", { className: "a-edge-item", "data-refresh-key": entry[0] })]));
  const listEl = node("div", { className: "a-edge-list" }, [...hosts.values()]);
  const element = section("边缘状态", listEl);
  element.classList.add("a-edge-card");
  const signatures = new Map();

  function paint() {
    for (const [key, , build] of sources) {
      const { data, state } = readEdgeState(key);
      const [model, viz] = build(data, state || "");
      const signature = JSON.stringify([model, viz?.outerHTML || ""]);
      if (signatures.get(key) === signature) continue;
      signatures.set(key, signature);
      patch(hosts.get(key), edgeRowNode(model, viz));
    }
  }

  return { element, visible: sources.length > 0, paint };
}

import { resourceField, selectMenuOpen } from './resource-picker.js';
import { actionMenu } from './action-menu.js';
import { binaryBytes } from "./node-telemetry.js";
import { nodeName, nodeDialogContext } from './node-region.js';
import { panelDefaults, panelSettingOptions, taskFilterActions } from "../modules/runtime-defaults.js";
import { createPoller } from "../modules/poller.js";
import { bindPreferenceFields } from "./preferences.js";
import { readRegion, loadingTable, dialogContext, preparedDialog } from "./loading.js";
import { quotaInvitations } from "./invitations.js";
import { listen, patch, poll } from "./live-dom.js";
import { currentTheme } from '../modules/theme-lifecycle.js';
import { captureReadTimes, formatDate } from "./appearance.js";
import { bindSourceEditorTools } from "./source-editor.js";
import { readableConfigSource } from '../modules/code-format.js';
import { editAgentSharing } from "./sharing.js";
import { aggregateDashboardTrafficDays, dashboardMonthBytes, summarizeDashboardTraffic, summarizeDashboardNodes, rankDashboardTraffic, utcMonth, panelMetricUsage } from "../modules/dashboard-model.js";
import { summaryStrip } from "./summary-strip.js";
import { metricTrack } from './metric-track.js';
import { orderNodesBySavedOrder, readOrderedNodes } from "../modules/node-order.js";
import { diagnosticError, redactDiagnostic } from "../modules/errors.js";
import { coreSourceLabel, taskRetryState, taskTiming } from "../modules/task-model.js";
import { autoFilter, filterbar, node, button, actions, stack, grid, section, table, badge, statusBadge, field, code, muted, link, query, pathID, list, notice, copyText } from "./ui.js";

const byteFormatters = [0, 1].map(maximumFractionDigits => new Intl.NumberFormat("zh-CN", { maximumFractionDigits }));
export const bytes = value => {
  const amount = Math.max(0, Number(value) || 0);
  const exponent = amount ? Math.max(0, Math.min(4, Math.floor(Math.log(amount) / Math.log(1024)))) : 0;
  return `${byteFormatters[exponent ? 1 : 0].format(amount / 1024 ** exponent)}\u00a0${["B", "KB", "MB", "GB", "TB"][exponent]}`;
};
export const trafficDayColumns = ['日期（UTC）', '接收', '发送', '合计', '接收采样峰值', '发送采样峰值'];

export function trafficDayRows(days, formatBytes = bytes) {
  return days.flatMap(day => {
    const sampled = day.peak_sampled || day.peak_receive_bps > 0 || day.peak_send_bps > 0;
    const peak = value => sampled ? `${formatBytes(value)}/s` : '—';
    const rows = [[day.day, formatBytes(day.received_bytes), formatBytes(day.sent_bytes), formatBytes(day.used_bytes), peak(day.peak_receive_bps), peak(day.peak_send_bps)]];
    if (day.undated_since) {
      const rx = day.undated_received_bytes || 0, tx = day.undated_sent_bytes || 0;
      const start = day.undated_since === '0001-01-01' ? '起始未知' : day.undated_since;
      rows.push([`${start} 至 ${day.day}（日期待定）`, formatBytes(rx), formatBytes(tx), formatBytes(rx + tx), '—', '—']);
    }
    return rows;
  });
}

export const date = formatDate;
export const status = value => statusBadge(({ online: "在线", offline: "离线", active: "运行中", inactive: "已停止", unknown: "未知", activating: "启动中", deactivating: "停止中", pending: "准备中", queued: "排队中", running: "执行中", succeeded: "成功", failed: "失败", canceled: "已取消", accepted: "已接受", rejected: "已拒绝" })[value] || value || "未知",
  ["online", "active", "succeeded", "accepted"].includes(value) ? "ok" : ["pending", "queued", "running"].includes(value) ? "warn" : ["offline", "failed"].includes(value) ? "bad" : "");
export const actionName = value => ({
  validate: "校验配置", deploy: "部署并重启", start: "启动服务", stop: "停止服务", restart: "重启服务", status: "查询状态",
  install: "安装内核", uninstall: "卸载内核", "read-config": "读取可导入配置", "read-managed-config": "读取托管配置",
  "panel-failure":"面板失败", "import-existing": "导入现有服务", "upgrade-agent": "升级 Agent", "enable-bbr": "启用 BBR",
  "disable-bbr": "关闭 BBR", "configure-tcp": "配置 TCP", "check-nginx":"检查 Nginx", "update-nginx":"更新 Nginx", "check-caddy":"检查 Caddy", "update-caddy":"更新 Caddy", "ip-quality": "IP 质量检测", "network-diagnostic":"网络诊断",
})[value] || value;

export function responsiveChart(days, signal) {
  const container = node("div", { className: "a-chart-container" });
  let currentDays = days, selectedDay = '', previous = "", width = 0;
  const render = () => {
    if (width <= 0) return;
    const signature = JSON.stringify([Math.round(width), currentDays]);
    if (signature === previous) return;
    previous = signature;
    if (!currentDays.some(day => day.day === selectedDay)) selectedDay = '';
    const fresh = chart(currentDays, width, selectedDay, day => { selectedDay = day; });
    if (container.firstChild) patch(container.firstChild, fresh); else container.append(fresh);
    const labels = [...container.querySelectorAll('[data-chart-date]')];
    if (labels.length > 1) {
      const gap = parseFloat(getComputedStyle(labels[0]).fontSize);
      const lastStart = labels.at(-1).getBoundingClientRect().left;
      let previousEnd = -Infinity;
      for (const label of labels.slice(0, -1)) {
        const box = label.getBoundingClientRect();
        if (box.left >= previousEnd + gap && box.right + gap <= lastStart) previousEnd = box.right;
        else label.remove();
      }
    }
  };
  render();
  void document.fonts.ready.then(() => { if (!signal.aborted) { previous = ""; render(); } });
  container.updateDays = value => { currentDays = value; render(); };
  let frame;
  const observer = new ResizeObserver(entries => {
    width = entries[0].contentRect.width;
    // Drawing changes the observed box's height. Commit on the next frame so
    // ResizeObserver never writes layout inside its own delivery cycle.
    cancelAnimationFrame(frame);
    frame = requestAnimationFrame(() => { if (!signal.aborted) render(); });
  });
  observer.observe(container);
  signal.addEventListener("abort", () => { observer.disconnect(); cancelAnimationFrame(frame); }, { once: true });
  return container;
}

function chart(days, width, selectedDay, selectDay) {
  const height = 235, left = 62, right = 18, top = 16, bottom = 27;
  const max = Math.max(3, ...days.flatMap(day => [day.received_bytes, day.sent_bytes]));
  const points = key => days.map((day, index) => [left + index / Math.max(1, days.length - 1) * (width - left - right),
    height - bottom - day[key] / max * (height - top - bottom)]);
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("viewBox", `0 0 ${width} ${height}`);
  svg.setAttribute("class", "a-chart");
  svg.setAttribute("role", "group");
  svg.setAttribute("aria-label", "所选月份每日流量：实线为接收，虚线为发送");
  const add = (tag, attrs, text) => {
    const element = document.createElementNS(svg.namespaceURI, tag);
    Object.entries(attrs).forEach(([key, value]) => element.setAttribute(key, value));
    if (text) element.textContent = text;
    svg.append(element);
    return element;
  };
  for (let i = 0; i < 4; i++) {
    const y = top + i / 3 * (height - top - bottom);
    add("path", { d: `M${left} ${y}H${width - right}`, stroke: "var(--border)", "stroke-dasharray": "3 4" });
    add("text", { x: left - 8, y: y + 4, "text-anchor": "end" }, bytes(max * (1 - i / 3)));
  }
  if (days.length) {
    for (const [key, label, stroke, dash] of [['received_bytes', '接收', 'var(--ink)', ''], ['sent_bytes', '发送', 'var(--soft-ink)', '5 4']]) {
      const series = points(key);
      const line = series.map(([x, y], index) => `${index ? "L" : "M"}${x.toFixed(1)} ${y.toFixed(1)}`).join(" ");
      if (!dash) add("path", { d: `${line}L${series.at(-1)[0]} ${height - bottom}H${left}Z`, fill: "var(--border)", opacity: ".55" });
      add("path", { d: line, stroke, "stroke-width": "2", 'stroke-dasharray': dash, fill: "none", 'data-series': key, 'aria-label': label });
      if (days.length === 1) add('circle', { cx: series[0][0], cy: series[0][1], r: 3, fill: stroke });
    }
    days.forEach((day, index) => {
      add("text", { x: points('received_bytes')[index][0], y: height - 6,
        "text-anchor": index === 0 ? "start" : index === days.length - 1 ? "end" : "middle",
        'data-chart-date': day.day, 'data-refresh-key': `chart-date-${day.day}` }, day.day.slice(5));
    });
    const xValues = points('received_bytes').map(([x]) => x);
    days.forEach((day, index) => {
      const start = index ? (xValues[index - 1] + xValues[index]) / 2 : left;
      const end = index === days.length - 1 ? width - right : (xValues[index] + xValues[index + 1]) / 2;
      const label = `${day.day} · UTC · 接收 ${bytes(day.received_bytes)} · 发送 ${bytes(day.sent_bytes)} · 合计 ${bytes(day.received_bytes + day.sent_bytes)}`;
      const band = add('rect', { x: start, y: top, width: end - start, height: height - top - bottom,
        fill: 'currentColor', 'fill-opacity': selectedDay === day.day ? '.045' : '0', 'pointer-events': 'all',
        'data-chart-day': day.day, 'data-refresh-key': `chart-day-${day.day}`, title: label, role: 'button',
        'aria-label': label, tabindex: selectedDay === day.day || !selectedDay && index === 0 ? '0' : '-1' });
      const select = owner => {
        selectDay(owner.dataset.chartDay);
        owner.closest('svg').querySelectorAll('[data-chart-day]').forEach(item => {
          item.setAttribute('fill-opacity', item === owner ? '.045' : '0'); item.setAttribute('tabindex', item === owner ? '0' : '-1');
        });
      };
      listen(band, 'pointerenter', event => select(event.currentTarget));
      listen(band, 'focus', event => select(event.currentTarget));
      listen(band, 'pointerleave', event => {
        if (document.activeElement === event.currentTarget) return;
        selectDay(''); event.currentTarget.setAttribute('fill-opacity', '0');
      });
      listen(band, 'pointerup', event => {
        event.currentTarget.focus({ preventScroll: true });
        currentTheme('analytics')?.motion?.tooltip?.(event.currentTarget);
      });
      listen(band, 'keydown', event => {
        const items = [...event.currentTarget.closest('svg').querySelectorAll('[data-chart-day]')], current = items.indexOf(event.currentTarget);
        const next = ({ ArrowLeft: Math.max(0, current - 1), ArrowRight: Math.min(items.length - 1, current + 1), Home: 0, End: items.length - 1 })[event.key];
        if (next != null) {
          event.preventDefault(); items[next].focus({ preventScroll: true });
          currentTheme('analytics')?.motion?.tooltip?.(items[next]);
        } else if (['Enter', ' '].includes(event.key)) { event.preventDefault(); currentTheme('analytics')?.motion?.tooltip?.(event.currentTarget); }
      });
    });
  }
  return svg;
}

export async function dashboardPage(ctx) {
  let month = ctx.state.data.dashboardMonth || utcMonth();
  const can = permission => ctx.can(permission);
  const readings = new Map();
  const states = new Map();
  const requests = new Map();
  const finite = value => typeof value === "number" && Number.isFinite(value) && value >= 0;
  const sampling = muted("正在读取资源采样");
  sampling.setAttribute("role", "status");
  const resourceGrid = node("div", { className: "a-dashboard-resources" });
  const networkMetrics = node('div', {className:'a-dashboard-network'});
  const stat = (title, value, details) => node("div", { className: "a-stat nm-stat", "data-refresh-key": title, title:details },
    muted(title), node("strong", {}, value));
  const overviewGrid = node('div', { className: 'a-ops-stats a-panel-stats a-summary-strip' });
  function paintMetrics() {
    const m = readings.get("metrics") || {};
    const valid = kind => panelMetricUsage(m, kind) !== null;
    const percent = kind => valid(kind) ? `${panelMetricUsage(m, kind).toFixed(1)}%` : "—";
    const capacity = kind => valid(kind) ? `已用 ${bytes(m[`${kind}_used_bytes`])} / ${bytes(m[`${kind}_total_bytes`])}` : "本次采样不可用";
    const network = m.network_available && finite(m.network_rx_bps) && finite(m.network_tx_bps);
    const meter = (title, kind, detail) => node('div', { className: 'a-stat', 'data-refresh-key': title },
      node('div', { className: 'a-stat-heading' }, muted(title)), node('strong', {}, percent(kind)),
      metricTrack(parseFloat(percent(kind)), valid(kind)), muted(detail));
    patch(resourceGrid, node('div', {className:'a-dashboard-resources'},
      meter("CPU 使用率", 'cpu', valid("cpu") ? "全部逻辑核心平均值" : "本次采样不可用"),
      meter("内存使用率", 'memory', capacity("memory")), meter("根目录磁盘", 'disk', capacity("disk"))));
    patch(networkMetrics, node('div', {className:'a-dashboard-network'}, [['rx','接收'], ['tx','发送']].map(([key,label]) =>
      node('span', {'data-refresh-key':`网络${label}速率`}, label, node('strong', {}, network ? `${bytes(m[`network_${key}_bps`])}/s` : '—'),
        muted(`累计 ${m.network_available && finite(m[`network_${key}_bytes`]) ? bytes(m[`network_${key}_bytes`]) : '—'}`)))));
    const time = Date.parse(m.collected_at);
    const collected = Number.isFinite(time) && time > 0;
    const stale = collected && Date.now() - time > 15000;
    sampling.textContent = states.get("metrics") === "denied" ? "资源查看权限已变化" : states.get("metrics") === "failed" ? (collected ? "刷新失败 · 保留上次采样" : "资源读取失败 · 自动重试中") : !collected ? "尚无有效采样" : stale ? `采样已过期 · ${date(m.collected_at)}` : `最近采样 ${date(m.collected_at)}`;
  }
  const host = can("panel-metrics.read") && section("面板运行资源",
    resourceGrid, stack(sampling, networkMetrics));
  if (host) host.querySelector("h2").title = "容器部署仅反映容器可见的资源范围";
  const businessState = muted("正在读取业务状态");
  businessState.setAttribute("role", "status");
  const overviewCard = node('section', {className:'a-dashboard-overview', 'aria-label':'运行概况'}, overviewGrid, businessState);
  const nodeTable = table(["节点", "运行内核", "状态"], [], { label: "节点运行状态", emptyText: "尚未添加可访问的节点", paginate: 4, rowKey: row => row[0].getAttribute("href") });
  const nodes = can("agents.read") && section("节点运行状态", nodeTable, actions(link("管理节点", "#node-settings")));
  const plot = responsiveChart([], ctx.signal);
  const trafficSummary = (receive, sent, caption = '接收与发送合计') => node('div', { className: 'a-stat', 'data-refresh-key': '月累计流量' },
    node('div', { className: 'a-stat-heading' }, muted('月累计流量')), node('strong', {}, receive == null ? '—' : bytes(receive + sent)), muted(caption),
    node('div', { className: 'a-probe-network' }, stack(muted('累计接收'), node('b', {}, receive == null ? '—' : bytes(receive))), stack(muted('累计发送'), node('b', {}, sent == null ? '—' : bytes(sent)))));
  const trafficTotals = trafficSummary();
  const trafficState = muted("正在读取流量记录");
  const trafficPeriod = muted(`${month} · UTC`);
  const trafficTrends = actions();
  const trafficRanking = node('div', { className: 'a-form-grid', 'aria-label': '节点流量排行' });
  const monthField = field("月份（YYYY-MM UTC）", "traffic_month", month, {
    type: "text", size: 8, pattern: "\\d{4}-(0[1-9]|1[0-2])", maxlength: 7, placeholder: "YYYY-MM", required: true,
  });
  const monthInput = monthField.querySelector("input");
  const validMonth = value => /^\d{4}-(0[1-9]|1[0-2])$/.test(value) && value <= utcMonth();
  monthInput.addEventListener("input", () => monthInput.setCustomValidity(""));
  monthInput.addEventListener("change", () => {
    if (!monthInput.checkValidity() || !validMonth(monthInput.value)) {
      monthInput.setCustomValidity("请输入有效且不晚于当前月份的 UTC 月份。");
      monthInput.reportValidity();
      return;
    }
    monthInput.setCustomValidity("");
    month = monthInput.value;
    ctx.state.data.dashboardMonth = month;
    void read("traffic", query("/traffic-usage", { month }), true);
  });
  bindPreferenceFields(ctx, 'dashboard', [monthField], { restore: () => {
    if (!monthInput.checkValidity() || !validMonth(monthInput.value)) return;
    month = monthInput.value; ctx.state.data.dashboardMonth = month;
    void read('traffic', query('/traffic-usage', { month }), true);
  } });
  const detailTable = table(trafficDayColumns, [], { label: "每日流量明细", paginate: 10, rowKey: row => row[0] });
  const detailPeriod = muted("");
  let trafficDialog;
  const detailsButton = button("流量明细", () => {
    if (trafficDialog?.open) return;
    trafficDialog = ctx.dialog("流量明细", stack(detailPeriod, trafficTotals, trafficTrends, detailTable, actions(link("流量管理", "#traffic"))), { wide: true });
  });
  const trafficCard = can("traffic.read") && section("月度流量趋势", stack(
    node('div', {className:'a-card-body a-stack'}, plot, node("div", {className:"a-chart-meta"}, muted('实线 接收 · 虚线 发送'), trafficPeriod)),
    node('div', {className:'a-dashboard-ranking'}, node('div', {className:'a-card-head'}, node('h3', {}, '节点流量排行'), trafficState), trafficRanking)),
    actions(monthField,detailsButton));
  let businessPaint;
  let businessReady, finishBusiness;
  const queueBusiness = () => {
    if (businessPaint != null) return businessReady;
    businessReady = new Promise(resolve => { finishBusiness = resolve; });
    businessPaint = requestAnimationFrame(() => {
      businessPaint = null;
      try { if (ctx.current()) { paintBusiness(); paintRanking(); } }
      finally { finishBusiness(); }
    });
    return businessReady;
  };
  ctx.signal.addEventListener('abort', () => { cancelAnimationFrame(businessPaint); finishBusiness?.(); }, { once: true });
  function paintBusiness() {
    const overview = readings.get("overview") || {};
    const agents = orderNodesBySavedOrder(list(readings.get("agents")), readings.get("order")?.ids);
    const failed = [...states].filter(([key, state]) => key !== "metrics" && key !== "traffic" && ["failed", "denied"].includes(state));
    const waiting = ["overview", ...(can("agents.read") ? ["agents"] : [])].some(key => !readings.has(key) && (!states.has(key) || states.get(key) === "loading"));
    businessState.hidden = !waiting && !failed.length;
    businessState.textContent = waiting ? "正在读取业务状态" : failed.length ? "部分业务状态不可用 · 自动重试中" : "业务状态每 5 秒更新";
    const knownNodes = readings.has("overview") || readings.has("agents");
    const knownRuntime = readings.has('agents');
    const online = knownRuntime ? agents.filter(agent => agent.status === "online").length : knownNodes ? overview.agents_online ?? "—" : "—";
    const count = knownRuntime ? agents.length : knownNodes ? overview.agents ?? "—" : "—";
    const fleet = summarizeDashboardNodes(agents);
    patch(overviewGrid, node('div', { className: overviewGrid.className },
      stat('在线节点', [online, node('small', {className:'a-stat-total'}, ' / '+count)], knownNodes ? `离线 ${Math.max(0,count-online)}` : '正在读取节点状态'),
      can('agents.read') ? stat('运行内核', knownRuntime ? fleet.running : '—', knownRuntime ? `共 ${fleet.installed} 个已安装实例` : '正在读取实例状态') : stat('节点配置', overview.node_configs ?? '—', '当前获授权的节点配置'),
      can('traffic.read') && stat(month === utcMonth() ? '本月累计流量' : '所选月累计流量', trafficTotals.querySelector('strong')?.textContent || '—', trafficPeriod.textContent),
      stat('进行中任务', overview.tasks_pending ?? '—', `排队 ${overview.tasks_queued ?? '—'} · 执行中 ${overview.tasks_running ?? '—'}`)));
    if (readings.has("agents") || states.get("agents") === "denied") nodeTable.updateRows(agents.map(agent => {
      const engines = Object.entries(agent.runtime || {}).filter(([, runtime]) => runtime.installed)
        .map(([engine, runtime]) => [engine, runtime.version].filter(Boolean).join(' ')).join(' · ') || '—';
      return [
        node("a", { href: `#node-settings?agent=${pathID(agent.id)}`, title:`最近在线 ${date(agent.last_seen)}` }, nodeName(ctx, agent, agents)),
        node('span', {className:'a-ellipsis', title:engines}, engines), status(agent.status),
      ];
    }));
  }
  function paintTraffic() {
    const traffic = readings.get("traffic");
    if (traffic) {
      const days = aggregateDashboardTrafficDays(traffic.days, traffic.month).filter(day => day.day <= new Date().toISOString().slice(0, 10));
      const summary = summarizeDashboardTraffic(days, traffic.month);
      trafficPeriod.textContent = `${traffic.month} · UTC`;
      detailPeriod.textContent = `${traffic.month} · UTC`;
      const totals = (direction) => list(traffic.days).reduce((sum, row) => sum + dashboardMonthBytes(row, traffic.month, direction), 0);
      const receive = totals('received'), sent = totals('sent');
      const crossesMonth = days.some(day => day.undated_since && !day.undated_since.startsWith(traffic.month));
      patch(trafficTotals, trafficSummary(receive, sent, crossesMonth ? '仅含可归属本月的流量' : undefined));
      patch(trafficTrends, actions(muted(summary.isCurrentMonth ? `UTC 今日 ${bytes(summary.todayBytes)}` : "历史月份"),
        muted(`${days.some(day => day.undated_since) ? '已归日均值' : '日均'} ${summary.averageBytes == null ? "—" : bytes(summary.averageBytes)} · ${summary.elapsedDays} 天`),
        muted(`峰值日 ${summary.peakDay || "—"} · ${bytes(summary.peakBytes)}`)));
      detailTable.updateRows(trafficDayRows(days));
      plot.updateDays(days);
      paintRanking();
    } else if (states.get("traffic") === "denied") {
      trafficTotals.replaceChildren(); trafficTrends.replaceChildren(); trafficRanking.replaceChildren(); plot.updateDays([]); detailTable.updateRows([]);
    }
    detailsButton.disabled = !traffic;
    trafficState.textContent = states.get("traffic") === "denied" ? "流量查看权限已变化" : states.get("traffic") === "loading" ? "正在读取" : states.get("traffic") === "failed" ? (traffic ? "刷新失败 · 保留已有记录" : "流量读取失败 · 自动重试中") : traffic ? (list(traffic.days).length ? "" : "所选月份暂无流量记录") : "尚无流量记录";
  }
  function paintRanking() {
    const traffic = readings.get('traffic');
    if (!traffic) return;
    const agents = list(readings.get('agents'));
    const ranked = rankDashboardTraffic(traffic.days, traffic.month, undefined, agents.map(agent => agent.id)), total = ranked.reduce((sum, entry) => sum + entry.used, 0);
    patch(trafficRanking, node('div', { className: 'a-form-grid', 'aria-label': '节点流量排行' }, ranked.length ? ranked.slice(0, 3).map(entry =>
      node('div', { className: 'a-probe-meter', 'data-refresh-key': entry.agentID },
        node('div', { className: 'a-probe-meter-label' }, node('a', { href: `#traffic?agent=${pathID(entry.agentID)}` }, nodeName(ctx, agents.find(agent => agent.id === entry.agentID) || { id: entry.agentID, name: '关联节点' }, agents)), node('strong', {}, bytes(entry.used))),
        metricTrack(total ? entry.used / total * 100 : 0, true, false))) : muted('尚无按节点归集的流量记录')));
  }
  const reading = new Map();
  function read(key, path, force = false) {
    if (reading.has(key) && !force) return reading.get(key);
    const work = readResource(key, path, force);
    reading.set(key, work);
    void work.finally(() => { if (reading.get(key) === work) reading.delete(key); }).catch(() => {});
    return work;
  }
  async function readResource(key, path, force = false) {
    if (!ctx.current() || requests.has(key) && !force) return;
    requests.get(key)?.abort();
    const controller = new AbortController();
    requests.set(key, controller);
    if (!readings.has(key) || force) {
      states.set(key, "loading");
      if (key === "traffic") paintTraffic();
    }
    const requestedMonth = month;
    try {
      const value = await ctx.api(path, { signal: AbortSignal.any([ctx.signal, controller.signal]) });
      if (!ctx.current() || requests.get(key) !== controller) return;
      if (key === "traffic" && value.month !== requestedMonth) throw new Error("流量月份不匹配");
      readings.set(key, value); states.set(key, "ready");
    } catch (error) {
      if (!ctx.current() || requests.get(key) !== controller || error.name === "AbortError") return;
      if (error.status === 403) { readings.delete(key); states.set(key, "denied"); }
      else states.set(key, "failed");
    } finally {
      if (ctx.current() && requests.get(key) === controller) {
        requests.delete(key);
        if (key === "metrics") paintMetrics();
        else if (key === "traffic") { paintTraffic(); await queueBusiness(); }
        else await queueBusiness();
      }
    }
  }
  function refresh() {
    const sources = [["overview", "/overview"],
      ...(can("agents.read") ? [["agents", "/agents"]] : []),
      ...(can("agents.read") ? [["order", "/preferences/node-order"]] : []),
      ...(can("panel-metrics.read") ? [["metrics", "/panel-metrics"]] : []),
      ...(can("traffic.read") ? [["traffic", query("/traffic-usage", { month })]] : [])];
    return Promise.all(sources.map(([key, path]) => read(key, path)));
  }
  ctx.onRefresh(refresh);
  ctx.signal.addEventListener("abort", () => { requests.forEach(controller => controller.abort()); trafficDialog?.close(); }, { once: true });
  paintMetrics(); paintTraffic(); paintBusiness();
  void refresh();
  poll(ctx, refresh, 5000);
  const columns = node('div', { className: 'a-dashboard-columns' }, nodes, trafficCard);
  const page = stack(overviewCard, host, columns);
  page.classList.add('a-dashboard-page');
  return page;
}

function taskAgent(ctx, task, targetAgent) {
  if (!task.agent_id) return null;
  return (targetAgent?.id === task.agent_id && targetAgent) ||
    (ctx.can('agents.read') && ctx.state.data.taskAgents?.find(agent => agent.id === task.agent_id)) ||
    {id:task.agent_id, name:task.agent_id};
}

async function retryTask(ctx, task, control, agent) {
  if (!ctx.can('tasks.execute') || !taskRetryState(task).canRetry) return;
  const local = agent ? nodeDialogContext(ctx, agent) : ctx;
  const message = task.config_id
    ? `重试原任务关联的配置？${task.install_if_missing ? '仅缺少内核时安装稳定版。' : ''}配置已更新时请编辑后重试或重新部署。`
    : '重新执行此任务？请先核对原任务结果。';
  if (!await local.confirm(message, '重试任务') || !ctx.current()) return;
  await ctx.mutate(control, async () => {
    const result = await ctx.api(`/tasks/${pathID(task.id)}/retry`, {method:'POST',
      body:task.config_id ? {expected_config_version:task.config_version} : {}});
    if (!ctx.current()) return;
    ctx.announce('已提交重试任务');
    taskDetail(ctx, result.id, {targetAgent:agent});
  });
}

function taskEngine(task) {
  if (task.action === 'network-diagnostic') return '节点网络';
  if (task.action === 'panel-failure') return '面板';
  if (task.action === 'upgrade-agent') return 'QAgent';
  if (task.action === 'ip-quality') return 'IPQuality';
  if (['enable-bbr', 'disable-bbr', 'configure-tcp'].includes(task.action)) return 'BBR / TCP';
  return task.engine;
}

const taskTimeKey = task => JSON.stringify([task.id, task.status, task.created_at, task.started_at, task.finished_at]);

function taskContext(ctx, task, targetAgent, created) {
  if (task.action === "network-diagnostic") return stack(muted(`节点网络测量 · ${created}`),link("查看测量结果", `#network-tools?measurement=${pathID(task.id)}`));
  if (task.action === "panel-failure") return stack(muted(`面板操作 · ${created}`),muted("未进入 Agent 执行"));
  const agent = taskAgent(ctx, task, targetAgent);
  const source = coreSourceLabel(task.engine, task.core_version, task.core_source);
  return stack(actions(task.agent_id && nodeName(ctx, agent || {id:task.agent_id, name:task.agent_id}), muted(created), muted(task.id)),
    muted(task.attempt ? `第 ${task.attempt} 次执行` : '尚未开始'),
    muted(`${task.engine || '来源未返回内核'} · ${task.shared_instance ? `共享实例 ${task.shared_traffic_id || '来源未返回实例标识'}` : '主实例'}`),
    !task.config_id && task.core_version && muted(`内核版本 ${task.core_version}${source ? ` · ${source}` : ''}`),
    task.install_if_missing && muted('缺少时安装稳定版；已有内核保持版本'));
}

export function taskDetail(ctx, taskID, {title = "任务详情", targetAgent, matchesTask} = {}) {
  if (!ctx.can("tasks.read")) return;
  let task = {id:taskID,status:"loading",error:"",output:""};
  let diagnosticSignature = "";
  const captureTaskTimes = captureReadTimes();
  if (!ctx.current()) return;
  const state = muted("正在读取任务…"), failure = notice(diagnosticError(task.error || ""));
  const output = code("");
  output.hidden = !output.textContent;
  const diagnosis = stack();
  const previousAttempts = actions();
  const historyDialogs = new Set();
  let diagnosisSignature;
  function paintDiagnosis() {
    const value = taskRetryState(task).diagnostic;
    const signature = JSON.stringify(value);
    if (signature === diagnosisSignature) return;
    diagnosisSignature = signature;
    patch(diagnosis, stack(value && ["title", "advice", "rollback"].map(key => value[key] && muted(redactDiagnostic(value[key])))));
    diagnosis.hidden = !value;
  }
  paintDiagnosis();
  const timing = muted(taskTiming(task));
  const context = stack(table(['项目', '内容'], [['节点', '正在读取…'], ['执行对象', '正在读取…'], ['创建时间', '正在读取…']], { label: '任务信息', paginate: 0 }));
  const engineLabel = badge(taskEngine(task)), actionLabel = badge(actionName(task.action));
  const heading = actions(state, engineLabel, actionLabel);
  const errorSummary = () => {
    const text=(task.action === "panel-failure" ? `面板操作失败：${redactDiagnostic(task.error || "来源未返回具体原因")}` : diagnosticError(task.error || "")).split("\n")[0];
    return text.slice(0,300)+(text.length>300 ? "…" : "");
  };
  const content = stack(heading,
    context, timing, failure, diagnosis, previousAttempts, output);
  const box = ctx.dialog(title, content, { wide: true });
  box.classList.add("a-task-dialog");
  let reading = false;
  const controller = new AbortController();
  const signal = AbortSignal.any([ctx.signal, controller.signal]);
  const stop = () => { detailPoller.stop(); controller.abort(); };
  const active = () => ctx.current() && box.open;
  const refresh = button("刷新结果", () => void initialRead.load());
  refresh.addEventListener('mutationend', () => { refresh.disabled = task.status === 'denied'; });
  const retry = button('重试任务', event => retryTask(ctx, task, event.currentTarget, taskAgent(ctx, task, targetAgent)), {tone:'primary', hidden:true});
  const copy = button("复制日志", event => void ctx.mutate(event.currentTarget, async () => {
    await copyText([taskID, failure.textContent, output.textContent].filter(Boolean).join("\n\n"));
    ctx.announce("日志已复制");
  }));
  content.append(node('footer', {className:'a-actions a-ops-footer'}, refresh, copy, retry));
  function clearDetail(label, message) {
    for (const history of historyDialogs) history.close();
    previousAttempts.replaceChildren();
    output.textContent = ""; output.hidden = true;
    timing.textContent = ""; context.replaceChildren();
    state.textContent = label; heading.replaceChildren(state);
    failure.textContent = message;
    task = {status:"denied"}; refresh.disabled = true; copy.disabled = true; retry.hidden = true;
    paintDiagnosis(); stop();
  }
  function requireMatch(candidate) {
    if (!matchesTask || matchesTask(candidate)) return;
    const message = "部署状态已变化，请重新核对当前端口的结果。";
    clearDetail("部署状态已变化", message);
    throw new Error(message);
  }
  async function read({ automatic = false } = {}) {
    if (reading || !active()) return;
    reading = true;
    try {
      if (task.status !== "loading") requireMatch(task);
      // Completed output is immutable until its task metadata changes. Keep
      // independently authorizing this resource without transferring its log.
      const terminal = ['succeeded', 'failed', 'canceled'].includes(task.status);
      if (automatic && terminal) {
        const state = await ctx.api(`/tasks/${pathID(taskID)}?view=status`, { signal });
        if (!active()) return;
        requireMatch(state);
        if (diagnosticSignature && ['status', 'attempt', 'finished_at', 'error'].every(key => state[key] === task[key])) {
          const error = errorSummary();
          if (failure.textContent !== error) failure.textContent = error;
          return;
        }
      }
      const latest = await ctx.api(`/tasks/${pathID(taskID)}`, { signal });
      if (!active()) return;
      requireMatch(latest);
      task = latest;
      const timeKey = taskTimeKey(task);
      if (!automatic) captureTaskTimes([]);
      const observedAt = captureTaskTimes([timeKey]).get(timeKey);
      const engine = taskEngine(task) || "", action = actionName(task.action) || "", duration = taskTiming(task, observedAt);
      retry.toggleAttribute("hidden", !ctx.can("tasks.execute") || !taskRetryState(task).canRetry);
      if (engineLabel.textContent !== engine) engineLabel.textContent = engine;
      if (actionLabel.textContent !== action) actionLabel.textContent = action;
      if (timing.textContent !== duration) timing.textContent = duration;
      patch(context, taskContext(ctx, task, targetAgent, date(task.created_at, {now:observedAt})));
      paintDiagnosis();
      const next = status(task.status);
      if (state.textContent !== next.textContent) { state.textContent = next.textContent; state.className = next.className; }
      const error = errorSummary();
      if (failure.textContent !== error) failure.textContent = error;
      let text = redactDiagnostic(task.output);
      const signature = JSON.stringify([task.status,task.attempt,task.finished_at]);
      if (["succeeded","failed","canceled"].includes(task.status) && diagnosticSignature !== signature) {
        const diagnostic = await ctx.api(`/tasks/${pathID(taskID)}/diagnostics`, {signal});
        if (!active()) return;
        requireMatch(task);
        const metadata = diagnostic.attempts || [];
        const attempts = [{...metadata.find(item=>item.attempt===task.attempt),attempt:task.attempt,error:diagnostic.error,output:diagnostic.output,source:diagnostic.source}];
        previousAttempts.replaceChildren(...metadata.filter(item=>item.attempt!==task.attempt).map(item=>button(`查看第 ${item.attempt} 次记录`, event=>void ctx.mutate(event.currentTarget,async()=>{
          const previous=await ctx.api(`/tasks/${pathID(taskID)}/diagnostics?attempt=${item.attempt}`,{signal});
          if (!active()) return;
          requireMatch(task);
          const detail=[`领取次数：${item.attempt}`,`来源：${previous.source}`,previous.error,previous.output].filter(Boolean).join("\n\n");
          const history=ctx.dialog(`任务记录 · 第 ${item.attempt} 次`,stack(code(detail),actions(button("复制诊断",event=>void ctx.mutate(event.currentTarget,()=>copyText(detail))))),{wide:true});
          history.classList.add('a-task-dialog');
          historyDialogs.add(history);
          history.addEventListener('close',()=>historyDialogs.delete(history),{once:true});
          box.addEventListener('close',()=>history.close(),{once:true});
        }))));
        text = [diagnostic.occurrences>1 && `发生次数：${diagnostic.occurrences} · 最近发生：${date(diagnostic.last_failure_at)}`,
          diagnostic.retry_of && `重试来源：${diagnostic.retry_of}`,
          ...attempts.map(item => [task.action!=="panel-failure" && `执行尝试：${item.attempt}`,
            item.executed_attempt>0 && item.executed_attempt!==item.attempt && `Agent 返回此前第 ${item.executed_attempt} 次领取时的执行结果；本次为重传核对。`,
            item.source==="legacy-agent" && "历史或旧 Agent 记录：来源未提供完整性信息；已丢失的内容无法恢复。",
            item.error && `错误详情\n${redactDiagnostic(item.error)}`,item.output && `相关输出\n${redactDiagnostic(item.output)}`].filter(Boolean).join("\n\n"))].filter(Boolean).join("\n\n");
        diagnosticSignature = signature;
      } else if (diagnosticSignature === signature) text = output.textContent;
      if (output.textContent !== text) {
        const follow = output.scrollHeight-output.scrollTop-output.clientHeight<24;
        const selection = getSelection(), previous = output.firstChild;
        const selected = previous?.nodeType === Node.TEXT_NODE && selection?.anchorNode === previous && selection.focusNode === previous
          ? [selection.anchorOffset, selection.focusOffset] : null;
        // A completed receipt adds diagnostic context before the live output.
        // Keep the selected output text selected when that prefix is inserted.
        const selectionShift = selected && previous.data ? Math.max(0, text.indexOf(previous.data)) : 0;
        if (previous?.nodeType === Node.TEXT_NODE) previous.data = text;
        else output.textContent = text;
        if (selected && output.firstChild) selection.setBaseAndExtent(output.firstChild, Math.min(selected[0] + selectionShift, text.length), output.firstChild, Math.min(selected[1] + selectionShift, text.length));
        output.hidden = !text;
        if(follow)output.scrollTop=output.scrollHeight;
      }
    } catch (error) {
      if (active() && [403, 404].includes(error.status)) clearDetail("无权读取", "无权读取此任务。");
      throw error;
    } finally { reading = false; }
  }
  // Terminal receipts still reauthorize access; this detail cadence is independent
  // of the account's task-list refresh preference.
  const detailPoller = createPoller({
    isActive: () => active() && task.status !== 'denied', coalesce: false, delay: () => 2000,
    async run() {
      try { if (!document.hidden) await read({ automatic: true }); }
      catch (error) { if (active() && error.name !== 'AbortError') failure.textContent = error.message; }
    },
  });
  box.addEventListener("close", () => { stop(); ctx.signal.removeEventListener("abort", stop); }, {once:true});
  ctx.signal.addEventListener("abort", stop, {once:true});
  const initialRead = readRegion(dialogContext(ctx, box), '任务详情', () => read(), () => {});
  content.prepend(initialRead.element);
  void initialRead.load().finally(() => detailPoller.start());
}

export async function tasksPage(ctx) {
  const defaultPageSize = () => {
    const value = ctx.state.data.settings?.task_page_size;
    return panelSettingOptions.task_page_size.includes(value) ? value : panelDefaults.task_page_size;
  };
  const filters = ctx.state.data.taskFilters || { limit: String(defaultPageSize()) };
  let settingsLoadedAt = ctx.state.data.settings ? Date.now() : -Infinity;
  let preferencesAdopted = Boolean(ctx.state.data.settings || ctx.state.data.taskFilters), queryTouched = false;
  const pollDelay = () => {
    const value = ctx.state.data.settings?.task_poll_interval_ms;
    return panelSettingOptions.task_poll_interval_ms.includes(value) ? value : panelDefaults.task_poll_interval_ms;
  };
  let readSequence = 0, filtering = false;
  let agents = [], agentsLoadedAt = -Infinity, lastTasks = [], agentsPending, agentsVerified = false;
  const agentField = resourceField('节点', 'agent_id', filters.agent_id || '', { options: [['', '全部节点'], ...(filters.agent_id ? [[filters.agent_id, filters.agent_id]] : [])] });
  const agentPicker = agentField.querySelector('select');
  let agentSignature;
  function syncAgents() {
    let selected = agentPicker.value;
    const choices = ctx.can('agents.read') ? agents : [...new Set(lastTasks.map(task => task.agent_id))].map(id => ({ id, name: id }));
    const unavailable = selected && agentsVerified && !choices.some(agent => agent.id === selected);
    if (unavailable) {
      selected = ''; agentPicker.value = ''; preferenceFields.save({ agent_id: '' });
      queueMicrotask(() => { if (ctx.current()) filter.requestSubmit(); });
    }
    const options = [['', '全部节点'], ...choices.map(agent => [agent.id, agent.name, agent.region_code, agent.labels?.region_code, agent.status])];
    if (selected && !choices.some(agent => agent.id === selected)) options.push([selected, selected]);
    const signature = JSON.stringify(options);
    if (signature === agentSignature) return;
    if (!unavailable && selectMenuOpen(agentPicker)) {
      const available = new Set(options.map(([id]) => id));
      if ([...agentPicker.options].every(option => available.has(option.value))) return;
    }
    agentPicker.replaceChildren(agentPicker.querySelector('button'), ...options.map(([value, label, , , status]) => node('option', { value, 'data-status':status }, value ? nodeName(ctx, choices.find(item => item.id === value) || {id:value, name:label}) : label)));
    agentPicker.value = selected;
    agentSignature = signature;
  }
  const filter = autoFilter(ctx, [
    node("div", { className: "a-form-grid" },
      field("状态", "status", filters.status || "", { options: [["", "全部"], ["pending", "准备中"], ["running", "执行中"], ["succeeded", "成功"], ["failed", "失败"], ["canceled", "已取消"]] }),
      agentField,
      field("操作", "action", filters.action || "", { options: [["", "全部操作"], ...taskFilterActions.map(action => [action, actionName(action)])] }),
      field("条数", "limit", filters.limit ?? String(panelDefaults.task_page_size), { type: "number", min: 1, max: 500 })),
  ], async (values, _, request) => {
    const sequence = ++readSequence; filtering = true;
    try {
      const tasks = await request.api(query("/tasks", values));
      if (!request.current() || sequence !== readSequence) return;
      ctx.state.data.taskFilters = values; draw(tasks);
    } finally { if (sequence === readSequence) filtering = false; }
  }, () => ({ status: "", agent_id: "", action: "", limit: String(defaultPageSize()) }));
  filter.classList.add('a-task-filters', 'a-summary-toolbar');
  const preferenceFields = bindPreferenceFields(ctx, 'tasks', [filter], { restore: () => {
    preferencesAdopted = true; queryTouched = true;
    ctx.state.data.taskFilters = Object.fromEntries(new FormData(filter));
    filter.requestSubmit();
  } });
  filter.addEventListener('reset', () => queueMicrotask(() => preferenceFields.save(Object.fromEntries(new FormData(filter)))));
  filter.addEventListener('input', () => { queryTouched = true; });
  filter.addEventListener('change', () => { queryTouched = true; });
  const statusChoices = [['', '全部'], ['running', '执行中', 'warn'], ['succeeded', '成功', 'ok'], ['failed', '失败', 'bad']];
  const stats = summaryStrip(statusChoices, key => {
    filter.elements.status.value = key;
    filter.elements.status.dispatchEvent(new Event('change', {bubbles:true}));
  });
  stats.update({}, filter.elements.status.value);
  filter.prepend(stats.element);
  let expanded = '';
  const captureTaskTimes = captureReadTimes();
  const failureRow = row => {
    if (expanded !== row.taskID || row.task.status !== 'failed') return null;
    const receipt = redactDiagnostic(row.task.error || row.task.output || '来源未返回错误摘要');
    return node('tr', {className:'a-ops-detail-row','data-refresh-key':row.taskID + '-receipt'},
      node('td', {colspan:6}, stack(actions(node('strong', {}, '失败回执'), muted(row.taskID),
        button('复制日志', event => ctx.mutate(event.currentTarget, () => copyText(receipt)))), code(receipt))));
  };
  const results = node("div");
  const taskTable = table(["任务", "节点", "执行对象", "状态", "创建时间", "操作"], [], {
    label: "任务", rowKey: row => row.taskID, afterRow:failureRow, paginate:12,
    columnWidths:['14%','20%','12%','20%','21%','13%'],
  });
  taskTable.classList.add('a-task-table');
  results.append(taskTable);
  function editRetry(task) {
    const agent = taskAgent(ctx, task);
    return preparedDialog(agent ? nodeDialogContext(ctx,agent) : ctx, '编辑后重试', ['当前配置'], local => editRetryLoaded(local, task, ctx), { submit: '保存并重试' });
  }
  async function editRetryLoaded(ctx, task, parentContext) {
    const resource = await ctx.api(`/tasks/${pathID(task.id)}/retry-editor`);
    if (!ctx.current()) return;
    const { config } = resource;
    config.content = readableConfigSource(config.content, config.engine);
    const form = ctx.form([
      muted(`${config.name} · ${date(config.updated_at)}`),
      task.error && notice(diagnosticError(task.error)),
      config.agent_id && actions(link("在实时配置中编辑", `#live-config?agent=${pathID(config.agent_id)}&engine=${pathID(config.engine)}`)),
      node("div", { className: "a-editor" }, field("当前配置", "content", config.content, { multiline: 18, required: true, spellcheck: false })),
    ], `保存并重试${task.action === "deploy" ? "部署" : "校验"}`, async values => {
      if (!await ctx.confirm("保存当前修改并重新执行任务？部署会重启对应内核。", "保存并重试") || !ctx.current()) return;
      const result = await ctx.api(`/tasks/${pathID(task.id)}/edit-retry`, { method: "POST", body: { content: values.content, expected_version: config.version } });
      if (!ctx.current()) return;
      ctx.setDirty(false); box.close(); ctx.announce("配置已保存，重试任务已提交");
      await taskDetail(parentContext, result.task.id);
    });
    const syncDraft = () => ctx.setDirty(form.elements.content.value !== config.content);
    form.addEventListener("input", syncDraft);
    bindSourceEditorTools(ctx, form, () => config.engine, () => config.content, syncDraft, true);
    const box = ctx.dialog("编辑后重试", form, { wide: true });
    box.classList.add("a-task-dialog");
    box.onRequestClose = async () => {
      if (form.elements.content.value !== config.content && !await ctx.confirm("放弃未保存的配置修改？", "放弃更改") || !ctx.current()) return;
      ctx.setDirty(false); box.close();
    };
  }
  function draw(tasks) {
    lastTasks = list(tasks); syncAgents();
    const selected = filter.elements.status.value;
    stats.update(Object.fromEntries(statusChoices.map(([key]) => [
      key, selected && selected !== key ? null : lastTasks.filter(task => !key || key === task.status).length])), selected);
    if (!lastTasks.some(task => task.id === expanded && task.status === 'failed')) expanded = '';
    const timeKeys = lastTasks.map(taskTimeKey);
    const captured = captureTaskTimes(timeKeys);
    taskTable.updateRows(lastTasks.map((task, index) => Object.assign(() => {
      const retryState = taskRetryState(task);
      const canCancel = task.status === "pending" || (task.status === "running" && task.action === "network-diagnostic");
      const observedAt = captured.get(timeKeys[index]);
      const timing = taskTiming(task, observedAt), created = date(task.created_at, {now:observedAt});
      const [absolute, relative] = created.split(' · ');
      const creationTime = node('time', {className:'a-task-time a-record-line', datetime:task.created_at, title:created},
        node('span', {}, absolute), relative && muted(' · ' + relative));
      return [
        actionName(task.action), task.agent_id ? nodeName(ctx, agents.find(agent => agent.id === task.agent_id) || {id:task.agent_id, name:task.agent_id}, agents) : taskEngine(task) || "面板", taskEngine(task),
        node('div', {className:'a-task-status a-record-line', title:retryState.missingConfigVersion ? '缺少配置历史关联' : timing}, status(task.status), muted(timing)),
        creationTime,
        node('div', { className: 'a-actions', 'data-task-id': task.id }, button("详情", () => void ctx.mutate(null, () => taskDetail(ctx, task.id))), actionMenu('任务操作', [
          task.status === 'failed' && button('失败回执', () => {
            expanded = expanded === task.id ? '' : task.id; draw(lastTasks);
          }, {'aria-expanded':String(expanded === task.id)}),
          ctx.can("tasks.execute") && retryState.canRetry && button(task.config_id ? "重试配置" : "重试任务",
            event => retryTask(ctx, task, event.currentTarget, taskAgent(ctx, task)), { "data-retry": task.id }),
          ctx.can("tasks.execute") && retryState.canEditRetry &&
            (ctx.can("agent-config.write") || ctx.can("configs.write")) && button("编辑后重试", () => editRetry(task)),
          ctx.can("tasks.execute") && canCancel && button("取消", async event => {
            const control = event.currentTarget;
            const agent = taskAgent(ctx, task);
            if (!await (agent ? nodeDialogContext(ctx,agent) : ctx).confirm("取消此任务？已在节点执行的操作可能仍需核实结果。", "取消任务", {tone:"danger"}) || !ctx.current()) return;
            await ctx.mutate(control, async () => {
              await ctx.api(`/tasks/${pathID(task.id)}`, { method: "DELETE" });
              ctx.announce("已提交取消请求");
              draw(await ctx.api(query("/tasks", ctx.state.data.taskFilters || filters)));
            });
          }, { tone: "danger" })])),
      ];
    }, { taskID: task.id, task })));
  }
  async function refresh(signal) {
    if (filtering) return;
    const sequence = ++readSequence;
    try {
      const updateAgents = async () => {
        if (!ctx.can('agents.read')) { agents = []; agentsVerified = false; delete ctx.state.data.taskAgents; return; }
        if (Date.now() - agentsLoadedAt < 30000) return;
        if (agentsPending) return agentsPending;
        agentsPending = (async () => {
        try {
          const latest = await readOrderedNodes(ctx.api);
          if (!ctx.current()) return;
          agents = latest; agentsVerified = true; ctx.state.data.taskAgents = agents; syncAgents(); if (lastTasks.length) draw(lastTasks);
        } catch (error) {
          if (error.name === 'AbortError') throw error;
          if (!ctx.current()) return;
          if (error.status === 403) { agents = []; agentsVerified = false; delete ctx.state.data.taskAgents; }
        }
        agentsLoadedAt = Date.now();
        })().finally(() => { agentsPending = null; });
        return agentsPending;
      };
      const updateSettings = async () => {
        if (!ctx.can('settings.read') || Date.now() - settingsLoadedAt < 30000) return;
        try {
          const settings = await ctx.api('/settings');
          if (!ctx.current()) return;
          if (!preferencesAdopted) {
            preferencesAdopted = true;
            if (!queryTouched && !ctx.state.data.taskFilters && panelSettingOptions.task_page_size.includes(settings.task_page_size)) {
              filters.limit = filter.elements.limit.value = String(settings.task_page_size);
              filter.requestSubmit();
            }
          }
        }
        catch (error) { if (error.name === 'AbortError') throw error; }
        if (ctx.current()) settingsLoadedAt = Date.now();
      };
      void updateAgents().catch(() => {});
      void updateSettings().catch(() => {});
      const tasks = await ctx.api(query('/tasks', ctx.state.data.taskFilters || filters), {signal});
      if (!ctx.current() || sequence !== readSequence) return;
      draw(tasks);
    } catch (error) {
      if (!ctx.current() || sequence !== readSequence) return;
      if (error.status === 403) {
        error.message = `任务访问权限已变化，请重新读取。\n${error.message}`;
      }
      throw error;
    }
  }
  taskTable.setLoading(true);
  const initialRead = readRegion(ctx, '任务', refresh, () => {}, {view:taskTable, showInitial:false, clear:() => draw([])});
  initialRead.element.classList.add('a-refresh-feedback');
  void initialRead.load();
  ctx.onRefresh(() => { captureTaskTimes([]); return initialRead.load(); });
  poll(ctx, initialRead.load, pollDelay);
  return stack(filter, initialRead.element, section(null, results));
}

export async function quotaPage(ctx) {
  const invitations = quotaInvitations(ctx);
  const managedTable = table(["节点", "状态", "已授权用户", "已分配内核", "已用共享流量", "操作"], [], {
    label: "可管理的共享 Agent", rowKey: row => row.at(-1).dataset.sharingAgent, paginate:12,
  });
  const management = section("我管理的共享", managedTable);
  let sequence = 0;
  async function readManaged() {
    const expected = ++sequence;
    const managed = ctx.can("agents.read") ? (await readOrderedNodes(ctx.api)).filter(agent => agent.can_manage !== false && ctx.can("agents.manage", agent)) : [];
    if (!ctx.current() || sequence !== expected) return;
    const rows=[];
    for(let i=0;i<managed.length;i+=4){
      const batch=await Promise.all(managed.slice(i,i+4).map(async agent=>{
        let users='暂不可读', engines='暂不可读', used='暂不可读';
        try {
          const {shares}=await ctx.api('/agents/'+pathID(agent.id)+'/sharing',{signal:ctx.signal});
          const grants=list(shares), active=grants.filter(s=>s.enabled && s.status==='accepted');
          users=active.length ? active.map(s=>s.display_name || s.username).join('、') : '未授权';
          engines=[...new Set(active.flatMap(s=>list(s.engines)))].join('、') || '未分配';
          used=binaryBytes(grants.reduce((sum,s)=>sum+(s.used_bytes || 0),0));
        }catch(error){if(error.name==='AbortError')throw error;}
        return [nodeName(ctx,agent,managed),status(agent.status),users,engines,used,
          button('共享设置',()=>editAgentSharing(ctx,agent),{'data-sharing-agent':agent.id})];
      }));
      if(!ctx.current() || sequence!==expected)return;
      rows.push(...batch);
    }
    managedTable.updateRows(rows);
    management.hidden = !managed.length;
  }
  managedTable.setLoading(true);
  const managedRead = readRegion(ctx, '可管理的共享节点', readManaged, () => {}, {view:managedTable});
  void managedRead.load();
  ctx.onRefresh(() => Promise.all([invitations.refresh(), managedRead.load()]));
  const page=stack(invitations,managedRead.element,management);
  page.classList.add("a-quota-page");return page;
}

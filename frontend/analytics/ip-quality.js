import { beginRead } from './loading.js';
import { bindPreferenceFields } from "./preferences.js";
import { patch } from "./live-dom.js";
import { selectMenuOpen } from "./resource-picker.js";
import { captureReadTimes, panelTimeZone } from "./appearance.js";
import { nodeName, nodeDialogContext } from "./node-region.js";
import { createIPQualityController } from "../modules/ip-quality-controller.js";
import { ipQualityLatest, ipQualityToday, ipQualityReportRecord, ipQualityBlockReason, ipQualityFeature, ipQualityNodeList, ipQualityTiming, ipQualityStatusName } from "../modules/ip-quality-model.js";
import { orderNodesBySavedOrder, savedNodeOrder } from "../modules/node-order.js";
import { node, button, actions, stack, grid, section, empty, badge, statusBadge, field, muted, list, pathID, notice, code } from "./ui.js";
import { date, status, taskDetail } from "./operations.js";

export function ipQualityPage(ctx) {
  let family = "all", familyTouched = false;
  let nodeOrder = savedNodeOrder(), lastSnapshot;
  const orderReady = ctx.api('/preferences/node-order').then(order => {
    if (ctx.current() && Array.isArray(order?.ids)) { nodeOrder = order.ids; if (lastSnapshot) draw(lastSnapshot); }
  }).catch(() => {});
  const navigation = node("nav", { hidden: true, className: "a-ipq-nodes", "aria-label": "检测节点" });
  const pendingReport = () => section('检测报告', node('div', {className:'a-card-body a-stack'},
    node('dl', {className:'a-traffic-facts'}, ['节点', '检测时间', '状态'].map(label => node('div', {}, node('dt', {}, label), node('dd', {}, node('i', {className:'a-skeleton', 'aria-hidden':'true'}))))),
    node('div', {className:'a-report-placeholder', 'aria-hidden':'true'})),
    actions(button('立即检测', () => {}, {disabled:true}), button('启用定时检测', () => {}, {disabled:true})));
  const results = node("div", { className: "a-ipq-detail a-stack" }, pendingReport());
  let nodeTouched = false, maskTouched = false, rawReport;
  const archiveStates = new Map();
  const captureReportTimes = captureReadTimes();
  let lastReadError = "";
  const dateField = field("检测日期", "date", "", { "aria-label": "检测日期", options: [["", "最新检测"]] });
  const select = dateField.querySelector("select");
  // While account preferences are loading, only request the masked rendition.
  const maskField = field("报告 IP 脱敏", "mask_ip", Boolean(ctx.preferences), { type: "checkbox", role: "switch" });
  maskField.title = "IPv4 保留前两段，IPv6 保留前三段";
  const mask = maskField.querySelector("input");
  mask.addEventListener("change", () => {
    maskTouched = true;
    ctx.preferences?.patch("ip-quality", { mask_ip: mask.checked });
    if (lastSnapshot) draw(lastSnapshot);
  });
  const reset = button("重置", () => { select.value = ""; preferenceFields.save({ date: "" }); void readReport(ipQualityLatest); });
  const filter = node("form", { className: "a-stack a-filter-form a-auto-filter a-ipq-filter a-compact-filters", onsubmit(event) {
    event.preventDefault(); void readReport(select.value || ipQualityLatest);
  } }, node("fieldset", { className: "a-form-fields a-stack" }, dateField), maskField, actions(reset));
  select.addEventListener("change", () => void readReport(select.value || ipQualityLatest));
  const state = {
    get data() { return ctx.state.data; },
    get route() { return ctx.current() ? "ip-quality" : ""; },
    navigationEpoch: 0, routeSignal: ctx.signal,
  };
  state.data.ipQualityAgent ||= state.data.ipQualityNode;
  let dismissOperation;
  function notify(message, tone) {
    dismissOperation?.();
    dismissOperation = ctx.announce(message, tone);
  }
  async function confirmAction(message, label, agent, enabled) {
    const daily = enabled !== undefined;
    const dialog = { title: daily ? "每日 IP 检测" : label, fixedFooter: true };
    if (enabled === false) return ctx.confirm(node("p", {}, "关闭 ", nodeName(ctx, agent), " 的每日 IP 检测？"), label, dialog);
    const target = node("p", {}, nodeName(ctx, agent));
    if (!agent.features?.includes("ip-quality-options-v1")) {
      return ctx.confirm(stack(target, muted("升级 Agent 后可自定义参数并检测所有 IP。"), muted(message)), label, dialog);
    }
    const schedule = lastSnapshot.history?.schedules?.find(item => item.agent_id === agent.id);
    const saved = daily ? schedule?.options || {} : ctx.preferences?.get("ip-quality") || {};
    const family = field("地址族", "family", daily ? saved.family || 0 : saved.check_family || 0, {
      options: [["0", "自动（IPv4 / IPv6）"], ["4", "IPv4"], ["6", "IPv6"]],
    });
    const language = field("报告语言", "language", saved.language || "cn", { options: [["cn", "中文"], ["en", "英文"]] });
    const seconds = Number(saved.timeout_seconds) || 600;
    const durations = [...new Set([30, 60, 120, 180, 300, 600, seconds])].sort((a, b) => a - b);
    const timeout = field("单次超时", "timeout_seconds", seconds, {
      options: durations.map(value => [String(value), value % 60 ? `${value} 秒` : `${value / 60} 分钟`]),
    });
    const all = field("检测所有 IP", "all_ips", saved.all_ips, {type: "checkbox", role: "switch"});
    const toggle = all.querySelector("input");
    const hint = muted("");
    const update = () => { hint.textContent = toggle.checked ? "逐个检测 Agent 已验证的公网出口，总计最多 10 分钟。" : "检测默认出口。"; };
    toggle.addEventListener("change", update);
    update();
    const fields = stack(target, family, language, timeout, all,
      node("div", {}, hint, node("br"), muted("检测访问第三方服务，缺少依赖时自动安装，不上传报告。")));
    if (!await ctx.confirm(fields, label, dialog)) return false;
    return { all_ips: toggle.checked, family: Number(family.querySelector("select").value),
      language: language.querySelector("select").value, timeout_seconds: Number(timeout.querySelector("select").value) };
  }
  const controller = createIPQualityController({ state, timezone: panelTimeZone(), can: ctx.can, notify, confirmAction,
    saveOptions: options => ctx.preferences?.patch("ip-quality", { check_family: String(options.family),
      all_ips: options.all_ips, language: options.language, timeout_seconds: String(options.timeout_seconds) }),
    api: async (path, options = {}) => {
      const read = ctx.api(path, { ...options, body: typeof options.body === "string" ? JSON.parse(options.body) : options.body });
      return read;
    },
  }, draw);
  function readReport(date) {
    const finish = beginRead(ctx, '检测记录', results);
    const selection = date !== undefined && state.data.ipQualityDate !== undefined && date !== state.data.ipQualityDate;
    return controller.load(date, { selection }).finally(finish);
  }
  function draw(snapshot) {
    if (!ctx.current()) return;
    lastSnapshot = snapshot;
    const { history, date: selectedDate, timezone, loading: reading, readFailed, submitting, creating, editable } = snapshot;
    const error = readFailed ? history && snapshot.agents.length ? "读取失败，保留已有记录" : "检测记录读取失败，请刷新重试" : "";
    const message = error && [error, snapshot.error].filter(Boolean).join("：");
    if (message && message !== lastReadError) ctx.announce(message, "error");
    lastReadError = message;
    const available = snapshot.availableDates || [];
    const dates = selectedDate === ipQualityLatest || available.includes(selectedDate) ? available : [selectedDate, ...available];
    const signature = JSON.stringify(dates);
    const selectingDate = document.activeElement === select || selectMenuOpen(select);
    if (select.dataset.dates !== signature && !selectingDate) {
      select.replaceChildren(node("button", { type: "button", tabindex: "-1" }, node("selectedcontent")),
        node("option", { value: "" }, "最新检测"), ...dates.map(day => node("option", { value: day }, day)));
      select.dataset.dates = signature;
    }
    const dateValue = selectedDate === ipQualityLatest ? "" : selectedDate;
    if (!selectingDate && select.value !== dateValue) select.value = dateValue;
    select.toggleAttribute("disabled", !history && !dates.length);
    reset.toggleAttribute("disabled", !history && !dates.length);
    if (reading) filter.setAttribute("aria-busy", "true");
    else filter.removeAttribute("aria-busy");
    const canOperate = selectedDate === ipQualityLatest || selectedDate === ipQualityToday(new Date(), timezone);
    const records = list(history?.records), schedules = new Map(list(history?.schedules).map(schedule => [schedule.agent_id, schedule]));
    const byID = new Map(list(snapshot.agents).map(agent => [agent.id, agent]));
    const nodes = ipQualityNodeList(orderNodesBySavedOrder(list(snapshot.agents), nodeOrder), records, canOperate, state.data.ipQualityAgent,
      history ? "" : readFailed ? "读取失败" : "正在读取记录", selectedDate === ipQualityLatest);
    if (nodes.selected) state.data.ipQualityAgent = nodes.selected.id;
    patch(navigation, node("nav", { className: "a-ipq-nodes", "aria-label": "检测节点" }, nodes.items.map(item =>
      button(stack(nodeName(ctx, byID.get(item.id)), muted(item.note)), () => { nodeTouched = true; ctx.preferences?.patch('ip-quality', { agent: item.id }); controller.select(item.id); }, {
        className: "a-ipq-node", "data-refresh-key": item.id, "aria-pressed": String(item.id === nodes.selected?.id),
      }))));
    navigation.hidden = !nodes.items.length;
    const agent = nodes.selected;
    if (!agent) {
      rawReport?.box.close();
      if (!history && reading && !readFailed) {
        if (!results.querySelector('.a-report-placeholder')) results.replaceChildren(pendingReport());
        return;
      }
      const text = readFailed ? "检测记录读取失败，可刷新重试" : !history ? "正在读取检测记录…" :
        selectedDate === ipQualityLatest ? "暂无可检测的节点" : "所选日期暂无检测记录";
      patch(results, node("div", {className:"a-ipq-detail a-stack"}, section(null, empty(text))));
      return;
    }
    const record = records.find(record => record.agent_id === agent.id);
    const report = ipQualityReportRecord(record, selectedDate, timezone);
    const reason = !history ? "正在读取检测记录" : !canOperate ? "历史记录不能提交检测" : ipQualityBlockReason(agent, record);
    const blocked = readFailed ? "请先刷新检测记录" : reason;
    const pending = submitting?.has(agent.id);
    const tools = actions(
      canOperate && editable(agent) && button(creating?.has(agent.id) ? "任务创建中…" : "立即检测", () => void controller.runCheck(agent.id), { disabled: Boolean(blocked || pending), title: blocked, "data-ip-quality-run": agent.id }),
      canOperate && editable(agent) && button(schedules.get(agent.id)?.enabled ? "关闭定时检测" : "启用定时检测", () => void controller.setSchedule(agent.id, !schedules.get(agent.id)?.enabled), { "data-ip-quality-schedule": agent.id, "aria-pressed": String(Boolean(schedules.get(agent.id)?.enabled)), disabled: Boolean(!history || readFailed || pending || !schedules.get(agent.id)?.enabled && !agent.features?.includes(ipQualityFeature)) }),
      record?.task_id && ctx.can("tasks.read") && button("任务详情", () => void taskDetail(ctx, record.task_id)));
    const metadata = list(report?.archives);
    const multiple = new Set(metadata.filter(item => item.index > 0).map(item => item.family));
    const archives = metadata.map(archive => {
      const index = archive.index || 0;
      const title = `IPv${archive.family} 报告` + (multiple.has(archive.family) ? ` · ${index + 1}` : "");
      const key = `${report.task_id}:${archive.family}:${index}:${mask.checked}`;
      if (!archiveStates.has(key)) archiveStates.set(key, { failed: false, reload: 0 });
      const state = archiveStates.get(key);
      const link = `/api/v1/ip-quality/${pathID(report.task_id)}/archives/${archive.family}`;
      const maskQuery = (index ? `&index=${index}` : "") + (mask.checked ? "&mask_ip=true" : "");
      const preview = `${link}?layout=aligned${maskQuery}`;
      const update = (image, failed) => {
        if (!image.isConnected || !ctx.current()) return;
        if (failed && !state.failed) ctx.announce("报告图片加载失败，请重试。", "error");
        if (failed && !state.failed) void ctx.recordFailure?.(Object.assign(new Error(`报告图片加载失败：${agent.name} · IPv${archive.family} · ${report.task_id}；浏览器未提供具体网络或图片解码原因。`),{agentID:agent.id,resource:preview}), "IP 质量报告图片", "image_loading");
        state.failed = failed;
        if (!failed && image.naturalWidth && image.naturalHeight) {
          state.width = image.naturalWidth; state.height = image.naturalHeight;
          image.setAttribute("width", state.width); image.setAttribute("height", state.height);
        }
        const view = image.closest("section");
        if (!view) return;
        view.querySelector("[data-report-retry]").toggleAttribute("hidden", !failed);
      };
      const image = node("img", { src: state.reload ? `${preview}&reload=${state.reload}` : preview,
        width: state.width, height: state.height,
        alt: `${agent.name} ${title}`, loading: "lazy", className: "a-report-image",
        onerror: event => update(event.currentTarget, true), onload: event => update(event.currentTarget, false) });
      const retry = button("重新加载图片", event => {
        state.reload++;
        const image = event.currentTarget.closest("section").querySelector("img");
        update(image, false); image.src = `${preview}&reload=${state.reload}`;
      }, { "data-report-retry": "", hidden: !state.failed });
      const view = section(title, node("div", { className: "a-card-body" }, stack(
        node("a", { href: preview, target: "_blank", rel: "noopener noreferrer", "aria-label": `查看 ${title}原图`, title: "查看原图" }, image),
        retry)),
        node("a", { className: "a-button", href: `${link}?download=1${maskQuery}`, download: "" }, "下载报告"));
      view.dataset.family = String(archive.family);
      view.dataset.index = String(index);
      view.dataset.refreshKey = key;
      return view;
    });
    const reportDate = (report || record)?.finished_at || (report || record)?.created_at;
    const timeKey = JSON.stringify([agent.id, record?.task_id, record?.status, record?.created_at, record?.started_at, record?.finished_at, reportDate]);
    const observedAt = captureReportTimes([timeKey]).get(timeKey);
    const timing = ipQualityTiming(record, observedAt);
    const lifecycle = record && `${record.status === "pending" ? "排队中，等待 Agent 领取" : record.status === "running" ? "执行中" : ipQualityStatusName(record.status)}${timing ? ` · ${timing}` : ""}`;
    const reports = list(report?.result?.reports);
    const subject = byID.get(agent.id) || agent;
    const reportScope = JSON.stringify([agent.id, selectedDate]);
    const rawText = () => JSON.stringify(reports,null,2);
    if (rawReport?.box.open) {
      if (mask.checked || !report || rawReport.scope !== reportScope) {
        rawReport.output.textContent = '';
        rawReport.box.close();
      } else if (rawReport.taskID === report.task_id) {
        const text = rawText();
        const selection = window.getSelection();
        if (rawReport.output.textContent !== text && (selection.isCollapsed || !rawReport.output.contains(selection.anchorNode)))
          rawReport.output.textContent = text;
      }
    }
    if (reports.length) tools.append(button('原始报告', () => {
      if (mask.checked || !ctx.current()) return;
      const output = code(rawText());
      const box = nodeDialogContext(ctx,subject).dialog('原始报告', output, {wide:true});
      rawReport = {box, output, scope:reportScope, taskID:report.task_id};
      box.addEventListener('close', () => { if (rawReport?.box === box) rawReport = null; }, {once:true});
    }, {disabled:mask.checked, title:mask.checked ? '关闭报告 IP 脱敏后可查看原始 JSON' : ''}));
    const failures = list(report?.result?.failures);
    const partial = failures.length > 0 && report === record;
    const reasons = { timeout: "超时", mismatch: "出口已变化", failed: "检测失败", size: "报告过大" };
    const summary = section(nodeName(ctx, subject),
      node("div", { className: "a-card-body" }, stack(
        actions(canOperate && status(agent.status), partial ? statusBadge("部分失败", "warn") : record ? status(record.status) : statusBadge(!history ? "正在读取" : "尚未检测"), canOperate && statusBadge(schedules.get(agent.id)?.enabled ? "定时检测已启用" : "定时检测已关闭", schedules.get(agent.id)?.enabled ? "ok" : "")),
        record && muted(lifecycle),
        failures.map((failure, index) => muted(`${mask.checked ? `出口 ${index + 1}` : failure.ip} · ${reasons[failure.reason] || "检测失败"}`)),
        ["pending", "running"].includes(record?.status) && muted("检测可能需要数分钟，耗时受节点网络和探测源影响。"),
        (report || record) && actions(muted(report && report !== record ? "上次成功检测" : "检测时间"), node("time", { datetime: reportDate }, date(reportDate, {now:observedAt}))),
        reason && muted(reason), record?.error && notice(record.error),
        report && report !== record && muted(["pending", "running"].includes(record.status) ? "新检测进行中，保留上次成功报告" : "最新检测未成功，保留上次成功报告"),
        !archives.length && node("p", { className: "a-empty" }, report ? "该记录没有报告图片" : !history ? reading ? "正在读取检测记录…" : "检测记录读取失败，可刷新重试" : snapshot.recordsRemoved?.has(agent.id) ? "检测记录已移除" : record?.status === "succeeded" ? "检测已完成，暂无可用报告" : ["pending", "running"].includes(record?.status) ? "检测进行中，可在任务详情查看状态" : "暂无报告，可运行检测或切换日期查看记录"),
      )), tools);
    summary.dataset.ipQualityPanel = agent.id;
    const families = [...new Set(archives.map(panel => panel.dataset.family))].sort();
    const active = families.includes(family) ? family : 'all';
    const switcher = families.length > 1 && node('div', {className:'a-view-control', role:'group','aria-label':'报告协议'},
      ['all', ...families].map(key => button(key === 'all' ? '双栈总览' : 'IPv'+key, () => {
        familyTouched = true; family = key;
        ctx.preferences?.patch('ip-quality',{family:key}); draw(lastSnapshot);
      }, {'aria-pressed':String(key === active)})));
    const shownArchives = archives.filter(panel => active === 'all' || panel.dataset.family === active);
    patch(results, node("div", { className: "a-ipq-detail a-stack" }, summary, switcher,
      shownArchives.length > 1 ? grid(shownArchives) : shownArchives));
  }
  ctx.signal.addEventListener("abort", () => { rawReport?.box.close(); controller.dispose(); archiveStates.clear(); }, { once: true });
  ctx.onRefresh(() => { captureReportTimes([]); return readReport(); });
  const preferenceFields = bindPreferenceFields(ctx, 'ip-quality', [dateField], { restore: () => void readReport(select.value || ipQualityLatest) });
  void ctx.preferences?.ready().then(loaded => {
    if (!ctx.current()) return;
    const saved = ctx.preferences.get('ip-quality');
    if (!familyTouched && loaded) family = saved.family || 'all';
    if (!maskTouched && loaded) mask.checked = saved.mask_ip === true;
    if (!nodeTouched && Object.hasOwn(saved, 'agent')) state.data.ipQualityAgent = saved.agent;
    if (lastSnapshot) draw(lastSnapshot);
  });
  void readReport();
  return stack(filter, node("div", { className: "a-ipq-layout" }, navigation, results),
    node("p", { className: "a-muted" }, node("a", { href: "https://github.com/xykt/IPQuality", target: "_blank", rel: "noopener noreferrer" }, "xykt/IPQuality"), " · AGPL-3.0"));
}

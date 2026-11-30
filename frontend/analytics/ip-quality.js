import { bindPreferenceFields } from "./preferences.js";
import { patch } from "./live-dom.js";
import { nodeName, nodeDialogContext } from "./node-region.js";
import { createIPQualityController } from "../modules/ip-quality-controller.js";
import { ipQualityLatest, ipQualityToday, ipQualityReportRecord, ipQualityBlockReason, ipQualityFeature, ipQualityNodeList, ipQualityTiming, ipQualityStatusName, ipQualityEntries, ipQualityValue } from "../modules/ip-quality-model.js";
import { orderNodesBySavedOrder, savedNodeOrder } from "../modules/node-order.js";
import { node, button, actions, stack, grid, section, badge, field, muted, list, pathID, notice, code } from "./ui.js";
import { date, status, taskDetail } from "./operations.js";

// Prefixes follow the masked archive. Invalid report addresses remain hidden.
function maskedReportIP(address) {
  if (/^(?:\d{1,3}\.){3}\d{1,3}$/.test(address)) {
    const parts = address.split('.');
    return parts.every(part => Number(part) <= 255) ? parts.slice(0,2).join('.') + '.*.*' : '—';
  }
  if (!/^[0-9a-f:.]+$/i.test(address) || !address.includes(':')) return '—';
  let canonical;
  try { canonical = new URL('http://[' + address + ']').hostname.slice(1,-1); }
  catch { return '—'; }
  const mapped = /^::ffff:([0-9a-f]+):[0-9a-f]+$/.exec(canonical);
  if (mapped) {
    const first = parseInt(mapped[1],16);
    return `${first >>> 8}.${first & 255}.*.*`;
  }
  const [left,right=''] = canonical.split('::');
  const start = left ? left.split(':') : [], end = right ? right.split(':') : [];
  const groups = [...start, ...Array(8 - start.length - end.length).fill('0'), ...end];
  return groups.slice(0,3).join(':') + ':*:*:*:*:*';
}

export function ipQualityPage(ctx) {
  let family = "all", familyTouched = false;
  let nodeOrder = savedNodeOrder(), lastSnapshot;
  const orderReady = ctx.api('/preferences/node-order').then(order => {
    if (ctx.current() && Array.isArray(order?.ids)) { nodeOrder = order.ids; if (lastSnapshot) draw(lastSnapshot); }
  }).catch(() => {});
  const navigation = node("nav", { className: "a-ipq-nodes", "aria-label": "检测节点" });
  const pendingReport = () => section('检测报告', node('div', {className:'a-card-body a-stack'},
    node('dl', {className:'a-traffic-facts'}, ['节点', '检测时间', '状态'].map(label => node('div', {}, node('dt', {}, label), node('dd', {}, '正在读取…')))),
    node('div', {className:'a-report-placeholder', 'aria-hidden':'true'})),
    actions(button('立即检测', () => {}, {disabled:true}), button('启用定时检测', () => {}, {disabled:true})));
  const results = node("div", { className: "a-ipq-detail a-stack" }, pendingReport());
  let nodeTouched = false, maskTouched = false, rawReport;
  const archiveStates = new Map();
  const loading = muted("正在读取检测记录…");
  loading.setAttribute("role", "status");
  const dateField = field("检测日期", "date", "", { options: [["", "最新检测"]] });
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
  const reset = button("重置", () => { select.value = ""; preferenceFields.save({ date: "" }); void controller.load(ipQualityLatest); });
  const filter = node("form", { className: "a-stack a-filter-form a-auto-filter a-ipq-filter", onsubmit(event) {
    event.preventDefault(); void controller.load(select.value || ipQualityLatest);
  } }, node("fieldset", { className: "a-form-fields a-stack" }, dateField), maskField, actions(reset));
  select.addEventListener("change", () => void controller.load(select.value || ipQualityLatest));
  const state = {
    get data() { return ctx.state.data; },
    get route() { return ctx.current() ? "ip-quality" : ""; },
    navigationEpoch: 0, routeSignal: ctx.signal,
  };
  state.data.ipQualityAgent ||= state.data.ipQualityNode;
  const controller = createIPQualityController({ state, can: ctx.can, notify: ctx.announce, confirmAction: (message,label,agent) => nodeDialogContext(ctx,agent).confirm(message,label),
    api: async (path, options = {}) => {
      const read = ctx.api(path, { ...options, body: typeof options.body === "string" ? JSON.parse(options.body) : options.body });
      return read;
    },
  }, draw);
  function draw(snapshot) {
    if (!ctx.current()) return;
    lastSnapshot = snapshot;
    const { history, date: selectedDate, timezone, loading: reading, readFailed, submitting, creating, creationErrors, editable } = snapshot;
    loading.textContent = readFailed ? history ? "读取失败，保留已有记录" : "检测记录读取失败，请刷新重试" : reading ? "正在读取检测记录…" : "正在实时更新";
    loading.title = snapshot.error || "";
    const available = snapshot.availableDates || [];
    const dates = selectedDate === ipQualityLatest || available.includes(selectedDate) ? available : [selectedDate, ...available];
    const signature = JSON.stringify(dates);
    if (select.dataset.dates !== signature && document.activeElement !== select) {
      select.replaceChildren(node("button", { type: "button", tabindex: "-1" }, node("selectedcontent")),
        node("option", { value: "" }, "最新检测"), ...dates.map(day => node("option", { value: day }, day)));
      select.dataset.dates = signature;
    }
    if (document.activeElement !== select) select.value = selectedDate === ipQualityLatest ? "" : selectedDate;
    select.disabled = !history && !dates.length; reset.disabled = !history && !dates.length;
    filter.toggleAttribute("aria-busy", Boolean(reading));
    const canOperate = selectedDate === ipQualityLatest || selectedDate === ipQualityToday();
    const records = list(history?.records), schedules = new Map(list(history?.schedules).map(schedule => [schedule.agent_id, schedule]));
    const byID = new Map(list(snapshot.agents).map(agent => [agent.id, agent]));
    const nodes = ipQualityNodeList(orderNodesBySavedOrder(list(snapshot.agents), nodeOrder), records, canOperate, state.data.ipQualityAgent,
      history ? "" : readFailed ? "读取失败" : "正在读取记录", selectedDate === ipQualityLatest);
    if (nodes.selected) state.data.ipQualityAgent = nodes.selected.id;
    patch(navigation, node("nav", { className: "a-ipq-nodes", "aria-label": "检测节点" }, nodes.items.map(item =>
      button(stack(nodeName(ctx, byID.get(item.id)), muted(item.note)), () => { nodeTouched = true; ctx.preferences?.patch('ip-quality', { agent: item.id }); controller.select(item.id); }, {
        className: "a-ipq-node", "data-refresh-key": item.id, "aria-pressed": String(item.id === nodes.selected?.id),
      }))));
    const agent = nodes.selected;
    if (!agent) {
      rawReport?.box.close();
      if (!history && reading && !readFailed) { if (!results.querySelector('.a-card')) results.replaceChildren(pendingReport()); return; }
      results.replaceChildren(node("p", { className: "a-empty" }, !history ? readFailed ? "检测记录读取失败，可刷新重试" : "正在读取检测记录…" : selectedDate === ipQualityLatest ? "暂无可检测的节点" : "所选日期暂无检测记录"));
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
    const archives = list(report?.archives).map(archive => {
      const key = `${report.task_id}:${archive.family}:${mask.checked}`;
      if (!archiveStates.has(key)) archiveStates.set(key, { failed: false, reload: 0 });
      const state = archiveStates.get(key);
      const link = `/api/v1/ip-quality/${pathID(report.task_id)}/archives/${archive.family}`;
      const maskQuery = mask.checked ? "&mask_ip=true" : "";
      const preview = `${link}?layout=aligned${maskQuery}`;
      const update = (image, failed) => {
        if (failed && !state.failed) void ctx.recordFailure?.(Object.assign(new Error(`报告图片加载失败：${agent.name} · IPv${archive.family} · ${report.task_id}；浏览器未提供具体网络或图片解码原因。`),{agentID:agent.id,resource:preview}), "IP 质量报告图片", "image_loading");
        state.failed = failed;
        if (!failed && image.naturalWidth && image.naturalHeight) {
          state.width = image.naturalWidth; state.height = image.naturalHeight;
          image.setAttribute("width", state.width); image.setAttribute("height", state.height);
        }
        const view = image.closest("section");
        if (!view) return;
        view.querySelector("[role=alert]").textContent = failed ? "报告图片加载失败，请重试。" : "";
        view.querySelector("[data-report-retry]").hidden = !failed;
      };
      const image = node("img", { src: state.reload ? `${preview}&reload=${state.reload}` : preview,
        width: state.width, height: state.height,
        alt: `${agent.name} IPv${archive.family} 检测报告`, loading: "lazy", className: "a-report-image",
        onerror: event => update(event.currentTarget, true), onload: event => update(event.currentTarget, false) });
      const retry = button("重新加载图片", event => {
        state.reload++;
        const image = event.currentTarget.closest("section").querySelector("img");
        update(image, false); image.src = `${preview}&reload=${state.reload}`;
      }, { "data-report-retry": "", hidden: !state.failed });
      const view = section(`IPv${archive.family} 报告`, node("div", { className: "a-card-body" }, stack(
        node("a", { href: preview, target: "_blank", rel: "noopener noreferrer", "aria-label": `查看 IPv${archive.family} 报告原图`, title: "查看原图" }, image),
        notice(state.failed ? "报告图片加载失败，请重试。" : "", "error"), retry)),
        node("a", { className: "a-button", href: `${link}?download=1${maskQuery}`, download: "" }, "下载报告"));
      view.dataset.family = String(archive.family);
      view.dataset.refreshKey = key;
      return view;
    });
    const timing = ipQualityTiming(record);
    const lifecycle = record && `${record.status === "pending" ? "排队中，等待 Agent 领取" : record.status === "running" ? "执行中" : ipQualityStatusName(record.status)}${timing ? ` · ${timing}` : ""}`;
    const reports = list(report?.result?.reports);
    const subject = byID.get(agent.id) || agent;
    const reportKey = JSON.stringify([agent.id,report?.task_id,selectedDate]);
    const rawText = () => JSON.stringify(reports,null,2);
    if (rawReport?.box.open) {
      if (mask.checked || !reports.length || rawReport.key !== reportKey) {
        rawReport.output.textContent = '';
        rawReport.box.close();
      } else {
        const text = rawText();
        if (rawReport.output.textContent !== text) rawReport.output.textContent = text;
      }
    }
    const facts = (title, pairs) => node('section', {className:'a-ipq-facts'},
      node('h3', {}, title), node('dl', {className:'a-traffic-facts'}, pairs.map(([label,value]) =>
        node('div', {}, node('dt', {}, label), node('dd', {}, value)))));
    const summaries = reports.map((item,index) => {
      const address = String(item.Head?.IP || '');
      const maskedAddress = maskedReportIP(address);
      const family = maskedAddress.includes('*.*') ? 'IPv4' : address.includes(':') ? 'IPv6' : 'IPv4';
      const heading = node('header', {className:'a-card-head'}, node('h2', {}, family),
        node('code', {}, mask.checked ? maskedAddress : address));
      const attrs = {className:'a-card a-ipq-report','data-family':family.slice(-1),'data-refresh-key':reportKey + '-' + index};
      const media = ipQualityEntries(item.Media), scores = ipQualityEntries(item.Score);
      // Only renderer-owned labels, numeric counts and the validated prefix
      // enter the masked card. Free-form provider data stays in the archive.
      if (mask.checked) return node('section',attrs,heading,
        facts('检测项目', [['流媒体与 AI 解锁', `${media.length} 项`], ['风控数据库', `${scores.length} 个来源`]]));
      return node('section',attrs,heading,
        item.Info && muted([item.Info.ASN && `AS${String(item.Info.ASN).replace(/^AS/i,'')}`, item.Info.Organization, item.Info.City?.Name, item.Info.Region?.Name].filter(Boolean).join(' · ')),
        grid(facts('流媒体与 AI 解锁', media.map(([provider,value]) => [provider, typeof value === 'object' && value
          ? [ipQualityValue(value.Status),value.Type,value.Region].filter(Boolean).join(' · ') : ipQualityValue(value)])),
          facts('风控数据库评分', scores.map(([provider,value]) => [provider,ipQualityValue(value)]))));
    });
    if (reports.length) tools.append(button('原始报告', () => {
      if (mask.checked || !ctx.current()) return;
      const output = code(rawText());
      const box = nodeDialogContext(ctx,subject).dialog('原始报告', output, {wide:true});
      rawReport = {box, output, key:reportKey};
      box.addEventListener('close', () => { if (rawReport?.box === box) rawReport = null; }, {once:true});
    }, {disabled:mask.checked, title:mask.checked ? '关闭报告 IP 脱敏后可查看原始 JSON' : ''}));
    const summary = section(nodeName(ctx, subject),
      node("div", { className: "a-card-body" }, stack(
        actions(canOperate && status(agent.status), record ? status(record.status) : badge(!history ? "正在读取" : "尚未检测"), canOperate && badge(schedules.get(agent.id)?.enabled ? "定时检测已启用" : "定时检测已关闭")),
        record && muted(lifecycle),
        ["pending", "running"].includes(record?.status) && muted("检测可能需要数分钟，耗时受节点网络和探测源影响。"),
        (report || record) && actions(muted(report && report !== record ? "上次成功检测" : "检测时间"), node("time", { datetime: (report || record).finished_at || (report || record).created_at }, date((report || record).finished_at || (report || record).created_at))),
        reason && muted(reason), record?.error && notice(record.error), creationErrors?.get(agent.id) && notice(creationErrors.get(agent.id)),
        report && report !== record && muted(["pending", "running"].includes(record.status) ? "新检测进行中，保留上次成功报告" : "最新检测未成功，保留上次成功报告"),
        !archives.length && node("p", { className: "a-empty" }, report ? "该记录没有报告图片" : !history ? reading ? "正在读取检测记录…" : "检测记录读取失败，可刷新重试" : snapshot.recordsRemoved?.has(agent.id) ? "检测记录已移除" : record?.status === "succeeded" ? "检测已完成，暂无可用报告" : ["pending", "running"].includes(record?.status) ? "检测进行中，可在任务详情查看状态" : "暂无报告，可运行检测或切换日期查看记录"),
      )), tools);
    summary.dataset.ipQualityPanel = agent.id;
    const families = [...new Set([...summaries,...archives].map(panel => panel.dataset.family))].sort();
    const active = families.includes(family) ? family : 'all';
    const switcher = families.length > 1 && node('div', {className:'a-view-control', role:'group','aria-label':'报告协议'},
      ['all', ...families].map(key => button(key === 'all' ? '双栈总览' : 'IPv'+key, () => {
        familyTouched = true; family = key;
        ctx.preferences?.patch('ip-quality',{family:key}); draw(lastSnapshot);
      }, {'aria-pressed':String(key === active)})));
    const visible = panels => panels.filter(panel => active === 'all' || panel.dataset.family === active);
    const shownArchives = visible(archives);
    patch(results, node("div", { className: "a-ipq-detail a-stack" }, summary, switcher,
      visible(summaries), shownArchives.length > 1 ? grid(shownArchives) : shownArchives));
  }
  ctx.signal.addEventListener("abort", () => { rawReport?.box.close(); controller.dispose(); archiveStates.clear(); }, { once: true });
  ctx.onRefresh(() => controller.load());
  const preferenceFields = bindPreferenceFields(ctx, 'ip-quality', [dateField], { restore: () => void controller.load(select.value || ipQualityLatest) });
  void ctx.preferences?.ready().then(loaded => {
    if (!ctx.current()) return;
    const saved = ctx.preferences.get('ip-quality');
    if (!familyTouched && loaded) family = saved.family || 'all';
    if (!maskTouched && loaded) mask.checked = saved.mask_ip === true;
    if (!nodeTouched && Object.hasOwn(saved, 'agent')) state.data.ipQualityAgent = saved.agent;
    if (lastSnapshot) draw(lastSnapshot);
  });
  void controller.load();
  return stack(filter, loading, node("div", { className: "a-ipq-layout" }, navigation, results),
    node("p", { className: "a-muted" }, node("a", { href: "https://github.com/xykt/IPQuality", target: "_blank", rel: "noopener noreferrer" }, "xykt/IPQuality"), " · AGPL-3.0"));
}

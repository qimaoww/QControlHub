import { settleHistorySelection } from "../modules/read-coordinator.js";
import { nodeName } from './node-region.js';
import { bindPreferenceFields } from './preferences.js';
import { beginRead, dialogContext, loadingTable } from "./loading.js";
import { badge, statusBadge, node, button, actions, stack, field, query, list, muted } from './ui.js';
import { binaryBytes as bytes } from './node-telemetry.js';
import { formatDate } from './appearance.js';
import { trafficDayColumns, trafficDayRows } from './traffic-format.js';
import { protocolName, cycleName, trafficAccountingState } from '../modules/traffic-model.js';
import { patch } from './live-dom.js';

export function trafficDetails(ctx, policy, agent, options = {}) {
  const summary = stack(), management = actions(), status = node('span');
  const subject = actions(), more = node('details', {className:'a-disclosure a-traffic-accounting', open:true}, node('summary', {}, '计量详情', status), summary);
  let historyKey, lastSample, awaitingPeak = false;
  function update(nextPolicy = policy, nextAgent = agent) {
    // The page reconciles policies in place, so retain scalar values across polls.
    const nextKey = JSON.stringify([nextPolicy.received_bytes, nextPolicy.sent_bytes, nextPolicy.reset_generation,
      (nextPolicy.last_collected_at || nextPolicy.last_reported_at || '').slice(0, 10)]);
    const sampled = nextPolicy.last_collected_at || nextPolicy.last_reported_at;
    const peakMayHaveArrived = awaitingPeak && sampled && lastSample && sampled !== lastSample;
    const changed = historyKey !== undefined && (historyKey !== nextKey || peakMayHaveArrived);
    lastSample = sampled;
    historyKey = nextKey;
    policy = nextPolicy; agent = nextAgent;
    const used = bytes(policy.used_bytes);
    const percent = policy.limit_bytes > 0 && policy.quota_enabled !== false && Number.isFinite(policy.used_bytes)
      ? (100 * policy.used_bytes / policy.limit_bytes).toFixed(1) + '% · ' : '';
    patch(subject, actions(nodeName(ctx, agent || {id:policy.agent_id, name:policy.agent_id}), muted('端口 ' + policy.port), badge('已用 ' + percent + used)));
    patch(management, actions(...(options.canManage?.(policy) ? [
      options.edit && button('编辑', () => options.edit(policy)),
      button('清零', event => void options.change(policy, event.currentTarget, 'reset')),
      policy.quota_enabled !== false && policy.limit_bytes > 0 && button('取消配额', event => void options.change(policy, event.currentTarget, 'quota')),
      button('删除', event => void options.change(policy, event.currentTarget, 'monitoring'), { tone: 'danger' }),
    ].filter(Boolean) : [])));
    management.classList.add('a-traffic-management');
    const { accounting, dual, raw, title, hint, partialEgress, tone } = trafficAccountingState(policy);
    const shared = policy.shared_quota;
    const source = { 'core-api': '内核计数', 'nft-dual': '网络层双链路', 'listener': '监听端口', 'nft-listener': '监听端口' }[accounting?.source] || accounting?.source || '监听端口';
    const facts = [
      ['内核 / 协议', `${policy.engine} / ${protocolName(policy.protocol)}`],
      ['所属用户', policy.owner_name || (policy.is_current_user ? '当前用户' : '其他用户')],
      ['周期', `${cycleName(policy.cycle)} · ${policy.period_start && policy.period_end ? `${String(policy.period_start).slice(0, 10)} 至 ${String(policy.period_end).slice(0, 10)}` : '等待周期确认'}`],
      ['接收 / 发送', `${bytes(policy.received_bytes)} / ${bytes(policy.sent_bytes)}`],
      ['用量 / 配额', `${bytes(policy.used_bytes)} / ${policy.quota_enabled === false ? '持续统计' : bytes(policy.limit_bytes)}`],
      ['超额处理', policy.quota_enabled === false ? '未设置配额' : policy.auto_block === false ? '仅统计' : '自动封禁'],
      ['统计来源', source], ['最近采样', formatDate(policy.last_collected_at || policy.last_reported_at)],
    ];
    facts.push(['入站', accounting?.inbound || '—'], ['出站', accounting?.outbounds?.join('、') || '—']);
    if (shared) facts.push(['共享额度', `${bytes(shared.used_bytes)} / ${shared.limit_bytes ? bytes(shared.limit_bytes) : '不限量'}`],
      ['共享授权', statusBadge(shared.revoked ? '已撤销' : '有效', shared.revoked ? 'bad' : 'ok')]);
    patch(status, node('span', {}, statusBadge(title, tone === 'limited' ? 'warn' : tone)));
    const links = dual && node('section', {className:'a-traffic-links', 'data-refresh-key':'links'},
      node('h3', {}, '链路明细'), muted('当前代次累计，与月统计周期不同'),
      node('dl', {}, [['client_received','客户端至代理'], ['client_sent','代理至客户端'],
        ['target_received','目标至代理'], ['target_sent','代理至目标']].map(([key,label]) =>
        node('div', {}, node('dt', {}, label), node('dd', {}, bytes(accounting[key]))))));
    // Keep the same disclosure across polls so a reader can continue inspecting a diagnostic.
    const diagnostic = node('details', {className:'a-traffic-diagnostic', 'data-refresh-key':'diagnostic', hidden:!raw},
      node('summary', {}, 'Agent 诊断'), node('pre', {className:'a-code'}, raw));
    const scopeHint = raw && hint.startsWith('请查看') ? '' : hint;
    const scope = node('div', {className:'a-traffic-scope', 'data-refresh-key':'scope'}, scopeHint && muted(scopeHint),
      partialEgress && muted('Mihomo：回环及非全局单播目标仅计入口。'));
    patch(summary, stack(node('dl', {className:'a-traffic-account-facts'}, facts.map(([label,value]) =>
      node('div', {'data-refresh-key':label}, node('dt', {}, label), node('dd', {}, value)))), links, scope, diagnostic));
    if ((changed || pending) && input.value === new Date().toISOString().slice(0, 7)) {
      awaitingPeak = false;
      pending = Boolean(request);
      if (!request) void read(true);
    }
  }
  const month = field('月份（UTC）', 'month', new Date().toISOString().slice(0, 7), { type: 'text', inputmode: 'numeric', pattern: '\\d{4}-(0[1-9]|1[0-2])', placeholder: 'YYYY-MM', maxlength: 7, size: 7, required: true });
  const input = month.querySelector('input');
  const days = loadingTable(trafficDayColumns, '每日流量', { emptyText: '此月暂无流量记录', rowKey: row => row[0] });
  const feedback = node('div', { hidden: true });
  days.classList.add('a-traffic-days');
  month.classList.add('a-traffic-period');
  feedback.className = 'a-traffic-read-error';
  const daily = node('section', {className:'a-traffic-daily-pane', 'aria-label':'每日流量'}, month, days, feedback);
  const meter = node('section', {className:'a-traffic-meter-pane'}, more);
  const scroll = node('div', {className:'a-traffic-detail-scroll'}, daily, meter);
  const close = button('关闭', () => box.querySelector('.a-dialog-head button').click());
  const footer = actions(management, close);
  const box = ctx.dialog('流量明细', node('div', {className:'a-traffic-detail-content'}, scroll, footer),
    {size:'lg', wide:true, subject, surface:'a-traffic-detail-dialog'});
  box.setAttribute('data-traffic-details', policy.id);
  const local = dialogContext(ctx, box);
  const portrait = matchMedia('(max-width: 767px) and (orientation: portrait)');
  function placeManagement() {
    if (portrait.matches) scroll.append(management);
    else footer.prepend(management);
  }
  placeManagement();
  portrait.addEventListener('change', placeManagement, {signal:local.signal});
  let request, pending = false, deniedMonth;
  const cooldowns = new Map();
  function changeMonth() {
    request?.abort(); request = null; pending = false; awaitingPeak = false;
    days.hidden = false;
    days.updateRows([], input.checkValidity());
    feedback.hidden = true;
    void read(false, true);
  }
  async function read(background = false, selection = false) {
    if (!local.current() || !input.checkValidity() || !input.value) return;
    const selected = input.value;
    if (background && deniedMonth === selected) return;
    const blocked = cooldowns.get(selected);
    if (background && (document.hidden || blocked?.retryAt > Date.now())) {
      pending = true;
      return;
    }
    pending = false;
    const active = new AbortController();
    request = active;
    const signal = AbortSignal.any([local.signal, active.signal]);
    const finish = beginRead(local, '每日流量', days, {signal, background});
    try {
      if (selection && !await settleHistorySelection(signal)) return;
      if (blocked?.retryAt > Date.now()) throw blocked;
      cooldowns.delete(selected);
      const result = await local.api(query('/traffic-usage', { policy_id: policy.id, agent_id: policy.agent_id, month: input.value }), { signal });
      if (signal.aborted || !local.current()) return;
      if (deniedMonth === selected) deniedMonth = undefined;
      const rows = list(result.days);
      const latestDay = lastSample?.slice(0, 10);
      const today = rows.find(row => row.day === latestDay);
      // Read the first valid zero interval too. Silence changes no byte totals.
      awaitingPeak = today?.peak_sampled === false && latestDay === new Date().toISOString().slice(0, 10);
      days.updateRows(trafficDayRows(rows, bytes));
      days.hidden = false;
      feedback.hidden = true;
    } catch (error) {
      if (signal.aborted || !local.current()) return;
      if (error.retryAt > Date.now()) cooldowns.set(selected, error);
      if ([401, 403, 404].includes(error.status)) {
        deniedMonth = selected;
        days.updateRows([]);
      }
      days.setReadError();
      days.hidden = false;
      ctx.announce(error.message, 'error');
      feedback.replaceChildren(button('重试', () => {
        if (request) return;
        feedback.hidden = true;
        days.hidden = false;
        days.setLoading(true);
        void read();
      }));
      feedback.hidden = false;
    } finally {
      finish();
      if (request === active) {
        request = null;
        if (pending) { pending = false; void read(true); }
      }
    }
  }
  update();
  month.addEventListener('change', changeMonth);
  bindPreferenceFields(local, 'traffic', [month], { restore: changeMonth });
  const stop = () => box.close();
  ctx.signal.addEventListener('abort', stop, { once: true });
  box.addEventListener('close', () => ctx.signal.removeEventListener('abort', stop), { once: true });
  days.setLoading(true);
  void read();
  function unavailable() {
    if (!box.open) return;
    box.close();
    ctx.announce('此端口已不可访问，请重新选择。', 'warn');
  }
  return { update, unavailable, box, policyID: policy.id };
}

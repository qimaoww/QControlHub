import { settleHistorySelection } from "../modules/read-coordinator.js";
import { beginRead } from './loading.js';
import { dashboardMonthBytes, utcMonth } from '../modules/dashboard-model.js';
import { bytes } from "./traffic-format.js";
import { summaryStrip } from './summary-strip.js';
import { bindPreferenceFields } from './preferences.js';
import { actions, button, field, filterbar, list, query, stack } from './ui.js';

// Calendar-month history and the current quota cycle have different boundaries.
export function trafficMonth(ctx) {
  const monthField = field('月份', 'month', utcMonth(), {
    type:'text', pattern:'\\d{4}-(0[1-9]|1[0-2])', maxlength:7, size:7, placeholder:'YYYY-MM', required:true,
  });
  monthField.classList.add('a-traffic-month');
  const input = monthField.querySelector('input');
  const stats = summaryStrip([['total','本月合计'], ['received','接收'], ['sent','发送']]);
  const retry = button('重新读取', load, {hidden:true});
  const page = stack(filterbar(stats.element, actions(monthField, retry)));
  let read, requestedMonth, loaded, selected = '';
  const cooldowns = new Map();
  function paint() {
    if (!loaded) return;
    let received = 0, sent = 0;
    for (const row of list(loaded.days)) {
      if (selected && row.agent_id !== selected) continue;
      received += dashboardMonthBytes(row, loaded.month, 'received');
      sent += dashboardMonthBytes(row, loaded.month, 'sent');
    }
    stats.update({total:bytes(received+sent), received:bytes(received), sent:bytes(sent)});
  }
  function clear() {
    loaded = null;
    stats.update({});
  }
  async function load() {
    read?.abort();
    const validMonth = /^[0-9]{4}-(0[1-9]|1[0-2])$/.test(input.value) && input.value <= utcMonth();
    input.setCustomValidity(validMonth ? '' : '请输入有效且不晚于当前月份的 UTC 月份。');
    if (!input.checkValidity()) return;
    const current = new AbortController(), month = input.value;
    const switching = requestedMonth !== undefined && requestedMonth !== month;
    requestedMonth = month;
    read = current;
    if (loaded?.month !== month) clear();
    retry.hidden = true;
    const signal = AbortSignal.any([ctx.signal,current.signal]);
    const finish = beginRead(ctx, '月度流量', stats.element, {signal});
    try {
      if (switching && !await settleHistorySelection(signal)) return;
      const blocked = cooldowns.get(month);
      if (blocked?.retryAt > Date.now()) throw blocked;
      cooldowns.delete(month);
      const value = await ctx.api(query('/traffic-usage', {month, view:'summary'}), {signal});
      if (!ctx.current() || current.signal.aborted) return;
      if (value.month !== month) throw new Error('流量月份不匹配');
      loaded = value; retry.hidden = true; paint();
    } catch (error) {
      if (!ctx.current() || current.signal.aborted) return;
      if (error.retryAt > Date.now()) cooldowns.set(month, error);
      if ([401,403,404].includes(error.status)) clear();
      ctx.announce(error.message, 'error');
      retry.hidden = false;
    } finally { finish(); }
  }
  input.addEventListener('input', () => input.setCustomValidity(''));
  input.addEventListener('change', () => { void load(); input.reportValidity(); });
  bindPreferenceFields(ctx, 'traffic', [monthField], {restore:load});
  return {page, load, clear() { read?.abort(); clear(); }, filter(id) {
    if (selected === id) return;
    selected = id; paint();
  }};
}

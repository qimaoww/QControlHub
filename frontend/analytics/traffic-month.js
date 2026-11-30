import { dashboardMonthBytes, utcMonth } from '../modules/dashboard-model.js';
import { bytes } from './operations.js';
import { summaryStrip } from './summary-strip.js';
import { bindPreferenceFields } from './preferences.js';
import { actions, button, field, filterbar, list, notice, query, stack } from './ui.js';

// Calendar-month history and the current quota cycle have different boundaries.
export function trafficMonth(ctx) {
  const monthField = field('月份（UTC）', 'month', utcMonth(), {type:'month', max:utcMonth(), required:true});
  const input = monthField.querySelector('input');
  const stats = summaryStrip([['total','月度合计'], ['received','累计接收'], ['sent','累计发送']]);
  const message = notice('');
  const page = stack(filterbar(stats.element, actions(monthField)), message);
  let read, loaded, selected = '';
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
    if (!input.value || !input.checkValidity()) return;
    read?.abort();
    const current = new AbortController(), month = input.value;
    read = current;
    if (loaded?.month !== month) clear();
    message.textContent = loaded ? '' : '正在读取月度流量…';
    try {
      const value = await ctx.api(query('/traffic-usage', {month}), {signal:AbortSignal.any([ctx.signal,current.signal])});
      if (!ctx.current() || current.signal.aborted) return;
      if (value.month !== month) throw new Error('流量月份不匹配');
      loaded = value; message.textContent = ''; paint();
    } catch (error) {
      if (!ctx.current() || current.signal.aborted) return;
      if ([401,403,404].includes(error.status)) clear();
      message.replaceChildren(error.message, actions(button('重新读取', load)));
    }
  }
  input.addEventListener('change', load);
  bindPreferenceFields(ctx, 'traffic', [monthField], {restore:load});
  return {page, load, clear() { read?.abort(); clear(); }, filter(id) {
    if (selected === id) return;
    selected = id; paint();
  }};
}

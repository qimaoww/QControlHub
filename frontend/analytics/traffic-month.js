import { aggregateDashboardTrafficDays, dashboardMonthBytes, utcMonth } from '../modules/dashboard-model.js';
import { bytes, responsiveChart, trafficDayColumns, trafficDayRows } from './operations.js';
import { nodeName, nodeDialogContext } from './node-region.js';
import { summaryStrip } from './summary-strip.js';
import { bindPreferenceFields } from './preferences.js';
import { actions, button, field, list, node, notice, query, section, stack, table } from './ui.js';

// Calendar-month history and the current quota cycle have different boundaries.
export function trafficMonth(ctx, getAgent) {
  const monthField = field('月份（UTC）', 'month', utcMonth(), {type:'month', max:utcMonth(), required:true});
  const input = monthField.querySelector('input');
  const stats = summaryStrip([['total','月度合计'], ['received','累计接收'], ['sent','累计发送']]);
  const plot = responsiveChart([], ctx.signal);
  const message = notice('');
  const period = node('span', {className:'a-muted'});
  const records = table(['节点','本月接收','本月发送','本月合计','操作'], [], {label:'节点月度流量', rowKey:row => row.agentID});
  const page = stack(stats.element, section('每日流量趋势', node('div', {className:'a-card-body a-stack'}, message, plot,
    node('div', {className:'a-chart-meta'}, '实线 接收 · 虚线 发送', period)), monthField), section('节点月度流量',records));
  let read, loaded, selected = '', displayed;
  function paint() {
    if (!loaded) return;
    const rows = list(loaded.days).filter(row => !selected || row.agent_id === selected);
    const month = loaded.month;
    const days = aggregateDashboardTrafficDays(rows, month).filter(day => day.day <= new Date().toISOString().slice(0,10));
    const byAgent = new Map();
    let received = 0, sent = 0;
    for (const row of rows) {
      const totals = byAgent.get(row.agent_id) || {received:0, sent:0, rows:[]};
      const rx = dashboardMonthBytes(row,month,'received'), tx = dashboardMonthBytes(row,month,'sent');
      received += rx; sent += tx; totals.received += rx; totals.sent += tx;
      totals.rows.push(row); byAgent.set(row.agent_id,totals);
    }
    stats.update({total:bytes(received+sent), received:bytes(received), sent:bytes(sent)});
    if (displayed && (displayed.month !== month || !byAgent.has(displayed.id))) displayed.box.close();
    records.updateRows([...byAgent].sort(([,a],[,b]) => b.received+b.sent-a.received-a.sent).map(([id,amount]) => {
      const agent = getAgent(id) || {id,name:id};
      const detailDays = () => aggregateDashboardTrafficDays(amount.rows,month).filter(day => day.day <= new Date().toISOString().slice(0,10));
      if (displayed?.box.open && displayed.id === id) displayed.table.updateRows(trafficDayRows(detailDays()));
      const row = [nodeName(ctx,agent), bytes(amount.received), bytes(amount.sent), bytes(amount.received+amount.sent),
        button('明细', () => {
          const daily = table(trafficDayColumns, trafficDayRows(detailDays()), {label:'每日流量明细',rowKey:row=>row[0]});
          const box = nodeDialogContext(ctx,agent).dialog('节点流量明细', stack(period.textContent, daily),{wide:true});
          displayed = {month,id,box,table:daily};
          box.addEventListener('close', () => { if (displayed?.box === box) displayed = null; }, {once:true});
        })];
      row.agentID = id; return row;
    }));
    period.textContent = month + ' · UTC'; plot.updateDays(days);
  }
  function clear() {
    loaded = null; records.updateRows([]); stats.update({}); plot.updateDays([]); period.textContent = ''; displayed?.box.close();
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
  ctx.signal.addEventListener('abort', () => { read?.abort(); displayed?.box.close(); }, {once:true});
  return {page, load, clear() { read?.abort(); clear(); }, filter(id) {selected = id; paint();}};
}

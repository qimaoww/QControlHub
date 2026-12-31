import { settleHistorySelection } from "../modules/read-coordinator.js";
import {beginRead,dialogContext,skeletonBlock} from './loading.js';
import {node,button,actions,stack,table,muted,list,pathID} from './ui.js';
import { formatDate as date } from "./appearance.js";
import {historyPoint,markArchiveGaps,plot,percent,historyRateScale,binaryBytes,unitsPair,clockTime} from './node-telemetry.js';

// Keep narrow spikes visible when several samples occupy one screen pixel.
function displayPoints(points) {
  if (points.length <= 360) return points;
  const result = [];
  const size = Math.ceil(points.length / 60);
  for (let start = 0; start < points.length; start += size) {
    const bin = points.slice(start, start + size);
    const keep = new Set([bin[0], bin.at(-1)]);
    for (const key of ['cpu', 'mem', 'rx', 'tx']) {
      let peak;
      for (let i = 0; i < bin.length; i++) {
        const point = bin[i];
        if (!Number.isFinite(point[key])) continue;
        // Keep both sides of every break, even if a channel has several
        // disjoint runs in the same pixel bucket.
        if (!peak) {
          keep.add(point);
          if (i > 0) keep.add(bin[i - 1]);
        }
        if (!peak || point[key] >= peak[key]) peak = point;
        if (!Number.isFinite(bin[i + 1]?.[key])) {
          keep.add(peak);
          keep.add(point);
          if (i + 1 < bin.length) keep.add(bin[i + 1]);
          peak = undefined;
        }
      }
    }
    result.push(...bin.filter(point => keep.has(point)));
  }
  return result;
}
function channelStats(points, key) {
  const values = points.map(p => p[key]).filter(Number.isFinite);
  if (!values.length) return null;
  return {
    avg: values.reduce((a, b) => a + b, 0) / values.length,
    peak: values.reduce((a, b) => Math.max(a, b), 0),
  };
}
function latestFinite(points, key) {
  for (let i = points.length - 1; i >= 0; i--) if (Number.isFinite(points[i][key])) return points[i];
  return null;
}
function axisStamp(ts, spanHours) {
  if (!Number.isFinite(ts)) return '';
  return spanHours > 24 ? date(new Date(ts).toISOString()) : clockTime(ts);
}
function readingSlot(label, legendClass, unit) {
  const valueEl = node('b', { 'data-no-value': '' }, '—');
  const unitEl = unit ? node('small', { className: 'nm-unit' }, unit) : null;
  const subEl = node('small', { className: 'nm-sub' }, '');
  const titleEl = node('span', { className: 'a-muted nm-reading-label' },
    legendClass && node('i', { className: 'nm-legend ' + legendClass, 'aria-hidden': 'true' }),
    label,
  );
  const el = node('div', {}, titleEl, node('div', { className: 'nm-reading-val' }, valueEl, unitEl), subEl);
  return {
    el,
    set(val, sub, title = label) {
      if (titleEl.lastChild.data !== title) titleEl.lastChild.data = title;
      const text = val || '—';
      if (valueEl.textContent !== text) valueEl.textContent = text;
      valueEl.toggleAttribute('data-no-value', text === '—');
      if (unitEl) unitEl.hidden = text === '—';
      if (subEl.textContent !== (sub || '')) subEl.textContent = sub || '';
    },
  };
}
function historyReadings(mode, points, hours, hint, scale) {
  let slots, applySummary, applySample;
  if (mode === 'load') {
    const cpuStat = channelStats(points, 'cpu');
    const memStat = channelStats(points, 'mem');
    const diskPoint = latestFinite(points, 'disk');
    const c1 = readingSlot('CPU', 'is-primary');
    const c2 = readingSlot('内存', 'is-secondary');
    const c3 = readingSlot('磁盘');
    slots = [c1, c2, c3];
    const diskCap = p => p && Number.isFinite(p.diskUsed) && Number.isFinite(p.diskTotal) && p.diskTotal > 0 ? unitsPair(p.diskUsed, p.diskTotal) : '';
    const memCap = p => p && Number.isFinite(p.memoryUsed) && Number.isFinite(p.memoryTotal) && p.memoryTotal > 0 ? unitsPair(p.memoryUsed, p.memoryTotal) : '';
    applySummary = () => {
      hint.textContent = '均值 / 峰值';
      c1.set(cpuStat ? percent(cpuStat.avg) : '—', cpuStat ? '峰值 ' + percent(cpuStat.peak) : '暂无采样');
      c2.set(memStat ? percent(memStat.avg) : '—', memStat ? '峰值 ' + percent(memStat.peak) : '暂无采样');
      c3.set(percent(diskPoint?.disk), diskPoint ? diskCap(diskPoint) : '暂无采样', diskPoint ? '磁盘 · 最近有效' : '磁盘');
    };
    applySample = sample => {
      hint.textContent = '回看 ' + axisStamp(sample.time, hours);
      c1.set(percent(sample.cpu));
      c2.set(percent(sample.mem), memCap(sample));
      c3.set(percent(sample.disk), diskCap(sample));
    };
  } else {
    const rxStat = channelStats(points, 'rx');
    const txStat = channelStats(points, 'tx');
    const totalPoint = latestFinite(points, 'total');
    const c1 = readingSlot('接收', 'is-primary', scale.unit);
    const c2 = readingSlot('发送', 'is-secondary', scale.unit);
    const c3 = readingSlot('累计收发');
    slots = [c1, c2, c3];
    const peak = stat => stat ? '峰值 ' + scale.format(stat.peak) + ' ' + scale.unit : '暂无采样';
    applySummary = () => {
      hint.textContent = '均值 / 峰值';
      c1.set(scale.format(rxStat?.avg), peak(rxStat));
      c2.set(scale.format(txStat?.avg), peak(txStat));
      c3.set(binaryBytes(totalPoint?.total), totalPoint ? '最近有效 · ' + clockTime(totalPoint.time) : '暂无采样');
    };
    applySample = sample => {
      hint.textContent = '回看 ' + axisStamp(sample.time, hours);
      c1.set(scale.format(sample.rx));
      c2.set(scale.format(sample.tx));
      c3.set(binaryBytes(sample.total));
    };
  }
  applySummary();
  return {slots, preview: sample => sample ? applySample(sample) : applySummary()};
}

function historyPanel(agent, mode, title) {
  const graph = plot(agent.id, mode, 'history');
  const hint = muted('');
  const readings = node('div', {className:'nm-readings'});
  const axis = node('div', {className:'nm-time-axis'}, node('span'), node('span'));
  const panel = node('section', {className:'nm-history-panel'},
    node('div', {className:'nm-chart-header'}, node('h3', {}, title), hint), readings, graph, axis);
  function update(points, graphPoints, hours, scale) {
    const {slots, preview} = historyReadings(mode, points, hours, hint, scale);
    readings.replaceChildren(...slots.map(slot => slot.el));
    axis.firstChild.textContent = axisStamp(points[0].time, hours);
    axis.lastChild.textContent = axisStamp(points.at(-1).time, hours);
    graph.configure({points:graphPoints, mode, preview, rateScale:mode === 'net' ? scale : null});
  }
  return {panel, update};
}

function historyView(agent) {
  const load = historyPanel(agent, 'load', 'CPU 与内存');
  const net = historyPanel(agent, 'net', '网络收发');
  const summary = node('summary');
  const records = node('details', {className:'a-node-fold'}, summary);
  let samples, makeRows;
  records.addEventListener('toggle', () => {
    if (!records.open || samples) return;
    const rows = makeRows();
    samples = table(['采样时间','CPU','内存','接收','发送'], rows, {label:'节点历史指标', paginate:24});
    records.append(samples);
  });
  function update(points, hours) {
    markArchiveGaps(points);
    const graphPoints = displayPoints(points);
    const scale = historyRateScale(points);
    load.update(points, graphPoints, hours, scale);
    net.update(points, graphPoints, hours, scale);
    summary.textContent = '采样明细 · ' + points.length + ' 条';
    const rateCell = value => Number.isFinite(value) ? [node('span', {}, scale.format(value)), ' ', scale.unit] : '—';
    makeRows = () => [...points].reverse().map(p => () => [date(new Date(p.time).toISOString()), percent(p.cpu), percent(p.mem), rateCell(p.rx), rateCell(p.tx)]);
    samples?.updateRows(makeRows());
  }
  return {elements:[load.panel, net.panel, records], update};
}

export function nodeMetrics(ctx,agent) {
  const ranges=[[1,'1 小时'],[6,'6 小时'],[24,'24 小时'],[168,'7 天']];
  const tabs=node('div',{className:'nm-tabs a-view-control',role:'group','aria-label':'历史时间范围'});
  const content=node('div',{className:'nm-history'});
  const refresh = button('刷新指标', () => void read());
  const footer = actions(refresh);
  footer.classList.add('a-dialog-footer');
  const box = ctx.dialog(agent.name+' · 指标历史', stack(tabs,content), {size:'lg', surface:'a-node-sheet a-history-sheet', footer});
  const local=dialogContext(ctx,box);
  let hours=24,loadedHours,controller,view,readingHours;
  box.addEventListener('close',()=>controller?.abort(),{once:true});
  for(const [n,label] of ranges)tabs.append(button(label,()=>{hours=n;void read();},{'data-hours':n}));
  async function read(){
    if (readingHours === hours) return;
    const switchingRange = (readingHours ?? loadedHours ?? hours) !== hours;
    readingHours = hours;
    controller?.abort();controller=new AbortController();
    const signal=AbortSignal.any([ctx.signal,controller.signal]);
    for(const tab of tabs.children)tab.setAttribute('aria-pressed',String(+tab.dataset.hours===hours));
    const switching = loadedHours !== hours;
    if (!content.hasChildNodes()) content.append(skeletonBlock(), skeletonBlock());
    content.inert = switching;
    content.toggleAttribute('data-switching', switching);
    const finish = beginRead(local, '指标历史', content, {signal});
    refresh.disabled=true;
    try {
      if (switchingRange && (!switching || !await settleHistorySelection(signal))) return;
      const end=Date.now(),points=[];
      let since=end-hours*3600000;
      while(since<=end){
        const batch=list(await local.api('/metrics/'+pathID(agent.id)+'?since='+encodeURIComponent(new Date(since).toISOString())+'&limit=5000',{signal}));
        if(signal.aborted || !local.current())return;
        points.push(...batch.map(historyPoint).filter(p=>p.time<=end));
        if(batch.length<5000)break;
        const next=Date.parse(batch.at(-1).sampled_at)+1;
        if(!(next>since))break;
        since=next;
      }
      if (!points.length) {
        view = null;
        content.replaceChildren(muted('该时段暂无指标记录'));
      } else {
        if (!view) {
          view = historyView(agent);
          content.replaceChildren(...view.elements);
        }
        view.update(points, hours);
      }
      loadedHours = hours;
    } catch(e){
      if(!signal.aborted && local.current() && !e.intentionalCancellation){
        if ([401,403,404].includes(e.status)) {
          view = null;
          loadedHours = undefined;
        } else if (loadedHours) {
          hours = loadedHours;
          for (const tab of tabs.children) tab.setAttribute('aria-pressed', String(+tab.dataset.hours === hours));
        }
        if (!loadedHours) content.replaceChildren();
        ctx.announce(e.message, 'error');
      }
    } finally{
      finish();
      if(!signal.aborted && local.current()){
        readingHours = undefined;
        content.inert = false;
        content.removeAttribute('data-switching');
        refresh.disabled=false;
      }
    }
  }
  void read();
}

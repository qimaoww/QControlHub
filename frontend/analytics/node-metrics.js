import {beginRead,dialogContext} from './loading.js';
import {node,button,actions,stack,table,muted,list,pathID} from './ui.js';
import { formatDate as date } from "./appearance.js";
import {historyPoint,markArchiveGaps,plot,percent,rate,binaryBytes,unitsPair,clockTime} from './node-telemetry.js';

// Keep narrow spikes visible when several samples occupy one screen pixel.
function displayPoints(points) {
  if(points.length<=360)return points;
  const result=[];
  for(let start=0;start<points.length;start+=Math.ceil(points.length/60)){
    const bin=points.slice(start,start+Math.ceil(points.length/60));
    const extrema=new Set([bin[0],bin.at(-1)]);
    for(const key of ['cpu','mem','rx','tx']) {
      const available=bin.filter(p=>Number.isFinite(p[key]));
      if(available.length)extrema.add(available.reduce((a,b)=>a[key]>b[key]?a:b));
    }
    result.push(...[...extrema].sort((a,b)=>a.time-b.time));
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
    set(val, sub) {
      const text = val || '—';
      if (valueEl.textContent !== text) valueEl.textContent = text;
      valueEl.toggleAttribute('data-no-value', text === '—');
      if (unitEl) unitEl.hidden = text === '—';
      if (subEl.textContent !== (sub || '')) subEl.textContent = sub || '';
      subEl.hidden = !sub;
    },
  };
}
function buildHistoryPanel(agent, mode, title, points, hours) {
  const graph = plot(agent.id, mode, 'history');
  const hint = muted('均值 / 峰值');
  const first = points[0], last = points.at(-1);
  const axis = node('div', { className: 'nm-time-axis' },
    node('span', {}, axisStamp(first?.time, hours)),
    node('span', {}, axisStamp(last?.time, hours)),
  );
  let slots, applySummary, applySample;
  if (mode === 'load') {
    const cpuStat = channelStats(points, 'cpu');
    const memStat = channelStats(points, 'mem');
    const diskPoint = latestFinite(points, 'disk');
    const c1 = readingSlot('CPU', 'is-primary');
    const c2 = readingSlot('内存', 'is-secondary');
    const c3 = readingSlot(diskPoint ? '磁盘' : '采样数');
    slots = [c1, c2, c3];
    const diskCap = p => p && Number.isFinite(p.diskUsed) && Number.isFinite(p.diskTotal) && p.diskTotal > 0 ? unitsPair(p.diskUsed, p.diskTotal) : '';
    const memCap = p => p && Number.isFinite(p.memoryUsed) && Number.isFinite(p.memoryTotal) && p.memoryTotal > 0 ? unitsPair(p.memoryUsed, p.memoryTotal) : '';
    applySummary = () => {
      hint.textContent = '均值 / 峰值';
      c1.set(cpuStat ? percent(cpuStat.avg) : '—', cpuStat ? '峰值 ' + percent(cpuStat.peak) : '暂无采样');
      c2.set(memStat ? percent(memStat.avg) : '—', memStat ? '峰值 ' + percent(memStat.peak) : '暂无采样');
      if (diskPoint) c3.set(percent(diskPoint.disk), diskCap(diskPoint) || '最新采样');
      else c3.set(points.length + ' 条', '');
    };
    applySample = sample => {
      hint.textContent = '回看 ' + axisStamp(sample.time, hours);
      c1.set(percent(sample.cpu), cpuStat ? '峰值 ' + percent(cpuStat.peak) : '');
      c2.set(percent(sample.mem), memCap(sample) || (memStat ? '峰值 ' + percent(memStat.peak) : ''));
      if (diskPoint) c3.set(percent(sample.disk), diskCap(sample));
      else c3.set(points.length + ' 条', '');
    };
  } else {
    const rxStat = channelStats(points, 'rx');
    const txStat = channelStats(points, 'tx');
    const totalPoint = latestFinite(points, 'total');
    const c1 = readingSlot('接收', 'is-primary', 'MiB/s');
    const c2 = readingSlot('发送', 'is-secondary', 'MiB/s');
    const c3 = readingSlot('累计收发');
    slots = [c1, c2, c3];
    applySummary = () => {
      hint.textContent = '均值 / 峰值';
      c1.set(rxStat ? rate(rxStat.avg) : '—', rxStat ? '峰值 ' + rate(rxStat.peak) + ' MiB/s' : '暂无采样');
      c2.set(txStat ? rate(txStat.avg) : '—', txStat ? '峰值 ' + rate(txStat.peak) + ' MiB/s' : '暂无采样');
      c3.set(totalPoint ? binaryBytes(totalPoint.total) : '—', '采样 ' + points.length + ' 条');
    };
    applySample = sample => {
      hint.textContent = '回看 ' + axisStamp(sample.time, hours);
      c1.set(rate(sample.rx), rxStat ? '峰值 ' + rate(rxStat.peak) + ' MiB/s' : '');
      c2.set(rate(sample.tx), txStat ? '峰值 ' + rate(txStat.peak) + ' MiB/s' : '');
      c3.set(Number.isFinite(sample.total) ? binaryBytes(sample.total) : (totalPoint ? binaryBytes(totalPoint.total) : '—'), '采样 ' + points.length + ' 条');
    };
  }
  applySummary();
  const panel = node('section', { className: 'nm-history-panel' },
    node('div', { className: 'nm-chart-header' }, node('h3', {}, title), hint),
    node('div', { className: 'nm-readings' }, ...slots.map(s => s.el)),
    graph,
    axis,
  );
  return { panel, graph, mode, preview: sample => (sample ? applySample(sample) : applySummary()) };
}
export function nodeMetrics(ctx,agent) {
  const ranges=[[1,'1 小时'],[6,'6 小时'],[24,'24 小时'],[168,'7 天']];
  const tabs=node('div',{className:'nm-tabs a-view-control',role:'group','aria-label':'历史时间范围'});
  const content=node('div',{className:'nm-history'});
  const box=ctx.dialog(agent.name+' · 指标历史',stack(tabs,content),{surface:'a-node-sheet a-history-sheet'});
  const local=dialogContext(ctx,box);
  let hours=24,loadedHours,controller;
  const refresh=button('刷新指标',()=>void read());
  box.querySelector('.a-dialog-body').append(actions(refresh));
  box.addEventListener('close',()=>controller?.abort(),{once:true});
  for(const [n,label] of ranges)tabs.append(button(label,()=>{hours=n;void read();},{'data-hours':n}));
  async function read(){
    controller?.abort();controller=new AbortController();
    const signal=AbortSignal.any([ctx.signal,controller.signal]);
    for(const tab of tabs.children)tab.setAttribute('aria-pressed',String(+tab.dataset.hours===hours));
    if(loadedHours!==hours)content.replaceChildren();
    const finish = beginRead(local, '指标历史', content, {signal});
    refresh.disabled=true;
    try {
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
      loadedHours=hours;
      if(!points.length){content.replaceChildren(muted('该时段暂无指标记录'));return;}
      markArchiveGaps(points);
      const graphPoints=displayPoints(points);
      const built=[
        buildHistoryPanel(agent, 'load', 'CPU 与内存', points, hours),
        buildHistoryPanel(agent, 'net', '网络收发', points, hours),
      ];
      const records=node('details',{className:'a-node-fold'},node('summary',{},'采样明细 · '+points.length+' 条'));
      records.addEventListener('toggle',()=>{
        if(!records.open || records.children.length>1)return;
        records.append(table(['采样时间','CPU','内存','接收 MiB/s','发送 MiB/s'],[...points].reverse().map(p=>()=>[date(new Date(p.time).toISOString()),percent(p.cpu),percent(p.mem),rate(p.rx),rate(p.tx)]),{label:'节点历史指标',paginate:24}));
      });
      content.replaceChildren(...built.map(item => item.panel), records);
      for(const item of built) item.graph.configure({points:graphPoints, mode:item.mode, preview:item.preview});
    } catch(e){
      if(!signal.aborted && local.current() && !e.intentionalCancellation){
        if([401,403,404].includes(e.status)){content.replaceChildren();loadedHours=undefined;}
        ctx.announce(e.message, 'error');
      }
    } finally{
      finish();
      if(!signal.aborted && local.current()){
        refresh.disabled=false;
      }
    }
  }
  void read();
}

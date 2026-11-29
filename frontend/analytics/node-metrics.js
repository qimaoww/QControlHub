import { loadingTable, readRegion, dialogContext } from "./loading.js";
import { node, button, actions, stack, table, muted, list, pathID } from './ui.js';
import { bytes, date } from './operations.js';

function metricChart(samples, width, name) {
  const chart=document.createElementNS('http://www.w3.org/2000/svg','svg');
  const right=width-20;
  chart.setAttribute('viewBox',`0 0 ${width} 240`);
  chart.setAttribute('role','img');chart.setAttribute('class','a-chart');
  chart.setAttribute('aria-label',`${name} 最近 24 小时网络速率`);
  const add=(tag,attrs,text)=>{
    const part=document.createElementNS(chart.namespaceURI,tag);
    for(const [key,value]of Object.entries(attrs))part.setAttribute(key,String(value));
    if(text)part.textContent=text;chart.append(part);
  };
  const start=Date.parse(samples[0].sampled_at),end=Date.parse(samples.at(-1).sampled_at);
  const max=Math.max(1,...samples.map(sample=>Math.max(sample.rx_rate_bps,sample.tx_rate_bps)));
  for(let i=0;i<4;i++){
    const y=16+i*64;
    add('path',{d:`M76 ${y}H${right}`,stroke:'#e4e4e7','stroke-dasharray':'3 4'});
    add('text',{x:68,y:y+4,'text-anchor':'end'},`${bytes(max*(1-i/3))}/s`);
  }
  for(const [key,color,dash]of [['rx_rate_bps','#27272a',''],['tx_rate_bps','#71717a','5 4']]){
    const d=samples.map((sample,index)=>`${index?'L':'M'}${76+(Date.parse(sample.sampled_at)-start)/Math.max(1,end-start)*(right-76)} ${208-Number(sample[key])/max*192}`).join(' ');
    add('path',{d,stroke:color,'stroke-width':2,'stroke-dasharray':dash,fill:'none'});
  }
  const time=value=>new Date(value).toLocaleTimeString('zh-CN',{hour:'2-digit',minute:'2-digit'});
  add('text',{x:76,y:234},time(samples[0].sampled_at));
  add('text',{x:right,y:234,'text-anchor':'end'},time(samples.at(-1).sampled_at));
  return chart;
}

export function nodeMetrics(ctx, agent) {
  const content=node('div',{className:'a-stack'},muted('最近 24 小时 · 接收与发送速率'),loadingTable(['采样时间','CPU','内存','接收速率','发送速率'],'节点历史指标'));
  let box, sequence=0, observer;
  const stop=()=>observer?.disconnect();
  ctx.signal.addEventListener('abort',stop,{once:true});
  async function read() {
    const request=++sequence;
    const samples=list(await local.api(`/metrics/${pathID(agent.id)}`));
    if(!ctx.current()||request!==sequence||!box.open)return;
    stop();
    const summary=muted('最近 24 小时 · 接收与发送速率');
    if(!samples.length){content.replaceChildren(summary,muted('暂无指标记录'));return;}
    const graph=node('div',{className:'a-chart-container'});
    const draw=width=>graph.replaceChildren(metricChart(samples,Math.max(320,width),agent.name));
    content.replaceChildren(summary,graph,muted('实线：接收 · 虚线：发送'),table(['采样时间','CPU','内存','接收速率','发送速率'],[...samples].reverse().map(sample=>[date(sample.sampled_at),`${sample.cpu_percent.toFixed(1)}%`,`${sample.memory_percent.toFixed(1)}%`,`${bytes(sample.rx_rate_bps)}/s`,`${bytes(sample.tx_rate_bps)}/s`]),{label:'节点历史指标',paginate:24}));
    draw(graph.getBoundingClientRect().width);
    observer=new ResizeObserver(entries=>{if(ctx.current()&&box.open)draw(entries[0].contentRect.width);});
    observer.observe(graph);
  }
  box=ctx.dialog(`${agent.name} · 指标历史`,stack(content),{wide:true});
  box.addEventListener('close',stop,{once:true});
  const local = dialogContext(ctx, box);
  const region = readRegion(local, '历史指标', read, () => {});
  content.before(region.element);
  const refresh = button('刷新指标', () => void load());
  async function load() {
    refresh.disabled = true;
    try { await region.load(); }
    finally { if (local.current()) refresh.disabled = false; }
  }
  box.querySelector('.a-dialog-body').append(actions(refresh));
  void load();
}

// The cards and the history dialog use the same 24-hour samples. Fetch only
// visible cards and retain the two small paths between telemetry updates.
export function cardHistory(ctx) {
  const cache = new Map(), pending = new Set(), visible = new Set();
  let active = 0;
  function series(samples) {
    const points = list(samples).filter(p => Number.isFinite(Date.parse(p.sampled_at))).sort((a,b) => Date.parse(a.sampled_at)-Date.parse(b.sampled_at));
    if (points.length < 2) return [];
    const start = Date.parse(points[0].sampled_at), span = Date.parse(points.at(-1).sampled_at)-start;
    if (!span) return [];
    const collected = Array.from({length:64}, () => [null,null]);
    for (const point of points) {
      const bucket = collected[Math.min(63, Math.floor(63 * (Date.parse(point.sampled_at)-start)/span))];
      [point.rx_rate_bps,point.tx_rate_bps].forEach((rate,i) => {
        if (Number.isFinite(rate) && rate >= 0) bucket[i] = Math.max(bucket[i] ?? 0, rate);
      });
    }
    const peak = Math.max(1,...collected.flat().filter(Number.isFinite));
    return [0,1].map(i => {
      const segments = [];
      let segment;
      collected.forEach((rates, x) => {
        if (rates[i] == null) { segment = null; return; }
        if (!segment) { segment = []; segments.push(segment); }
        segment.push({x, y:(28-26*rates[i]/peak).toFixed(1)});
      });
      return segments.filter(points => points.length > 1).map(points => {
        const line = points.map(({x,y}, index) => (index ? 'L' : 'M') + x + ',' + y).join(' ');
        return {line, area:line + 'V29H' + points[0].x + 'Z'};
      });
    });
  }
  function paint(slot) {
    const item = cache.get(slot.dataset.nodeHistory);
    slot.replaceChildren();
    if (!item?.paths?.some(segments => segments.length)) return;
    const svg = document.createElementNS('http://www.w3.org/2000/svg','svg');
    svg.setAttribute('viewBox','0 0 63 30'); svg.setAttribute('preserveAspectRatio','none'); svg.setAttribute('aria-hidden','true');
    function path(d, style) {
      if (!d) return;
      const line = document.createElementNS(svg.namespaceURI,'path');
      line.setAttribute('class',style); line.setAttribute('d',d);
      line.setAttribute('vector-effect','non-scaling-stroke'); svg.append(line);
    }
    path(item.paths[0].map(part => part.area).join(' '),'a-spark-area');
    item.paths.forEach((segments, index) => path(segments.map(part => part.line).join(' '), index ? 'a-spark-tx' : 'a-spark-rx'));
    slot.append(svg);
  }
  function pump() {
    if (!ctx.current() || !ctx.can('metrics.read')) return;
    for (const slot of visible) {
      if (!slot.isConnected) { visible.delete(slot); continue; }
      const id = slot.dataset.nodeHistory;
      if (pending.has(id) || Date.now() < (cache.get(id)?.next || 0)) continue;
      if (active >= 3) break;
      active++; pending.add(id);
      ctx.api('/metrics/'+pathID(id), {signal:ctx.signal}).then(rows => {
        if (ctx.current()) cache.set(id,{paths:series(rows),next:Date.now()+300000});
      }).catch(error => {
        if (ctx.current()) cache.set(id,{paths:[403,404].includes(error.status)?[]:cache.get(id)?.paths,next:Date.now()+60000});
      }).finally(() => {
        active--; pending.delete(id);
        if (!ctx.current()) return;
        for (const el of visible) if(el.isConnected && el.dataset.nodeHistory===id)paint(el);
        pump();
      });
    }
  }
  const observer = new IntersectionObserver(entries => {
    for (const {target,isIntersecting} of entries) if(isIntersecting)visible.add(target);else visible.delete(target);
    pump();
  });
  let observed = new Set();
  ctx.signal.addEventListener('abort',()=>{observer.disconnect();visible.clear();cache.clear();},{once:true});
  return {
    chart(id) {
      const slot=node('div',{className:'a-probe-spark','data-node-history':id});
      paint(slot);return slot;
    },
    update(root) {
      const next=new Set(root.querySelectorAll('[data-node-history]'));
      for(const old of observed)if(!next.has(old)){observer.unobserve(old);visible.delete(old);}
      for(const el of next)if(!observed.has(el))observer.observe(el);
      observed=next;pump();
    },
  };
}

import { node, list, pathID } from './ui.js';

const mib = 1024 ** 2;
const finite = Number.isFinite;
export const rate = value => finite(value) ? (value / mib).toFixed(2) : '—';
export const percent = value => finite(value) ? value.toFixed(1) + '%' : '—';
export const clockTime = stamp => new Date(stamp).toLocaleTimeString('zh-CN', {hour12:false});
export function binaryBytes(value) {
  if (!finite(value) || value < 0) return '—';
  const index = Math.min(4, Math.floor(Math.log(Math.max(1,value)) / Math.log(1024)));
  return Number((value / 1024 ** index).toFixed(1)) + ' ' + ['B','KiB','MiB','GiB','TiB'][index];
}
export function unitsPair(used,total) {
  if (!finite(used) || !finite(total)) return '未上报';
  const usedText=binaryBytes(used),totalText=binaryBytes(total);
  return (usedText.split(' ')[1]===totalText.split(' ')[1]?usedText.split(' ')[0]:usedText)+' / '+totalText;
}
export function snapshot(agent) {
  const m = agent.metrics || {};
  const live = agent.status === 'online';
  const network = live && m.network_available && m.network_rate_available !== false;
  return {
    time:Date.parse(m.collected_at || agent.last_seen), rx:network ? m.network_rx_bps : null, tx:network ? m.network_tx_bps : null,
    cpu:live && m.cpu_available ? m.cpu_percent : null,
    mem:live && m.memory_available && m.memory_total_bytes ? 100*m.memory_used_bytes/m.memory_total_bytes : null,
    disk:live && m.disk_available && m.disk_total_bytes ? 100*m.disk_used_bytes/m.disk_total_bytes : null,
    memoryUsed:m.memory_available ? m.memory_used_bytes : null, memoryTotal:m.memory_available ? m.memory_total_bytes : null,
    diskUsed:m.disk_available ? m.disk_used_bytes : null, diskTotal:m.disk_available ? m.disk_total_bytes : null,
  };
}
export function historyPoint(p) {
  return {archived:true,time:Date.parse(p.sampled_at),cpu:p.cpu_percent,mem:p.memory_percent,rx:p.rx_rate_bps,tx:p.tx_rate_bps};
}
const livePointLimit = 30;
const historyWindow = 30 * 60_000;
// The control plane archives one reading per minute. Allow recorder jitter,
// but never draw through a missed archive interval as if it were measured.
const archiveGap = 90_000;
const liveGap = interval => Math.max(12_000, 3 * interval);

export function telemetryStore(ctx, onHistory) {
  const entries = new Map();
  let pending = 0, hiddenAt = document.hidden ? Date.now() : null;

  function newEntry() {
    return {points: [], lastLive: null, interval: null, resumed: false,
      interrupted: null, recovered: false, loading: false, retryAt: 0};
  }

  document.addEventListener('visibilitychange', () => {
    if (document.hidden) {
      hiddenAt = Date.now();
    } else if (hiddenAt !== null) {
      const away = Date.now() - hiddenAt;
      for (const entry of entries.values()) {
        if (away > liveGap(entry.interval ?? 0)) entry.resumed = true;
      }
      hiddenAt = null;
    }
  }, {signal: ctx.signal});

  function backfill(entry, rows) {
    const archived = list(rows).map(historyPoint).filter(p => finite(p.time));
    const gap = entry.interrupted;
    // With no server reading inside the interruption, start at the first
    // fresh sample. Old archive rows must not reintroduce the missing span.
    const covered = !gap || archived.some(p => p.time > gap.from && p.time < gap.to);
    const times = new Map();
    for (const p of archived) if (covered || p.time >= gap.to) times.set(p.time, p);
    for (const p of entry.points) times.set(p.time, p);
    const latest = [...times.values()].sort((a,b) => a.time - b.time).slice(-livePointLimit);
    let start = latest.length - 1;
    while (start > 0 && latest[start].time - latest[start-1].time <= archiveGap) start--;
    entry.points = latest.slice(Math.max(0,start));
  }

  return {
    observe(agents) {
      const allowed = new Set(agents.map(a => a.id));
      for (const id of entries.keys()) if (!allowed.has(id)) entries.delete(id);
      for (const agent of agents) {
        if (agent.status !== 'online') {
          entries.delete(agent.id);
          continue;
        }
        const current = snapshot(agent);
        if (!finite(current.time)) continue;
        let entry = entries.get(agent.id);
        if (!entry) {
          entry = newEntry();
          entries.set(agent.id, entry);
        }
        if (entry.lastLive !== null) {
          const elapsed = current.time - entry.lastLive;
          if (elapsed <= 0) continue;
          if (entry.resumed || elapsed > liveGap(entry.interval ?? 30_000)) {
            const previous = entry;
            entry = newEntry();
            entry.interrupted = {from: previous.lastLive, to: current.time};
            entries.set(agent.id, entry);
          } else {
            entry.interval = entry.interval === null ? elapsed : (entry.interval * 3 + elapsed) / 4;
          }
        }
        entry.lastLive = current.time;
        // Archive reads can finish ahead of /agents. Keep newer timestamps and
        // prefer the richer live snapshot when the same report arrives twice.
        entry.points = [...entry.points.filter(p => p.time !== current.time), current]
          .sort((a,b) => a.time - b.time).slice(-livePointLimit);
      }
    },
    get(id) { return entries.get(id)?.points || []; },
    minSpan(id) { return (livePointLimit - 1) * (entries.get(id)?.interval ?? 2000); },
    hydrate(ids) {
      if (document.hidden || !ctx.can('metrics.read') || !ctx.current()) return;
      for (const id of ids) {
        if (pending >= 3) break;
        const entry = entries.get(id);
        if (!entry || entry.recovered || entry.loading || Date.now() < entry.retryAt) continue;
        entry.loading = true;
        pending++;
        const since = new Date(Date.now() - historyWindow).toISOString();
        ctx.api('/metrics/'+pathID(id)+'?since='+encodeURIComponent(since)+'&limit=5000', {signal: ctx.signal})
          .then(rows => {
            if (!ctx.current() || entries.get(id) !== entry || !ctx.can('metrics.read')) return;
            backfill(entry, rows);
            entry.recovered = true;
          })
          .catch(() => { entry.retryAt = Date.now() + 30_000; })
          .finally(() => {
            entry.loading = false;
            pending--;
            if (ctx.current()) onHistory();
          });
      }
    },
  };
}

const channels = {net:['rx','tx'], load:['cpu','mem']};
const names = {rx:'接收',tx:'发送',cpu:'CPU',mem:'内存',disk:'磁盘'};
const colours = ['#18181b','#94a3b8'];
const units = (k,v) => finite(v) ? (k==='rx' || k==='tx' ? rate(v)+' MiB/s' : percent(v)) : '暂未上报';
function snapshotRow(key,p) {
  let capacity;
  if(key==='mem' || key==='disk'){
    const prefix=key==='mem'?'memory':'disk';
    const used=p[prefix+'Used'], total=p[prefix+'Total'];
    if(finite(used) && finite(total) && total>0)capacity=node('small',{},unitsPair(used,total));
  }
  const value=finite(p[key]) ? units(key,p[key]) : p.archived ? '当时未记录' : '暂未上报';
  return node('div',{},node('span',{},names[key]),node('b',{},value,capacity));
}
const ns = 'http://www.w3.org/2000/svg';
function svgPart(type,attrs) {
  const el=document.createElementNS(ns,type);
  for(const [key,value] of Object.entries(attrs)) el.setAttribute(key,value);
  return el;
}
// Use a shared tangent through each sample and flatten it at local extrema.
function line(points) {
  const slope = i => {
    const width=points[i+1][0]-points[i][0];
    return width ? (points[i+1][1]-points[i][1])/width : 0;
  };
  const tangent = i => {
    const before = i ? slope(i-1) : slope(0);
    const after = i+1 < points.length ? slope(i) : before;
    return before*after > 0 ? 2*before*after/(before+after) : 0;
  };
  let path = 'M'+points[0].join(' ');
  for (let i=1;i<points.length;i++) {
    const [x0,y0]=points[i-1], [x,y]=points[i], step=(x-x0)/3;
    path += ` C${x0+step} ${y0+step*tangent(i-1)} ${x-step} ${y-step*tangent(i)} ${x} ${y}`;
  }
  return path;
}
// Register on first render so importing route modules stays DOM-independent.
const telemetryElement = () => class TelemetryPlot extends HTMLElement {
  constructor() {
    super();
    const root=this.attachShadow({mode:'open'});
    this.svg=svgPart('svg',{'aria-hidden':'true',part:'chart'}); root.append(this.svg);
    this.addEventListener('pointermove',e=>{
      if(e.pointerType==='mouse')this.pinned=false;
      else if(!this.touch)return;
      this.schedule(e.clientX);
    });
    this.addEventListener('pointerleave',e=>{if(e.pointerType==='mouse' && !this.pinned)this.clear();});
    this.addEventListener('pointerdown',e=>{
      if(e.pointerType!=='mouse') {this.touch=true;this.pinned=true;this.setPointerCapture(e.pointerId);this.schedule(e.clientX);}
    });
    this.addEventListener('pointerup',e=>{if(e.pointerType!=='mouse'){this.touch=false;this.schedule(e.clientX);}});
    this.addEventListener('pointercancel',()=>{this.touch=false;this.clear();});
    this.addEventListener('click',e=>{if(e.pointerType==='mouse')this.model?.open?.();});
    this.addEventListener('keydown',e=>{
      if(e.key==='Escape'){this.clear();return;}
      if(e.key==='Enter' && this.model?.open){e.preventDefault();this.model.open();return;}
      if(!['ArrowLeft','ArrowRight'].includes(e.key) || !this.points?.length)return;
      e.preventDefault();this.inspect(Math.max(0,Math.min(this.points.length-1,(this.index ?? this.points.length-1)+(e.key==='ArrowLeft'?-1:1))));
    });
    this.addEventListener('blur',()=>{if(!this.pinned)this.clear();});
    this.dismiss = e=>{if(!this.contains(e.target))this.clear();};
    this.resize=new ResizeObserver(()=>{
      cancelAnimationFrame(this.resizeFrame);
      this.resizeFrame=requestAnimationFrame(()=>{this.paint();if(this.index!=null)this.inspect(this.index);});
    });
  }
  connectedCallback(){this.resize.observe(this);}
  disconnectedCallback(){this.resize.disconnect();cancelAnimationFrame(this.resizeFrame);this.clear();}
  configure(model){
    const prior=this.model;
    this.model=model;
    if(prior && this.points===model.points && prior.mode===model.mode && prior.offline===model.offline){
      if(this.index!=null)model.preview?.(this.points[this.index]);
      return;
    }
    const latest=this.points?.at(-1)?.time;
    const stamp=this.index==null ? null : this.points?.[this.index]?.time;
    this.points=model.points;
    this.paint();
    if(latest && model.points.at(-1)?.time>latest && model.points.some(p=>p.time===latest) && !model.offline && !matchMedia('(prefers-reduced-motion:reduce)').matches){
      const previous=model.points.find(p=>p.time===latest);
      const shift=Math.min(12,Math.max(0,(this.axes?.right || 0)-(this.axes?.x(previous) || 0)));
      this.svg.querySelector('g[data-wave]')?.animate([{transform:'translateX('+shift+'px)'},{transform:'translateX(0px)'}],{duration:240,easing:'ease-out'});
    }
    if (stamp!=null) {
      const i=this.points.findIndex(p=>p.time===stamp);
      if(i<0) this.clear(); else this.inspect(i);
    }
  }
  paint(){
    if(!this.model || !this.isConnected)return;
    const {mode,offline,compact,mini}=this.model, keys=channels[mode] || [];
    const width=this.clientWidth, height=this.clientHeight;
    if(width<4 || height<4)return;
    const svg=this.svg;svg.replaceChildren();svg.setAttribute('viewBox',`0 0 ${width} ${height}`);
    const showAxis=this.dataset.variant==='history';
    const left=compact?2:3,right=width-(showAxis?32:5),top=4,bottom=height-4;
    const data=this.points, vals=data.flatMap(p=>keys.map(k=>p[k])).filter(finite);
    const peak = Math.max(1,...vals);
    const low = vals.length ? Math.min(...vals) : 0;
    const padding = Math.max(peak * .025,(peak-low) * .12);
    const autoScale = mode==='net' && !showAxis;
    const min = autoScale ? Math.max(0,low-padding) : 0;
    const max = mode==='load' ? 100 : autoScale ? peak+padding : peak*1.06;
    const end=data.at(-1)?.time;
    const span=Math.max(end-data[0]?.time, this.model.minSpan || 0);
    const x=p=>span ? right-(right-left)*(end-p.time)/span : right;
    const y=v=>bottom-(bottom-top)*(Math.max(min,Math.min(max,v))-min)/(max-min);
    this.axes={x,y,right,left};
    const grid=(yy)=>svgPart('path',{d:`M${left} ${yy}H${right}`,stroke:'#edeef0','stroke-dasharray':showAxis?'3 4':'none',fill:'none'});
    if (this.model.snapshot && (offline || !vals.length)) {
      svg.append(grid(height*.35));
      const label=svgPart('text',{part:'axis',x:width/2,y:height*.8,'text-anchor':'middle'});
      label.textContent='暂无实时速率'; svg.append(label);
      return;
    }
    for(let i=0;i<(mini?1:3);i++){
      const v=min+(max-min)*i/2, yy=y(v);svg.append(grid(yy));
      if(showAxis && vals.length && !offline){
        const label=svgPart('text',{part:'axis',x:width-2,y:Math.max(10,yy+3),'text-anchor':'end'});
        label.textContent=mode==='load'?Math.round(v)+'%':Number((v/mib).toFixed(1)); svg.append(label);
      }
    }
    if(offline || !vals.length){
      if(!mini){
        const label=svgPart('text',{part:'axis',x:width/2,y:height/2+3,'text-anchor':'middle'});
        label.textContent=offline?'节点离线 · 暂无实时数据流':'暂未上报';svg.append(label);
      }
      return;
    }
    const defs=svgPart('defs',{});svg.append(defs);
    const waves=svgPart('g',{'data-wave':''});svg.append(waves);
    keys.forEach((key,i)=>{
      const g=svgPart('linearGradient',{id:'area'+i,x1:0,y1:0,x2:0,y2:1,gradientUnits:'objectBoundingBox'});
      g.append(svgPart('stop',{offset:'0%','stop-color':colours[i],'stop-opacity':i?.07:.12}),svgPart('stop',{offset:'100%','stop-color':colours[i],'stop-opacity':0}));defs.append(g);
      let segment=[];
      const flush=()=>{
        if(!segment.length)return;
        const d=line(segment);
        waves.append(svgPart('path',{d:d+`V${bottom}H${segment[0][0]}Z`,fill:`url(#area${i})`}),
          svgPart('path',{d,fill:'none',stroke:colours[i],'stroke-width':i?1.5:2,'stroke-linecap':'round'}));segment=[];
      };
      for(const p of data) {if(finite(p[key]))segment.push([x(p),y(p[key])]);else flush();}flush();
      const last=data.at(-1);
      if(finite(last?.[key])){
        const attrs={cx:x(last),cy:y(last[key]),fill:colours[i]};
        waves.append(svgPart('circle',{...attrs,r:3.8,part:'ripple'}),svgPart('circle',{...attrs,r:2.4}));
      }
    });
  }
  schedule(clientX) {
    this.nextX=clientX;
    if(this.frame) return;
    this.frame=requestAnimationFrame(()=>{
      this.frame=0;
      if(!this.axes || !this.points.length || !channels[this.model.mode] || this.model.offline || this.model.mini)return;
      const x=this.nextX-this.getBoundingClientRect().left;
      if (x < this.axes.x(this.points[0])-4) return this.clear();
      const i=this.points.reduce((best,p,j)=>Math.abs(this.axes.x(p)-x)<Math.abs(this.axes.x(this.points[best])-x)?j:best,0);
      this.inspect(i);
    });
  }
  inspect(i) {
    const p=this.points[i],keys=channels[this.model.mode];
    if(!p || !this.axes || !keys || !keys.some(k=>finite(p[k])))return this.clear();
    this.index=i; this.mark?.remove();
    const {x,y}=this.axes, cx=x(p);
    this.mark=svgPart('g',{});this.svg.append(this.mark);
    this.mark.append(svgPart('path',{d:`M${cx} 0V${this.clientHeight}`,stroke:'#d4d4d8'}));
    keys.forEach((k,j)=>{if(finite(p[k]))this.mark.append(svgPart('circle',{cx,cy:y(p[k]),r:3.5,fill:colours[j],stroke:'white','stroke-width':1.5}));});
    if(!this.tip){
      this.tip=node('aside',{className:'a-telemetry-tip',role:'tooltip','data-snapshot':this.model.snapshot});
      (this.closest('dialog') || document.body).append(this.tip);
      document.addEventListener('pointerdown',this.dismiss,true);
    }
    const tip=this.tip;
    if(this.model.snapshot){
      tip.replaceChildren(node('strong',{},'回看 '+clockTime(p.time)),
        ...['rx','tx','cpu','mem','disk'].map(key=>snapshotRow(key,p)));
    } else tip.replaceChildren(node('strong',{},clockTime(p.time)),...keys.map(k=>
      node('div',{},node('span',{},names[k] || '磁盘'),node('b',{},k==='disk'?(finite(p.disk)?percent(p.disk):'当时未上报'):
        k==='mem' && finite(p.memoryUsed)?units(k,p[k])+' · '+binaryBytes(p.memoryUsed):units(k,p[k])))));
    const rect=this.getBoundingClientRect(), px=rect.left+cx, w=tip.offsetWidth,h=tip.offsetHeight;
    const stage=this.model.snapshot && this.closest('.nm-stage')?.getBoundingClientRect();
    const left=Math.max(6,stage ? stage.left : 0);
    const right=Math.min(innerWidth-6,stage ? stage.right : innerWidth);
    const tipX=px+w+10<=right ? px+10 : px-w-10;
    tip.style.left=Math.min(innerWidth-w-6,Math.max(left,Math.min(right-w,tipX)))+'px';
    tip.style.top=Math.max(6,Math.min(innerHeight-h-6,rect.top-h>10?rect.top-h-4:rect.bottom+4))+'px';
    this.model.preview?.(p);
  }
  clear(){
    this.pinned=false;cancelAnimationFrame(this.frame);this.frame=0;this.mark?.remove();this.tip?.remove();this.tip=null;
    document.removeEventListener('pointerdown',this.dismiss,true);
    if(this.index!=null)this.model?.preview?.(null);
    this.index=null;
  }
};
export function plot(id,mode='net',variant='main'){
  if (!customElements.get('qch-telemetry')) customElements.define('qch-telemetry',telemetryElement());
  return node('qch-telemetry',{'data-plot-agent':id,'data-mode':mode,'data-variant':variant,
    tabindex:variant==='mini'?null:'0','aria-label':(mode==='load'?'资源负载':'网络吞吐')+'趋势'});
}

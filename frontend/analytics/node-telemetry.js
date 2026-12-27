import { panelClockTime as clockTime } from './appearance.js';
import { node, list, pathID } from './ui.js';

const mib = 1024 ** 2;
const finite = Number.isFinite;
export const rate = value => finite(value) ? (value / mib).toFixed(2) : '—';
// One scale for the whole range: chart, summaries, inspection and sample rows.
export function historyRateScale(points) {
  let peak = 0;
  for (const {rx, tx} of points) {
    if (finite(rx)) peak = Math.max(peak, rx);
    if (finite(tx)) peak = Math.max(peak, tx);
  }
  const divisor = peak >= mib ? mib : peak >= 1024 ? 1024 : 1;
  const unit = divisor === mib ? 'MiB/s' : divisor === 1024 ? 'KiB/s' : 'B/s';
  function format(value) {
    if (!finite(value)) return '—';
    const scaled = value / divisor;
    if (scaled > 0 && scaled < .01) return String(Number(scaled.toPrecision(2)));
    return scaled.toFixed(2);
  }
  return {unit, format, peak, tick: value => String(Number((value / divisor).toPrecision(3)))};
}
export const percent = value => finite(value) ? value.toFixed(1) + '%' : '—';
export { clockTime };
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
function totalBytes(metrics) {
  const {network_rx_bytes: rx, network_tx_bytes: tx} = metrics;
  return finite(rx) && finite(tx) ? rx + tx : null;
}
export function snapshot(agent) {
  const m = agent.metrics || {};
  const live = agent.status === 'online';
  const network = live && m.network_available && m.network_rate_available !== false;
  return {
    time:Date.parse(m.collected_at || agent.last_seen), rx:network ? m.network_rx_bps : null, tx:network ? m.network_tx_bps : null,
    cores:m.cpu_cores, cpu:live && m.cpu_available ? m.cpu_percent : null,
    total:m.network_available ? totalBytes(m) : null,
    mem:live && m.memory_available && m.memory_total_bytes ? 100*m.memory_used_bytes/m.memory_total_bytes : null,
    disk:live && m.disk_available && m.disk_total_bytes ? 100*m.disk_used_bytes/m.disk_total_bytes : null,
    memoryUsed:m.memory_available ? m.memory_used_bytes : null, memoryTotal:m.memory_available ? m.memory_total_bytes : null,
    diskUsed:m.disk_available ? m.disk_used_bytes : null, diskTotal:m.disk_available ? m.disk_total_bytes : null,
  };
}
export function historyPoint(p) {
  const network = p.network_rate_available !== false;
  return {
    archived: true, time: Date.parse(p.sampled_at), cores: p.cpu_cores,
    cpu: p.cpu_available === false ? null : p.cpu_percent,
    mem: p.memory_available === false ? null : p.memory_percent,
    memoryUsed: p.memory_available === false ? null : p.memory_used_bytes,
    memoryTotal: p.memory_available === false ? null : p.memory_total_bytes,
    disk: finite(p.disk_used_bytes) && p.disk_total_bytes > 0 ? 100 * p.disk_used_bytes / p.disk_total_bytes : null,
    diskUsed: p.disk_used_bytes, diskTotal: p.disk_total_bytes,
    rx: network ? p.rx_rate_bps : null, tx: network ? p.tx_rate_bps : null,
    total: totalBytes(p),
  };
}

// Only the control plane records history. A tab's polling cadence must not
// change the density of the curve or fill gaps between saved reports.
const archiveInterval = 60_000;
const historyMinutes = 30;
const historyWindow = historyMinutes * archiveInterval;
const archiveGap = 1.5 * archiveInterval;

// Calculate gaps before downsampling; widely separated display points can
// still belong to one uninterrupted series of database samples.
export function markArchiveGaps(points) {
  let group = 0;
  for (let i = 0; i < points.length; i++) {
    if (i && points[i].time - points[i-1].time > archiveGap) group++;
    points[i].group = group;
  }
}

export function telemetryStore(ctx, onHistory) {
  const entries = new Map();
  let pending = 0;

  async function read(id, entry) {
    entry.loading = true;
    pending++;
    const start = (entry.offlineAt ?? Date.now()) - historyWindow;
    const last = entry.points.at(-1)?.time;
    // Include the last timestamp again to handle sub-millisecond timestamps
    // and replace that boundary point, not append a duplicate.
    const cursor = entry.nextRead && entry.offlineAt === null && last > start ? last : start;
    const since = new Date(cursor).toISOString();
    try {
      const query = new URLSearchParams({since, limit: historyMinutes * 2});
      const rows = await ctx.api('/metrics/'+pathID(id)+'?'+query, {signal: ctx.signal});
      if (!ctx.current() || entries.get(id) !== entry || !ctx.can('metrics.read')) return;
      const retained = entry.points.filter(p => p.time >= start && p.time < cursor);
      const incoming = list(rows).map(historyPoint).filter(p => p.time >= cursor);
      entry.points = retained.concat(incoming);
      markArchiveGaps(entry.points);
      entry.error = false;
      entry.nextRead = Date.now() + archiveInterval;
    } catch (error) {
      if (error.intentionalCancellation) {
        entry.nextRead = 0;
        return;
      }
      if ([401,403,404].includes(error.status)) entry.points = [];
      entry.error = true;
      entry.nextRead = Date.now() + archiveInterval / 2;
    } finally {
      entry.loading = false;
      pending--;
      if (ctx.current()) onHistory();
    }
  }

  return {
    observe(agents) {
      const allowed = new Set(ctx.can('metrics.read') ? agents.map(a => a.id) : []);
      for (const id of entries.keys()) if (!allowed.has(id)) entries.delete(id);
      for (const agent of agents) {
        if (!allowed.has(agent.id)) continue;
        // An offline node still has history ending at its last report.
        const reported = Date.parse(agent.metrics?.collected_at || agent.last_seen);
        const offlineAt = agent.status !== 'online' && reported > 0 ? reported : null;
        const previous = entries.get(agent.id);
        if (previous?.offlineAt !== offlineAt) {
          entries.set(agent.id, {offlineAt, points: previous?.points ?? [], nextRead: 0});
        }
      }
    },
    get(id) { return entries.get(id)?.points ?? []; },
    refresh() {
      for (const entry of entries.values()) entry.nextRead = 0;
    },
    emptyLabel(id) {
      const entry = entries.get(id);
      if (!entry) return '无指标查看权限';
      if (entry.error) return '历史指标读取失败';
      return entry.nextRead ? '暂无历史速率' : '正在读取历史指标…';
    },
    hydrate(ids) {
      if (document.hidden || !ctx.can('metrics.read') || !ctx.current()) return;
      for (const id of ids) {
        if (pending >= 3) break;
        const entry = entries.get(id);
        if (entry && !entry.loading && Date.now() >= entry.nextRead) void read(id, entry);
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
    this.attachShadow({mode:'open'});
  }
  initialize(){
    this.svg=svgPart('svg',{'aria-hidden':'true',part:'chart'});
    this.shadowRoot.append(this.svg);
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
  connectedCallback(){this.resize?.observe(this);}
  disconnectedCallback(){
    if (!this.resize) return;
    this.resize.disconnect();cancelAnimationFrame(this.resizeFrame);this.clear();
  }
  configure(model){
    if (!this.svg) {
      this.initialize();
      if (this.isConnected) this.resize.observe(this);
    }
    const prior=this.model;
    this.model=model;
    if(prior && this.points===model.points && prior.mode===model.mode && prior.emptyLabel===model.emptyLabel){
      if(this.index!=null)model.preview?.(this.points[this.index]);
      return;
    }
    const latest=this.points?.at(-1)?.time;
    const stamp=this.index==null ? null : this.points?.[this.index]?.time;
    this.points=model.points;
    this.paint();
    if(latest && model.points.at(-1)?.time>latest && model.points.some(p=>p.time===latest) && !matchMedia('(prefers-reduced-motion:reduce)').matches){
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
    const {mode,compact,mini}=this.model, keys=channels[mode] || [];
    const width=this.clientWidth, height=this.clientHeight;
    if(width<4 || height<4)return;
    const svg=this.svg;svg.replaceChildren();svg.setAttribute('viewBox',`0 0 ${width} ${height}`);
    const showAxis=this.dataset.variant==='history';
    const scale = this.model.rateScale;
    const left=compact?2:3,right=width-(showAxis?38:5),top=4,bottom=height-4;
    const data=this.points, vals=data.flatMap(p=>keys.map(k=>p[k])).filter(finite);
    const peak = Math.max(1,...vals);
    const low = vals.length ? Math.min(...vals) : 0;
    const padding = Math.max(peak * .025,(peak-low) * .12);
    const autoScale = mode==='net' && !showAxis;
    const min = autoScale ? Math.max(0,low-padding) : 0;
    const max = mode==='load' ? 100 : autoScale ? peak+padding : peak*1.06;
    const end=data.at(-1)?.time;
    const span=end-data[0]?.time;
    const x=p=>span ? right-(right-left)*(end-p.time)/span : right;
    const y=v=>bottom-(bottom-top)*(Math.max(min,Math.min(max,v))-min)/(max-min);
    this.axes={x,y,right,left};
    const grid=(yy)=>svgPart('path',{d:`M${left} ${yy}H${right}`,stroke:'#edeef0',fill:'none'});
    if (this.model.snapshot && !vals.length) {
      svg.append(grid(height*.35));
      const label=svgPart('text',{part:'axis',x:width/2,y:height*.8,'text-anchor':'middle'});
      label.textContent=this.model.emptyLabel; svg.append(label);
      return;
    }
    for(let i=0;i<(mini?1:3);i++){
      const v=min+(max-min)*i/2, yy=y(v);svg.append(grid(yy));
      if(showAxis && vals.length && (scale?.peak !== 0 || i === 0)){
        const label=svgPart('text',{part:'axis',x:width-2,y:Math.max(10,yy+3),'text-anchor':'end'});
        label.textContent = scale ? (scale.peak ? scale.tick(v) : '0 ' + scale.unit) : Math.round(v) + '%';
        svg.append(label);
      }
    }
    if(!vals.length){
      if(!mini){
        const label=svgPart('text',{part:'axis',x:width/2,y:height/2+3,'text-anchor':'middle'});
        label.textContent=this.model.emptyLabel || '暂无采样';svg.append(label);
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
        if (segment.length === 1) {
          const [cx,cy] = segment[0];
          waves.append(svgPart('circle',{cx,cy,r:2.4,fill:colours[i]}));
          segment=[];
          return;
        }
        const d=line(segment);
        waves.append(svgPart('path',{d:d+`V${bottom}H${segment[0][0]}Z`,fill:`url(#area${i})`}),
          svgPart('path',{d,fill:'none',stroke:colours[i],'stroke-width':i?1.5:2,'stroke-linecap':'round'}));segment=[];
      };
      let previous;
      for (const p of data) {
        if (previous && p.group !== previous.group) flush();
        if (finite(p[key])) segment.push([x(p),y(p[key])]);
        else flush();
        previous = p;
      }
      flush();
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
      if(!this.axes || !this.points.length || !channels[this.model.mode] || this.model.mini)return;
      const x=this.nextX-this.getBoundingClientRect().left;
      if (x < this.axes.x(this.points[0])-4) return this.clear();
      const i=this.points.reduce((best,p,j)=>Math.abs(this.axes.x(p)-x)<Math.abs(this.axes.x(this.points[best])-x)?j:best,0);
      this.inspect(i);
    });
  }
  inspect(i) {
    const p=this.points[i],keys=channels[this.model.mode];
    if (!p || !this.axes || !keys) return this.clear();
    if (this.dataset.variant !== 'history' && !keys.some(k => finite(p[k]))) return this.clear();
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
    } else {
      const scale = this.model.rateScale;
      tip.replaceChildren(node('strong', {}, clockTime(p.time)), ...keys.map(key => {
        let value = '—';
        if (finite(p[key])) {
          value = scale ? scale.format(p[key]) + ' ' + scale.unit : units(key, p[key]);
          if (key === 'mem' && finite(p.memoryUsed)) value += ' · ' + binaryBytes(p.memoryUsed);
        }
        return node('div', {}, node('span', {}, names[key]), node('b', {}, value));
      }));
    }
    const rect=this.getBoundingClientRect(), px=rect.left+cx, w=tip.offsetWidth,h=tip.offsetHeight;
    const stage=this.model.snapshot && this.closest('.nm-stage')?.getBoundingClientRect();
    const left=Math.max(6,stage ? stage.left : 0);
    const right=Math.min(innerWidth-6,stage ? stage.right : innerWidth);
    const tipX=px+w+10<=right ? px+10 : px-w-10;
    tip.dataset.left=Math.min(innerWidth-w-6,Math.max(left,Math.min(right-w,tipX)))+'px';
    tip.dataset.top=Math.max(6,Math.min(innerHeight-h-6,rect.top-h>10?rect.top-h-4:rect.bottom+4))+'px';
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

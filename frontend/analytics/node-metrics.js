import {dialogContext} from './loading.js';
import {node,button,actions,stack,table,muted,notice,list,pathID} from './ui.js';
import {date} from './operations.js';
import {historyPoint,markArchiveGaps,plot,percent,rate} from './node-telemetry.js';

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
export function nodeMetrics(ctx,agent) {
  const ranges=[[1,'1 小时'],[6,'6 小时'],[24,'24 小时'],[168,'7 天']];
  const tabs=node('div',{className:'nm-tabs','aria-label':'历史时间范围'});
  const content=node('div',{className:'nm-history'});
  const progress=muted('正在读取指标…');
  progress.setAttribute('role','status');
  const error=notice('');
  const box=ctx.dialog(agent.name+' · 指标历史',stack(tabs,progress,error,content),{surface:'a-node-sheet a-history-sheet',glyph:'cpu'});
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
    progress.hidden=false;
    error.textContent='';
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
      const graphs=[];
      const panels=[['load','CPU 与内存',[['cpu','CPU'],['mem','内存']]],['net','网络收发',[['rx','接收'],['tx','发送']]]].map(([mode,title,channels])=>{
        const graph=plot(agent.id,mode,'history');graphs.push([graph,mode]);
        const summary=channels.map(([key,label])=>{
          const values=points.map(p=>p[key]).filter(Number.isFinite);
          if(!values.length)return muted(label+' · 暂无采样');
          const format=mode==='load'?percent:v=>rate(v)+' MiB/s';
          return muted(label+' · 均值 '+format(values.reduce((a,b)=>a+b,0)/values.length)+' / 峰值 '+format(values.reduce((a,b)=>Math.max(a,b),0)));
        });
        return node('section',{className:'nm-history-panel'},node('h3',{},title),node('div',{className:'nm-history-summary'},summary),graph);
      });
      const records=node('details',{className:'a-node-fold'},node('summary',{},'采样明细 · '+points.length+' 条'));
      records.addEventListener('toggle',()=>{
        if(!records.open || records.children.length>1)return;
        records.append(table(['采样时间','CPU','内存','接收 MiB/s','发送 MiB/s'],[...points].reverse().map(p=>()=>[date(new Date(p.time).toISOString()),percent(p.cpu),percent(p.mem),rate(p.rx),rate(p.tx)]),{label:'节点历史指标',paginate:24}));
      });
      content.replaceChildren(...panels,records);
      for(const [el,mode] of graphs)el.configure({points:graphPoints,mode});
    } catch(e){
      if(!signal.aborted && local.current()){
        if([401,403,404].includes(e.status)){content.replaceChildren();loadedHours=undefined;}
        error.textContent=e.message;
      }
    } finally{
      if(!signal.aborted && local.current()){
        progress.hidden=true;
        refresh.disabled=false;
      }
    }
  }
  void read();
}

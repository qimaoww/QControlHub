import {node, button, icon, muted, actions, link, pathID, statusBadge} from './ui.js';
import {snapshot, binaryBytes, unitsPair, clockTime, rate, percent, plot} from './node-telemetry.js';
import {date} from './operations.js';
import {nodeName} from './node-region.js';

const sinceFormatter=new Intl.RelativeTimeFormat('zh-CN',{numeric:'auto'});
function relative(agent){
  const time=Date.parse(agent.last_seen);
  if(!Number.isFinite(time) || time<=0)return '暂无记录';
  const seconds=(time-Date.now())/1000,elapsed=Math.abs(seconds);
  const [scale,unit]=elapsed<60?[1,'second']:elapsed<3600?[60,'minute']:elapsed<86400?[3600,'hour']:[86400,'day'];
  return sinceFormatter.format(Math.round(seconds/scale),unit);
}
function bar(value,ratio=false){
  const root=document.createElementNS('http://www.w3.org/2000/svg','svg');
  root.setAttribute('class','nm-track'+(ratio?' nm-split':''));root.setAttribute('height','4');
  root.setAttribute('width','100%');root.setAttribute('aria-hidden','true');
  const fill=document.createElementNS(root.namespaceURI,'rect');
  fill.setAttribute('height','4');fill.setAttribute('rx','2');
  setLevel(fill,value,ratio);root.append(fill);return root;
}
function setLevel(fill,value,ratio=false){
  fill.setAttribute('width',Math.min(100,Math.max(0,value || 0))+'%');
  fill.dataset.level=ratio?'normal':value>=90?'high':value>=75?'warn':'normal';
}
const split=(a,b)=>bar(a+b>0?100*a/(a+b):0,true);
function state(agent){
  const online=agent.status==='online',offline=agent.status==='offline';
  const badge = statusBadge(online ? '在线' : offline ? '离线' : '未知', online ? 'ok' : offline ? 'bad' : '');
  badge.classList.add('nm-state');
  return badge;
}
const dataValue=(key,tag='b')=>node(tag,{'data-reading':key});
const cardCapacity=(used,total)=>Number.isFinite(used) && Number.isFinite(total) && total>0 ? unitsPair(used,total) : null;
function updateReadings(card,p,cores) {
  if(!card)return;
  const hasCores=Number.isInteger(cores) && cores>0;
  const memory=cardCapacity(p.memoryUsed,p.memoryTotal);
  const disk=cardCapacity(p.diskUsed,p.diskTotal);
  const noResources=!hasCores && !memory && !disk &&
    ![p.cpu,p.mem,p.disk].some(Number.isFinite);
  const noNetwork=!Number.isFinite(p.rx) && !Number.isFinite(p.tx);
  const fields={
    rx:rate(p.rx),tx:rate(p.tx),cpu:percent(p.cpu),mem:percent(p.mem),disk:percent(p.disk),
    cores:hasCores ? cores+' 核' : '核数未上报',
    memory:memory ?? (p.archived?'容量未记录':'容量未上报'),
    capacity:disk ?? (p.archived?'容量未记录':'容量未上报'),
  };
  if(noResources){
    fields.cores='暂无资源数据';
    fields.memory=fields.capacity='';
  }
  for(const el of card.querySelectorAll('[data-reading]')){
    const value=fields[el.dataset.reading];
    if(el.textContent!==value)el.textContent=value;
    el.toggleAttribute('data-no-value',value==='—');
  }
  for(const el of card.querySelectorAll('[data-gauge] rect')){
    const v=p[el.closest('[data-gauge]').dataset.gauge];
    setLevel(el,v);
  }
  card.toggleAttribute('data-no-resources',noResources);
  card.toggleAttribute('data-no-network',noNetwork);
  const emptyReading=card.querySelector('.nm-no-samples');
  if(emptyReading){
    const message=noResources && noNetwork?'暂无采样':noResources?'暂无资源数据':noNetwork?'暂无实时速率':'';
    emptyReading.textContent=message;
    emptyReading.hidden=!message;
  }
}
export function nodeMonitor(ctx,{regionFlag,addresses,dragControl,settings,history,canManage,toggle,expanded,openHistory,peers=()=>[]}){
  function tools(a,quick=false){
    if(a.can_manage===false && quick)return null;
    if(a.can_manage===false)return actions(link('查看实例','#node-settings?instance='+pathID(a.id)));
    const config='#live-config?agent='+pathID(a.id);
    if(quick) return node('span',{className:'nm-quick'},
      canManage(a)&&button('',()=>settings(a),{glyph:'settings',title:'节点设置','aria-label':'节点设置'}),
      ctx.can('agent-config.read')&&node('a',{className:'a-button',href:config,title:'实时配置','aria-label':'实时配置'},icon('terminal')));
    return actions(button('节点设置',()=>settings(a)),ctx.can('agent-config.read')&&link('实时配置',config));
  }
  const identity=(a,second)=>node('div',{className:'nm-id'},nodeName(ctx,a,peers()),second&&muted(second));
  function gauge(label,key,detail){
    return node('div',{'data-gauge':key},muted(label),dataValue(key),bar(null),dataValue(detail,'small'));
  }
  function card(a){
    const p=snapshot(a),m=a.metrics || {};
    const reading=(key,label)=>node('div',{},muted(label),dataValue(key),node('small',{},'MiB/s'));
    const total=m.network_available && Number.isFinite(m.network_rx_bytes) && Number.isFinite(m.network_tx_bytes)
      ? binaryBytes(m.network_rx_bytes+m.network_tx_bytes) : '—';
    const arch=a.arch || a.reported_arch || a.platform_arch;
    const seen=a.status==='online'?'刚刚':relative(a);
    const article=node('article',{className:'a-node-card','data-agent-id':a.id},
      node('header',{},identity(a,''),state(a),dragControl(a)),
      addresses(a),
      node('div',{className:'nm-stage'},node('div',{className:'nm-readings'},reading('rx','↓ 接收'),reading('tx','↑ 发送'),
        node('div',{},muted('累计收发'),node('b',{'data-no-value':total==='—'},total))),
        plot(a.id,'net','card')),
      node('div',{className:'nm-gauges'},gauge('CPU','cpu','cores'),gauge('内存','mem','memory'),gauge('磁盘','disk','capacity')),
      node('footer',{},node('span',{className:'nm-seen'+(a.status==='online'?' online':''),title:date(a.last_seen)},[seen,a.can_manage===false?'共享实例':arch].filter(Boolean).join(' · ')),tools(a)));
    const emptyReading=muted(''); emptyReading.classList.add('nm-no-samples'); emptyReading.hidden=true;
    article.querySelector('footer').insertBefore(emptyReading,article.querySelector('footer').lastElementChild);
    updateReadings(article,p,m.cpu_cores);
    return article;
  }
  function overview(a){
    const m=a.metrics || {},p=snapshot(a),online=a.status==='online',points=history.get(a.id);
    const hasSamples=Number.isFinite(p.rx) || Number.isFinite(p.tx);
    const peaks=points.flatMap(sample=>[sample.rx,sample.tx]).filter(Number.isFinite);
    const tile=(title,...children)=>node('section',{className:'nm-tile'},node('h4',{},title),...children);
    const caps=Object.entries(a.runtime || {}).filter(([,r])=>r?.installed);
    const metric=(label,value)=>node('span',{},node('b',{},value),muted(label));
    const throughput=(label,value)=>node('div',{},muted(label),node('strong',{},rate(value)),
      Number.isFinite(value) && node('small',{},'MiB/s'));
    return node('section',{className:'a-list-detail nm-overview',id:'overview-'+a.id,'aria-label':a.name+' 运行概况'},
      node('header',{},node('h3',{},'运行概况'),tools(a)),node('div',{className:'nm-mobile-ip'},addresses(a,{wrap:true})),
      node('div',{className:'nm-panels'},
        node('section',{className:'nm-plot-card'},node('div',{className:'nm-chart-header'},node('h4',{},'网络吞吐'),
          node('span',{className:'nm-live'+(online && hasSamples?' on':'')},!online?'离线':hasSamples?'实时':'暂无采样')),
          node('div',{className:'nm-headline'},throughput('↓ 接收',p.rx),throughput('↑ 发送',p.tx),
            online&&peaks.length>0&&muted('峰值 '+rate(Math.max(...peaks))+' MiB/s')),
          plot(a.id,'net'),node('div',{className:'nm-time-axis'},[points[0],points.at(-1)].map(sample=>node('span',{},sample && hasSamples?clockTime(sample.time):'')))),
        node('div',{className:'nm-tiles'},
          tile('资源负载',node('div',{className:'nm-tile-values'},metric('CPU',percent(p.cpu)),metric('内存',percent(p.mem))),bar(p.mem),muted(unitsPair(p.memoryUsed,p.memoryTotal))),
          tile('心跳延迟',node('b',{className:'nm-missing'},'暂未上报'),node('div',{className:'nm-missing-baseline'})),
          tile('活跃连接',node('b',{className:'nm-missing'},'暂未上报'),node('div',{className:'nm-missing-baseline'}),
            node('div',{className:'nm-kernels'},caps.length?caps.map(([id,r])=>node('span',{title:r.service_status},node('i',{className:online && ['active','running'].includes(r.service_status)?'on':''}),id)):muted('暂无内核运行记录'))),
          tile('流量与磁盘',node('div',{className:'nm-tile-flow'},node('b',{},'↓ '+binaryBytes(m.network_available?m.network_rx_bytes:null)),node('b',{},'↑ '+binaryBytes(m.network_available?m.network_tx_bytes:null))),
            split(m.network_rx_bytes,m.network_tx_bytes),muted('磁盘 '+percent(p.disk)+' · '+unitsPair(p.diskUsed,p.diskTotal))))),
      node('div',{className:'nm-mobile-actions'},tools(a)));
  }
  const columns=[['grip',''],['identity','节点'],['status','状态'],['ip','公网地址'],['cpu','CPU'],['mem','内存'],['disk','磁盘'],['rx','接收 MiB/s'],['tx','发送 MiB/s'],['commands','操作']];
  const cell=(key,content,attrs={})=>node('td',{className:'nm-'+key,...attrs},content);
  function table(shown,loading=false){
    const rows=loading?Array.from({length:5},()=>node('tr',{},columns.map(([key])=>cell(key,node('i',{className:'nm-skeleton'}))))):shown.flatMap(a=>{
      const p=snapshot(a), on=a.status==='online', open=expanded()===a.id;
      const address=addresses(a),net={dual:'双栈',v4:'仅 IPv4',v6:'仅 IPv6',none:'无公网地址'}[address.dataset.ipStack];
      const meter=(k,val)=>cell(k,node('div',{className:'nm-meter'},node('b',{},percent(val)),bar(val)));
      const toggleButton=button('',()=>toggle(a),{className:'nm-expand a-node-expand',glyph:'chevron',title:open?'收起详情':'展开详情','aria-label':open?'收起详情':'展开详情','aria-expanded':String(open),'aria-controls':'overview-'+a.id});
      return [node('tr',{'data-refresh-key':a.id,className:'nm-row'+(open?' expanded':''),onkeydown:e=>{
        if(e.target===e.currentTarget && ['Enter',' '].includes(e.key)){e.preventDefault();toggle(a);}
      },tabindex:'0','aria-expanded':String(open),'aria-controls':'overview-'+a.id},cell('grip',dragControl(a)),
      cell('identity',node('div',{},identity(a,a.can_manage===false?'共享实例':''),node('div',{className:'nm-phone-meta'},state(a),muted(net)))),
      cell('status',state(a)),cell('ip',address),
      on?[meter('cpu',p.cpu),meter('mem',p.mem),meter('disk',p.disk),cell('rx',rate(p.rx)),cell('tx',rate(p.tx))]:
        [cell('lastseen','最近在线 · '+relative(a),{colspan:3,title:date(a.last_seen)}),cell('norate','暂无实时速率',{colspan:2})],
      cell('commands',node('div',{},tools(a,true),toggleButton))),
      open && node('tr',{className:'a-node-detail-row','data-refresh-key':'detail-'+a.id},node('td',{colspan:columns.length},overview(a)))];
    });
    return node('div',{className:'nm-list a-table-scroll'},node('table',{'aria-label':'节点监控'},node('thead',{},node('tr',{},columns.map(([k,v])=>node('th',{scope:'col',className:'nm-'+k},v)))),node('tbody',{},rows)));
  }
  function sync(root,agents){
    const agentById=new Map(agents.map(a=>[a.id,a]));
    for(const el of root.querySelectorAll('qch-telemetry')){
      const a=agentById.get(el.dataset.plotAgent);
      if(!a)continue;
      const variant=el.dataset.variant,isCard=variant==='card';
      el.configure({points:history.get(a.id),minSpan:history.minSpan(a.id),offline:a.status!=='online',mode:el.dataset.mode,
        compact:variant!=='main',mini:variant==='mini',snapshot:isCard,
        open:isCard&&ctx.can('metrics.read')?()=>openHistory(a):null,
        preview:isCard?sample=>updateReadings(el.closest('article'),sample || snapshot(a),a.metrics?.cpu_cores):null});
    }
  }
  return {card,table,sync};
}

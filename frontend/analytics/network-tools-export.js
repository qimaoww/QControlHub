import { panelTimeZone } from "./appearance.js";
import { measurementNodeName, measurementText } from "./network-tools-privacy.js";

import { formatDiagnosticError, measurementReport, measurementRunState, measurementUnreached, pingDirections, unreached } from './measurement-reports.js';
import { redactDiagnostic } from "../modules/errors.js";

export function measurementTime(value) {
  const date = new Date(value);
  if (!Number.isFinite(date.getTime())) return '—';
  return new Intl.DateTimeFormat('sv-SE',{timeZone:panelTimeZone(),year:'numeric',month:'2-digit',day:'2-digit',
    hour:'2-digit',minute:'2-digit',second:'2-digit',hourCycle:'h23'}).format(date);
}

// Export only the selected immutable measurement snapshot. Canvas drawing does
// not capture the page, load remote media, or upload account/measurement data.
export async function downloadMeasurementImage(session, maskIPs, canContinue = () => true, archiveTime) {
  const styles = getComputedStyle(document.documentElement);
  const theme = Object.fromEntries(["ink", "soft-ink", "paper", "border", "tint"].map(key => [key, styles.getPropertyValue(`--${key}`).trim()]));
  const family = getComputedStyle(document.body).fontFamily;
  const req = session.request, p = req.parameters;
  const tool = {ping:"Ping",traceroute:"NextTrace",mtr:"NextTrace MTR",iperf3:"iperf3"}[p.tool];
  const states = {running:"测量中",preparing:"准备中",ready:"已就绪",stopping:"停止中",cleanup_pending:"等待确认资源回收",succeeded:"已完成",failed:"失败",canceled:"已停止"};
  const state = value => states[value] || value;
  const runState = measurementRunState(session);
  const errorSummary = message => measurementText(redactDiagnostic(formatDiagnosticError(p.tool, message)), maskIPs);
  function endpointLines(ep) {
    return [measurementNodeName(ep, maskIPs), measurementText(ep.address, maskIPs)].filter(Boolean);
  }
  function endpoints(reverse, from = req.node1, to = req.node2) {
    const first = endpointLines(from);
    const second = endpointLines(to);
    reverse = reverse || p.reverse;
    return {type:"endpoints", items:[["来源", reverse ? second : first], ["目标", reverse ? first : second]]};
  }
  const blocks = [];
  blocks.push({type:"heading",title:tool,detail:p.protocol.toUpperCase(),status:measurementUnreached(session) ? "未到达" : state(runState),time:archiveTime || measurementTime(session.created_at),private:maskIPs});
  const parameters = p.tool === "iperf3"
    ? [["测试时长",`${p.duration} s`],["并发流",String(p.streams)],["目标端口",String(p.port)],[p.protocol==="udp"?"UDP 数据报":"缓冲区",`${p.size} 字节`]]
    : [[p.tool==="mtr"?"轮数":p.tool==="traceroute"?"每跳探测":"探测次数",String(p.count)],["间隔",`${p.interval_ms} ms`],["单次超时",`${p.timeout_ms} ms`],[p.tool==="ping"?"ICMP 负载":"总包长",`${p.size} 字节`],
      ...(["traceroute","mtr"].includes(p.tool)?[["最大跳数",String(p.max_hops)],["IP 查询提供方",p.provider],...(p.protocol!=="icmp"?[["目标端口",String(p.port)]]:[])]:[])];
  if (p.reverse) parameters.push(["方向","反向测速"]);
  if (session.byte_limit>0) parameters.push(["共享流量预算",`${session.byte_limit/1048576} MiB`]);
  blocks.push({type:"facts",items:parameters});
  const measurements = p.tool === 'ping' ? pingDirections(session) : Object.values(session.results || {})
    .filter(r => !r.id.endsWith('-server')).map(result => ({result,reverse:result.id.endsWith('-reverse')}));
  for (const [index, direction] of measurements.entries()) {
    const {reverse, first, second, result:r} = direction;
    const title = direction.label || (reverse ? '回程' : '去程');
    const status = !r ? '尚无结果' : runState !== session.state ? state(runState)
      : r.stage === 'installing' ? '正在安装诊断工具'
      : r.state === 'succeeded' && unreached(r.output) ? '未到达' : state(r.state);
    blocks.push({type:'direction',title,status},endpoints(reverse,first,second));
    if (!r) continue;
    // Render each direction off-screen with the shared engine. The live DOM
    // may be on a different direction, in graph mode or mid-poll.
    const host = measurementReport(session, {
      masked:() => maskIPs, view:{reverse}, preferences:new Map([['mtr_view','data']]),
    });
    const metrics = [...host.querySelectorAll('.mr-stat')].map(el => ({
      label:el.firstChild.textContent, value:el.lastChild.firstChild.textContent,
      unit:el.lastChild.querySelector('.a-muted')?.textContent || '',
    }));
    if (metrics.length) blocks.push({type:'metrics',items:metrics});
    const note = host.querySelector('.a-tools-foot');
    if (note) blocks.push({type:'note',parts:[{text:note.textContent,color:theme['soft-ink']}]});
    const error = r.error || r.output?.error;
    if (error && session.state !== "canceled" && error !== "测量已停止") blocks.push({type:"note",parts:[{text:errorSummary(error),color:theme["soft-ink"]}]});
    function table(title,headings,values) {
      const rows = values.map(row => row.map(cell => [{text:measurementText(String(cell),maskIPs),color:theme.ink}]));
      blocks.push({type:'table',title,headings,rows});
    }
    if (p.tool === 'ping') {
      const row = host.querySelectorAll('.mr-ping')[index];
      const columns = [1,3,4,5,6,7];
      if (row) table('延迟统计',['平均延迟','最小 (ms)','最大 (ms)','标准差 (ms)','丢包','发 / 收'],
        [columns.map(index => row.children[index].textContent)]);
    } else if (p.tool === 'traceroute') {
      const paths = [...host.querySelectorAll('.mr-path')];
      if (paths.length) table('路由明细',['跳数','响应主机','归属','各次延迟 (ms)'],paths.map(path => [
        path.closest('.mr-hop').firstChild.textContent,path.querySelector('b').textContent,
        [...path.querySelectorAll('.a-muted')].map(n=>n.textContent).join(' · '),
        [...path.querySelector('.mr-rtt').children].map(n=>n.textContent).join(' / '),
      ]));
    } else {
      const data = host.querySelector('table');
      if (data) table(p.tool === 'mtr' ? '逐跳统计' : '测速过程', [...data.querySelectorAll('th')].map(th=>th.textContent),
        [...data.tBodies[0].rows].map(row => [...row.cells].map(c=>[...c.childNodes].map(n=>n.innerText || n.textContent).join(' '))));
    }
    if (!r.output && !error) blocks.push({type:'note',parts:[{text:r.stage==='installing'?'正在安装诊断工具':'尚无结果',color:theme['soft-ink']}]});
  }
  if(!measurements.length) blocks.push(endpoints(false), {type:"note",parts:[{text:session.state==="preparing"?"等待 Agent 执行":"尚无结果",color:theme["soft-ink"]}]});
  if(p.tool==="iperf3" && req.target_mode!=="ip") {
    const server=session.results?.[session.id+"-server"];
    const error = server?.error || server?.output?.error;
    if (error) blocks.push({type:"note",parts:[{text:errorSummary(error),color:theme["soft-ink"]}]});
    if(server && !server.cleaned) blocks.push({type:"note",parts:[{text:["succeeded","failed","canceled","cleanup_pending","stopping"].includes(session.state)?"服务端回收尚未确认":server.state==="ready"?"服务端已就绪":"服务端准备中",color:theme["soft-ink"]}]});
  }
  await document.fonts.ready;
  const width=1600,pad=48,content=width-2*pad;
  const canvas=document.createElement("canvas"), ctx=canvas.getContext("2d");
  if(!ctx) throw new Error("浏览器无法生成图片");
  const font=(size,weight=400)=>`${weight} ${size}px ${family}`;
  const wrap=(value,maxWidth,size,weight=400)=>{
    ctx.font=font(size,weight);const lines=[];
    for(const part of String(value).split("\n")) {
      let current="";
      for(const char of part) {if(current && ctx.measureText(current+char).width>maxWidth){lines.push(current);current="";}current+=char;}
      lines.push(current);
    }
    return lines;
  };
  const text=(value,x,y,size=16,color=theme.ink,weight=400)=>{ctx.font=font(size,weight);ctx.fillStyle=color;ctx.fillText(String(value),x,y);};
  const rule=y=>{ctx.strokeStyle=theme.border;ctx.lineWidth=1;ctx.beginPath();ctx.moveTo(pad,y+.5);ctx.lineTo(width-pad,y+.5);ctx.stroke();};
  let height=pad;
  // Measure every row before allocating the final bitmap; nothing is cropped.
  for(const block of blocks) {
    block.y=height;
    switch(block.type) {
      case "heading": block.height=104;break;
      case "facts":
        block.columns=4;block.cellWidth=content/4;
        block.items=block.items.map(([label,value])=>({label,lines:wrap(value,block.cellWidth-24,16)}));
        block.rowHeights=[];
        for(let i=0;i<block.items.length;i+=4) block.rowHeights.push(28+Math.max(...block.items.slice(i,i+4).map(item=>item.lines.length))*24);
        block.height=block.rowHeights.reduce((a,b)=>a+b,0)+24;break;
      case "direction":block.height=62;break;
      case "endpoints":
        block.items=block.items.map(([label,lines])=>({label,lines:lines.flatMap((line,i)=>wrap(line,content/2-32,i?14:19,i?400:600).map(text=>({text,secondary:i>0})))}));
        block.height=32+Math.max(...block.items.map(item=>item.lines.length))*28+18;break;
      case "metrics":
        block.cellWidth=content/block.items.length;
        block.items=block.items.map(item=>({...item,lines:wrap(item.value,block.cellWidth-92,32,600)}));
        block.height=56+Math.max(...block.items.map(item=>item.lines.length))*40+26;break;
      case "note":
        block.lines=block.parts.flatMap(part=>wrap(part.text,content,15).map(text=>({text,color:part.color})));
        block.height=block.lines.length*24+20;break;
      case "table": {
        const weights=block.headings.map(h=>h==="跳数"?.55:h==="归属"?3.6:h==="响应主机"?3.2:["响应地址","网络"].includes(h)?1.8:h.includes("延迟")?2.5:h==="ASN"?1:h.includes("时间段")?1.6:1.25);
        const total=weights.reduce((a,b)=>a+b,0);
        block.widths=weights.map(w=>content*w/total);
        block.grid=[block.headings.map(text=>[{text,color:theme["soft-ink"]}]),...block.rows].map((row,index)=>{
          const cells=row.map((parts,i)=>({lines:parts.flatMap(part=>wrap(part.text,block.widths[i]-24,index?16:14,index?400:600).map(text=>({text,color:part.color})))}));
          return {cells,height:Math.max(...cells.map(c=>c.lines.length),1)*24+24};
        });
        block.height=42+block.grid.reduce((sum,row)=>sum+row.height,0)+28;break;
      }
    }
    height+=block.height;
  }
  height+=24;
  if(height>30000) throw new Error("结果过长，无法导出为单张图片");
  canvas.width=width;canvas.height=height;
  ctx.fillStyle=theme.paper;ctx.fillRect(0,0,width,height);ctx.textBaseline="top";
  for(const block of blocks) {
    const y=block.y;
    switch(block.type) {
      case "heading":
        text(block.title,pad,y,34,theme.ink,600);
        ctx.font=font(34,600);const titleWidth=ctx.measureText(block.title).width;
        text(block.detail,pad+titleWidth+24,y+14,16,theme["soft-ink"]);
        ctx.font=font(16);
        text(block.status,width-pad-ctx.measureText(block.status).width,y+14,16,theme["soft-ink"]);
        text(block.time,pad,y+56,15,theme["soft-ink"]);
        if(block.private) text("IP 已隐藏",width-pad-ctx.measureText("IP 已隐藏").width,y+56,15,theme["soft-ink"]);
        rule(y+86);break;
      case "facts": {
        let rowY=y;
        block.items.forEach((item,i)=>{if(i>0 && i%4===0) rowY+=block.rowHeights[i/4-1];const x=pad+(i%4)*block.cellWidth;text(item.label,x,rowY,13,theme["soft-ink"]);item.lines.forEach((line,j)=>text(line,x,rowY+23+j*24));});
        rule(y+block.height-8);break;
      }
      case "direction":text(block.title,pad,y+18,22,theme.ink,600);text(block.status,pad+76,y+24,15,theme["soft-ink"]);break;
      case "endpoints":
        block.items.forEach((item,i)=>{const x=pad+i*content/2;text(item.label,x,y,13,theme["soft-ink"]);item.lines.forEach((line,j)=>text(line.text,x,y+25+j*28,line.secondary?14:19,line.secondary?theme["soft-ink"]:theme.ink,line.secondary?400:600));});break;
      case "metrics":
        rule(y);
        block.items.forEach((item,i)=>{const x=pad+i*block.cellWidth;text(item.label,x,y+18,14,theme["soft-ink"]);item.lines.forEach((line,j)=>text(line,x,y+46+j*40,32,theme.ink,600));ctx.font=font(32,600);const valueWidth=ctx.measureText(item.lines.at(-1)).width;text(item.unit,x+valueWidth+10,y+59+(item.lines.length-1)*40,14,theme["soft-ink"]);});
        rule(y+block.height-18);break;
      case "note":block.lines.forEach((line,i)=>text(line.text,pad,y+i*24,15,line.color));break;
      case "table": {
        text(block.title,pad,y,17,theme.ink,600);
        let rowY=y+36;
        block.grid.forEach((row,index)=>{
          if(index===0 || index%2===0){ctx.fillStyle=theme.tint || theme.paper;ctx.fillRect(pad,rowY,content,row.height);}
          let x=pad;
          row.cells.forEach((cell,i)=>{cell.lines.forEach((line,j)=>text(line.text,x+12,rowY+12+j*24,index?16:14,line.color,index?400:600));x+=block.widths[i];});
          rowY+=row.height;rule(rowY);
        });break;
      }
    }
  }
  const blob=await new Promise(resolve=>canvas.toBlob(resolve,"image/png"));
  if(!blob) throw new Error("图片生成失败");
  if(!canContinue()) return;
  const url=URL.createObjectURL(blob),link=document.createElement("a");
  link.href=url;link.download=`${p.tool}-${new Date(session.created_at).toISOString().replace(/[:.]/g,"-")}${maskIPs?"-redacted":""}.png`;
  link.click();setTimeout(()=>URL.revokeObjectURL(url),30000);
}

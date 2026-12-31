import { applyAppearance } from '../analytics/appearance.js';
import { networkToolsPage } from '../analytics/network-tools.js';
import { downloadMeasurementImage } from '../analytics/network-tools-export.js';
import { bindResourcePickers } from '../analytics/resource-picker.js';
import { node, button } from '../analytics/ui.js';
import { assert, assertNeutralError, waitFor, testNotifications, toast } from './assertions.mjs';
import { createReadCoordinator, readsAffectedByWrite } from '../modules/read-coordinator.js';

async function checkHistoryRaces(ctx, host, refresh, records) {
  const original = ctx.api;
  const selected = () => host.querySelector('.a-tools-results-body').dataset.record;
  const action = label => [...host.querySelectorAll('button')].find(b => b.textContent === label);
  const choose = tool => host.querySelector(`[aria-label="诊断工具"] [data-choice="${tool}"]`).click();
  const canceled = [];
  const observer = new MutationObserver(changes => {
    for (const change of changes) for (const node of change.addedNodes) {
      if (node.textContent.includes('读取已取消')) canceled.push(node.textContent);
    }
  });
  observer.observe(document.body, {subtree:true, childList:true});
  let hold = false, failure = false;
  const pending = [], writes = [];
  let historyReads = 0;
  const reader = createReadCoordinator((path, options) => {
    if (path.startsWith('/network-diagnostics?tool=')) {
      historyReads++;
      if (hold) return new Promise(resolve => pending.push({resolve, signal:options.signal}));
      if (failure) throw Object.assign(new Error('历史服务故障'), {status:500});
    }
    return original(path, options);
  });
  const latest = structuredClone(records[0]);
  latest.id = 'ndg_new';
  latest.created_at = new Date(Date.parse(latest.created_at) + 60000).toISOString();
  latest.results = {};
  ctx.api = async (path, options = {}) => {
    if (options.method !== 'POST') return reader.read(path, options);
    if (path === '/network-diagnostics') {
      assert.equal(options.body.parameters.duration, 10, '隐藏的测速时长污染 Ping 请求');
      assert.equal(options.body.parameters.max_hops, 30, '隐藏的跳数污染 Ping 请求');
    }
    writes.push(path);
    const matches = readsAffectedByWrite(path);
    reader.invalidate(matches);
    try {
      if (path === '/network-diagnostics') records.unshift(latest);
      latest.state = path.endsWith('/stop') ? 'canceled' : 'running';
      await new Promise(resolve => setTimeout(resolve, 0));
    } finally { reader.invalidate(matches); }
  };
  try {
    const previous = selected();
    failure = true;
    await refresh();
    assert.equal(selected(), previous, '500 错误清空了有效记录');
    assert.ok(toast('历史服务故障') && !host.querySelector('.a-tools-results-body .a-notice'), '读取失败未浮动提示或插入了横幅');
    assertNeutralError(toast('历史服务故障'));
    failure = false;
    await refresh();
    await waitFor(() => !toast('历史服务故障'), '重新读取未恢复');
    failure = true;
    await refresh();
    failure = false;
    hold = true;
    let prior;
    for (const tool of ['traceroute','mtr','iperf3','ping']) {
      choose(tool);
      assert.ok(!toast('历史服务故障'), '跨工具串显错误');
      if (prior) {
        assert.ok(prior.signal.aborted, '旧工具请求未被中止');
        prior.resolve([]);
      }
      await Promise.resolve();
      assert.ok(pending.length === 1 && !pending[0].signal.aborted, '切换后未立即读取 '+tool);
      prior = pending.shift();
    }
    hold = false;
    const before = historyReads;
    reader.invalidate(readsAffectedByWrite('/network-diagnostics'));
    prior.resolve([]);
    await waitFor(() => !host.querySelector('.a-tools-results-body[aria-busy]'), '取消后读取未收尾');
    assert.equal(selected(), previous, '无替代请求时清空了记录');
    await waitFor(() => historyReads > before && selected() === previous, '取消后轮询未恢复');
    for (const [label, path, expected] of [
      ['开始测试', '/network-diagnostics', '停止'],
      ['停止', '/network-diagnostics/ndg_new/stop', '重试'],
      ['重试', '/tasks/ndg_new/retry', '停止'],
    ]) {
      hold = true;
      document.dispatchEvent(new Event('visibilitychange'));
      const poll = await waitFor(() => pending.shift(), '未启动后台读取');
      hold = false;
      const control = action(label);
      assert.ok(control && !control.disabled, label+' 不可用');
      const started = performance.now();
      control.click();
      assert.equal(writes.at(-1), path);
      assert.ok(poll.signal.aborted, '写入未失效后台读取');
      await waitFor(() => selected() === latest.id && action(expected), label+' 后没有立即刷新');
      assert.ok(performance.now() - started < 1500, label+' 依赖下次轮询才刷新');
      poll.resolve([]);
    }
    assert.equal(canceled.length, 0, '写入或切换时闪现读取已取消');
  } finally {
    observer.disconnect();
    reader.clear();
    ctx.api = original;
    if (records[0] === latest) records.shift();
    await refresh();
  }
}

// Inspect the text actually drawn into the PNG, including off-screen return paths.
async function exportText(record, masked) {
  const prototype = CanvasRenderingContext2D.prototype;
  const original = prototype.fillText;
  const lines = [];
  prototype.fillText = function (value, ...args) {
    lines.push(value);
    return original.call(this, value, ...args);
  };
  try {
    await downloadMeasurementImage(record, masked, () => false);
    return lines;
  } finally {
    prototype.fillText = original;
  }
}

async function checkIperfServerFailure(record, live, refresh, start) {
  const original = structuredClone(record);
  const raw = 'error - unable to receive parameters from client: Bad file descriptor';
  const summary = 'iperf3 服务端未能接收客户端测速参数；请检查两端所选网卡地址、网络连通性、端口防火墙及 iperf3 版本兼容';
  const server = {id:record.id + '-server', state:'failed', cleaned:true, error:raw,
    stderr:raw + ' [fd42::33]:5201 token=fixture-secret'};
  const client = {id:record.id + '-client', state:'running'};
  record.state = 'running';
  record.results = {[server.id]:server, [client.id]:client};
  Object.assign(record.request.parameters, {protocol:'tcp', reverse:true, duration:10});
  record.request.node1.name = 'Home CT';
  record.request.node2.name = 'Joysol JP';
  try {
    await refresh();
    const head = live.querySelector('.a-tools-result-head');
    assert.equal(head.querySelector('.mr-family').textContent, 'IPv6');
    assert.ok(head.textContent.includes('Joysol JP→Home CT'), '反向测速端点顺序错误');
    const badge = head.querySelector('.mr-status');
    assert.equal(badge.textContent, '停止中');
    assert.equal(badge.dataset.state, 'stopping');
    assert.ok(head.querySelector('.a-tools-stop').disabled, '自动收尾期间仍可改写为手动取消');
    assert.ok(start.disabled && start.textContent === '停止中...');
    const body = live.querySelector('.mr-body');
    const notice = body.querySelector('.a-notice.error');
    assert.equal(notice.textContent, summary);
    const style = getComputedStyle(notice);
    assert.equal(style.backgroundColor, 'rgb(250, 250, 251)');
    assert.equal(style.borderTopColor, 'rgb(228, 228, 231)');
    assert.equal(style.color, 'rgb(220, 38, 38)');
    assert.ok(body.textContent.includes('服务端已异常退出，正在停止客户端'));
    assert.ok(!body.querySelector('.mr-band') && !/等待测量|已测时长|测量中/.test(body.textContent));
    const details = live.querySelector('details.a-query-options');
    assert.equal(details.querySelector('summary').textContent, '服务端诊断');
    details.open = true;
    const stderr = details.querySelector('pre');
    assert.ok(stderr.checkVisibility() && stderr.textContent.includes(raw));
    assert.ok(stderr.textContent.includes('[fd42:****::33]:5201') && !stderr.textContent.includes('fixture-secret'));
    details.open = false;
    const image = (await exportText(record, true)).join('');
    assert.ok(image.includes(summary) && image.includes('停止中') && !image.includes(raw) && !image.includes('测量中'));

    client.output = {intervals:original.results.client.output.intervals.slice(0, 2)};
    await refresh();
    assert.equal(live.querySelectorAll('.mr-detail tbody tr').length, 2, '服务端异常后丢失已测分段');
    assert.ok(!live.querySelector('.mr-tail') && !live.querySelector('.mr-body').textContent.includes('已测时长'));
    delete client.output;
    Object.assign(client, {state:'canceled', cleaned:true, error:'测量已停止'});
    record.state = 'failed';
    await refresh();
    const failed = head.querySelector('.mr-status[data-state=failed]');
    assert.equal(failed.textContent, '测试失败');
    assertNeutralError(failed);
    assert.equal(head.querySelector('.a-tools-action:not(:disabled)').textContent, '重试');
    assert.ok(live.querySelector('.mr-body').textContent.includes('未产生测量数据'));
    assert.ok(!live.querySelector('.mr-band') && !live.textContent.includes('等待测量'));
    assert.equal(live.querySelector('.a-notice.error').textContent, summary);
  } finally {
    Object.assign(record, original);
    await refresh();
  }
}

function checkLatency(report, average, maximum, ceiling) {
  const visible = selector => [...report.querySelectorAll(selector)].find(el => el.getClientRects().length);
  const bar = visible('.mr-range');
  const mean = bar.querySelector('.mr-mean'), extent = bar.querySelector('.mr-max');
  const axis = visible('.mr-latency-axis'), legend = visible('.mr-legend');
  const bounds = bar.getBoundingClientRect();
  assert.ok(document.documentElement.scrollWidth <= document.documentElement.clientWidth,'分布条造成页面横向溢出');
  assert.ok(report.scrollWidth <= report.clientWidth,'报告内容横向溢出');
  assert.equal(legend.textContent,'平均最大');
  assert.equal(axis.children.length,3);
  assert.equal([...axis.children].map(el=>el.textContent).join('|'),`0 ms|${ceiling/2}|${ceiling} ms`);
  for (const edge of ['left','right']) assert.ok(Math.abs(bounds[edge]-axis.getBoundingClientRect()[edge])<1,'横轴与条形图未对齐');
  assert.ok(Math.abs(bounds.right-legend.getBoundingClientRect().right)<1,'图例与条形图未右对齐');
  for (const [el,fraction,color] of [[bar,1,'241, 245, 249'],[mean,average/ceiling,'15, 23, 42'],[extent,maximum/ceiling,'148, 163, 184']]) {
    const rect = el.getBoundingClientRect();
    assert.equal(rect.height,8);
    assert.equal(rect.left,bounds.left);
    assert.ok(Math.abs(rect.width-bounds.width*fraction)<1,'延迟量程或样本比例错误');
    const style = getComputedStyle(el);
    assert.equal(style.backgroundColor,`rgb(${color})`);
    assert.equal(style.boxShadow,'none');
    assert.equal(style.backgroundImage,'none');
  }
  assert.equal(getComputedStyle(extent).overflow,'hidden');
  assert.equal(getComputedStyle(extent).borderRadius,'4px');
  assert.equal(getComputedStyle(mean).borderRadius,'0px');
  assert.equal(getComputedStyle(bar.parentElement).backgroundImage,'none');
  assert.equal(getComputedStyle(bar.parentElement,'::before').backgroundImage,'none');
  for (const key of legend.children) {
    const swatch = getComputedStyle(key,'::before');
    assert.equal(swatch.width,'14px');
    assert.equal(swatch.height,'6px');
  }
}

// Exercise the production form in the existing real-browser region matrix.
export async function testDiagnosticNodeFlags(preview = false) {
  window.dispatchEvent(new Event('pagehide'));
  applyAppearance({ time_zone: 'Asia/Shanghai' });
  const controller = new AbortController();
  bindResourcePickers(controller.signal);
  let active = true, refresh, releaseRegions, releaseOrder;
  let order = ["unavailable-host", "host-b", "host-a"], orderFailure = false;
  let orderGate = new Promise(resolve => { releaseOrder = resolve; });
  let regionGate = new Promise(resolve => { releaseRegions = resolve; });
  let agents = [{id:'host-a',name:'节点 A',region_code:'HK'}, {id:'host-b',name:'节点 B',region_code:'TW'}, {id:'host-denied',name:'禁止管理',can_manage:false}];
  let nodes = ['host-a','host-b'].map((agent_id,index) => ({agent_id,instance_id:`share-${index}`,name:`同名节点 ${'长名称'.repeat(12)}`,online:true,capabilities:{tools:{ping:{version:'ICMP'},nexttrace:{version:'NextTrace v1.7.6 (built-in)'},iperf3:{version:'iperf3',reverse:true}},providers:{'disable-geoip':'','NextTrace-API':''},addresses:[`192.0.2.${index+1}`,`2001:db8:1234:5678:abcd:ef01:2345:678${index}`]}}));
  for (const item of nodes) {
    item.node_ips = item.capabilities.addresses.map(address => ({address, source:'probe'}));
  }
  nodes[0].node_ips.push({ address: '192.0.2.11', source: 'probe' });
  nodes[0].capabilities.addresses[0] = '100.64.19.34';
  const records = [0,1].map(index => ({id:`record-${index}`,created_at:`2026-11-12T12:0${1-index}:00Z`,state:'succeeded',results:{},request:{parameters:{tool:'ping',protocol:'icmp',count:3,interval_ms:1000,timeout_ms:1000,size:56},bidirectional:index===0,node1:{agent_id:'host-a',instance_id:'share-0',name:'历史来源节点',address:'2001:db8::1'},node2:index===0?{agent_id:'host-b',instance_id:'share-1',name:'历史目标节点',address:'2001:db8::2'}:{name:'192.0.2.99',address:'192.0.2.99'}}}));
  for (const record of records) for (const id of [record.id,...(record.request.bidirectional?[record.id+'-reverse']:[])]) record.results[id]={id,state:'succeeded',output:{sent:3,received:3,loss_percent:0,avg_ms:20.3,min_ms:18.1,max_ms:22.3,stdev_ms:0.1,reached:true}};
  const geo = {whois:'CTG-CN',asnumber:'4809',country:'中国',city:'香港',domain:'provider.example.test'};
  const traceOutput = {Hops:[[{TTL:1,Address:'59.43.0.1',Success:true,Geo:geo,RTT:420000}]],StopReason:{reason:'destination_reached'}};
  const mtrOutput = {stats:[{ttl:1,ip:'59.43.0.1',geo,snt:5,received:5,loss_percent:0,last_ms:.17,avg_ms:.2,best_ms:.15,wrst_ms:.342,stdev_ms:.07}],iteration:5,path_end:{reason:'destination_reached'}};
  const ipv6 = '2001:0db8:abcd:1234:5678:90ab:cdef:4321';
  const hostname = 'edge-' + 'backbone'.repeat(7) + '.example.test';
  traceOutput.Hops.push([{TTL:2,Address:ipv6,Hostname:hostname,Success:true,Geo:geo,RTT:12420000}]);
  mtrOutput.stats.push({...mtrOutput.stats[0], ttl:2, ip:ipv6, host:hostname});
  const sample = {start:0,end:1,seconds:1,bytes:1048576,bits_per_second:8388608};
  for (const [tool,output] of [['traceroute',traceOutput],['mtr',mtrOutput],['iperf3',{intervals:[{sum:sample}],end:{sum_sent:sample,sum_received:sample}}]]) {
    const r = structuredClone(records[0]);
    r.id = tool;
    Object.assign(r.request.parameters,{tool,protocol:'tcp',provider:'NextTrace-API',max_hops:30,count:5,port:443,duration:1,streams:1});
    if (tool === 'iperf3') r.request.parameters.reverse = true;
    r.request.bidirectional = tool !== 'iperf3';
    r.results = {[tool]:{id:tool,state:'succeeded',output,stderr:'diagnostic output'}};
    if (r.request.bidirectional) r.results[tool+'-reverse'] = {...r.results[tool],id:tool+'-reverse'};
    else r.results[tool+'-server'] = {id:tool+'-server',state:'succeeded',cleaned:true};
    records.push(r);
  }
  const archived = structuredClone(records).reverse();
  const tcp = archived.find(item => item.id === 'iperf3');
  tcp.request.node1.address = nodes[0].node_ips[1].address;
  tcp.request.node2.address = nodes[1].node_ips[1].address;
  const udp = structuredClone(tcp);
  udp.id = 'udp';
  udp.request.parameters.protocol = 'udp';
  archived.splice(1,0,udp);
  for (const item of [tcp,udp]) {
    const intervals = [5023,5015,4980,4922,4896,4852,4962,4974,4977,4852].map((speed,i) => {
      const rate = item === udp ? speed / 30 + 825 : speed;
      const sum = {start:i,end:i+1,seconds:1,bits_per_second:rate*1e6,bytes:rate*125000,retransmits:0};
      if (item === udp) Object.assign(sum,{lost_packets:i%4,packets:100000,jitter_ms:.181});
      return {sum};
    });
    const total = {bytes:intervals.reduce((n,row) => n+row.sum.bytes,0),seconds:10,retransmits:0};
    total.bits_per_second = total.bytes * .8;
    if (item === udp) Object.assign(total,{jitter_ms:.184,lost_percent:.002});
    Object.assign(item.request.parameters,{duration:10,port:5201,reverse:false});
    item.results = {client:{id:item.id+'-client',state:'succeeded',output:{intervals,end:{sum_received:total,sum_sent:total}}}};
  }
  const route = archived.find(item => item.id === 'traceroute').results.traceroute.output;
  route.Hops[0].push({...route.Hops[0][0],Address:'198.51.100.19',RTT:300000}, {...route.Hops[0][0],RTT:900000});
  const mtr = archived.find(item => item.id === 'mtr');
  mtr.results.mtr.output.stats = [1,2,3,4,5].map(ttl => ({...mtrOutput.stats[0],ttl,ip:ttl === 3 ? '' : `192.0.2.${ttl}`,received:ttl === 3 ? 0 : 5,wrst_ms:ttl === 3 ? 999 : .342,loss_percent:ttl === 3 ? 100 : 0}));
  for (const item of archived) {
    item.request.node1.name = '工具实测 A';
    if (item.request.node2.agent_id) item.request.node2.name = '工具实测 B';
    if (item !== tcp && item !== udp) item.created_at = '2026-11-11T08:12:30Z';
    if (item === udp) item.created_at = '2026-11-12T11:54:00Z';
  }
  const latestPing = structuredClone(archived.find(item => item.id === 'record-0'));
  latestPing.id = 'latest-ping';
  latestPing.created_at = '2026-12-13T05:02:32Z';
  const pingResults = Object.values(latestPing.results);
  Object.assign(pingResults[0].output,{min_ms:.083,max_ms:.113,avg_ms:.10,stdev_ms:.013});
  Object.assign(pingResults[1].output,{min_ms:.084,max_ms:.349,avg_ms:.18,stdev_ms:.119});
  archived.unshift(latestPing);
  const calls = [];
  const grants = {one:{enabled:false,revision:3}};
  const preferences = {};
  let historyStatus = 200, grantReadFailed = false, archiveReadFailed = false;
  const ctx = {announce: await testNotifications(controller.signal),preferences:{ready:async()=>{},get:()=>preferences,patch:(_,changes)=>Object.assign(preferences,changes)},signal:controller.signal,current:()=>active,state:{data:{}},can:permission=>['agents.read','tasks.execute','agents.manage'].includes(permission),onRefresh:run=>{refresh=run},
    dialog:(title,content,{surface}) => {
      const box = node('dialog',{className:'a-dialog a-workspace-dialog '+surface},node('header',{className:'a-dialog-head'},node('h2',{},title),button('关闭',()=>box.close())),node('div',{className:'a-dialog-body'},content));
      content.lastElementChild.classList.add('a-dialog-footer');
      document.body.append(box);box.showModal();box.addEventListener('close',()=>box.remove(),{once:true});return box;
    },api:async (path,init={})=>{
    calls.push(path);
    if (path==='/preferences/node-order') { await orderGate; if (orderFailure) throw new Error('order unavailable'); return {ids:[...order],revision:1}; }
    if (path==='/agents') { await regionGate; return structuredClone(agents); }
    if (path.startsWith('/network-diagnostics/records?')) {
      if (archiveReadFailed) throw new Error('档案读取失败：192.0.2.77');
      const query = new URL(path,location.href).searchParams;
      const all = archived.map(r => ({...r.request,...r.request.parameters,id:r.id,created_at:r.created_at,date:r.created_at.slice(0,10),status:r.measurementStatus || r.state,family:'IPv6',
        value:r.results.client?.output.end.sum_received.bits_per_second / 1e6 || 2,unit:r.results.client ? 'Mbit/s' : r.id==='traceroute' ? '跳' : 'ms'}));
      const tool = query.get('tool'), status = query.get('status'), agent = query.get('node');
      const matches = all.filter(r => (!tool || tool === (r.tool === 'iperf3' ? 'iperf3-'+r.protocol : r.tool)) &&
        (!status || status === r.status) && (!agent || [r.node1.agent_id,r.node2.agent_id].includes(agent)));
      const dates = [...new Set(matches.map(r => r.date))].map(date => ({date,count:matches.filter(r => r.date === date).length}));
      const records = matches.filter(r => ['all',r.date].includes(query.get('date')));
      const limit = Number(query.get('limit'));
      const index = records.findIndex(record => record.id === query.get('anchor'));
      const page = index < 0 ? Number(query.get('page')) : Math.floor(index / limit) + 1;
      const boundary = query.get('before') || query.get('after');
      const offset = records.findIndex(record => record.id === boundary);
      const start = !boundary ? (page - 1) * limit : query.has('before') ? offset + 1 : Math.max(0,offset - limit);
      const batch = records.slice(start,query.has('after') ? offset : start + limit);
      return {records:batch,dates,total:records.length,page,limit,timezone:'Asia/Shanghai',start_cursor:batch[0]?.id,end_cursor:batch.at(-1)?.id};
    }
    if (path.startsWith('/network-diagnostics/records/')) return structuredClone(archived.find(r => r.id === path.split('/').at(-1)));
    if (path==='/network-diagnostics/nodes') return structuredClone(nodes);
    if (path.startsWith('/network-diagnostics?') && historyStatus !== 200) throw Object.assign(new Error('读取失败'),{status:historyStatus});
    if (path.endsWith('/sharing') && grantReadFailed) throw Object.assign(new Error('读取授权失败'),{status:502});
    if (path.startsWith('/network-diagnostics?')) {
      const filters = new URLSearchParams(path.split('?')[1]);
      assert.equal(filters.get('exclude_topology_probes'), 'true', '工具历史未排除拓扑探测');
      const known = new Set((filters.get('known_terminal_ids') || '').split(','));
      const activity = filters.get('view') === 'activity';
      const data = structuredClone(records.filter(record => !filters.has('tool') || record.request.parameters.tool === filters.get('tool')));
      return data.filter(item => {
        const done = ['succeeded','failed','canceled'].includes(item.state);
        if (activity || (known.has(item.id) && done)) item.results = {};
        else if (filters.get('view') === 'summary' && done) {
          item.summary_only = true;
          for (const result of Object.values(item.results)) {
            delete result.stderr;
            if (result.output) delete result.output.loss_percent;
          }
        }
        return !activity || !done;
      });
    }
    if (path.startsWith('/network-diagnostics/')) {
      const found = records.find(item => item.id === path.split('/').at(-1));
      if (found) return structuredClone(found);
    }
    if (path.endsWith('/sharing')) return {shares:[{id:'one',display_name:'mira'}]};
    if (path.endsWith('/diagnostic-grants')) return structuredClone(grants);
    if (path.endsWith('/diagnostic-grants/one') && init.method==='PUT') {
      assert.equal(init.body.revision,grants.one.revision);grants.one={enabled:init.body.enabled,revision:grants.one.revision+1};return {};
    }
    throw new Error(`unexpected diagnostic request: ${path}`);
  }};
  const host = node('main',{className:'a-main a-main-shell'},networkToolsPage(ctx));
  document.body.classList.add('analytics');
  document.body.dataset.page = 'network-tools';
  document.body.replaceChildren(host);
  const control = name => document.querySelector(`[name=${name}]`);
  const selectedLabel = name => control(name).nextElementSibling.querySelector('.a-resource-current');
  const choose = (name,value) => {const input=control(name);input.value=value;input.dispatchEvent(new Event('change',{bubbles:true}));};
  const key = n => `${n.agent_id}/${n.instance_id}`;
  const trigger = i => control('node'+i).closest('.a-field').querySelector('.a-resource-trigger');
  const code = i => trigger(i).querySelector('[data-region-code]')?.dataset.regionCode;
  try {
    await waitFor(()=>control('node1').options.length===3,'地区慢请求阻塞诊断节点');
    const config = host.querySelector('.a-tools-summary');
    const landscape = matchMedia('(min-width:700px) and (max-width:980px) and (max-height:520px)').matches;
    if (landscape) {
      assert.ok(config.offsetHeight>=44 && host.querySelector('.a-tools-test').hidden);
      config.click();
      assert.ok(!host.querySelector('.a-tools-test').hidden);
    }
    choose('node1',key(nodes[0]));choose('node2',key(nodes[1]));
    const start = [...host.querySelectorAll('button')].find(button=>button.textContent==='开始测试');
    assert.ok(!start.disabled,'未加载地区阻塞可用诊断');
    const address = control('address1').value;
    assert.equal(address, nodes[0].node_ips[0].address, '工具页使用了共享网卡 IP 而非节点页公网 IP');
    assert.ok(![...control('address1').options].some(option => option.value === '100.64.19.34' || option.textContent.includes('网卡')), '误列出本地网卡地址');
    choose('address2', nodes[1].node_ips[1].address);
    assert.equal(control('address1').value, nodes[0].node_ips[1].address, '未自动匹配 IPv6 来源');
    choose('address1', address);
    assert.equal(control('address2').value, nodes[1].node_ips[0].address, '未自动匹配 IPv4 目标');
    const nodeOption = control('node1').querySelector(`option[value="${key(nodes[0])}"]`);
    trigger(1).focus();
    releaseOrder();
    await waitFor(()=>control('node1').options[1]?.value===key(nodes[1]),'未采用账号保存的节点顺序');
    for (const i of [1,2]) assert.equal([...control(`node${i}`).options].slice(1).map(option=>option.value).join(','),[key(nodes[1]),key(nodes[0])].join(','),'两端排序不一致或显示了无权节点');
    assert.equal(control('node1').querySelector(`option[value="${key(nodes[0])}"]`),nodeOption,'排序重建节点选项');
    assert.equal(control('node1').value,key(nodes[0]),'排序重置节点选择');
    assert.equal(control('address1').value,address,'排序重置地址');
    assert.equal(document.activeElement,trigger(1),'排序丢失焦点');
    const live = host.querySelector('.a-tools-results-body');
    const head = () => live.querySelector('.mr-head');
    const resultEndpoint = index => live.querySelectorAll('.mr-endpoints .a-probe-name')[index];
    const summary = () => live.querySelector('.mr-params');
    const recent = host.querySelector('.a-tools-recent');
    const recentRows = () => [...host.querySelectorAll('.a-tools-picker .mr-row')];
    const pick = async id => {
      recentRows().find(row=>row.dataset.recordId===id).click();
      await waitFor(() => live.dataset.record === id,'选择后未读取报告');
    };
    const mask = () => control('export-sensitive').click();
    await waitFor(() => resultEndpoint(1), '地区慢请求阻塞诊断回执');
    assert.equal(head().querySelector('time').title,'2026-11-12 20:01:00','完整时间未使用面板时区');
    assert.equal(head().querySelector('time').textContent,'11-12 20:01','跨日记录时间缺少日期');
    assert.ok(control('protocol').closest('.a-field').hidden,'Ping 有冗余协议选择');
    assert.ok(!resultEndpoint(0).querySelector('[data-region-code]'), '地区清单到达前回执显示无依据的旗帜');
    releaseRegions();
    await waitFor(()=>code(1)==='HK' && code(2)==='TW','两端已选旗帜未更新');
    await waitFor(()=>resultEndpoint(0)?.querySelector('[data-region-code="HK"]') && resultEndpoint(1)?.querySelector('[data-region-code="TW"]'), '地区清单到达后回执两端未更新');
    const openGrants = () => host.querySelector('[data-tools-grants]').click();
    const closeGrants = () => [...document.querySelectorAll('dialog[open] button')].find(b=>b.textContent==='完成').click();
    assert.ok(!control('grant_node'),'授权表单出现在工具页正文');
    openGrants();
    assert.equal([...control('grant_node').options].slice(1).map(option=>option.value).join(','),'host-b,host-a','授权节点未排序或包含无管理权限节点');
    choose('grant_node','host-a');
    const grant = await waitFor(()=>control('grant'),'授权弹窗缺少共享用户');
    assert.equal(grant.getAttribute('role'),'switch');
    grant.click();await waitFor(()=>grants.one.enabled && !grant.disabled,'授权开关未保存');
    assert.ok(toast('授权已保存','ok'),'授权保存无浮动回执');
    toast('授权已保存','ok').querySelector('.a-toast-close').click();
    closeGrants();await waitFor(()=>!control('grant_node'),'授权弹窗关闭失败');
    for (const i of [1,2]) assert.ok(trigger(i).querySelector('.a-resource-id')?.textContent.includes(key(nodes[i-1])), '同名共享实例缺少稳定标识');
    const repeated = nodes[0].name;
    nodes[0].name='唯一节点';await refresh();
    await waitFor(()=>!trigger(1).querySelector('.a-resource-id') && !trigger(2).querySelector('.a-resource-id'),'资源改名后仍有重复名称标记');
    nodes[0].name=repeated;await refresh();
    assert.ok(trigger(2).querySelector('img[src$="/cn"]'),'未复用台湾旗帜规则');
    assert.equal(control('address1').value,address,'地区更新重置地址');
    await waitFor(()=>recentRows().length===2,'近期记录未载入');
    const latest = recentRows()[0].textContent;
    recent.click();
    await waitFor(()=>host.querySelector('.a-tools-picker:popover-open'),'近期记录面板未展示');
    {
      const pop = host.querySelector('.a-tools-picker:popover-open');
      const searchBox = pop.querySelector('input');
      const rowsPane = pop.querySelector('.a-tools-recent-rows');
      assert.ok(searchBox && rowsPane && !rowsPane.contains(searchBox), '近期记录搜索框未独立固定于滚动区外');
      assert.ok(rowsPane.getBoundingClientRect().top >= searchBox.getBoundingClientRect().bottom - 1, '近期记录滚动区与搜索框重叠');
      assert.equal(getComputedStyle(rowsPane).overflowY, 'auto', '近期记录未启用独立纵向滚动');
      const reserved = rowsPane.offsetWidth - rowsPane.clientWidth - rowsPane.clientLeft;
      const edge = rowsPane.getBoundingClientRect().right - reserved;
      for (const row of recentRows()) {
        assert.ok(edge - row.getBoundingClientRect().right >= 8, '近期记录项被浮动滚动条遮挡');
      }
    }
    assert.equal(new Set(recentRows().map(row=>row.children[4].getBoundingClientRect().x)).size,1,'近期记录方向箭头未对齐');
    assert.ok(recentRows().every(row=>row.children.length===7 && row.scrollWidth<=row.clientWidth+1),'记录列溢出');
    host.querySelector('.a-tools-picker').hidePopover();
    for (const text of ['历史来源节点','历史目标节点','↔','Ping']) assert.ok(latest.includes(text),`记录缺少 ${text}`);
    assert.equal(recentRows()[0].children.length,7);
    for (const root of [recentRows()[0],head()]) {
      assert.equal(root.querySelectorAll('.a-probe-name').length,2);
      assert.ok(root.querySelector('[data-region-code="HK"]') && root.querySelector('[data-region-code="TW"]'),'记录两端旗帜缺失');
    }
    assert.ok(!latest.includes('最新') && !latest.includes('共享实例'),'记录保留冗余标签');
    assert.ok(head().querySelector('h2').textContent.includes('ICMP'));
    const path = head().querySelector('.mr-endpoints');
    const checkBadges = () => {
      const badges = live.querySelectorAll('.mr-status');
      assert.equal(badges.length,1,'只允许一个状态胶囊');
      for (const badge of badges) {
        const style = getComputedStyle(badge);
        assert.equal(badge.getBoundingClientRect().height, 24, '结果状态胶囊高度不一致');
        assert.equal(style.borderTopWidth, '1px', '结果状态胶囊缺少细框');
        assert.notEqual(style.borderTopColor, 'rgba(0, 0, 0, 0)', '结果状态胶囊边框透明');
        assert.notEqual(style.backgroundColor, 'rgba(0, 0, 0, 0)', '结果状态胶囊缺少底色');
      }
      return [...badges];
    };
    assert.equal(path.children[1].textContent,'↔','历史选择器丢失方向');
    assert.ok(summary().textContent.includes('2001:****::1') && summary().textContent.includes('2001:****::2'),'两端掩码未显示');
    assert.ok(!host.querySelector('.a-tools-route'),'结果重复显示端点栏');
    mask();
    assert.ok(summary().textContent.includes('2001:db8::1') && summary().textContent.includes('2001:db8::2'),'关闭后两端原始地址未恢复');
    assert.equal(live.querySelectorAll('.mr-ping').length,2,'双向 Ping 未并排显示');
    assert.ok(calls.includes('/network-diagnostics/record-0') && !calls.includes('/network-diagnostics/record-1'),'初始详情未按需加载');
    await pick('record-1');
    assert.ok(calls.includes('/network-diagnostics/record-1'),'未读取选中报告');
    assert.equal(live.dataset.record,'record-1');
    assert.equal(recentRows()[1].textContent.split('192.0.2.99').length,2,'自定义目标地址重复');
    if (!preview) {
      const masked = await exportText(records[1], true);
      assert.ok(masked.includes('历史来源节点') && masked.includes('自定义 IP'));
      assert.ok(!masked.join('').includes('192.0.2.99'), '自定义 IP 被误作节点名导出');
    }
    assert.ok(!calls.some(path=>path.includes('/region')),'诊断身份触发错误地区请求');
    const option = control('node1').querySelector(`option[value="${key(nodes[0])}"]`);
    trigger(1).focus();
    agents[0].labels={region_code:'US'};regionGate=Promise.resolve();
    await refresh();
    await waitFor(()=>code(1)==='US','刷新未恢复地区');
    assert.equal(control('node1').querySelector(`option[value="${key(nodes[0])}"]`),option,'地区刷新重建选项');
    assert.equal(document.activeElement,trigger(1),'地区刷新丢失焦点');
    assert.equal(control('address1').value,address,'刷新重置参数');
    assert.equal(live.dataset.record,'record-1','刷新重置历史记录选择');
    assert.ok(head().querySelector('[data-region-code="US"]'),'地区刷新未更新已选记录旗帜');
    assert.ok(resultEndpoint(0).querySelector('[data-region-code="US"]'),'地区刷新未更新单行结果头');
    order = ['host-a','host-b'];await refresh();
    assert.equal(control('node1').options[1].value,key(nodes[0]),'节点数据未变时未刷新保存顺序');
    openGrants();
    assert.equal(control('grant_node').options[1].value,'host-a','授权节点未随保存顺序更新');
    closeGrants();await waitFor(()=>!control('grant_node'),'授权弹窗关闭失败');
    assert.equal(control('node1').value,key(nodes[0]),'顺序更新重置选择');
    nodes.push({...structuredClone(nodes[1]),instance_id:'share-other'});await refresh();
    assert.equal([...control('node1').options].slice(1).map(option=>option.value).join(','),'host-a/share-0,host-b/share-1,host-b/share-other','共享实例未按宿主机稳定排序');
    nodes.pop();await refresh();
    orderFailure=true;await refresh();
    assert.equal(control('node1').options[1].value,key(nodes[0]),'排序读取失败丢失有效顺序');
    orderFailure=false;order=['host-b','host-a'];await refresh();
    assert.equal(control('node1').options[1].value,key(nodes[1]),'排序读取失败后未恢复');
    await pick('record-0');
    for (const mode of ['traceroute','mtr','iperf3','ping']) {
      host.querySelector(`[aria-label="诊断工具"] [data-choice="${mode}"]`).click();
      const view = await waitFor(()=>live.querySelector(`.mr-${mode}-body`),mode+' 结果未显示');
      const badges = checkBadges();
      assert.equal(badges[0].textContent,'已完成');
      assert.ok(!head().textContent.includes('服务端已回收'));
      assert.ok(document.documentElement.scrollWidth <= innerWidth + 1, mode+' 页面横向溢出');
      if (mode === 'ping') {
        checkLatency(view,20.3,22.3,40);
        const visibleCells = row => [...row.children].filter(cell=>cell.getClientRects().length);
        const headings = visibleCells(view.querySelector('.mr-ping-head'));
        assert.equal(headings.length,live.clientWidth-parseFloat(getComputedStyle(live).paddingLeft)*2<=690?5:8);
        for (const row of view.querySelectorAll('.mr-ping')) {
          const cells = visibleCells(row);
          assert.equal(cells.length,headings.length);
          for (let i=0;i<cells.length;i++) {
            assert.ok(Math.abs(cells[i].getBoundingClientRect().right-headings[i].getBoundingClientRect().right)<1,'Ping 列未对齐');
            assert.ok(cells[i].scrollWidth<=cells[i].clientWidth+1,'Ping 字段溢出');
          }
        }
      } else {
        const metrics = [...view.querySelectorAll('.mr-stat')];
        assert.equal(metrics.length,4);
        if (live.clientWidth>800) {
          assert.equal(new Set(metrics.map(item=>item.offsetWidth)).size<=2,true);
          assert.equal(new Set(metrics.map(item=>item.getBoundingClientRect().top)).size,1);
        }
      }
      if (mode === 'traceroute' || mode === 'mtr') {
        const reverse = live.querySelector('[aria-label="测量方向"] button:last-child');
        reverse.click();
        await refresh();
        assert.equal(live.querySelector('[aria-label="测量方向"] button:last-child').getAttribute('aria-pressed'),'true','刷新丢失回程');
        assert.equal(preferences['reverse_'+mode],mode);
        assert.ok(view.textContent.includes('[CTG-CN]'));
        if (mode==='mtr') {
          checkLatency(live,.2,.342,.4);
          const controls = live.querySelectorAll('.mr-section .a-view-control:last-child button');
          controls[1].click();
          assert.equal(live.querySelectorAll('thead th').length,11);
          controls[0].click();
        } else assert.equal(view.querySelectorAll('.mr-path:first-child .mr-rtt > span').length,10);
      }
      if (mode === 'iperf3') {
        assert.ok(resultEndpoint(0).textContent.includes('历史目标节点'),'反向测速来源未反转');
        assert.equal(view.querySelectorAll('th').length,4);
        assert.ok(!view.querySelector('table').textContent.includes('抖动'));
        if (innerWidth>980) {
          assert.equal(getComputedStyle(head().querySelector('.mr-endpoints'),'::before').width,'1px');
          assert.ok(Math.abs(head().querySelector('h2').getBoundingClientRect().left-view.querySelector('.mr-stat').getBoundingClientRect().left)<1);
        }
      }
      if (!preview) {
        const record = records.find(item => item.id === live.dataset.record);
        mask();
        const masked = await exportText(record, true);
        const liveText = host.querySelector('.a-tools-results').textContent;
        assert.ok(!liveText.includes('汇总') && !masked.join('').includes('汇总'),'实时或导出仍有汇总');
        assert.equal(preferences.mask_export,true);
        assert.ok(liveText.includes('2001:****::1'), '实时地址未掩码');
        assert.ok(masked.some(line => line.includes('2026-11-12 20:01:00')), 'PNG did not use the panel zone');
        assert.ok(masked.includes('2001:****::1'), '导出地址未使用相同掩码');
        const from = record.request.node1, to = record.request.node2;
        for (const name of [from.name, to.name]) assert.equal(masked.filter(line => line === name).length, record.request.bidirectional ? 2 : 1);
        for (const privateValue of [from.address, to.address, ipv6, '59.43.0.1', 'diagnostic output']) {
          assert.ok(!liveText.includes(privateValue), mode+' 实时结果泄露测试地址或原文');
          assert.ok(!masked.join('').includes(privateValue), mode + ' 脱敏图片含诊断地址或原文');
        }
        if (mode === 'mtr' || mode === 'traceroute') {
          for (const text of [hostname, geo.domain, geo.city,'AS4809','[CTG-CN]']) {
            assert.ok(live.textContent.includes(text), mode+' 隐藏 IP 时丢失 '+text);
            assert.ok(masked.join('').includes(text), mode+' 导出丢失 '+text);
          }
        }
        mask();
        assert.equal(preferences.mask_export,false);
        const measurement = live;
        assert.ok(!measurement.textContent.includes('工具诊断') && !measurement.textContent.includes('diagnostic output'), '结果表残留工具诊断');
        assert.equal(Boolean(measurement.querySelector('footer')), mode === 'traceroute' || mode === 'mtr', '仅在有 IP 查询摘要时显示页脚');
        if (mode === 'traceroute' || mode === 'mtr') assert.ok(live.textContent.includes(ipv6) && live.textContent.includes(hostname),'关闭脱敏未恢复完整跳点');
        const original = await exportText(record, false);
        for (const ep of [from, to]) assert.ok(original.includes(ep.name) && original.includes(ep.address), mode + ' 完整导出缺少节点或地址');
      }
      assert.equal(host.querySelectorAll('[aria-label="诊断协议"] button').length,mode==='iperf3'?2:mode==='ping'?0:3);
    }
    // Keep each short node name together, including hyphenated node codes.
    const pingRoute = records[0].request;
    const originalNames = [pingRoute.node1.name, pingRoute.node2.name];
    [pingRoute.node1.name, pingRoute.node2.name] = ['[示例数据] 东京 · JP-01','[示例数据] 香港 · HK-02'];
    await refresh();
    for (const label of head().querySelectorAll('.a-probe-name strong')) {
      const range=document.createRange();
      range.selectNodeContents(label);
      assert.equal(range.getClientRects().length,1,'短节点名称被拆行');
    }
    if (preview) {
      mask();
      document.activeElement.blur();
      if (landscape) config.click();
      for (const [i,n] of nodes.entries()) {
        n.name='工具实测 '+(i?'B':'A');
        n.instance_id='';
        Object.assign(pingRoute['node'+(i+1)],{name:n.name,instance_id:''});
      }
      records[0].results=structuredClone(latestPing.results);
      records[0].created_at=latestPing.created_at;
      for (const n of nodes) n.capabilities.addresses[1] = n.agent_id === 'host-a' ? 'fd42:7163:8181::2' : 'fd42:7163:8181::3';
      for (let i=0;i<2;i++) {
        const item=structuredClone(records[0]);
        item.id='preview-'+i;
        item.created_at=`2026-12-0${i+1}T04:58:00Z`;
        item.request.bidirectional=Boolean(i);
        records.push(item);
      }
      const liveTCP = records.find(item=>item.id==='iperf3');
      Object.assign(liveTCP,structuredClone(tcp));
      for (const i of [1,2]) Object.assign(liveTCP.request['node'+i],pingRoute['node'+i]);
      if (location.hash === '#unreached') {
        const sample = Object.values(records[0].results)[0].output;
        Object.assign(sample,{sent:5,received:0,reached:false,avg_ms:0,loss_percent:100});
      }
      if (location.hash === '#multihop') {
        const middle = {...latestPing.request.node1,agent_id:'middle',name:'中继',address:'2001:db8::8'};
        latestPing.request.nodes = [latestPing.request.node1,middle,latestPing.request.node2];
        latestPing.request.bidirectional = false;
        latestPing.measurementStatus = 'unreached';
        latestPing.results = {
          f0:{id:latestPing.id+'-f0',state:'succeeded',output:{sent:5,received:5,avg_ms:12.3,min_ms:11,max_ms:14,stdev_ms:1,loss_percent:0}},
          f1:{id:latestPing.id+'-f1',state:'succeeded',output:{sent:5,received:0,reached:false,avg_ms:0,loss_percent:100}},
        };
      }
      if(location.hash==='#running-tcp') {
        liveTCP.state='running';
        const client = liveTCP.results.client;
        client.state='running';
        client.output.intervals.length=6;
        delete client.output.end;
      }
      await refresh();
      choose('node1',key(nodes[0]));choose('node2',key(nodes[1]));
      choose('address1',nodes[0].node_ips[1].address);
      control('count').value=3;
      if (location.hash === '#history-error') {
        historyStatus = 500;
        await refresh();
      }
      host.dataset.diagnosticReady = "";
      return;
    }
    [pingRoute.node1.name, pingRoute.node2.name] = originalNames;
    // Exercise real snapshot changes, not just repeated identical API data.
    const liveTCP = records.find(r=>r.id==='iperf3');
    const completed = structuredClone(liveTCP);
    Object.assign(liveTCP,structuredClone(tcp));
    liveTCP.state='running';
    const stream = liveTCP.results.client;
    stream.state='running';
    stream.output.intervals.length=6;
    delete stream.output.end;
    liveTCP.results['iperf3-server']={id:'iperf3-server',state:'ready',stderr:'receiver fixture'};
    await refresh();
    assert.ok(start.disabled && start.textContent==='测量中...','其他工具占用节点时没有拦截');
    choose('tool','iperf3');
    await refresh();
    assert.ok(start.disabled && start.textContent==='测量中...','运行端点允许重复开始');
    assert.ok(live.querySelector('.a-tools-result-head .a-tools-stop'));
    assert.ok(live.querySelector('.mr-readout').textContent.includes('当前'));
    assert.equal(live.querySelector('.mr-axis').lastChild.textContent,'10s');
    function checkTail(percent) {
      const tail = live.querySelector('.mr-tail');
      assert.equal(tail.dataset.left, percent + '%');
      assert.ok(!tail.hasAttribute('style'));
      const x = parseFloat(getComputedStyle(tail).left);
      assert.ok(Math.abs(x - tail.offsetParent.clientWidth * percent / 100) < 1, '实测曲线末端偏移');
    }
    checkTail(60);
    assert.ok(live.querySelector('.mr-plot path').getAttribute('d').includes('L600 240'));
    const ticks = () => [...live.querySelectorAll('.mr-tick')].map(item=>item.textContent).join('|');
    const initialScale=ticks();
    live.querySelector('.mr-expand').click();
    live.querySelector('[aria-controls=diagnostic-params]').click();
    live.querySelector('details').open=true;
    const point = live.querySelector('.mr-graph');
    point.dispatchEvent(new PointerEvent('pointermove',{clientX:point.getBoundingClientRect().left+5}));
    const readout=live.querySelector('.mr-readout').textContent;
    recent.click();
    const openRecent = () => host.querySelector('.a-tools-picker:popover-open');
    await waitFor(openRecent,'近期记录未弹出');
    stream.output.intervals.push(structuredClone(tcp.results.client.output.intervals[6]));
    await refresh();
    assert.ok(openRecent(),'轮询关闭近期记录');
    checkTail(70);
    assert.equal(ticks(),initialScale,'量程内的新分段改变了纵轴');
    assert.equal(live.querySelector('.mr-readout').textContent,readout,'轮询丢失悬停读数');
    assert.ok(!live.querySelector('.mr-focus').hidden && live.querySelector('details').open);
    assert.ok(!summary().hidden && !live.querySelector('.mr-detail .mr-scroll').hidden,'轮询折叠了明细或参数');
    openRecent().hidePopover();
    live.querySelector('.mr-graph').dispatchEvent(new PointerEvent('pointerleave'));
    const chartHeight=live.querySelector('.mr-chart').offsetHeight;
    Object.assign(liveTCP,structuredClone(tcp));
    await refresh();
    assert.equal(live.querySelector('.mr-chart').offsetHeight,chartHeight,'完成时曲线跳动');
    assert.ok(!live.querySelector('.mr-tail') && live.querySelector('.mr-readout').textContent.includes('范围'));
    assert.equal(live.querySelectorAll('tbody tr').length,10);
    assert.ok(!live.querySelector('.mr-detail .mr-scroll').hidden);
    live.querySelector('[aria-controls=diagnostic-params]').click();
    mask();
    await checkIperfServerFailure(liveTCP, live, refresh, start);
    mask();
    Object.assign(liveTCP,completed);
    choose('tool','mtr');
    await refresh();
    const liveMTR=records.find(r=>r.id==='mtr');
    const originalMTR=structuredClone(liveMTR);
    liveMTR.state='running';
    for (const result of Object.values(liveMTR.results)) result.output={stats:[]};
    await refresh();
    assert.ok(live.textContent.includes('等待测量') && !live.querySelector('.mr-range'));
    Object.assign(liveMTR,originalMTR);
    await refresh();
    live.querySelector('[aria-label="测量方向"] button:last-child').click();
    live.querySelector('.mr-section .a-view-control:last-child button:last-child').click();
    liveMTR.results['mtr-reverse'].output.iteration++;
    await refresh();
    assert.equal(live.querySelector('[aria-label="测量方向"] button:last-child').getAttribute('aria-pressed'),'true');
    assert.equal(live.querySelectorAll('thead th').length,11,'轮询丢失 MTR 数据视图');
    live.querySelector('.mr-section .a-view-control:last-child button:first-child').click();
    choose('tool','ping');
    const previousPing=structuredClone(records[0]);
    records[0].state='running';records[0].results={};
    await refresh();
    const rowsHeight=live.querySelector('.mr-pings').offsetHeight;
    assert.ok(!live.querySelector('.mr-range'),'等待测量不应画条');
    assert.equal(live.querySelectorAll('.mr-ping').length,2);
    assert.ok([...live.querySelectorAll('.mr-ping')].every(row=>row.textContent.includes('等待测量')));
    records[0].results['record-0']=structuredClone(previousPing.results['record-0']);
    records[0].results['record-0'].output.max_ms=20.3;
    await refresh();
    assert.equal(live.querySelectorAll('.mr-ping').length,2);
    assert.equal(live.querySelector('.mr-pings').offsetHeight,rowsHeight,'单方向完成导致表格跳动');
    assert.ok(live.querySelectorAll('.mr-ping')[1].textContent.includes('等待测量'));
    const silent = structuredClone(previousPing.results['record-0-reverse']);
    Object.assign(silent.output,{received:0,loss_percent:100,max_ms:2000});
    records[0].results[silent.id]=silent;
    await refresh();
    checkLatency(live,20.3,20.3,40);
    const unanswered = live.querySelectorAll('.mr-ping')[1];
    assert.ok(!unanswered.querySelector('.mr-range') && unanswered.textContent.includes('未收到目标响应'));
    records[0].state = 'succeeded';
    records[0].request.nodes = [previousPing.request.node1, {...previousPing.request.node1,agent_id:'middle',name:'中继'}, previousPing.request.node2];
    records[0].results = Object.fromEntries(['r1','f0','f1','r0'].map(suffix => {
      const id = 'record-0-' + suffix;
      return [id,{...(suffix === 'r1' ? silent : previousPing.results['record-0']),id}];
    }));
    await refresh();
    assert.equal([...live.querySelectorAll('.mr-ping > b')].map(el=>el.textContent).join(','),'1 → 2,2 → 1,2 → 3,3 → 2');
    assert.equal(live.querySelector('.mr-status').textContent,'未到达');
    assert.ok(!live.querySelectorAll('.mr-ping')[3].querySelector('.mr-range'));
    Object.assign(records[0],previousPing);
    await refresh();
    if (innerWidth<=980) {
      for (const item of host.querySelectorAll('.a-tools-page :is(button,input:not([type=checkbox]),.a-check,summary)')) {
        if (!item.checkVisibility() || item.closest('select')) continue;
        const rect = item.getBoundingClientRect();
        assert.ok(rect.width>=44 && rect.height>=44,'实时控件热区不足 '+item.className+' '+rect.width+'×'+rect.height);
      }
    }
    const swapButton = host.querySelector('.a-tools-swap');
    const rect=swapButton.getBoundingClientRect();
    assert.ok(rect.width>=44 && rect.height>=44,'交换按钮热区不足');
    const pairRect=host.querySelector('.a-tools-pair').getBoundingClientRect();
    assert.ok(Math.abs(rect.left+rect.width/2-pairRect.left-pairRect.width/2)<1,'交换按钮未居中');
    assert.ok(!host.querySelector('.a-tools-form .a-notice,.a-tools-result-head .a-notice'));
    const maskRight=control('export-sensitive').closest('label').getBoundingClientRect().right;
    if (landscape) {
      assert.ok(maskRight<=start.getBoundingClientRect().left);
      assert.ok(config.textContent.includes('修改配置') || config.textContent.includes('收起配置'));
    } else assert.ok(Math.abs(maskRight-host.querySelector('.a-tools-page').getBoundingClientRect().right)<1);
    control('duration').value = '';
    control('max_hops').value = '';
    await checkHistoryRaces(ctx, host, refresh, records);
    assert.equal(control('duration').value, '', '提交改写了其他工具的草稿');
    control('duration').value = '10';
    control('max_hops').value = '30';
    for (const tool of ['ping','traceroute','mtr','iperf3']) {
      choose('tool',tool);
      choose('address1',nodes[0].node_ips[1].address);
      assert.equal(control('address2').value,nodes[1].node_ips[1].address);
      choose('address2',nodes[1].node_ips[0].address);
      assert.equal(control('address1').value,address);
    }
    choose('target_mode','ip');
    control('target_ip').value='2001:db8::a';
    control('target_ip').dispatchEvent(new Event('input',{bubbles:true}));
    assert.equal(control('address1').value,nodes[0].node_ips[1].address);
    choose('target_mode','');
    choose('address1',address);
    choose('address1', '192.0.2.11');
    await refresh();
    assert.equal(control('address1').value, '192.0.2.11', '刷新重置了同族出口');
    choose('address1', address);
    const publicV6 = nodes[1].node_ips[1];
    publicV6.source = 'interface';
    await refresh();
    choose('address1',nodes[0].node_ips[1].address);
    assert.ok(![...control('address2').options].some(option => option.value === publicV6.address), 'IPv6 探测丢失后回退到了网卡地址');
    const probes = nodes[1].node_ips;
    nodes[1].node_ips = [];
    await refresh();
    assert.ok(control('address2').disabled && !control('address2').value && start.disabled, '无探测结果时仍允许网卡测量');
    publicV6.source = 'probe';
    nodes[1].node_ips = probes;
    choose('address1',address);
    await refresh();
    const openArchive = () => host.querySelector('[data-section=records]').click();
    await waitFor(() => control('export-sensitive'), '等待测速历史可用');
    mask();
    archiveReadFailed = true;
    openArchive();
    const failure = await waitFor(() => toast('档案读取失败'), '档案读取失败未浮动提示');
    assert.ok(!failure.textContent.includes('192.0.2.77') && !host.querySelector('.mr-archive .a-notice'), '档案错误未脱敏或挤动页面');
    const retry = [...host.querySelectorAll('.mr-archive button')].find(control => control.textContent === '重新读取' && control.checkVisibility());
    assert.ok(retry, '档案空态缺少重试按钮');
    archiveReadFailed = false;
    retry.click();
    const report = id => host.querySelector(`.mr-archive article[data-record="${id}"] .mr-body`);
    const archivePicker = host.querySelector('.mr-picker'), dates = host.querySelector('.mr-date');
    const [older,newer] = host.querySelectorAll('.mr-step');
    const openPicker = async () => {
      archivePicker.click();
      await waitFor(() => host.querySelector('.mr-rows:popover-open'), '当日记录未弹出');
    };
    const checkTargets = () => {
      if (innerWidth > 980) return;
      for (const item of host.querySelectorAll(':is(.mr-archive,.mr-tabs) :is(button,.a-check,select)')) {
        if (!item.getClientRects().length || item.closest('select') && item.tagName === 'BUTTON') continue;
        const rect = item.getBoundingClientRect();
        assert.ok(rect.height >= 44 && rect.width >= 44, '触控热区不足 '+item.className+' '+rect.width+'×'+rect.height);
      }
    };
    await waitFor(() => report('latest-ping'),'未直达动态最新单日报告');
    assert.ok(newer.disabled && !older.disabled && archivePicker.hidden && !host.querySelector('.mr-rail,.mr-pages,.mr-back'));
    assert.ok(!host.querySelector('.mr-archive').textContent.includes('全部日期'));
    assert.equal(host.querySelector('.mr-head time').textContent,'13:02:32');
    assert.equal(report('latest-ping').querySelectorAll('.mr-ping').length,2);
    checkLatency(report('latest-ping'),.1,.113,.4);
    const pingImage = (await exportText(latestPing,true)).join('|');
    assert.ok(!pingImage.includes('汇总') && pingImage.includes('0.10ms|0.083|0.113|0.013|0%|3 / 3') &&
      pingImage.includes('0.18ms|0.084|0.349|0.119|0%|3 / 3'),'Ping 导出字段顺序或方向错误');
    checkTargets();
    if (!landscape) assert.ok(Math.abs(control('archive_mask').closest('label').getBoundingClientRect().right-maskRight)<1,'切换测量记录后隐藏 IP 偏移');
    dates.click();
    await waitFor(() => host.querySelector('.mr-dates:popover-open'),'日期面板未展开');
    assert.ok(host.querySelector('.mr-dates button').textContent.includes('最新'));
    checkTargets();
    host.querySelector('.mr-dates [data-date="2026-11-12"]').click();
    await waitFor(() => report('iperf3'),'历史日首条报告未加载');
    assert.equal(preferences.archive_date,'2026-11-12');
    for (const id of ['iperf3','udp','mtr','traceroute','record-1','record-0']) {
      if (id === 'mtr') {
        older.click();
        assert.ok(!host.querySelector('.mr-archive [data-record-id]'),'切换日期时旧列表仍可点击');
        await waitFor(() => report('mtr'),'未步进到更早的存档日');
        assert.ok(older.disabled && !newer.disabled);
      }
      const date = dates.dataset.date;
      await openPicker();
      checkTargets();
      const rows = [...host.querySelectorAll('.mr-archive .mr-row')];
      assert.ok(rows.every(row => row.children.length === 7),'当日选择不是七列');
      if (innerWidth > 760) assert.equal(new Set(rows.map(row => row.children[4].getBoundingClientRect().x)).size,1,'方向箭头未对齐');
      const row = rows.find(r => r.dataset.recordId === id);
      assert.ok(row,'缺少记录 '+id);
      row.click();
      const article = await waitFor(()=>report(id),'未按记录 ID 加载报告');
      assert.equal(dates.dataset.date,date);
      assert.equal(preferences.archive_date,date);
      assert.ok(!host.querySelector('.mr-pop:popover-open'));
      assert.ok(!article.textContent.includes('汇总'));
      if (id==='iperf3'||id==='udp') {
        const chart = article.querySelector('.mr-graph'), focus = chart.querySelector('.mr-focus');
        assert.ok(focus.hidden && !chart.querySelector('.mr-average') && article.querySelector('.mr-readout').textContent.includes('范围'));
        chart.dispatchEvent(new PointerEvent('pointermove',{clientX:chart.getBoundingClientRect().left+10}));
        assert.ok(!focus.hidden && !article.querySelector('.mr-readout').textContent.includes('范围'));
        chart.dispatchEvent(new PointerEvent('pointerleave'));
        assert.ok(focus.hidden && article.querySelector('.mr-readout').textContent.includes('范围'));
        article.querySelector('.mr-expand').click();
        assert.equal(article.querySelectorAll('tbody tr').length,10);
        assert.equal(article.querySelectorAll('.mr-loss i').length,id==='udp'?10:0);
        if (id === 'udp') assert.ok(article.querySelector('.mr-expand').textContent.includes('MiB'));
      }
      if (id==='mtr') {
        checkLatency(article,.2,.342,.4);
        const missing = article.querySelectorAll('button.mr-hop-stat')[2];
        assert.ok(!missing.querySelector('.mr-range') && missing.querySelector('.mr-scale').textContent==='未响应');
        assert.ok(!article.querySelector('.mr-hop-stat.selected'));
        const hop = article.querySelector('button.mr-hop-stat');
        const top = hop.getBoundingClientRect().top;
        hop.dispatchEvent(new PointerEvent('pointerenter'));
        assert.equal(hop.getBoundingClientRect().top,top,'MTR 读数推移了悬停跳点');
        hop.click();
        assert.ok(article.querySelector('.mr-section').textContent.includes('第 1 跳'));
        assert.ok(article.querySelector('.mr-section').textContent.includes('最差 0.342 ms'));
        article.querySelector('.mr-section .a-view-control:last-child button:last-child').click();
        assert.equal(article.querySelectorAll('thead th').length,11);
        assert.equal(preferences.mtr_view,'data');
      }
      if (id==='traceroute') {
        assert.equal(article.querySelectorAll('.mr-hop:first-of-type .mr-path').length,2);
        assert.ok(article.querySelector('.mr-rtt').textContent.includes('—'));
      }
      if (id.startsWith('record-')) assert.equal(article.querySelectorAll('.mr-ping').length,id==='record-0'?2:1);
      else assert.equal(article.querySelectorAll('.mr-band .mr-stat').length,4);
      checkTargets();
    }
    host.querySelector('.mr-filter-button').click();
    choose('archive_tool','ping');
    await waitFor(()=>report('record-1'),'筛选未在当前日生效');
    assert.equal(preferences.archive_date,'2026-11-11');
    assert.equal(host.querySelectorAll('.mr-archive .mr-row').length,2);
    await openPicker();
    host.querySelector('.mr-archive [data-record-id="record-0"]').click();
    await waitFor(() => report('record-0'),'原地址变更测试报告未就绪');
    await refresh();
    assert.equal(preferences.archive_tool,'ping');
    assert.ok(report('record-0'),'刷新丢失当前记录');
    host.querySelector('.mr-reuse').click();
    assert.ok(toast('原地址已变化，请核对两端地址后再测试','warn'), '失效地址未浮动提醒');
    openArchive();
    await waitFor(()=>report('record-1'),'复用后未保留历史日');
    host.querySelector('.mr-filter-button').click();
    host.querySelector('.mr-choices > button').click();
    await waitFor(()=>report('mtr'),'清除筛选未恢复历史日');
    dates.click();
    host.querySelector('.mr-dates button').click();
    await waitFor(()=>report('latest-ping'),'无法恢复最新日');
    assert.equal(preferences.archive_date,'');
    const fresh = {...latestPing,id:'new-day',created_at:'2026-12-14T12:00:00Z'};
    archived.unshift(fresh);
    await refresh();
    assert.ok(report('new-day'),'动态最新模式未跟随新存档日');
    archived.shift();
    await refresh();
    archived.unshift({...latestPing,id:'later-today',created_at:'2026-12-13T13:00:00Z'});
    await refresh();
    assert.ok(report('later-today'),'动态最新模式未跟随同日新测量');
    archived.shift();
    const additional = Array.from({length:44},(_,i) => ({...latestPing,id:`older-${i}`}));
    archived.splice(1,0,...additional);
    await refresh();
    await openPicker();
    const list = host.querySelector('.mr-rows');
    assert.equal(list.querySelectorAll('.mr-row').length,40);
    list.querySelector('[data-record-id=older-38]').click();
    await waitFor(()=>report('older-38'),'未选中第一页末条');
    archived.unshift({...latestPing,id:'new-completion'});
    await refresh();
    assert.ok(report('older-38'),'同日新测量使已选记录跨页后被替换');
    archived.shift();
    await refresh();
    await openPicker();
    await waitFor(() => list.matches(':popover-open') && list.scrollHeight > list.clientHeight, '长清单无法滚动');
    list.scrollTop = list.scrollHeight;
    const last = await waitFor(()=>list.querySelector('[data-record-id=older-43]'),'滚动未加载第二批');
    assert.ok(calls.some(path => path.includes('before=older-38')),'未使用精确的较旧分页边界');
    last.click();
    await waitFor(()=>report('older-43'),'第二批记录无法切换');
    await refresh();
    assert.ok(report('older-43'),'刷新回退到第一批记录');
    list.scrollTop = 0;
    await openPicker();
    await waitFor(()=>list.scrollTop > 0,'重新打开未定位到已选记录');
    list.hidePopover();
    // A burst of completions shifts the selected report from page 2 to 25.
    // A refresh must not replay all intervening pages or lose either direction.
    const burst = Array.from({length:940}, (_,i) => ({...latestPing,id:`burst-${i}`}));
    archived.unshift(...burst);
    const beforeAnchor = calls.length;
    await refresh();
    const restored = calls.slice(beforeAnchor).filter(path => path.startsWith('/network-diagnostics/records?'));
    assert.equal(restored.length,1,'深页刷新不应逐页重放');
    assert.equal(new URL(restored[0],location.href).searchParams.get('anchor'),'older-43');
    assert.ok(report('older-43') && list.querySelector('[data-record-id=older-43][aria-current=true]'));
    await openPicker();
    list.scrollTop = 0;
    await waitFor(() => list.querySelector('[data-record-id=burst-920]'),'未能向上加载相邻一页');
    assert.ok(calls.some(path => path.includes('after=older-')),'未使用较新分页边界');
    assert.equal(list.querySelectorAll('[data-record-id=older-43]').length,1);
    list.hidePopover();
    archived.splice(0,burst.length);
    archived.splice(1,additional.length);
    await refresh();
    older.click();
    await waitFor(()=>report('iperf3'),'单日详情未加载');
    assert.equal(host.querySelectorAll('.mr-archive .mr-row').length,2);
    assert.ok(!host.querySelector('.mr-pages'));
    assert.equal(dates.dataset.date,'2026-11-12');
    const draw = CanvasRenderingContext2D.prototype.fillText, download = HTMLAnchorElement.prototype.click;
    const png = [];
    let savedImage = false;
    try {
      CanvasRenderingContext2D.prototype.fillText = function(text,...args) {
        png.push(text);
        return draw.call(this,text,...args);
      };
      HTMLAnchorElement.prototype.click = function() { savedImage = this.download.endsWith('.png'); };
      host.querySelector('.mr-actions button').click();
      await waitFor(()=>savedImage,'档案图片未生成');
      assert.ok(png.includes('2026-11-12 20:01:00') && !png.join('').includes('汇总'),'PNG 日期时间或分段内容不正确');
    } finally {
      CanvasRenderingContext2D.prototype.fillText = draw;
      HTMLAnchorElement.prototype.click = download;
    }
    host.querySelector('.mr-reuse').click();
    const reused = await waitFor(() => toast('已回填 iperf3', 'ok'), '复用参数未浮动提示');
    assert.equal(control('tool').value, 'iperf3');
    const form = host.querySelector('.a-tools-test');
    assert.ok(!form.hidden && !form.querySelector('.a-notice') && !host.querySelector('.mr-feedback'));
    const height = form.offsetHeight;
    reused.querySelector('.a-toast-close').click();
    assert.equal(form.offsetHeight, height, '浮动反馈挤动测试表单');
    await waitFor(() => control('export-sensitive'), '复用后未恢复隐藏开关');
    mask();
    choose('tool','ping');
    const pingRecord = records[0];
    for (const [state,label] of Object.entries({preparing:'准备中',ready:'服务端准备中',running:'测量中',stopping:'停止中',cleanup_pending:'等待回收',failed:'测试失败',canceled:'已停止'})) {
      pingRecord.state=state;
      pingRecord.results[pingRecord.id].error = '测量已停止';
      await refresh();
      assert.ok(host.querySelector('.a-tools-result-head').textContent.includes(label),'缺少状态 '+label);
      assert.equal(checkBadges()[0].textContent, label);
      const buttons = [...host.querySelectorAll('.a-tools-result-head button')];
      if (state==='failed') assertNeutralError(host.querySelector('.a-tools-result-head .mr-status[data-state=failed]'));
      if (state==='stopping') assert.ok(buttons.find(b=>b.textContent==='停止')?.disabled);
      if (state==='failed'||state==='canceled') assert.ok(buttons.some(b=>b.textContent==='重试'));
      if (state==='canceled') assert.ok(!host.querySelector('.a-tools-results .a-notice-error'));
    }
    pingRecord.state='succeeded';
    delete pingRecord.results[pingRecord.id].error;
    const iperf = records.find(record => record.id === 'iperf3');
    const clientError = 'peer gateway.example.test: read timeout at 198.51.100.43:5201';
    iperf.results.iperf3.error = clientError;
    iperf.results['iperf3-server'].stderr = 'failed bind on [fd42::33]:5201 token=fixture-secret';
    iperf.request.parameters.protocol = 'udp';
    const udp = { ...sample, jitter_ms:0.034, lost_percent:0 };
    iperf.results.iperf3.output = {intervals:[{sum:udp}],end:{sum:udp}};
    host.querySelector('[aria-label="诊断工具"] [data-choice=iperf3]').click();
    const udpTable = await waitFor(()=>live.querySelector('.mr-iperf3-body table'),'UDP 抖动列未显示');
    assert.ok(udpTable.textContent.includes('抖动'));
    assert.equal(udpTable.querySelector('tbody td:last-child').textContent,'0%');
    assert.ok(!udpTable.textContent.includes('重传'),'UDP 数据含空的 TCP 专属列');
    mask();
    const iperfCard=host.querySelector('.a-tools-results');
    assert.ok(iperfCard.textContent.includes('peer gateway.example.test: read timeout at 198.51.*.*:5201'));
    assert.ok(iperfCard.textContent.includes('failed bind on [fd42:****::33]:5201'));
    assert.ok(!iperfCard.textContent.includes('fixture-secret'));
    assert.ok((await exportText(iperf,true)).join('').includes('peer gateway.example.test: read timeout at 198.51.*.*:5201'));
    mask();
    assert.ok(iperfCard.textContent.includes(clientError) && iperfCard.textContent.includes('failed bind on [fd42::33]:5201'));
    assert.ok(!iperfCard.textContent.includes('fixture-secret'));
    host.querySelector('[aria-label="诊断工具"] [data-choice=ping]').click();
    await waitFor(()=>resultEndpoint(0),'未恢复 Ping 记录');
    records[0].request.node1.name += '超长节点名称'.repeat(12);
    records[0].request.node1.address = '2001:db8:1234:5678:abcd:ef01:2345:6789';
    await refresh();
    const selectedRecord = head();
    assert.ok(summary().textContent.includes(records[0].request.node1.address),'记录截断 IPv6 数据');
    assert.ok(selectedRecord.scrollWidth<=selectedRecord.clientWidth+1,'长记录信息超出分组');
    const longRoute = selectedRecord.querySelector('.mr-endpoints');
    assert.ok(longRoute.scrollWidth<=longRoute.clientWidth+1,'长记录溢出');
    for(let i=0;i<3;i++) records.push({...structuredClone(records[0]),id:`long-${i}`});
    await refresh();
    recent.click();
    const picker = await waitFor(()=>document.querySelector('.a-tools-picker:popover-open'),'近期记录未打开');
    const selectedRow = picker.querySelector('[aria-current=true]');
    assert.ok(selectedRow.querySelector('.a-icon') && !picker.querySelector('.a-picker-status,.a-resource-id'),'记录不应显示在线状态');
    for (const row of recentRows()) {
      assert.equal(row.children.length,7);
      assert.ok(row.scrollWidth<=row.clientWidth+1,'长端点溢出记录选项');
    }
    const search = picker.querySelector('input');
    search.value = '192.0.2.99';search.dispatchEvent(new Event('input'));
    assert.equal(picker.querySelectorAll('.mr-row:not([hidden])').length,1,'未按目标地址筛选历史');
    search.dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',bubbles:true}));
    await waitFor(() => live.dataset.record === 'record-1','键盘选择记录未更新');
    await pick('record-0');
    const failedFlag = head().querySelector('img').parentElement;
    failedFlag.querySelector('img').dispatchEvent(new Event('error'));
    assert.equal(failedFlag.textContent,failedFlag.dataset.regionCode,'记录旗帜失败未回退');
    assert.ok(selectedRecord.textContent.includes('历史来源节点'),'记录旗帜回退丢失节点名');
    host.querySelector('[aria-label="交换两端"]').click();
    assert.equal(code(1),'TW','交换后节点1旗帜错配');assert.equal(code(2),'US','交换后节点2旗帜错配');
    choose('target_mode','ip');
    assert.ok(host.querySelector('[aria-label="交换两端"]').hidden && !control('target_ip').closest('.a-field').hidden,'自定义目标仍显示交换或隐藏输入');
    choose('address1',nodes[1].capabilities.addresses[1]);
    assert.equal(selectedLabel('address1').querySelector('code').textContent,nodes[1].capabilities.addresses[1],'IPv6 地址未完整显示');
    if (innerWidth<=700) host.querySelector('.a-tools-address-toggle').click();
    control('address1').nextElementSibling.click();
    const addressMenu = await waitFor(()=>document.querySelector('.a-resource-picker[data-resource-kind=address]:popover-open'),'地址下拉未打开');
    const anchorRect = control('address1').nextElementSibling.getBoundingClientRect();
    const menuRect = addressMenu.getBoundingClientRect();
    assert.ok(Math.abs(anchorRect.left - menuRect.left) <= 1 && Math.abs(anchorRect.right - menuRect.right) <= 1, '地址菜单与触发框边缘未对齐');
    assert.ok(!addressMenu.querySelector('[role=option]:not(:has(.a-tools-ip))'), '地址菜单包含空选项');
    const ipOption = addressMenu.querySelector('[aria-selected=true] code');
    assert.equal(ipOption.textContent,nodes[1].capabilities.addresses[1]);
    assert.ok(ipOption.getBoundingClientRect().right<=addressMenu.getBoundingClientRect().right,'完整 IPv6 超出地址选项');
    const addressRows = [...addressMenu.querySelectorAll('.a-tools-ip')];
    for (const row of addressRows) {
      const tag = row.querySelector('.a-badge').getBoundingClientRect();
      const text = row.querySelector('code').getBoundingClientRect();
      assert.ok(Math.abs(tag.y + tag.height / 2 - text.y - text.height / 2) <= 1, '地址标签和 IP 未居中');
      assert.ok(Math.abs(text.left - addressRows[0].querySelector('code').getBoundingClientRect().left) <= 1, 'IPv4 / IPv6 地址列未对齐');
    }
    addressMenu.hidePopover();
    choose('target_mode','');
    assert.equal(code(2),'US','切换目标类型丢失旗帜');
    const image = control('node1').querySelector('option[value="host-b/share-1"] img');
    image.dispatchEvent(new Event('error'));
    assert.ok(control('node1').querySelector('option[value="host-b/share-1"]').textContent.includes('TW'),'图片失败没有地区代码回退');
    agents[1].region_code='';await refresh();
    assert.equal(code(1),'','未知地区保留旧旗帜');
    assert.ok(control('node1').textContent.includes('同名节点'),'未知地区丢失节点名称');
    nodes=nodes.slice(0,1);await refresh();
    assert.equal(control('node1').value,'','授权撤销保留失效选择');
    assert.equal(control('node1').options.length,2,'授权撤销保留失效节点');
    choose('tool','traceroute');
    nodes[0].capabilities.tools.nexttrace = {};
    nodes[0].capabilities.providers = {};
    await refresh();
    choose('node1',key(nodes[0])); choose('node2',key(nodes[0]));
    const warning = host.querySelector('.a-tools-readiness');
    assert.equal(warning.querySelectorAll('.a-tools-readiness-row').length,1);
    for(const reason of ['请升级 Agent 并准备诊断工具','未上报查询能力','来源端与目标端相同']) assert.equal(warning.textContent.split(reason).length,2);
    assert.ok(start.disabled && !warning.textContent.includes('；'));
    choose('target_mode','ip'); control('target_ip').value='999.2.3.4';control('target_ip').dispatchEvent(new Event('input',{bubbles:true}));
    assert.equal(control('target_ip').getAttribute('aria-invalid'),'true');
    assert.ok(start.disabled && !host.querySelector('#diagnostic-ip-error').hidden);
    choose('tool','iperf3'); choose('protocol','udp'); assert.equal(preferences.protocol_iperf3,'udp');
    assert.ok(!control('reverse').disabled); control('reverse').checked=true;
    nodes[0].capabilities.tools.iperf3.reverse=false; await refresh();
    assert.ok(control('reverse').disabled && !control('reverse').checked, '旧 Agent 未关闭反向测速');
    grantReadFailed=true; openGrants(); choose('grant_node','host-a');
    const retryGrant=await waitFor(()=>[...document.querySelectorAll('dialog button')].find(b=>b.textContent==='重新读取'),'授权没有局部重试');
    assert.ok(toast('读取授权失败')?.closest('dialog[open]'), '授权错误未浮动在弹窗上层');
    grantReadFailed=false; retryGrant.click(); await waitFor(()=>control('grant'),'重试未恢复授权');closeGrants();
    historyStatus=403; await refresh();
    assert.equal(recentRows().length,0);
    assert.equal(live.querySelector('.mr-body'),null);
    const deniedCalls=calls.filter(path=>path.startsWith('/network-diagnostics?')).length;
    await new Promise(resolve=>setTimeout(resolve,2150));
    assert.equal(calls.filter(path=>path.startsWith('/network-diagnostics?')).length,deniedCalls,'权限失效后仍轮询');
    historyStatus=200; await refresh();
    assert.ok(recentRows().length>0);
    regionGate=new Promise(resolve=>{releaseRegions=resolve});orderGate=new Promise(resolve=>{releaseOrder=resolve});
    const pending=refresh();active=false;controller.abort();releaseRegions();releaseOrder();await pending;
    assert.equal(control('node1').options.length,2,'迟到响应改变已销毁页面');
    assert.ok(document.documentElement.scrollWidth<=innerWidth+1,'诊断长节点名称造成页面溢出');
  } finally { if (!preview) { active=false;controller.abort(); } }
}

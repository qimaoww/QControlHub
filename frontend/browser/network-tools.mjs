import { applyAppearance } from '../analytics/appearance.js';
import { networkToolsPage } from '../analytics/network-tools.js';
import { downloadMeasurementImage } from '../analytics/network-tools-export.js';
import { bindResourcePickers } from '../analytics/resource-picker.js';
import { node, button } from '../analytics/ui.js';
import { assert, waitFor } from './assertions.mjs';

// Inspect the text actually drawn into the PNG, including off-screen return paths.
async function exportText(record, root, masked) {
  const prototype = CanvasRenderingContext2D.prototype;
  const original = prototype.fillText;
  const lines = [];
  prototype.fillText = function (value, ...args) {
    lines.push(value);
    return original.call(this, value, ...args);
  };
  try {
    await downloadMeasurementImage(record, root, masked, () => false);
    return lines;
  } finally {
    prototype.fillText = original;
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
  nodes[0].capabilities.addresses[0] = '100.64.19.34';
  const records = [0,1].map(index => ({id:`record-${index}`,created_at:`2026-11-12T12:0${1-index}:00Z`,state:'succeeded',results:{},request:{parameters:{tool:'ping',protocol:'icmp',count:3,interval_ms:1000,timeout_ms:1000,size:56},bidirectional:index===0,node1:{agent_id:'host-a',instance_id:'share-0',name:'历史来源节点',address:'2001:db8::1'},node2:index===0?{agent_id:'host-b',instance_id:'share-1',name:'历史目标节点',address:'2001:db8::2'}:{name:'192.0.2.99',address:'192.0.2.99'}}}));
  for (const record of records) for (const id of [record.id,...(record.request.bidirectional?[record.id+'-reverse']:[])]) record.results[id]={id,state:'succeeded',output:{sent:3,received:3,loss_percent:0,avg_ms:20.3,min_ms:18.1,max_ms:22.3,stdev_ms:0.1,reached:true}};
  const geo = {whois:'CTG-CN',asnumber:'4809',country:'中国',city:'香港',domain:'provider.example.test'};
  const traceOutput = {Hops:[[{TTL:1,Address:'59.43.0.1',Success:true,Geo:geo,RTT:420000}]],StopReason:{reason:'destination_reached'}};
  const mtrOutput = {stats:[{ttl:1,ip:'59.43.0.1',geo,snt:5,received:5,loss_percent:0,last_ms:2,avg_ms:2,best_ms:1,wrst_ms:3,stdev_ms:0.2}],iteration:5,path_end:{reason:'destination_reached'}};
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
  const calls = [];
  const grants = {one:{enabled:false,revision:3}};
  const preferences = {};
  let historyStatus = 200, grantReadFailed = false;
  const ctx = {preferences:{ready:async()=>{},get:()=>preferences,patch:(_,changes)=>Object.assign(preferences,changes)},signal:controller.signal,current:()=>active,state:{data:{}},can:permission=>['agents.read','tasks.execute','agents.manage'].includes(permission),onRefresh:run=>{refresh=run},
    dialog:(title,content,{surface}) => {
      const box = node('dialog',{className:'a-dialog a-workspace-dialog '+surface},node('header',{className:'a-dialog-head'},node('h2',{},title),button('关闭',()=>box.close())),node('div',{className:'a-dialog-body'},content));
      content.lastElementChild.classList.add('a-dialog-footer');
      document.body.append(box);box.showModal();box.addEventListener('close',()=>box.remove(),{once:true});return box;
    },api:async (path,init={})=>{
    calls.push(path);
    if (path==='/preferences/node-order') { await orderGate; if (orderFailure) throw new Error('order unavailable'); return {ids:[...order],revision:1}; }
    if (path==='/agents') { await regionGate; return structuredClone(agents); }
    if (path==='/network-diagnostics/nodes') return structuredClone(nodes);
    if (path.startsWith('/network-diagnostics?') && historyStatus !== 200) throw Object.assign(new Error('读取失败'),{status:historyStatus});
    if (path.endsWith('/sharing') && grantReadFailed) throw Object.assign(new Error('读取授权失败'),{status:502});
    if (path.startsWith('/network-diagnostics?')) {
      const filters = new URLSearchParams(path.split('?')[1]);
      assert.equal(filters.get('exclude_topology_probes'), 'true', '工具历史未排除拓扑探测');
      return structuredClone(records.filter(record => record.request.parameters.tool === filters.get('tool')));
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
    choose('node1',key(nodes[0]));choose('node2',key(nodes[1]));
    const start = [...host.querySelectorAll('button')].find(button=>button.textContent==='开始测试');
    assert.ok(!start.disabled,'未加载地区阻塞可用诊断');
    const address = control('address1').value;
    assert.equal(address, nodes[0].node_ips[0].address, '工具页使用了共享网卡 IP 而非节点页公网 IP');
    assert.ok([...control('address1').options].some(option => option.value === '100.64.19.34' && option.textContent.includes('网卡')), '未保留手动网卡地址');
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
    const resultEndpoint = index => selectedLabel('measurement').querySelectorAll('[data-record-endpoints] .a-probe-name')[index];
    const summary = () => selectedLabel('measurement').querySelector('.a-tools-record-meta');
    const mask = () => control('export-sensitive').click();
    await waitFor(() => resultEndpoint(1), '地区慢请求阻塞诊断回执');
    assert.equal(summary().querySelector('time').textContent, '20:01:00', 'record time did not use the panel zone');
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
    closeGrants();await waitFor(()=>!control('grant_node'),'授权弹窗关闭失败');
    for (const i of [1,2]) assert.ok(trigger(i).querySelector('.a-resource-id')?.textContent.includes(key(nodes[i-1])), '同名共享实例缺少稳定标识');
    const repeated = nodes[0].name;
    nodes[0].name='唯一节点';await refresh();
    await waitFor(()=>!trigger(1).querySelector('.a-resource-id') && !trigger(2).querySelector('.a-resource-id'),'资源改名后仍有重复名称标记');
    nodes[0].name=repeated;await refresh();
    assert.ok(trigger(2).querySelector('img[src$="/cn"]'),'未复用台湾旗帜规则');
    assert.equal(control('address1').value,address,'地区更新重置地址');
    await waitFor(()=>control('measurement').options.length===2,'测量记录未载入');
    const latest = control('measurement').options[0].textContent;
    for (const text of ['历史来源节点','历史目标节点','↔','ICMP']) assert.ok(latest.includes(text),`记录缺少 ${text}`);
    assert.equal(control('measurement').options[0].querySelectorAll('.a-probe-name').length,2,'记录未分行');
    for (const root of [control('measurement').options[0],selectedLabel('measurement')]) {
      assert.ok(root.querySelector('[data-region-code="HK"]') && root.querySelector('[data-region-code="TW"]'),'记录两端旗帜缺失');
    }
    assert.ok(!latest.includes('最新') && !latest.includes('共享实例'),'记录保留冗余标签');
    const path = selectedLabel('measurement').querySelector('[data-record-endpoints]');
    const checkBadges = () => {
      const badges = host.querySelectorAll('.a-tools-record-state > .a-badge');
      assert.ok(badges.length, '结果头缺少状态胶囊');
      for (const badge of badges) {
        const style = getComputedStyle(badge);
        assert.equal(badge.getBoundingClientRect().height, 24, '结果状态胶囊高度不一致');
        assert.equal(style.borderTopWidth, '1px', '结果状态胶囊缺少细框');
        assert.notEqual(style.borderTopColor, 'rgba(0, 0, 0, 0)', '结果状态胶囊边框透明');
        assert.notEqual(style.backgroundColor, 'rgba(0, 0, 0, 0)', '结果状态胶囊缺少底色');
      }
      return [...badges];
    };
    assert.equal(path.querySelector('.a-tools-record-direction').textContent,'↔','历史选择器丢失方向');
    assert.ok(summary().textContent.includes('2001:****::1') && summary().textContent.includes('2001:****::2'),'两端掩码未显示');
    assert.ok(!host.querySelector('.a-tools-route'),'结果重复显示端点栏');
    mask();
    assert.ok(summary().textContent.includes('2001:db8::1') && summary().textContent.includes('2001:db8::2'),'关闭后两端原始地址未恢复');
    const reverse = host.querySelector('[aria-label="测量方向"] button:last-child');
    reverse.click();
    assert.ok(host.querySelector('[data-measurement-result="record-0"]').hidden,'切换方向没有收起去程');
    assert.ok(resultEndpoint(0).textContent.includes('历史目标节点'),'回程来源没有反转');
    await refresh();assert.equal(reverse.getAttribute('aria-pressed'),'true','刷新丢失方向');
    choose('measurement','record-1');
    assert.ok(host.querySelector('[data-refresh-key="record-1"]'),'选择记录与结果不一致');
    assert.equal(control('measurement').options[1].textContent.split('192.0.2.99').length,2,'自定义目标地址重复');
    if (!preview) {
      const masked = await exportText(records[1], host, true);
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
    assert.equal(control('measurement').value,'record-1','刷新重置历史记录选择');
    assert.ok(selectedLabel('measurement').querySelector('[data-region-code="US"]'),'地区刷新未更新已选记录旗帜');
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
    choose('measurement','record-0');
    for (const [mode,cols] of [['traceroute',6],['mtr',11],['iperf3',4],['ping',4]]) {
      host.querySelector(`[aria-label="诊断工具"] [data-choice="${mode}"]`).click();
      const view = await waitFor(()=>host.querySelector(`.a-tools-measurement:not([hidden]) [data-tool="${mode}"]`),mode+' 结果未显示');
      const badges = checkBadges();
      if (mode === 'iperf3') {
        const record = selectedLabel('measurement').querySelector('.a-tools-record');
        const [route, meta] = record.children;
        const wide = view.closest('.a-tools-results').clientWidth > 42 * parseFloat(getComputedStyle(document.documentElement).fontSize);
        const trigger = record.closest('.a-resource-trigger');
        for (const action of host.querySelectorAll('.a-tools-result-head .a-actions:last-child > :is(.a-button,.a-check)')) {
          assert.equal(action.getBoundingClientRect().height, 34, '结果头动作控件未对齐');
        }
        if (wide) {
          await waitFor(() => record.classList.contains('is-inline'), '桌面常规记录未单行显示');
          assert.ok(Math.abs(route.getBoundingClientRect().top - meta.getBoundingClientRect().top) <= 2, '线路与元数据未对齐');
          assert.ok(trigger.getBoundingClientRect().height <= 36, '桌面触发器未收紧');
          assert.equal(getComputedStyle(route, '::after').width, '1px', '桌面缺少单行分隔线');
        } else {
          assert.ok(meta.getBoundingClientRect().top >= route.getBoundingClientRect().bottom, '窄屏记录未分行');
          assert.equal(getComputedStyle(route, '::after').content, 'none', '窄屏出现孤立分隔线');
        }
        assert.equal(badges.map(badge => badge.textContent).join(' · '), '测量结束 · 反向测速 · 服务端已回收');
        assert.equal(new Set(badges.map(badge => getComputedStyle(badge).backgroundColor)).size, 3, '三层状态底色未区分');
      }
      assert.ok(document.documentElement.scrollWidth <= innerWidth + 1, mode + ' 页面横向溢出');
      assert.equal(view.querySelector('table').tHead.rows[0].cells.length,cols);
      for (const region of view.querySelectorAll('.a-table-scroll')) {
        const bounds = region.getBoundingClientRect();
        assert.ok(region.scrollWidth <= region.clientWidth + 1, mode + ' 测量表超出容器');
        for (const cell of region.querySelectorAll('tbody td')) {
          const rect = cell.getBoundingClientRect();
          assert.ok(rect.width > 0 && rect.left >= bounds.left - 1 && rect.right <= bounds.right + 1, mode + ' 测量字段未完整显示');
          assert.ok(cell.scrollWidth <= cell.clientWidth + 1, mode + ' 测量内容超出字段');
        }
      }
      if (mode==='mtr' || mode==='traceroute') {
        assert.equal([...view.querySelectorAll('.a-trace-hop')].find(e=>e.textContent==='[CTG-CN]')?.textContent,'[CTG-CN]');
        for (const [kind,color] of [['hop','rgb(138, 90, 0)'],['ip','rgb(168, 37, 112)'],['geo','rgb(36, 93, 168)'],['latency','rgb(8, 124, 124)']]) {
          assert.equal(getComputedStyle(view.querySelector('.a-trace-'+kind)).color,color);
        }
      } else {
        assert.equal(view.querySelectorAll('.nm-stat').length,4);
        const left = el => el.getBoundingClientRect().left;
        assert.ok(Math.abs(left(view.querySelector('.a-tools-metric-value')) - left(host.querySelector('.a-tools-result-head .a-resource-trigger'))) <= 1, '首个指标与记录选择器未对齐');
        const metrics = [...view.querySelectorAll('.a-tools-metrics .nm-stat')];
        if (mode === 'ping') {
          const measurement = view.closest('.a-tools-measurement');
          const compact = measurement.clientWidth <= 42 * parseFloat(getComputedStyle(document.documentElement).fontSize);
          assert.equal(new Set(metrics.map(item => item.getBoundingClientRect().top)).size, compact ? 2 : 1, 'Ping 摘要行数不正确');
          for (const item of metrics) {
            const number = item.querySelector('.a-tools-metric-value');
            const range = document.createRange();
            for (const text of item.querySelectorAll('dt, .a-tools-metric-value')) {
              range.selectNodeContents(text);
              assert.equal(range.getClientRects().length, 1, 'Ping 摘要数值或标签断行');
            }
            const unit = item.querySelector('.a-tools-metric-unit');
            assert.ok(unit.getBoundingClientRect().left >= number.getBoundingClientRect().right, 'Ping 摘要单位掉到下一行');
          }
        }
        if (mode === 'iperf3') assert.ok(!view.querySelector('th[data-column="抖动（ms）"]'), 'TCP 数据含空的 UDP 专属列');
      }
      if (!preview) {
        const record = records.find(item => item.id === control('measurement').value);
        mask();
        const masked = await exportText(record, host, true);
        const liveText = host.querySelector('.a-tools-results').textContent;
        assert.equal(preferences.mask_export,true);
        assert.ok(liveText.includes('2001:****::1'), '实时地址未掩码');
        assert.ok(masked.some(line => line.includes('2026/11/12 20:01:00')), 'PNG did not use the panel zone');
        assert.ok(masked.includes('2001:****::1'), '导出地址未使用相同掩码');
        const from = record.request.node1, to = record.request.node2;
        for (const name of [from.name, to.name]) assert.equal(masked.filter(line => line === name).length, record.request.bidirectional ? 2 : 1);
        for (const privateValue of [from.address, to.address, ipv6, '59.43.0.1', 'diagnostic output']) {
          assert.ok(!liveText.includes(privateValue), mode+' 实时结果泄露测试地址或原文');
          assert.ok(!masked.join('').includes(privateValue), mode + ' 脱敏图片含诊断地址或原文');
        }
        if (mode === 'mtr' || mode === 'traceroute') {
          for (const text of [hostname, geo.domain, geo.city,'AS4809','[CTG-CN]']) {
            assert.ok(view.textContent.includes(text), mode+' 隐藏 IP 时丢失 '+text);
            assert.ok(masked.join('').includes(text), mode+' 导出丢失 '+text);
          }
        }
        mask();
        assert.equal(preferences.mask_export,false);
        const measurement = view.closest('.a-tools-measurement');
        assert.ok(!measurement.textContent.includes('工具诊断') && !measurement.textContent.includes('diagnostic output'), '结果表残留工具诊断');
        assert.equal(Boolean(measurement.querySelector('footer')), mode === 'traceroute' || mode === 'mtr', '仅在有 IP 查询摘要时显示页脚');
        if (mode === 'traceroute' || mode === 'mtr') assert.ok(view.textContent.includes(ipv6) && view.textContent.includes(hostname),'关闭脱敏未恢复完整跳点');
        const original = await exportText(record, host, false);
        for (const ep of [from, to]) assert.ok(original.includes(ep.name) && original.includes(ep.address), mode + ' 完整导出缺少节点或地址');
      }
      assert.equal(host.querySelectorAll('[aria-label="诊断协议"] button').length,mode==='iperf3'?2:mode==='ping'?1:3);
    }
    // Keep each short node name together, including hyphenated node codes.
    const pingRoute = records[0].request;
    const originalNames = [pingRoute.node1.name, pingRoute.node2.name];
    [pingRoute.node1.name, pingRoute.node2.name] = ['[示例数据] 东京 · JP-01','[示例数据] 香港 · HK-02'];
    await refresh();
    for (const label of selectedLabel('measurement').querySelectorAll('.a-probe-name strong')) {
      const range=document.createRange();
      range.selectNodeContents(label);
      assert.equal(range.getClientRects().length,1,'短节点名称被拆行');
    }
    if (preview) {
      mask();
      host.dataset.diagnosticReady = "";
      return;
    }
    [pingRoute.node1.name, pingRoute.node2.name] = originalNames;
    const pingRecord = records[0];
    for (const [state,label] of Object.entries({preparing:'准备中',ready:'服务端就绪',running:'执行中',stopping:'停止中',cleanup_pending:'等待确认资源回收',failed:'失败',canceled:'已停止'})) {
      pingRecord.state=state;
      pingRecord.results[pingRecord.id].error = '测量已停止';
      await refresh();
      assert.ok(host.querySelector('.a-tools-result-head').textContent.includes(label),'缺少状态 '+label);
      assert.equal(checkBadges()[0].textContent, label);
      const buttons = [...host.querySelectorAll('.a-tools-result-head button')];
      if (state==='stopping') assert.ok(buttons.find(b=>b.textContent==='停止中')?.disabled);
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
    const udpTable = await waitFor(()=>host.querySelector('[aria-label="iperf3 每秒统计"] td[data-column="抖动（ms）"]')?.closest('table'),'UDP 抖动列未显示');
    assert.equal(udpTable.querySelector('[data-column="丢包"]:is(td)').textContent,'0%');
    assert.ok(!udpTable.querySelector('[data-column="重传"]'),'UDP 数据含空的 TCP 专属列');
    mask();
    const iperfCard=host.querySelector('.a-tools-results');
    assert.ok(iperfCard.textContent.includes('peer gateway.example.test: read timeout at 198.51.*.*:5201'));
    assert.ok(iperfCard.textContent.includes('failed bind on [fd42:****::33]:5201'));
    assert.ok(!iperfCard.textContent.includes('fixture-secret'));
    assert.ok((await exportText(iperf,host,true)).join('').includes('peer gateway.example.test: read timeout at 198.51.*.*:5201'));
    mask();
    assert.ok(iperfCard.textContent.includes(clientError) && iperfCard.textContent.includes('failed bind on [fd42::33]:5201'));
    assert.ok(!iperfCard.textContent.includes('fixture-secret'));
    host.querySelector('[aria-label="诊断工具"] [data-choice=ping]').click();
    await waitFor(()=>resultEndpoint(0),'未恢复 Ping 记录');
    records[0].request.node1.name += '超长节点名称'.repeat(12);
    records[0].request.node1.address = '2001:db8:1234:5678:abcd:ef01:2345:6789';
    await refresh();
    const selectedRecord = selectedLabel('measurement');
    assert.ok(summary().textContent.includes(records[0].request.node1.address),'记录截断 IPv6 数据');
    assert.ok(selectedRecord.scrollWidth<=selectedRecord.clientWidth+1,'长记录信息超出分组');
    const longRoute = selectedRecord.querySelector('.a-tools-record-route');
    assert.equal(getComputedStyle(longRoute, '::after').content, 'none', '长记录折行后仍有分隔线');
    const recordTrigger = control('measurement').nextElementSibling;
    recordTrigger.click();
    const picker = await waitFor(()=>document.querySelector('.a-resource-picker[data-resource-kind=measurement]:popover-open'),'历史记录下拉未打开');
    const selectedRow = picker.querySelector('[aria-selected=true]');
    assert.ok(selectedRow.querySelector('.a-icon') && !picker.querySelector('.a-picker-status,.a-resource-id'),'历史记录不应显示节点在线状态或节点标识');
    for (const row of picker.querySelectorAll('[role=option]')) {
      const label = row.querySelector('.a-tools-record'), meta = label.querySelector('small');
      assert.ok(meta.getBoundingClientRect().top >= label.firstElementChild.getBoundingClientRect().bottom - 1,'协议时间与端点挤在同一行');
      assert.ok(row.scrollWidth <= row.clientWidth + 1,'长端点溢出记录选项');
    }
    const search = picker.querySelector('input');
    search.value = '192.0.2.99';search.dispatchEvent(new Event('input'));
    assert.equal(picker.querySelectorAll('[role=option]').length,1,'未按目标地址筛选历史');
    search.dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',bubbles:true}));
    assert.equal(control('measurement').value,'record-1','键盘选择记录未更新');
    choose('measurement','record-0');
    const failedFlag = selectedRecord.querySelector('img').parentElement;
    failedFlag.querySelector('img').dispatchEvent(new Event('error'));
    assert.equal(failedFlag.textContent,failedFlag.dataset.regionCode,'记录旗帜失败未回退');
    assert.ok(selectedRecord.textContent.includes('历史来源节点'),'记录旗帜回退丢失节点名');
    host.querySelector('[aria-label="交换两端"]').click();
    assert.equal(code(1),'TW','交换后节点1旗帜错配');assert.equal(code(2),'US','交换后节点2旗帜错配');
    choose('target_mode','ip');
    assert.ok(host.querySelector('[aria-label="交换两端"]').hidden && !control('target_ip').closest('.a-field').hidden,'自定义目标仍显示交换或隐藏输入');
    choose('address1',nodes[1].capabilities.addresses[1]);
    assert.equal(selectedLabel('address1').querySelector('code').textContent,nodes[1].capabilities.addresses[1],'IPv6 地址未完整显示');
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
    grantReadFailed=false; retryGrant.click(); await waitFor(()=>control('grant'),'重试未恢复授权');closeGrants();
    historyStatus=403; await refresh();
    assert.equal(control('measurement').options.length,0);
    assert.equal(host.querySelector('[data-measurement-result]'),null);
    const deniedCalls=calls.filter(path=>path.startsWith('/network-diagnostics?')).length;
    await new Promise(resolve=>setTimeout(resolve,2150));
    assert.equal(calls.filter(path=>path.startsWith('/network-diagnostics?')).length,deniedCalls,'权限失效后仍轮询');
    historyStatus=200; await refresh();
    assert.ok(control('measurement').options.length>0);
    regionGate=new Promise(resolve=>{releaseRegions=resolve});orderGate=new Promise(resolve=>{releaseOrder=resolve});
    const pending=refresh();active=false;controller.abort();releaseRegions();releaseOrder();await pending;
    assert.equal(control('node1').options.length,2,'迟到响应改变已销毁页面');
    assert.ok(document.documentElement.scrollWidth<=innerWidth+1,'诊断长节点名称造成页面溢出');
  } finally { if (!preview) { active=false;controller.abort(); } }
}

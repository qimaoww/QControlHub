import { assert, waitFor, delay } from './assertions.mjs';
import { openNodeSettings, startNativeNodes } from './agent-detail-actions.mjs';

export async function testAgentOverview({ testAPI }) {
  await startNativeNodes();
  await testNativeAddressRefresh(testAPI);
  const button = text => [...document.querySelectorAll('button')].find(item => item.textContent === text);
  const card = id => document.querySelector(`.a-node-card[data-agent-id="${id}"]`);
  const flag = await waitFor(() => card('alpha').querySelector('img[src="/api/v1/region-flags/cn"]'), '节点地区没有统一 SVG 旗帜');
  await waitFor(() => flag.complete && flag.naturalWidth > 0, '节点旗帜没有载入');
  assert.equal(flag.parentNode.getAttribute('aria-label'), '中国台湾', '节点地区无可读名称');
  assert.equal(flag.parentNode.title, '中国台湾 (TW)', '节点地区缺少名称及代号');
  await waitFor(() => card('bravo').querySelector('img[src="/api/v1/region-flags/sg"]'), '内联地区未渲染');
  assert.ok(!testAPI.calls.some(call => call.path === '/agents/bravo/region'), '已有内联地区仍逐节点查询');
  const network = card('alpha').querySelector('.nm-readings');
  assert.ok([...network.querySelectorAll('[data-reading]')].map(el=>el.dataset.reading).join(',')==='rx,tx,total' && network.textContent.includes('MiB/s') && network.textContent.includes('累计收发'), '节点丢失速率或累计流量');
  const stableCard = card('alpha'), search = document.querySelector('input[name=search]');
  search.focus(); search.value = 'ALPHA'; search.dispatchEvent(new Event('input', { bubbles: true }));
  search.setSelectionRange(1, 3);
  assert.equal(document.activeElement, search, `筛选前未取得焦点：${document.activeElement?.outerHTML}`);
  const filteredCard = card('alpha');
  testAPI.agents[0].metrics.network_rx_bps = 2 * 1048576;
  testAPI.agents[0].metrics.network_rx_bytes = 2 ** 30;
  button('刷新').click();
  await waitFor(() => card('alpha').querySelector('[data-reading=rx]').textContent === '2.00', '网络速率未刷新');
  assert.equal(card('alpha'), filteredCard, '刷新重建节点卡片');
  assert.equal(document.activeElement, search, `刷新丢失搜索焦点：${document.activeElement?.outerHTML}`);
  assert.equal(search.selectionStart, 1, '刷新丢失文本选择');
  assert.equal(search.value, 'ALPHA', '刷新重置筛选');
  assert.equal(stableCard,filteredCard,'搜索重建已存在卡片');
  search.value = ''; search.dispatchEvent(new Event('input', { bubbles: true }));
  button('列表').click();
  const list = await waitFor(() => document.querySelector('.nm-list .nm-row[data-refresh-key=alpha]')?.closest('.nm-list'), '列表视图未切换');
  assert.ok(list.textContent.includes('接收 MiB/s'), '列表缺少接收速率');
  const toggle = list.querySelector('[data-refresh-key=alpha] .nm-expand');
  toggle.click();
  const detail = await waitFor(()=>document.querySelector('#overview-alpha'),'展开后未显示运行概况');
  assert.ok(detail.querySelector('.nm-panels').checkVisibility(),'运行概况不可见');
  assert.ok(detail.querySelector('.nm-tile-flow').textContent.includes('1 GiB'),'累计接收未刷新');
  toggle.click();
  await testNetworkLayout(testAPI);
  await testNodePageSizes(testAPI);
  await waitFor(() => !document.querySelector('#app[aria-busy=true]'), '视图保存未结束');
  testAPI.nodeView.revision++;
  button('卡片').click();
  await waitFor(() => !document.querySelector('#app[aria-busy=true]') && [...document.querySelectorAll('[role=alert],.a-toast')].some(el=>el.textContent.includes('冲突')), '视图并发冲突未反馈');
  assert.ok(document.querySelector('.nm-list'), '冲突未采用服务端当前视图');
  button('卡片').click(); await waitFor(() => card('alpha'), '卡片视图未恢复');
  assert.equal(testAPI.nodeView.view, 'cards', '视图未保存到 API');
  const stable = card('alpha');
  testAPI.agentsFailure = true; button('刷新').click();
  await waitFor(() => [...document.querySelectorAll('[role=status],[role=alert]')].some(el=>el.textContent.includes('更新失败')), '读取失败未保留状态');
  assert.equal(card('alpha'), stable, '失败清空有效节点');
  await waitFor(() => !button('刷新').disabled, '失败后刷新未解锁');
  testAPI.agentsFailure = false; button('刷新').click();
  await waitFor(() => card('alpha') && ![...document.querySelectorAll('[role=status],[role=alert]')].some(el => el.checkVisibility() && el.textContent.includes('更新失败')), '节点读取未恢复');
  await delay(20);
  assert.ok(document.documentElement.scrollWidth <= innerWidth + 1, '节点列表横向溢出');
}

async function testNativeAddressRefresh(testAPI) {
  const original = testAPI.agents[0];
  const clipboard = Object.getOwnPropertyDescriptor(navigator, 'clipboard');
  let copied;
  Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: async value => { copied = value; } } });
  const card = () => document.querySelector('.a-node-card[data-agent-id="alpha"]');
  const endpoint = () => card()?.querySelector('.nm-endpoint');
  const row = family => endpoint()?.querySelector(`[data-ip-family=${family}]`);
  const address = (family = 'v4') => row(family)?.querySelector('[dir=ltr]')?.textContent;
  const update = async (labels,metrics,ready) => {
    testAPI.agents[0]={...original, labels, metrics:{...original.metrics,...metrics}, features:[...original.features,'public-ip-probe-v1']};
    document.dispatchEvent(new Event('visibilitychange'));
    await waitFor(ready,'native public address refresh did not converge');
  };
  let settings;
  const observations = async () => {
    await openNodeSettings('alpha');
    settings=await waitFor(()=>document.querySelector('dialog.ns-dialog[open] .ns-observations')?.closest('dialog'),'实时观测未加载');
    const text=settings.querySelector('.ns-observations').textContent;
    settings.querySelector('[aria-label=关闭]').click();await waitFor(()=>!settings.isConnected,'节点设置未关闭');settings=null;return text;
  };
  try {
    const stable=card(), hostname='node-'+'edge'.repeat(18)+'.example.invalid';
    await update({...original.labels,client_address:hostname},{public_ipv4:'198.35.26.96',public_ipv6:''},()=>endpoint()?.title.includes(hostname));
    assert.equal(card(),stable,'address refresh replaced the node card');
    assert.ok(card().scrollWidth<=card().clientWidth+1,'long manual hostname overflows card');
    assert.equal(address(),'198.35.26.96');assert.equal(endpoint().dataset.ipStack,'v4');
    assert.ok((await observations()).includes('Agent 本地直连探测'),'missing probe origin');
    row('v4').click();await waitFor(()=>copied==='198.35.26.96','native copy changed address');
    await update({...original.labels,client_address:'93.184.216.34',public_ip:'2001:4860:4860::8888'},{public_ipv4:'198.35.26.96',public_ipv6:''},()=>address()==='93.184.216.34'&&endpoint().dataset.ipStack==='dual');
    const manual=await observations();assert.ok(manual.includes('手动设置')&&manual.includes('节点公网 IP'));
    assert.equal(address('v6'),'2001:4860:4860::8888');
    row('v4').click(); await waitFor(()=>copied==='93.184.216.34','in-place copy retains stale address');
    assert.ok(row('v4').getAttribute('aria-label').includes('IPv4'));
    const stableAddress=row('v4');
    await update(original.labels,{public_ipv4:'::ffff:0101:0101',public_ipv6:''},()=>address()==='1.1.1.1');
    assert.equal(row('v4'),stableAddress,'address refresh replaced existing family row');
    await update(original.labels,{public_ipv4:'172.69.135.152',observed_public_ip:'93.184.216.34',public_ipv6:'',
      network_interfaces:[{name:'eth0', addresses:['198.35.26.96']}]},()=>endpoint()?.dataset.ipStack==='none');
    assert.ok(!endpoint().querySelector('button'), '不可把网卡或连接来源当成可复制的探测结果');
    assert.ok((await observations()).includes('控制面连接来源 · 93.184.216.34'));
    await update(original.labels,{public_ipv4:'104.22.17.83',observed_public_ip:'',public_ipv6:''},()=>endpoint()?.dataset.ipStack==='none');
    assert.ok(endpoint().textContent.includes('暂无公网 IP')&&!endpoint().querySelector('button'));
    await update(original.labels,{public_ipv4:'198.35.26.96',public_ipv6:'2001:4860:4860::8888'},()=>endpoint()?.dataset.ipStack==='dual');
    assert.equal(address('v6'),'2001:4860:4860::8888');
    assert.ok((await observations()).includes('Agent 探测（来源未知）'));
    await update(original.labels,{public_ipv4:'198.35.26.96',public_ipv6:'2001:4860:4860::8888',public_ipv6_source:'agent-config'},()=>address('v6')==='2001:4860:4860::8888');
    assert.ok((await observations()).includes('Agent 本地直连探测'));
    const longIPv6='2001:4860:1234:5678:9abc:def0:1111:2222';
    const focused=row('v6');
    focused.focus({preventScroll:true});
    await update(original.labels,{public_ipv4:'',observed_public_ip:'',public_ipv6:longIPv6},()=>endpoint()?.dataset.ipStack==='v6'&&address('v6')===longIPv6);
    assert.ok(!row('v4'),'单栈仍有不可用的地址行');
    assert.equal(row('v6'),focused,'公网地址状态变化替换了现有行');
    assert.equal(document.activeElement,focused,'公网地址状态变化丢失了地址行焦点');
    focused.click();await waitFor(()=>copied===longIPv6,'未完整复制 IPv6');
    assert.ok(document.documentElement.scrollWidth<=innerWidth+1&&card().scrollWidth<=card().clientWidth+1,'address content overflows');
    await update(original.labels,original.metrics,()=>row('v4'));
  } finally {
    settings?.close();
    testAPI.agents[0] = original;
    if (clipboard) Object.defineProperty(navigator, 'clipboard', clipboard); else delete navigator.clipboard;
  }
  const refresh = [...document.querySelectorAll('.a-top button')].find(button => button.textContent === '刷新');
  refresh.click();
  await waitFor(() => !refresh.disabled && address() === original.metrics.public_ipv4, 'address fixture did not restore');
}

async function testNetworkLayout(testAPI) {
  const original = structuredClone(testAPI.agents[0]);
  const row = () => document.querySelector('.nm-list tr[data-refresh-key=alpha]');
  const rates = () => ['.nm-rx','.nm-tx'].map(selector=>row().querySelector(selector));
  const stable = rates()[0];
  const widths = () => [...row().cells].map(cell => cell.getBoundingClientRect().width);
  await document.fonts.ready;
  await Promise.allSettled(document.getAnimations().filter(animation => animation.id.startsWith('analytics-')).map(animation => animation.finished));
  const initial = widths();
  row().querySelector('[aria-label=展开详情]').click();
  const details = () => document.querySelector('.a-node-detail-row');
  const fact = label => details().querySelectorAll('.nm-tile-flow b')[label==='累计接收'?0:1].textContent.slice(2);
  const focused = [...details().querySelectorAll('button')].find(control => control.checkVisibility() && !control.disabled);
  assert.ok(focused,'节点详情缺少可用操作');
  focused.focus();
  assert.equal(document.activeElement, focused, '节点详情操作未取得焦点');
  const refresh = () => document.dispatchEvent(new Event('visibilitychange'));
  for (const value of [0,999,1024,1024 ** 3,2 ** 64 - 1]) {
    Object.assign(testAPI.agents[0].metrics, {network_rx_bps:value,network_tx_bps:value,network_rx_bytes:value,network_tx_bytes:value});
    refresh();
    await waitFor(() => rates().every(cell => cell.textContent === (value/1048576).toFixed(2)), '收发速率未更新');
    assert.equal(rates()[0], stable, '数值更新替换网络统计');
    assert.equal(JSON.stringify(widths()), JSON.stringify(initial), '数值增长导致表格列跳动');
    assert.equal(document.activeElement, focused, '刷新丢失详情焦点');
  }
  testAPI.agents[0].metrics.network_rx_bytes = undefined;
  testAPI.agents[0].metrics.network_tx_bytes = 0;
  refresh();
  await waitFor(() => fact('累计接收') === '—', '缺失累计值被当作零');
  assert.equal(fact('累计发送'), '0 B', '真实零值被当作缺失');
  testAPI.agents[0].status = 'offline';
  refresh();
  await waitFor(() => row().querySelector('td[colspan="2"]')?.textContent === '暂无实时速率', '离线节点仍显示实时速率');
  assert.equal(row().querySelectorAll('.nm-track').length, 0, '离线行仍显示实时资源轨道');
  assert.equal(fact('累计发送'), '0 B', '离线清空已上报累计值');
  testAPI.agents[0].metrics.network_available = false;
  refresh();
  await waitFor(() => fact('累计发送') === '—', '不可用指标仍显示累计值');
  testAPI.agents[0] = original;
  refresh();
  await waitFor(() => fact('累计接收') !== '—', '收发测试未恢复数据');
  row().querySelector('[aria-label=收起详情]').click();
  await waitFor(() => !details(), '原行未收起详情');
}

async function testNodePageSizes(testAPI) {
  const original = testAPI.agents;
  const button = text => [...document.querySelectorAll('button')].find(control => control.textContent === text && control.checkVisibility());
  const picker = () => document.querySelector('.a-node-menu[open] [name=page_size], .a-main [name=page_size]');
  async function withPicker(check) {
    const compact = !document.querySelector('.a-main [name=page_size]')?.checkVisibility();
    if (compact) {
      button('更多操作').click();
      await waitFor(() => document.querySelector('.a-node-menu[open] [name=page_size]'), '手机更多操作缺少每页数量');
    }
    assert.ok(picker().checkVisibility(), 'node page size is not reachable');
    await check(picker());
    if (compact) {
      document.querySelector('.a-node-menu[open] [aria-label=关闭]').click();
      await waitFor(() => !document.querySelector('.a-node-menu[open]') && picker(), '每页数量未返回列表');
    }
  }
  const rows = () => [...document.querySelectorAll('.nm-list tbody tr')];
  const refresh = async count => {
    button('刷新').click();
    await waitFor(() => !button('刷新').disabled && rows().length === count, 'node page size did not settle');
  };
  await waitFor(() => !picker().disabled, 'node preference did not load');
  assert.equal([...picker().options].map(value => value.value).join(','), '30,50,100,200');
  for (const count of [0,1,29,30,31,61]) {
    testAPI.agents = Array.from({length:count}, (_,index) => ({...structuredClone(original[0]), id:`page-node-${index}`, name:`分页节点 ${index}`}));
    await refresh(Math.min(30,count));
    await withPicker(control => assert.equal(control.value,'30'));
    if (count > 30) {
      const first = rows().map(row => row.dataset.refreshKey);
      button('下一页').click();
      assert.equal(rows().length, Math.min(30,count-30));
      assert.ok(rows().every(row => !first.includes(row.dataset.refreshKey)), 'node pages repeat records');
      button('上一页').click();
    }
  }
  button('下一页').click(); button('下一页').click();
  assert.equal(rows().length, 1, 'node final page wrong');
  testAPI.agents = testAPI.agents.slice(0,29); await refresh(29);
  const choose = size => withPicker(async control => {
    control.value=String(size); control.dispatchEvent(new Event('change',{bubbles:true}));
    await waitFor(() => !picker().disabled, 'node preference save did not settle');
  });
  await choose(50); assert.equal(testAPI.pageSizes.nodes.page_size,50);
  testAPI.pageSizeFailure=true; await choose(100); assert.equal(picker().value,'50');
  testAPI.pageSizeFailure=false; testAPI.pageSizes.nodes.revision++;
  await choose(100); assert.equal(picker().value,'50','conflict overwrote newer preference');
  await choose(100); assert.equal(testAPI.pageSizes.nodes.page_size,100);
  testAPI.agents=original;
  await startNativeNodes();
  await waitFor(() => document.querySelector('.nm-list') && picker().value==='100', 'node preference did not survive reentry');
  await choose(30);
}

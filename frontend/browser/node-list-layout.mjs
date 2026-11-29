import { assert, waitFor } from './assertions.mjs';

export async function testNodeListLayout({ testAPI }) {
  const [online, offline] = testAPI.agents;
  Object.assign(online, { status: 'online', metrics: { ...online.metrics, public_ipv4: '93.184.216.34', public_ipv6: '2001:4860:4860::8888', cpu_available: true, cpu_percent: 42 } });
  Object.assign(offline, { status: 'offline', last_seen: '2025-01-01T00:00:00Z' });
  location.hash = '#node-settings';
  const session = await (await fetch('/api/v1/auth/session')).json();
  (await import('../analytics/app.js')).startAnalytics({ app: document.querySelector('#app'), session });
  const list = await waitFor(() => document.querySelector('.a-view-control button:last-child:not(:disabled)'), '列表切换未就绪');
  list.click();
  const rowFor = id => document.querySelector(`.nm-row[data-refresh-key="${CSS.escape(id)}"]`);
  const row = await waitFor(() => rowFor(online.id), '节点列表未显示');
  await document.fonts.ready;
  const compact = !row.querySelector('.nm-ip').checkVisibility();
  assert.ok(!row.textContent.includes('主实例'), '节点列表重复展示默认实例身份');
  if (matchMedia('(min-width:56.01rem)').matches) {
    assert.equal(row.querySelector('.nm-status').textContent, '在线', '在线状态列未对齐节点');
    assert.equal(rowFor(offline.id).querySelector('.nm-status').textContent, '离线', '离线节点未区分');
  }
  if (compact) {
    assert.equal(row.querySelector('.nm-ip').checkVisibility(), false, '手机列表默认显示了完整地址');
    assert.match(row.querySelector('.nm-phone-meta').textContent, /双栈/);
    assert.ok(row.querySelector('.nm-cpu b').checkVisibility(), '手机列表没有显示 CPU');
    row.querySelector('.a-node-expand').click();
    await waitFor(() => document.querySelector('.nm-overview'), '点行未展开地址');
  }
  const address = (compact ? document.querySelector('.nm-overview') : row).querySelector('.nm-endpoint-value');
  assert.ok(address.checkVisibility(), '地址区不可见');
  const gap = address.querySelector('button').getBoundingClientRect().left - address.querySelector('[dir]').getBoundingClientRect().right;
  assert.ok(gap >= 0 && address.contains(address.querySelector('button')) && address.lastElementChild.matches('.nm-copy'), '复制按钮应与完整地址共用点击区域');
  assert.equal(rowFor(offline.id).querySelectorAll('.nm-track').length, 0, '离线节点仍有空进度条');
  assert.match(rowFor(offline.id).textContent, /最近在线/);
  if (compact) {
    assert.ok(address.getBoundingClientRect().width >= 44 && address.getBoundingClientRect().height >= 24,'地址整行复制热区过窄');
    rowFor(online.id).querySelector('.a-node-expand').click();
    await waitFor(() => !document.querySelector('.nm-overview'), '手机详情未收起');
  }
  if (matchMedia('(min-width:56.01rem)').matches) {
    assert.equal(row.querySelector('.a-probe-flag').getBoundingClientRect().width, 22);
    assert.equal(getComputedStyle(row.querySelector('.nm-status .nm-state')).fontStyle, 'normal');
    assert.ok(row.querySelector('.nm-track').getBoundingClientRect().width <= row.querySelector('.nm-cpu').clientWidth);
    assert.ok([row.querySelector('.nm-id strong'),row.querySelector('.nm-cpu b')].every(el=>{ const style=getComputedStyle(el); return document.fonts.check(style.fontSize+' '+style.fontFamily); }));
  }
}

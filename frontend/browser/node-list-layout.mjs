import { assert, waitFor } from './assertions.mjs';

function checkTextBounds(value, nextControl, expected) {
  const bounds = value.getBoundingClientRect(), control = nextControl.getBoundingClientRect();
  const range = document.createRange();
  const text = document.createTreeWalker(value, NodeFilter.SHOW_TEXT);
  while (text.nextNode()) {
    range.selectNodeContents(text.currentNode);
    const lines = [...range.getClientRects()].filter(line => line.width > 0);
    assert.ok(lines.length, '地址片段未绘制');
    for (const line of lines) {
      assert.ok(line.left >= bounds.left - 1 && line.right <= bounds.right + 1 &&
        line.top >= bounds.top - 1 && line.bottom <= bounds.bottom + 1, '地址片段被裁切：' + expected);
      assert.ok(line.right <= control.left + 1, '地址与相邻按钮重叠：' + expected);
    }
  }
  assert.ok(bounds.left >= -1 && control.right <= innerWidth + 1, '地址或复制按钮超出视口');
}

function checkVisibleAddress(endpoint, expected) {
  const value = endpoint.querySelector('.nm-ip-value');
  const copy = endpoint.querySelector('.nm-copy');
  assert.equal(value.textContent, expected, '地址与数据源不一致');
  assert.ok(value.checkVisibility() && copy.checkVisibility(), '完整地址或复制按钮不可见');
  checkTextBounds(value, copy, expected);
  return copy;
}

export async function testNodeListLayout({ testAPI }) {
  const [online, offline] = testAPI.agents;
  const ipv4 = '93.184.216.34', ipv6 = '2001:4860:1234:5678:9abc:def0:1111:2222';
  Object.assign(online, { status: 'online', metrics: { ...online.metrics, public_ipv4: ipv4, public_ipv6: ipv6, cpu_available: true, cpu_percent: 42 } });
  Object.assign(offline, { status: 'offline', last_seen: '2025-01-01T00:00:00Z' });
  const singleStack = ['2400::1', '2001:4860:4860::8888', '2600:1234:5678:9abc:def0:1234:123.234.123.234'].map((value, index) => ({
    ...online, id: 'ipv6-' + index, name: 'IPv6 ' + index, metrics: { public_ipv6: value },
  }));
  testAPI.agents.push(...singleStack);
  location.hash = '#node-settings';
  const session = await (await fetch('/api/v1/auth/session')).json();
  (await import('../analytics/app.js')).startAnalytics({ app: document.querySelector('#app'), session });
  const list = await waitFor(() => document.querySelector('.a-view-control button:last-child:not(:disabled)'), '列表切换未就绪');
  await document.fonts.ready;
  for (const agent of singleStack) {
    const card = await waitFor(() => document.querySelector('article[data-agent-id="' + agent.id + '"] .nm-endpoint'), '节点卡片未就绪');
    checkVisibleAddress(card, agent.metrics.public_ipv6);
  }
  list.click();
  const rowFor = id => document.querySelector('.nm-row[data-refresh-key="' + CSS.escape(id) + '"]');
  const row = await waitFor(() => rowFor(online.id), '节点列表未显示');
  assert.ok(!row.textContent.includes('主实例'), '节点列表重复展示默认实例身份');
  assert.equal(rowFor(offline.id).querySelectorAll('.nm-track').length, 0, '离线节点仍有空进度条');
  assert.match(rowFor(offline.id).textContent, /最近在线/);
  const clipboard = Object.getOwnPropertyDescriptor(navigator, 'clipboard');
  let copied;
  Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: async value => { copied = value; } } });
  try {
    const endpoint = () => rowFor(online.id).querySelector('.nm-ip .nm-endpoint');
    for (const [family, expected] of [['v4',ipv4], ['v6',ipv6]]) {
      const selector = endpoint().querySelector('[data-family=' + family + ']');
      assert.ok(selector.checkVisibility(), '未展开节点行时无法切换协议族');
      assert.equal(selector.textContent, family === 'v4' ? 'IPv4' : 'IPv6');
      selector.click();
      checkVisibleAddress(endpoint(), expected).click();
      await waitFor(() => copied === expected, '复制结果与所选地址不一致');
    }
    for (const agent of singleStack) {
      const entry = rowFor(agent.id).querySelector('.nm-ip .nm-endpoint');
      assert.equal(entry.dataset.ipStack, 'v6');
      checkVisibleAddress(entry, agent.metrics.public_ipv6).click();
      await waitFor(() => copied === agent.metrics.public_ipv6, '单栈地址复制不完整');
    }
    if (rowFor(online.id).querySelector('.nm-phone-meta').checkVisibility()) {
      assert.match(rowFor(online.id).querySelector('.nm-phone-meta').textContent, /双栈/);
      assert.ok(rowFor(online.id).querySelector('.nm-cpu b').checkVisibility(), '手机列表没有显示 CPU');
      const control = endpoint().querySelector('.nm-copy').getBoundingClientRect();
      assert.ok(control.width >= 44 && control.height >= 44, '复制按钮触摸区域过小');
    }
    rowFor(online.id).querySelector('.a-node-expand').click();
    const detail = await waitFor(() => document.querySelector('.nm-overview'), '节点详情未展开');
    checkVisibleAddress(endpoint(), ipv6);
    assert.ok(![...detail.querySelectorAll('.nm-copy')].some(copy => copy.checkVisibility()), '展开详情重复展示行内复制按钮');
    const settingsButton = [...detail.querySelectorAll('button')].find(control => control.textContent === '节点设置' && control.checkVisibility());
    settingsButton.click();
    const settings = await waitFor(() => document.querySelector('.ns-dialog:modal'), '节点设置未打开');
    await Promise.all(settings.getAnimations().map(animation => animation.finished));
    const metadata = settings.querySelector('.a-dialog-head .a-muted'), close = settings.querySelector('[aria-label=关闭]');
    assert.ok(metadata.textContent.endsWith(ipv6), '设置标题缺少选中的完整 IPv6');
    checkTextBounds(metadata, close, ipv6);
    close.click();
    await waitFor(() => !settings.open, '节点设置未关闭');
    rowFor(online.id).querySelector('.a-node-expand').click();
    await waitFor(() => !document.querySelector('.nm-overview'), '节点详情未收起');
  } finally {
    if (clipboard) Object.defineProperty(navigator, 'clipboard', clipboard); else delete navigator.clipboard;
  }
  if (matchMedia('(min-width:56.01rem)').matches) {
    assert.equal(row.querySelector('.nm-status').textContent, '在线', '在线状态列未对齐节点');
    assert.equal(rowFor(offline.id).querySelector('.nm-status').textContent, '离线', '离线节点未区分');
    assert.equal(row.querySelector('.a-probe-flag').getBoundingClientRect().width, 22);
    assert.equal(getComputedStyle(row.querySelector('.nm-status .nm-state')).fontStyle, 'normal');
    assert.ok(row.querySelector('.nm-track').getBoundingClientRect().width <= row.querySelector('.nm-cpu').clientWidth);
    assert.ok([row.querySelector('.nm-id strong'),row.querySelector('.nm-cpu b')].every(el=>{ const style=getComputedStyle(el); return document.fonts.check(style.fontSize+' '+style.fontFamily); }));
  }
  assert.ok(document.documentElement.scrollWidth <= innerWidth + 1, '地址使页面横向溢出');
}

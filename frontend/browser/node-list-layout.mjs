import { assert, waitFor } from './assertions.mjs';

export async function testNodeListLayout({ testAPI }) {
  const [online, offline] = testAPI.agents;
  Object.assign(online, { status: 'online', metrics: { ...online.metrics, public_ipv4: '93.184.216.34', public_ipv6: '2606:4700:4700::1111', cpu_available: true, cpu_percent: 42 } });
  Object.assign(offline, { status: 'offline', last_seen: '2025-01-01T00:00:00Z' });
  location.hash = '#node-settings';
  const session = await (await fetch('/api/v1/auth/session')).json();
  (await import('../analytics/app.js')).startAnalytics({ app: document.querySelector('#app'), session });
  const list = await waitFor(() => document.querySelector('.a-view-control button:last-child:not(:disabled)'), '列表切换未就绪');
  list.click();
  const rowFor = id => document.querySelector(`.a-probe-identity[data-agent-id="${CSS.escape(id)}"]`)?.closest('tr');
  const row = await waitFor(() => rowFor(online.id), '节点列表未显示');
  await document.fonts.ready;
  const address = row.querySelector('.a-probe-address-value');
  const range = document.createRange();
  range.selectNodeContents(address.querySelector('[dir]'));
  const gap = address.querySelector('button').getBoundingClientRect().left - range.getBoundingClientRect().right;
  assert.ok(gap >= 0 && gap <= 9, '复制按钮未紧跟地址');
  assert.equal(rowFor(offline.id).querySelectorAll('.a-probe-track').length, 0, '离线节点仍有空进度条');
  assert.match(rowFor(offline.id).textContent, /最近在线/);
  if (matchMedia('(min-width:56.01rem)').matches) {
    assert.equal(row.querySelector('.a-probe-flag').getBoundingClientRect().width, 32);
    assert.equal(getComputedStyle(row.querySelector('.a-badge')).borderTopWidth, '0px');
    assert.ok(row.querySelector('.a-probe-track').getBoundingClientRect().width <= 56);
    assert.ok(document.fonts.check('600 15px "Analytics List Sans"') && document.fonts.check('12px "Analytics List Mono"'));
  }
}

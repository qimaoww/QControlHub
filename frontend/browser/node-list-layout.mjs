import { assert, waitFor } from './assertions.mjs';
import { markArchiveGaps, telemetryStore } from '../analytics/node-telemetry.js';
import { readCancellation } from '../modules/errors.js';

async function checkArchiveRecovery(archive) {
  const points = [0, 75000, 195000].map(time => ({time}));
  markArchiveGaps(points);
  assert.equal(points.map(p => p.group).join(), '0,0,1', '真实归档缺口必须保留');
  let complete, attempts = 0;
  const store = telemetryStore({can:()=>true, current:()=>true, api:async () => {
    attempts++;
    if (attempts === 2) throw readCancellation();
    return attempts === 1 ? archive.slice(0, 2) : archive;
  }}, () => complete());
  store.observe([{id:'node', status:'online'}]);
  const hydrate = () => new Promise(resolve => { complete = resolve; store.hydrate(['node']); });
  await hydrate();
  const previous = store.get('node');
  assert.equal(previous.length, 2);
  store.refresh();
  await hydrate();
  assert.equal(store.get('node'), previous, '受控取消清空了历史点');
  assert.notEqual(store.emptyLabel('node'), '历史指标读取失败');
  await hydrate();
  assert.equal(store.get('node').length, archive.length, '取消后未立即恢复历史读取');
}

const addressLine = (endpoint, family) => endpoint.querySelector(`[data-ip-family=${family}]`);
const label = family => family === 'v4' ? 'IPv4' : 'IPv6';
const box = element => element.getBoundingClientRect();

function checkUIFont(element) {
  const style = getComputedStyle(element);
  assert.match(style.fontFamily, /^"?Inter"?, "?Analytics Sans"?,/);
  assert.equal(style.fontVariantNumeric, 'tabular-nums');
}

function checkEndpoint(endpoint, expected) {
  const rows = Object.entries(expected);
  assert.equal(endpoint.dataset.ipStack, rows.length === 2 ? 'dual' : rows[0]?.[0] || 'none');
  assert.equal([...endpoint.querySelectorAll('[data-ip-family]')].map(row => row.dataset.ipFamily).join(), Object.keys(expected).join(),
    '公网地址协议未按存在顺序展示');
  assert.equal(endpoint.querySelectorAll('button').length, rows.length, '每个协议应只有一个可点击地址行');
  assert.equal(endpoint.querySelectorAll('.nm-copy, svg').length, 0, '地址区残留复制图标');
  if (!rows.length) assert.equal(endpoint.textContent, '暂无公网 IP');
  checkUnframed(endpoint);
  for (const [family, address] of rows) {
    const line = addressLine(endpoint, family);
    const name = line.querySelector('.nm-ip-label');
    const value = line.querySelector('.nm-ip-value');
    assert.equal(name.textContent, label(family));
    assert.equal(box(name).width, 34, '协议标签列宽不一致');
    assert.equal(value.textContent, address, '地址与数据源不一致');
    assert.equal(line.title || line.dataset.aMotionTitle, `${address} · 点击复制`, '提示须保留完整地址和复制操作');
    assert.ok(line instanceof HTMLButtonElement && line.checkVisibility() && line.getAttribute('aria-label').includes('点击复制'));
    const style = getComputedStyle(value);
    assert.equal(style.textOverflow, 'ellipsis', '长地址未设置省略号');
    assert.equal(style.whiteSpace, 'nowrap', '公网地址必须单行显示');
    assert.equal(style.fontSize, family === 'v4' ? '12.5px' : '12px');
    assert.equal(style.fontWeight, family === 'v4' ? '600' : '500');
    assert.ok(Math.abs(box(line).width - box(endpoint).width) <= 1 && box(value).right <= box(line).right + 1, '地址行未填满地址区或文字超出边界');
    checkUIFont(name);
    checkUIFont(value);
    checkUnframed(name);
    checkUnframed(line);
  }
  const v4 = addressLine(endpoint, 'v4'), v6 = addressLine(endpoint, 'v6');
  if (v4 && v6) assert.equal(box(v6).top - box(v4).bottom, 4, '双栈地址未上下排列');
  if (rows.length === 1) {
    const { top, bottom } = box(addressLine(endpoint, rows[0][0]));
    assert.ok(Math.abs(top - box(endpoint).top - (box(endpoint).bottom - bottom)) <= 1, '单栈地址未垂直居中');
  }
}

function checkUnframed(element) {
  const style = getComputedStyle(element);
  assert.equal(style.backgroundColor, 'rgba(0, 0, 0, 0)', '地址区残留背景块');
  assert.equal(style.borderInlineStartWidth, '0px', '地址区残留外框');
}

async function checkToastLayout(count) {
  const region = await waitFor(() => {
    const container = document.querySelector('.a-toast-region:popover-open');
    if (container?.children.length === count) return container;
  }, '提示数量不正确');
  await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  await waitFor(() => [...region.children].every(card => !card.getAnimations().length), '提示动效未结束');
  const compact = matchMedia('(max-width: 56rem)').matches;
  const phone = matchMedia('(max-width: 40rem)').matches;
  const inset = compact ? 12 : 16;
  const style = getComputedStyle(region);
  const bounds = box(region);
  assert.equal(style.position, 'fixed');
  assert.equal(style.alignItems, phone ? 'stretch' : 'flex-end');
  assert.equal(style.right, `${inset}px`);
  if (phone) {
    assert.equal(style.left, `${inset}px`);
    assert.equal(Math.round(bounds.width), innerWidth - 2 * inset);
  } else {
    assert.equal(bounds.width, Math.min(compact ? 340 : 360, innerWidth - 2 * inset));
  }
  assert.ok(bounds.left >= 0 && bounds.right <= innerWidth);
  assert.ok(bounds.top >= box(document.querySelector('.a-top')).bottom + inset, '提示盖住宿主顶栏');
  const toolbar = box(document.querySelector('.a-probe-toolbar'));
  assert.ok(bounds.top >= toolbar.bottom + inset, '提示盖住搜索工具栏');

  const hit = element => {
    const {left, top, width, height} = box(element);
    return document.elementFromPoint(left + width / 2, top + height / 2);
  };
  assert.ok(bounds.right >= box(document.documentElement).right - inset && bounds.right <= innerWidth - inset);
  for (const card of region.children) {
    const rect = box(card);
    assert.equal(rect.right, bounds.right, '提示未靠右对齐');
    if (phone) assert.equal(rect.left, bounds.left, '移动端提示未等距满宽');
    assert.ok(rect.left >= bounds.left && rect.bottom <= innerHeight, '提示越过容器或视口边界');
    const close = card.querySelector('.a-toast-close');
    assert.equal(hit(close)?.closest('button'), close, '关闭提示的按钮无法点击');
    if (card.classList.contains('ok')) {
      assert.ok(!hit(card.querySelector('.a-toast-message'))?.closest('.a-toast'), '成功提示拦住了下方操作');
    }
  }
  const cards = [...region.children].map(box);
  if (count === 2) {
    assert.equal(cards[1].right, cards[0].right, '多条提示右边缘未对齐');
    assert.equal(cards[1].top - cards[0].bottom, 8, '提示堆叠间距不正确');
  } else if (!phone) {
    assert.ok(cards[0].width < bounds.width, '短提示未随内容收缩');
  }
}

function checkCardAlignment(cards) {
  const parts = ['.nm-endpoint', '.nm-stage', 'qch-telemetry', '.nm-gauges', 'footer'];
  const offsets = card => parts.map(part => box(card.querySelector(part)).top - box(card).top);
  const first = offsets(cards[0]);
  const touchTargets = matchMedia('(max-width: 640px), (pointer: coarse)').matches;
  for (const card of cards) {
    const endpoint = card.querySelector('.nm-endpoint');
    assert.equal(box(endpoint).height, touchTargets ? 92 : 42, '地址区高度因协议状态而变化');
    for (const line of endpoint.querySelectorAll('button')) {
      assert.ok(box(line).height >= (touchTargets ? 44 : 19), '地址复制热区不足');
    }
    offsets(card).forEach((top, index) => {
      assert.ok(Math.abs(top - first[index]) <= 1, '卡片区域未对齐：' + parts[index]);
    });
    const stage = card.querySelector('.nm-stage');
    checkUnframed(stage);
    const style = getComputedStyle(stage);
    assert.equal(style.borderBlockStartWidth, '1px');
    assert.equal(style.borderBlockEndWidth, '1px');
    assert.equal(style.borderBlockStartColor, 'rgb(241, 245, 249)');
    card.querySelectorAll('.nm-id strong, .nm-readings b, .nm-gauges b').forEach(checkUIFont);
    const speed = getComputedStyle(card.querySelector('.nm-readings b'));
    assert.equal(speed.fontSize, '15px');
    assert.equal(speed.fontWeight, '600');
    if (touchTargets) {
      const grip = card.querySelector('header [data-node-drag]');
      const state = card.querySelector('header .nm-state');
      const header = card.querySelector('header');
      assert.equal(getComputedStyle(grip).position, 'static', '移动端拖拽手柄未归位标题流');
      assert.ok(box(grip).left >= box(state).right - 2, '移动端拖拽手柄悬停在名称与状态中间空白区');
      assert.ok(box(grip).right <= box(header).right + 1, '移动端拖拽手柄超出卡片标题栏右边缘');
    }
  }
}

function checkListColumns(rows) {
  const columns = ['.nm-identity','.nm-ip','.nm-status','.nm-cpu','.nm-mem','.nm-disk','.nm-rx','.nm-tx'];
  const list = rows[0].closest('.nm-list');
  const headings = columns.map(selector => box(list.querySelector('thead ' + selector)));
  const resourceWidths = headings.slice(3, 6).map(heading => heading.width);
  assert.ok(Math.max(...resourceWidths) - Math.min(...resourceWidths) <= 1, '资源列宽度不均衡');
  if (list.clientWidth > 1030) assert.ok(Math.min(...resourceWidths) >= 96, '资源列不足 96px');
  assert.equal(getComputedStyle(list.querySelector('thead .nm-status')).paddingInlineEnd, '20px');
  for (const row of rows) {
    const ip = row.querySelector('.nm-ip');
    const status = row.querySelector('.nm-status');
    const next = row.querySelector('.nm-cpu, .nm-lastseen');
    assert.ok(box(ip).width >= (list.clientWidth <= 800 ? 168 : 200) && box(ip).width <= 250, '公网 IP 列宽度不正确');
    assert.ok(box(status).width >= (list.clientWidth > 860 ? 92 : 78) && box(status).width <= 112, '状态列宽度不正确');
    assert.equal(getComputedStyle(ip).paddingInlineEnd, '16px');
    assert.equal(getComputedStyle(status).paddingInlineEnd, '20px');
    assert.ok(box(status).left - box(ip.querySelector('.nm-endpoint')).right >= 15, '公网 IP 地址区贴近状态列');
    assert.ok(box(next).left - box(status.firstElementChild).right >= 20, '状态徽标贴近 CPU 或最近在线文案');
    assert.ok(Math.abs(box(next).left - headings[3].left) <= 1, '最近在线与 CPU 列起点不一致');
    assert.equal(box(row).height, 54, '节点列表行高不一致');
    for (const value of row.querySelectorAll('.nm-meter b')) {
      const text = document.createRange();
      text.selectNodeContents(value);
      assert.equal(text.getClientRects().length, 1, '资源百分比被拆行');
      assert.ok(text.getBoundingClientRect().right <= box(value.closest('td')).right - 2, '资源百分比紧贴下一列或越界');
    }
    for (const [index, selector] of columns.entries()) {
      const cell = row.querySelector(selector);
      if (!cell) continue;
      const heading = headings[index];
      assert.ok(Math.abs(box(cell).left - heading.left) <= 1 && Math.abs(box(cell).width - heading.width) <= 1,
        '节点列宽随地址变动或与表头错位：' + selector);
    }
  }
}

export async function testNodeListLayout({ testAPI }) {
  const multi = location.hash === '#multi';
  const [online, ipv4Only, offline] = testAPI.agents;
  const ipv4 = '198.123.234.123', ipv6 = '2001:4860:1234:5678:9abc:def0:1111:2222';
  Object.assign(online, { metrics: { ...online.metrics, public_ipv4: ipv4, public_ipv6: ipv6, cpu_available: true, cpu_percent: 42, cpu_cores: 8 } });
  Object.assign(ipv4Only, { metrics: { public_ipv4: '9.9.9.9' } });
  Object.assign(offline, { status: 'offline', last_seen: '2025-01-01T00:00:00Z' });
  const archive = Array.from({length: 24}, (_, i) => ({
    sampled_at: new Date(Date.now() - (24-i)*60_000).toISOString(),
    cpu_cores: 4, cpu_percent: 25, memory_percent: 50,
    memory_used_bytes: 2 ** 30, memory_total_bytes: 2 ** 31,
    disk_used_bytes: 2 ** 31, disk_total_bytes: 2 ** 33,
    network_rx_bytes: 2 ** 30, network_tx_bytes: 2 ** 31,
    rx_rate_bps: 1048576 + 500000 * Math.sin(i), tx_rate_bps: 524288 + 400000 * Math.cos(i/2),
  }));
  archive[10].network_rate_available = false;
  await checkArchiveRecovery(archive);
  testAPI.metricSamples.set(online.id, archive);
  testAPI.metricSamples.set(offline.id, archive.map(({sampled_at,rx_rate_bps,tx_rate_bps}) => ({
    sampled_at: new Date(Date.parse(offline.last_seen) + Date.parse(sampled_at) - Date.now()).toISOString(),
    rx_rate_bps, tx_rate_bps, cpu_percent: 30, memory_percent: 20,
  })));
  const singleStack = ['2400::1', '2001:4860:4860::8888', '2600:1234:5678:9abc:def0:1234:123.234.123.234'].map((value, index) => ({
    ...online, id: 'ipv6-' + index, name: 'IPv6 ' + index, metrics: { public_ipv6: value },
  }));
  const longIPv6 = singleStack.at(-1).metrics.public_ipv6;
  const secondary = { ...online, id: 'second-dual', name: '第二个双栈节点', metrics: { ...online.metrics, cpu_percent: 100, public_ipv4: '1.1.1.1', public_ipv6: longIPv6 } };
  const dense = Array.from({length:16},(_,index)=>({...online,id:index<2 ? `ag_0${index+3}` : `dense-${String(index+1).padStart(2,'0')}`,
    name:index<2?'prod-tokyo-edge':index===2?'prod-tokyo-edge-very-long-unbroken-hostname-01':`dense-node-${index+1}`,
    region_code:'JP',metrics:{}, ...(index >= 11 ? { status:'offline', last_seen:'2025-01-01T00:00:00Z' } : {})}));
  testAPI.agents.push(...singleStack, secondary, ...dense);
  const states = [[online.id, { v4: ipv4, v6: ipv6 }], [ipv4Only.id, { v4: ipv4Only.metrics.public_ipv4 }], [offline.id, {}],
    ...singleStack.map(agent => [agent.id, { v6: agent.metrics.public_ipv6 }]),
    [secondary.id, { v4: secondary.metrics.public_ipv4, v6: longIPv6 }]];
  if (multi) {
    online.node_ips = ['192.0.2.10', '192.0.2.11', '2001:db8::10', '2001:db8::11'].map(address => ({ address, source: 'probe' }));
  }
  location.hash = '#node-settings';
  const session = await (await fetch('/api/v1/auth/session')).json();
  (await import('../analytics/app.js')).startAnalytics({ app: document.querySelector('#app'), session });
  const list = await waitFor(() => document.querySelector('.a-view-control button:last-child:not(:disabled)'), '列表切换未就绪');
  const cards = await waitFor(() => document.querySelector('.a-node-results .nm-grid'), '节点卡片未就绪');
  await document.fonts.ready;
  const checkCompactToolbar = () => {
    const status = document.querySelector('.a-node-phone-controls .a-phone-status');
    if (!status) return;
    const toolbar = document.querySelector('.a-node-phone-controls .a-probe-toolbar');
    const stats = [...status.querySelectorAll('.nm-stat')];
    assert.equal(stats.length, 3, '节点统计缺少分段');
    const bounds = box(status);
    for (const item of stats) {
      const rect = box(item);
      assert.ok(rect.left >= bounds.left && rect.right <= bounds.right && item.scrollWidth <= item.clientWidth + 1, '节点统计被裁切');
    }
    assert.ok(box(toolbar.querySelector('.a-view-control')).top >= bounds.bottom, '视图切换遮挡节点统计');
    const create = document.querySelector('.a-top .a-button.primary');
    if (create) assert.ok(box(create).bottom <= bounds.top, '添加节点遮挡节点统计');
  };
  checkCompactToolbar();
  const cardFor = id => cards.querySelector(`article[data-agent-id="${CSS.escape(id)}"]`);
  const cardEndpoint = id => cardFor(id).querySelector('.nm-endpoint');
  const pages = document.querySelector('.a-nodes-page > .a-pagination');
  assert.equal(cards.children.length, 24, '卡片未直接展示全部 24 个节点');
  assert.ok(pages.hidden && !pages.checkVisibility(), '卡片视图仍显示分页');
  if (multi) {
    const buttons = [...cardEndpoint(online.id).querySelectorAll('.nm-endpoint-value')];
    assert.equal(buttons.length, 2);
    assert.equal(cardEndpoint(online.id).querySelector('.nm-ip-more').textContent, '+2');
    assert.equal(new Set(buttons.map(button => button.dataset.refreshKey)).size, buttons.length);
    buttons.forEach((button, i) => assert.ok(button.textContent.includes(online.node_ips[i * 2].address)));
    const first = cardFor(online.id), second = cardFor(ipv4Only.id);
    if (box(first).top === box(second).top) {
      assert.ok(Math.abs(box(first.querySelector('.nm-stage')).top - box(second.querySelector('.nm-stage')).top) <= 1, '多出口卡片速率区未对齐');
    }
    return;
  }
  for (const [id, expected] of states) checkEndpoint(cardEndpoint(id), expected);
  checkCardAlignment(states.map(([id]) => cardFor(id)));
  if (new URLSearchParams(location.search).has('preview')) return;
  const regionCard = cardFor('ag_03');
  const flag = () => regionCard.querySelector('.nm-id .a-probe-flag');
  const secondFlag = cardFor('ag_04').querySelector('.nm-id .a-probe-flag');
  const sentinel = dense.at(-1), originalName = sentinel.name;
  const lazyPlot = cardFor(sentinel.id).querySelector('qch-telemetry');
  const now = Date.now, start = now(), create = document.createElement, built = [];
  try {
    document.createElement = function(tag, ...args) {
      const element = create.call(this, tag, ...args);
      if (tag === 'article') built.push(element);
      return element;
    };
    Date.now = () => start;
    flag().querySelector('img').dispatchEvent(new Event('error'));
    assert.equal(flag().textContent,'JP','旗帜失败未回退到地区码');
    Date.now = () => start + 1000;
    secondFlag.querySelector('img').dispatchEvent(new Event('error'));
    sentinel.name = 'updated-offscreen';
    document.dispatchEvent(new Event('visibilitychange'));
    await waitFor(() => cardFor(sentinel.id).textContent.includes(sentinel.name), '冷却期间正常节点刷新被阻塞');
    assert.ok(!built.some(el => ['ag_03','ag_04'].includes(el.dataset.agentId)), '冷却期间为重试旗帜重建了节点卡片');
    assert.equal(secondFlag.textContent, 'JP');
    assert.equal(cardFor(sentinel.id).querySelector('qch-telemetry'), lazyPlot);
    if (box(lazyPlot).top > innerHeight) assert.ok(!lazyPlot.shadowRoot.firstChild, '屏外重绘提前创建了图表');
    Date.now = () => start + 60_001;
    sentinel.name = originalName;
    document.dispatchEvent(new Event('visibilitychange'));
    await waitFor(() => [flag(), secondFlag].every(el => el.querySelector('img')?.naturalWidth > 0), '同一地区未在退避后恢复全部旗帜');
  } finally {
    Date.now = now;
    document.createElement = create;
    sentinel.name = originalName;
  }
  assert.equal(cardFor('ag_03'),regionCard,'恢复地区图片时替换了整个节点');
  const chart = cardFor(online.id).querySelector('qch-telemetry');
  const reading = key => cardFor(online.id).querySelector(`[data-reading=${key}]`).textContent;
  await waitFor(() => chart.points?.length === archive.length, '曲线必须直接使用归档，不能拼接实时快照');
  assert.equal(chart.points[10].rx, null, '未采到的速率被当作实际读数');
  assert.equal(chart.shadowRoot.querySelectorAll('path[stroke-linecap]').length, 4, '曲线跨越了未采样区间');
  assert.equal(reading('cores'), '8 核');
  chart.dispatchEvent(new KeyboardEvent('keydown', {key:'ArrowLeft'}));
  assert.equal(reading('cores'), '4 核', '回看混入当前核数');
  assert.equal(reading('total'), '3 GiB');
  assert.equal(reading('memory'), '1 / 2 GiB');
  assert.equal(reading('disk'), '25.0%');
  chart.dispatchEvent(new KeyboardEvent('keydown', {key:'Escape'}));
  assert.equal(reading('cores'), '8 核');
  assert.equal(reading('cpu'), '42.0%');
  lazyPlot.scrollIntoView({block:'center'});
  await waitFor(() => lazyPlot.shadowRoot.querySelector('svg path'), '屏外重绘后图表进入视口未渲染');
  const offlineCard = cardFor(offline.id);
  const saved = offlineCard.querySelector('qch-telemetry');
  offlineCard.scrollIntoView({block:'center'});
  await waitFor(() => saved.shadowRoot.querySelector('path[stroke-linecap]'), '离线后丢失已存曲线');
  assert.equal(offlineCard.querySelector('[data-reading=rx]').textContent, '—');
  saved.dispatchEvent(new KeyboardEvent('keydown', {key:'ArrowLeft'}));
  assert.equal(offlineCard.querySelector('[data-reading=cores]').textContent, '核数未记录');
  saved.dispatchEvent(new KeyboardEvent('keydown', {key:'Escape'}));
  cardFor(online.id).scrollIntoView({block:'start'});
  const longEndpoint = cardEndpoint(secondary.id);
  const longText = addressLine(longEndpoint, 'v6').querySelector('.nm-ip-value');
  longEndpoint.style.maxInlineSize = '180px';
  assert.ok(longText.scrollWidth > longText.clientWidth, '窄地址区的长 IPv6 用例未验证实际截断');
  longEndpoint.style.removeProperty('max-inline-size');
  const tracks = getComputedStyle(cards).gridTemplateColumns.split(' ');
  assert.equal(tracks.length, innerWidth >= 1760 ? 4 : innerWidth >= 1280 ? 3 : innerWidth >= 640 ? 2 : 1, '节点卡片列数不正确');
  assert.ok(document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1, '节点卡片横向溢出');

  const copyDescriptor = Object.getOwnPropertyDescriptor(navigator, 'clipboard');
  let copied;
  Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: async value => { copied = value; } } });
  async function checkCopy(control, value) {
    copied = undefined;
    control.click();
    await waitFor(() => copied === value, '复制结果与对应协议不一致');
  }
  function checkMask(endpoint) {
    const toggle = () => document.querySelector('.nm-ip-visibility');
    toggle().click();
    checkEndpoint(endpoint(), { v4: '198.123.*.*', v6: '2001:4860::****' });
    assert.ok(![ipv4, ipv6].some(address => endpoint().outerHTML.includes(address)), '隐藏 IP 后仍可从地址元素读取原值');
    toggle().click();
    checkEndpoint(endpoint(), { v4: ipv4, v6: ipv6 });
  }
  try {
    for (const [family, address] of Object.entries(states[0][1]))
      await checkCopy(addressLine(cardEndpoint(online.id), family).querySelector('.nm-ip-value'), address);
    await checkToastLayout(1);
    testAPI.failNodeOrder = true;
    try {
      cardFor(online.id).querySelector('[data-node-drag]').dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }));
      await checkToastLayout(2);
    } finally {
      testAPI.failNodeOrder = false;
      document.querySelectorAll('.a-toast-close').forEach(control => control.click());
    }
    checkMask(() => cardEndpoint(online.id));
    const moreAddress = '192.0.2.12';
    online.node_ips = [ipv4, moreAddress, ipv6].map(address => ({ address, source:'probe' }));
    document.dispatchEvent(new Event('visibilitychange'));
    const more = await waitFor(() => cardEndpoint(online.id).querySelector('.nm-ip-more'), '缺少额外出口入口');
    assert.equal(more.textContent, '+1');
    const popup = () => document.querySelector('.nm-ip-popover:popover-open');
    more.dispatchEvent(new PointerEvent('pointerenter', { pointerType:'mouse' }));
    const menu = await waitFor(popup, '悬停未展开地址清单');
    assert.equal(menu.querySelectorAll('button').length, 3);
    assert.ok(box(menu).left >= 0 && box(menu).right <= innerWidth && box(menu).bottom <= innerHeight);
    await checkCopy(menu.querySelectorAll('button')[1], moreAddress);
    menu.hidePopover();
    more.click();
    await waitFor(popup, '点击未展开地址清单');
    more.click();
    await waitFor(() => !popup(), '再次点击未收起地址清单');
    delete online.node_ips;
    document.dispatchEvent(new Event('visibilitychange'));
    await waitFor(() => !cardEndpoint(online.id).querySelector('.nm-ip-more'), '地址撤销后保留了展开入口');

    const duplicateCards=[...cards.querySelectorAll('.a-node-card')].filter(item=>item.querySelector('.nm-id strong')?.textContent==='prod-tokyo-edge');
    assert.equal(duplicateCards.length,2,'重名节点未同时展示');
    assert.notEqual(duplicateCards[0].querySelector('.a-probe-id')?.textContent,duplicateCards[1].querySelector('.a-probe-id')?.textContent,'重名节点身份未区分');
    list.click();
    const rowFor = id => document.querySelector('.nm-row[data-refresh-key="' + CSS.escape(id) + '"]');
    const row = await waitFor(() => rowFor(online.id), '节点列表未显示');
    await document.fonts.ready;
    checkCompactToolbar();
    if (innerWidth >= 1280) {
      for (const agent of dense.slice(0, 2)) {
        const identity = rowFor(agent.id).querySelector('.nm-identity');
        for (const item of identity.querySelectorAll('.a-probe-label strong, .a-probe-id')) {
          assert.ok(item.scrollWidth <= item.clientWidth + 1, `节点身份被裁切：${item.textContent}（${item.clientWidth}/${item.scrollWidth}px）`);
        }
      }
    }
    assert.ok(!row.textContent.includes('主实例'), '节点列表重复展示默认实例身份');
    assert.equal(rowFor(offline.id).querySelectorAll('.nm-track').length, 0, '离线节点仍有空进度条');
    assert.match(rowFor(offline.id).textContent, /最近在线/);
    const compact = matchMedia('(max-width:1024px)').matches;
    assert.equal(row.querySelector('.nm-ip').checkVisibility(), !compact, '折叠行地址列未沿用节点列表布局');
    if (compact) {
      assert.match(row.querySelector('.nm-phone-meta').textContent, /双栈/);
      assert.ok(row.querySelector('.nm-cpu b').checkVisibility(), '手机列表没有显示 CPU');
    }
    const detailsFor = id => document.getElementById('overview-' + id);
    const endpoint = id => compact ? detailsFor(id).querySelector('.nm-mobile-ip .nm-endpoint') : rowFor(id).querySelector('.nm-ip .nm-endpoint');
    for (const [id, expected] of states) {
      if (compact && !detailsFor(id)) {
        rowFor(id).querySelector('.a-node-expand').click();
        await waitFor(() => detailsFor(id), '节点详情未展开：' + id);
      }
      checkEndpoint(endpoint(id), expected);
      for (const [family, address] of Object.entries(expected)) {
        const line = addressLine(endpoint(id), family);
        if (compact) {
          assert.ok(box(line).width >= 44 && box(line).height >= 24, '移动端地址行点击区域过小');
        }
        await checkCopy(line, address);
        assert.equal(Boolean(detailsFor(id)), compact, '复制地址改变了列表展开状态');
      }
      if (id === online.id) checkMask(() => endpoint(id));
    }
    if (compact) {
      rowFor(secondary.id).querySelector('.a-node-expand').click();
      await waitFor(() => !detailsFor(secondary.id), '节点详情未收起');
    } else {
      checkListColumns(states.map(([id]) => rowFor(id)));
      const longAddress = addressLine(endpoint(online.id), 'v6').querySelector('.nm-ip-value');
      assert.ok(longAddress.scrollWidth > longAddress.clientWidth, '公网 IP 列未在实际布局中截断长 IPv6');
      assert.equal(row.querySelector('.nm-status').textContent, '在线', '在线状态列未对齐节点');
      assert.equal(rowFor(offline.id).querySelector('.nm-status').textContent, '离线', '离线节点未区分');
      assert.equal(box(row.querySelector('.a-probe-flag')).width, 22);
      assert.equal(getComputedStyle(row.querySelector('.nm-status .nm-state')).fontStyle, 'normal');
      assert.ok(box(row.querySelector('.nm-track')).width <= row.querySelector('.nm-cpu').clientWidth);
      row.querySelectorAll('.nm-id strong, .nm-cpu b, .nm-rx strong, .nm-tx strong').forEach(checkUIFont);
      for (const element of [row.querySelector('.nm-id strong'), row.querySelector('.nm-cpu b')]) {
        const style = getComputedStyle(element);
        const primaryFont = style.fontFamily.split(',')[0];
        assert.ok(document.fonts.check(`${style.fontWeight} ${style.fontSize} ${primaryFont}`, element.textContent), '节点列表主字体未加载');
      }
    }
    const scroller = row.closest('.a-table-scroll');
    assert.equal(scroller.querySelectorAll('.nm-row').length, 24, '节点列表未完整渲染 24 行');
    assert.ok(scroller.scrollWidth <= scroller.clientWidth + 1, '节点列表内出现横向滚动');
    assert.ok(document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1, '节点列表横向溢出');
    const phoneList = scroller.closest('.a-phone-node-list');
    if (!phoneList) {
      const style = getComputedStyle(scroller);
      assert.equal(style.maxHeight, 'none', '节点列表仍有高度上限');
      assert.ok(['visible', 'clip'].includes(style.overflowY), `节点列表仍有内部纵向滚动：${style.overflowY}`);
      assert.ok(scroller.scrollHeight <= scroller.clientHeight + 1, '节点列表未随内容展开');
      const thead = scroller.querySelector('thead');
      assert.equal(getComputedStyle(thead).position, 'sticky', '列表表头未吸顶');
      if (document.documentElement.scrollHeight > innerHeight) {
        window.scrollTo({top: box(thead).top + window.scrollY, behavior: 'instant'});
        await waitFor(() => window.scrollY > 0 && Math.abs(box(thead).top - box(document.querySelector('.a-top')).bottom) <= 1, '表头未贴合顶部栏');
        const {left, top, width, height} = box(thead);
        assert.equal(document.elementFromPoint(left + width / 2, top + height / 2)?.closest('thead'), thead, '滚动行盖住了表头');
        assert.equal(document.elementFromPoint(left + 2, top + 2)?.closest('thead'), thead, '滚动行从表头左上角穿出');
        assert.equal(document.elementFromPoint(left + width - 2, top + 2)?.closest('thead'), thead, '滚动行从表头右上角穿出');
        window.scrollTo({top: 0, behavior: 'instant'});
      }
      if (!compact) {
        const last = scroller.querySelector('.nm-row:last-child');
        assert.equal(getComputedStyle(last).borderBottomLeftRadius, '13px', '末行悬停背景未适配列表圆角');
        last.querySelector('.a-node-expand').click();
        const overview = scroller.querySelector('.a-node-detail-row:last-child .nm-overview');
        for (const corner of ['borderBottomLeftRadius', 'borderBottomRightRadius']) {
          assert.equal(getComputedStyle(overview)[corner], '13px', '末行展开面板未适配列表圆角');
        }
      }
    }
  } finally {
    if (copyDescriptor) Object.defineProperty(navigator, 'clipboard', copyDescriptor); else delete navigator.clipboard;
  }
}

import { startAnalytics } from '../analytics/app.js';
import { assert, assertNeutralError, waitFor } from './assertions.mjs';

export async function testLogSourceStates() {
  window.dispatchEvent(new Event('pagehide'));
  const nativeFetch = globalThis.fetch;
  const session = { role: 'admin', user_id: 'log-source-states', username: 'source-review' };
  let sources = [], records = [];
  let settings = { core_log_minimum_level: 'warning', core_log_retention_days: 7 };
  const source = (engine, patch = {}) => ({ agent_id: 'alpha', name: 'ALPHA', engine, instance_id: 'main', status: 'active', last_log_at: '2026-09-07T00:03:00Z', owner_id: 'self', username: '主实例', grant_revision: '1', ...patch });
  const row = (patch = {}) => ({ id: 1, agent_id: 'alpha', engine: 'ss-rust', instance_id: 'main', level: 'error', message: 'retained SS Rust connection error', logged_at: '2026-09-07T00:04:00Z', ...patch });
  const reply = value => new Response(JSON.stringify(value), { headers: { 'Content-Type': 'application/json' } });
  globalThis.fetch = (input, options) => {
    const path = new URL(input instanceof Request ? input.url : input, location.href).pathname;
    if (path === '/api/v1/auth/session') return Promise.resolve(reply(session));
    if (path === '/api/v1/settings') return Promise.resolve(reply(settings));
    if (path === '/api/v1/core-log-sources') return Promise.resolve(sources ? reply(sources) : Response.json({error:'来源不可用'}, {status:503}));
    if (path === '/api/v1/core-logs') return Promise.resolve(reply(records));
    return nativeFetch(input, options);
  };
  const button = (text, root = document) => [...root.querySelectorAll('button')].find(item => item.textContent === text);
  const main = () => document.querySelector('.a-main');
  const dialog = () => document.querySelector('dialog[data-log-sources][open]');
  const boot = async () => {
    window.dispatchEvent(new Event('pagehide'));
    document.querySelectorAll('dialog[open]').forEach(box => box.close());
    document.body.replaceChildren(Object.assign(document.createElement('div'), { id: 'log-source-state-test' }));
    history.replaceState(null, '', '#core-logs');
    startAnalytics({ app: document.querySelector('#log-source-state-test'), session });
    await waitFor(() => main()?.querySelector('[data-log-window=ready]') && document.querySelector('[data-log-source-status][data-tone]'), 'native source state page did not load');
    main().querySelector('.a-log-live[aria-checked=true]')?.click();
  };
  const refresh = async () => {
    const control = button('刷新', document.querySelector('.a-top'));
    control.click();
    await waitFor(() => !control.disabled && main().querySelector('[data-log-window=ready]'), 'source state refresh did not settle');
  };
  const open = () => { document.querySelector('[data-log-source-status]').click(); assert.ok(dialog(), 'collection state dialog missing'); };
  const close = () => dialog().close();
  const filter = async (name, value) => {
    const input = document.querySelector(`[data-log-filters] [name=${name}]`);
    input.value = value; input.dispatchEvent(new Event('change', { bubbles: true }));
    await waitFor(() => main().querySelector('[data-log-window=ready]'), 'scope change did not settle');
  };
  try {
    const privateToken = 'fixture-secret';
    sources = null;
    await boot();
    const failedSource = await waitFor(() => main().querySelector('[data-log-source-status][data-tone=bad]'), 'source failure missing');
    await Promise.allSettled(failedSource.getAnimations().map(animation => animation.finished));
    assertNeutralError(failedSource);
    sources = [source('ss-rust')];
    records = [row({message:'read failed token=' + privateToken})];
    await boot();
    const kpis = main().querySelectorAll('.nm-stat');
    assert.equal(kpis.length, 4); kpis[3].click();
    assert.equal(main().querySelector('[name=level]').value, 'error');
    assert.equal(kpis[3].getAttribute('aria-pressed'), 'true');
    const logRow = main().querySelector('[data-log-entry]');
    assert.equal(logRow.cells.length, 5);
    assert.ok(!logRow.querySelector('button'));
    logRow.click(); assert.ok(!document.querySelector('.a-log-detail-dialog[open]'));
    logRow.querySelector('pre').dispatchEvent(new MouseEvent('dblclick', {bubbles:true}));
    const details = document.querySelector('.a-log-detail-dialog[open]');
    assert.ok(details.querySelector('.a-dialog-head .a-probe-flag') && details.querySelector('.a-dialog-head .a-badge.bad'));
    assert.ok(details.querySelector('.a-log-full').textContent.includes('[redacted]') && !details.textContent.includes(privateToken));
    assert.equal(details.querySelector('.a-log-full').dataset.tone, 'bad');
    assertNeutralError(details.querySelector('.a-log-full'));
    await Promise.resolve();
    const detailFooterButtons = [...details.querySelectorAll('.a-dialog-footer button')];
    assert.equal(detailFooterButtons.length, 2, 'log detail footer must group copy and close buttons');
    assert.ok(!detailFooterButtons[1].classList.contains('primary'), 'passive log detail close button must not be primary');
    assert.ok(detailFooterButtons[1].getBoundingClientRect().left - detailFooterButtons[0].getBoundingClientRect().right <= 16, 'log detail copy and close buttons must stay grouped on the right');
    details.close(); kpis[0].click();
    sources = [source('ss-rust', {status:'offline', last_log_at:''})];
    await refresh(); open();
    const offline = dialog().querySelector('[data-log-source]');
    assert.ok(offline.textContent.includes('节点离线') && offline.querySelector('[data-column="最近日志"]').textContent !== '尚无日志', 'offline source lost its retained observation time');
    close(); sources = []; records = [];

    await boot(); open();
    assert.equal(dialog().querySelectorAll('[data-log-source]').length, 0, 'empty source totals leaked a duplicate zero'); close();
    sources = [source('xray')]; await boot();
    for (const days of [1, 3, 7, 14, 30]) {
      settings = { ...settings, core_log_retention_days: days }; await boot(); open();
      assert.ok(dialog().textContent.includes(`保存警告及以上 · 保留 ${days} 天`), 'actual retention policy not displayed');
      assert.equal((dialog().textContent.match(/保留 \d+ 天/g) || []).length, 1, 'retention policy repeated'); close();
    }
    for (const days of [null, 0, -1, 1.5, 'unknown']) {
      settings = { ...settings, core_log_retention_days: days }; await boot(); open();
      assert.ok(!/保留 (?:\d+|null|undefined|unknown|NaN) 天/.test(dialog().textContent), 'unknown retention was fabricated'); close();
    }
    session.role = 'user'; session.permissions = ['core-logs.read']; await boot(); open();
    assert.ok(dialog().textContent.includes('保存策略不可见') && !dialog().textContent.includes('保存警告及以上'), 'settings policy leaked after read permission was revoked'); close();
    session.role = 'admin'; await boot();
    for (const [status, title] of [['not-configured', '未配置'], ['waiting', '等待日志'], ['pending', '等待日志'], ['not-installed', '内核尚未安装'], ['offline', '节点离线'], ['unsupported', 'Agent 功能不足'], ['status-unavailable', '日志状态能力不可用'], ['failed', '日志采集失败']]) {
      sources = [source('ss-rust', { status, error: 'collector-failed' })]; await refresh();
      assert.ok(main().textContent.includes(title), `empty source ${status} has the wrong state`);
      records = [row()]; await refresh();
      assert.ok(main().textContent.includes(records[0].message), `source ${status} hid retained history`);
      open(); assert.ok(dialog().textContent.includes(status === 'failed' ? '读取失败' : title), `source ${status} missing from collection dialog`); close(); records = [];
    }
    for (const last_log_at of ['', 'not-a-date']) {
      sources = [source('ss-rust', { last_log_at })]; await refresh();
      assert.ok(main().textContent.includes('尚未收到日志') && !main().textContent.includes('采集正常'), 'undelivered source was called healthy');
      open(); assert.ok(dialog().textContent.includes('尚无日志') && !dialog().textContent.includes('Invalid Date'), 'missing source timestamp was fabricated'); close();
    }
    sources = [source('xray', { last_log_at: '', core_log_last_at: '2026-09-05T00:05:00Z', core_log_source: 'file' })]; await refresh(); open();
    assert.ok(dialog().textContent.includes('日志文件') && !dialog().textContent.includes('尚无日志'), 'legacy source transport or delivery time was lost'); close();
    sources = [source('xray'), source('sing-box', { status: 'failed', error: 'token=fixture-secret', instance_id: 'shared-alice', username: 'alice' }), source('ss-rust', { status: 'not-installed' })];
    records = [row({ engine: 'xray', message: 'xray healthy' })]; await refresh(); open();
    assert.ok(dialog().textContent.includes('alice') && dialog().textContent.includes('读取失败') && !dialog().textContent.includes('fixture-secret'), 'shared source failure lost ownership or redaction'); close();
    await filter('engine', 'xray'); open();
    assert.ok(!dialog().textContent.includes('读取失败') && !dialog().textContent.includes('内核尚未安装'), 'out-of-scope sibling contaminated selected engine'); close();
    await filter('engine', ''); await filter('instance_id', 'shared-alice'); open();
    assert.ok(dialog().textContent.includes('alice') && dialog().textContent.includes('读取失败') && !dialog().textContent.includes('采集正常'), 'shared instance received the main source state'); close();
    await filter('instance_id', '');
    for (const instance_id of ['main', 'shared-alice']) for (const status of ['waiting', 'pending', 'not-configured', 'active']) {
      sources = [source('xray', { status: 'not-installed' }), source('ss-rust', { status, last_log_at: '', instance_id, username: 'alice' })];
      records = [row({ instance_id })]; await refresh();
      assert.ok(main().textContent.includes('retained SS Rust connection error'), 'mixed sources lost retained instance history');
      await filter('engine', 'ss-rust'); open();
      assert.ok(!dialog().textContent.includes('内核尚未安装') && !dialog().textContent.includes('采集正常'), 'missing sibling or historical rows established false collection health'); close(); await filter('engine', '');
    }
    assert.ok(document.documentElement.scrollWidth <= innerWidth, 'source states overflow horizontally');
  } finally { window.dispatchEvent(new Event('pagehide')); globalThis.fetch = nativeFetch; }
}

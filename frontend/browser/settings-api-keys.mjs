import { startAnalytics } from '../analytics/app.js';
import { rowAction, assert, waitFor, delay, toast } from './assertions.mjs';

export async function testSettingsAPIKeysRuntime({ preview = false, dense = false } = {}) {
  const docsPreview = preview && location.hash === '#api?tab=docs';
  const nativeFetch = globalThis.fetch;
  const clipboard = Object.getOwnPropertyDescriptor(navigator, 'clipboard');
  const session = { user_id: 'key-owner', username: 'key-owner', role: 'admin', time_zone: 'Asia/Shanghai', csrf_token: 'key-fixture' };
  const scopePermissions = ['overview.read', 'agents.read', 'deployments.read', 'presets.read', 'configs.read', 'archives.read', 'tasks.read', 'settings.read', 'audit.read', 'metrics.read', 'host-metrics.read', 'host-logs.read', 'traffic.read', 'templates.read', 'certificates.read', 'preferences.read', 'agent-access.read', 'future.scope.read'];
  const key = { id: 'first', name: '只读排查', prefix: 'qch_preview', status: 'active', revision: 3,
    permissions: scopePermissions, ip_allowlist: ['192.0.2.10', '2001:db8:1234::/48'], disabled: false,
    created_at: '2026-11-05T08:10:30Z', expires_at: '2027-01-01T12:34:56.123Z', last_used_at: '2026-11-06T09:20:30Z' };
  let keys = [key, ...['expired', 'disabled', 'revoked'].map((status, i) => ({ ...key, id: status, name: `历史密钥 ${i}${status === 'expired' ? 'x'.repeat(100) : ''}`, permissions: status === 'expired' ? [] : scopePermissions, status, disabled: status === 'disabled', revoked_at: status === 'revoked' ? key.created_at : null, ip_allowlist: [], expires_at: null }))];
  if (dense) keys.push(...Array.from({length:16},(_,index)=>({...key,id:`dense-${String(index+1).padStart(2,'0')}`,
    name:index===0?'生产自动化密钥':'自动化密钥 '+String(index+1).padStart(2,'0'),
    prefix:`qch_live_${String(1000+index)}`,permissions:scopePermissions.slice(0,index%3?5:scopePermissions.length),
    ip_allowlist:index%2?[]:['192.0.2.10'],status:'active',revoked_at:null,expires_at:index%2?null:key.created_at})));
  let readError = 503, writeError = false, gate, release, copied, reads = 0, keepMounted = false;
  const uiPreferences = {values:{},revision:0};
  const writes = [];
  const response = (value, status = 200) => new Response(JSON.stringify(value), { status, headers: { 'Content-Type': 'application/json' } });
  globalThis.fetch = async (url, options = {}) => {
    const path = String(url).replace('/api/v1', ''), method = options.method || 'GET';
    if (path === '/auth/session') return response(session);
    if (path === '/preferences/ui') {
      if (method === 'PATCH') {
        const {revision,values} = JSON.parse(options.body);
        if (revision !== uiPreferences.revision) return response({error:'preference revision conflict'},409);
        for (const [page,fields] of Object.entries(values)) Object.assign(uiPreferences.values[page] ||= {},fields);
        uiPreferences.revision++;
      }
      return response(uiPreferences);
    }
    if (path === '/openapi.json') return response({openapi:'3.1.0', paths:{
      '/api/v1/api-key': {get:{summary:'查看当前密钥授权', 'x-authentication':'session_or_api_key', responses:{200:{description:'密钥信息', content:{'application/json':{example:{mode:'read_only', permissions:['agents.read']}}}}}}},
      '/api/v1/agents': {get:{summary:'列出节点', 'x-authentication':'session_or_api_key', responses:{200:{description:'节点列表'}}}},
      '/api/v1/templates': {get:{summary:'列出模板', 'x-authentication':'session_or_api_key', responses:{200:{description:'模板列表'}}}},
      '/api/v1/templates/{id}/apply': {post:{summary:'应用模板', 'x-effect':'write', 'x-authentication':'session_or_api_key',
        responses:{200:{description:'已应用'},404:{description:'模板不存在'}}}},
      '/api/v1/configs/{id}': {put:{summary:'更新配置', 'x-effect':'write', 'x-authentication':'session_or_api_key', responses:{200:{description:'已更新'}}}},
      '/api/v1/preferences/ui': {patch:{summary:'更新偏好', 'x-effect':'write', 'x-authentication':'session_or_api_key', responses:{200:{description:'已保存'}}}},
      '/api/v1/settings/api-keys/{id}': {delete:{summary:'撤销密钥', 'x-effect':'write', 'x-authentication':'session', responses:{200:{description:'已撤销'}}}},
    }});
    if (path === '/settings/check-update') {
      assert.equal(method, 'POST');
      assert.equal(new Headers(options.headers).get('X-QControlHub-CSRF'), session.csrf_token);
      return response({ update_available: true, latest_version: 'v-next', release_url: 'https://github.com/qimaoww/QControlHub/releases' });
    }
    if (!path.startsWith('/settings/api-keys')) return nativeFetch(url, options);
    if (method === 'GET') {
      reads++; if (gate) await gate;
      return readError ? response({ error: 'key list unavailable' }, readError) : response({ items: keys, read_permissions: scopePermissions });
    }
    assert.equal(new Headers(options.headers).get('X-QControlHub-CSRF'), session.csrf_token, 'API Key mutation lacks CSRF');
    const body = JSON.parse(options.body || '{}'); writes.push({ path, method, body });
    if (gate) await gate;
    if (writeError) return response({ error: 'key version conflict' }, 409);
    if (method === 'POST') {
      const created = { ...body, id: 'created', prefix: 'qch_created', status: 'active', revision: 1, created_at: key.created_at, disabled: false };
      keys.push(created); return response({ key: created, secret: 'synthetic-one-time-key' }, 201);
    }
    const item = keys.find(item => item.id === path.split('/').at(-1));
    assert.equal(body.revision ?? item.revision, item.revision, 'API Key mutation lost CAS');
    if (method === 'DELETE') Object.assign(item, { status: 'revoked', revoked_at: key.created_at });
    else Object.assign(item, body, { revision: item.revision + 1, status: body.disabled ? 'disabled' : 'active' });
    return response(item);
  };
  const button = (name, root = document) => [...root.querySelectorAll('button')].find(control => control.textContent.trim() === name) || (root.matches('tr') ? rowAction(root,name) : undefined);
  const section = () => document.querySelector('.a-main .a-api-keys');
  const row = id => {
    const name = keys.find(key => key.id === id)?.name;
    if (!name || !section()) return;
    const pagination = section().querySelector('.a-pagination');
    const controls = [...(pagination?.querySelectorAll('button') || [])];
    while (controls[0] && !controls[0].disabled) controls[0].click();
    let found = [...section().querySelectorAll('tbody tr')].find(item => item.cells[0].textContent.includes(name));
    while (!found && controls[1] && !controls[1].disabled) {
      controls[1].click();
      found = [...section().querySelectorAll('tbody tr')].find(item => item.cells[0].textContent.includes(name));
    }
    return found;
  };
  const dialog = () => [...document.querySelectorAll('dialog[open]')].at(-1);
  const form = () => dialog()?.querySelector('form');
  const input = (name, value) => { form().elements.namedItem(name).value = value; form().dispatchEvent(new Event('input', { bubbles: true })); };
  const settled = () => waitFor(() => !document.querySelector('#app[aria-busy=true]'), 'API Key mutation remained pending');
  async function mount(next = session) {
    window.dispatchEvent(new Event('pagehide'));
    document.querySelectorAll('dialog').forEach(box => box.close());
    document.querySelector('#app').replaceChildren(); history.replaceState(null, '', '#api');
    startAnalytics({ app: document.querySelector('#app'), session: next });
    await waitFor(() => next.permissions?.includes('settings.manage') || next.role === 'admin' ? section() : document.querySelector('.a-main'), 'API page structure missing');
  }
  try {
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: async value => { copied = value; } } });
    if (preview) {
      readError = 0;
      await mount();
      if (docsPreview) {
        button('接口规范').click();
        await waitFor(() => document.querySelector('.a-api-document .a-api-operations'), '接口规范预览未加载');
        keepMounted = true;
        return;
      }
      assert.equal(getComputedStyle(document.querySelector('.a-api-tabs')).flexDirection, 'row', 'API tabs are not a horizontal segmented control');
    assert.equal(getComputedStyle(document.querySelector('.a-api-tabs')).maskImage, 'none', 'compact API tabs must not be faded');
      await waitFor(() => document.querySelector('.a-rail .a-site-name')?.textContent === 'QControlHub', 'default rail brand did not render');
      await waitFor(() => section()?.querySelectorAll('tbody tr').length === 12, '20 API keys did not render');
      if (innerWidth <= 640) {
        const firstCard = row('first');
        assert.equal(getComputedStyle(firstCard).display, 'grid', 'mobile API keys are not compact cards');
        assert.equal(getComputedStyle(firstCard).gridTemplateColumns.split(' ').length, 2, 'mobile API key cards are not two columns');
        assert.ok(firstCard.getBoundingClientRect().height <= 300, 'mobile API key card is too tall');
        const visibleCards = [...section().querySelectorAll('tbody tr')].filter(item => {
          const bounds = item.getBoundingClientRect(); return bounds.height > 0 && bounds.bottom <= innerHeight;
        });
        assert.ok(visibleCards.length >= 2, 'mobile viewport shows fewer than two API key cards');
      }
      const pager = section().querySelector('.a-pagination');
      assert.ok(dense && pager?.textContent.includes('共 20 条'), '20 API keys are not paginated');
      pager.querySelectorAll('button')[1].click();
      await waitFor(() => row('dense-15'), 'second API key page did not render');
      pager.querySelectorAll('button')[0].click();
      await waitFor(() => row('first'), 'first API key page did not return');
      const actions = row('first').cells[6].querySelector('.a-actions');
      const editButton = [...actions.children].find(control => control.textContent === '编辑授权');
      const moreButton = actions.querySelector('.a-row-more');
      assert.ok(editButton && moreButton && Math.abs(editButton.getBoundingClientRect().top-moreButton.getBoundingClientRect().top)<=1,
        'API key actions wrap into multiple rows');
      assert.ok(document.documentElement.scrollWidth<=innerWidth+1, 'API key page overflows the viewport');
      for(const cell of row('first').cells) assert.ok(cell.scrollWidth<=cell.clientWidth+1,
        `API key content overflows ${cell.dataset.column}: ${cell.scrollWidth}/${cell.clientWidth}`);
      keepMounted = true;
      return;
    }
    await mount();
    assert.ok(toast('无法读取 API 密钥') && button('创建密钥').disabled, 'initial key failure has no scoped recovery');
    readError = 0; button('重新读取', section()).click(); await waitFor(() => row('first'), 'API Key retry failed'); await settled();
    assert.equal(document.querySelector('#panel-settings-form'), null, 'API page duplicated panel settings');
    assert.equal(document.querySelector('.a-top-title')?.textContent, 'API', 'API page title missing from the shell');
    const titleNode = document.querySelector('.a-top-title');
    assert.ok(titleNode.scrollWidth <= titleNode.clientWidth + 1, 'API topbar title must not truncate');
    const topActionControls = [...document.querySelectorAll('.a-top-inner > .a-actions a, .a-top-inner > .a-actions button')].filter(el => el.checkVisibility());
    assert.ok(topActionControls.length <= 2, `API topbar must have at most 2 action controls, got ${topActionControls.length}`);
    const skillLink = section().querySelector('.a-summary-toolbar a[href="/api/v1/management-skill"]');
    assert.ok(skillLink && skillLink.textContent === '下载管理 Skill', 'management skill download must live in the API keys toolbar');
    assert.equal(document.querySelector('.a-top-inner a[href="/api/v1/management-skill"]'), null, 'management skill download must not crowd the topbar');
    const compactHeader = matchMedia('(max-width: 768px)').matches;
    const tabSlot = compactHeader ? '.a-api-workspace > .a-api-tabs' : '.a-top-title-extras > .a-api-tabs';
    assert.ok(document.querySelector(tabSlot), 'API tabs are missing from their responsive toolbar');
    assert.equal(document.querySelectorAll('.a-api-tabs').length, 1, 'API tabs are duplicated');
    if (compactHeader) {
      const strip = section().querySelector('.a-summary-strip');
      assert.equal(getComputedStyle(strip).flexWrap, 'nowrap', 'API status counters wrap on mobile');
      assert.equal(getComputedStyle(strip).overflowX, 'auto', 'API status counters cannot scroll on mobile');
      assert.notEqual(getComputedStyle(strip).maskImage, 'none', 'API status counters lack edge fade on mobile');
      if (matchMedia('(max-width: 40rem), (pointer: coarse)').matches) {
        assert.equal(Math.round(strip.getBoundingClientRect().height), 44, 'API mobile summary strip height must be 44px');
      }
      const activeStat = strip.querySelector('button[aria-pressed=true]');
      if (activeStat) assert.ok(!getComputedStyle(activeStat).boxShadow.includes('inset'), 'API active summary item has inset bottom border');
    }
    assert.equal(getComputedStyle(document.querySelector('.a-api-tabs')).flexDirection, 'row', 'API tabs are not a horizontal segmented control');
    assert.equal(getComputedStyle(document.querySelector('.a-api-tabs')).maskImage, 'none', 'compact API tabs must not be faded');
    button('接口规范').click();
    const docs = await waitFor(() => document.querySelector('.a-api-document .a-api-operations'), '接口规范未加载');
    const split = docs.closest('.a-panel-split'), groups = split.querySelector('.a-panel-nav');
    assert.equal(split.querySelectorAll('.a-card').length, 0, 'API docs must flatten nested .a-card wrappers inside split pane');
    assert.equal(parseFloat(getComputedStyle(docs).borderTopWidth), 0, 'API docs table container must not draw an inner card border inside split pane');
    const getMethod = split.querySelector('.a-api-method.is-get');
    assert.ok(getMethod && getMethod.textContent === 'GET' && !getMethod.classList.contains('ok'), 'GET method must use unified method micro-badge without legacy dot');
    assert.equal(getComputedStyle(getMethod, '::before').content, 'none', 'HTTP method micro-badge must not render bare dot');
    const horizontal = document.querySelector('.a-main').clientWidth < 900;
    assert.equal(getComputedStyle(groups).flexDirection, horizontal ? 'row' : 'column');
    if (horizontal) {
      assert.notEqual(getComputedStyle(groups).maskImage, 'none', 'API docs horizontal nav lacks edge fade');
      const activeGroup = groups.querySelector('button[aria-pressed=true]');
      if (activeGroup) assert.ok(!getComputedStyle(activeGroup).boxShadow.includes('inset'), 'API docs active tab has inset bottom border');
    }
    if (!horizontal) assert.equal(Math.round(groups.getBoundingClientRect().width),196);
    button('配置', groups).click();
    assert.equal(button('配置', groups).getAttribute('aria-pressed'),'true');
    const filter = split.querySelector('input[name=api-filter]');
    filter.value = 'post'; filter.dispatchEvent(new Event('input', {bubbles:true}));
    assert.equal(split.querySelectorAll('[data-operation]').length,1);
    const postMethod = split.querySelector('.a-api-method.is-post');
    assert.ok(postMethod && postMethod.textContent === 'POST' && !postMethod.classList.contains('warn'), 'POST method must use unified method micro-badge');
    button('/api/v1/templates/{id}/apply',split).click();
    const expandedDetail = split.querySelector('.a-api-operation-detail:not([hidden])');
    assert.ok(expandedDetail.textContent.includes('模板不存在'));
    assert.equal(expandedDetail.previousElementSibling.cells[2].textContent, '会话 / API 密钥');
    assert.ok(!expandedDetail.textContent.includes('会话 / API 密钥') && expandedDetail.textContent.includes('写入 / 管理'), '展开区域重复认证方式或丢失操作影响');
    const detailDisclosure = expandedDetail.querySelector('details.a-disclosure');
    assert.ok(detailDisclosure && parseFloat(getComputedStyle(detailDisclosure).borderLeftWidth) === 0, 'expanded endpoint disclosures must be flattened without card side borders');
    assert.equal(document.querySelector('a[download="openapi.json"]').getAttribute('href'),'/api/v1/openapi.json');
    button('密钥').click();
    assert.ok(split.hidden && !groups.checkVisibility() && section().checkVisibility());
    assert.equal(document.querySelectorAll('.a-api-workspace .a-card-head h2').length, 0, 'API page repeated its heading in the key card');
    assert.equal(document.querySelectorAll('.a-api-keys .a-button.primary').length, 0, 'key table contains a filled primary action');
    assert.equal(document.querySelectorAll('.a-top-inner .a-button.primary').length, 1, 'API page must have one filled primary action');
    assert.equal([...row('first').cells].map(cell=>cell.dataset.column).join('|'), '名称|前缀|模式|状态|授权范围|最近使用|操作');
    assert.ok(row('first').cells[4].textContent.includes('18 项权限') && row('first').cells[4].textContent.includes('2 个来源') && row('first').cells[2].textContent.includes('只读'), 'API Key scope summary missing');
    assert.ok(!row('first').textContent.includes('2001:db8:1234::/48'), 'full scope still expands the key row');
    assert.equal(row('first').cells[0].textContent, key.name, 'key name contains separate metadata');
    assert.ok(row('expired').textContent.includes('已过期') && row('disabled').textContent.includes('已停用'), 'key statuses lost');
    for (const id of ['first', 'expired', 'disabled', 'revoked']) {
      const statusCell = row(id).cells[3], pill = statusCell.querySelector('.a-status-badge');
      assert.equal(statusCell.querySelectorAll('.a-badge').length, 1, 'key mode still duplicates status pills');
      const statusClass = { first: 'ok', expired: 'warn', revoked: 'bad' }[id];
      assert.ok(pill && (statusClass ? pill.classList.contains(statusClass) : !pill.matches('.ok,.warn,.bad')), `API key status ${id} lacks its semantic color`);
      assert.ok(pill.getBoundingClientRect().width < 70, 'key status pill stretches across its column');
      assert.equal(row(id).cells[2].querySelector('.a-badge').textContent, '只读', 'key mode missing');
      for (const cell of row(id).cells) assert.ok(cell.scrollWidth <= cell.clientWidth + 1,
        `key metadata overlaps adjacent columns: ${id} ${cell.dataset.column} ${cell.scrollWidth}/${cell.clientWidth}`);
    }
    assert.equal(row('revoked').cells[6].querySelector('button'), null, 'revoked key retains mutation controls');
    const firstMore = row('first').cells[6].querySelector('.a-row-more');
    assert.ok(firstMore && parseFloat(getComputedStyle(firstMore).borderTopWidth) >= 1 && getComputedStyle(firstMore).borderTopColor !== 'rgba(0, 0, 0, 0)', 'API list row more button must keep white background and gray border');
    const scopeButton = button('18 项权限', row('first')), tableScroll = scopeButton.closest('.a-table-scroll');
    tableScroll.scrollLeft = 110; scopeButton.focus();
    // A refresh already in flight must preserve the open scope and its trigger.
    gate = new Promise(resolve => { release = resolve; });
    const initialReads = reads; button('刷新').click(); await waitFor(() => reads > initialReads, 'scope refresh did not start');
    scopeButton.click(); await waitFor(() => dialog()?.textContent.includes('future.scope.read'), 'scope details missing permissions');
    assert.equal(dialog().querySelectorAll('.a-card').length, 0, 'scope dialog must not nest .a-card wrappers');
    for (const label of ['预设查看', '档案查看', '主机指标', '主机日志']) {
      assert.ok(dialog().textContent.includes(label), `scope dialog missing localized permission: ${label}`);
    }
    for (const raw of ['presets.read', 'archives.read', 'host-metrics.read', 'host-logs.read']) {
      assert.ok(!dialog().textContent.includes(raw), `scope dialog leaked unlocalized key: ${raw}`);
    }
    assert.equal(dialog().querySelectorAll('.a-api-perm-badges > .a-badge').length, 18, 'all scope permissions must render as unified micro-badges');
    assert.ok(dialog().textContent.includes('192.0.2.10') && dialog().textContent.includes('2001:db8:1234::/48'), 'scope details omit sources');
    assert.ok(dialog().textContent.includes('创建时间') && dialog().textContent.includes('到期时间'), 'scope details lost date information');
    const scopeDialog = dialog(), scopeScroll = tableScroll.scrollLeft;
    key.permissions = scopePermissions.slice(1);
    release(); gate = null; await waitFor(() => scopeButton.textContent === '17 项权限', 'scope refresh did not complete'); await settled();
    assert.equal(dialog(), scopeDialog, 'refresh replaced scope dialog');
    assert.equal(button('17 项权限', row('first')), scopeButton, 'refresh replaced scope trigger');
    assert.equal(dialog().querySelector('.a-dialog-section .a-api-perm-badges').children.length, 17, 'open scope retained stale permissions');
    assert.equal(tableScroll.scrollLeft, scopeScroll, 'refresh reset key table scroll');
    dialog().close(); await waitFor(() => !dialog(), 'scope details did not close');
    assert.equal(document.activeElement, scopeButton, 'scope close lost keyboard focus');
    assert.equal(writes.length, 0, 'reading scope mutated a key');
    key.permissions = scopePermissions; button('刷新').click(); await waitFor(() => button('18 项权限', row('first')), 'scope summary failed to refresh'); await settled();
    button('0 项权限', row('expired')).click(); await waitFor(() => dialog()?.textContent.includes('未授予业务权限'), 'empty scope not readable');
    assert.ok(dialog().scrollWidth <= dialog().clientWidth + 1, 'long key name overflows scope dialog');
    dialog().querySelector('[aria-label=关闭]').click(); await waitFor(() => !dialog(), 'empty scope did not close');
    button('18 项权限', row('revoked')).click(); await waitFor(() => dialog()?.textContent.includes('不限制'), 'revoked scope not readable');
    dialog().querySelector('[aria-label=关闭]').click(); await waitFor(() => !dialog(), 'revoked scope did not close');
    button('创建密钥').click(); await waitFor(() => form(), 'API Key create form missing');
    assert.equal(dialog().querySelectorAll('.a-card').length, 0, 'create API key dialog must not nest .a-card wrappers');
    const fieldCols = getComputedStyle(form().querySelector('.a-api-key-fields')).gridTemplateColumns.split(' ').length;
    assert.equal(fieldCols, matchMedia('(max-width: 40rem)').matches ? 1 : 2, 'create API key basic fields grid column count mismatch');
    for (const label of ['预设查看', '档案查看', '主机指标', '主机日志']) {
      assert.ok(form().textContent.includes(label), `create dialog missing localized permission: ${label}`);
    }
    input('expires_at', '2027-01-02T01:14');
    input('name', '新建密钥'); input('ip_allowlist', '192.0.2.11\n2001:db8::/32');
    form().elements.namedItem('permission:tasks.read').checked = false;
    form().elements.namedItem('permission:agents.read').checked = true;
    writeError = true; form().requestSubmit(); await waitFor(() => toast('数据已发生变化'), 'key save failure not visible'); await settled();
    assert.equal(form().elements.name.value, '新建密钥', 'key failure discarded draft');
    writeError = false; gate = new Promise(resolve => { release = resolve; });
    const before = writes.length; form().requestSubmit(); form().requestSubmit();
    await waitFor(() => writes.length === before + 1, 'key create request missing');
    assert.ok(form().querySelector('fieldset').disabled, 'pending key edit remains writable');
    dialog().querySelector('[aria-label=关闭]').click(); assert.ok(form(), 'pending key create closed');
    release(); gate = null; await waitFor(() => dialog()?.textContent.includes('密钥仅显示一次'), 'one-time key result missing'); await settled();
    assert.equal(writes.length, before + 1, 'duplicate key create request');
    assert.equal(writes.at(-1).body.expires_at, '2027-01-01T17:14:00.000Z', 'expiry was submitted in browser time instead of panel time');
    assert.equal(writes.at(-1).body.permissions.join(','), 'agents.read'); assert.equal(writes.at(-1).body.ip_allowlist.join(','), '192.0.2.11,2001:db8::/32');
    const secret = dialog().querySelector('pre'); button('复制密钥', dialog()).click(); await waitFor(() => copied, 'key copy failed'); await settled();
    assert.equal(copied, 'synthetic-one-time-key');
    dialog().querySelector('[aria-label=关闭]').click(); await waitFor(() => secret.textContent === '', 'closed key result retains secret');
    assert.ok(!document.body.textContent.includes(copied), 'key secret leaked into listing');
    button('编辑授权', row('first')).click(); await waitFor(() => form(), 'key edit missing');
    assert.equal(form().elements.expires_at.value, '2027-01-01T20:34', 'existing expiry did not open in panel time');
    input('name', '已更新排查密钥'); form().requestSubmit(); await waitFor(() => !dialog(), 'key edit did not finish'); await settled();
    assert.equal(writes.at(-1).body.expires_at, '2027-01-01T12:34:56.123Z', 'unchanged expiry lost seconds');
    assert.equal(writes.at(-1).body.revision, 3, 'key edit lost revision');
    assert.equal(writes.at(-1).body.ip_allowlist.join(','), '192.0.2.10,2001:db8:1234::/48', 'key edit lost allowlist');
    readError = 503; button('停用', row('first')).click(); await waitFor(() => toast('无法读取 API 密钥'), 'key readback failure missing'); await settled();
    assert.ok(row('first') && section().textContent.includes('已更新排查密钥'), 'transient read failure cleared valid keys');
    assert.equal(writes.at(-1).body.disabled, true); assert.equal(writes.at(-1).body.expires_at, key.expires_at);
    readError = 0; button('重新读取', section()).click(); await waitFor(() => button('启用', row('first')), 'key state retry did not refresh'); await settled();
    const count = writes.length; button('撤销', row('first')).click(); await waitFor(() => dialog(), 'key revoke confirmation missing');
    dialog().dispatchEvent(new Event('cancel', { cancelable: true })); dialog().close(); await delay(20);
    assert.equal(writes.length, count, 'canceling revoke mutated key');
    button('撤销', row('first')).click(); await waitFor(() => dialog(), 'key revoke did not reopen'); button('撤销 API 密钥', dialog()).click();
    await waitFor(() => !row('first').cells[6].querySelector('button'), 'revoked key actions remain'); await settled();
    assert.equal(writes.at(-1).method, 'DELETE');
    // A denied read clears protected cached metadata; transient errors retain it.
    readError = 503; button('停用', row('created')).click(); await waitFor(() => toast('无法读取 API 密钥'), 'key readback recovery missing'); await settled();
    readError = 403; gate = new Promise(resolve => { release = resolve; });
    const deniedReads = reads; button('重新读取', section()).click(); await waitFor(() => reads > deniedReads, 'denied key refresh did not start');
    button('18 项权限', row('first')).click(); await waitFor(() => dialog()?.textContent.includes('future.scope.read'), 'scope did not reopen');
    release(); gate = null;
    await waitFor(() => button('创建密钥').disabled && !dialog(), 'denied key read retained protected details'); await settled();
    assert.equal(section().querySelector('tbody'), null, 'denied key read retained metadata');
    readError = 0; const beforeUser = reads;
    await mount({ ...session, user_id: 'shared-user', role: 'user', permissions: ['settings.read'] });
    assert.equal(section(), null, 'ordinary/shared user received administrator keys'); assert.equal(reads, beforeUser, 'ordinary/shared user requested administrator keys');
    gate = new Promise(resolve => { release = resolve; }); const old = reads;
    const mounting = mount(); await waitFor(() => reads > old, 'old account key read did not start');
    await mount({ ...session, user_id: 'readonly', role: 'user', permissions: ['settings.read'] }); release(); gate = null; await mounting; await delay(30);
    assert.equal(section(), null, 'late administrator response entered readonly account');
    assert.ok(document.documentElement.scrollWidth <= innerWidth + 1, 'settings page overflows');
  } finally {
    release?.(); if (!keepMounted) window.dispatchEvent(new Event('pagehide')); document.querySelectorAll('dialog').forEach(box => box.close());
    globalThis.fetch = nativeFetch;
    if (clipboard) Object.defineProperty(navigator, 'clipboard', clipboard); else delete navigator.clipboard;
  }
}

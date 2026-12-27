import assert from 'node:assert/strict';
import { setTimeout as delay } from 'node:timers/promises';

// Gate real reads before dispatch, then release them to the isolated API. This
// checks the pending state without fixture data or a production timing delay.
export async function runStructureLoadingBrowser({ base, mode, fixture, createPage, login, call, evaluate, wait, screenshot, record }) {
  const page = await createPage();
  await login(page, 'analytics-admin');
  if (mode === 'desktop') await call('Emulation.setDeviceMetricsOverride', {width:1920, height:1080, deviceScaleFactor:1, mobile:false}, page);
  const source = `(() => {
    const fetch = window.fetch.bind(window);
    window.__held = [];
    let open = false;
    window.__releaseReads = (match = '') => { if (!match) open = true; window.__held.forEach(read => { if (read.path.includes(match)) read.release(); }); };
    window.fetch = (input, options = {}) => {
      const path = String(input), method = String(options.method || 'GET').toUpperCase();
      if (open || method !== 'GET' || !path.includes('/api/v1/') || path.includes('/auth/')) return fetch(input, options);
      return new Promise((resolve, reject) => {
        let done = false;
        const read = {path, release() {
          if (done) return; done = true;
          const failure = window.__failRead;
          if (failure && path.includes(failure.path)) resolve(new Response(JSON.stringify({error:'隔离环境读取失败'}), {status:failure.status, headers:{'Content-Type':'application/json'}}));
          else resolve(fetch(input, options));
        }};
        options.signal?.addEventListener('abort', () => { done = true; reject(options.signal.reason || new DOMException('Canceled', 'AbortError')); }, {once:true});
        window.__held.push(read);
      });
    };
  })()`;
  const script = await call('Page.addScriptToEvaluateOnNewDocument', { source }, page);
  const routes = [
    ['topology', '网络拓扑'], ['network-tools', '工具'], ['api', 'API'],
    ['dashboard', '仪表盘'], ['node-settings', '节点'], ['tasks', '任务'], ['my-quota', '共享与额度'],
    ['archive-config', '配置档案'], ['themes', '主题'], ['certificates', '证书'], ['ip-quality', 'IP 质量'],
    ['users', '用户管理'], ['notifications', '通知'], ['traffic', '流量'], ['settings', '面板设置'],
    ['substore-sync', '订阅同步'], ['live-config', '实时配置'], ['system-bbr', 'TCP 调优'],
    ['core-logs', '日志'], ['client-connections', '客户端连接'], ['client-access', '客户端接入'],
  ];
  const geometry = selectors => evaluate(page, `(${JSON.stringify(selectors)}).map(selector => {
    const el = document.querySelector(selector);
    if (!el) throw new Error('missing anchor ' + selector);
    const {left,top,right,bottom} = el.getBoundingClientRect();
    return {selector,left,top,right,bottom};
  })`);
  function stable(before, after) {
    before.forEach((box,index) => {
      for (const side of ['left','top','right','bottom'])
        assert.ok(Math.abs(box[side]-after[index][side]) <= 1, `${box.selector} ${side}: ${box[side]} -> ${after[index][side]}`);
    });
  }
  for (const [route, title] of routes) {
    await call('Page.navigate', { url: `${base}/?structure=${route}#${route}` }, page);
    await wait(page, `document.querySelector('.a-top h1')?.textContent === ${JSON.stringify(title)} && window.__held?.length > 0 && !!document.querySelector('.a-main .a-card,.a-main label,.a-main table,.a-main .a-topo-console')`);
    const structure = await evaluate(page, `(() => {
      const main = document.querySelector('.a-main');
      return { text: main.innerText, labels: main.querySelectorAll('label').length, headers: main.querySelectorAll('th').length,
        cards: main.querySelectorAll('.a-card,.a-topo-console').length, width: document.documentElement.scrollWidth, viewport: innerWidth };
    })()`);
    assert.ok(structure.labels || structure.headers || structure.cards, `${route}: real structure while reads are held`);
    assert.ok(structure.width <= structure.viewport + 1, `${route}: pending structure fits viewport`);
    assert.notEqual(structure.text.trim(), '正在加载…');
    await wait(page, `!!document.querySelector('.a-top[data-loading-visible]')`);
    assert.ok(await evaluate(page, `!document.querySelector('#app[aria-busy=true],main[aria-busy=true],main > [aria-busy=true],main > div > [aria-busy=true]') &&
      ![...document.querySelectorAll('.a-main .a-notice')].some(el=>el.checkVisibility() && /^正在读/.test(el.textContent)) &&
      !document.getAnimations().some(animation => animation.id.startsWith('analytics-page'))`), `${route}: no global lock, reading banner or page entrance`);
    const anchors = {
      'system-bbr':['.a-summary-toolbar', '.a-tcp-table thead', '.a-tcp-table tbody tr:first-child', '.a-tcp-table tbody tr:nth-child(2)'],
      'client-access':['.a-access-toolbar', '.a-access-categories', '.a-access-table tbody > tr:first-child'],
      users:['.a-main table thead'],
      settings:['#panel-settings-form .a-field:first-child', '#site-branding-form'],
    }[route] || [];
    const before = await geometry(anchors);
    const accessCells = ['check', 'node', 'name', 'port', 'actions'].map(key => `.a-access-table tbody > tr:first-child .a-access-col-${key}`);
    const coldCells = route === 'client-access' ? await geometry(accessCells) : null;
    const pager = '.a-tcp-table > .a-pagination';
    const pagerHeight = route === 'system-bbr' ? await evaluate(page, `document.querySelector('${pager}').getBoundingClientRect().height`) : null;
    if (route === 'system-bbr') {
      assert.ok(await evaluate(page, `(() => {
        const table = document.querySelector('.a-tcp-table [data-reading-table]');
        const rail = getComputedStyle(document.querySelector('.a-top'), '::after');
        return rail.height === '2px' && rail.animationName === 'none' && table.tableState.rows.length === 0 &&
          table.querySelectorAll('tbody .a-skeleton-row[aria-hidden=true]:not([data-refresh-key])').length === 5 &&
          getComputedStyle(table.querySelector('.a-skeleton')).visibility === 'visible';
      })()`), 'reduced motion retains a static rail and inert rows');
    }
    if (route === 'traffic') {
      await wait(page, `window.__held.some(read => read.path.endsWith('/traffic-endpoints'))`);
      await evaluate(page, `window.__releaseReads('/traffic-endpoints')`);
      await wait(page, `!!document.querySelector('.a-traffic-results:not([hidden]) [data-traffic-key]')`);
      assert.ok(await evaluate(page, `!!document.querySelector('.a-traffic-results[aria-busy=true] [data-traffic-key]')`),
        'partial traffic results remain busy until policy and node metadata arrive');
    }
    if (route === 'client-access') {
      await wait(page, `document.querySelector('.a-top .a-read-hint')?.textContent.includes('接入配置') || innerWidth < 768`);
      assert.equal(await evaluate(page, `document.querySelector('.a-top .a-read-hint').hidden`), mode === 'mobile');
      assert.equal(await evaluate(page, `document.querySelectorAll(
        '.a-access-table-card [data-read-placeholder][aria-hidden=true] .a-access-table tbody .a-skeleton-row'
      ).length`), 6, 'client access reserves six inert rows while reads are pending');
      assert.ok(await evaluate(page, `(() => {
        const placeholder = document.querySelector('.a-access-table-card [data-read-placeholder]');
        return placeholder.inert && !placeholder.querySelector('button,input,a,[tabindex],[data-access-key]') &&
          [...placeholder.querySelectorAll('tbody .a-skeleton')].every(el => el.checkVisibility({visibilityProperty:true}));
      })()`), 'all six rows must be visible but not interactive after the read threshold');
      if (mode === 'mobile') assert.ok(coldCells[1].bottom < coldCells[2].top && coldCells[2].bottom < coldCells[4].top,
        'mobile skeleton reserves node, inbound name and actions on three separate lines');
    }
    if (route === 'node-settings') assert.ok(await evaluate(page, `!document.querySelector('.nm-list th')`));
    if (['node-settings','live-config','settings','notifications','system-bbr','client-access','users'].includes(route)) await screenshot(page, `structure-${route}-pending`);
    // A cold page cannot submit blank server settings as loaded defaults.
    if (route === 'settings') assert.ok(await evaluate(page, `document.querySelector('.a-main button[type=submit]')?.disabled`));
    await evaluate(page, 'window.__releaseReads()');
    await wait(page, `!document.querySelector('[aria-busy=true]') && !document.querySelector('.a-main')?.innerText.includes('正在加载…')`);
    if (route === 'client-access') {
      assert.ok(await evaluate(page, `!document.querySelector('.a-access-table-card [data-read-placeholder]')`),
        'client access replaces the loading placeholder when data arrives');
      const cells = await geometry(accessCells);
      coldCells.forEach((cell, i) => {
        const side = i < 3 ? 'left' : 'right';
        assert.ok(Math.abs(cell[side] - cells[i][side]) <= 1, `${cell.selector} ${side}: ${cell[side]} -> ${cells[i][side]}`);
      });
    }
    stable(before, await geometry(anchors));
    if (pagerHeight !== null) {
      const height = await evaluate(page, `document.querySelector('${pager}').getBoundingClientRect().height`);
      assert.ok(Math.abs(height - pagerHeight) <= 1, `TCP pager height: ${pagerHeight} -> ${height}`);
    }
    assert.ok(await evaluate(page, `!document.querySelector('.a-top[data-loading-visible]') && ![...document.querySelectorAll('.a-main .a-skeleton-row')].some(row => row.checkVisibility())`), `${route}: no stale progress`);
    await screenshot(page, `structure-${route}-ready`);
    assert.ok(await evaluate(page, `![...document.querySelectorAll('.a-main [role=alert],.a-toast.error')].some(el => el.textContent.trim())`), `${route}: real reads finish without errors`);
    record(`${mode}: ${route}: cold structure visible with real reads pending; API data completed in place`);
  }
  for (const [aliases,title] of [
    [['summary','panel-host','traffic-usage','fleet','activity'],'仪表盘'],
    [['enrollment','settings-node'],'节点'],
    [['settings-api-keys'],'API'],
    [['settings-engines','settings-basic','settings-runtime','settings-data','settings-cnip','settings-certificates','settings-deployment','settings-unknown'],'面板设置'],
    [['settings-notify'],'通知'], [['preset-node','agents','agent-config','access-control','access-control-all'],'实时配置'],
    [['new-config','templates','archive'],'配置档案'], [['traffic-new','traffic-all'],'流量'],
  ]) for (const alias of aliases) {
    await evaluate(page, `location.hash=${JSON.stringify('#'+alias)}`);
    await wait(page, `document.querySelector('.a-top h1')?.textContent===${JSON.stringify(title)} && !!document.querySelector('.a-main .a-card,.a-nodes-page [data-agent-id]') && !document.querySelector('[aria-busy=true]')`);
    assert.ok(await evaluate(page, `![...document.querySelectorAll('.a-main [role=alert],.a-toast.error')].some(el=>el.textContent.trim())`), `${alias}: legacy entry completes`);
  }
  await evaluate(page, `location.hash='#tasks'`);
  await wait(page, `document.querySelector('.a-top h1')?.textContent==='任务' && !document.querySelector('[aria-busy=true]')`);
  await evaluate(page, `location.hash='#themes'`);
  await wait(page, `document.querySelector('.a-top h1')?.textContent==='主题' && !document.querySelector('[aria-busy=true]')`);
  await evaluate(page, 'history.back()');
  await wait(page, `document.querySelector('.a-top h1')?.textContent==='任务' && !!document.querySelector('.a-main th')`);
  await evaluate(page, 'history.forward()');
  await wait(page, `document.querySelector('.a-top h1')?.textContent==='主题' && !!document.querySelector('.a-main .a-preview')`);
  record(`${mode}: legacy aliases, settings fallback, backward and forward navigation complete with their real page structure`);
  await call('Page.navigate', {url:`${base}/?structure=independent#node-settings`}, page);
  await wait(page, `window.__held?.some(read=>read.path.endsWith('/agents?view=monitor')) && !!document.querySelector('.a-main input[name=search]')`);
  await evaluate(page, `window.__releaseReads('/agents')`);
  await wait(page, `!!document.querySelector('.a-main [data-agent-id]')`);
  assert.ok(await evaluate(page, `!!document.querySelector('[aria-busy=true]')`), 'node data fills while independent preferences/settings still wait');
  await evaluate(page, `location.hash='#themes'`);
  await wait(page, `document.querySelector('.a-top h1')?.textContent==='主题' && !!document.querySelector('.a-main .a-preview')`);
  await evaluate(page, 'window.__releaseReads()');
  await wait(page, `!document.querySelector('[aria-busy=true]')`);
  assert.equal(await evaluate(page, `document.querySelectorAll('.a-main [data-agent-id]').length`), 0, 'late node results cannot populate another route');
  record(`${mode}: independent data beats held preferences/settings; navigation remains available and stale reads cannot repaint the next route`);
  await call('Page.navigate', {url:`${base}/?structure=initial-failure#node-settings`}, page);
  await wait(page, `window.__held?.some(read=>read.path.endsWith('/agents?view=monitor')) && !!document.querySelector('.a-main [data-read-placeholder]')`);
  await evaluate(page, `window.__failRead={path:'/agents',status:503};window.__releaseReads()`);
  await wait(page, `!!document.querySelector('.a-toast.error')?.textContent && !document.querySelector('.a-main .a-notice')`);
  assert.ok(await evaluate(page, `!document.querySelector('.a-toast.error').innerText.includes('保留上次数据') && !document.querySelector('.a-main').innerText.includes('暂无节点')`), 'failed initial read cannot claim retained or empty business data');
  await screenshot(page, 'structure-initial-failure');
  await evaluate(page, `window.__failRead=null;[...document.querySelectorAll('.a-main button')].find(button=>button.textContent==='重新读取').click()`);
  await wait(page, `!!document.querySelector('.a-main [data-agent-id]') && !document.querySelector('[aria-busy=true]')`);
  record(`${mode}: initial read failure stays distinct from a successful empty list and failed refresh; retry recovers`);
  await call('Page.navigate', {url:`${base}/?structure=certificates-503#certificates`}, page);
  await wait(page, `window.__held?.some(read=>read.path.endsWith('/certificates'))`);
  await evaluate(page, `window.__failRead={path:'/certificates',status:503};window.__releaseReads()`);
  await wait(page, `!!document.querySelector('.a-certificate-page .a-card .a-read-error:not([hidden]) button')`);
  assert.ok(await evaluate(page, `(() => {
    const retry = document.querySelector('.a-certificate-page .a-read-error:not([hidden]) button');
    const card = retry.closest('.a-card');
    const rect = retry.getBoundingClientRect(), frame = card.getBoundingClientRect();
    return card.querySelector('[data-read-failed] .a-empty').checkVisibility() && Math.abs(rect.left + rect.right - frame.left - frame.right) < 2;
  })()`), 'first certificate failure and retry must share a centered card');
  await evaluate(page, `window.__failRead=null; document.querySelector('.a-read-error:not([hidden]) button').click()`);
  await wait(page, `!document.querySelector('[data-read-failed],.a-read-error:not([hidden]),[aria-busy=true]')`);
  await call('Page.navigate', {url:`${base}/?structure=users-503#users`}, page);
  await wait(page, `window.__held?.some(read=>read.path.endsWith('/users')) && !!document.querySelector('.a-main [data-loading-visible] .a-skeleton-row')`);
  await evaluate(page, `window.__failRead={path:'/users',status:503};window.__releaseReads()`);
  await wait(page, `!!document.querySelector('.a-read-error:not([hidden]) button') && !!document.querySelector('.a-toast.error')`);
  assert.ok(await evaluate(page, `!!document.querySelector('.a-main thead') && document.querySelector('.a-main').innerText.includes('尚未读取到数据') &&
    !document.querySelector('.a-main [data-reading-table],.a-skeleton-row') && !document.querySelector('.a-toast.error').innerText.includes('保留上次数据')`));
  await screenshot(page, 'structure-users-initial-failure');
  await evaluate(page, `window.__failRead=null; document.querySelector('.a-read-error:not([hidden]) button').click()`);
  await wait(page, `!!document.querySelector('.a-main tr[data-refresh-key]') && !document.querySelector('[aria-busy=true]')`);
  // Time a real user refresh with motion explicitly disabled, independently of
  // the reduced-motion media query used for cold navigation above.
  await call('Emulation.setEmulatedMedia', {features:[{name:'prefers-reduced-motion',value:'no-preference'}]}, page);
  await evaluate(page, `(async () => (await import('/assets/modules/theme-lifecycle.js')).currentTheme().setEnabled(false))()`);
  await evaluate(page, source);
  await evaluate(page, `(() => {
    window.__oldRow = document.querySelector('tr[data-refresh-key]');
    const top = document.querySelector('.a-top');
    const started = performance.now();
    const observer = new MutationObserver(() => {
      if (!top.hasAttribute('data-loading-visible')) return;
      window.__railAt = performance.now()-started;
      observer.disconnect();
    });
    observer.observe(top, {attributes:true, attributeFilter:['data-loading-visible']});
    document.querySelector('.a-page-refresh').click();
  })()`);
  await wait(page, 'window.__railAt > 0');
  assert.ok(await evaluate(page, `window.__railAt >= 150 && document.documentElement.dataset.themeMotion==='off' &&
    getComputedStyle(document.querySelector('.a-top'),'::after').animationName==='none' && !document.querySelector('.a-skeleton-row')`), 'no early rail or refresh skeleton');
  await evaluate(page, `window.__failRead={path:'/users',status:503};window.__releaseReads()`);
  await wait(page, `document.querySelector('.a-toast.error').innerText.includes('保留上次数据')`);
  assert.ok(await evaluate(page, `window.__oldRow.isConnected && !document.querySelector('[data-reading-table],.a-skeleton-row,.a-top[data-loading-visible]')`));
  await screenshot(page, 'structure-users-retained-failure');
  await call('Emulation.setEmulatedMedia', {features:[{name:'prefers-reduced-motion',value:'reduce'}]}, page);
  // Warm the modules, then sample a cached navigation before the first paint.
  await evaluate(page, `location.hash='#themes'`);
  await wait(page, `!!document.querySelector('.a-main .a-preview') && !document.querySelector('[aria-busy=true]')`);
  await evaluate(page, source);
  await evaluate(page, `(() => {
    const main = document.querySelector('.a-main');
    const top = document.querySelector('.a-top');
    const start = performance.now();
    const observer = new MutationObserver(records => {
      const first = main.querySelector('.a-skeleton-row i');
      const elapsed = performance.now() - start;
      if (first) window.__firstSample ??= [elapsed, getComputedStyle(first).visibility, top.hasAttribute('data-loading-visible')];
      if (records.some(record => [...record.addedNodes].some(el => el.textContent.includes('正在加载…')))) window.__earlyPaint = true;
      if (!first) return;
      if (top.hasAttribute('data-loading-visible') || getComputedStyle(first).visibility === 'visible') {
        window.__visibleAt ??= elapsed;
        if (elapsed < 150) window.__earlyPaint = true;
      } else if (elapsed < 150) {
        window.__quietStructure = !!main.querySelector('[aria-busy=true]') && !main.querySelector('.a-preview') &&
          !document.getAnimations().some(a => a.id.startsWith('analytics-page')) && getComputedStyle(main.firstElementChild).opacity === '1';
      }
      if (window.__visibleAt && getComputedStyle(first).visibility === 'visible') observer.disconnect();
    });
    observer.observe(main, {childList:true, subtree:true, attributes:true});
    observer.observe(top, {attributes:true});
    location.hash='#users';
  })()`);
  await wait(page, `window.__visibleAt && !!document.querySelector('.a-main [data-loading-visible] .a-skeleton-row')`);
  const entry = await evaluate(page, `({quiet:window.__quietStructure, early:window.__earlyPaint, visibleAt:window.__visibleAt, first:window.__firstSample})`);
  assert.ok(entry.quiet && !entry.early && entry.visibleAt >= 150, `cached route should be opaque with no busy paint before 150ms: ${JSON.stringify(entry)}`);
  await evaluate(page, `window.__releaseReads()`);
  await wait(page, `!document.querySelector('[aria-busy=true]')`);
  // Simulate a timer waking early and a view attached after its 150 ms deadline.
  // Use the real shell with a detached region, never a page-wide busy flag.
  const late = await evaluate(page, `(async () => {
    const {beginRead, refreshReadHeader} = await import('/assets/analytics/loading.js');
    const header = document.querySelector('.a-top');
    const region = document.createElement('div');
    const controller = new AbortController();
    const nativeTimer = window.setTimeout;
    const start = performance.now();
    try {
      window.setTimeout = (callback, delay, ...args) => nativeTimer(callback, Math.max(0, delay - 8), ...args);
      beginRead({readHeader:header, signal:controller.signal, entry:{start}}, '延迟分区', region);
      window.setTimeout = nativeTimer;
      const elapsed = await new Promise(resolve => {
        const observer = new MutationObserver(() => {
          observer.disconnect();
          resolve(performance.now() - start);
        });
        observer.observe(region, {attributes:true, attributeFilter:['data-loading-visible']});
      });
      const detached = !header.hasAttribute('data-loading-visible');
      document.querySelector('.a-main').append(region);
      refreshReadHeader(header);
      const active = header.hasAttribute('data-loading-visible');
      controller.abort();
      return {elapsed, detached, active, cleared:!header.hasAttribute('data-loading-visible') && !region.hasAttribute('aria-busy')};
    } finally {
      window.setTimeout = nativeTimer;
      controller.abort();
      region.remove();
    }
  })()`);
  assert.ok(late.elapsed >= 150 && late.detached && late.active && late.cleared, `late mount: ${JSON.stringify(late)}`);
  await call('Page.removeScriptToEvaluateOnNewDocument', { identifier: script.identifier }, page);
  const navigate = async route => {
    await call('Page.navigate', {url:`${base}/?dialog=${encodeURIComponent(route)}#${route}`}, page);
    await wait(page, `!!document.querySelector('.a-main .a-card,.a-nodes-page [data-agent-id]') && !document.querySelector('[aria-busy=true]')`);
  };
  const control = (label, scope = '.a-main') => `[...document.querySelectorAll(${JSON.stringify(scope + ' button')})].find(button => button.textContent === ${JSON.stringify(label)} && button.checkVisibility())`;
  for (const [route, trigger, title] of [
    ['certificates', '账号与认证授权', '证书账号与认证授权'],
    ['users', '共享资源', '共享资源'],
    ['live-config?view=objects', '添加入站', '新增入站'],
    ['live-config?engine=xray&view=objects', '编辑源码', '编辑配置源码'],
  ]) {
    await navigate(route);
    if (route === 'certificates') {
      await evaluate(page, `document.querySelector('[data-panel-tab="accounts"]').click()`);
    }
    if (trigger === '编辑源码') {
      const tab = control('源码', '.a-live-view');
      await wait(page, `!!(${tab})`);
      await evaluate(page, `(${tab}).click()`);
    }
    const button = control(trigger);
    await wait(page, `!!(${button})`);
    await evaluate(page, source);
    await evaluate(page, `(${button}).click()`);
    await wait(page, `!!document.querySelector('dialog[open] [aria-label=关闭]')`);
    if (trigger === '编辑源码') {
      assert.ok(await evaluate(page, `!!document.querySelector('dialog[open] textarea[name=content]')?.value`), 'source editor restores the loaded configuration');
    } else {
      await wait(page, 'window.__held.length > 0');
    }
    assert.ok(await evaluate(page, `!!document.querySelector('dialog[open] label,dialog[open] th')`), `${title}: fields or headers precede reads`);
    const dialogAnchors = trigger === '编辑源码' ? ['dialog[open] .a-dialog-head','dialog[open] textarea','dialog[open] .a-dialog-footer'] : [];
    const initialBox = await geometry(dialogAnchors);
    await screenshot(page, `structure-dialog-${trigger}-pending`);
    await evaluate(page, 'window.__releaseReads()');
    await wait(page, `!document.querySelector('dialog[open] [aria-busy=true]')`);
    stable(initialBox, await geometry(dialogAnchors));
    await screenshot(page, `structure-dialog-${trigger}-ready`);
    await evaluate(page, `document.querySelector('dialog[open] [aria-label=关闭]').click()`);
    await wait(page, `!document.querySelector('dialog[open]')`);
    record(`${mode}: ${title}: real dialog fields/headers, delayed data, completion and close`);
  }
  await navigate('node-settings');
  await evaluate(page, source);
  await evaluate(page, `[...document.querySelectorAll('.a-top button')].find(button=>button.textContent==='刷新').click()`);
  await wait(page, `window.__held.some(read => read.path.endsWith('/agents?view=monitor'))`);
  await evaluate(page, `window.__failRead = {path:'/agents',status:503};window.__releaseReads()`);
  await wait(page, `!!document.querySelector('.a-toast.error')?.textContent && !document.querySelector('.a-main .a-notice')`);
  assert.ok(await evaluate(page, `!!document.querySelector('.a-main [data-agent-id]')`), 'failed refresh retains authorized rows');
  await screenshot(page, 'structure-refresh-failure');
  await evaluate(page, `window.__failRead=null;[...document.querySelectorAll('.a-main button')].find(button=>button.textContent==='重新读取').click()`);
  await wait(page, `!document.querySelector('[aria-busy=true]') && ![...document.querySelectorAll('.a-main [role=alert],.a-toast.error')].some(el=>el.textContent.trim())`);
  record(`${mode}: refresh failure retains data and recovers without rebuilding page`);
  await call('Page.navigate', { url: `${base}/#node-settings` }, page);
  await wait(page, `!!document.querySelector('.a-main [data-agent-id]') && !document.querySelector('[aria-busy=true]')`);
  await evaluate(page, source);
  await evaluate(page, `[...document.querySelectorAll('button')].find(button => button.textContent === '节点目录').click()`);
  await wait(page, `!!document.querySelector('dialog[open] th') && window.__held.length > 0`);
  await wait(page, `!!document.querySelector('dialog[open] .a-dialog-head[data-loading-visible]')`);
  assert.ok(await evaluate(page, `!document.querySelector('.a-top[data-loading-visible]') && !document.querySelector('dialog[open] .a-dialog-body').innerText.includes('正在读取')`));
  await screenshot(page, 'structure-directory-pending');
  await evaluate(page, `document.querySelector('dialog[open] [aria-label=关闭]').click()`);
  await wait(page, `!document.querySelector('dialog[open]')`);
  await evaluate(page, 'window.__releaseReads()');
  assert.equal(await evaluate(page, `document.querySelectorAll('dialog[open]').length`), 0, 'closed directory is not resurrected');
  // Cached history must still render filters while its scope is reverified.
  await call('Page.navigate', { url: `${base}/#client-connections` }, page);
  await wait(page, `!!document.querySelector('.a-main input[name=client_ip]') && !document.querySelector('[aria-busy=true]')`);
  record(`${mode}: directory closes during a held request; connection filters survive authenticated cache restoration`);

  // Delay only rule targets and fail one delivery poll. The configuration and
  // table still use the running page; no notification is actually dispatched.
  const notificationScript = await call('Page.addScriptToEvaluateOnNewDocument', {source: `(() => {
    const fetch = window.fetch.bind(window);
    window.__notificationReads = 0;
    window.fetch = async (input, options = {}) => {
      const path = String(input);
      if ((options.method || 'GET') !== 'GET') return fetch(input, options);
      if (path.endsWith('/api/v1/agents')) await new Promise(resolve => { window.__releaseNotificationAgents = resolve; });
      if (path.endsWith('/settings/notifications/deliveries')) {
        const attempt = ++window.__notificationReads;
        return new Response(JSON.stringify(attempt === 2 ? {error:'隔离环境投递记录读取失败'} : [{
          id:'structure-delivery', channel_id:'structure-channel', created_at:new Date().toISOString(), updated_at:new Date().toISOString(),
          event:{type:'agent.offline'}, status:attempt < 3 ? 'pending' : 'accepted', attempts:attempt < 3 ? 0 : 1
        }]), {status:attempt === 2 ? 503 : 200, headers:{'Content-Type':'application/json'}});
      }
      const response = await fetch(input, options);
      if (!path.endsWith('/settings/notifications') || !response.ok) return response;
      const value = await response.json();
      value.configuration.rules.push({id:'structure-rule',name:'延迟目标规则',event:'agent.offline',enabled:false,channels:[],agent_id:${JSON.stringify(fixture.analyticsAgent)}});
      return new Response(JSON.stringify(value), {headers:{'Content-Type':'application/json'}});
    };
  })()`}, page);
  await call('Page.navigate', {url:`${base}/?structure=notification-recovery#notifications`}, page);
  await wait(page, `!!document.querySelector('[data-panel-tab="rules"]')`);
  await evaluate(page, `document.querySelector('[data-panel-tab="rules"]').click()`);
  const ruleRow = `[...document.querySelectorAll('.a-main tr')].find(row=>row.textContent.includes('延迟目标规则'))`;
  const editRule = `[...(${ruleRow}?.querySelectorAll('button') || [])].find(button=>button.textContent==='编辑')`;
  await wait(page, `${editRule}?.disabled === false && ${editRule}.checkVisibility() && !!window.__releaseNotificationAgents`);
  await evaluate(page, `${editRule}.click()`);
  await wait(page, `!!document.querySelector('dialog[open] select[name=agent_id]')`);
  assert.ok(await evaluate(page, `document.querySelector('dialog[open] select[name=agent_id]').matches(':disabled')`), 'dependent target controls wait inside the immediately available rule dialog');
  assert.ok(await evaluate(page, `document.querySelector('dialog[open] button[type=submit]').disabled`), 'pending target options cannot be submitted as blank rule targets');
  await evaluate(page, `(()=>{const event=document.querySelector('dialog[open] select[name=event]');event.value='panel.update';event.dispatchEvent(new Event('change',{bubbles:true}));})()`);
  assert.ok(await evaluate(page, `!document.querySelector('dialog[open] input[name=interval_seconds]').matches(':disabled')`), 'panel event is independent of the pending node list');
  assert.ok(await evaluate(page, `!document.querySelector('dialog[open] button[type=submit]').disabled`), 'panel rules can save without unrelated node options');
  await evaluate(page, `document.querySelector('dialog[open] [aria-label="关闭"]').click()`);
  await wait(page, `document.querySelectorAll('dialog[open]').length===2`);
  await evaluate(page, `[...document.querySelectorAll('dialog[open] button')].find(b=>b.textContent==='关闭编辑').click()`);
  await wait(page, `!document.querySelector('dialog[open]')`);
  await evaluate(page, `document.querySelector('[data-panel-tab="templates"]').click()`);
  await evaluate(page, `window.__notificationTitle=document.querySelector('input[name=title]');window.__notificationTitle.value='选项晚到时保留的草稿';window.__notificationTitle.dispatchEvent(new Event('input',{bubbles:true}));window.__releaseNotificationAgents()`);
  await wait(page, `!${ruleRow}?.textContent.includes('正在读取节点')`);
  assert.ok(await evaluate(page, `!${ruleRow}.textContent.includes('节点已不可用') && window.__notificationTitle===document.querySelector('input[name=title]') && window.__notificationTitle.value==='选项晚到时保留的草稿'`), 'late targets update existing rule controls and labels without replacing the template draft');
  await evaluate(page, `document.querySelector('[data-panel-tab="deliveries"]').click()`);
  await wait(page, `window.__notificationReads===2 && [...document.querySelectorAll('.a-toast.error')].some(item=>item.textContent.includes('隔离环境投递记录读取失败'))`);
  assert.ok(await evaluate(page, `!!document.querySelector('[data-delivery-id="structure-delivery"]')`), 'failed poll preserves the pending record');
  await screenshot(page, 'structure-notification-poll-failure');
  for (let attempt = 0; attempt < 400; attempt++) {
    if (await evaluate(page, `window.__notificationReads>=3 && document.querySelector('[data-delivery-id="structure-delivery"]')?.closest('tr').textContent.includes('平台已接受')`)) break;
    await delay(50);
  }
  await delay(3500);
  assert.ok(await evaluate(page, `window.__notificationReads===3 && document.querySelector('[data-delivery-id="structure-delivery"]')?.closest('tr').textContent.includes('平台已接受') && ![...document.querySelectorAll('.a-main [role=alert],.a-toast.error')].some(el=>el.textContent.trim())`), 'pending delivery polling recovers automatically after a transient failure and stops at the terminal result');
  await screenshot(page, 'structure-notification-poll-recovered');
  await call('Page.removeScriptToEvaluateOnNewDocument', {identifier:notificationScript.identifier}, page);
  record(`${mode}: late notification targets enable rule editing without replacing drafts; pending delivery polling retains rows through 503 and automatically reaches its terminal result`);
  const { targetInfo } = await call('Target.getTargetInfo', {}, page);
  await call('Target.closeTarget', { targetId: targetInfo.targetId });
}

import { startAnalytics } from '../analytics/app.js';
import { rowAction, assert, waitFor, delay, toast } from './assertions.mjs';

// A late page size can supersede the initial read before it has rendered any rows.
export async function testTaskFirstRead(preview = false) {
  const nativeFetch = globalThis.fetch;
  const session = {role:'user', user_id:'reader', permissions:['tasks.read', 'settings.read'], csrf_token:'task-fixture'};
  const reply = (value, status = 200) => new Response(JSON.stringify(value), {status, headers:{'Content-Type':'application/json'}});
  const task = {id:'live-0', agent_id:'alpha', action:'validate', engine:'mihomo', status:'succeeded', created_at:new Date().toISOString()};
  let limit, restore, recover, releaseSettings, settingsReady, polling;
  const reads = [];
  globalThis.fetch = async (url, options = {}) => {
    if (!String(url).startsWith('/api/v1')) return nativeFetch(url, options);
    const parsed = new URL(url, location.href);
    switch (parsed.pathname.slice(7)) {
      case '/auth/session': return reply(session);
      case '/tasks/failures': return reply({id:'failure'});
      case '/preferences/ui': return reply({revision:1, values:restore ? {tasks:{limit:'50'}} : {}});
      case '/settings':
        await settingsReady;
        return reply({task_page_size:limit, task_poll_interval_ms:5000});
      case '/tasks': {
        const size = parsed.searchParams.get('limit');
        reads.push(size);
        releaseSettings();
        if (recover) return reply([task]);
        if (polling || (size === '100' && (restore || limit === 50))) {
          await new Promise(resolve => options.signal.addEventListener('abort', resolve, {once:true}));
          return reply([{...task, id:'obsolete'}]);
        }
        await delay(60);
        return reply({error:'读取超时，请重试。'}, 504);
      }
      default: throw new Error(`Unexpected first-read request: ${parsed.pathname}`);
    }
  };
  try {
    for (const source of ['default', 'settings', 'preferences']) {
      window.dispatchEvent(new Event('pagehide'));
      history.replaceState(null, '', '#tasks');
      const app = document.createElement('div');
      document.body.replaceChildren(app);
      settingsReady = new Promise(resolve => { releaseSettings = resolve; });
      limit = source === 'settings' ? 50 : 100;
      restore = source === 'preferences';
      recover = polling = false;
      reads.length = 0;
      startAnalytics({app, session});
      const retry = await waitFor(() => app.querySelector('.a-read-error:not([hidden]) button'), `${source} 首次失败后没有重试入口`);
      const table = app.querySelector('.a-task-table');
      assert.ok(table.hasAttribute('data-read-failed') && !table.querySelector('.a-skeleton-row'), `${source} 失败后仍显示加载占位`);
      assert.ok(!toast('保留上次数据'), '首次失败并无可保留的数据');
      assert.equal(reads.at(-1), source === 'default' ? '100' : '50', '未使用当前查询');
      if (source === 'default') assert.equal(reads.length, 1, '相同条数重复读取');
      retry.addEventListener('click', () => { recover = true; }, {capture:true, once:true});
      if (preview) await new Promise(() => {});
      const beforePoll = reads.length;
      polling = true;
      document.dispatchEvent(new Event('visibilitychange'));
      await waitFor(() => reads.length > beforePoll, '未尝试后台恢复');
      assert.ok(table.hasAttribute('data-read-failed') && retry.checkVisibility(), '后台请求遮住了重试入口');
      retry.click();
      await waitFor(() => app.querySelector('[data-task-id="live-0"]'), '重新读取未显示任务');
      assert.ok(!table.querySelector('[data-task-id="obsolete"]') && !table.hasAttribute('data-read-failed'), '过期响应覆盖重试结果');
    }
  } finally {
    window.dispatchEvent(new Event('pagehide'));
    globalThis.fetch = nativeFetch;
  }
}

async function testTaskAgentDirectory(directoryFirst) {
  const nativeFetch = globalThis.fetch, now = Date.now;
  const session = {role:'user', user_id:'task-directory', permissions:['tasks.read','agents.read'], csrf_token:'task-fixture'};
  const list = Promise.withResolvers(), directory = Promise.withResolvers(), region = Promise.withResolvers();
  const agents = [
    {id:'alpha', name:'同名节点', region_code:'US', labels:{region_code:'JP'}},
    {id:'legacy', name:'同名节点'},
    ...Array.from({length:22}, (_, i) => ({id:`available-${i}`, name:`节点 ${i}`, region_code:''})),
  ];
  const ids = ['alpha', 'legacy', ...Array.from({length:25}, (_, i) => `missing-${i}`)];
  // The first page has two missing IDs; all 25 occur across the 100 tasks.
  const firstPage = [...Array.from({length:10}, (_, i) => ids[i % 2]), ...ids.slice(2,4)];
  const tasks = Array.from({length:100}, (_, i) => ({id:`directory-${i}`, agent_id:firstPage[i] || ids[i % ids.length],
    action:'validate', engine:'mihomo', status:'running', created_at:'2026-11-06T10:00:00Z'}));
  const reply = (value, status = 200) => new Response(JSON.stringify(value), {status, headers:{'Content-Type':'application/json'}});
  const lookups = [];
  let denied = false;
  globalThis.fetch = async (url, options) => {
    if (!String(url).startsWith('/api/v1')) return nativeFetch(url, options);
    const parsed = new URL(url, location.href), path = parsed.pathname.slice(7);
    if (path === '/auth/session') return reply(session);
    if (path === '/preferences/ui') return reply({revision:1, values:{}});
    if (path === '/preferences/node-order') return reply({ids:[], revision:1});
    if (path === '/agents') {
      assert.equal(parsed.searchParams.get('view'), 'picker');
      await directory.promise;
      return denied ? reply({error:'目录权限已撤销'}, 403) : reply(agents);
    }
    if (path.startsWith('/agents/') && path.endsWith('/region')) {
      lookups.push(path);
      if (path !== '/agents/legacy/region') return reply({error:'不可见节点'}, 404);
      await region.promise;
      return reply({country_code:'DE'});
    }
    if (path === '/tasks') {
      assert.equal(parsed.searchParams.get('exclude_topology_probes'), 'true');
      await list.promise;
      return reply(tasks);
    }
    if (path === '/tasks/directory-1') return reply(tasks[1]);
    if (path === '/tasks/failures') return reply({id:'failure'});
    throw new Error(`Unexpected task directory request: ${path}`);
  };
  const app = document.createElement('div');
  const row = index => app.querySelector(`[data-task-id="directory-${index}"]`)?.closest('tr');
  const flag = element => element?.querySelector('.a-probe-flag');
  const picker = () => app.querySelector('select[name=agent_id]');
  const detail = () => document.querySelector('dialog[open].a-task-receipt');
  try {
    window.dispatchEvent(new Event('pagehide'));
    history.replaceState(null, '', '#tasks');
    document.body.replaceChildren(app);
    startAnalytics({app, session});
    if (directoryFirst) {
      directory.resolve();
      await waitFor(() => picker()?.options.length === agents.length + 1, '任务未返回时节点目录未独立就绪');
    }
    list.resolve();
    const first = await waitFor(() => row(1), '任务首屏不应等待节点目录');
    first.querySelector('[data-task-id] button').click();
    await waitFor(() => flag(detail()), '任务详情未就绪');
    if (!directoryFirst) {
      assert.equal(lookups.length, 0, '目录未确认时按任务 ID 请求了地区');
      assert.equal(flag(first).textContent, '—');
      directory.resolve();
    }
    await waitFor(() => flag(row(0))?.dataset.regionCode === 'JP' && row(1)?.querySelector('.a-probe-id'), '目录未回填同名节点与手动地区');
    assert.equal(row(1), first, '目录回填替换了原任务行');
    assert.equal(row(0).querySelector('.a-probe-id').textContent, 'alpha');
    assert.equal(first.querySelector('.a-probe-id').textContent, 'legacy');
    assert.equal(flag(row(10)).textContent, '—', '缺失节点没有保留未知地区');
    region.resolve();
    await waitFor(() => flag(first)?.dataset.regionCode === 'DE' && flag(detail())?.dataset.regionCode === 'DE', '旧目录迟到的地区未回填行和详情');
    assert.equal(flag(picker().querySelector('[value=legacy]')).dataset.regionCode, 'DE');
    denied = true;
    Date.now = () => now() + 31_000;
    document.dispatchEvent(new Event('visibilitychange'));
    await waitFor(() => picker().options.length === 1 && flag(first)?.textContent === '—' && flag(detail())?.textContent === '—', '撤权后目录信息未清除');
    assert.equal(first.querySelector('.a-probe-name strong').textContent, 'legacy');
    assert.equal(lookups.join(), '/agents/legacy/region', '仅旧版可见节点允许一次地区解析');
  } finally {
    directory.resolve(); list.resolve(); region.resolve();
    window.dispatchEvent(new Event('pagehide'));
    detail()?.close();
    globalThis.fetch = nativeFetch;
    Date.now = now;
  }
}

async function testTaskFilterSkipsEmptyAgentID() {
  const nativeFetch = globalThis.fetch;
  const session = { role: 'user', user_id: 'task-panel-only', permissions: ['tasks.read'], csrf_token: 'task-fixture' };
  const reply = (value, status = 200) => new Response(JSON.stringify(value), { status, headers: { 'Content-Type': 'application/json' } });
  const tasks = [
    { id: 'panel-1', agent_id: '', engine: '', action: 'panel-failure', status: 'failed', created_at: '2026-11-06T10:00:00Z' },
    { id: 'node-1', agent_id: 'alpha', engine: 'mihomo', action: 'validate', status: 'succeeded', created_at: '2026-11-06T10:00:00Z' },
  ];
  globalThis.fetch = async (url, options = {}) => {
    if (!String(url).startsWith('/api/v1')) return nativeFetch(url, options);
    const parsed = new URL(url, location.href), path = parsed.pathname.slice(7);
    if (path === '/auth/session') return reply(session);
    if (path === '/preferences/ui') return reply({ revision: 1, values: {} });
    if (path === '/tasks/failures') return reply({ id: 'failure' });
    if (path === '/tasks') return reply(tasks);
    throw new Error(`Unexpected empty-agent task request: ${path}`);
  };
  try {
    window.dispatchEvent(new Event('pagehide'));
    history.replaceState(null, '', '#tasks');
    const app = document.createElement('div');
    document.body.replaceChildren(app);
    startAnalytics({ app, session });
    await waitFor(() => app.querySelector('[data-task-id="panel-1"]'), '面板任务未加载');
    const picker = app.querySelector('select[name=agent_id]');
    const emptyOptions = [...picker.options].filter(option => option.value === '');
    assert.equal(emptyOptions.length, 1, '无 agents.read 时节点筛选出现重复空值项');
    assert.equal([...picker.options].map(option => option.value).join(','), ',alpha', '节点筛选选项包含空 agent_id');
  } finally {
    window.dispatchEvent(new Event('pagehide'));
    globalThis.fetch = nativeFetch;
  }
}

export async function testLiveTaskRuntime(preview = false) {
  if (!preview) {
    await testTaskFirstRead();
    await testTaskAgentDirectory(false);
    await testTaskAgentDirectory(true);
    await testTaskFilterSkipsEmptyAgentID();
  }
  const nativeFetch = globalThis.fetch, nativeNow = Date.now, nativeTimeout = window.setTimeout, nativeClearTimeout = window.clearTimeout;
  let clockOffset = 0;
  Date.now = () => nativeNow() + clockOffset;
  const session = { role: 'user', user_id: 'task-reader', permissions: ['tasks.read'], csrf_token: 'tasks-live-fixture' };
  const task = index => ({ id: `live-${index}`, agent_id: index === 25 ? 'beta' : 'alpha', engine: 'mihomo', action: index === 0 ? 'install' : 'validate', attempt: 2, core_version: 'development', core_source: 'mirror', ...(index === 13 ? { config_id: 'config-alpha', config_version: 3, install_if_missing: true } : {}), status: 'running', created_at: '2026-11-06T10:00:00Z', started_at: new Date(nativeNow()-65000).toISOString(), output: Array.from({length:160}, (_,line)=>`任务输出 ${line} · ${'诊断文本'.repeat(8)}`).join('\n') });
  let tasks = Array.from({length:26}, (_, index)=>task(index));
  let detailReads = 0, statusReads = 0;
  let failed = false, denied = false, detailDenied = 0, hold = false, release, reads = 0;
  let settings = { task_page_size: 50, task_poll_interval_ms: 5000 }, settingsReads = 0, settingsFailed = false;
  let agents = [{ id: 'alpha', name: '节点 Alpha' }, { id: 'beta', name: '节点 Beta' }], agentReads = 0, orderReads = 0, agentsStatus = 200, cancels = 0;
  const pollTimers = new Set();
  const reply = (value, status = 200) => new Response(JSON.stringify(value), { status, headers: { 'Content-Type': 'application/json' } });
  globalThis.fetch = async (url, options={}) => {
    if (!String(url).startsWith('/api/v1')) return nativeFetch(url, options);
    const parsed = new URL(url, location.href), path = parsed.pathname.slice(7);
    if (path === '/auth/session') return reply(session);
    if (path === '/settings') { settingsReads++; return settingsFailed ? reply({ error: '设置暂不可用' }, 503) : reply(settings); }
    if (path === '/agents') {
      assert.equal(parsed.searchParams.get('view'), 'picker', '任务筛选不应读取节点管理详情');
      agentReads++;
      return reply(agentsStatus === 200 ? agents : {error: '节点读取失败'}, agentsStatus);
    }
    if (path === '/preferences/node-order') { orderReads++; return reply({ids: ['beta', 'alpha'], revision: 1}); }
    if (path === '/tasks') {
      assert.equal(parsed.searchParams.get('exclude_topology_probes'), 'true', '任务列表未排除拓扑探测');
      reads++;
      const result = tasks.filter(task => !parsed.searchParams.get('agent_id') || task.agent_id === parsed.searchParams.get('agent_id'));
      if (hold) await new Promise(resolve=>{release=resolve;});
      if (denied) return reply({error:'任务访问已撤销'},403);
      if (failed) return reply({error:'临时任务读取失败'},503);
      return reply(result);
    }
    if (path==='/tasks/failures' && options.method==='POST') return reply({id:'fixture-failure'});
    if (path.startsWith('/tasks/')) {
      if (options.method === 'DELETE') {
        assert.equal(new Headers(options.headers).get('X-QControlHub-CSRF'),'tasks-live-fixture','取消任务缺少 CSRF');
        const target = tasks.find(item => item.id === path.split('/')[2]);
        if (!target) return reply({error:'任务不存在'},404);
        if (target.status !== 'pending' && !(target.id.startsWith('ndg_') && target.status === 'running'))
          return reply({error:'只能取消等待执行的任务'},409);
        cancels++;target.status='canceled';return reply({});
      }
      if (detailDenied) return reply({error:'任务详情访问已撤销'},detailDenied);
      const task = tasks.find(task=>task.id===path.split('/')[2]);
      if (path.endsWith('/diagnostics')) return reply({source:'fixture',output:parsed.searchParams.get('attempt')==='2' ? '先前执行的私有诊断' : task?.output || '',error:task?.error || '',attempts:task?.attempt===3 ? [{attempt:2,source:'fixture'},{attempt:3,source:'fixture'}] : []});
      if (parsed.searchParams.get('view') === 'status') { statusReads++; return reply({ ...task, output: '' }); }
      detailReads++; return reply(task);
    }
    throw new Error(`Unexpected task live API ${path}`);
  };
  const styles = Object.assign(document.createElement('link'), { rel:'stylesheet', href:'/assets/analytics/theme.css' });
  document.head.append(styles); await new Promise((resolve,reject)=>{styles.onload=resolve;styles.onerror=reject;});
  const button = (text, root=document)=>[...root.querySelectorAll('button')].find(item=>item.textContent===text) || (root.matches?.('tr') && rowAction(root,text));
  const table = ()=>document.querySelector('[aria-label=任务]');
  const readError = () => toast('临时任务读取失败');
  const row = id=>document.querySelector(`[data-task-id="${id}"]`)?.closest('tr');
  const refresh = async predicate => { const before=reads; button('刷新',document.querySelector('.a-top')).click(); await waitFor(()=>reads>before,'任务刷新未读取'); if(predicate) await waitFor(predicate,'任务刷新结果未呈现'); await delay(20); };
  try {
    window.dispatchEvent(new Event('pagehide'));
    document.body.replaceChildren(Object.assign(document.createElement('div'),{id:'live-task-test'}));
    history.replaceState(null,'','#tasks');
    startAnalytics({app:document.querySelector('#live-task-test'),session});
    await waitFor(()=>row('live-0'),'任务列表未加载');
    assert.ok(row('live-0').textContent.replace(/\s/g,'').includes('已运行1分'), '运行任务缺少真实耗时');
    tasks[0].status = 'queued';
    await refresh(() => row('live-0').querySelector('.a-task-status .a-status-badge.warn')?.textContent === '排队中');
    tasks[0].status = 'running';
    assert.equal(settingsReads, 0, '任务只读账号读取了面板设置');
    const filter=document.querySelector('.a-main select[name=agent_id]');
    const filterButton=filter.closest('.a-field').querySelector('.a-resource-trigger');
    assert.equal(agentReads,0,'任务只读账号读取了节点目录');
    assert.equal(orderReads,0,'任务只读账号读取了节点顺序');
    assert.equal(filter.options.length,3,'任务只读账号没有按已有任务提供节点选项');
    button('下一页').click(); await waitFor(()=>row('live-12'),'任务第二页未打开');
    await waitFor(()=>!document.getAnimations().some(animation=>animation.id.startsWith('analytics-')), '任务列表入场未结束');
    const stable=row('live-12'), stableTable=table();
    const pageLabel=[...document.querySelectorAll('.a-pagination')].find(item=>item.textContent.includes('第 2 / 3 页'));
    filterButton.focus();window.scrollTo({top:100,behavior:'instant'});await new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve)));const scroll=scrollY;
    tasks[12].status='succeeded';
    await refresh(()=>stable.textContent.includes('成功'));
    assert.equal(row('live-12'),stable,'刷新重建任务行');assert.equal(table(),stableTable,'刷新重建任务表格');
    assert.ok(pageLabel.textContent.includes('第 2 / 3 页'),'刷新重置任务分页');
    assert.equal(document.activeElement,filterButton,'刷新丢失筛选焦点');assert.equal(scrollY,scroll,'刷新改变任务页面滚动');
    const range=document.createRange();range.selectNodeContents(stable.cells[1]);getSelection().removeAllRanges();getSelection().addRange(range);const selected=getSelection().toString();
    await refresh();assert.equal(getSelection().toString(),selected,'无变化刷新丢失任务文本选择');
    const writes = [];
    const observer = new MutationObserver(entries => writes.push(...entries));
    observer.observe(stableTable, {subtree:true, childList:true, attributes:true, characterData:true});
    try {
      const before = reads;
      clockOffset += 3000;
      document.dispatchEvent(new Event('visibilitychange'));
      await waitFor(() => reads > before, '相同数据轮询未读取');
      await delay(20);
      assert.equal(writes.length, 0, '数据相同的轮询写入了任务表格');
    } finally {
      observer.disconnect();
      clockOffset = 0;
    }
    tasks.reverse(); await refresh(()=>row('live-13')===stableTable.querySelector('tbody tr'));
    assert.ok(pageLabel.textContent.includes('第 2 / 3 页'),'排序后重置分页');
    const current=row('live-13');
    const taskTop = stableTable.getBoundingClientRect().top;
    failed=true; await refresh(()=>readError()?.textContent.includes('临时任务读取失败'));
    assert.equal(row('live-13'),current,'失败清空有效任务');failed=false;
    await refresh(()=>!readError());
    assert.equal(stableTable.getBoundingClientRect().top, taskTop, '失败与恢复挤动任务列表');
    button('详情',current).click();
    const box=await waitFor(()=>!document.querySelector('dialog[open] [aria-busy=true]') && document.querySelector('dialog[open] pre')?.closest('dialog'),'任务详情未打开');
    const output=box.querySelector('pre');
    assert.ok(box.textContent.includes('第 2 次执行')&&box.textContent.includes('缺少时安装稳定版'),'配置任务缺少执行次数或自动安装上下文');
    assert.ok(!box.textContent.includes('内核版本'),'配置任务错误展示安装版本');
    output.scrollTop=80;const outputScroll=output.scrollTop;
    output.focus();const text=output.firstChild;
    getSelection().setBaseAndExtent(text,5,text,15);const outputSelected=getSelection().toString();
    const chosen=tasks.find(task=>task.id==='live-13');chosen.output+='\n新的输出';chosen.status='succeeded';chosen.attempt=3;chosen.finished_at=new Date(Date.parse(chosen.started_at)+5000).toISOString();
    button('刷新结果',box).click();
    await waitFor(()=>output.textContent.endsWith('新的输出'),'任务输出未刷新');
    assert.ok(box.textContent.replace(/\s/g,'').includes('执行5秒'),'详情未更新已结束任务的实际耗时');
    assert.ok(box.textContent.includes('第 3 次执行'),'详情未刷新执行次数');
    assert.equal(box.querySelector('pre'),output,'任务输出重建');assert.equal(document.activeElement,output,'任务输出刷新丢失焦点');
    assert.equal(getSelection().toString(),outputSelected,'任务输出更新丢失文本选择');assert.equal(output.scrollTop,outputScroll,'任务输出强制跟随');
    if (preview) { document.documentElement.dataset.taskLivePreview = 'ready'; await new Promise(()=>{}); }
    const beforePoll=reads, beforeDetails=detailReads, beforeStatus=statusReads; await delay(2200);
    assert.equal(detailReads,beforeDetails,'终态自动刷新重复读取完整任务输出');
    assert.ok(statusReads>beforeStatus,'终态任务未继续核验资源权限');
    assert.ok(output.textContent.endsWith('新的输出'),'状态响应清空了已完成的任务输出');
    assert.ok(reads>beforePoll,'任务列表未持续刷新');assert.ok(box.open&&row('live-13')===current,'轮询打断任务详情');
    button('查看第 2 次记录',box).click();
    const historyBox=await waitFor(()=>[...document.querySelectorAll('dialog[open]')].find(item=>item.querySelector('h2')?.textContent==='任务记录 · 第 2 次'),'先前执行详情未打开');
    assert.ok(historyBox.textContent.includes('先前执行的私有诊断'),'先前执行详情内容缺失');
    detailDenied=403;
    await waitFor(()=>output.hidden&&box.textContent.includes('无权读取'),'已结束任务权限撤销后未自动清除旧输出');
    assert.ok(!historyBox.open&&!button('查看第 2 次记录',box),'权限撤销后仍显示先前执行详情');
    assert.ok(!box.textContent.includes('第 3 次执行')&&!box.textContent.includes('缺少时安装稳定版'),'任务权限撤销仍显示上下文');
    box.querySelector('[aria-label=关闭]').click();detailDenied=0;
    for (const deniedStatus of [403, 404]) {
      button('详情',current).click();
      const deniedBox=await waitFor(()=>!document.querySelector('dialog[open] [aria-busy=true]') && document.querySelector('dialog[open] pre')?.closest('dialog'),'手动拒绝测试未打开任务详情');
      detailDenied=deniedStatus;
      const resultRefresh=button('刷新结果',deniedBox);resultRefresh.click();
      await waitFor(()=>deniedBox.querySelector('pre').hidden&&!resultRefresh.hasAttribute('aria-busy'),'手动权限拒绝未完成收尾');
      assert.ok(resultRefresh.disabled,`手动 ${deniedStatus} 后恢复了无效的结果刷新入口`);
      assert.ok(deniedBox.textContent.includes('无权读取'),'手动权限拒绝未反馈终态');
      deniedBox.querySelector('[aria-label=关闭]').click();detailDenied=0;
    }
    hold=true;release=null;const before=reads;button('刷新',document.querySelector('.a-top')).click();
    await waitFor(()=>release&&reads>before,'延迟任务读取未开始');
    const releaseOld = release; hold=false;
    filter.value='beta';filter.dispatchEvent(new Event('input',{bubbles:true}));filter.dispatchEvent(new Event('change',{bubbles:true}));
    // A new filter must commit before the older full-list read is released.
    try { await waitFor(()=>row('live-25')&&!row('live-13'),'新节点筛选未加载结果'); }
    catch(error) { throw new Error(`${error.message}：${JSON.stringify({reads,hold,filter:filter.value,hidden:table().hidden,html:table().outerHTML.slice(0,300),state:document.querySelector('.a-main [role=status]')?.textContent})}`); }
    releaseOld();await delay(30);
    assert.ok(row('live-25')&&!row('live-13'),'旧读取覆盖新节点筛选');
    filter.value='';filter.dispatchEvent(new Event('input',{bubbles:true}));filter.dispatchEvent(new Event('change',{bubbles:true}));
    await waitFor(()=>document.querySelector('[data-task-id]'),'筛选清除未恢复列表');
    filter.value='beta';filter.dispatchEvent(new Event('change',{bubbles:true}));
    await waitFor(()=>row('live-25')&&!row('live-13'),'空状态测试未选择节点');
    tasks=tasks.filter(task=>task.agent_id!=='beta');
    const empty = () => table().nextElementSibling;
    await refresh(() => !table().querySelector('tbody tr') && !document.querySelector('[data-task-id]') &&
      table().querySelector('thead')?.checkVisibility() && empty()?.matches('.a-empty') && empty().checkVisibility());
    assert.equal(filter.value,'beta','节点没有任务后筛选被重置');
    filter.value='';filter.dispatchEvent(new Event('change',{bubbles:true}));
    await waitFor(() => row('live-24')?.checkVisibility() && !row('live-25') && !empty().checkVisibility(), '清除筛选没有恢复任务');
    denied=true;await refresh(()=>!document.querySelector('[data-task-id]'));
    assert.ok(toast('访问权限已变化'),'权限撤销没有说明');
    assert.ok(document.documentElement.scrollWidth<=innerWidth+1,'任务页面横向溢出');
    // The bootstrap settings supply the initial size and one dynamic poller.
    window.dispatchEvent(new Event('pagehide')); denied=false;tasks=Array.from({length:6},(_,index)=>task(index));
    tasks[1].action='upgrade-agent';tasks[2].action='ip-quality';tasks[3].action='configure-tcp';
    session.permissions.push('settings.read','agents.read','tasks.execute');
    const delays=[];
    window.setTimeout=(callback, timeout, ...args)=>{
      if(callback.name!=='background'||timeout>5000)return nativeTimeout(callback,timeout,...args);
      delays.push(timeout);
      const id=nativeTimeout(()=>{pollTimers.delete(id);callback(...args);},timeout);
      pollTimers.add(id);return id;
    };
    window.clearTimeout=id=>{pollTimers.delete(id);nativeClearTimeout(id);};
    document.body.replaceChildren(Object.assign(document.createElement('div'),{id:'task-preferences-test'}));
    startAnalytics({app:document.querySelector('#task-preferences-test'),session});
    await waitFor(()=>row('live-0'),'带设置的任务页面未加载');
    await waitFor(()=>document.querySelector('.a-main input[name=limit]').value==='50' && row('live-0').cells[1].querySelector('.a-probe-name strong')?.textContent==='节点 Alpha', '独立任务偏好与节点名称未读取');
    assert.equal(document.querySelector('.a-main input[name=limit]').value,'50','任务条数未读取账号设置');
    assert.equal(settingsReads,1,'首次加载重复读取设置');
    await waitFor(()=>delays.at(-1)===5000, '设置晚到后轮询未采用账号间隔');
    assert.equal(delays.at(-1),5000,'轮询未使用设置间隔');
    assert.equal(pollTimers.size,1,'任务页首次加载没有只保留一个轮询计时器');
    const picker=document.querySelector('.a-main select[name=agent_id]');
    assert.equal(agentReads,1,'首次任务读取重复加载节点目录');
    assert.equal(orderReads,1,'首次任务读取没有加载账号节点顺序');
    assert.equal(picker.options[1].value,'beta','任务节点筛选没有使用账号顺序');
    assert.equal(row('live-0').cells[1].querySelector('.a-probe-name strong')?.textContent,'节点 Alpha','任务列表没有显示授权节点名称');
    assert.equal(row('live-1').cells[2].textContent,'QAgent','升级任务没有区分 Agent');
    assert.equal(row('live-2').cells[2].textContent,'IPQuality','IP 质量任务没有区分检测工具');
    assert.equal(row('live-3').cells[2].textContent,'BBR / TCP','TCP 任务没有区分系统操作');
    button('详情',row('live-0')).click();
    const install=await waitFor(()=>!document.querySelector('dialog[open] [aria-busy=true]') && document.querySelector('dialog[open]'),'安装任务详情未打开');
    assert.ok(install.textContent.includes('节点 Alpha')&&install.textContent.includes('development')&&install.textContent.includes('vernesong/mihomo 镜像（第三方）'),'任务详情缺少节点名称、安装版本或来源');
    // The browser queues close; its handler disposes the detail poller.
    const closed = new Promise(resolve => install.addEventListener('close', resolve, { once: true }));
    install.querySelector('[aria-label=关闭]').click();
    await closed;
    assert.equal(pollTimers.size,1,'关闭任务详情后仍保留详情轮询计时器');
    const updatedName='节点 Alpha · 更新后 '+ 'LongNodeNameWithoutSpaces'.repeat(30);
    agents=[{id:'alpha',name:updatedName},{id:'beta',name:'节点 Beta'}];
    settings={task_page_size:500,task_poll_interval_ms:600};clockOffset=31000;
    const beforeSettings=reads;document.dispatchEvent(new Event('visibilitychange'));
    await waitFor(()=>reads>beforeSettings&&delays.at(-1)===600,'过期设置未更新轮询间隔');
    assert.equal(settingsReads,2,'设置缓存过期未重新读取');
    assert.equal(pollTimers.size,1,'缓存过期后创建了重复轮询计时器');
    assert.equal(agentReads,2,'节点目录缓存过期未重新读取');
    assert.equal(row('live-0').cells[1].querySelector('.a-probe-name strong')?.textContent,updatedName,'节点名称更新未应用到任务行');
    assert.ok(document.documentElement.scrollWidth<=innerWidth+1,'超长节点名称导致任务页面溢出');
    assert.equal(document.querySelector('.a-main input[name=limit]').value,'50','设置更新覆盖当前查询');
    await refresh();assert.equal(settingsReads,2,'普通任务刷新重复读取未过期设置');
    assert.equal(agentReads,2,'普通任务刷新重复读取未过期节点目录');
    const activeTasks = tasks;
    tasks = [];
    await refresh(() => !row('live-0'));
    await waitFor(() => delays.at(-1) === 1200, '空闲任务未退避');
    Object.defineProperty(document, 'hidden', {configurable:true, value:true});
    const beforeHidden = reads;
    document.dispatchEvent(new Event('visibilitychange'));
    await delay(1300);
    assert.equal(reads, beforeHidden, '后台任务列表仍在读取');
    tasks = activeTasks;
    delete document.hidden;
    document.dispatchEvent(new Event('visibilitychange'));
    await waitFor(() => row('live-0') && delays.at(-1) === 600, '恢复可见后未立即读取并还原用户周期');
    assert.equal(pollTimers.size,1,'恢复后任务计时器重复');
    clockOffset=62000;settingsFailed=true;agentsStatus=503;
    await refresh(()=>!readError());
    assert.ok(row('live-0'),'设置失败清空仍获授权的任务');
    assert.equal(row('live-0').cells[1].querySelector('.a-probe-name strong')?.textContent,updatedName,'节点目录临时失败清空有效名称');
    picker.value='alpha';picker.dispatchEvent(new Event('change',{bubbles:true}));
    await waitFor(()=>!document.querySelector('.a-filter-form[aria-busy]'),'节点筛选未结束');
    clockOffset=93000;agentsStatus=403;
    await refresh(()=>row('live-0').cells[1].querySelector('.a-probe-name strong')?.textContent==='alpha');
    assert.equal(picker.value,'alpha','节点目录权限撤销重置了任务查询');
    assert.ok(!picker.textContent.includes('节点 Alpha'),'节点目录权限撤销仍保留名称');
    assert.ok(!button('取消',row('live-0')),'普通任务执行中仍显示取消');
    tasks[0].status='pending';await refresh(()=>row('live-0').textContent.includes('准备中'));
    const cancelPending = button('取消',row('live-0'));
    assert.ok(cancelPending && !cancelPending.disabled,'等待执行的普通任务无法取消');
    cancelPending.click();
    let confirmation=await waitFor(()=>document.querySelector('dialog[open]'),'取消任务没有确认');
    button('取消',confirmation).click();await delay(20);
    assert.equal(cancels,0,'放弃取消确认仍提交了请求');
    button('取消',row('live-0')).click();
    confirmation=await waitFor(()=>document.querySelector('dialog[open]'),'再次取消任务没有确认');
    button('取消任务',confirmation).click();await waitFor(()=>cancels===1&&row('live-0').textContent.includes('已取消'),'取消任务未更新结果');
    const diagnosticID = 'ndg_live';
    tasks.unshift({...task(0), id:diagnosticID, agent_id:'', engine:'', action:'network-diagnostic'});
    picker.value='';picker.dispatchEvent(new Event('change',{bubbles:true}));
    const diagnosticRow = await waitFor(()=>row(diagnosticID),'清除节点筛选后未显示运行中网络诊断');
    const stopDiagnostic = button('取消',diagnosticRow);
    assert.ok(stopDiagnostic && !stopDiagnostic.disabled,'运行中网络诊断无法停止');
    stopDiagnostic.click();
    confirmation=await waitFor(()=>document.querySelector('dialog[open]'),'停止网络诊断缺少确认');
    button('取消任务',confirmation).click();
    await waitFor(()=>cancels===2 && row(diagnosticID)?.textContent.includes('已取消'),'停止诊断未更新任务行');
  } finally { window.dispatchEvent(new Event('pagehide'));document.querySelectorAll('dialog').forEach(box=>box.close());globalThis.fetch=nativeFetch;Date.now=nativeNow;window.setTimeout=nativeTimeout;window.clearTimeout=nativeClearTimeout;styles.remove(); }
}

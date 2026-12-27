import { checkNotificationSettings } from "./notification_settings_browser.mjs";
import { checkAnalyticsTraffic } from './analytics_traffic_browser.mjs';
import assert from 'node:assert/strict';
import { checkNodeAddress } from './analytics_node_address_browser.mjs';
export async function checkAnalyticsWorkflows({ page, mode, fixture, evaluate, wait, screenshot, api, identity, record, call }) {
  await checkAnalyticsTraffic({ page, mode, fixture, evaluate, wait, screenshot, api, identity, record });
  const agentID=fixture.analyticsAgent;
  const navigate=async hash=>{await evaluate(page,`location.hash=${JSON.stringify(hash)}`);await wait(page,`location.hash===${JSON.stringify(hash)} && document.querySelector('.a-top h1')?.textContent===${JSON.stringify(hash.startsWith('#live-config')?'实时配置':hash==='#node-settings'?'节点':hash==='#client-access'?'客户端接入':hash==='#traffic'?'流量':hash==='#my-quota'?'共享与额度':'配置档案')} && !document.querySelector('[aria-busy=true]')`);};
  const click=async(label,selector='dialog[open]')=>evaluate(page,`[...document.querySelectorAll(${JSON.stringify(selector+' button')})].find(button=>!button.closest('select')&&button.textContent===${JSON.stringify(label)}).click()`);
  const close=async()=>{await evaluate(page,"document.querySelectorAll('dialog[open]').forEach(box=>box.close())");try { await wait(page,"!document.querySelector('dialog[open],.a-motion-tail')"); }
    catch(error) { throw new Error(`${error.message}; dialog diagnostics: ${JSON.stringify(await evaluate(page, "({dialogs:[...document.querySelectorAll('dialog[open] h2')].map(el=>el.textContent),tails:document.querySelectorAll('.a-motion-tail').length,animations:document.getAnimations().map(animation=>({id:animation.id,state:animation.playState}))})"))}`); }
  };
  const confirmDeploy = async (task = true) => {
    await wait(page,"[...document.querySelectorAll('dialog[open] h2')].some(title=>title.textContent==='部署并重启')");
    await click('部署并重启');
    if (!task) return;
    await wait(page,"!document.querySelector('[aria-busy=true]') && [...document.querySelectorAll('dialog[open] h2')].some(title=>title.textContent==='任务详情')");
    await close();
  };
  const inspectProxyDialog = async entrance => {
    await evaluate(page,"document.querySelectorAll('.a-toast-close').forEach(button=>button.click())");
    await wait(page,"!document.querySelector('.a-toast')");
    await call('Input.dispatchMouseEvent',{type:'mouseMoved',x:1,y:1},page);
    const sizes = mode === 'mobile' ? [[390,844],[844,390],[768,1024],[1024,768]] : [[1920,1080],[3840,2160],[2560,1440],[1280,900],[960,720],[600,800]];
    for (const [width,height] of sizes) {
      await call('Emulation.setDeviceMetricsOverride',{width,height,deviceScaleFactor:1,mobile:mode==='mobile'},page);
      await evaluate(page,"new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve)))");
      const dimensions = await evaluate(page,`(()=>{const box=document.querySelector('dialog[open]'),r=box.getBoundingClientRect();return {width:innerWidth,height:innerHeight,dpr:devicePixelRatio,scale:visualViewport.scale,fits:r.left>=0&&r.top>=0&&r.right<=innerWidth+1&&r.bottom<=innerHeight+1&&box.scrollWidth<=box.clientWidth+1&&document.documentElement.scrollWidth<=innerWidth+1}})()`);
      assert.ok(dimensions.fits,`${entrance}: ${JSON.stringify(dimensions)}`);
      record(`${entrance}: CSS viewport ${dimensions.width}x${dimensions.height}, DPR ${dimensions.dpr}, scale ${dimensions.scale}; Chromium ${mode==='mobile'?'touch emulation':'desktop'}`);
      await screenshot(page,`analytics-${entrance}-types-${width}x${height}`);
    }
    await call('Emulation.setDeviceMetricsOverride',{width:mode==='mobile'?390:1440,height:mode==='mobile'?844:1000,deviceScaleFactor:1,mobile:mode==='mobile'},page);
    for (const modes of [[],['nginx'],['caddy'],['nginx','caddy']]) {
      await evaluate(page,`document.querySelectorAll('dialog[open] [name=proxy_mode]').forEach(input=>{if(input.checked!==${JSON.stringify(modes)}.includes(input.value))input.click()})`);
      await screenshot(page,`analytics-${entrance}-state-${modes.join('-')||'none'}`);
    }
    await evaluate(page,"document.querySelector('dialog[open] [name=proxy_mode]').focus()");
    for (let toggle=0;toggle<2;toggle++) {
      await call('Input.dispatchKeyEvent',{type:'keyDown',key:' ',code:'Space',windowsVirtualKeyCode:32},page);
      await call('Input.dispatchKeyEvent',{type:'keyUp',key:' ',code:'Space',windowsVirtualKeyCode:32},page);
      assert.equal(await evaluate(page,"document.activeElement.checked"),toggle===1,'keyboard toggles provider grant');
    }
    if (mode === 'mobile') {
      const point = await evaluate(page,"(()=>{const input=document.querySelector('dialog[open] [name=proxy_mode]');input.scrollIntoView({block:'center'});const r=input.getBoundingClientRect();return {x:r.x+r.width/2,y:r.y+r.height/2}})()");
      for (let toggle=0;toggle<2;toggle++) {
        await call('Input.dispatchTouchEvent',{type:'touchStart',touchPoints:[point]},page);
        await call('Input.dispatchTouchEvent',{type:'touchEnd',touchPoints:[]},page);
        await wait(page,`document.querySelector('dialog[open] [name=proxy_mode]').checked===${toggle===1}`);
      }
    }
  };
  await navigate('#node-settings');
  const originalOrder = await evaluate(page,"[...document.querySelectorAll('[data-node-drag]')].map(control=>control.dataset.nodeDrag)");
  assert.ok(originalOrder.length > 1, 'ordering exercises multiple real nodes');
  await evaluate(page,"window.__orderHandle=document.querySelector('[data-node-drag]');window.__orderHandle.focus()");
  await call('Input.dispatchKeyEvent',{type:'keyDown',key:'ArrowDown',code:'ArrowDown'},page);
  await call('Input.dispatchKeyEvent',{type:'keyUp',key:'ArrowDown',code:'ArrowDown'},page);
  await wait(page,`document.querySelectorAll('[data-node-drag]')[1]?.dataset.nodeDrag===${JSON.stringify(originalOrder[0])}`);
  const movedOrder = await evaluate(page,"[...document.querySelectorAll('[data-node-drag]')].map(control=>control.dataset.nodeDrag)");
  const persistedOrder = await api(page,identity,'GET','/preferences/node-order');
  assert.deepEqual(persistedOrder.ids.filter(id=>originalOrder.includes(id)),movedOrder,'keyboard reorder is saved through the account API');
  assert.ok(await evaluate(page,"window.__orderHandle===document.querySelectorAll('[data-node-drag]')[1] && document.activeElement===window.__orderHandle"),'reorder retains the original focused handle');
  await call('Input.dispatchKeyEvent',{type:'keyDown',key:'ArrowUp',code:'ArrowUp'},page);
  await call('Input.dispatchKeyEvent',{type:'keyUp',key:'ArrowUp',code:'ArrowUp'},page);
  await wait(page,`JSON.stringify([...document.querySelectorAll('[data-node-drag]')].map(control=>control.dataset.nodeDrag))===${JSON.stringify(JSON.stringify(originalOrder))}`);
  assert.deepEqual((await api(page,identity,'GET','/preferences/node-order')).ids.filter(id=>originalOrder.includes(id)),originalOrder,'restored order persists independently of metrics refresh');
  await evaluate(page,"delete window.__orderHandle");
  assert.equal(await evaluate(page,"document.querySelectorAll('.a-main input[type=checkbox]').length"),0,'initial node monitor has no selection boxes');
  assert.ok(await evaluate(page,"!!document.querySelector('.nm-grid')"));
  const {targetInfo} = await call('Target.getTargetInfo', {}, page);
  await call('Browser.grantPermissions', {origin:new URL(await evaluate(page,'location.href')).origin,
    browserContextId:targetInfo.browserContextId, permissions:['clipboardReadWrite','clipboardSanitizedWrite']});
  const checkAddresses = async () => {
    const agents = await api(page, identity, 'GET', '/agents');
    const agent = agents.find(item => item.id === agentID);
    assert.equal(agent.region_code, 'JP');
    const row = `.a-node-card[data-agent-id="${agentID}"], .nm-row[data-refresh-key="${agentID}"]`;
    const detail = `tr[data-refresh-key="detail-${agentID}"] .nm-mobile-ip .nm-endpoint`;
    const visibleEndpoint = `[...document.querySelectorAll('${row.split(', ').map(selector=>selector+' .nm-endpoint').join(', ')}, ${detail}')].find(el=>el.getClientRects().length && el.offsetWidth)`;
    await evaluate(page, `(() => {const target=document.querySelector(${JSON.stringify(row)}); if(target.matches('tr') && !(${visibleEndpoint})) target.querySelector('.nm-expand').click()})()`);
    assert.ok(await evaluate(page, `(() => {
      const target=document.querySelector(${JSON.stringify(row)});
      return target.querySelector('.a-probe-flag').getAttribute('aria-label')==='日本' &&
        (${visibleEndpoint})?.querySelectorAll('[data-ip-family]').length===2;
    })()`), 'both address families and the resolved region belong to the API node');
    for (const [family, value, key] of [['v4',agent.metrics.public_ipv4],['v6',agent.metrics.public_ipv6,'Enter'],['v4',agent.metrics.public_ipv4,'Space']]) {
      const control = `(${visibleEndpoint}).querySelector('button[data-ip-family=${family}]')`;
      assert.equal(await evaluate(page, `${control}.querySelector('.nm-ip-value').textContent`),value);
      assert.ok(await evaluate(page, `${control}.getAttribute('aria-label').includes('点击复制') && !(${visibleEndpoint}).querySelector('svg, .nm-copy')`));
      assert.ok(await evaluate(page, "document.documentElement.scrollWidth<=innerWidth+1"));
      await evaluate(page, "document.querySelectorAll('.a-toast [aria-label=关闭通知]').forEach(button=>button.click())");
      if (key) {
        await evaluate(page, `${control}.focus()`);
        const params = {key:key === 'Space' ? ' ' : key, code:key, windowsVirtualKeyCode:key === 'Space' ? 32 : 13};
        const text = key === 'Space' ? ' ' : '\r';
        await call('Input.dispatchKeyEvent',{...params,type:'keyDown',text,unmodifiedText:text},page);
        await call('Input.dispatchKeyEvent',{...params,type:'keyUp'},page);
        assert.ok(await evaluate(page, `document.activeElement===${control}`), 'native address control retains keyboard focus');
      } else {
        const point = await evaluate(page, `(() => {const value=${control}.querySelector('.nm-ip-value');value.scrollIntoView({block:'center'});const r=value.getBoundingClientRect();return {x:r.x+r.width/2,y:r.y+r.height/2}})()`);
        await call('Input.dispatchMouseEvent',{...point,type:'mousePressed',button:'left',clickCount:1},page);
        await call('Input.dispatchMouseEvent',{...point,type:'mouseReleased',button:'left',clickCount:1},page);
      }
      await wait(page,`document.querySelector('.a-toast-region').textContent.includes('${family === 'v4' ? 'IPv4' : 'IPv6'} 已复制')`);
      const clipboard = await call('Runtime.evaluate', {expression:'navigator.clipboard.readText()',awaitPromise:true,returnByValue:true,userGesture:true},page);
      assert.equal(clipboard.result.value,value,`${mode}: ${key || 'click'} writes the exact ${family} address to the real clipboard`);
    }
  };
  const captureAddresses = async label => {
    await evaluate(page, `(() => {const input=document.querySelector('.a-probe-toolbar [name=search]');input.value=${JSON.stringify(agentID)};input.dispatchEvent(new Event('input',{bubbles:true}));document.querySelectorAll('.a-toast [aria-label=关闭通知]').forEach(button=>button.click());})()`);
    await wait(page, "[...document.querySelectorAll('[data-ip-stack=dual]')].filter(el=>el.getClientRects().length && el.offsetWidth).length===1 && !document.querySelector('.a-toast,.a-motion-tail') && [...document.querySelectorAll('.a-probe-flag img')].every(image=>image.complete)");
    await screenshot(page,label);
    await evaluate(page, "(() => {const input=document.querySelector('.a-probe-toolbar [name=search]');input.value='';input.dispatchEvent(new Event('input',{bubbles:true}));})()");
  };
  await checkAddresses();
  await checkNodeAddress({ page, fixture, evaluate, wait, screenshot, api, identity, record, mode, call });
  const nodeCard = `.a-node-card[data-agent-id="${agentID}"]`;
  const regionSettings = `dialog[open][aria-label="节点设置"]:has(form[data-node-settings-form="${agentID}"])`;
  const openNodeSettings = async () => {
    await click('节点设置', nodeCard);
    // The monitor first reads the selected node's detail projection. A shell
    // or a different node's dialog does not mean this form is ready.
    const tab = `${regionSettings} [data-ns-tab=node]:enabled`;
    await wait(page, `document.querySelector('${tab}')?.checkVisibility()`);
    await evaluate(page, `document.querySelector('${tab}').click()`);
    await wait(page, `document.querySelector('${tab}[aria-selected=true]') && document.querySelector('${regionSettings} [name=region_mode]')?.checkVisibility()`);
  };
  await openNodeSettings();
  await evaluate(page, "document.querySelector('dialog[open] [aria-controls=ns-region-picker]').click()");
  await wait(page, "document.querySelector('dialog[open] [data-region-choice=JP]')?.checkVisibility()");
  assert.ok(await evaluate(page, "[...document.querySelectorAll('dialog[open] .ns-region-options button')].every(button=>!button.textContent.includes('√')&&!button.textContent.includes('✓'))"));
  assert.ok(await evaluate(page, "getComputedStyle(document.querySelector('dialog[open] [data-region-choice=JP] .a-probe-flag'),'::after').borderTopWidth==='1px'"), 'white flag fields keep a visible frame');
  await screenshot(page,'analytics-region-picker');
  await evaluate(page, "(() => {const input=document.querySelector('dialog[open] [name=region_search]');input.value='Germany';input.dispatchEvent(new Event('input',{bubbles:true}));})()");
  assert.equal(await evaluate(page, "document.querySelectorAll('dialog[open] [data-region-choice]').length"),1);
  await evaluate(page, "document.querySelector('dialog[open] [data-region-choice=DE]').click()");
  await evaluate(page, `window.__regionFetch=window.fetch;window.__regionFail=true;window.fetch=(url,options)=>window.__regionFail&&String(url).endsWith(${JSON.stringify('/agents/'+agentID+'/region')})&&options?.method==='PUT'?(window.__regionFail=false,Promise.resolve(new Response(JSON.stringify({error:'地区保存测试失败'}),{status:503,headers:{'Content-Type':'application/json'}}))):window.__regionFetch(url,options)`);
  await click('保存更改', regionSettings);
  await wait(page, "!document.querySelector('[aria-busy=true]') && [...document.querySelectorAll('dialog[open] .a-toast.error')].some(item=>item.textContent.includes('地区保存测试失败'))");
  assert.equal((await api(page,identity,'GET','/agents')).find(agent=>agent.id===agentID).labels.region_code,'JP','failed manual region save preserves confirmed server value');
  assert.ok(await evaluate(page, "document.querySelector('dialog[open] [data-region-choice=DE]').getAttribute('aria-pressed')==='true'"));
  await click('保存更改', regionSettings);
  await wait(page, `!document.querySelector('[aria-busy=true]') && !!document.querySelector('${nodeCard} .a-probe-flag[data-region-code=DE]')`);
  await click('关闭', '.ns-footer');
  await wait(page, "!document.querySelector('dialog[open]')");
  assert.equal((await api(page,identity,'GET','/agents')).find(agent=>agent.id===agentID).labels.region_code,'DE');
  await navigate('#traffic');await navigate('#node-settings');
  assert.ok(await evaluate(page, `!!document.querySelector('.a-node-card[data-agent-id="${agentID}"] .a-probe-flag[data-region-code=DE]')`),'manual region survives remount');
  await openNodeSettings();
  await evaluate(page, "(() => {const mode=document.querySelector('dialog[open] [name=region_mode]');mode.value='auto';mode.dispatchEvent(new Event('change',{bubbles:true}));})()");
  await click('保存更改', regionSettings);
  await wait(page, "!document.querySelector('[aria-busy=true]') && document.querySelector('dialog[open] .ns-footer button:last-child')?.disabled");
  assert.ok(!(await api(page,identity,'GET','/agents')).find(agent=>agent.id===agentID).labels?.region_code,'automatic mode clears only manual override');
  await click('关闭', '.ns-footer');
  await wait(page, "!document.querySelector('dialog[open]')");
  await api(page,identity,'PUT',`/agents/${agentID}/region`,{country_code:'JP'});
  await navigate('#traffic');await navigate('#node-settings');
  await evaluate(page, "window.fetch=window.__regionFetch;delete window.__regionFetch;delete window.__regionFail");
  await captureAddresses('analytics-dual-stack-cards');await click('列表','.a-main');
  await wait(page,"!!document.querySelector('.nm-list') && !document.querySelector('[aria-busy=true]')");
  await checkAddresses();
  await captureAddresses('analytics-dual-stack-list');
  record(`${mode}: dual-stack cards/list retain both API addresses and copy the exact IP by clicking the row or pressing Enter or Space`);
  await evaluate(page, `(() => { const image=document.querySelector('.a-probe-flag[data-region-code="JP"] img'); if(image) image.dispatchEvent(new Event('error')); })()`);
  assert.equal(await evaluate(page,"document.querySelector('.a-probe-flag[data-region-code=JP]').textContent"),'JP','flag failure keeps a readable region fallback');
  assert.ok(await evaluate(page,"!document.querySelector('.a-main input[type=checkbox], .a-probe-summary, .a-main h1')"));await screenshot(page,'analytics-probe-list');
  assert.equal((await api(page,identity,'GET','/preferences/node-view')).view,'list');
  await navigate('#traffic');await navigate('#node-settings');
  assert.ok(await evaluate(page,"!!document.querySelector('.nm-list')"),'account layout restored after route remount');
  await evaluate(page,`window.__viewFetch=window.fetch;window.fetch=(url,options)=>String(url).includes('/preferences/node-view')&&options?.method==='PUT'?Promise.resolve(new Response(JSON.stringify({error:'布局保存测试失败'}),{status:503,headers:{'Content-Type':'application/json'}})):window.__viewFetch(url,options)`);
  await click('卡片','.a-main');await wait(page,"!document.querySelector('[aria-busy=true]') && document.querySelector('.a-toast.error')?.textContent");
  assert.ok(await evaluate(page,"!!document.querySelector('.nm-list')"),'failed save retains confirmed layout');
  assert.equal((await api(page,identity,'GET','/preferences/node-view')).view,'list');
  await evaluate(page,"window.fetch=window.__viewFetch;delete window.__viewFetch");
  const preference=await api(page,identity,'GET','/preferences/node-view');
  await api(page,identity,'PUT','/preferences/node-view',{view:'cards',revision:preference.revision});
  await click('卡片','.a-main');await wait(page,"!!document.querySelector('.nm-grid') && !document.querySelector('[aria-busy=true]')");
  assert.equal((await api(page,identity,'GET','/preferences/node-view')).revision,preference.revision+1,'stale UI write cannot overwrite concurrent account preference');
  await click('列表','.a-main');await wait(page,"!!document.querySelector('.nm-list') && !document.querySelector('[aria-busy=true]')");
  await click('卡片','.a-main');await wait(page,"!!document.querySelector('.nm-grid') && !document.querySelector('[aria-busy=true]')");
  await click('批量操作','.a-main');
  await wait(page, "!!document.querySelector('dialog[open] form [name=action]')");
  assert.ok(await evaluate(page, "!document.querySelector('.a-main input[type=checkbox],.a-probe-batch')"));
  await click('全选', 'dialog[open]');
  assert.ok(await evaluate(page, "[...document.querySelectorAll('dialog[open] input[type=checkbox]:not(:disabled)')].every(input=>input.checked)"));
  await evaluate(page, "document.querySelector('dialog[open] input[type=checkbox]:checked').click()");
  assert.ok(await evaluate(page, "[...document.querySelectorAll('dialog[open] button')].some(button=>button.textContent==='全选')"));
  await screenshot(page,'analytics-batch-partial-selection');
  await click('全选', 'dialog[open]'); await click('取消全选', 'dialog[open]');
  assert.equal(await evaluate(page, "document.querySelectorAll('dialog[open] input[type=checkbox]:checked').length"), 0);
  await evaluate(page, "document.querySelector('dialog[open] [aria-label=关闭]').click()");
  assert.equal(await evaluate(page,"document.querySelectorAll('.a-main input[type=checkbox]').length"),0);
  await click('添加节点','.a-top');
  await wait(page,"!!document.querySelector('dialog[open] [name=name]') && !document.querySelector('[aria-busy=true]')");await screenshot(page,'analytics-enrollment');
  await evaluate(page,"(()=>{const form=document.querySelector('dialog[open] form');form.elements.name.value='独立主题添加验证';form.requestSubmit()})()");
  await wait(page,"[...document.querySelectorAll('dialog[open] h2')].some(title=>title.textContent==='QAgent 安装命令') && !document.querySelector('[aria-busy=true]')");
  const token=(await api(page,identity,'GET','/enrollment-tokens')).find(token=>token.name==='独立主题添加验证');assert.ok(token?.id);
  assert.ok(await evaluate(page,"[...document.querySelectorAll('dialog[open] pre')].some(item=>item.textContent.includes('/install-agent.sh')&&item.textContent.includes('X-QControlHub-Enrollment'))"));
  await close();await api(page,identity,'DELETE',`/enrollment-tokens/${token.id}`,undefined,204);
  await openNodeSettings();
  await wait(page, `document.querySelector('${regionSettings} [name=name]:enabled')?.checkVisibility()`);
  await evaluate(page, `(()=>{const form=document.querySelector('${regionSettings} [name=name]').form;form.elements.name.value='主题工作流节点';form.requestSubmit()})()`);
  await wait(page,"!document.querySelector('[aria-busy=true]') && document.querySelector('.a-main').textContent.includes('主题工作流节点')");
  assert.equal((await api(page,identity,'GET','/agents')).find(agent=>agent.id===agentID).name,'主题工作流节点');
  await wait(page,"!!document.querySelector('.a-toast') && !document.getAnimations().some(animation=>animation.id==='analytics-feedback')");
  assert.ok(await evaluate(page,"(()=>{const region=document.querySelector('.a-toast-region'),toast=region.querySelector('.a-toast'),box=toast.getBoundingClientRect(),control=toast.querySelector('button'),point=control.getBoundingClientRect();return region.matches(':popover-open')&&region.closest('dialog')?.open&&box.right<=innerWidth&&box.top>=0&&document.elementFromPoint(point.left+point.width/2,point.top+point.height/2)?.closest('.a-toast')===toast&&!document.querySelector('.a-main > .a-notice')&&!toast.textContent.includes('√')})()"),'notifications stay above the real modal, right aligned, interactive and without a checkmark');
  await screenshot(page,'analytics-notification-modal');
  await evaluate(page,"document.querySelector('.a-toast [aria-label=关闭通知]').click()");

  await screenshot(page,'analytics-node-settings');await evaluate(page,"document.querySelector('dialog[open] [data-ns-tab=maintenance]').click()");await click('查看指标历史');await wait(page,"[...document.querySelectorAll('dialog[open] h2')].some(title=>title.textContent.includes('指标历史')) && !document.querySelector('[aria-busy=true]')");await close();
  await close(); await navigate('#my-quota');
  await evaluate(page,`document.querySelector(${JSON.stringify('[data-sharing-agent="'+agentID+'"]')}).click()`);
  await wait(page,"[...document.querySelectorAll('dialog[open] h2')].some(title=>title.textContent==='共享设置') && !document.querySelector('[aria-busy=true]')");await click('添加用户');
  await evaluate(page,"(()=>{const form=document.querySelector('dialog[open] form');form.querySelector('[name=username]').value='alice';form.querySelector('[name=ports]').value='23450-23451';form.querySelector('[name=limit_gib]').value='1';form.querySelector('[name=engines]').checked=true;form.querySelector('[name=proxy_mode][value=nginx]').checked=true;form.querySelector('[name=proxy_mode][value=caddy]').checked=true;form.requestSubmit()})()");
  await wait(page,"document.querySelector('.a-toast-region')?.textContent.includes('共享设置已保存') && !document.querySelector('[aria-busy=true]')");
  const sharing=await api(page,identity,'GET',`/agents/${agentID}/sharing`);assert.deepEqual(sharing.shares[0].ports,[23450,23451]);assert.equal(sharing.shares[0].status,'pending');assert.deepEqual(sharing.shares[0].proxy_ingresses.map(g=>g.mode).sort(),['caddy','nginx']);assert.ok(sharing.shares[0].proxy_ingresses.every(g=>g.scope==='type'&&!('port' in g)));
  assert.ok(await evaluate(page,"document.querySelector('dialog[open] button[type=submit]').disabled"),'saved sharing has no pending submission');
  await evaluate(page,"document.querySelector('dialog[open] details').open=true");
  assert.ok(await evaluate(page,"!document.querySelector('dialog[open] [name=proxy_port]') && document.querySelectorAll('dialog[open] [name=proxy_mode]:checked').length===2"));
  await screenshot(page,'analytics-node-sharing-types');
  await inspectProxyDialog('node-sharing');
  await evaluate(page,"document.querySelector('dialog[open] [aria-label=关闭]').click()");
  await wait(page,"!document.querySelector('dialog[open]')");
  assert.ok(await evaluate(page,"!document.querySelector('dialog[open]')"),'closing saved sharing does not ask to save again');
  await screenshot(page,'analytics-node-sharing');
  await evaluate(page,"location.hash='#users'");
  await wait(page,"document.querySelector('.a-top h1')?.textContent==='用户管理' && !document.querySelector('[aria-busy=true]')");
  await evaluate(page,"[...[...document.querySelectorAll('tbody tr')].find(row=>row.cells[0].querySelector('strong')?.textContent==='alice').querySelectorAll('button')].find(button=>button.textContent==='共享资源').click()");
  await wait(page,"!!document.querySelector('dialog[open] [data-label],dialog[open] tbody') && !document.querySelector('[aria-busy=true]')");
  await evaluate(page,`[...document.querySelectorAll('dialog[open] tbody tr')].find(row=>(row.cells[0]?.querySelector('.a-probe-name strong')?.textContent ?? row.cells[0]?.textContent)===${JSON.stringify(sharing.shares[0].agent_name)}).querySelector('button').click()`);
  await wait(page,"document.querySelectorAll('dialog[open] [name=proxy_mode]:checked').length===2");
  await evaluate(page,"document.querySelector('dialog[open] details').open=true");
  await screenshot(page,'analytics-user-sharing-types');
  await inspectProxyDialog('user-sharing');
  await evaluate(page,"document.querySelector('dialog[open] [name=proxy_mode][value=nginx]').click();document.querySelector('dialog[open] form').requestSubmit()");
  await wait(page,"!document.querySelector('dialog[open] form') && !document.querySelector('[aria-busy=true]')");
  const typeChange=await api(page,identity,'GET',`/agents/${agentID}/sharing`);
  assert.deepEqual(typeChange.shares[0].proxy_ingresses.map(g=>g.mode),['caddy']);
  await close();await api(page,identity,'PUT',`/agents/${agentID}/sharing`,{revision:typeChange.revision,shares:[]});
  await navigate(`#live-config?agent=${agentID}&engine=mihomo&view=objects`);
  await wait(page,"document.querySelector('.a-inbound-inventory .a-card-head > button')?.checkVisibility()");
  await click('添加入站','.a-inbound-inventory');
  await wait(page,"!!document.querySelector('dialog[open] [name=tag]') && !document.querySelector('[aria-busy=true]')");await screenshot(page,'analytics-inbound-editor');
  await evaluate(page,"(()=>{const form=document.querySelector('dialog[open] [name=tag]').form;form.elements.tag.value='theme-inbound';form.elements.port.value='23477';form.requestSubmit()})()");
  await confirmDeploy();
  await wait(page,"!document.querySelector('[aria-busy=true]') && document.querySelector('.a-main').textContent.includes('theme-inbound')");
  const workspace=await api(page,identity,'GET',`/agents/${agentID}/configs/mihomo/workspace`);assert.ok(workspace.inbounds.some(input=>input.tag==='theme-inbound'&&input.port===23477));assert.ok(workspace.config?.version);await close();
  for(const task of (await api(page,identity,'GET',`/tasks?agent_id=${agentID}&limit=100`)).filter(task=>['pending','running'].includes(task.status)))await api(page,identity,'DELETE',`/tasks/${task.id}`,undefined,204);
  await click('源码','.a-live-view');await click('编辑源码','.a-main');await wait(page,"!!document.querySelector('dialog[open] [name=content]') && !document.querySelector('dialog[open] [aria-busy=true]')");await screenshot(page,'analytics-config-files');
  await api(page,identity,'PUT',`/agents/${agentID}/configs/mihomo`,{name:workspace.config.name,description:workspace.config.description,content:workspace.config.content,version:workspace.config.version});
  await evaluate(page,"document.querySelector('dialog[open] [name=content]').form.requestSubmit()");
  await confirmDeploy(false);
  await wait(page,"!document.querySelector('[aria-busy=true]') && [...document.querySelectorAll('dialog[open] .a-toast.error')].some(item=>item.textContent)");
  assert.ok(await evaluate(page,"!!document.querySelector('dialog[open] [name=content]')?.value"),'a stale save preserves the editor and draft');
  assert.equal((await api(page,identity,'GET',`/agents/${agentID}/configs/mihomo/workspace`)).config.version,workspace.config.version+1);
  // A conflicting write freezes the source form until the operator has
  // reconciled its revision. Closing the preview does not reset that guard.
  const reconcile = await evaluate(page, `[...document.querySelectorAll('dialog[open] button')].find(button=>['核对最新配置并保留草稿','核对保存结果','重新读取配置'].includes(button.textContent))?.textContent`);
  assert.ok(reconcile, 'a stale source revision offers recovery before resubmitting');
  await click(reconcile);
  await wait(page, `document.querySelectorAll('dialog[open]').length===2`);
  await click('核对保存结果', 'dialog[open]:last-of-type');
  await wait(page, `document.querySelectorAll('dialog[open]').length===1 && !document.querySelector('[aria-busy=true]') && !document.querySelector('dialog[open] [type=submit]').disabled`);
  await close();await click('源码','.a-live-view');await click('编辑源码','.a-main');await wait(page,"!!document.querySelector('dialog[open] [name=content]') && !document.querySelector('[aria-busy=true]')");
  await evaluate(page,"document.querySelector('dialog[open] [name=content]').form.requestSubmit()");
  await confirmDeploy();
  await wait(page,"!document.querySelector('[aria-busy=true]') && ![...document.querySelectorAll('dialog[open] h2')].some(title=>title.textContent==='编辑配置源码')");
  assert.equal((await api(page,identity,'GET',`/agents/${agentID}/configs/mihomo/workspace`)).config.version,workspace.config.version+2);
  // Exercise the saved target state separately from actual deployment: queued
  // deployment must not claim a listener was stopped on the remote Agent.
  const cancelPending = async () => {
    for (const task of (await api(page,identity,'GET',`/tasks?agent_id=${agentID}&limit=100`)).filter(task=>['pending','running'].includes(task.status))) await api(page,identity,'DELETE',`/tasks/${task.id}`,undefined,204);
  };
  await cancelPending();
  await click('可视化','.a-live-view');
  await evaluate(page,"(()=>{const row=[...document.querySelectorAll('.a-main tr')].find(row=>row.textContent.includes('theme-inbound'));[...row.querySelectorAll('button')].find(button=>button.textContent==='更多').click()})()");
  await click('访问限制','.a-action-menu:popover-open');
  await wait(page,"!!document.querySelector('dialog[open] [name=block_mainland_destination]') && !document.querySelector('[aria-busy=true]')");
  assert.ok(await evaluate(page,"document.querySelector('dialog[open]').textContent.includes('主实例')"),'inbound policy identifies the actual instance');
  await evaluate(page,"(()=>{const input=document.querySelector('dialog[open] [name=block_mainland_destination]');globalThis.__policyInput=input;globalThis.__policyChecked=input.checked;input.checked=!input.checked;input.dispatchEvent(new Event('input',{bubbles:true}));input.focus();globalThis.__policyScroll=scrollY})()");
  await evaluate(page,"new Promise(resolve=>setTimeout(resolve,6500))");
  assert.ok(await evaluate(page,"globalThis.__policyInput===document.querySelector('dialog[open] [name=block_mainland_destination]') && globalThis.__policyInput.checked!==globalThis.__policyChecked && document.activeElement===globalThis.__policyInput && scrollY===globalThis.__policyScroll"),'continuous deployment polling preserves the real modal, draft, focus and scroll');
  await screenshot(page,'analytics-inbound-access-live');
  await evaluate(page,"(()=>{globalThis.__policyInput.checked=globalThis.__policyChecked;[...document.querySelectorAll('dialog[open] button')].find(button=>button.getAttribute('aria-label')==='关闭').click();delete globalThis.__policyInput;delete globalThis.__policyChecked;delete globalThis.__policyScroll})()");
  await wait(page,"!document.querySelector('dialog[open]')");
  for (const [enabled,label] of [[false,'停用'],[true,'启用']]) {
    await evaluate(page,`[...document.querySelectorAll('.a-inbound-inventory tr')].find(row=>row.textContent.includes('theme-inbound')).querySelectorAll('[data-column=操作] > .a-actions > button').forEach(button=>{if(button.textContent===${JSON.stringify(label)})button.click()})`);
    await wait(page,"!!document.querySelector('dialog[open] [name=intent]') && !document.querySelector('[aria-busy=true]')");
    await evaluate(page,"document.querySelector('dialog[open] [name=intent]').form.requestSubmit()");
    await confirmDeploy();
    await wait(page,"!document.querySelector('[aria-busy=true]') && ![...document.querySelectorAll('dialog[open] h2')].some(title=>/^(启用|停用)入站$/.test(title.textContent))");
    const updated=await api(page,identity,'GET',`/agents/${agentID}/configs/mihomo/workspace`);
    const object=updated.managed_objects.find(item=>item.tag==='theme-inbound');
    assert.equal(object.enabled,enabled);
    assert.equal(updated.config.content,workspace.config.content,'target state must retain complete source');
    assert.ok(updated.management.disabled.some(item=>item.tag==='theme-inbound')===!enabled);
    await close();
    await evaluate(page,"document.querySelectorAll('.a-toast [aria-label=关闭通知]').forEach(button=>button.click())");
    await wait(page,"!document.querySelector('.a-motion-tail') && !document.getAnimations().some(animation=>animation.id?.startsWith('analytics-'))");
    assert.ok(await evaluate(page,`(() => {
      const cells=[...document.querySelectorAll('.a-port-list tbody td[data-label="端口"]')];
      return document.documentElement.scrollWidth<=innerWidth+1 && cells.length>0 && cells.every(cell=>{
        const range=document.createRange();range.selectNodeContents(cell);
        const lines=range.getClientRects(),box=cell.getBoundingClientRect();
        return lines.length===1 && lines[0].left>=box.left-1 && lines[0].right<=box.right+1;
      });
    })()`),"inbound port values fit on one line inside their cells");
    await screenshot(page,enabled?'analytics-port-enabled-target':'analytics-port-disabled-target');
    await cancelPending();
  }
  await click('添加出站','.a-main');
  await wait(page,"!!document.querySelector('dialog[open] [name=fragment]')");
  await evaluate(page,"(()=>{const mode=document.querySelector('dialog[open] [data-outbound-mode]');mode.value='json';mode.dispatchEvent(new Event('change',{bubbles:true}));const input=document.querySelector('dialog[open] [name=fragment]');input.value='name: unused-exit\\ntype: http\\nserver: 127.0.0.1\\nport: 443\\n';input.form.requestSubmit()})()");
  await confirmDeploy();
  await wait(page,"!document.querySelector('[aria-busy=true]') && document.querySelector('.a-main').textContent.includes('unused-exit')");
  await close();await cancelPending();
  const exitWorkspace=await api(page,identity,'GET',`/agents/${agentID}/configs/mihomo/workspace`);
  assert.ok(exitWorkspace.managed_objects.some(item=>!item.inbound&&item.tag==='unused-exit'));
  await click('删除','.a-outbound-inventory tr:has([data-column="名称"] [title="unused-exit"])');
  await wait(page,"[...document.querySelectorAll('dialog[open] h2')].some(title=>title.textContent==='删除出站') && !!document.querySelector('dialog[open] [name=intent]')");
  await evaluate(page,"document.querySelector('dialog[open] [name=intent]').form.requestSubmit()");
  await confirmDeploy();
  await wait(page,"!document.querySelector('[aria-busy=true]') && !document.querySelector('.a-main').textContent.includes('unused-exit')");
  await close();await cancelPending();
  const removedExit=await api(page,identity,'GET',`/agents/${agentID}/configs/mihomo/workspace`);
  assert.ok(removedExit.inbounds.some(item=>item.tag==='theme-inbound'&&item.port===23477));
  assert.ok(!removedExit.managed_objects.some(item=>item.tag==='unused-exit'));
  await navigate('#client-access');
  await evaluate(page, `(() => {
    const toggle = document.querySelector('.a-access-toolbar .a-observation-filter-toggle[aria-expanded=false]');
    if (toggle?.checkVisibility()) toggle.click();
  })()`);
  const openClientMenu = () => evaluate(page, `document.querySelector('tr.a-access-row[data-client-agent="${agentID}"] .a-row-more').click()`);
  await evaluate(page,`(()=>{const select=document.querySelector('.a-filterbar [name=agent]');select.value=${JSON.stringify(agentID)};select.dispatchEvent(new Event('change',{bubbles:true}))})()`);
  await openClientMenu();
  await click('修改显示参数','.a-action-menu:popover-open');
  await wait(page,"!!document.querySelector('dialog[open] [name=name]')");
  await evaluate(page,"(()=>{const form=document.querySelector('dialog[open] [name=name]').form;form.elements.name.value='主题接入名称';form.requestSubmit()})()");
  await wait(page,"!document.querySelector('[aria-busy=true]') && document.querySelector('.a-main').textContent.includes('主题接入名称')");
  assert.ok((await api(page,identity,'GET','/client-access')).find(entry=>entry.agent_id===agentID).profiles.some(item=>item.client_name==='主题接入名称'));
  const authorizedClients=await api(page,identity,'GET','/client-access');
  const readClipboard=async()=>{const result=await call('Runtime.evaluate',{expression:'navigator.clipboard.readText()',awaitPromise:true,returnByValue:true,userGesture:true},page);return result.result.value;};
  const nodeProfiles = authorizedClients.filter(entry => entry.agent_id === agentID).flatMap(entry => entry.profiles);
  await click('按节点', '.a-access-group-control');
  const groupRow = `tr.a-access-group-row[data-client-agent="${agentID}"]`;
  assert.ok(await evaluate(page, `!!document.querySelector('${groupRow}')`), 'group for the selected node is missing');
  if (nodeProfiles.length === 1) {
    // A single-profile group has no group-copy button. Use its selection action.
    await evaluate(page, `document.querySelector('tr.a-access-row[data-client-agent="${agentID}"] .a-access-check').click()`);
    await click('复制所选', '.a-access-batch-bar');
  } else {
    await click('复制本组', groupRow);
  }
  await wait(page, "!document.querySelector('[aria-busy=true]')");
  const nodeClipboard = await readClipboard();
  for (const item of nodeProfiles) assert.ok(nodeClipboard.includes(item.profile.uri), 'real API node batch omitted a profile');
  await evaluate(page,"(() => {const input=document.querySelector('input[name=search]');input.value='no-visible-client';input.dispatchEvent(new Event('input',{bubbles:true}));})()");
  await click('复制全部节点','.a-top');await wait(page,"!document.querySelector('[aria-busy=true]')");
  const allClipboard=await readClipboard();
  for(const entry of authorizedClients)for(const item of entry.profiles)assert.ok(allClipboard.includes(item.profile.uri),'real API all batch was narrowed by filters');
  await evaluate(page,"(() => {const input=document.querySelector('input[name=search]');input.value='';input.dispatchEvent(new Event('input',{bubbles:true}));})()");
  await openClientMenu();
  await click('参数详情','.a-action-menu:popover-open');await wait(page,"[...document.querySelectorAll('dialog[open] h2')].some(title=>title.textContent.includes('参数详情'))");await screenshot(page,'analytics-client-details');await close();
  const policies=(await api(page,identity,'GET','/traffic-policies')).filter(policy=>policy.agent_id===agentID);assert.ok(policies.length);
  await navigate('#traffic');await click('批量操作','.a-main');
  await wait(page,"[...document.querySelectorAll('dialog[open] h2')].some(title=>title.textContent==='流量批量操作')");
  await evaluate(page,"document.querySelector('dialog[open] [name=select-all]').click()");
  assert.ok(await evaluate(page,"(() => { const inputs=[...document.querySelectorAll('dialog[open] input[type=checkbox]')].filter(input=>input.name!=='select-all'&&!input.name.startsWith('patch:'));return inputs.length>0&&inputs.every(input=>input.checked); })()"));
  await evaluate(page,"document.querySelector('dialog[open] [name=select-all]').click()");
  await evaluate(page,`(()=>{const choice=document.querySelector('dialog[open] [name="${policies[0].id}"]');choice.checked=true;choice.dispatchEvent(new Event('change',{bubbles:true}));choice.form.requestSubmit()})()`);
  await wait(page,"[...document.querySelectorAll('dialog[open] h2')].some(title=>title.textContent==='清零当前周期')");await click('清零当前周期');
  await wait(page,"!document.querySelector('[aria-busy=true]') && (!!document.querySelector('dialog[open] tbody tr') || [...document.querySelectorAll('dialog[open] .a-toast.error')].some(item=>item.textContent))");
  assert.ok(await evaluate(page,"!!document.querySelector('dialog[open] tbody tr') && document.querySelector('dialog[open]').textContent.includes('成功')"),await evaluate(page,"document.querySelector('dialog[open]')?.textContent"));
  await screenshot(page,'analytics-traffic-batch');await close();
  await navigate(`#live-config?agent=${fixture.analyticsXray}&engine=xray&view=objects`);
  await wait(page,"[...document.querySelectorAll('.a-port-list td[data-column=操作] > .a-actions > button')].some(button=>button.textContent==='出站' && button.checkVisibility())");
  await click('出站','.a-port-list');await click('添加并绑定');
  await wait(page,"!!document.querySelector('dialog[open] [name=fragment]') && !document.querySelector('[aria-busy=true]')");
  await wait(page,"document.querySelector('dialog[open] [data-outbound-protocol]')?.value==='direct' && document.querySelector('dialog[open] [name=fragment]')?.value.includes('freedom') && document.querySelector('dialog[open] [name=fragment]').readOnly && !document.querySelector('[aria-busy=true]')");
  await evaluate(page,"document.querySelector('dialog[open] [name=fragment]').form.requestSubmit()");
  await wait(page,"[...document.querySelectorAll('dialog[open] h2')].some(item=>item.textContent==='部署并重启')");await click('部署并重启');
  await wait(page,"!document.querySelector('[aria-busy=true]') && [...document.querySelectorAll('dialog[open] h2')].some(item=>item.textContent==='任务详情')");await close();
  const xray=await api(page,identity,'GET',`/agents/${fixture.analyticsXray}/configs/xray/workspace`);
  const document=JSON.parse(xray.config.content);assert.ok(document.outbounds.some(item=>item.tag==='exit-23479'));assert.ok(document.routing.rules.some(item=>item.inboundTag?.includes('theme-xray')&&item.outboundTag==='exit-23479'));
  for(const task of (await api(page,identity,'GET',`/tasks?agent_id=${fixture.analyticsXray}&limit=100`)).filter(task=>['pending','running'].includes(task.status)))await api(page,identity,'DELETE',`/tasks/${task.id}`,undefined,204);
  await click('源码','.a-live-view');await click('编辑源码','.a-main');await wait(page,"!!document.querySelector('dialog[open] [name=content]') && !document.querySelector('[aria-busy=true]')");
  assert.ok(await evaluate(page,"!document.querySelector('dialog[open] [name=file]') && document.querySelector('dialog[open] [name=content]').value.includes('inbounds') && document.querySelector('dialog[open] [name=content]').value.includes('outbounds')"));await screenshot(page,'analytics-xray-files');
  await evaluate(page,"document.querySelector('dialog[open] [name=content]').form.requestSubmit()");
  await confirmDeploy();
  await wait(page,"!document.querySelector('[aria-busy=true]') && ![...document.querySelectorAll('dialog[open] h2')].some(title=>title.textContent==='编辑配置源码')");
  assert.equal((await api(page,identity,'GET',`/agents/${fixture.analyticsXray}/configs/xray/workspace`)).config.version,xray.config.version+1);
  await navigate('#archive-config');record(`${mode}: analytics enrollment command, owner name save, revisioned pending share allocation, actual inbound generation/save/deployment task, configuration-file conflict/draft preservation and save/readback, and client display save/readback, traffic batch reset receipts, Xray outbound preset/binding and complete-source save and persistent port target enable/disable and unbound outbound add/delete passed`);
  // Filters query real endpoints without a confirmation button. Delay an old
  // response to exercise rapid changes and navigation during a pending query.
  await evaluate(page,"location.hash='#tasks'");
  await wait(page,"document.querySelector('.a-top h1')?.textContent==='任务' && !!document.querySelector('.a-auto-filter') && !document.querySelector('[aria-busy=true]')");
  assert.equal(await evaluate(page,"document.querySelectorAll('.a-auto-filter button[type=submit]').length"),0);
  await evaluate(page,`(() => {
    window.__queryFetch=window.fetch;window.__queryCalls=[];window.__oldQueryFinished=false;window.__oldQueryReady=false;
    window.fetch=async (url,options)=>{
      if(!String(url).includes('/tasks?'))return window.__queryFetch(url,options);
      window.__queryCalls.push(String(url));
      const response=await window.__queryFetch(url,options);
      if(String(url).includes('status=pending')) {
        const body=await response.text();window.__oldQueryReady=true;
        await new Promise(resolve=>setTimeout(resolve,700));window.__oldQueryFinished=true;
        return new Response(body,{status:response.status,headers:response.headers});
      }
      return response;
    };
    const select=document.querySelector('.a-auto-filter [name=status]');select.value='pending';select.dispatchEvent(new Event('change',{bubbles:true}));
  })()`);
  await wait(page,"window.__oldQueryReady");
  await evaluate(page,"const select=document.querySelector('.a-auto-filter [name=status]');select.value='failed';select.dispatchEvent(new Event('change',{bubbles:true}))");
  await wait(page,"window.__queryCalls.some(url=>url.includes('status=failed')) && !document.querySelector('[aria-busy=true]')");
  const resultIdentity="[...document.querySelectorAll('.a-main section tbody tr')].map(row=>({id:row.dataset.refreshKey,status:row.querySelector('[data-column=状态] .a-badge')?.textContent}))";
  const filtered=await evaluate(page,resultIdentity);
  assert.ok(filtered.length && filtered.every(row=>row.id && row.status==='失败'),'current filter shows identified failed task records');
  await wait(page,"window.__oldQueryFinished");
  assert.deepEqual(await evaluate(page,resultIdentity),filtered,'old query cannot replace current task identities or status');
  await evaluate(page,"window.fetch=window.__queryFetch;delete window.__queryFetch;delete window.__queryCalls;delete window.__oldQueryFinished;delete window.__oldQueryReady");
  await evaluate(page,"[...document.querySelectorAll('.a-auto-filter button')].find(button=>button.textContent==='重置').click()");
  await wait(page,"document.querySelector('.a-auto-filter [name=status]').value==='' && !document.querySelector('[aria-busy=true]')");
  assert.equal(await evaluate(page,"document.querySelector('.a-auto-filter [name=limit]').value"),'100');
  await screenshot(page,'analytics-automatic-task-filter');
  await evaluate(page,"location.hash='#core-logs'");
  await wait(page,"document.querySelector('.a-top h1')?.textContent==='日志' && !!document.querySelector('[data-log-filters]') && !document.querySelector('[aria-busy=true]')");
  assert.equal(await evaluate(page,"document.querySelectorAll('[data-log-filters] button[type=submit]').length"),0);
  await evaluate(page,"const input=document.querySelector('[data-log-filters] [name=q]');input.value='automatic filter';input.dispatchEvent(new Event('input',{bubbles:true}));location.hash='#archive-config'");
  await wait(page,"document.querySelector('.a-top h1')?.textContent==='配置档案' && !document.querySelector('[aria-busy=true]')");
  record(`${mode}: automatic query filters, removed confirmation controls, delayed response isolation and navigation with pending debounce passed`);

  await evaluate(page,"location.hash='#settings'");
  await wait(page,"!!document.querySelector('#panel-settings-form') && !document.querySelector('[aria-busy=true]')");
  assert.ok(!await evaluate(page,"[...document.querySelectorAll('button')].some(b=>b.textContent==='添加渠道')"),'panel settings do not contain notifications');
  assert.ok(!await evaluate(page,"/Webhook|通知渠道|通知规则|通知模板|投递记录/.test(document.querySelector('.a-main').textContent)"),'panel settings contain no notification configuration or status');
  await evaluate(page,"location.hash='#notifications'");
  await wait(page,"document.querySelector('.a-top h1')?.textContent==='通知' && [...document.querySelectorAll('button')].some(b=>b.textContent==='添加渠道') && !document.querySelector('[aria-busy=true]')");
  assert.ok(await evaluate(page,"document.querySelector('.a-main').textContent.includes('原有 Webhook 默认签名')"),'notification signing status belongs to the notification page');
  await click('添加渠道','.a-main');
  await wait(page,"!!document.querySelector('dialog[open] select[name=type]')");
  for (const [type, field] of [['telegram','chat_id'],['smtp','host'],['bark','device_key'],['ntfy','topic'],['gotify','token'],['webhook','url']]) {
    await evaluate(page,`(()=>{const d=document.querySelector('dialog[open]'),t=d.querySelector('select[name=type]');t.value=${JSON.stringify(type)};t.dispatchEvent(new Event('change',{bubbles:true}));})()`);
    assert.ok(await evaluate(page,`!!document.querySelector('dialog[open] [name=${field}]')`),`${type} fields are available`);
    assert.ok(!await evaluate(page,"document.querySelector('dialog[open]').textContent.includes('null')"),'hidden fields do not render null');
  }
  const notificationName=`Notification fixture ${mode}`;
  await evaluate(page,`(()=>{const f=document.querySelector('dialog[open] form');f.elements.name.value=${JSON.stringify(notificationName)};f.elements.enabled.checked=false;f.elements.url.value='https://example.invalid/isolated-notification';f.requestSubmit();})()`);
  await wait(page,`!document.querySelector('dialog[open]') && [...document.querySelectorAll('.a-channel-card strong')].some(c=>c.textContent===${JSON.stringify(notificationName)})`);
  const notificationConfig=(await api(page,identity,'GET','/settings/notifications')).configuration;
  const notificationChannel=notificationConfig.channels.find(c=>c.name===notificationName);
  assert.equal(notificationChannel.enabled,false);
  assert.ok(notificationChannel.configured.includes('url')&&!notificationChannel.secrets,'API retains target without exposing it');
  await evaluate(page, `document.querySelector('[data-panel-tab="templates"]').click()`);
  assert.ok(await evaluate(page, `document.querySelector('textarea[name=body]').checkVisibility()`), 'template body is immediately editable');
  await evaluate(page,"(()=>{const b=document.querySelector('textarea[name=body]');b.value='节点：{{agent}}\\n中文 <>& Unicode';b.dispatchEvent(new Event('input',{bubbles:true}));b.focus();b.setSelectionRange(2,5);})()");
  await click('刷新记录','.a-main');
  await wait(page,"!document.querySelector('[aria-busy=true]')");
  assert.equal(await evaluate(page,"document.querySelector('textarea[name=body]').selectionStart"),2);
  assert.ok(await evaluate(page,"document.querySelector('textarea[name=body]').value.includes('Unicode')"));
  await click('测试已保存模板','.a-main');
  await wait(page,"document.querySelector('.a-toast-region').textContent.includes('请先保存模板，再测试。')");
  await click('渲染预览','.a-main');
  await wait(page,"[...document.querySelectorAll('[role=status]')].some(p=>p.textContent.includes('脱敏示例')&&p.textContent.includes('示例节点'))");
  await click('保存模板','.a-main');
  await wait(page,"!document.querySelector('[aria-busy=true]')");
  assert.ok(Object.values((await api(page,identity,'GET','/settings/notifications')).configuration.templates).some(t=>t.body.includes('Unicode')),'template saved through API');
  assert.equal(await evaluate(page,"document.querySelector('select[name=template_test_channel]').options.length"),1,'disabled channels are not offered for template tests');
  await click('测试已保存模板','.a-main');
  await wait(page,"document.querySelector('.a-toast-region').textContent.includes('请选择测试渠道。')");
  await evaluate(page,"(()=>{const b=document.querySelector('textarea[name=body]');b.value='**长文本**\\n'+'abcdefghij'.repeat(200)+'\\n`'+'0123456789'.repeat(100)+'`';b.dispatchEvent(new Event('input',{bubbles:true}));})()");
  await click('渲染预览','.a-main');
  await wait(page,"[...document.querySelectorAll('.a-main [role=status]')].some(p=>p.textContent.includes('abcdefghij'))");
  assert.ok(await evaluate(page,"[...document.querySelectorAll('.a-main [role=status]')].filter(p=>p.textContent.includes('abcdefghij')).every(p=>p.scrollWidth<=p.clientWidth+1)"),'long Markdown preview stays readable without clipping');
  await evaluate(page,"(()=>{const b=document.querySelector('textarea[name=body]');b.value='未保存的并发草稿';b.dispatchEvent(new Event('input',{bubbles:true}));})()");
  const remoteNotifications=(await api(page,identity,'GET','/settings/notifications')).configuration;
  remoteNotifications.channels.find(c=>c.id===notificationChannel.id).name=notificationName+' refreshed';
  await api(page,identity,'PUT','/settings/notifications',remoteNotifications);
  await click('保存模板','.a-main');
  await wait(page,"!document.querySelector('[aria-busy=true]') && [...document.querySelectorAll('.a-toast.error')].some(item=>item.textContent.includes('通知配置已变化'))");
  assert.equal(await evaluate(page,"document.querySelector('textarea[name=body]').value"),'未保存的并发草稿','conflict preserves the draft');
  await click('刷新','.a-top');
  await wait(page,"[...document.querySelectorAll('dialog[open]')].some(d=>d.textContent.includes('载入最新配置'))");
  await click('取消');
  await wait(page,"!document.querySelector('dialog[open]') && [...document.querySelectorAll('.a-top button')].some(b=>b.textContent==='刷新' && !b.disabled)");
  assert.equal(await evaluate(page,"document.querySelector('textarea[name=body]').value"),'未保存的并发草稿','refresh cancellation preserves the draft');
  await click('刷新','.a-top');
  await wait(page,"[...document.querySelectorAll('dialog[open]')].some(d=>d.textContent.includes('载入最新配置'))");
  await click('刷新通知配置');
  await wait(page,`!document.querySelector('dialog[open]') && [...document.querySelectorAll('.a-channel-card strong')].some(c=>c.textContent===${JSON.stringify(notificationName+' refreshed')})`);
  assert.ok(await evaluate(page,"document.querySelector('textarea[name=body]').value.includes('Unicode')"),'explicit refresh loads the saved template and current channels');
  await screenshot(page,'analytics-notification-templates');
  record(`${mode}: notification dynamic fields, disabled channel save, redacted API, template preview/save, stale-save conflict and explicit refresh draft preservation passed`);
  await checkNotificationSettings({page,mode,evaluate,wait,screenshot,api,identity,call,record});
  await evaluate(page,"location.hash='#archive-config'");
  await wait(page,"document.querySelector('.a-top h1')?.textContent==='配置档案' && !document.querySelector('[aria-busy=true]')");

}

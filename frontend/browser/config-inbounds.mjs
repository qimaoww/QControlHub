import { testForwardChain } from './forward-chain.mjs';
import { toast } from './assertions.mjs';
import { formatConfigContent } from "../modules/code-format.js";
import { assert, pause, waitFor, createConfigFixture as fixture } from './config-fixture.mjs';
import { testConfigOutboundsRuntime } from './config-outbounds.mjs';
import { testCommonConfigRuntime } from './config-common.mjs';
import { testWireGuardConfigRuntime } from './config-wireguard.mjs';
import { testPresetFieldLayoutRuntime } from './preset-layout.mjs';

const editor = () => [...document.querySelectorAll('dialog[open] form')].at(-1);
const ready = () => waitFor(() => editor()?.elements.tag && !document.querySelector('[aria-busy=true]'), 'actual analytics inbound editor did not load');
const close = test => test.topDialog()?.querySelector('[aria-label="关闭"]').click();
const versions = {
  mihomo: ['Mihomo Meta v1.19.34 linux amd64', 'v1.19.34'],
  'sing-box': ['sing-box version 1.14.4', 'v1.14.4'],
  xray: ['Xray 26.2.6 (Xray, Penetrates Everything.) 5a229d1', 'v26.2.6'],
  'ss-rust': ['shadowsocks 1.25.0', 'v1.25.0'],
};

export async function testConfigInboundVersions(previewEngine) {
  for (const [engine, [runtimeVersion, expectedVersion]] of Object.entries(versions)) {
    if (previewEngine && engine !== previewEngine) continue;
    const test = await fixture(engine, {runtimeVersion});
    test.click('modify');
    await ready();
    assert(document.querySelector('.a-inbound-dialog > .a-dialog-head > .a-badge')?.textContent === `${engine} ${expectedVersion}`,
      '入站配置弹窗仍然显示原始构建串');
    if (!previewEngine) test.dispose();
  }
}

// This journey uses the production UI and authorized PostgreSQL-backed API.
export async function testNativeInboundWorkspaceBrowser({page, mode, agent, identity, evaluate, wait, api, call, screenshot, record}) {
  const base = `/agents/${agent}/configs/xray`;
  const read = () => api(page, identity, 'GET', `${base}/workspace`);
  const run = expression => evaluate(page, expression);
  const until = expression => wait(page, expression);
  const route = `#live-config?agent=${agent}&engine=xray`;
  const rows = "[...document.querySelectorAll('.a-port-list tbody tr')]";
  const row = tag => `${rows}.find(row=>row.cells[1].textContent.startsWith(${JSON.stringify(tag)}))`;
  const dialog = "[...document.querySelectorAll('dialog[open]')].at(-1)";
  const form = `(${dialog}?.querySelector('form'))`;
  const click = (label, within = dialog) => run(`[...${within}.querySelectorAll('button')].find(button=>button.textContent===${JSON.stringify(label)}).click()`);
  const dismiss = () => run(`${dialog}.querySelector('[aria-label="关闭"]').click()`);
  async function rowActions(target) {
    const direct = await run(`[...${target}.querySelectorAll('[data-column=操作] > .a-actions > button:not(.a-row-more)')].map(button => button.textContent)`);
    const hasMenu = await run(`!!${target}.querySelector('.a-row-more')`);
    if (!hasMenu) return direct;
    await click('更多', target);
    const labels = await run(`[...document.querySelectorAll('.a-action-menu:popover-open button')].map(button => button.textContent)`);
    await run("document.querySelector('.a-action-menu:popover-open').hidePopover()");
    await until("!document.querySelector('.a-action-menu:popover-open')");
    return [...direct, ...labels];
  }
  const names = `${rows}.map(row=>row.querySelector('[data-column=协议]').textContent).join('/')`;
  const expectRows = labels => until(`${names}===${JSON.stringify(labels)}`);
  const load = async () => {
    await run("location.hash='#themes'");
    await until("document.querySelector('.a-top h1')?.textContent==='主题' && !document.querySelector('[aria-busy=true]')");
    await run(`location.hash=${JSON.stringify(route)}`);
  };
  const source = async () => {
    await click('修改', row('native-range'));
    await until(`!!${form}?.elements.content`);
    return run(`${form}.elements.content.value`);
  };
  const editSource = value => run(`(() => {
    const editor=${form}.elements.content;
    editor.value=${JSON.stringify(value)};
    editor.dispatchEvent(new Event('input',{bubbles:true}));
  })()`);
  const submit = async (success = true) => {
    await run(`${form}.requestSubmit()`);
    await until(`${dialog}?.querySelector('h2')?.textContent==='部署并重启'`);
    await click('部署并重启');
    if (success) {
      await until(`${dialog}?.querySelector('h2')?.textContent==='任务详情' && !document.querySelector('[aria-busy=true]')`);
      await dismiss();
      try {
        await until("!document.querySelector('dialog[open]')");
      } catch (error) {
        const titles = await run("[...document.querySelectorAll('dialog[open] h2')].map(title=>title.textContent)");
        throw new Error(`${error.message}; open dialogs: ${titles.join(', ')}`);
      }
    }
  };

  const viewports = mode === 'mobile' ? [[390,844],[768,1024]] : [[1920,1080],[3840,2160],[960,800]];
  const resize = ([width,height]) => call('Emulation.setDeviceMetricsOverride',{width,height,deviceScaleFactor:1,mobile:mode==='mobile'},page);
  await resize(viewports[0]);
  await run(`location.hash=${JSON.stringify(`#live-config?agent=${agent}&engine=ss-rust`)}`);
  await expectRows('Shadowsocks 2022');
  const unnamed = `${rows}[0]`;
  assert(await run(`${unnamed}.cells[0].textContent==='22222'`) && (await rowActions(unnamed)).includes('复制连接'), 'unnamed SS Rust entry lost its port or client export');
  await run(`${unnamed}.scrollIntoView({block:'center'})`);
  await screenshot(page, `unnamed-ss2022-${viewports[0].join('x')}`);
  await click('修改', unnamed);
  await until(`!!${form}?.elements.content && !${form}.elements.protocol`);
  await dismiss();
  await until("!document.querySelector('dialog[open]')");
  await run(`location.hash=${JSON.stringify(route)}`);
  await expectRows('VMess/http/端口转发');
  const initial = await read();
  assert(await run(`${row('native-range')}.cells[0].textContent==='21101-21102'`) &&
    !(await rowActions(row('native-range'))).some(label => /访问限制|复制连接|出站/.test(label)), 'ranged listener inherited a fixed-port operation');
  assert((await rowActions(row('quoted-port'))).includes('复制连接') &&
    !(await rowActions(row('forward'))).includes('复制连接') &&
    await run("!document.querySelector('.a-port-list').textContent.includes('123e4567')"), 'export capability or credential visibility drifted');
  for (const viewport of viewports) {
    await resize(viewport);
    assert(await run("document.documentElement.scrollWidth<=innerWidth+1"),'native inventory overflows viewport');
    assert(await run(`(() => {
      const cell = ${row('native-range')}.cells[0];
      const text = document.createRange();
      text.selectNodeContents(cell);
      return [...text.getClientRects()].every(rect => rect.right <= cell.getBoundingClientRect().right + 1);
    })()`),`port range overlaps the adjacent cell at ${viewport.join('x')}`);
    assert(await run(`(() => {
      const cell = ${row('quoted-port')}.cells[0];
      const text = document.createRange();
      text.selectNodeContents(cell);
      return text.getClientRects().length === 1;
    })()`),`fixed port breaks across lines at ${viewport.join('x')}`);
    await screenshot(page,`native-inbounds-${viewport.join('x')}`);
  }
  await resize(viewports[0]);
  if (mode === 'mobile') {
    await run(`${row('native-range')}.scrollIntoView({block:'center'})`);
    await screenshot(page,'native-inbounds-custom-390x844');
  }
  await click('修改', row('quoted-port'));
  await until(`${form}?.elements.tag?.value==='quoted-port'`);
  assert(await run(`${form}.elements.port.value==='21001' && ${form}.elements.username.value==='first' && ${form}.elements.tls_enabled.checked===false`),'quoted VMess form loaded incorrect values');
  await screenshot(page,`native-preset-${viewports[0].join('x')}`);
  await dismiss();
  await until("!document.querySelector('dialog[open]')");
  const original = await source();
  assert(original.includes('21101-21102') && original.includes('9007199254740993'),'native editor opened a different source or rounded an integer');
  await screenshot(page,`native-source-${viewports[0].join('x')}`);
  await editSource(original+'\n ');
  await dismiss();
  await until(`${dialog}?.querySelector('h2')?.textContent==='放弃更改'`);
  await click('放弃更改');
  await until("!document.querySelector('dialog[open]')");
  assert((await read()).config.version === initial.config.version, 'opening and canceling created a revision');

  await click('修改', row('forward'));
  await until(`${form}?.elements.target_port?.value==='80'`);
  await run(`${form}.elements.target_port.value='8080'`);
  await submit();
  await expectRows('VMess/http/端口转发');
  const changed = await read();
  const beforeDoc = JSON.parse(initial.config.content), afterDoc = JSON.parse(changed.config.content);
  beforeDoc.inbounds[2].settings.rewritePort = 8080;
  const stableJSON = value => JSON.stringify(value, (_, item) => item && !Array.isArray(item) && typeof item==='object' ? Object.fromEntries(Object.entries(item).sort(([a],[b])=>a.localeCompare(b))) : item);
  assert(stableJSON(beforeDoc)===stableJSON(afterDoc) && changed.config.content.includes('9007199254740993'),'saving C changed A, B, routing or exact numbers');
  await until(`${row('forward')}.querySelector('[data-column="状态"]').innerText.includes('启用')`);
  const portable = await source();
  const vmess = portable.replace('"port": "21101-21102"','"port": 21101').replace('"protocol": "http"','"protocol": "vmess", "settings": {"clients": [{"id": "123e4567-e89b-42d3-a456-426614174003"}]}');
  await editSource(vmess);
  await submit();
  await expectRows('VMess/VMess/端口转发');
  await click('源码','document.querySelector(".a-live-view")');
  await click('展开源码','document.querySelector(".a-main")');
  await until("document.querySelector('.a-live-source-preview').classList.contains('is-expanded') && !document.querySelector('dialog[open]')");
  await click('收起源码','document.querySelector(".a-main")');
  await click('编辑源码','document.querySelector(".a-main")');
  await until(`!!${form}?.elements.content`);
  await editSource(portable);
  await submit();
  await expectRows('VMess/http/端口转发');

  const saveNativeDocument = async content => {
    const {config} = await read();
    await api(page,identity,'PUT',base,{...config,content});
    await load();
  };
  await click('可视化','document.querySelector(".a-live-view")');
  await until("document.querySelector('[aria-label=配置视图] button:first-child').getAttribute('aria-pressed')==='true'");
  const [a,b,c] = afterDoc.inbounds;
  for (const [inbounds,labels] of [
    [[b,a,c],'http/VMess/端口转发'],
    [[a,c,b],'VMess/端口转发/http'],
    [[b],'http'],
    [[], ''],
  ]) {
    await saveNativeDocument(JSON.stringify({...afterDoc,inbounds}));
    await expectRows(labels);
    if (!inbounds.length) await until("document.querySelector('.a-port-list .a-empty')?.checkVisibility()");
  }
  await saveNativeDocument('{"inbounds":{}}');
  await until(`document.querySelector('.a-toast.error[data-message*=入站数组]') &&
    document.querySelector('.a-port-list[data-read-failed] .a-empty')?.textContent==='尚未读取到数据' &&
    !document.querySelector('.a-port-list tbody tr,.a-port-list [data-refresh-key],.a-port-list button:not(:disabled),.a-live-page [data-reading-table]')`);
  const invalid = await api(page,identity,'GET',base);
  await api(page,identity,'PUT',base,{...invalid,content:portable});
  await load();
  await expectRows('VMess/http/端口转发');
  const draft = await source();
  await editSource(draft+'\n ');
  const saved = (await read()).config;
  await api(page,identity,'PUT',base,saved);
  await submit(false);
  await until(`${dialog}?.textContent.includes('草稿已保留')`);
  assert(await run(`${form}.elements.content.value===${JSON.stringify(draft+'\n ')}`),'source version conflict discarded the draft');
  const final = await read();
  assert(final.config.version===saved.version+1 && final.config.content===saved.content,'rejected source mutation created a revision or changed source');
  record(`${mode}: real workspace rows, quoted port, source cancel/save/reclassify, isolated edit, empty/error recovery and draft-preserving conflict; Chromium DPR 1, CSS ${viewports.map(size=>size.join('x')).join(', ')}`);
}

async function testGroupedProtocolPicker() {
  const cases = [
    ['mihomo',12,{VLESS:6,Snell:6}], ['xray',8,{VLESS:9}],
    ['sing-box',10,{VLESS:6,VMess:8,Trojan:4,Shadowsocks:2}], ['ss-rust',1,{Shadowsocks:2}],
  ];
  for (const [engine,count,groups] of cases) {
    const test = await fixture(engine);
    try {
      test.click('add'); await ready();
      const form = editor();
      const families = [...form.querySelectorAll('[data-family]')];
      assert(families.length===count, engine+' family count');
      // The port-forward family replaces the fields with the chain editor.
      families.sort((a,b) => Number(a.dataset.family === '端口转发') - Number(b.dataset.family === '端口转发'));
      const dialog = form.closest('dialog');
      for (const family of families) {
        family.click();
        const name = family.dataset.family, panel = form.querySelector('.a-protocol-presets');
        const size = groups[name] || 1;
        assert(panel.children.length===size && panel.parentElement.hidden===(size===1),engine+'/'+name+' presets');
        const first = panel.firstElementChild, last = panel.lastElementChild;
        if (size>1) {
          first.focus(); first.dispatchEvent(new KeyboardEvent('keydown',{key:'End',bubbles:true}));
          assert(document.activeElement===last,engine+'/'+name+' keyboard focus'); last.click();
        }
        await waitFor(()=>form.dataset.configReady==='true',engine+'/'+name+' draft did not load');
        assert(form.elements.protocol.value===last.dataset.preset,engine+'/'+name+' canonical form selection');
        const docs = dialog.querySelector('.a-core-docs');
        if (name === '端口转发') assert(dialog.classList.contains('a-forward-dialog'),engine+' failed to switch to chain');
        assert(docs.href.startsWith('https://') && !docs.hidden,engine+'/'+name+' documentation link');
      }
      assert(test.writes.length===0,'choosing presets must not deploy');
    } finally { test.dispose(); }
  }
}

const set = (control, value, type = 'input') => {
  control.value = value;
  control.dispatchEvent(new Event(type, {bubbles:true}));
};

async function previewEditor(control, state) {
  const field = control.closest('.a-field');
  await document.fonts.ready;
  await Promise.allSettled(field.closest('dialog').getAnimations({subtree:true})
    .filter(animation => Number.isFinite(animation.effect.getComputedTiming().endTime)).map(animation => animation.finished));
  field.scrollIntoView({block:'center', behavior:'instant'});
  field.dataset.reviewState = state;
}

async function interruptedCredentialDraft(preview) {
  const test = await fixture('xray', {protocol:'ss2022', plan:{method:'2022-blake3-aes-256-gcm', credential:btoa('A'.repeat(32))}});
  test.click('modify');
  await ready();
  const form = editor();
  let release;
  test.planGate = new Promise(resolve => { release = resolve; });
  set(form.elements.method, '2022-blake3-aes-128-gcm', 'change');
  assert(form.dataset.credentialSyncing === 'true', 'automatic credential generation not started');
  set(form.elements.protocol, 'vmess', 'change');
  test.planGate = null;
  release();
  await ready();
  test.planGate = new Promise(resolve => { release = resolve; });
  set(form.elements.protocol, 'ss2022', 'change');
  await waitFor(() => form.dataset.configReady === 'true' && form.elements.method, 'SS2022 draft did not return');
  assert(form.dataset.credentialSyncing === 'true' && form.querySelector('[type=submit]').disabled, 'interrupted credential draft was not resumed');
  if (preview) {
    await previewEditor(form.elements.method, 'ss');
    return;
  }
  test.planGate = null;
  release();
  await waitFor(() => !form.dataset.credentialSyncing, 'resumed generation never completed');
  assert(atob(form.elements.credential.value).length === 16, 'wrong key length after restoring draft');
  test.dispose();
}

async function forwardEditor(previewMode) {
  const targets = [
    {agent_name:'东京 · JP-02', region_code:'JP', agent_status:'online', protocol_name:'VMess', address:'tokyo.example.test', port:443, network:'tcp',
      target:{agent_id:'jp', config_id:'jp-config', instance_id:'', engine:'xray', tag:'edge-ws', port:30443, protocol:'vmess'}},
    {agent_name:'新加坡 · SG-01', region_code:'SG', agent_status:'online', protocol_name:'端口转发', address:'2001:db8:1::42', port:24443, network:'udp',
      target:{agent_id:'sg', config_id:'sg-config', instance_id:'shared', engine:'sing-box', tag:'relay', port:24443, protocol:'port-forward'}},
  ];
  const test = await fixture('xray', {protocol:'port-forward', forwardTargets:targets});
  test.click('modify'); await ready();
  const form = editor(), fields = form.elements;
  const choose = (name, value) => {
    fields[name].value = value;
    fields[name].dispatchEvent(new Event('change', {bubbles:true}));
  };
  const select = async (mode, id) => {
    form.querySelector(`[data-choice="${mode}"]`).click();
    await waitFor(() => !fields.forward_agent.disabled, 'target nodes missing');
    assert(form.querySelector('[type=submit]').disabled && fields.forward_agent.options.length === 2, 'unselected or wrong target type');
    choose('forward_agent', id);
    choose('forward_inbound', '0');
    assert(fields.target_address.readOnly && fields.target_port.readOnly && !form.querySelector('[type=submit]').disabled, 'resolved endpoint not locked');
  };
  if (previewMode) {
    if (previewMode !== 'manual') await select(previewMode, previewMode === 'node' ? 'jp' : 'sg');
    document.activeElement.blur();
    await previewEditor(previewMode === 'manual' ? fields.network : fields.forward_inbound, previewMode === 'manual' ? 'manual' : 'linked');
    return;
  }
  assert(!test.calls.some(call => call.path === '/port-forward-targets'), 'manual rule fetched peers');
  assert([...fields.network.options].every(option => !option.disabled), 'manual rule locked to the initial transport');
  choose('network','tcp,udp');
  fields.target_port.value = '8888';
  let release;
  test.forwardGate = new Promise(resolve => { release = resolve; });
  choose('forward_mode','relay'); choose('forward_mode','manual'); release(); await pause();
  assert(!fields.target_port.readOnly && fields.target_port.value === '8888', 'late relay replaced a manual draft');
  assert(fields.network.value === 'tcp,udp' && [...fields.network.options].every(option => !option.disabled), 'manual network draft not restored');
  test.forwardError = true;
  choose('forward_mode', 'node');
  await waitFor(() => toast('读取转发目标失败', 'error'), 'target lookup error was not announced');
  assert(form.querySelector('[type=submit]').disabled, 'failed request left manual fallback active');
  test.forwardError = false;
  test.clickButton('重新读取', fields.forward_agent.closest('.a-field'));
  await waitFor(() => !fields.forward_agent.disabled, 'target retry failed');
  await select('node','jp');
  assert(fields.target_port.value === '443' && fields.target_address.value === targets[0].address, 'target did not use client-facing port');
  await select('relay','sg');
  assert(fields.network.value === 'udp' && fields.target_port.value === '24443', 'relay network or immediate port lost');
  test.confirm = true; test.submit('deploy'); await test.settle(1);
  const saved = test.writes[0].input;
  assert(saved.forward_target.instance_id === 'shared' && saved.target_address === targets[1].address, 'relay identity lost on submit');
  test.click('modify'); await ready();
  await waitFor(() => editor().elements.forward_agent?.value === 'sg', 'saved selection not restored');
  const restored = editor().elements;
  assert(restored.forward_mode.value === 'relay' && restored.network.value === 'udp', 'saved relay changed mode');
  restored.forward_mode.value = 'manual'; restored.forward_mode.dispatchEvent(new Event('change',{bubbles:true}));
  restored.target_address.value = 'manual.example.test'; test.submit('deploy'); await test.settle(2);
  assert(!test.writes[1].input.forward_target && test.writes[1].input.target_address === 'manual.example.test', 'manual edit retained target reference');
  test.click('modify'); await ready();
  const dialog = editor().closest('dialog');
  const cancel = [...editor().querySelectorAll(':scope > .a-actions button')].filter(item => item.textContent.trim() === '取消');
  assert(cancel.length === 1, 'expected one inbound cancel action');
  const box = cancel[0].getBoundingClientRect();
  assert(box.width > 0 && box.left >= 0 && box.right <= innerWidth, 'inbound cancel action out of view');
  cancel[0].click();
  await waitFor(() => !dialog.open, 'cancel did not return to the workspace');
  assert(test.writes.length === 2, 'cancel saved another revision');
  test.dispose();
}

export async function testConfigInboundsRuntime(preview = false) {
  if (preview) {
    const paramsForRoute = new URLSearchParams(location.hash.split('?')[1]);
    const forward = paramsForRoute.get('forward');
    if (paramsForRoute.has('chain')) return testForwardChain(paramsForRoute.get('chain'));
    if (forward === 'ss') return interruptedCredentialDraft(true);
    if (forward) return forwardEditor(forward);
    const params = new URLSearchParams(location.search);
    const engine=params.get('engine') || 'xray', sourceOnly=params.has('source-only');
    const account={uuid:'123e4567-e89b-42d3-a456-426614174000'};
    const manual=engine==='xray'
      ? {inbounds:[{tag:'manual',protocol:'vless',listen:'0.0.0.0',port:21001,settings:{decryption:'none',clients:[{id:account.uuid}]}}],outbounds:[{tag:'direct',protocol:'freedom'}]}
      : engine==='sing-box'
        ? {inbounds:[{tag:'manual',type:'vless',listen:'::',listen_port:21001,users:[account]}],outbounds:[{tag:'direct',type:'direct'}]}
        : {listeners:[{name:'manual',type:'vless',listen:'::',port:21001,users:[account]}],rules:['MATCH,DIRECT']};
    window.inboundFixture = await fixture(engine, {missing:params.has('missing'),protocol:params.get('protocol'),
      ...(sourceOnly?{plan:{source_only:true},tags:['manual'],content:JSON.stringify(manual,null,2)}:{})});
    if (params.has('modal')) window.inboundFixture.click('add');
    if (params.has('modify')) { window.inboundFixture.select(sourceOnly?'manual':'second'); window.inboundFixture.click('modify'); }
    return;
  }
  await testForwardChain();
  await forwardEditor();
  await interruptedCredentialDraft(false);
  await testGroupedProtocolPicker();
  await testSourceOnlyProjection();
  await testUDP443Options();
  await testCopyInboundConnections();
  await testSourceCorrection();
  await testWireGuardConfigRuntime(); await testPresetFieldLayoutRuntime(); await testNodeConfigHistory();
  await testInboundProtocolChanges();
  await testInboundMethodCredentialSync();
}

// Run recovery and native workspace checks with a fresh document and fixture.
export async function testInboundRecoveryRuntime() {
  for (const engine of ['xray','sing-box','mihomo','ss-rust']) for (const shared of [false,true]) {
    const test=await fixture(engine,{shared});test.click('modify');await ready();
    const form=editor();form.elements.port.value='23459';test.portConflict='port';test.recoveryEngine=engine;test.confirm=true;test.submit('deploy');
    await waitFor(()=>form.querySelector('[data-port-recovery] button')&&!form.hasAttribute('aria-busy'),'instance recovery unavailable');
    form.querySelector('[data-port-recovery] button').click();
    await waitFor(()=>toast('状态已核对，可继续提交', 'ok'),'instance status did not return to the draft');
    assert(test.statusRequests.length===2&&test.statusRequests.every(request=>request.engine===engine&&request.expected_instance_id===(test.agent.shared_allocation?.id||'')),'automatic/manual status read targeted another instance');
    assert(!test.writes.length&&form.elements.port.value==='23459'&&!form.querySelector('[type=submit]').disabled,'status recovery retried the mutation or lost input');
    test.portConflict='';test.submit('deploy');await test.settle(1);test.dispose();
  }
  for (const engine of ['xray','sing-box','mihomo','ss-rust']) for (const shared of [false,true]) {
    const test=await fixture(engine,{shared});test.click('modify');await ready();
    const form=editor();form.elements.port.value='23459';test.portConflict='port';test.recoveryEngine=engine;test.clearPortConflictOnStatus=true;test.confirm=true;test.submit('deploy');
    await test.settle(1);
    assert(test.statusRequests?.length===1&&test.writes.length===1&&test.writes[0].input.port===23459,'automatic status recovery did not commit the exact draft once');
    assert(test.confirmations.filter(value=>value.message.includes('部署到')).length===1,'status recovery repeated deployment confirmation');
    test.dispose();
  }
  for (const engine of ['xray','sing-box','mihomo','ss-rust']) {
    const test = await fixture(engine); test.click('modify'); await ready();
    const form = editor(), source = form.elements.credential?.value;
    form.elements.port.value = '23456'; test.portConflict = 'port'; test.confirm=true; test.submit('deploy');
    await waitFor(() => toast('草稿已保留') && !form.querySelector('[type=submit]').disabled, 'correctable port conflict froze the native editor');
    assert(!test.writes.length && form.elements.port.value === '23456' && document.activeElement === form.elements.port, 'port conflict saved, discarded or did not focus the draft');
    assert(!form.elements.credential || form.elements.credential.value === source, 'port conflict replaced authentication draft');
    assert(!form.textContent.includes('重新读取并核对'), 'port conflict forced destructive reload');
    test.portConflict = ''; form.elements.port.value = '23457'; test.submit('deploy'); await test.settle(1);
    assert(test.writes[0].input.port === 23457 && test.writes[0].expected_version === 1, 'corrected port did not save with original CAS');
    test.dispose();
  }
  for (const [engine, protocol, field] of [['sing-box','vless-ws-tls','tls_public_port'], ['xray','vless-xhttp-five','xhttp_backend_port'], ['xray','vless-xhttp-five','xhttp_tls_port']]) {
    const test = await fixture(engine, {protocol}); test.click('modify'); await ready();
    const form = editor(), target = form.elements[field]; assert(target, `${protocol} lacks ${field}`);
    if (form.elements.tls_server_name && !form.elements.tls_server_name.value) form.elements.tls_server_name.value = 'tls.example.test';
    for (const [name,value] of [['certificate_path','/tmp/fixture.crt'],['private_key_path','/tmp/fixture.key'],['reality_server_name','www.amazon.com']])
      if (form.elements[name] && !form.elements[name].value) form.elements[name].value = value;
    const panel = target.closest('details'); if (panel) panel.open = false;
    test.portConflict = field; test.confirm=true; test.submit('deploy');
    await waitFor(() => toast('草稿已保留') && !form.querySelector('[type=submit]').disabled, `${field} conflict blocked correction`);
    assert(!test.writes.length && document.activeElement === target && (!panel || panel.open), `${field} was not revealed and focused`);
    test.portConflict = ''; target.value = '23458'; test.submit('deploy'); await test.settle(1);
    assert(test.writes[0].input[field] === 23458, `${field} correction was not submitted`); test.dispose();
  }
  for (const engine of ['xray','sing-box','mihomo','ss-rust']) {
    const test = await fixture(engine);
    test.select('second');
    const source = document.querySelector('.a-main [name=content]').value;
    assert(test.rowLabels(test.row('second')).includes('访问限制'), 'native inbound has no policy entry');
    if (engine === 'sing-box') {
      test.click('access');
      await waitFor(() => test.topDialog()?.classList.contains('a-inbound-policy-dialog'), 'inbound access dialog did not load');
      assert(!test.topDialog().textContent.includes('限制作用于当前实例的此入站，保存后需部署生效。'), 'redundant inbound access explanation returned');
      close(test); await pause();
    }
    for (const [index,label] of ['停用','启用'].entries()) {
      test.clickButton(label,test.row('second')); await waitFor(()=>editor()?.elements.intent,'managed state editor missing');
      const form=editor(); test.confirm=true; form.requestSubmit(); form.requestSubmit(); await test.settle(index+1);
      assert(test.writes[index].version===index+1 && test.writes[index].disabled.length===(index===0?1:0),'managed state lost CAS or target');
      assert(document.querySelector('.a-main [name=content]').value===source,'state mutation rewrote complete source');
    }
    test.click('modify'); await ready(); let form=editor();
    assert(form.elements.tag.value==='second'&&form.elements.port.value==='21002','modify targeted another inbound');
    assert(!form.elements.protocol.disabled,'modify protocol selector is locked');
    form.elements.tag.value='renamed';form.elements.tag.dispatchEvent(new Event('input',{bubbles:true}));
    test.confirm=false;close(test); await pause(); assert(editor()===form&&form.elements.tag.value==='renamed','canceling close lost draft');
    form.elements.port.value='23002';test.confirm=true;test.submit('deploy');await test.settle(3);
    assert(test.writes[2].original_tag==='second'&&test.writes[2].expected_version===3&&!test.writes[2].install_if_missing,'modify lost identity/version/installation boundary');
    test.click('add');await ready();form=editor();
    assert(form.elements.tag.value!=='renamed','new inbound reused saved identity');
    let release;test.gate=new Promise(resolve=>{release=resolve;});test.submit('deploy');form.requestSubmit();await pause();
    assert(form.getAttribute('aria-busy')==='true'&&form.querySelector('fieldset').disabled,'pending write did not lock form');
    close(test);await pause();assert(editor()===form,'pending write closed its modal');release();await test.settle(4);test.gate=null;
    const added=test.writes[3].input.tag;assert(test.writes[3].operation==='add'&&test.writes[3].original_tag==='','add copied original target or submitted twice');
    test.select(added);test.click('delete');await waitFor(()=>editor()?.querySelector('button[type=submit]')?.textContent==='删除入站','delete editor missing');
    assert(test.topDialog().textContent.includes(added),'delete names another target');close(test);await pause();assert(test.writes.length===4,'canceling deletion wrote data');
    test.click('delete');await waitFor(()=>editor()?.elements.intent,'delete did not reopen');test.submit('deploy');await test.settle(5);
    assert(test.writes[4].original_tag===added&&Object.keys(test.writes[4].input).sort().join(',')==='port,tag','delete lost strict selected identity');
    assert(!test.row(added),'deleted inbound retained usable action');
    const input=document.querySelector('.a-main [name=content]'), baseline=input.value;input.value+='\n ';input.dispatchEvent(new Event('input',{bubbles:true}));
    test.confirm=false;test.click('add');await pause();assert(!editor()&&input.value===baseline+'\n ','opening editor silently replaced source draft');
    input.value=baseline;input.dispatchEvent(new Event('input',{bubbles:true}));
    test.click('add');await ready();form=editor();form.elements.tag.value='keep-my-draft';test.fail=true;test.confirm=true;test.submit('deploy');
    await waitFor(()=>toast('尚未保存，当前草稿已保留'),'conflict recovery state missing');
    assert(form.elements.tag.value==='keep-my-draft'&&form.querySelector('button[type=submit]').disabled,'conflict did not preserve draft while awaiting rebase');
    [...form.querySelectorAll('button')].find(item=>item.textContent==='核对最新配置').click();
    await waitFor(()=>!form.querySelector('[data-conflict-recovery] button:last-child').disabled,'latest config recovery unavailable');
    [...form.querySelectorAll('button')].find(item=>item.textContent==='在最新配置上继续编辑').click();
    assert(form.elements.tag.value==='keep-my-draft'&&test.writes.length===5&&!form.querySelector('button[type=submit]').disabled,'conflict readback mutated, locked or lost input');
    test.fail=false;test.submit('deploy');await test.settle(6);
    test.dispose();assert(!document.querySelector('dialog[open]'),'session disposal left an orphan editor');
  }
  for (const status of [200,408]) for (const kind of ['modify','delete']) {
    const test=await fixture('xray');test.click(kind);await waitFor(()=>editor()?.elements.intent,'interrupted form missing');const form=editor();
    if(form.elements.tag)form.elements.tag.value='interrupted-draft';test.mutationFailure={status};test.confirm=true;test.submit('deploy');
    await waitFor(()=>toast('保存结果需重新核对'),'uncertain result not identified');
    assert(!test.writes.length&&form.querySelector('button[type=submit]').disabled,'uncertain write permits duplicate submit');
    assert(!form.elements.tag||form.elements.tag.value==='interrupted-draft','uncertain result lost draft');test.dispose();
  }
  for (const options of [{missing:true},{missing:true,legacy:true},{missing:true,shared:true},{missing:true,offline:true}]) {
    const test=await fixture('xray',options);test.click('add');await ready();const submit=editor().querySelector('button[type=submit]');
    const allowed=!options.legacy&&!options.shared&&!options.offline;assert(submit.disabled!==allowed,'automatic installation permission/capability/offline boundary changed');
    if(allowed){test.confirm=true;test.submit('deploy');await test.settle(1);assert(test.writes[0].install_if_missing&&test.writes[0].intent==='deploy','missing core did not request controlled installation');assert(!test.calls.some(call=>call.path==='/tasks'),'installation requires a second browser task');}
    test.dispose();
  }
  const readonly=await fixture('xray',{readonly:true});assert(!readonly.click('add'),'readonly account has a mutation button');readonly.dispose();
  for (const [status,label] of [['inactive','已停止'],['unknown','状态未知']]) {
    const test=await fixture('xray',{serviceStatus:status});assert(document.querySelector('.a-main').textContent.includes(label),'service state label wrong');test.dispose();
  }
  const offline=await fixture('xray',{offline:true,serviceStatus:'active'});assert(document.querySelector('.a-main').textContent.includes('状态未知'),'offline cache presented as current running state');offline.dispose();
  const drift=await fixture('xray',{drift:true});drift.click('add');await ready();assert(!drift.writes.length,'opening saved source with runtime drift mutated it');drift.dispose();
  const background=await fixture('xray');background.confirm=true;background.click('add');await ready();background.submit('deploy');await background.settle(1);
  assert(!background.readRequests.length,'deploy required redundant Agent snapshot');background.select('first');background.click('delete');await waitFor(()=>editor()?.elements.intent,'background delete missing');
  const openForm=editor();background.taskStatus='succeeded';await new Promise(resolve=>setTimeout(resolve,3300));assert(editor()===openForm,'background deployment replaced current modal');background.dispose();
  const stale=await fixture('xray');let release;stale.workspaceGate=new Promise(resolve=>{release=resolve;});stale.click('add');stale.dispose();release();await pause();assert(!document.querySelector('dialog[open]')&&!stale.writes.length,'old workspace response escaped session');
  const narrow=await fixture('xray',{noFleet:true});assert(document.querySelector('.a-main [name=content]')&&!narrow.calls.some(call=>call.path==='/agents'),'configuration deep link requires fleet permission');narrow.dispose();
  for (const engine of ['mihomo','xray','sing-box','ss-rust']) for (const shared of [false,true]) {
    const native=await fixture(engine,{native:true,shared});
    assert(native.row('first').textContent.includes('修改')&&native.rowLabels(native.row('first')).includes('访问限制'),'native listener lost policy/edit/delete');
    native.setAgentContent(native.saved().content.replaceAll('21001','23101'));
    native.clickButton('读取托管配置');
    await waitFor(()=>native.snapshotReads===1&&native.row('first')?.cells[0].textContent==='23101','native reverse read did not update the port');
    assert(!native.writes.length,'reverse read silently saved');
    const checkLoading = engine === 'xray' && !shared;
    let pendingBounds, resume;
    const measure = () => ['.a-dialog-head','textarea','.a-dialog-footer'].map(selector => {
      const element = globalThis.document.querySelector(`dialog[open].a-full-source-dialog ${selector}`);
      const {x, y, width, height} = element.getBoundingClientRect();
      return [x, y, width, height];
    }).flat();
    if (checkLoading) native.workspaceGate = new Promise(resolve => { resume = resolve; });
    native.click('modify');
    if (checkLoading) {
      const box = globalThis.document.querySelector('dialog[open].a-full-source-dialog');
      const started = performance.now();
      const width = box.offsetWidth, title = box.querySelector('h2');
      assert(box.dataset.dialogSize === 'xl', 'complete source opened at the wrong tier');
      const cancel = box.querySelector('.a-form-cancel');
      cancel.focus();
      for (const ms of [100,150,300,800]) {
        await new Promise(resolve => setTimeout(resolve, Math.max(0, ms - (performance.now() - started))));
        assert(box.offsetWidth === width && title.isConnected && box.querySelector('textarea:disabled'), `loading surface changed at ${ms}ms`);
      }
      await waitFor(() => box.querySelector('.a-dialog-head[data-loading-visible]'), 'missing editor progress');
      await Promise.all(box.getAnimations().filter(animation => Number.isFinite(animation.effect.getComputedTiming().endTime)).map(animation=>animation.finished));
      assert(box.querySelector('textarea:disabled').rows === 24, 'complete source reserves its full height');
      pendingBounds = measure();
      resume(); native.workspaceGate = null;
    }
    await waitFor(()=>editor()?.elements.content,'custom configuration editor missing');
    if (checkLoading) {
      assert(globalThis.document.activeElement.matches('.a-form-cancel'), 'prepared content lost keyboard focus');
      const readyBounds = measure();
      assert(pendingBounds.every((value,index)=>Math.abs(value-readyBounds[index]) <= 1), `editor loading shift: ${pendingBounds} -> ${readyBounds}`);
    }
    let form=editor();assert(!form.elements.protocol && form.querySelector('[type=submit]').textContent==='保存并部署','native object was converted into a preset');
    const document=JSON.parse(form.elements.content.value), entries=document.inbounds||document.listeners||document.servers, value=entries[0];assert((value.port||value.listen_port||value.server_port)===23101,'custom editor used stale panel configuration');value.custom={options:['a','b'],nested:{enabled:true}};
    form.elements.content.value=JSON.stringify(document);form.elements.content.dispatchEvent(new Event('input',{bubbles:true}));
    native.confirm=false;close(native);await pause();assert(editor()===form,'native draft was discarded without confirmation');
    native.confirm=true;form.requestSubmit();await native.settle(1);
    assert(native.writes[0].path.endsWith('/source')&&native.writes[0].version===1&&JSON.parse(native.writes[0].content)[Object.keys(document).find(key=>['inbounds','listeners','servers'].includes(key))][0].custom.nested.enabled,'custom edit lost full source or CAS');
    native.click('modify');await waitFor(()=>editor()?.elements.content,'custom reread did not open');
    const reread=JSON.parse(editor().elements.content.value);assert((reread.inbounds||reread.listeners||reread.servers)[0].custom.options.length===2,'reverse read lost custom protocol options');
    close(native);await pause();native.click('delete');await waitFor(()=>editor()?.elements.intent,'native delete missing');native.submit('deploy');await native.settle(2);
    assert(native.writes[1].original_tag==='first','native deletion selected another resource');native.dispose();
  }
  const drafts=await fixture('xray');drafts.click('add');await ready();let form=editor(), selector=form.elements.protocol, original=selector.value, other=selector.options[1].value;
  form.elements.tag.value='protocol-specific-draft';form.elements.tag.dispatchEvent(new Event('input',{bubbles:true}));selector.value=other;selector.dispatchEvent(new Event('change',{bubbles:true}));await waitFor(()=>editor().elements.tag?.value!=='protocol-specific-draft'&&!editor().querySelector('button[type=submit]').disabled,'protocol switch failed');
  selector.value=original;selector.dispatchEvent(new Event('change',{bubbles:true}));await waitFor(()=>editor().elements.tag.value==='protocol-specific-draft','protocol draft was not restored');drafts.dispose();
  const refresh=await fixture('xray');refresh.click('add');await ready();refresh.failRefresh=true;refresh.confirm=true;refresh.submit('deploy');await refresh.settle(1);assert(toast('配置已保存且任务已提交，状态读取失败'),'durable mutation was reported failed after readback error');refresh.failRefresh=false;refresh.clickButton('重新读取状态');await waitFor(()=>!toast('配置已保存且任务已提交，状态读取失败'),'readback recovery missing');assert(refresh.writes.length===1,'readback recovery repeated mutation');refresh.dispose();
  await testConfigOutboundsRuntime();await testCommonConfigRuntime();
}

async function testSourceCorrection() {
  for (const engine of ['sing-box', 'ss-rust']) for (const shared of [false, true]) {
    const test = await fixture(engine, {shared});
    const form = test.root.querySelector('form:has([name=content])'), input = form.elements.content;
    const edit = value => { input.value=value; input.dispatchEvent(new Event('input',{bubbles:true})); };
    test.confirm=true;
    test.sourceFailure={status:400}; edit('{}'); form.requestSubmit();
    assert(test.root.querySelector('.a-save-state').textContent==='有未保存的修改','source draft still claims saved');
    await waitFor(()=>toast('测试源码保存失败')&&!form.hasAttribute('aria-busy'),'source rejection did not settle');
    assert(input.value==='{}'&&!form.querySelector('[type=submit]').disabled&&!test.writes.length,'validation failure discarded or permanently blocked draft');
    const valid=engine==='ss-rust'?test.saved().content:JSON.stringify({inbounds:[{type:'http',tag:'corrected',listen:'127.0.0.1',listen_port:21001}],outbounds:[{type:'direct',tag:'original'}]});
    test.sourceFailure=null; test.normalizedSource=engine==='ss-rust'?formatConfigContent(valid,"JSON"):formatConfigContent(JSON.stringify({...JSON.parse(valid),log:{level:'warn'}}),'JSON');
    edit(valid); form.requestSubmit(); form.requestSubmit(); await test.settle(1);
    assert(test.writes[0].content===valid&&test.writes[0].version===1,'retry submitted old source or baseline');
    assert(input.value===test.normalizedSource&&input.defaultValue===test.normalizedSource,'saved editor does not match normalized server source');
    assert(!toast('测试源码保存失败')&&test.root.querySelector('.a-save-state').textContent.includes('已保存'),'saved state retained old error');
    test.clickButton('重置修改'); assert(input.value===test.normalizedSource,'reset restored stale source');
    test.taskStatus='succeeded'; await pause();
    test.dispose();
  }
}

export async function testInboundProtocolChanges() {
  for (const engine of ['xray','sing-box','mihomo','ss-rust']) for (const shared of [false,true]) {
    const test=await fixture(engine,{protocol:'ss2022',shared});test.select('second');test.click('modify');await ready();
    const target=['xray','mihomo'].includes(engine)?'vmess':'shadowsocks';
    const password=target==='vmess'?'00000000-0000-4000-8000-000000000001':'retained-new-password';
    const form=editor(), selector=form.elements.protocol, original=selector.value, credential=form.elements.credential.value;
    const choose=key=>{selector.value=key;selector.dispatchEvent(new Event('change',{bubbles:true}));};
    const loaded=key=>waitFor(()=>selector.value===key&&form.elements.credential&&!form.querySelector('[type=submit]').disabled,'changed protocol did not load');
    assert(!selector.disabled&&[...selector.options].some(option=>option.value===target),'modify cannot select another supported protocol');
    if(engine==='sing-box')assert(![...selector.options].some(option=>option.value==='wireguard'),'native endpoint migration offered by inbound-only API');
    form.elements.tag.value='retained-tag';form.elements.port.value='23459';form.elements.port.dispatchEvent(new Event('input',{bubbles:true}));
    test.planError=true;choose(target);
    await waitFor(()=>toast('协议方案读取失败'),'protocol failure feedback missing');
    assert(selector.value===original&&form.elements.credential.value===credential&&form.elements.port.value==='23459'&&!form.querySelector('[type=submit]').disabled,'failed switch lost the active draft');
    test.planError=false;
    let release;test.planGate=new Promise(resolve=>{release=resolve;});choose(target);
    assert(form.querySelector('[type=submit]').disabled&&form.elements.port.matches(':disabled'),'loading protocol allows stale fields to submit or change');
    choose(original);await loaded(original);release();test.planGate=null;await pause();
    assert(selector.value===original&&form.elements.credential.value===credential,'late plan overwrote newer protocol selection');
    choose(target);await loaded(target);
    assert(form.elements.tag.value==='retained-tag'&&form.elements.port.value==='23459'&&form.elements.credential.value!==credential&&!form.elements.method?.value.startsWith('2022-'),'switch lost identity or reused incompatible authentication');
    form.elements.credential.value=password;form.elements.credential.dispatchEvent(new Event('input',{bubbles:true}));
    choose(original);await loaded(original);assert(form.elements.credential.value===credential,'original protocol draft lost its credential');
    choose(target);await loaded(target);assert(form.elements.credential.value===password,'new protocol draft was regenerated on return');
    test.confirm=false;test.clickButton('原生源码',test.topDialog());
    await waitFor(()=>editor()?.elements.fragment,'native editor did not open');
    assert(form.isConnected&&selector.value===target&&!test.writes.length,'opening native source discarded protocol draft');
    close(test);await pause();
    assert(editor()===form&&form.elements.credential.value===password,'returning from source discarded protocol input');
    for (const [name,value] of [['certificate_path','/tmp/fixture.crt'],['private_key_path','/tmp/fixture.key']])
      if (form.elements[name] && !form.elements[name].disabled && !form.elements[name].value) form.elements[name].value=value;
    test.confirm=true;test.submit('deploy');await test.settle(1);
    const saved=test.writes[0];assert(saved.operation==='modify'&&saved.original_tag==='second'&&saved.expected_version===1&&!saved.install_if_missing&&saved.input.protocol===target&&saved.input.tag==='retained-tag'&&saved.input.port===23459&&saved.input.credential===password,'protocol mutation lost target, version or draft');
    test.dispose();
  }
  const offline=await fixture('xray',{offline:true,protocol:'ss2022'});offline.click('modify');await ready();
  let form=editor();form.elements.protocol.value='trojan';form.elements.protocol.dispatchEvent(new Event('change',{bubbles:true}));
  await waitFor(()=>form.elements.tls_enabled,'TLS protocol did not replace old fields');
  assert(form.elements.tls_enabled.checked&&!form.elements.method&&form.querySelector('[type=submit]').disabled&&!form.elements.protocol.disabled,'offline protocol switch lost TLS rules or enabled deployment');offline.dispose();
}

async function testInboundMethodCredentialSync() {
  const aes128 = '2022-blake3-aes-128-gcm';
  const aes256 = '2022-blake3-aes-256-gcm';
  const chacha20 = '2022-blake3-chacha20-poly1305';
  const shortPSK = btoa('s'.repeat(16));
  const longPSK = btoa('l'.repeat(32));
  const syncing = form => form.dataset.credentialSyncing === 'true';
  const settled = form => waitFor(() => !syncing(form), 'method credential sync did not settle');
  const submit = form => form.querySelector('[type=submit]');
  const credentialField = form => form.elements.credential.closest('.a-field');
  const generate = form => credentialField(form).querySelector('[aria-label="生成凭据"]');
  const regenerate = form => [...form.querySelectorAll('button')].find(control => control.textContent === '重新生成凭据');
  const change = (form, method) => set(form.elements.method, method, 'change');
  const requestCount = test => test.planRequests?.length || 0;
  const valid = (credential, size) => atob(credential).length === size && btoa(atob(credential)) === credential;
  async function open(engine, operation, options) {
    const test = await fixture(engine, {protocol:'ss2022', plan:{method:aes256, credential:longPSK}, ...options});
    test.click(operation);
    await ready();
    return test;
  }

  for (const engine of ['xray','sing-box','mihomo','ss-rust']) for (const shared of [false,true]) {
    for (const operation of ['add','modify']) {
      const test = await open(engine, operation, {shared});
      const form = editor(), control = form.elements.credential;
      const target = `${engine}/${shared ? 'shared' : 'main'}/${operation}`;
      const initialRequests = operation === 'add' ? 1 : 0;
      assert(requestCount(test) === initialRequests, `${target}: opening silently regenerated credentials`);
      if (operation === 'modify') assert(control.value === longPSK, `${target}: saved credential changed at open`);
      // SS Rust defaults to AES-128 on add. Set a valid draft without an
      // extra generation request to start each matrix case on AES-256.
      set(control, longPSK);
      change(form, aes256);
      change(form, chacha20);
      assert(control.value === longPSK && requestCount(test) === initialRequests, `${target}: compatible 32-byte PSK was rotated`);
      set(control, shortPSK);
      change(form, aes128);
      assert(control.value === shortPSK && requestCount(test) === initialRequests, `${target}: compatible manual PSK was rotated`);
      change(form, aes256);
      await settled(form);
      assert(valid(control.value, 32) && requestCount(test) === initialRequests + 1, `${target}: AES-256 did not get 32 bytes`);
      change(form, aes128);
      await settled(form);
      change(form, chacha20);
      await settled(form);
      assert(valid(control.value, 32) && requestCount(test) === initialRequests + 3, `${target}: ChaCha20 did not get 32 bytes`);

      change(form, aes256);
      set(form.elements.tag, 'method-draft');
      set(form.elements.port, '23459');
      set(form.elements.listen, '127.0.0.1');
      change(form, aes128);
      await settled(form);
      const request = test.planRequests.at(-1);
      assert(valid(control.value, 16) && requestCount(test) === initialRequests + 4, `${target}: AES-128 did not get 16 bytes`);
      assert(request.path === `/agents/node/configs/${engine}/plans` && request.input.protocol === 'ss2022' &&
        request.input.input.method === aes128 && request.input.input.tag === 'method-draft' &&
        request.input.input.port === 23459 && request.input.input.listen === '127.0.0.1', `${target}: plan did not use current draft`);
      test.confirm = true;
      test.submit('deploy');
      await test.settle(1);
      const saved = test.writes[0];
      assert(saved.operation === operation && saved.expected_instance_id === (shared ? 'share' : '') &&
        saved.input.method === aes128 && saved.input.credential === control.value &&
        saved.input.tag === 'method-draft' && saved.input.port === 23459 && saved.input.listen === '127.0.0.1',
        `${target}: submission lost target, generated credential or draft fields`);
      test.dispose();
    }
  }

  const test = await open('ss-rust', 'modify', {shared:true});
  const form = editor(), credential = form.elements.credential;
  function holdPlan() {
    let release;
    test.planGate = new Promise(resolve => { release = resolve; });
    return () => { test.planGate = null; release(); };
  }
  let release = holdPlan();
  change(form, aes128);
  assert(syncing(form) && credentialField(form).getAttribute('aria-busy') === 'true' && submit(form).disabled &&
    generate(form).disabled && regenerate(form).disabled && !form.elements.method.disabled && !test.root.hasAttribute('aria-busy'),
    'credential sync did not confine the busy state to the credential field');
  change(form, aes256);
  assert(!syncing(form) && !submit(form).disabled && !generate(form).disabled && !regenerate(form).disabled, 'switching back did not cancel local sync');
  release();
  await pause();
  assert(credential.value === longPSK && requestCount(test) === 1, 'stale AES-128 response overwrote compatible AES-256 draft');

  release = holdPlan();
  const polls = () => test.calls.filter(call => call.path.endsWith('/workspace?view=deployment')).length;
  const before = polls();
  change(form, aes128);
  set(form.elements.port, '23460');
  await waitFor(() => polls() > before, 'background deployment refresh did not run during sync');
  await pause();
  assert(submit(form).disabled, 'background refresh unlocked submit during credential sync');
  release();
  await settled(form);
  assert(valid(credential.value, 16) && form.elements.port.value === '23460', 'sync lost a concurrent port edit or discarded the new PSK');

  release = holdPlan();
  change(form, aes256);
  set(credential, longPSK);
  assert(!syncing(form) && !credentialField(form).hasAttribute('aria-busy'), 'hand editing did not release local sync');
  release();
  await pause();
  assert(credential.value === longPSK, 'late sync overwrote a manually entered PSK');

  test.planError = true;
  change(form, aes128);
  await settled(form);
  assert(toast('协议方案读取失败，请点击“生成”重试。') &&
    form.elements.method.value === aes128 && credential.value === longPSK && form.elements.port.value === '23460' &&
    !submit(form).disabled && !generate(form).disabled && !regenerate(form).disabled && !credentialField(form).hasAttribute('aria-busy'),
    'failed sync changed draft or did not restore retry controls');
  test.planError = false;
  generate(form).click();
  await waitFor(() => !generate(form).disabled && valid(credential.value, 16), 'manual generation could not retry failed sync');
  assert(!toast('请点击“生成”重试'), 'successful manual retry retained failure text');

  release = holdPlan();
  change(form, aes256);
  set(form.elements.protocol, 'shadowsocks', 'change');
  assert(!syncing(form) && submit(form).disabled, 'protocol switch did not transfer submit lock to protocol loading');
  release();
  await settled(form);
  await waitFor(() => form.elements.protocol.value === 'shadowsocks' && !submit(form).disabled, 'protocol switch did not finish');
  assert(!credentialField(form).hasAttribute('aria-busy') && !form.elements.method.value.startsWith('2022-'), 'late SS2022 response modified Shadowsocks AEAD');
  test.dispose();

  const offline = await open('xray', 'modify', {offline:true});
  const offlineForm = editor();
  change(offlineForm, aes128);
  await settled(offlineForm);
  assert(valid(offlineForm.elements.credential.value, 16) && submit(offlineForm).disabled && !generate(offlineForm).disabled,
    'offline node lost local generation or enabled deployment');
  offline.dispose();

  for (const [engine, protocol] of [['ss-rust','shadowsocks'], ['sing-box','shadowsocks'], ['mihomo','sudoku']]) {
    const unchanged = await open(engine, 'modify', {protocol, plan:{}});
    const form = editor(), oldCredential = form.elements.credential.value, oldClientKey = form.elements.sudoku_client_key?.value;
    change(form, [...form.elements.method.options].find(option => option.value !== form.elements.method.value).value);
    assert(!syncing(form) && !requestCount(unchanged) && form.elements.credential.value === oldCredential &&
      form.elements.sudoku_client_key?.value === oldClientKey, `${engine}/${protocol}: unrelated method change replaced credentials`);
    unchanged.dispose();
  }
}

async function testNodeConfigHistory(){
  for(const engine of ['xray','sing-box','mihomo','ss-rust']){
    const test=await fixture(engine,{history:true,shared:true});
    const source=test.root.querySelector('form:has([name=content])');
    test.confirm=true;test.sourceFailure={status:409};source.elements.content.value='{}';source.elements.content.dispatchEvent(new Event('input',{bubbles:true}));source.requestSubmit();
    await waitFor(()=>source.querySelector('[type=submit]').disabled&&!source.hasAttribute('aria-busy'),'source conflict did not block pending recovery');test.sourceFailure=null;test.confirm=false;
    test.click('history');await waitFor(()=>test.topDialog()?.querySelector('tbody tr button'),'history preview action missing');
    const rows=[...test.topDialog().querySelectorAll('tbody tr')];test.clickButton('预览',rows.at(-1));await waitFor(()=>test.topDialog()?.querySelector('pre'),'history preview missing');
    assert(!test.topDialog().querySelector('textarea'),'historical preview is editable');test.clickButton('恢复此档案',test.topDialog());await pause();assert(!test.restores.length,'canceled restore wrote data');
    test.confirm=true;test.restoreError=409;test.clickButton('恢复此档案',test.topDialog());await waitFor(()=>[...document.querySelectorAll('.a-toast[role=alert]')].some(message=>message.textContent.includes('冲突')),'restore conflict hidden');assert(test.saved().version===2,'conflict changed saved source');
    test.restoreError=403;test.clickButton('恢复此档案',test.topDialog());await pause();assert(test.saved().version===2,'authorization failure changed config');
    test.restoreError=null;let release;test.restoreGate=new Promise(resolve=>{release=resolve;});test.clickButton('恢复此档案',test.topDialog());test.clickButton('恢复此档案',test.topDialog());await pause();assert(test.topDialog()?.open,'pending restore closed early');release();await waitFor(()=>test.saved().version===3&&!test.topDialog(),'restore failed');
    assert(test.restores.length===1&&test.restores[0].expected_version===2&&test.revisions.size===3,'restore replaced history or used historical CAS');assert(!test.calls.some(call=>call.path==='/tasks'),'restore implicitly deployed');
    assert(!source.querySelector('[type=submit]').disabled&&!source.textContent.includes('测试源码保存失败')&&source.elements.content.value===(engine==='mihomo'?test.saved().content:formatConfigContent(test.saved().content,"JSON"))&&test.root.querySelector('.a-save-state').textContent.includes('已保存'),'successful restore retained the old source conflict or draft');
    test.click('history');await waitFor(()=>test.topDialog()?.querySelector('tbody tr button'),'restored history missing');test.clickButton('预览',test.topDialog().querySelector('tbody tr'));await waitFor(()=>test.topDialog()?.querySelector('pre'),'current archive preview missing');assert(![...test.topDialog().querySelectorAll('button')].some(button=>button.textContent==='恢复此档案'),'current revision permits duplicate restore');test.dispose();
  }
  const readonly=await fixture('xray',{history:true,readonly:true});readonly.click('history');await waitFor(()=>readonly.topDialog()?.querySelector('tbody tr button'),'readonly history missing');readonly.clickButton('预览',[...readonly.topDialog().querySelectorAll('tbody tr')].at(-1));await waitFor(()=>readonly.topDialog()?.querySelector('pre'),'readonly preview missing');assert(![...readonly.topDialog().querySelectorAll('button')].some(button=>button.textContent==='恢复此档案'),'readonly restore exposed');readonly.dispose();
  const stale=await fixture('xray',{history:true});stale.click('history');await waitFor(()=>stale.topDialog()?.querySelector('tbody tr button'),'stale history missing');let release;stale.revisionGate=new Promise(resolve=>{release=resolve;});stale.clickButton('预览',[...stale.topDialog().querySelectorAll('tbody tr')].at(-1));stale.dispose();const next=await fixture('sing-box');release();await pause();assert(!document.querySelector('dialog[open]'),'previous account preview entered new target');next.dispose();
}

async function testCopyInboundConnections() {
  const original=Object.getOwnPropertyDescriptor(navigator,'clipboard');
  let copied=[];
  Object.defineProperty(navigator,'clipboard',{configurable:true,value:{writeText:async value=>{copied.push(value);}}});
  try {
    for(const options of [{},{readonly:true,offline:true},{shared:true},{noTasks:true}]) {
      const test=await fixture('xray',options);
      const source=document.querySelector('.a-main [name=content]'), initial=source.value;
      source.value+='\n ';source.dispatchEvent(new Event('input',{bubbles:true}));
      source.focus();source.setSelectionRange(1,3);
      const control=test.click('复制连接');assert(control,'export reader cannot copy');
      control.click();await waitFor(()=>copied.length>0&&!document.querySelector('[aria-busy=true]'),'copy did not finish');
      assert(test.calls.filter(call=>call.path.includes('/configs/')&&call.path.includes('/client-access?')).length===1,'duplicate copy request');
      assert(copied.length===1&&copied[0].startsWith('ss://'),'wrong clipboard content');
      assert(!test.writes.length&&!test.topDialog()&&source.value===initial+'\n ','copy mutated configuration or lost draft');
      assert(source.selectionStart===1&&source.selectionEnd===3,'copy changed selection');
      copied=[];test.dispose();
    }
    const denied=await fixture('xray',{noPeerRead:true});assert(!denied.click('复制连接'),'export without permission');denied.dispose();
    const stale=await fixture('xray');let release;stale.exportGate=new Promise(resolve=>{release=resolve;});
    stale.click('复制连接');await pause();
    const source=document.querySelector('.a-main [name=content]');source.value+=' ';source.dispatchEvent(new Event('input',{bubbles:true}));
    release();await pause();await pause();assert(!copied.length&&!stale.writes.length,'stale draft request copied');stale.dispose();
    const failed=await fixture('xray');failed.exportFailure=true;failed.click('复制连接');
    await waitFor(()=>document.body.textContent.includes('配置已变化，请重新读取'),'copy failure not shown');
    assert(!copied.length&&!failed.writes.length,'failed export copied or wrote configuration');failed.dispose();
  } finally {if(original)Object.defineProperty(navigator,'clipboard',original);else delete navigator.clipboard;}
}

async function testUDP443Options() {
  const test = await fixture('mihomo', {protocol:'vless'});
  test.click('add'); await ready();
  let form = editor();
  form.elements.protocol.value = 'vless'; form.elements.protocol.dispatchEvent(new Event('change',{bubbles:true}));
  await waitFor(()=>editor()?.elements.block_udp_443, 'UDP 443 option missing'); form = editor();
  assert(form.elements.port.value === '443' && form.elements.block_udp_443.checked, 'new Mihomo VLESS defaults disagree');
  form.elements.port.value = '8443'; form.elements.block_udp_443.checked = false;
  form.elements.port.dispatchEvent(new Event('input',{bubbles:true}));
  form.elements.protocol.value = 'ss2022'; form.elements.protocol.dispatchEvent(new Event('change',{bubbles:true}));
  await waitFor(()=>!editor()?.elements.block_udp_443 && editor()?.elements.method, 'protocol switch retained hidden policy');
  form.elements.protocol.value = 'vless'; form.elements.protocol.dispatchEvent(new Event('change',{bubbles:true}));
  await waitFor(()=>editor()?.elements.block_udp_443, 'VLESS draft missing'); form = editor();
  assert(form.elements.port.value === '8443' && !form.elements.block_udp_443.checked, 'protocol switch reset draft');
  test.confirm = true;
  test.clickButton('重新生成凭据', form);
  await waitFor(()=>test.planRequests.length >= 3 && !document.querySelector('[aria-busy=true]'), 'credential regeneration did not settle');
  assert(form.elements.port.value === '8443' && !form.elements.block_udp_443.checked, 'regeneration changed policy or port');
  form.querySelector('[aria-label="生成监听端口"]').click();
  await waitFor(()=>form.elements.port.value !== '8443', 'explicit port generation ignored');
  assert(test.planRequests.at(-1).input.generate_port === true && !form.elements.block_udp_443.checked, 'explicit generation lost action or policy');
  form.elements.reality_server_name.value = 'tls.example.test';
  test.submit('deploy'); await test.settle(1);
  assert(test.writes[0].input.block_udp_443 === false, 'unchecked policy failed to serialize explicit false');
  const tag = test.writes[0].input.tag; test.select(tag); test.click('modify'); await ready();
  assert(!editor().elements.block_udp_443.checked, 'saved false reopened as true');
  test.dispose();
}

async function testSourceOnlyProjection() {
  for (const engine of ['xray','sing-box','mihomo']) {
    const test=await fixture(engine,{protocol:'vless',plan:{source_only:true},nativeProtocol:'vless'});
    assert([...test.root.querySelectorAll('.a-port-list tbody tr')].every(row=>row.querySelector('[data-column="协议"]').textContent==='vless'),'unmatched VLESS transport did not display its native protocol');
    test.click('modify');
    await waitFor(()=>editor()?.elements.content,'unmatched native inbound did not open complete configuration');
    assert(!editor().elements.protocol&&!test.calls.some(call=>call.path.endsWith("/plans"))&&!test.writes.length,'source-only edit silently selected a preset');
    close(test);await pause();
    test.click('modify');await waitFor(()=>editor()?.elements.content,'custom configuration editor did not reopen');
    test.dispose();
  }
}

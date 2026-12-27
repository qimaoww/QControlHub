import { assert, assertDialogFooter, delay, waitFor, rowAction, centerHit } from "./assertions.mjs";
import { startNativeClients } from "./client-layout.mjs";
import { accountStorage } from "../modules/account-storage.js";

export async function testPortNamesAndRuntimeRefresh({ testAPI }) {
  // A saved grouping is restored asynchronously, before the profiles arrive.
  testAPI.uiPreferences = {revision:1, values:{'client-access':{group_by:'protocol'}}};
  let releaseAccess;
  testAPI.accessGate = new Promise(resolve => { releaseAccess = resolve; });
  const started = startNativeClients();
  const cold = await waitFor(() => document.querySelector('.a-access-workbench[data-loading-visible] .a-access-group-row + .a-skeleton-row'),
    '按协议分组缺少标题和首行占位');
  const anchors = ['.a-access-categories', '.a-access-table-card', '.a-access-group-row'];
  const positions = () => anchors.map(selector => document.querySelector(selector).getBoundingClientRect().top);
  const coldPositions = positions();
  const coldRow = cold.getBoundingClientRect();
  testAPI.accessGate = null;
  releaseAccess();
  await started;
  positions().forEach((top, i) => {
    assert.ok(Math.abs(top - coldPositions[i]) <= 1, `${anchors[i]} 按协议分组位移 ${coldPositions[i]} → ${top}`);
  });
  const loadedRow = document.querySelector('.a-access-group-row + .a-access-row').getBoundingClientRect();
  for (const side of ['top','bottom','left','right']) {
    assert.ok(Math.abs(coldRow[side] - loadedRow[side]) <= 1, `按协议分组首行 ${side}: ${coldRow[side]} → ${loadedRow[side]}`);
  }
  const button=(text,root=document)=>[...root.querySelectorAll('button')].find(control=>control.textContent===text) || (root.matches?.('tr') && rowAction(root,text));
  const dialog=()=>[...document.querySelectorAll('dialog[open]')].at(-1);
  const row = port => [...document.querySelectorAll('tr.a-access-row[data-client-agent]')]
    .find(item => item.querySelector('.a-access-port')?.textContent === String(port));
  const name=port=>row(port)?.querySelector('.a-access-entry strong').textContent;
  const close=async()=>{const box=dialog();if(!box)return;box.querySelector('[aria-label=关闭]').click();await waitFor(()=>!box.isConnected,'client modal did not close');};
  const open=async port=>{await close();button('修改显示参数',row(port)).click();return dialog().querySelector('form');};
  const share=async port=>{await close();button('参数详情',row(port)).click();const value=dialog().querySelector('input[name=export]').value;await close();return value;};
  const refresh=()=>button('刷新');
  const saved=async()=>waitFor(()=>!dialog()&&!document.querySelector('#app[aria-busy]'),'display save did not finish');
  let form=await open(20001);
  assert.equal([...form.querySelectorAll('.a-muted')].filter(item=>item.textContent.includes('ss-rust-1 · ss-rust · 端口 20001')).length,1,'profile scope duplicated');
  const nameBox=form.elements.name.getBoundingClientRect(),addressBox=form.elements.address.getBoundingClientRect();
  assert.ok(addressBox.top>=nameBox.bottom,'field hint overlaps address input');
  form.elements.name.value='香港 & ATT <edge>';
  testAPI.profileSaveFailure=true;form.requestSubmit();
  await waitFor(()=>document.querySelector('dialog[open] .a-toast.error')?.textContent&&!form.querySelector('[type=submit]').disabled,'failed save did not recover');
  assert.ok(form.closest('dialog').open,'failed save closed dialog');
  assert.equal(form.elements.name.value,'香港 & ATT <edge>','failed save lost draft');
  if(new URLSearchParams(location.search).get('preview')==='parameters') { document.documentElement.dataset.clientParametersPreview='ready'; await new Promise(()=>{}); }
  const errorBox = form.closest('dialog');
  const retry = form.querySelector('[type=submit]');
  await Promise.allSettled(errorBox.getAnimations({subtree:true}).filter(animation => animation.effect.getTiming().iterations !== Infinity).map(animation => animation.finished));
  for (const control of [button('取消', form), retry, errorBox.querySelector('.a-dialog-head [aria-label=关闭]'), errorBox.querySelector('.a-toast-close')]) {
    centerHit(control);
  }
  assert.ok(errorBox.querySelector('.a-toast').getBoundingClientRect().bottom <= retry.closest('.a-actions').getBoundingClientRect().top, '报错覆盖弹窗操作栏');
  testAPI.profileSaveFailure=false;
  let release;testAPI.profileSaveGate=new Promise(resolve=>{release=resolve;});
  const calls=testAPI.profileSaves.length;retry.click();form.requestSubmit();
  await waitFor(()=>testAPI.profileSaves.length===calls+1,'save not submitted');
  assert.equal(testAPI.profileSaves.length,calls+1,'duplicate save requests');
  release();testAPI.profileSaveGate=null;await saved();
  assert.equal(name(20001),'香港 & ATT <edge>','first port name not updated');
  assert.equal(row(20001).querySelector('edge'),null,'name not escaped');
  assert.equal(name(20002),'ss-rust-2','rename changed second port');
  assert.equal('address' in testAPI.profileSaves.at(-1),false,'rename fixed automatic address');
  assert.equal('address_mode' in testAPI.profileSaves.at(-1),false,'rename changed protocol stack');
  assert.equal(JSON.stringify(testAPI.profileSaves.at(-1).profile),JSON.stringify({engine:'ss-rust',config_version:8,tag:'ss-rust-1',port:20001}),'write targets wrong profile');
  form=await open(20002);form.elements.name.value='Tokyo 第二端口';form.requestSubmit();await saved();
  assert.equal(name(20002),'Tokyo 第二端口','second name not updated');
  refresh().click();await waitFor(()=>!refresh().disabled,'refresh incomplete');
  assert.equal(name(20001),'香港 & ATT <edge>','refresh mixed names');
  assert.equal(new URL(await share(20002)).hash,'#Tokyo%20%E7%AC%AC%E4%BA%8C%E7%AB%AF%E5%8F%A3','URL lost per-port name');
  form=await open(20001);form.elements.name.value='';form.requestSubmit();await saved();
  assert.equal(name(20001),'ss-rust-1','empty name did not restore tag');
  assert.equal(name(20002),'Tokyo 第二端口','empty name changed second port');
  form=await open(20002);assert.equal(form.elements.address_mode.value,'auto','second port stack not automatic');
  form.elements.address_mode.value='ipv6';form.requestSubmit();await saved();
  assert.equal(testAPI.profileModes[20002],'ipv6','stack not saved per port');
  assert.equal(testAPI.profileSaves.at(-1).profile.config_version, 8, '切换地址不应依赖配置换版');
  assert.ok((await share(20002)).includes('2001:db8::1'),'second URL did not use IPv6');
  assert.equal(testAPI.profileModes[20001]||'auto','auto','second stack leaked to first');
  assert.ok((await share(20001)).includes('edge.example.com'),'first address overwritten');
  form=await open(20001);assert.equal(form.elements.address_mode.value,'auto','first stack inherited second');assert.equal(form.elements.address.value,'','automatic address prefilled');
  form=await open(20002);assert.equal(form.elements.address_mode.value,'ipv6','reopen lost stack');assert.equal(form.elements.address.value,'','automatic port prefilled');
  assert.ok(form.textContent.includes('[2001:db8::1]'),'automatic effective address not explained');
  form.elements.address.value='two.example.com';form.requestSubmit();await saved();
  assert.equal(testAPI.profileAddresses[20002],'two.example.com','manual address not saved per port');
  assert.equal(testAPI.profileAddresses[20001]||'','','manual address leaked to first');
  assert.ok((await share(20002)).includes('two.example.com'),'second URL did not use manual address');
  form=await open(20002);assert.ok(button('恢复自动识别',dialog()),'manual address cannot reset');
  const displayFooter = await assertDialogFooter(dialog(), ['恢复自动识别', '取消', '保存参数']);
  const reset = displayFooter.firstElementChild.getBoundingClientRect();
  assert.ok(Math.abs(reset.left - displayFooter.getBoundingClientRect().left - parseFloat(getComputedStyle(displayFooter).paddingLeft)) < 1,
    'manual address reset is not aligned to the left');
  assert.equal(form.elements.address.value,'two.example.com','manual address not prefilled');
  assert.ok(form.elements.address_mode.disabled,'manual address did not lock stack');
  button('恢复自动识别',dialog()).click();await waitFor(()=>dialog()?.querySelector('h2').textContent==='恢复自动识别','reset lacks confirmation');
  button('恢复自动识别',dialog()).click();await saved();
  assert.equal(testAPI.profileAddresses[20002]||'','','reset did not clear manual address');
  assert.ok((await share(20002)).includes('2001:db8::1'),'reset lost per-port stack');
  assert.equal('address' in testAPI.profileSaves.at(-1),true,'reset omitted explicit address');
  form=await open(20002);assert.equal(form.elements.address_mode.disabled,false,'reset did not unlock stack');assert.equal(form.elements.address.value,'','reset retained manual value');await close();

  location.hash='#settings-node-alpha';
  await waitFor(()=>dialog()?.querySelector('input[name=name]'),'node settings not rendered');
  const settings=dialog(),draft=settings.querySelector('input[name=name]');
  settings.querySelector('[data-ns-tab=core]').click(); draft.value='尚未保存的节点名称';
  const runtime=(installed,version,service_status='running')=>{testAPI.agents=testAPI.agents.map(agent=>agent.id!=='alpha'?agent:{...agent,runtime:{...agent.runtime,'sing-box':{installed,version,service_status}}});};
  const card=()=>settings.querySelector('[data-refresh-key="sing-box"]');
  runtime(true,'1.13.0');await waitFor(()=>card()?.dataset.coreInstalled==='1','installation did not refresh');
  assert.ok(card().textContent.includes('1.13.0'),'installed version missing');
  assert.equal(draft.value,'尚未保存的节点名称','refresh overwrote name draft');
  assert.equal(button('重启',card()).disabled,false,'installed service action disabled');
  runtime(false,'');await waitFor(()=>card()?.dataset.coreInstalled==='0','uninstall did not refresh');
  button('安装内核',card()).click();
  const versionForm=await waitFor(()=>card().querySelector('form.ns-install-form'),'version editor did not open');
  versionForm.elements.release_channel.value='custom';versionForm.elements.release_channel.dispatchEvent(new Event('change',{bubbles:true}));
  versionForm.elements.custom_version.value='1.14.0-draft';
  runtime(true,'1.13.1');await waitFor(()=>card()?.dataset.coreInstalled==='1','settings installation did not refresh');
  assert.ok(card().textContent.includes('1.13.1'),'settings version did not refresh');
  assert.equal(versionForm.elements.custom_version.value,'1.14.0-draft','refresh overwrote version draft');assert.ok(versionForm.isConnected && versionForm.checkVisibility(),'refresh closed version editor');
  runtime(true,'1.13.2','inactive');await waitFor(()=>card().textContent.includes('1.13.2'),'version switch did not refresh');
  assert.ok(card().textContent.includes('已停止'),'service stop missing');
  testAPI.agentsFailure=true;await delay(2200);assert.ok(card().textContent.includes('1.13.2'),'failed refresh lost valid state');
  testAPI.agentsFailure=false;runtime(false,'');await waitFor(()=>card()?.dataset.coreInstalled==='0','polling did not recover');
  button('取消',versionForm).click();
  settings.querySelector('[aria-label=关闭]').click();
  const discard=await waitFor(()=>button('放弃更改',dialog()),'missing node draft confirmation');discard.click();
  await waitFor(()=>!settings.isConnected,'node draft did not close');location.hash='#client-access';await waitFor(()=>row(20001),'could not leave node settings');
  await delay(2200);const before=testAPI.calls.filter(call=>call.path==='/agents').length;await delay(2200);
  assert.equal(testAPI.calls.filter(call=>call.path==='/agents').length,before,'node polling continued after navigation');
}

export async function testClientNodeOrderRuntime({ testAPI }) {
  await startNativeClients();
  const rows=()=>[...document.querySelectorAll('tbody tr.a-access-row[data-client-agent]')];
  const cardNodes=()=>[...new Set([...document.querySelectorAll('[data-client-agent]')].map(el=>el.dataset.clientAgent))].join(',');
  const pickerNodes=()=>[...document.querySelector('.a-main select[name=agent]').options].slice(1).map(option=>option.value).join(',');
  const select=(name,value)=>{const control=document.querySelector(`.a-main select[name="${name}"]`);control.value=value;control.dispatchEvent(new Event('change',{bubbles:true}));};
  assert.equal(cardNodes(),'alpha,bravo,charlie','clients must follow API node list');
  assert.equal(cardNodes(),pickerNodes(),'client/picker order disagree');
  assert.equal(testAPI.nodeOrder.revision,1,'opening clients only reads preference');
  const alphaRows=rows().filter(row=>row.dataset.clientAgent==='alpha');
  assert.equal(alphaRows.map(row=>row.querySelector('.a-access-entry strong').textContent).join(','),'alpha-20002,alpha-20001,alpha-20002,alpha-20001','sorting nodes changed profile order');
  const saved=JSON.stringify(['charlie','delta','bravo','alpha']);
  testAPI.nodeOrder={ids:JSON.parse(saved),revision:2};
  location.hash='#node-settings';
  await waitFor(()=>document.querySelectorAll('article.a-node-card[data-agent-id]').length===4,'nodes did not load');
  assert.equal([...document.querySelectorAll('article.a-node-card[data-agent-id]')].map(card=>card.dataset.agentId).join(','),'charlie,delta,bravo,alpha','nodes ignored saved order');
  location.hash='#client-access';await waitFor(()=>cardNodes()==='charlie,bravo,alpha','client navigation ignored saved order');
  assert.equal(cardNodes(),pickerNodes(),'nodes without exports disrupted client order');
  assert.equal(document.querySelector('select[name=engine]'),null,'obsolete engine filter remains');
  select('agent','alpha');assert.equal(cardNodes(),'alpha','node filtering chose wrong card');
  select('agent','');assert.equal(cardNodes(),'charlie,bravo,alpha','clearing node filter lost order');
  const search=document.querySelector('input[name=search]');search.value='20001';search.dispatchEvent(new Event('input',{bubbles:true}));
  assert.equal(cardNodes(),'charlie,bravo,alpha','profile search lost node order');
  assert.equal(rows().length,4,'profile search did not narrow results');
  [...document.querySelectorAll('button')].find(control=>control.textContent==='重置').click();
  assert.equal(cardNodes(),'charlie,bravo,alpha','clearing filters lost order');
  assert.equal(accountStorage.getItem('qcontrolhub:node-card-order'),saved,'filters rewrote node order');
  testAPI.nodeOrder={ids:['bravo','alpha'],revision:3};testAPI.clientAccessEntries.reverse();
  [...document.querySelectorAll('button')].find(control=>control.textContent==='刷新').click();
  await waitFor(()=>cardNodes()==='bravo,alpha,charlie','refresh ignored updated order');
  assert.equal(cardNodes(),pickerNodes(),'refresh client/picker order disagree');
  const reads=testAPI.calls.length;
  select('agent','bravo');
  assert.equal(cardNodes(),'bravo','不兼容内核让已有客户端看起来为空');
  select('agent','');assert.equal(cardNodes(),'bravo,alpha,charlie');
  assert.equal(testAPI.calls.length,reads,'本地筛选重新读取 API');
  select('agent','bravo');testAPI.clientAccessEntries=testAPI.clientAccessEntries.filter(entry=>entry.agent_id!=='bravo');
  [...document.querySelectorAll('button')].find(control=>control.textContent==='刷新').click();
  await waitFor(()=>!document.querySelector('.a-top button[title=刷新]')?.disabled&&cardNodes()==='alpha,charlie','删除所选节点后未恢复可用配置');
  assert.equal(document.querySelector('select[name=agent]').value,'','失效节点筛选未清除');

  const originalFetch=window.fetch,beforeReadonly=testAPI.calls.filter(call=>call.path==='/agents').length;
  window.fetch=(input,options)=>String(input).endsWith('/auth/session')?Promise.resolve(Response.json({role:'user',user_id:'export-only',permissions:['client-access.read'],csrf_token:'browser-test-csrf'})):originalFetch(input,options);
  try{
    await startNativeClients();
    assert.equal(testAPI.calls.filter(call=>call.path==='/agents').length,beforeReadonly,'只读导出请求了未授权节点目录');
    assert.equal(cardNodes(),'alpha,charlie','无节点目录权限时丢失账号顺序');
    select('agent','alpha');assert.equal(cardNodes(),'alpha','无目录权限不能按已授权导出筛选');
    select('agent','');assert.equal(cardNodes(),'alpha,charlie');
    assert.equal([...document.querySelectorAll('button')].some(control=>control.textContent==='修改显示参数'),false,'导出权限扩大为节点管理权限');
    const added={...structuredClone(testAPI.clientAccessEntries.find(entry=>entry.agent_id==='alpha')),engine:'ss-rust'};
    testAPI.clientAccessEntries.push(added);
    const refresh=()=>[...document.querySelectorAll('button')].find(control=>control.textContent==='刷新');
    const alphaRows=()=>document.querySelectorAll('tbody tr.a-access-row[data-client-agent=alpha]').length;
    refresh().click();await waitFor(()=>alphaRows()===6,'new engine profiles not merged into node');
    testAPI.clientAccessEntries=testAPI.clientAccessEntries.filter(entry=>entry!==added);
    await waitFor(()=>!refresh().disabled,'新增内核刷新没有结束');refresh().click();
    await waitFor(()=>!refresh().disabled&&alphaRows()===4,'removed engine left stale profiles');
    assert.equal(cardNodes(),'alpha,charlie');
  }finally{window.fetch=originalFetch;}
}

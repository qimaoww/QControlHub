import { toast } from './assertions.mjs';
import { assert, pause, waitFor, createConfigFixture as fixture } from './config-fixture.mjs';
import { testOutboundPresetsRuntime } from './config-outbound-presets.mjs';

export const outboundDialog = () => [...document.querySelectorAll('dialog[open]')].at(-1);
export const outboundForm = () => outboundDialog()?.querySelector('form:has([name=fragment])');
export const outboundInput = () => outboundForm()?.elements.fragment;
export async function openOutbound(test, operation, wait = true) {
  test.clickButton('出站', test.row('first'));
  const chooser=outboundDialog(), label={add:'添加并绑定',bind:'绑定已有出站',modify:'修改绑定出站',delete:'删除绑定出站'}[operation];
  test.clickButton(label,chooser);
  if(wait)await waitFor(outboundInput, `${operation} outbound editor missing`);
}
const alert = () => [...document.querySelectorAll('.a-toast.error,.a-validation,.a-field-error')].filter(item=>item.checkVisibility()).map(item=>item.textContent).join(' ');
export async function testConfigOutboundsRuntime() {
  const separated = await fixture('xray');
  const workspace = separated.workspace(), source = JSON.parse(workspace.config.content);
  source.outbounds = source.outbounds.filter(item => !item.tag.startsWith('qch-trf-'));
  workspace.source_content = JSON.stringify(source, null, 2);
  separated.workspaceResponses = [workspace];
  await separated.reenter();
  assert(!document.querySelector('.a-main form [name=content]').value.includes('qch-trf-'), 'workspace reread filled main source with runtime exits');
  separated.clickButton('编辑源码');
  await waitFor(() => outboundDialog()?.querySelector('[name=content]'), 'source editor missing');
  assert(!outboundDialog().querySelector('[name=content]').value.includes('qch-trf-'), 'compiled exits filled editable source');
  assert(separated.saved().content.includes('qch-trf-'), 'source view obscured actual runtime fixture');
  separated.dispose();
  for (const {engine,protocol} of [{engine:'xray'},{engine:'sing-box'},{engine:'xray',protocol:'wireguard'},{engine:'sing-box',protocol:'wireguard'}]) {
    const test=await fixture(engine,{drift:true,protocol}),section=engine==='sing-box'&&protocol==='wireguard'?'endpoints':'inbounds';
    const listeners=JSON.parse(test.saved().content)[section];
    test.clickButton('出站',test.row('first'));const chooser=outboundDialog();
    assert([...chooser.querySelectorAll('button')].filter(button=>button.disabled).length===2,'unbound inbound allows modifying another exit');
    chooser.querySelector('[aria-label=关闭]').click();
    let release;test.workspaceGate=new Promise(resolve=>{release=resolve;});await openOutbound(test,'add',false);
    assert(outboundDialog().querySelector('.a-prepared-content[aria-busy=true]'),'outbound read has no immediate busy state');
    await waitFor(()=>outboundDialog().querySelector('.a-dialog-head[data-loading-visible]'),'slow outbound read lacks progress rail');
    assert(![...outboundDialog().querySelectorAll('.a-notice')].some(el=>el.checkVisibility() && el.innerText.includes('正在读取')),'reading banner displaced outbound fields');
    outboundDialog().querySelector('[aria-label=关闭]').click();release();test.workspaceGate=null;await pause();
    assert(!outboundDialog(),'late read reopened canceled editor');
    await openOutbound(test,'add');let form=outboundForm();
    assert(!form.innerText.includes('入站 first · 端口 21001') && form.querySelector('[data-outbound-value="tag"]').value === 'exit-21001',
      'add dialog should carry the selected inbound without duplicating its summary');
    assert(!outboundDialog().querySelector('form form'),'nested forms break submission ownership');
    const mode=form.querySelector('[data-outbound-mode]');mode.value='json';mode.dispatchEvent(new Event('change',{bubbles:true}));
    outboundInput().value=outboundInput().value.replace('exit-21001','exit-a');outboundInput().dispatchEvent(new Event('input',{bubbles:true}));
    outboundDialog().querySelector('[aria-label=关闭]').click();await pause();assert(outboundInput()?.value.includes('exit-a'),'canceling close discarded draft');
    test.confirm=true;test.gate=new Promise(resolve=>{release=resolve;});test.submit('deploy');test.submit('deploy');await pause();
    assert(form.getAttribute('aria-busy')==='true'&&form.querySelector('fieldset').disabled,'pending outbound save lacks lock');
    outboundDialog().dispatchEvent(new Event('cancel',{cancelable:true}));assert(outboundDialog(),'pending outbound write closed');
    release();await test.settle(1);test.gate=null;
    const routeKey=engine==='xray'?'routing':'route',targetKey=engine==='xray'?'outboundTag':'outbound';
    const root=()=>JSON.parse(test.saved().content),binding=tag=>root()[routeKey].rules.some(rule=>rule[targetKey]===tag);
    assert(test.writes[0].inbound_tag==='first' && test.writes[0].inbound_port===21001 && test.writes[0].path.endsWith('/outbounds')&&binding('exit-a'),'atomic source save lost inbound binding');
    await openOutbound(test,'modify');outboundForm().querySelector('[data-outbound-mode]').value='json';outboundForm().querySelector('[data-outbound-mode]').dispatchEvent(new Event('change',{bubbles:true}));outboundInput().value=outboundInput().value.replace('exit-a','exit-b');test.submit('deploy');await test.settle(2);
    assert(!binding('exit-a')&&binding('exit-b'),'rename failed to update current inbound route');
    await openOutbound(test,'bind');form=outboundForm();assert(outboundInput().readOnly,'existing binding preview is editable');
    form.elements.tag.value='direct';form.elements.tag.dispatchEvent(new Event('change',{bubbles:true}));await waitFor(()=>outboundInput().value.includes('direct'),'binding preview does not follow selected exit');
    test.confirm=false;test.submit('deploy');await pause();assert(test.writes.length===2&&outboundForm(),'canceling rebinding wrote data');
    await waitFor(()=>!form.hasAttribute('aria-busy')&&!form.querySelector('[type=submit]').disabled,'canceled rebinding did not release its form');
    test.confirm=true;test.submit('deploy');await test.settle(3);await openOutbound(test,'modify');
    const heading = outboundDialog().querySelector('.a-dialog-head');
    assert(heading.querySelector('h2').textContent === '编辑出站' && !heading.querySelector('.a-probe-name'), 'edit dialog repeats the tag or node in its heading');
    assert(outboundForm().textContent.includes('所有引用'),'shared edit lacks impact feedback');
    outboundDialog().querySelector('[aria-label=关闭]').click();await pause();
    await openOutbound(test,'bind');outboundForm().elements.tag.value='exit-b';outboundForm().elements.tag.dispatchEvent(new Event('change',{bubbles:true}));test.submit('deploy');await test.settle(4);
    await openOutbound(test,'delete');assert(outboundInput().readOnly&&outboundInput().value.includes('exit-b')&&outboundForm().querySelector('button[type=submit]').classList.contains('danger'),'delete lacks readonly preview/danger action');
    test.confirm=false;test.submit('deploy');await pause();assert(test.writes.length===4&&outboundForm(),'canceling delete wrote data');
    await waitFor(()=>!outboundForm().hasAttribute('aria-busy')&&!outboundForm().querySelector('[type=submit]').disabled,'canceled deletion did not release its form');
    outboundForm().elements.replacement_tag.value='direct';test.confirm=true;test.submit('deploy');await test.settle(5);
    assert(!root().outbounds.some(entry=>entry.tag==='exit-b')&&root()[routeKey].rules.every(rule=>rule[targetKey]==='direct')&&JSON.stringify(root()[section])===JSON.stringify(listeners),'delete left binding or modified another inbound');
    test.dispose();
  }
  for(const status of [200,400,408,409,503,undefined]){
    const test=await fixture('xray');await openOutbound(test,'add');const form=outboundForm(),mode=form.querySelector('[data-outbound-mode]');mode.value='json';mode.dispatchEvent(new Event('change',{bubbles:true}));
    if(status===200){
      outboundInput().value='{"tag":';test.confirm=true;test.submit('deploy');await waitFor(()=>toast('JSON 格式无效'),'invalid JSON has no Chinese correction feedback');
      assert(!test.writes.length&&outboundInput().value==='{"tag":','invalid JSON was submitted or discarded');
      outboundInput().value='{"tag":"exit-21001","protocol":"freedom"}';
    }
    outboundInput().value=outboundInput().value.replace('exit-21001','retained-draft');outboundInput().dispatchEvent(new Event('input',{bubbles:true}));test.sourceFailure={status};test.confirm=true;test.submit('deploy');
    await waitFor(()=>form.getAttribute('aria-busy')!=='true'&&alert(),'failed save has no feedback');
    assert(outboundInput().value.includes('retained-draft')&&!form.querySelector('fieldset').disabled&&!test.writes.length,'failed save lost draft or left inputs locked');
    assert(form.querySelector('button[type=submit]').disabled===(status!==400),'uncertain source result permits duplicate submit');test.dispose();
  }
  const late=await fixture('xray');let release;late.workspaceGate=new Promise(resolve=>{release=resolve;});await openOutbound(late,'add',false);late.dispose();release();await pause();assert(!outboundDialog()&&!late.writes.length,'outbound read escaped session');
  for(const options of [{readonly:true},{noTasks:true},{import:true}]){
    const test=await fixture('xray',options);assert(![...document.querySelectorAll('.a-main button')].some(button=>button.textContent==='出站'),'unauthorized/import source exposes outbound mutation');test.dispose();
  }
  await testOutboundPresetsRuntime();
}

import { testBatchCoreUpdates } from './agent-batch-core.mjs';
import { startNativeNodes } from './agent-detail-actions.mjs';
import { assert, assertOverlayClearance, delay, waitFor, toast } from './assertions.mjs';

export function selectBatch(input, checked = true) { input.checked = checked; input.dispatchEvent(new Event('change', { bubbles: true })); }
export const nativeBatchButton = (text, root = document) => [...root.querySelectorAll('button')].find(item => item.textContent === text);
export async function openNativeBatch(fixture) {
  await startNativeNodes();
  nativeBatchButton('批量操作').click();
  assert.equal(document.querySelectorAll('.a-main input[type=checkbox],.a-probe-batch').length, 0, '父页面残留批量选择');
  const form = await waitFor(() => document.querySelector('dialog[open] form'), '批量操作未直接打开');
  nativeBatchButton('批量操作').click();
  assert.equal(document.querySelectorAll('dialog[open]').length, 1, '重复打开批量弹窗');
  const choices = () => [...form.querySelectorAll('[name^="batch:"]')];
  const all = () => nativeBatchButton('全选', form) || nativeBatchButton('取消全选', form);
  const submit = form.querySelector('[type=submit]');
  assert.equal(form.elements.action.value, 'upgrade-agent', '默认操作不是更新 Agent');
  assert.equal(form.elements.action.options[0].value, 'upgrade-agent', '更新 Agent 不是首项');
  assert.ok(!form.elements.action.querySelector('option[value=status]'), '批量操作残留查询状态');
  assert.ok(submit.disabled && choices().every(input => !input.checked), '首次打开默认选择或允许空提交');
  if (all().disabled) return form;
  all().click();
  assert.equal(all().textContent, '取消全选', '全选按钮未切换');
  const first = choices().find(input => !input.disabled); first.click();
  assert.equal(all().textContent, '全选', '部分选择按钮错误');
  all().click(); assert.equal(all().textContent, '取消全选', '部分选择后全选失败');
  all().click(); assert.ok(submit.disabled && choices().every(input => !input.checked), '取消全选未清空选择');
  all().click();
  if (fixture.mode?.endsWith('mobile')) {
    assert.equal(innerWidth, 390, '批量操作移动视口不正确');
    assert.ok(matchMedia('(pointer:coarse)').matches, '批量操作未使用触摸模拟');
  }
  return form;
}
export async function testStopBatch(fixture, scene) {
  const {testAPI,populatedAgents} = fixture;
  testAPI.agents = structuredClone(populatedAgents);
  if (scene !== 'missing') for (const name of ['third', 'fourth', 'unsent']) testAPI.agents.push(fixture.onlineAgent(name));
  testAPI.taskMode = 'deferred';
  const form = await openNativeBatch({mode:'batch-layout'});
  const box = form.closest('dialog');
  const before = testAPI.pendingTasks.length;
  form.requestSubmit();
  const accept = await waitFor(() => nativeBatchButton('执行批量操作'), '缺少批量确认');
  accept.click();
  const inFlight = scene === 'missing' ? 2 : 4;
  await waitFor(() => testAPI.pendingTasks.length === before+inFlight, '并发任务数量错误');
  assert.equal(new Set(testAPI.pendingTasks.slice(before).map(task => task.payload.batch_id)).size, 1);
  const stop = form.querySelector('[data-batch-stop]');
  if (scene !== 'missing') assert.ok(!stop.hidden && !stop.matches(':disabled'), '无法在请求进行中停止后续下发');
  if (scene === 'stop') return;
  if (scene === 'missing') {
    testAPI.pendingTasks[before].ok({id:'task-alpha'});
    await waitFor(() => testAPI.pendingTasks.length === before+2,'未收到第二个提交');
    testAPI.pendingTasks[before+1].ok({id:'task-bravo'});
    testAPI.taskStates.get('task-alpha').status = 'succeeded';
    testAPI.taskStates.delete('task-bravo');
    await waitFor(() => form.textContent.includes('结果暂不可查'), '回执缺失时未保留提交结果');
    assert.match(form.textContent,/已提交 2，提交失败 0/);
    return;
  }
  stop.click();
  for (const task of testAPI.pendingTasks.slice(before+1)) task.ok({id:'task-'+task.payload.agent_id});
  if (scene) testAPI.pendingTasks[before].ok({id:'task-alpha'});
  else testAPI.pendingTasks[before].fail('未收到提交结果');
  await waitFor(() => box.dataset.batchPhase === 'result', '停止后未显示结果');
  assertOverlayClearance(form.querySelector('.a-batch-targets .a-table-scroll'), '.a-actions button');
  assert.equal(testAPI.pendingTasks.length, before+inFlight, '停止后继续下发');
  assert.match(form.textContent,/未提交 1/);
  if (scene) return;
  assert.match(form.textContent,/待核实 1/);
  assert.ok(nativeBatchButton('重试此项',form.elements['batch:alpha'].closest('tr')).hidden,'响应不明确时允许重复提交');
  box.close();
  const reopened = await openNativeBatch(fixture);
  await waitFor(() => reopened.textContent.includes('已提交 3'), '重开后未按原批次核实在途任务');
  assert.equal(testAPI.pendingTasks.length, before+inFlight, '恢复批次重复创建了任务');
  reopened.closest('dialog').close();
}
export async function testAgentBatchActions(fixture) {
  await testStopBatch(fixture);
  await testBatchAgentVersions(fixture);
  const { testAPI, onlineAgent, populatedAgents } = fixture;
  testAPI.taskMode = 'immediate';
  testAPI.agents = populatedAgents.map(agent => structuredClone(agent));
  const form = await openNativeBatch(fixture);
  const box = form.closest('dialog'), choose = id => form.elements[`batch:${id}`];
  const row = id => choose(id).closest('tr');
  const change = (name, value) => { form.elements[name].value = value; form.elements[name].dispatchEvent(new Event('change', { bubbles: true })); };
  const idle = () => waitFor(() => !document.querySelector('#app[aria-busy=true]'), '批量操作未结束');
  const refresh = async () => {
    const before = testAPI.calls.length;
    document.dispatchEvent(new Event('visibilitychange'));
    await waitFor(() => testAPI.calls.slice(before).some(call => call.path === '/agents'), '恢复可见后未重新读取节点');
  };
  const writes = () => testAPI.pendingTasks.length;
  const submit = form.querySelector('[type=submit]');
  const confirm = async () => {
    if (box.dataset.batchPhase === 'result') nativeBatchButton('返回选择', box).click();
    form.requestSubmit();
    return await waitFor(() => [...document.querySelectorAll('dialog[open]')].find(item => item !== box), '批量确认未打开');
  };
  assert.equal(form.querySelectorAll('input[type=checkbox]').length, 4, '批量目标缺失');
  change('action', 'upgrade-agent');
  assert.ok(choose('charlie').disabled && !choose('charlie').checked && row('charlie').textContent.includes('离线'), '离线节点仍可更新');
  assert.ok(choose('delta').disabled && !choose('delta').checked && row('delta').textContent.includes('旧版 Agent'), '旧 Agent 仍可更新');
  assert.ok(choose('alpha').checked && choose('bravo').checked, '合格节点选择丢失');
  testAPI.taskMode = 'deferred';
  const beforeCancel = writes();
  const canceled = await confirm();
  nativeBatchButton('取消', canceled).click(); await idle();
  assert.equal(writes(), beforeCancel, '取消批量确认仍提交任务');
  assert.ok(box.open && !submit.disabled && choose('alpha').checked && choose('bravo').checked, '取消确认丢失选择或未解锁');
  assert.equal(document.querySelectorAll('dialog[open]').length, 1, '取消确认残留额外弹窗');
  // A new authoritative read after confirmation must reject every newly ineligible target.
  for (const [action, mutate] of [
    ['upgrade-agent', agent => { agent.status = 'offline'; }],
    ['upgrade-agent', agent => { agent.features = []; }],
    ['restart', agent => { agent.runtime.mihomo.installed = false; }],
  ]) {
    testAPI.agents = populatedAgents.map(agent => structuredClone(agent));
    await refresh();
    if (box.dataset.batchPhase === 'result') nativeBatchButton('返回选择', box).click();
    change('action', action);
    for (const id of ['alpha', 'bravo', 'delta']) selectBatch(choose(id), id === 'alpha');
    const before = writes(), confirmation = await confirm();
    mutate(testAPI.agents[0]);
    nativeBatchButton('执行批量操作', confirmation).click(); await idle();
    assert.equal(writes(), before, '确认后仍向失效节点提交');
    assert.ok(row('alpha').textContent.includes('离线') || row('alpha').textContent.includes('旧版 Agent') || row('alpha').textContent.includes('未安装'), '失效原因未呈现');
  }
  testAPI.agents = populatedAgents.map(agent => structuredClone(agent)); await refresh();
  nativeBatchButton('返回选择', box).click(); change('action', 'upgrade-agent');
  selectBatch(choose('alpha')); selectBatch(choose('bravo'));
  let confirmation = await confirm(); form.requestSubmit();
  assert.equal(document.querySelectorAll('dialog[open]').length, 2, '重复提交打开额外确认');
  let next = writes(); nativeBatchButton('执行批量操作', confirmation).click();
  await waitFor(() => writes() === next + 2, '独立节点没有并发提交');
  assert.equal(testAPI.pendingTasks[next].payload.agent_id, 'alpha');
  assert.ok(submit.disabled && form.elements.action.matches(':disabled') && form.elements.engine.matches(':disabled') && choose('alpha').matches(':disabled'), '提交没有锁定表单');
  assert.ok(choose('alpha').checked && choose('bravo').checked, '提交清除选择');
  testAPI.pendingTasks[next++].ok({ id: 'task-alpha' });
  await waitFor(() => writes() === next + 1, '第二个并发任务缺失');
  assert.equal(testAPI.pendingTasks[next].payload.agent_id, 'bravo');
  testAPI.pendingTasks[next++].fail('bravo temporary failure',409); await idle();
  assert.ok(form.textContent.includes('已提交 1，提交失败 1') && box.dataset.batchPhase === 'result' && toast('已提交 1，提交失败 1')?.closest('dialog[open]') && !form.querySelector('.a-notice'), '部分失败汇总错误');
  assert.ok(nativeBatchButton('重试此项', row('bravo')) && !nativeBatchButton('重试此项', row('bravo')).hidden, '失败节点不能重试');
  nativeBatchButton('重试此项', row('bravo')).click();
  await waitFor(() => writes() === next + 1, '部分失败重试未提交');
  testAPI.pendingTasks[next++].ok({ id: 'task-bravo-retry' }); await idle();
  assert.ok(nativeBatchButton('重试此项', row('bravo')).hidden && form.textContent.includes('已提交 2，提交失败 0'), '重试结果未更新');
  const accepted = testAPI.taskStates.get('task-bravo-retry');
  testAPI.taskStates.delete(accepted.id);
  await waitFor(() => form.textContent.includes('结果暂不可查'), '缺少任务时抹除了提交结果');
  assert.match(form.textContent,/已提交 2，提交失败 0/);
  assert.ok(nativeBatchButton('任务详情',row('bravo')).hidden && nativeBatchButton('重试此项',row('bravo')).hidden,
    '不可查询的任务不应展示详情或允许重复提交');
  testAPI.taskStates.set(accepted.id, {...accepted,status:'succeeded'});
  await waitFor(() => row('bravo').textContent.includes('执行成功'), '恢复读取后未更新回执');
  assert.equal(writes(),next,'恢复查询意外重新提交');
  confirmation = await confirm(); nativeBatchButton('执行批量操作', confirmation).click();
  await waitFor(() => writes() === next + 2, '全部失败未并行提交');
  for (const id of ['alpha', 'bravo']) {
    assert.equal(testAPI.pendingTasks[next].payload.agent_id, id);
    testAPI.pendingTasks[next++].fail(`${id} temporary failure`,409);
  }
  await idle();
  assert.equal([...form.querySelectorAll('button')].filter(button => button.textContent === '重试此项' && !button.hidden).length, 2, '全部失败未保留两个重试入口');
  if (new URLSearchParams(location.search).has('preview')) {
    document.documentElement.dataset.batchPreview = 'ready';
    await new Promise(() => {});
  }
  const route = location.hash, firstRow = row('alpha'), body = box.querySelector('.a-dialog-body');
  body.scrollTop = 43; const scroll = body.scrollTop;
  const calls = path => testAPI.calls.filter(call => call.method === 'GET' && call.path === path).length;
  const beforePoll = calls('/agents'), beforeOverview = calls('/overview'), beforeEnrollment = calls('/enrollment-tokens');
  const reason = row('alpha').querySelector('details.a-batch-receipt');
  assert.ok(reason && !reason.open && reason.textContent.includes('alpha temporary failure'), '失败原因应可按需查看');
  reason.open = true;
  const failedResults = ['alpha', 'bravo'].map(id => row(id).lastElementChild.textContent);
  testAPI.agents[0].runtime['sing-box'] = { installed: true, service_status: 'active' };
  await delay(6500);
  assert.ok(calls('/agents') >= beforePoll + 3 && calls('/agents') <= beforePoll + 8, '持续刷新次数失去边界');
  assert.equal(calls('/overview'), beforeOverview, '轮询重复读取仪表盘');
  assert.equal(calls('/enrollment-tokens'), beforeEnrollment, '轮询重复读取接入记录');
  assert.equal(row('alpha'), firstRow, '持续刷新重建批量结果');
  assert.ok(reason.isConnected && reason.open, '刷新收起了正在查看的失败原因');
  assert.ok(form.isConnected && choose('alpha').checked && choose('bravo').checked, '刷新丢失结果或选择');
  assert.equal(location.hash, route); assert.equal(body.scrollTop, scroll, '刷新改变滚动位置');
  for (const [index, id] of ['alpha', 'bravo'].entries()) assert.equal(row(id).lastElementChild.textContent, failedResults[index], '刷新丢失失败详情');
  nativeBatchButton('重试此项', row('alpha')).click(); nativeBatchButton('重试此项', row('bravo')).click(); form.requestSubmit();
  await waitFor(() => writes() === next + 1, '失败重试未提交'); await delay(30);
  assert.equal(writes(), next + 1, '重试未阻止并行提交');
  assert.ok(form.elements.action.matches(':disabled') && choose('bravo').matches(':disabled') && submit.matches(':disabled'), '重试未锁定所有操作');
  testAPI.pendingTasks[next++].fail('alpha retry still failing · ' + '连接错误详情'.repeat(50),409); await idle();
  nativeBatchButton('重试此项', row('alpha')).click();
  await waitFor(() => writes() === next + 1, '重试失败后不能再次重试');
  testAPI.pendingTasks[next++].ok({ id: 'task-alpha-retry' }); await idle();
  testAPI.taskStates.set('task-alpha-retry', { id: 'task-alpha-retry', agent_id: 'alpha', status: 'succeeded' }); await refresh();
  assert.ok(row('alpha').textContent.includes('执行成功'), '任务状态刷新未区分提交与执行结果');
  testAPI.agents[1].status = 'offline'; await refresh();
  const retry = nativeBatchButton('重试此项', row('bravo'));
  assert.ok(retry.disabled, '离线节点重试未禁用');
  retry.dispatchEvent(new MouseEvent('click')); await idle(); assert.equal(writes(), next, '失效重试仍实际提交');
  testAPI.agents[0].runtime['sing-box'].installed = false;
  await refresh();
  nativeBatchButton('返回选择', box).click();
  await testBatchCoreUpdates({ testAPI, form });
  const shared = { ...onlineAgent('shared-batch'), can_manage: false, features: ['shared-core-lifecycle-v1'],
    shared_allocation: { enabled: true, status: 'accepted', owner_id: 'owner-one' } };
  shared.runtime.mihomo.instance = { id: 'instance-one', created: true, deployed_version: 1 };
  testAPI.agents = [shared];
  const sharedForm = await openNativeBatch(fixture);
  sharedForm.elements.action.value = 'restart'; sharedForm.elements.action.dispatchEvent(new Event('change', { bubbles: true }));
  sharedForm.elements['batch:shared-batch'].click();
  const sharedBefore = writes(); sharedForm.requestSubmit();
  const sharedConfirm = await waitFor(() => [...document.querySelectorAll('dialog[open]')].find(item => item !== sharedForm.closest('dialog')), '共享批量操作没有确认');
  shared.runtime.mihomo.instance.id = 'instance-two';
  nativeBatchButton('执行批量操作', sharedConfirm).click(); await idle();
  assert.equal(writes(), sharedBefore, '确认后把操作转到另一个共享实例');
  assert.ok(sharedForm.textContent.includes('目标实例已变化'), '实例变化没有提示');
  const current = await openNativeBatch(fixture);
  for (const action of ['upgrade-agent', 'install']) {
    current.elements.action.value = action; current.elements.action.dispatchEvent(new Event('change', { bubbles: true }));
    assert.ok(current.elements['batch:shared-batch'].disabled, '共享批量操作允许管理宿主');
    current.requestSubmit(); await idle(); assert.equal(writes(), sharedBefore, '共享批量操作提交宿主任务');
  }
}

async function testBatchAgentVersions(fixture) {
  const { testAPI, onlineAgent, populatedAgents } = fixture;
  testAPI.agents = populatedAgents.map(agent => ({ ...structuredClone(agent), agent_up_to_date: agent.id === 'bravo' }));
  if (location.hash === '#node-settings?preview=batch-current') {
    await startNativeNodes();
    nativeBatchButton('批量操作').click();
    await new Promise(() => {});
  }

  const beforeReview = onlineAgent('current-before-review'), afterReview = onlineAgent('current-after-review');
  testAPI.agents.push(beforeReview, afterReview, onlineAgent('current-at-submit'));
  const form = await openNativeBatch(fixture);
  const box = form.closest('dialog'), current = form.elements['batch:bravo'];
  assert.ok(current.disabled && !current.checked && current.closest('tr').textContent.includes('已是最新版'),
    '全选包含最新版节点或未显示版本状态');
  const changeAction = action => {
    form.elements.action.value = action;
    form.elements.action.dispatchEvent(new Event('change', { bubbles: true }));
  };
  changeAction('restart');
  assert.ok(!current.disabled, '版本状态影响非 Agent 更新操作');
  changeAction('upgrade-agent');
  assert.ok(current.disabled && !current.checked, '切换回 Agent 更新未恢复版本限制');

  testAPI.taskMode = 'deferred';
  const before = testAPI.pendingTasks.length;
  beforeReview.agent_up_to_date = true;
  form.requestSubmit();
  const confirmation = await waitFor(() => [...document.querySelectorAll('dialog[open]')].find(item => item !== box),
    '版本变化后其余节点未进入确认');
  assert.ok(confirmation.textContent.includes('3 个节点') && !confirmation.textContent.includes('CURRENT-BEFORE-REVIEW'),
    '核对时未移除已更新的节点');
  afterReview.agent_up_to_date = true;
  nativeBatchButton('执行批量操作', confirmation).click();
  await waitFor(() => testAPI.pendingTasks.length === before + 2, '未提交两个可更新节点');
  const alpha = testAPI.pendingTasks[before];
  assert.ok(alpha.payload.agent_id === 'alpha' && alpha.payload.skip_if_current === true, '批量请求未启用服务端版本复核');
  alpha.ok({ id: 'task-alpha-current-test' });
  await waitFor(() => testAPI.pendingTasks.length === before + 2, '确认后已更新的节点未跳过');
  const race = testAPI.pendingTasks[before + 1];
  assert.equal(race.payload.agent_id, 'current-at-submit', '向已更新节点提交了任务');
  race.skip();
  await waitFor(() => box.dataset.batchPhase === 'result', '跳过后没有结果');
  assert.ok(form.textContent.includes('已提交 1，提交失败 0，已跳过 2'), '跳过被误算为提交失败');
  for (const id of ['current-after-review', 'current-at-submit']) {
    const row = form.elements[`batch:${id}`].closest('tr');
    assert.ok(row.textContent.includes('已是最新版') && row.textContent.includes('已跳过'), '跳过原因未呈现');
    assert.ok(nativeBatchButton('重试此项', row).hidden, '跳过的节点提供了重试入口');
  }
  box.querySelector('[aria-label=关闭]').click();
}

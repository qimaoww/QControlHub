import { assert, waitFor, toast, resizeViewport } from "./assertions.mjs";
import { testAgentOverview } from './agent-overview.mjs';
import { testAgentRenameActions } from './agent-rename-actions.mjs';
import { testAgentDeleteActions } from './agent-delete-actions.mjs';

const discoveryReason = 'sing-box.service：服务正在运行，受进程隔离限制无法核验运行上下文；如需导入请先停止该外部服务后重试';
const runtimeVersions = {
  mihomo: ['Mihomo Meta v1.19.34 linux amd64 with go1.26.11 Wed Nov 11 06:48:49 UTC 2026', 'v1.19.34'],
  'sing-box': ['sing-box version 1.14.4', 'v1.14.4'],
  xray: ['Xray 26.2.6 (Xray, Penetrates Everything.) 5a229d1 (go1.26.1 linux/amd64)', 'v26.2.6'],
  'ss-rust': ['shadowsocks 1.25.0', 'v1.25.0'],
};

function versionTestAgent(onlineAgent) {
  const agent = onlineAgent('runtime-parity');
  agent.features.push('import-isolation-v1');
  agent.capabilities = Object.keys(runtimeVersions);
  agent.runtime = Object.fromEntries(Object.entries(runtimeVersions).map(([engine, [version]]) =>
    [engine, {installed: true, service_status: 'running', version}]));
  agent.runtime['sing-box'].existing_config_unsupported_reason = discoveryReason;
  return agent;
}

export async function testAgentDetailActions(fixture) {
  const { testAPI, populatedAgents } = fixture;
  testAPI.agents = populatedAgents.map(agent => structuredClone(agent));
  await startNativeNodes();
  location.hash = '#settings-node-alpha';
  const box = await waitFor(() => document.querySelector('dialog[open] input[name=name]')?.closest('dialog'), '单节点设置未打开');
  const button = (text, root = document) => [...root.querySelectorAll('button')].find(item => item.textContent === text);
  assert.equal(box.querySelector('.a-probe-batch,form[name=enrollment]'), null, '单节点设置包含聚合操作');
  await testSettingsPanels(box, testAPI);
  const reads = testAPI.calls.filter(call => call.path === '/agents/alpha/enrollment-command').length;
  const credentials = testAPI.calls.filter(call => /enrollment-token/.test(call.path) && call.method === 'POST').length;
  box.querySelector('[data-ns-tab=maintenance]').click();
  let previous;
  for (let index = 0; index < 2; index++) {
    button('查看安装命令', box).click();
    const command = await waitFor(() => [...document.querySelectorAll('dialog[open] pre')].at(-1), '节点安装命令未打开');
    assert.match(command.textContent, /browser-test-enrollment/);
    assert.ok(parseFloat(getComputedStyle(command).paddingTop) <= 20, '内联安装命令框上方残留空白带');
    assert.ok(command.closest('.nm-install-inline')?.querySelector('.nm-install-head'), '内联安装命令未将复制与收起放入标题栏');
    if (previous) assert.equal(command.textContent, previous, '重复查看生成不同安装凭据');
    previous = command.textContent;
    await waitFor(() => !document.querySelector('#app[aria-busy=true]'), '命令读取未结束');
    button('收起命令',box).click();
    await waitFor(() => document.querySelectorAll('dialog[open]').length === 1, '关闭命令后节点设置丢失');
  }
  assert.equal(testAPI.calls.filter(call => call.path === '/agents/alpha/enrollment-command').length, reads + 2);
  assert.equal(testAPI.calls.filter(call => /enrollment-token/.test(call.path) && call.method === 'POST').length, credentials, '读取节点命令创建新凭据');
  box.querySelector('[aria-label=关闭]').click();
  testAPI.agents = populatedAgents.map(agent => structuredClone(agent));
  await testNativeNodeTaskLifecycle(fixture);
}

async function testSettingsPanels(box, testAPI) {
  const nodePanel = box.querySelector('[data-settings-panel=node]'), corePanel = box.querySelector('[data-settings-panel=core]');
  const name = box.querySelector('input[name=name]'), original = name.value;
  assert.ok(!corePanel.hidden && box.getAttribute('aria-label')==='节点设置','旧节点深链接未进入当前节点内核设置');
  box.querySelector('[data-ns-tab=node]').click();
  assert.ok(!nodePanel.hidden && corePanel.hidden,'基本资料不可访问');
  async function switchDraft(tab) {
    box.querySelector('[data-ns-tab='+tab+']').click();
    const confirm = await waitFor(()=>[...document.querySelectorAll('dialog[open]')].find(d=>d.querySelector('h2')?.textContent==='保留并切换'),'切换未确认草稿');
    [...confirm.querySelectorAll('button')].find(b=>b.textContent==='保留并切换').click();
    await waitFor(()=>!box.querySelector('[data-settings-panel='+tab+']').hidden,'分组未切换');
  }
  assert.ok(!nodePanel.querySelector('[data-core-installed],[data-engine-capability]'), '节点设置混入内核操作');
  assert.ok(!corePanel.querySelector('[name=name],[data-agent-timezone]'), '内核设置混入节点表单');
  assert.equal(nodePanel.querySelectorAll('.a-card').length, 0, '节点设置基本资料残留嵌套 .a-card');
  assert.equal(box.querySelectorAll('[data-settings-panel=ports] .a-card').length, 0, '节点设置代理与端口残留嵌套 .a-card');
  const maintPanel = box.querySelector('[data-settings-panel=maintenance]');
  assert.ok(!maintPanel.textContent.includes('节点维护'), '维护页残留重复的节点维护叠字标题');
  assert.equal(getComputedStyle(maintPanel.querySelector('.ns-danger')).borderTopColor, 'rgb(228, 228, 231)', '危险操作区仍残留粉框');
  const editLinks = [...corePanel.querySelectorAll('a[href^="#live-config"]')];
  assert.ok(editLinks.length > 0 && editLinks.every(a => !a.classList.contains('primary')), '底栏存在保存更改主按钮时卡片内编辑配置仍为主按钮');
  name.value = '未提交的节点名称'; name.focus(); name.setSelectionRange(1, 3);
  const top = box.scrollTop;
  testAPI.agents[0].metrics.network_rx_bps = 1048576;
  await waitFor(() => document.querySelector('.a-node-card[data-agent-id=alpha] [data-reading=rx]').textContent === '1.00', '节点未实时更新');
  assert.ok(!nodePanel.querySelector('.a-probe-network,.a-probe-meters,[data-ip-family]'), '节点设置重复列表概览');
  assert.equal(document.activeElement, name, '设置刷新丢失焦点'); assert.equal(name.selectionStart, 1, '设置刷新丢失选择'); assert.equal(box.scrollTop, top, '设置刷新重置滚动');
  await switchDraft('core');
  const capability = corePanel.querySelector('[data-engine-capability=xray]');
  const before = capability.checked; capability.click();
  const stable = corePanel.querySelector('.ns-cap-form');
  testAPI.agents[0].runtime.mihomo.version = 'v1.2.3';
  await waitFor(() => corePanel.textContent.includes('v1.2.3'), '内核设置未实时更新');
  assert.equal(corePanel.querySelector('.ns-cap-form'), stable, '刷新重建能力表单'); assert.equal(capability.checked, !before, '刷新覆盖能力草稿');
  assert.equal(corePanel.hidden, false, '刷新重置当前设置分区');
  for (const engine of ['mihomo', 'xray', 'sing-box', 'ss-rust']) {
    const card = corePanel.querySelector(`[data-refresh-key="${engine}"]`);
    assert.ok(card.querySelector(`[data-engine-capability="${engine}"]`), '能力设置与对应内核未归组');
    assert.equal(card.querySelectorAll('[type=submit]').length, 0, '内核卡片保留重复保存按钮');
  }
  assert.equal(corePanel.querySelectorAll('[type=submit]').length, 1, '内核能力未使用统一保存入口');
  await switchDraft('node');
  assert.equal(name.value, '未提交的节点名称', '分区切换丢失名称草稿');
  await switchDraft('core'); assert.equal(capability.checked, !before, '分区切换丢失能力草稿'); capability.click();
  [...box.querySelectorAll('button')].find(control => control.matches('[data-ns-tab=node]')).click(); name.value = original;
}

export async function startNativeNodes() {
  window.dispatchEvent(new Event('pagehide'));
  document.querySelectorAll('link[rel=stylesheet]').forEach(link => link.remove());
  const style = Object.assign(document.createElement('link'), { rel: 'stylesheet', href: '/assets/analytics/theme.css' });
  document.head.append(style);
  await new Promise((resolve, reject) => { style.onload = resolve; style.onerror = reject; });
  document.body.replaceChildren(Object.assign(document.createElement('div'), { id: 'app' }));
  history.replaceState(null, '', '#node-settings');
  const session = await (await fetch('/api/v1/auth/session')).json();
  const { startAnalytics } = await import('../analytics/app.js');
  startAnalytics({ app: document.querySelector('#app'), session });
  await waitFor(() => document.querySelector('.a-probe-toolbar'), '新主题节点未加载');
}

export async function openNodeSettings(id) {
  const tile = id ? document.querySelector(`article[data-agent-id="${CSS.escape(id)}"]`) : document.querySelector('article[data-agent-id]');
  const trigger = [...tile.querySelectorAll('footer button')].find(control=>control.textContent==='节点设置');
  trigger.click();
  await waitFor(() => document.querySelector('dialog[open] [data-settings-panel]'), '设置没有从详情直接打开');
}

export function openCoreSettings(box) {
  [...box.querySelectorAll('button')].find(control => control.matches('[data-ns-tab=core]')).click();
  assert.ok(!box.querySelector('[data-settings-panel=core]').hidden && box.querySelector('[data-settings-panel=node]').hidden, '节点与内核设置未独立切换');
}

export async function testWriteOnlyCoreUninstall({ testAPI }) {
  await startNativeNodes();
  const button = (text, root = document) => [...root.querySelectorAll('button')].find(item => item.textContent === text);
  await openNodeSettings('alpha');
  const settings = await waitFor(() => [...document.querySelectorAll('dialog[open]')].find(box => box.matches('.ns-dialog')), '节点设置未打开');
  openCoreSettings(settings);
  const service = settings.querySelector('[data-refresh-key=mihomo]');
  const uninstall = await waitFor(() => button('卸载内核', service), '只有执行权的节点所有者不能卸载内核');
  assert.ok(!uninstall.disabled, '只有执行权的所有者卸载入口不可用');
  testAPI.taskMode = 'deferred';
  uninstall.click();
  const confirm = await waitFor(() => [...document.querySelectorAll('dialog[open]')].find(box => box.querySelector('h2')?.textContent === '卸载内核'), '卸载确认弹窗未出现');
  button('卸载内核', confirm).click();
  const request = await waitFor(() => testAPI.pendingTasks.find(item => item.payload.action === 'uninstall'), '没有提交卸载任务');
  assert.equal(uninstall.disabled, true, '卸载请求尚未返回时按钮没有锁定');
  request.ok({ id: 'uninstall-writeonly-task' });
  await waitFor(() => !uninstall.disabled, '无法读取任务状态后卸载按钮没有恢复');
  const reads = testAPI.calls.filter(call => call.path === '/agents').length;
  button('刷新', document.querySelector('.a-top')).click();
  await waitFor(() => testAPI.calls.filter(call => call.path === '/agents').length > reads, '节点状态没有刷新');
  assert.equal(uninstall.disabled, false, '刷新后卸载按钮再次卡在等待状态');
  assert.equal(testAPI.calls.some(call => call.path === '/tasks/uninstall-writeonly-task'), false, '没有 tasks.read 权限时仍轮询受保护的任务详情');
  assert.ok(!settings.querySelector('input[name=name], [data-engine-capability]'), '执行任务权限扩大为 Agent 设置修改权限');
  const editable = [...settings.querySelectorAll('[data-agent-timezone-form] input, [data-agent-timezone-form] select, [data-agent-timezone-form] button[type=submit]')].filter(control => !control.matches(':disabled'));
  assert.equal(editable.length, 0, `执行任务权限扩大为时区修改权限：${editable.map(control => control.outerHTML).join('')}`);
}

export async function testNativeNodeTaskLifecycle(fixture) {
  const params = new URLSearchParams(location.hash.split('?')[1]);
  const runtimePreview = params.get('runtime-preview'), preview = params.get('capability-preview');
  const isPreview = new URLSearchParams(location.search).has('preview');
  if (isPreview && runtimePreview) {
    const { testAPI, onlineAgent } = fixture;
    const agent = versionTestAgent(onlineAgent);
    if (runtimePreview === 'long') agent.runtime.mihomo.version = `Mihomo Meta alpha-${'3d12ab'.repeat(35)} linux amd64`;
    if (runtimePreview === 'uninstalled') agent.runtime['sing-box'].installed = false;
    testAPI.agents = [agent];
    await startNativeNodes();
    if (runtimePreview === 'import') location.hash = '#live-config?agent=runtime-parity&engine=sing-box&source=import';
    else { await openNodeSettings(agent.id); openCoreSettings(document.querySelector('dialog.ns-dialog[open]')); }
    return;
  }
  if (isPreview && ['pending', 'running', 'failed', 'succeeded'].includes(preview)) {
    const { testAPI, onlineAgent } = fixture;
    const agent = onlineAgent('native-guard');
    agent.runtime.xray = { installed: false };
    agent.capability_transitions = {
      mihomo: { task_id: 'preview-transition', status: preview, enabled: true,
        ...(preview === 'failed' ? { error: '服务未能启动' } : {}) },
      xray: { task_id: 'preview-uninstalled', status: 'failed', enabled: true },
    };
    testAPI.agents = [agent];
    await startNativeNodes();
    return;
  }
  if (fixture.mode.endsWith('mobile')) {
    assert.equal(innerWidth, 390, '节点任务移动回归没有使用 390px 视口');
    assert.ok(matchMedia('(pointer:coarse)').matches, '节点任务移动回归未启用触摸模拟');
  }
  // The admin journey already completed the same overview before opening settings.
  if (fixture.mode !== 'admin') await testAgentOverview(fixture);
  if (fixture.mode.startsWith('node-task-lifecycle')) {
    await testNativeInstallSource(fixture);
    await testNativeRuntimeRefresh(fixture);
    await testManagedVersionPresentation(fixture);
  }
  const { testAPI, onlineAgent } = fixture;
  testAPI.agents = [onlineAgent('native-guard')];
  testAPI.taskMode = 'deferred';
  await startNativeNodes();
  const button = (text, root = document) => [...root.querySelectorAll('button')].find(item => item.textContent === text);
  const modal = () => [...document.querySelectorAll('dialog[open]')].at(-1);
  await openNodeSettings();
  const settings = await waitFor(() => modal()?.matches('.ns-dialog') && modal(), '节点设置未打开');
  openCoreSettings(settings);
  const refresh = () => button('刷新', document.querySelector('.a-top')).click();
  const core = () => settings.querySelector('[data-refresh-key=mihomo]');
  const uninstall = () => button('卸载内核', core());
  const writes = () => testAPI.submittedTasks.filter(task => task.action === 'uninstall');
  const before = writes().length;
  uninstall().click(); uninstall().click();
  await waitFor(() => modal()?.querySelector('h2')?.textContent === '卸载内核', '卸载没有确认');
  assert.equal(document.querySelectorAll('dialog[open]').length, 2, '卸载确认允许重入');
  button('取消', modal()).click();
  await waitFor(() => !uninstall().disabled, '取消卸载未解锁');
  assert.equal(writes().length, before, '取消卸载仍提交');
  uninstall().click();
  await waitFor(() => modal()?.querySelector('h2')?.textContent === '卸载内核', '离线测试无确认');
  testAPI.agents[0].status = 'offline';
  button('卸载内核', modal()).click();
  await waitFor(() => core() && uninstall().disabled && settings.textContent.includes('离线'), '确认后未复查最新在线状态');
  assert.equal(writes().length, before, '确认期间离线仍卸载');
  testAPI.agents[0].status = 'online';
  button('刷新', document.querySelector('.a-top')).click();
  await waitFor(() => !uninstall().disabled, '上线未恢复卸载');
  for (const [id, terminal] of [['native-uninstall-failed', 'failed'], ['native-uninstall-success', 'succeeded']]) {
    uninstall().click();
    await waitFor(() => modal()?.querySelector('h2')?.textContent === '卸载内核', '重试缺少确认');
    button('卸载内核', modal()).click();
    const request = await waitFor(() => testAPI.pendingTasks.find(task => task.payload.action === 'uninstall' && !task.nativeConsumed), '卸载未提交');
    request.nativeConsumed = true;
    request.ok({ id });
    await waitFor(() => modal()?.querySelector('h2')?.textContent === '任务详情', '卸载未显示任务结果');
    modal().querySelector('[aria-label=关闭]').click();
    await waitFor(() => !document.querySelector('#app[aria-busy=true]'), '提交锁未释放');
    assert.ok(uninstall().disabled, '任务等待期间允许再次卸载');
    const count = writes().length; uninstall().click(); assert.equal(writes().length, count, '等待期间重复卸载');
    testAPI.taskStates.set(id, { id, status: terminal });
    if (terminal === 'succeeded') testAPI.agents[0].runtime.mihomo.installed = false;
    button('刷新', document.querySelector('.a-top')).click();
    await waitFor(() => terminal === 'failed' ? uninstall() && !uninstall().disabled : core()?.dataset.coreInstalled === '0' && !uninstall(), '任务终态未解除等待或更新安装状态');
  }
  testAPI.agents[0].runtime.mihomo.installed = true;
  testAPI.agents[0].capabilities = ['sing-box'];
  button('刷新', document.querySelector('.a-top')).click();
  await waitFor(() => core()?.dataset.capabilityEnabled === '0', '关闭能力丢失已安装内核');
  assert.ok(uninstall() && !uninstall().disabled, '关闭能力后无法卸载已安装内核');
  assert.ok(button('切换版本', core()).disabled, '关闭能力后仍允许版本安装');
  for (const label of ['查询状态', '启动', '停止', '重启']) assert.ok(button(label, core()).disabled, '关闭能力后仍可执行服务操作');
  assert.ok(!core().querySelector('[data-engine-capability=mihomo]').checked && core().textContent.includes('版本未上报'), '内核能力或版本状态误报');
  testAPI.agents[0].features = [];
  button('刷新', document.querySelector('.a-top')).click();
  await waitFor(() => uninstall().disabled, '旧版 Agent 仍允许卸载');
  testAPI.agents[0].features = ['core-uninstall-v1'];
  testAPI.agents[0].capabilities.push('mihomo');
  button('刷新', document.querySelector('.a-top')).click();
  const capability = engine => settings.querySelector(`[data-engine-capability="${engine}"]`);
  await waitFor(() => capability('mihomo').checked && !uninstall().disabled, '恢复能力未更新');
  const transitionBar = engine => capability(engine).closest('.ns-engine').querySelector('.ns-transition');
  const checkHiddenTransition = engine => {
    const bar = transitionBar(engine), task = button('查看启停任务', bar);
    assert.ok(bar.hidden && !bar.checkVisibility() && bar.getBoundingClientRect().height === 0, '无任务状态条仍占高度');
    assert.ok(task.hidden && !task.checkVisibility(), '无可查看任务时仍显示任务按钮');
    assert.equal(bar.querySelector('.a-muted').textContent, '', '残留历史启停提示');
  };
  const checkVisibleTransition = async (engine, message, taskID) => {
    const bar = transitionBar(engine), task = button('查看启停任务', bar);
    const card = bar.closest('.ns-engine');
    const service = card.querySelector('.ns-service');
    const state = bar.querySelector('.a-muted');
    assert.match(state.textContent, message);
    assert.ok(!bar.hidden && bar.checkVisibility() && !task.hidden && task.checkVisibility(), '启停状态条或任务按钮不可见');
    const bounds = bar.getBoundingClientRect(), inside = card.getBoundingClientRect();
    const buttonBounds = task.getBoundingClientRect(), noticeBounds = state.getBoundingClientRect();
    const inset = parseFloat(getComputedStyle(service).paddingRight);
    assert.ok(Math.abs(inside.right - 1 - inset - buttonBounds.right) <= 1, '任务按钮与服务内容右边缘未对齐');
    assert.ok(Math.abs(inside.left + 1 + inset - noticeBounds.left) <= 1, '任务状态与服务内容左边缘未对齐');
    for (const rect of [buttonBounds, noticeBounds]) {
      assert.ok(rect.top >= bounds.top && rect.bottom <= bounds.bottom &&
        rect.left >= bounds.left && rect.right <= bounds.right, '任务内容越过状态条边界');
    }
    const reads = () => testAPI.calls.filter(call => call.method === 'GET' && call.path === `/tasks/${taskID}`).length;
    const before = reads();
    task.click();
    await waitFor(() => modal()?.querySelector('h2')?.textContent === '任务详情' && reads() > before, '查看启停任务未打开对应任务详情');
    modal().querySelector('[aria-label=关闭]').click();
    assert.equal(modal(), settings, '关闭任务详情后未返回节点设置');
  };
  const agent = testAPI.agents[0];
  agent.runtime.xray = { installed: false };
  agent.capability_transitions = { xray: { task_id: 'old-xray', status: 'failed', error: '历史失败' } };
  refresh();
  await waitFor(() => capability('xray').closest('.ns-engine').dataset.coreInstalled === '0', '未安装内核状态未更新');
  checkHiddenTransition('xray');
  const toggle = async engine => {
    const input = capability(engine); input.click(); settings.querySelector('.ns-cap-form').requestSubmit();
    await waitFor(() => !document.querySelector('#app[aria-busy=true]'), '能力保存未结束');
    if (modal() !== settings) {
      assert.equal(modal().querySelector('h2').textContent, '任务详情', '启停任务结果未显示');
      modal().querySelector('[aria-label=关闭]').click();
    }
  };
  const complete = async success => {
    const transition = agent.capability_transitions.mihomo;
    transition.status = success ? 'succeeded' : 'failed';
    if (success) {
      agent.capabilities = agent.capabilities.filter(engine => engine !== 'mihomo');
      if (transition.enabled) agent.capabilities.push('mihomo');
      agent.runtime.mihomo.service_status = transition.enabled ? 'running' : 'inactive';
    }
    refresh();
    await waitFor(() => !capability('mihomo').disabled && capability('mihomo').checked === agent.capabilities.includes('mihomo'), '能力终态未更新或解锁');
  };
  await toggle('xray');
  await waitFor(() => capability('xray').checked && settings.querySelector('[data-refresh-key=xray]'), '开启未安装内核丢失管理入口');
  testAPI.capabilityFailure = true; await toggle('xray');
  assert.ok(toast('xray：')?.textContent.includes('冲突'), '能力保存失败没有反馈');
  assert.ok(testAPI.agents[0].capabilities.includes('xray'), '保存失败改变真实能力');
  testAPI.capabilityFailure = false;
  // The failed attempt retains the chosen disabled draft for retry.
  settings.querySelector('.ns-cap-form').requestSubmit();
  await waitFor(() => !document.querySelector('#app[aria-busy=true]') && settings.querySelector('[data-refresh-key=xray]')?.dataset.capabilityEnabled === '0', '关闭未安装内核未更新能力状态');
  const capabilityWrites = () => testAPI.calls.filter(call => call.method === 'PUT' && call.path.includes('/capabilities/'));
  const combined = settings.querySelector('.ns-cap-form'), save = combined.querySelector('[type=submit]');
  capability('xray').click(); capability('ss-rust').click();
  testAPI.capabilityFailures = new Set(['ss-rust']);
  const beforeCombined = capabilityWrites().length;
  combined.requestSubmit(); combined.requestSubmit();
  await waitFor(() => !document.querySelector('#app[aria-busy=true]'), '统一能力保存未结束');
  assert.equal(capabilityWrites().length, beforeCombined + 2, '统一保存漏发或重复提交');
  assert.ok(testAPI.agents[0].capabilities.includes('xray') && !testAPI.agents[0].capabilities.includes('ss-rust'), '部分失败误报保存成功');
  assert.ok(capability('ss-rust').checked && !save.disabled, '失败内核草稿未保留或不能重试');
  assert.ok(toast('ss-rust：')?.textContent.includes('冲突'), '失败未定位到对应内核');
  testAPI.capabilityFailures.clear();
  combined.requestSubmit();
  await waitFor(() => testAPI.agents[0].capabilities.includes('ss-rust') && !document.querySelector('#app[aria-busy=true]'), '统一保存重试未成功');
  assert.equal(capabilityWrites().length, beforeCombined + 3, '重试重复保存已成功的内核');
  assert.ok(save.disabled, '保存成功后仍有待保存状态');
  capability('xray').click(); capability('ss-rust').click(); combined.requestSubmit();
  await waitFor(() => !document.querySelector('#app[aria-busy=true]') && !testAPI.agents[0].capabilities.includes('xray') && !testAPI.agents[0].capabilities.includes('ss-rust'), '多内核关闭未保存');
  for (const [index, success] of [false, true, false, true].entries()) {
    const wasEnabled = testAPI.agents[0].capabilities.includes('mihomo');
    await toggle('mihomo');
    assert.ok(capability('mihomo').disabled && capability('mihomo').checked === wasEnabled, '启停任务完成前提前修改能力状态');
    assert.ok(capability('mihomo').closest('.ns-engine').textContent.includes('排队中'), '启停等待状态未显示');
    const transition = agent.capability_transitions.mihomo;
    if (index === 0) {
      await checkVisibleTransition('mihomo', /排队中/, transition.task_id);
      transition.status = 'running';
      refresh();
      await waitFor(() => transitionBar('mihomo').textContent.includes('执行中'), '启停执行状态未更新');
      await checkVisibleTransition('mihomo', /执行中/, transition.task_id);
    }
    await complete(success);
    if (success) checkHiddenTransition('mihomo');
    else await checkVisibleTransition('mihomo', /失败或取消/, transition.task_id);
    if (!testAPI.agents[0].capabilities.includes('mihomo')) {
      assert.ok(core() && uninstall() && !uninstall().disabled, '停止能力后丢失已安装内核卸载入口');
      assert.ok(button('切换版本', core()).disabled, '能力关闭后允许切换版本');
    }
  }
  await testAgentRenameActions(fixture);
  await testAgentDeleteActions(fixture);
}

async function testManagedVersionPresentation({ testAPI, onlineAgent }) {
  const agent = versionTestAgent(onlineAgent);
  agent.runtime['sing-box'].imported_resource_update_error = '导入资源更新失败：测试规则不可读';
  testAPI.agents = [agent];
  await startNativeNodes();
  await openNodeSettings(agent.id);
  const box = await waitFor(() => document.querySelector('dialog.ns-dialog[open]'), '版本场景未打开节点设置');
  openCoreSettings(box);
  const card = engine => box.querySelector(`[data-refresh-key="${engine}"]`);
  const version = engine => card(engine).querySelector('.ns-engine-top .a-muted');
  for (const [engine, [raw, label]] of Object.entries(runtimeVersions)) {
    assert.equal(version(engine).textContent, label, '旧 Agent 构建串未格式化');
    assert.equal(version(engine).title, raw, '原始构建串不可悬停查看');
  }
  const singBox = card('sing-box');
  assert.ok(!singBox.textContent.includes(discoveryReason), '运行中的托管内核仍显示外部发现错误');
  assert.ok(singBox.textContent.includes(agent.runtime['sing-box'].imported_resource_update_error), '宿主丢失导入资源更新错误');
  agent.features = agent.features.filter(feature => feature !== 'import-isolation-v1');
  await waitFor(() => singBox.textContent.includes(discoveryReason), '旧版 Agent 丢失外部发现限制');
  agent.features.push('import-isolation-v1');
  agent.runtime.xray.version = ' UNKNOWN ';
  agent.runtime.mihomo.version = `Clash.Meta V1.19.34-rc.2+${'3d12ab'.repeat(35)} linux amd64`;
  await waitFor(() => version('mihomo').textContent.startsWith('v1.19.34-rc.2+') && !singBox.textContent.includes(discoveryReason),
    '旧诊断或内核版本没有随刷新更新');
  assert.equal(version('mihomo').textContent, `v1.19.34-rc.2+${'3d12ab'.repeat(35)}`, '开发版后缀被删改');
  assert.equal(version('xray').textContent, '版本未上报');
  assert.equal(version('xray').title, '', 'unknown 仍在悬停中展示');
  const label = version('mihomo'), rect = label.getBoundingClientRect();
  const head = label.closest('.ns-engine-top');
  const state = head.querySelector('.a-badge').getBoundingClientRect();
  const toggle = card('mihomo').querySelector('.ns-switch').getBoundingClientRect();
  assert.ok(label.scrollWidth > label.clientWidth && getComputedStyle(label).whiteSpace === 'nowrap', '长版本未单行收口');
  assert.ok(rect.left >= state.right && rect.right <= toggle.left && rect.height <= state.height, '版本挤压状态徽章或启用开关');
  box.querySelector('[aria-label=关闭]').click();
  location.hash = '#live-config?agent=runtime-parity&engine=sing-box&source=import';
  await waitFor(() => [...document.querySelectorAll('.a-toast.warn .a-toast-message')]
    .some(element => element.textContent === discoveryReason && element.checkVisibility()), '导入页未显示当前完整的外部发现错误');
  assert.equal(document.querySelector('.a-live-page select[name=source]').value, 'import', '导入错误未留在正确来源');
  const sourceForm = document.querySelector('.a-live-page form:has([name=content])');
  const read = [...sourceForm.parentElement.querySelectorAll('button')].find(button => button.textContent === '读取系统配置');
  assert.ok(read.disabled, '未核验导入来源仍可读取');
  agent.runtime['sing-box'].existing_config_unsupported_reason = '';
  agent.runtime['sing-box'].existing_config_available = true;
  agent.runtime['sing-box'].existing_sources = [{id:'ready-source', service:'sing-box.service', status:'inactive', config_path:'/etc/sing-box/config.json'}];
  await waitFor(() => !read.disabled && document.querySelector('.a-live-page select[name=source_id]')?.value === 'ready-source' &&
    ![...document.querySelectorAll('.a-toast.warn .a-toast-message')].some(element => element.textContent === discoveryReason && element.checkVisibility()),
  '已核验来源未即时清除导入错误并恢复读取');
}

async function testNativeInstallSource({ testAPI, onlineAgent }) {
  testAPI.agents = [onlineAgent('source-guard')];
  testAPI.agents[0].features = [];
  testAPI.taskMode = 'deferred';
  await startNativeNodes();
  const button = (text, root = document) => [...root.querySelectorAll('button')].find(control => control.textContent === text);
  const modal = () => [...document.querySelectorAll('dialog[open]')].at(-1);
  const idle = () => waitFor(() => !document.querySelector('#app[aria-busy=true]'), 'installation did not unlock');
  await openNodeSettings();
  const settings = await waitFor(() => modal()?.querySelector('input[name=name]') && modal(), 'settings missing');
  openCoreSettings(settings);
  button('切换版本', settings.querySelector('[data-refresh-key=mihomo]')).click();
  const box = settings, form = box.querySelector('[name=release_channel]').form;
  const change = (name, value) => { form.elements[name].value = value; form.elements[name].dispatchEvent(new Event('change', { bubbles: true })); };
  const source = form.elements.core_source.closest('.a-field'), custom = form.elements.custom_version.closest('.a-field');
  const mirror = form.elements.core_source.querySelector('[value=mirror]');
  assert.ok(source.hidden && custom.hidden, 'stable channel exposes development/custom fields');
  change('release_channel', 'development');
  assert.ok(!source.hidden && mirror.disabled && !source.querySelector('.a-field-hint').hidden, 'legacy Agent mirror is not disabled/explained');
  change('release_channel', 'stable'); assert.ok(source.hidden, 'stable channel retains development source');
  change('release_channel', 'custom');
  assert.ok(!custom.hidden && form.elements.custom_version.required && !form.checkValidity(), 'custom version is not required');
  change('custom_version', 'v9.8.7-draft');
  const reads = testAPI.calls.filter(call=>call.path==='/agents').length;
  testAPI.agents[0].features.push('mihomo-development-source-v1');
  document.dispatchEvent(new Event('visibilitychange'));
  await waitFor(()=>testAPI.calls.filter(call=>call.path==='/agents').length>reads,'updated Agent features were not read');
  assert.equal(form.elements.custom_version.value, 'v9.8.7-draft', 'feature refresh overwrote draft');
  change('release_channel', 'development');
  assert.ok(!mirror.disabled && source.querySelector('.a-field-hint').hidden, 'supported Agent retains a disabled mirror or upgrade warning');
  for (const selected of ['official', 'mirror']) {
    change('core_source', selected);
    const count = testAPI.pendingTasks.length;
    form.requestSubmit();
    const confirm = await waitFor(() => modal() !== box && modal()?.querySelector('h2').textContent === '提交安装' && modal(), 'install confirmation missing');
    button('提交安装', confirm).click();
    const request = await waitFor(() => testAPI.pendingTasks[count], 'development source install not submitted');
    assert.equal(JSON.stringify(request.payload), JSON.stringify({ agent_id: 'source-guard', engine: 'mihomo', action: 'install', core_version: 'development', core_source: selected }), 'development source payload changed');
    assert.ok(form.elements.release_channel.matches(':disabled'), 'pending install leaves fields editable');
    request.ok({ id: `source-${selected}`, status: 'pending' });
    await waitFor(() => modal()?.querySelector('h2').textContent === '任务详情', 'task result did not open automatically');
    modal().querySelector('[aria-label=关闭]').click(); await idle();
  }
  const count = testAPI.pendingTasks.length;
  form.requestSubmit();
  await waitFor(() => modal()?.querySelector('h2').textContent === '提交安装', 'feature downgrade confirmation missing');
  testAPI.agents[0].features = [];
  button('提交安装', modal()).click(); await idle();
  assert.equal(testAPI.pendingTasks.length, count, 'feature downgrade during confirmation still submitted mirror');
  assert.ok(box.textContent.includes('使用第三方镜像需先升级 Agent'), 'mirror rejection lost recovery guidance');
  assert.equal(form.elements.core_source.value, 'mirror', 'rejection overwrote selected source');
  change('core_source', 'official'); form.requestSubmit();
  await waitFor(() => modal()?.querySelector('h2').textContent === '提交安装', 'offline confirmation missing');
  testAPI.agents[0].status = 'offline';
  button('提交安装', modal()).click(); await idle();
  assert.equal(testAPI.pendingTasks.length, count, 'offline node installed after confirmation');
  assert.ok(box.textContent.includes('节点离线'), 'offline reason missing');
  testAPI.agents[0].status = 'online'; form.requestSubmit();
  await waitFor(() => modal()?.querySelector('h2').textContent === '提交安装', 'ownership confirmation missing');
  testAPI.agents[0].owner_id = 'other-owner';
  button('提交安装', modal()).click(); await idle();
  assert.equal(testAPI.pendingTasks.length, count, 'changed owner installed after confirmation');
  settings.querySelector('[aria-label=关闭]').click();
}

async function testNativeRuntimeRefresh({ testAPI, onlineAgent, mode }) {
  testAPI.agents = [onlineAgent('runtime-parity')];
  testAPI.agents[0].capabilities = ['mihomo', 'xray', 'sing-box', 'ss-rust'];
  Object.assign(testAPI.agents[0].runtime, {
    'sing-box': { installed: false, existing_config_available: false, existing_config_unsupported_reason: 'unsupported wrapper' },
    'ss-rust': { installed: true, existing_config_available: true },
  });
  testAPI.agents[0].features.push('core-uninstall-v1');
  await startNativeNodes();
  const button = (text, root = document) => [...root.querySelectorAll('button')].find(control => control.textContent === text);
  await openNodeSettings();
  const box = await waitFor(() => document.querySelector('dialog[open] input[name=name]')?.closest('dialog'), 'runtime details missing');
  const core = engine => box.querySelector(`[data-refresh-key="${engine}"]`);
  const stable = core('mihomo'), draft = box.querySelector('input[name=name]');
  for (const engine of ['mihomo', 'xray', 'sing-box', 'ss-rust']) {
    const entry = [...core(engine).querySelectorAll('a')].find(link => link.textContent === '编辑配置');
    assert.equal(entry?.getAttribute('href'), `#live-config?agent=runtime-parity&engine=${engine}`, 'engine configuration entry missing or targets another core');
  }
  assert.ok(core('sing-box').textContent.includes('unsupported wrapper'), 'optional import refusal reason missing');
  assert.ok(![...core('sing-box').querySelectorAll('a')].some(link => link.textContent === '导入系统配置'), 'unsupported system configuration can be imported');
  const importEntry = [...core('ss-rust').querySelectorAll('a')].find(link => link.textContent === '导入系统配置');
  assert.equal(importEntry?.getAttribute('href'), '#live-config?agent=runtime-parity&engine=ss-rust&source=import', 'optional import replaced the managed entry or targets another core');
  assert.ok(!box.textContent.includes('请先手动导入'), 'optional import became a configuration prerequisite');

  box.querySelector('[data-ns-tab=node]').click();
  draft.value = '未保存的名称'; draft.focus(); draft.setSelectionRange(1, 3);
  assert.equal(core('xray').dataset.coreInstalled, 'unknown', 'unreported runtime is reported as uninstalled');
  assert.ok(core('xray').textContent.includes('未上报'), 'initial unknown installation is not identified');
  for (const installed of [false, true, undefined]) {
    testAPI.agents[0].runtime = installed === undefined ? {} : { mihomo: { installed, service_status: installed ? 'running' : 'unknown' }, xray: { installed: false } };
    const marker = installed === undefined ? 'unknown' : installed ? '1' : '0';
    await waitFor(() => core('mihomo')?.dataset.coreInstalled === marker, 'live runtime transition did not converge');
    assert.equal(core('mihomo'), stable, 'runtime transition rebuilt the existing engine section');
    assert.ok(core('mihomo').textContent.includes(installed === undefined ? '未上报' : installed ? '版本未上报' : '未安装'), 'installation state text is inaccurate');
    if (installed !== true) {
      assert.ok(!button('卸载内核', core('mihomo')), 'unknown/uninstalled core retains uninstall action');
      for (const name of ['查询状态', '启动', '停止', '重启']) assert.ok(!button(name, core('mihomo')) || button(name, core('mihomo')).disabled, 'unknown/uninstalled core permits a service task');
    }
    assert.equal(draft.value, '未保存的名称', 'runtime poll replaced the name draft');
    assert.equal(document.activeElement, draft, 'runtime poll stole input focus');
    assert.equal(draft.selectionStart, 1, 'runtime poll reset text selection');
  }
  const stableCard = document.querySelector('[data-agent-id=runtime-parity]');
  testAPI.agents.push(onlineAgent('newly-enrolled'));
  await waitFor(() => document.querySelector('[data-agent-id=newly-enrolled]'), 'new Agent did not appear through polling');
  assert.equal(document.querySelector('[data-agent-id=runtime-parity]'), stableCard, 'new Agent discovery rebuilt an existing card');
  assert.ok(box.open && draft.value === '未保存的名称', 'new Agent discovery lost open settings or draft');
  const reads = testAPI.calls.filter(call => call.path === '/agents').length;
  testAPI.agents.reverse();
  await waitFor(() => testAPI.calls.filter(call => call.path === '/agents').length > reads, 'reordered roster was not polled');
  assert.equal(document.querySelector('[data-agent-id=runtime-parity]'), stableCard, 'API response ordering rebuilt an existing node');
  assert.equal(core('mihomo'), stable, 'API response ordering rebuilt an existing engine');
  assert.ok(box.open && draft.value === '未保存的名称' && document.activeElement === draft, 'API response ordering lost settings, draft or focus');
  const targetReads = () => testAPI.calls.filter(call => call.path === '/metrics/runtime-parity').length;
  const readsBeforeOpening = targetReads();
  box.querySelector('[data-ns-tab=maintenance]').click();
  const permission = await waitFor(()=>[...document.querySelectorAll('dialog[open]')].find(d=>d.querySelector('h2')?.textContent==='保留并切换'),'保留指标检查期间的名称草稿');
  button('保留并切换',permission).click();
  await waitFor(()=>!box.querySelector('[data-settings-panel=maintenance]').hidden,'维护分组未打开');
  const touch = mode === 'node-task-lifecycle-mobile';
  if (touch) {
    await resizeViewport(667, 375);
    await resizeViewport(360, 800);
    const rail = box.querySelector('.ns-nav').getBoundingClientRect();
    const active = box.querySelector('.ns-nav [aria-selected=true]').getBoundingClientRect();
    assert.ok(active.left >= rail.left && active.right <= rail.right - 18, '旋转后选中分组超出导航渐隐安全区');
  }
  button('查看指标历史', box).click();
  const history = await waitFor(() => [...document.querySelectorAll('dialog[open]')].find(dialog => dialog.querySelector('h2')?.textContent.includes('指标历史')), 'native metric history did not open');
  await waitFor(() => history.textContent.includes('暂无指标记录'), 'empty metric history missing');
  assert.ok(targetReads() > readsBeforeOpening, 'metric history did not request the selected node');
  const samples = Array.from({length:36}, (_, index) => ({
    sampled_at:new Date(Date.now() - (36 - index) * 60000).toISOString(), cpu_percent:index, memory_percent:50,
    rx_rate_bps:1024 * (index + 1), tx_rate_bps:512 * (index + 1),
  }));
  Object.assign(samples.at(-1), {network_rx_bytes:32 * 2**40, network_tx_bytes:24 * 2**40, disk_used_bytes:322 * 2**30, disk_total_bytes:465 * 2**30});
  Object.assign(samples.at(-2), {memory_available:false, cpu_available:false, memory_used_bytes:42, memory_total_bytes:100});
  testAPI.metricSamples.set('runtime-parity', samples);
  const refreshHistory = button('刷新指标', history);
  refreshHistory.click();
  await waitFor(() => history.querySelector('qch-telemetry[data-mode=net]') && !refreshHistory.disabled, 'metric history did not recover from empty data');
  assert.ok(history.querySelector('.nm-tabs.a-view-control [data-hours="24"][aria-pressed=true]') && history.querySelector('[data-mode=net]').closest('section').textContent.includes('网络收发'), 'history chart lacks scoped accessible description');
  const activeTab = history.querySelector('.nm-tabs [aria-pressed=true]');
  assert.equal(getComputedStyle(activeTab).backgroundColor, 'rgb(255, 255, 255)', '指标历史激活态白卡背景缺失');
  assert.equal(getComputedStyle(activeTab).fontWeight, '600', '指标历史激活态字重对比不足');
  if (innerWidth > 640) assert.ok(history.querySelector('.nm-tabs').getBoundingClientRect().width < history.getBoundingClientRect().width - 40, '指标历史时间分段桌面端出现灰槽拖尾');
  assert.equal(getComputedStyle(history.querySelector('.nm-history-panel')).borderLeftWidth, '0px', '指标历史图表分区残留外框');
  const historyPanels = history.querySelectorAll('details');
  assert.equal(historyPanels.length,1,'采样明细必须可展开');assert.equal(history.querySelectorAll('.nm-history-panel').length,2,'CPU/网络图均应可见');
  for (const panel of history.querySelectorAll('.nm-history-panel')) {
    assert.equal(panel.querySelectorAll('.nm-readings > div').length, 3, '指标历史未对齐节点卡片三列读数结构');
    assert.ok(panel.querySelector('.nm-legend.is-primary') && panel.querySelector('.nm-legend.is-secondary'), '指标历史缺少与曲线对应的主次图例色点');
    const axisSpans = [...panel.querySelectorAll('.nm-time-axis span')].map(s => s.textContent.trim()).filter(Boolean);
    assert.equal(axisSpans.length, 2, '指标历史缺少底部起止时间轴刻度');
  }
  await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  const netPlotSvg = history.querySelector('qch-telemetry[data-mode=net]').shadowRoot.querySelector('svg');
  assert.ok(netPlotSvg.querySelectorAll('g[data-wave] path').length >= 4, '指标历史未复用平滑面积曲线渲染');
  assert.equal(netPlotSvg.querySelectorAll('path[stroke-dasharray]').length, 0, '指标历史仍残留虚线网格');
  const netTicks = [...netPlotSvg.querySelectorAll('text[part=axis]')].map(t => t.textContent);
  assert.equal(new Set(netTicks).size, 3, `低流量网络历史 Y 轴出现重复刻度: ${netTicks.join(',')}`);
  const netPlot = history.querySelector('qch-telemetry[data-mode=net]');
  netPlot.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowLeft', bubbles: true }));
  assert.ok(netPlot.closest('.nm-history-panel').querySelector('.nm-chart-header').textContent.includes('回看 '), '指标历史未同步节点卡片的回看读数联动');
  const readings = plot => [...plot.closest('section').querySelectorAll('.nm-readings b')].map(el => el.textContent);
  assert.equal(readings(netPlot)[2], '—', '回看借用了后续样本的累计流量');
  netPlot.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
  assert.equal(readings(netPlot)[2], '56 TiB');
  const loadPlot = history.querySelector('[data-mode=load]');
  loadPlot.dispatchEvent(new KeyboardEvent('keydown', {key:'ArrowLeft'}));
  assert.equal(readings(loadPlot).join(), '—,—,—', '整组缺测时不得恢复其他时刻的读数');
  loadPlot.dispatchEvent(new KeyboardEvent('keydown', {key:'Escape'}));
  historyPanels[0].querySelector('summary').click();await waitFor(()=>history.querySelector('tbody tr'),'采样明细未加载');
  assert.equal(history.querySelectorAll('tbody tr').length, 24, 'metric history lost bounded pagination');
  button('下一页', history).click();
  assert.equal(history.querySelectorAll('tbody tr').length, 12, 'metric history cannot read older samples');
  await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  const chart = history.querySelector('qch-telemetry[data-mode=net]');
  const scroller = history.querySelector('.a-dialog-body > .a-stack');
  scroller.scrollTop = 180;
  const scroll = scroller.scrollTop;
  samples[0].cpu_percent = 42;
  refreshHistory.click();
  await waitFor(() => !refreshHistory.disabled, '指标刷新未完成');
  assert.ok(historyPanels[0].open && historyPanels[0].isConnected && history.querySelector('qch-telemetry[data-mode=net]') === chart, '同范围刷新重建图表或收起明细');
  assert.equal(history.querySelectorAll('tbody tr').length, 12, '刷新丢失明细页码');
  assert.ok(history.querySelector('tbody tr:last-child').textContent.includes('42.0%'), '刷新未更新当前页');
  assert.ok(Math.abs(scroller.scrollTop - scroll) <= 1, '刷新改变历史滚动位置');
  testAPI.metricFailure = true; refreshHistory.click();
  await waitFor(() => !refreshHistory.disabled, 'failed metric history read left retry locked');
  assert.equal(history.querySelector('qch-telemetry[data-mode=net]'), chart, 'failed metric history read discarded valid chart');
  assert.equal(history.querySelectorAll('tbody tr').length, 12, 'failed metric history read changed historical page');
  testAPI.metricFailure = false;
  scroller.scrollTop = 0;
  const baselineReads = targetReads();
  for (const hours of [1, 6, 168, 24]) history.querySelector(`[data-hours="${hours}"]`).click();
  await waitFor(() => !refreshHistory.disabled, '快速切回已加载范围后未恢复');
  assert.equal(targetReads(), baselineReads, '切回原范围仍派发过期读取');
  for (const hours of [1, 6, 168, 168]) history.querySelector(`[data-hours="${hours}"]`).click();
  await waitFor(() => !refreshHistory.disabled, '快速切换历史未完成');
  assert.equal(targetReads(), baselineReads + 1, '快速切换指标应只读取最终范围');
  await checkHistoryRanges(history, refreshHistory, testAPI, samples, touch);
  if (touch) await resizeViewport(390, 844);
  testAPI.metricSamples.delete('runtime-parity');
  refreshHistory.click();
  await waitFor(() => !history.querySelector('qch-telemetry[data-mode=net]') && history.textContent.includes('暂无指标记录') && !refreshHistory.disabled, 'metric history retry retained obsolete samples');
  history.querySelector('[aria-label=关闭]').click();
  assert.ok(box.open && draft.value === '未保存的名称', 'closing metric history lost parent settings or draft');


  box.querySelector('[aria-label=关闭]').click();
  const originalFetch = window.fetch;
  window.fetch = (input, options) => String(input).endsWith('/auth/session')
    ? Promise.resolve(Response.json({ role: 'user', user_id: 'roster-only', permissions: ['agents.read'], csrf_token: 'browser-test-csrf' }))
    : originalFetch(input, options);
  try {
    await startNativeNodes();
    testAPI.agents.push(onlineAgent('without-metrics-permission'));
    await waitFor(() => document.querySelector('[data-agent-id=without-metrics-permission]'), 'node discovery incorrectly requires metrics.read');
    assert.ok(!button('添加节点') && !button('批量操作'), 'roster read grant exposes mutation controls');
    await openNodeSettings();
    const details = await waitFor(() => [...document.querySelectorAll('dialog[open]')].find(dialog => dialog.matches('.ns-dialog')), 'readonly node details missing');
    assert.ok(!button('查看指标历史', details), 'metric history exposed without metrics.read');
    details.querySelector('[aria-label=关闭]').click();

  } finally { window.fetch = originalFetch; }
}

async function checkHistoryRanges(history, refresh, testAPI, samples, touch) {
  await Promise.allSettled(history.getAnimations().map(animation => animation.finished));
  const baseline = history.getBoundingClientRect();
  function stable() {
    const box = history.getBoundingClientRect();
    assert.ok(Math.abs(box.top - baseline.top) <= 1 && Math.abs(box.height - baseline.height) <= 1,
      `切换范围导致历史弹窗跳动 ${baseline.top} → ${box.top}`);
  }
  for (const [hours, rate, unit] of [[1,0,'B/s'],[6,128,'B/s'],[168,1024,'KiB/s'],[24,2048,'KiB/s']]) {
    for (const sample of samples) Object.assign(sample, {rx_rate_bps:rate, tx_rate_bps:rate});
    let release;
    testAPI.historyGate = new Promise(resolve => { release = resolve; });
    history.querySelector(`[data-hours="${hours}"]`).click();
    await waitFor(() => history.querySelector('.nm-history[data-loading-visible]'), '范围切换缺少局部读取状态');
    stable();
    release(); testAPI.historyGate = null;
    await waitFor(() => !refresh.disabled, '切窗后未恢复');
    stable();
    const plot = history.querySelector('[data-mode=net]');
    const ticks = [...plot.shadowRoot.querySelectorAll('text[part=axis]')].map(el => el.textContent);
    if (!rate) assert.equal(ticks.join(), '0 B/s', '零序列未显示明确零态');
    else assert.ok(ticks.length === 3 && +ticks[0] === 0 && +ticks[1] > 0 && +ticks[2] > +ticks[1], `纵轴刻度未递增 ${ticks}`);
    const panel = plot.closest('section');
    assert.equal(panel.querySelector('.nm-unit').textContent, unit);
    if (rate) assert.ok(+panel.querySelector('.nm-readings b').textContent > 0, '非零低速读数被舍入为零');
    plot.dispatchEvent(new KeyboardEvent('keydown', {key:'ArrowLeft'}));
    assert.ok(history.querySelector('.a-telemetry-tip').textContent.includes(unit), '回看与摘要速率单位不一致');
    plot.dispatchEvent(new KeyboardEvent('keydown', {key:'Escape'}));
  }
  const start = Date.now() - 420 * 60000;
  const dense = Array.from({length:420}, (_, i) => ({
    sampled_at:new Date(start + i * 60000).toISOString(), cpu_percent:i === 2 ? 96 : 12,
    cpu_available:i !== 1 && i !== 4, memory_percent:50, rx_rate_bps:2048, tx_rate_bps:1024,
  }));
  testAPI.metricSamples.set('runtime-parity', dense);
  refresh.click();
  await waitFor(() => !refresh.disabled, '密集历史未完成');
  const load = history.querySelector('[data-mode=load]');
  const firstBin = load.points.filter(point => point.time < start + 7 * 60000);
  assert.equal(firstBin.map(point => (point.time - start) / 60000).join(), '0,1,2,3,4,5,6');
  assert.equal(firstBin.map(point => point.cpu).join(), '12,,96,12,,12,12', '同桶多段缺测或峰值丢失');
  const curves = load.shadowRoot.querySelectorAll('g[data-wave] path[fill="none"][stroke-width="2"]');
  assert.equal(curves.length, 2, 'CPU 第 2–3 点与后续曲线跨缺测相连');
  assert.equal((curves[0].getAttribute('d').match(/C/g) || []).length, 1);
  testAPI.metricSamples.set('runtime-parity', samples);
  refresh.click();
  await waitFor(() => !refresh.disabled, '历史样本还原失败');
  if (!touch) return;
  const previous = [...history.querySelectorAll('button')].find(control => control.textContent === '上一页');
  previous.click();
  assert.ok(previous.disabled && history.querySelectorAll('tbody tr').length === 24, '未回到包含最新采样的第一页');
  Object.assign(samples.at(-1), {rx_rate_bps:1211 * 2**20, tx_rate_bps:971 * 2**20});
  refresh.click();
  await waitFor(() => !refresh.disabled, '明细刷新未完成');
  const net = history.querySelector('[data-mode=net]');
  const top = net.getBoundingClientRect().top;
  for (const key of ['ArrowLeft', 'Escape']) {
    net.dispatchEvent(new KeyboardEvent('keydown', {key}));
    assert.equal(net.getBoundingClientRect().top, top, `${key} 导致网络图位置变化`);
  }
  history.querySelector('details').open = true;
  await waitFor(() => history.querySelector('tbody tr'), '未展开明细');
  const original = document.documentElement.style.fontSize;
  for (const scale of ['100%', '135%']) {
    document.documentElement.style.fontSize = scale;
    const summary = history.querySelector('.nm-readings');
    const disk = summary.querySelector(':scope > div:last-child .nm-sub');
    assert.ok(disk.textContent.includes('322 / 465 GiB') && disk.scrollWidth <= disk.clientWidth + 1, '磁盘最近有效容量被截断');
    assert.equal(getComputedStyle(summary).columnGap, '6px');
    assert.equal(getComputedStyle(summary.querySelector('b')).fontSize, '14px');
    assert.equal(getComputedStyle(summary.querySelector(':scope > div:last-child b')).fontSize, '13px');
    const numbers = [...history.querySelectorAll('tbody tr:first-child td > span')];
    assert.equal(numbers.map(number => number.textContent).join(), '1211.00,971.00');
    for (const number of numbers) {
      const range = document.createRange(); range.selectNodeContents(number);
      assert.equal(range.getClientRects().length, 1, `采样小数被拆分 ${scale}`);
      assert.ok(range.getBoundingClientRect().right <= number.parentNode.getBoundingClientRect().right + 1, '采样数值越界');
    }
  }
  await resizeViewport(667, 375);
  assert.ok(history.querySelector('.a-dialog-body > .a-stack').clientHeight >= history.querySelector('qch-telemetry').clientHeight, '横屏无法看完单幅曲线');
  document.documentElement.style.fontSize = original;
}

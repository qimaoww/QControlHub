import { assert, delay, waitFor } from './assertions.mjs';
import { testSystemTCPPresets } from './system-tcp-presets.mjs';
import { testSystemTCPSafety } from './system-tcp-safety.mjs';
import { assertTCPDialogLayout, testSystemTCPLayout } from './system-tcp-layout.mjs';
import { tcpButton, tcpClose, tcpConfirmation, tcpAccept, tcpCancel, tcpField, tcpSelected, tcpError, tcpSelectedKeys, tcpSettle } from './system-tcp-controls.mjs';

export async function testSystemTCPRuntime({ mode, testAPI, initialAnchor }, preview = false) {
  const styles = document.createElement('link'); styles.rel = 'stylesheet'; styles.href = '/assets/analytics/theme.css';
  const styled = new Promise((resolve, reject) => { styles.onload = resolve; styles.onerror = reject; });
  document.head.append(styles); await styled;
  const session = await (await fetch('/api/v1/auth/session')).json();
  (await import('../analytics/app.js')).startAnalytics({ app: document.querySelector('#app'), session });
  const region = () => document.querySelector('[aria-label="TCP 调优"]');
  const card = (id = 'alpha') => region()?.querySelector(`[data-refresh-key="${id}"]`);
  await waitFor(() => card(), 'TCP 页面未加载');
  const batchConfirmation = () => [...document.querySelectorAll('dialog[open]')].find(el => el.querySelector('h2').textContent === '确认批量下发');
  if (preview && initialAnchor.includes('batch=choose')) {
    document.querySelector('[data-tcp-batch]').click();
    return;
  }
  if (preview && initialAnchor.includes('batch=failed')) {
    document.querySelector('[data-tcp-batch]').click();
    const sheet = document.querySelector('dialog.a-tcp-batch[open]');
    tcpButton(sheet,'全选可用').click();
    sheet.querySelector('form').requestSubmit();
    const prompt = await waitFor(batchConfirmation,'缺少批量确认');
    testAPI.agents[0].metrics.bbr.parameters['net.core.rmem_max'] = '16384';
    tcpAccept(prompt);
    await waitFor(() => sheet.querySelector('[data-tcp-retry]'), '未给出单项重试');
    sheet.querySelector('[data-tcp-retry]').scrollIntoView({block:'center',inline:'nearest'});
    return;
  }
  if (preview) await new Promise(() => {});
  assert.ok(document.documentElement.scrollWidth <= innerWidth + 1, 'TCP 页面横向溢出');
  assert.equal([...region().querySelectorAll('tbody tr')].map(row => row.dataset.refreshKey).join(','), 'alpha,delta,bravo,charlie', 'TCP 未按已保存顺序排列');
  const state = () => card().querySelector('[data-column=状态] .a-status-badge');
  assert.match(state().textContent, /在线/); assert.match(state().title, /未托管/);
  assert.match(card().querySelector('[data-column=拥塞与队列]').textContent, /bbr.*fq_codel/);
  assert.equal([...region().querySelectorAll('th')].map(cell => cell.textContent).join('|'), '节点|状态|拥塞与队列|托管状态|内核|操作');
  assert.equal(getComputedStyle(region().querySelector('th[data-column="操作"]')).textAlign, 'right', 'TCP 操作表头未靠右');
  const pager = document.querySelector('.a-tcp-table > .a-pagination');
  const sizePicker = pager.querySelector('select[name=page_size]');
  assert.equal(sizePicker.selectedOptions[0].textContent, '30 条/页', 'TCP 条数选项不完整');
  assert.ok(sizePicker.getBoundingClientRect().right <= pager.getBoundingClientRect().right + 1, 'TCP 条数选项超出底栏');
  assert.ok(!document.querySelector('.a-tcp-live'), 'TCP 顶栏不应显示轮询提示');
  assert.equal(Boolean(document.querySelector('.a-top [data-tcp-batch]')), mode !== 'bbr-readonly', 'TCP 顶栏批量入口未遵循写入权限');
  const persistence = card().querySelector('[data-column=托管状态]');
  assert.match(persistence.querySelector('.a-status-badge').textContent, /未托管/);
  assert.equal(region().scrollWidth <= region().clientWidth + 1, true, 'TCP 记录横向溢出');
  if (innerWidth <= 640) {
    assert.equal(getComputedStyle(document.querySelector('.a-tcp-stats')).flexWrap, 'nowrap', '移动端统计条不应换行');
  }
  let lastEditor, lastDetails;
  const editor = () => { const active = [...document.querySelectorAll('dialog[open]')].find(box => box.querySelector('h2')?.textContent === 'TCP 参数调优'); if (active) lastEditor = active; return lastEditor; };
  const details = () => { const active = [...document.querySelectorAll('dialog[open]')].find(box => box.querySelector('h2')?.textContent === '系统参数'); if (active) lastDetails = active; return lastDetails; };
  const openEditor = () => { const button = tcpButton(card(), '参数调优'); button.focus(); button.click(); };
  const refresh = async () => {
    const before = testAPI.calls.filter(call => call.path === '/agents').length;
    const button = tcpButton(document.querySelector('.a-top'), '刷新');
    assert.ok(button, '缺少页面刷新入口');
    if (document.querySelector('#app[aria-busy=true]')) document.dispatchEvent(new Event('visibilitychange'));
    else button.click();
    await waitFor(() => testAPI.calls.filter(call => call.path === '/agents').length > before, 'TCP 刷新未请求');
    await delay(130);
  };
  const beforeHeight = card().offsetHeight, detailsButton = tcpButton(card(), '查看系统参数');
  detailsButton.focus(); detailsButton.click();
  assert.ok(details().matches(':modal'), '参数详情不是模态弹窗');
  assert.equal(card().offsetHeight, beforeHeight, '详情撑开节点行');
  assert.match(details().textContent, /网卡实际队列/); assert.equal([...details().querySelectorAll('.a-badge')].map(el=>el.textContent).join(','), 'reno,cubic,bbr');
  await assertTCPDialogLayout(details()); tcpClose(details()); await delay(50);
  assert.equal(document.activeElement, card().querySelector('.a-row-more') || detailsButton, '关闭详情未恢复入口焦点');
  if (mode === 'bbr-readonly') {
    assert.equal(tcpButton(card(), '参数调优'), undefined, '只读用户看到了编辑入口');
    assert.equal(tcpButton(card(), '切换 CUBIC'), undefined, '只读用户看到了写操作');
    return;
  }
  assert.ok(tcpButton(card('charlie'), '切换 CUBIC').disabled, '离线节点允许提交');
  assert.ok(tcpButton(card('delta'), '切换 CUBIC').disabled, '旧 Agent 允许提交');
  openEditor();
  const field = () => tcpField(editor(), 'net.ipv4.tcp_rmem');
  const edit = value => { field().value = value; field().dispatchEvent(new Event('input', { bubbles: true })); };
  if (mode === 'bbr-writeonly') {
    const before = testAPI.calls.length;
    editor().querySelector('[data-tcp-preset="bbr-32m"]').click();
    assert.equal(tcpSelectedKeys(editor()).length, 8, '无任务读权限时预设不可用');
    assert.equal(testAPI.calls.length, before, '填入预设触发 API'); assert.equal(tcpConfirmation(), null, '填入预设进入应用确认');
    tcpClose(editor()); tcpButton(card(), '切换 CUBIC').click();
    tcpAccept(await waitFor(tcpConfirmation, '无任务读权限没有确认'));
    await waitFor(() => card().textContent.includes('已提交（无任务查看权限）'), '提交回执卡在等待执行');
    await tcpSettle(); await refresh();
    assert.match(card().textContent, /已提交（无任务查看权限）/, '刷新丢失提交回执');
    assert.equal(testAPI.calls.filter(call => call.path === '/system-tcp/tasks').length, 0, '越权读取任务列表');
    assert.equal(tcpButton(card(), '任务详情'), undefined, '显示越权任务详情'); return;
  }
  assert.equal(editor().querySelectorAll('[data-panel-tab]').length, 4);
  assert.equal(editor().querySelectorAll('.a-tcp-rules:not([hidden])').length, 1);
  assert.ok(editor().matches(':modal')); assert.equal(card().offsetHeight, beforeHeight, '编辑器撑开节点行');
  assert.ok(tcpField(editor(), 'net.core.default_qdisc').querySelector('option[value=fq_pie]'), '缺少 FQ-PIE');
  editor().querySelector('form').requestSubmit();
  await waitFor(() => /请至少勾选/.test(tcpError(editor())), '空选择没有弹窗内提示'); await tcpSettle();
  edit('4096 invalid 33554432'); editor().querySelector('form').requestSubmit();
  await waitFor(() => /三个递增整数/.test(tcpError(editor())), '非法参数没有弹窗内提示'); await tcpSettle();
  assert.equal(tcpConfirmation(), null, '非法参数进入确认'); assert.equal(testAPI.tcpMutations.length, 0, '非法参数发出任务');
  edit('4096 262144 33554432'); assert.equal(tcpError(editor()), '', '修改后残留错误');
  tcpClose(editor()); assert.match(state().title, /有草稿/); openEditor();
  assert.equal(field().value, '4096 262144 33554432', '重开丢失草稿');
  editor().querySelector('[data-panel-tab=buffers]').click();
  // Force a short dialog so the buffers actually need to scroll on desktop too.
  editor().style.maxHeight = 'min(420px, 90dvh)';
  await new Promise(resolve => requestAnimationFrame(resolve));
  field().focus(); field().setSelectionRange(5, 11); const scrollBody = editor().querySelector('.a-tcp-group-body');
  scrollBody.style.maxHeight = '120px';
  scrollBody.scrollTop = 120;
  const scroll = scrollBody.scrollTop; assert.ok(scroll > 0, '未实际产生弹窗滚动');
  await refresh();
  assert.equal(field().value, '4096 262144 33554432', '刷新覆盖草稿'); assert.ok(editor().matches(':modal'));
  assert.equal(document.activeElement, field(), '刷新打断输入焦点'); assert.equal(field().selectionStart, 5, '刷新打断文字选择'); assert.equal(scrollBody.scrollTop, scroll, '刷新重置滚动');
  testAPI.agents[0].metrics.bbr.error = 'temporary collection warning'; await refresh(); delete testAPI.agents[0].metrics.bbr.error; await refresh();
  testAPI.agents.reverse(); await refresh(); testAPI.agents.reverse(); await refresh();
  assert.ok(editor().matches(':modal'), '重排或移除提示打断模态'); assert.equal(document.activeElement, field()); assert.equal(field().selectionStart, 5);
  tcpClose(editor()); await delay(50); assert.equal(document.activeElement, tcpButton(card(), '参数调优'), '重排后关闭未恢复焦点'); openEditor();
  testAPI.agents[0].metrics.bbr.parameters['net.ipv4.tcp_ecn'] = '2'; await refresh();
  assert.equal(tcpField(editor(), 'net.ipv4.tcp_ecn').value, '2', '未选参数未跟随实际值');
  editor().querySelector('form').requestSubmit();
  const confirmation = await waitFor(tcpConfirmation, '缺少应用确认'); const snapshot = confirmation.textContent;
  assert.match(snapshot, /4096 262144 33554432/); assert.match(snapshot, /\/etc\/sysctl.d\/90-qcontrolhub-bbr.conf/);
  testAPI.agents.reverse(); await refresh(); testAPI.agents.reverse(); await refresh();
  assert.equal(confirmation.textContent, snapshot, '刷新改写确认快照'); assert.ok(confirmation.contains(document.activeElement), '刷新抢走确认焦点');
  testAPI.agentsFailure = true; tcpCancel(confirmation); await tcpSettle();
  assert.equal(testAPI.tcpMutations.length, 0, '取消仍提交任务'); assert.equal(field().value, '4096 262144 33554432'); assert.ok(!field().disabled, '取消刷新失败后锁死');
  // Confirmed writes require a successful, fresh preflight; stale cached data
  // must never authorize a mutation when the re-read fails.
  testAPI.tcpFailure = true; editor().querySelector('form').requestSubmit(); tcpAccept(await waitFor(tcpConfirmation, '缺少失败确认'));
  await waitFor(() => /服务暂不可用/.test(tcpError(editor())), '刷新失败未显示中文错误'); await tcpSettle();
  assert.equal(testAPI.tcpMutations.length, 0, '刷新失败仍提交任务');
  testAPI.agentsFailure = false;
  editor().querySelector('form').requestSubmit(); tcpAccept(await waitFor(tcpConfirmation, '缺少任务失败确认'));
  await waitFor(() => testAPI.tcpMutations.length === 1, '任务失败测试未请求'); await tcpSettle();
  assert.match(tcpError(editor()), /服务暂不可用/); assert.ok(editor().matches(':modal')); assert.equal(field().value, '4096 262144 33554432'); assert.ok(!field().disabled);
  testAPI.tcpFailure = false; editor().querySelector('form').requestSubmit(); tcpAccept(await waitFor(tcpConfirmation, '重试无确认'));
  await waitFor(() => testAPI.tcpTasks.length === 1 && !editor().open, '任务未创建或编辑器未关闭'); await tcpSettle();
  const payload = testAPI.tcpMutations.at(-1); assert.equal(payload.action, 'configure-tcp'); assert.equal(payload.engine, ''); assert.equal(Object.keys(payload.tcp_settings).length, 1); assert.equal(payload.tcp_settings['net.ipv4.tcp_rmem'], '4096 262144 33554432');
  assert.ok(tcpButton(card(), '切换 CUBIC').disabled);
  assert.equal(persistence.textContent, '未托管', '排队任务占用了托管状态列');
  const agent = testAPI.agents.find(entry => entry.id === 'alpha');
  testAPI.tcpTasks[0].status = 'succeeded'; agent.metrics.bbr.parameters['net.ipv4.tcp_rmem'] = '4096 262144 33554432'; agent.metrics.bbr.persistence = 'managed'; agent.metrics.bbr.configured_parameters = { 'net.ipv4.tcp_rmem': '4096 262144 33554432' }; await refresh();
  assert.equal(persistence.textContent, '托管 1 项', '托管状态列显示了任务结果');
  assert.match(state().title, /托管 1 项/); assert.ok(!tcpButton(card(), '切换 CUBIC').disabled);
  const taskDetails = tcpButton(card(), '任务详情');
  assert.ok(taskDetails?.matches('[role=menuitem]'), '更多操作缺少任务详情');
  taskDetails.closest('[popover]').hidePopover();
  openEditor(); edit('4096 524288 67108864'); tcpButton(editor(), '清空选择').click(); tcpCancel(await waitFor(tcpConfirmation, '清空未确认')); await delay(50);
  assert.equal(field().value, '4096 524288 67108864'); assert.ok(editor().matches(':modal'));
  testAPI.agentsFailure = true; tcpButton(editor(), '清空选择').click(); tcpAccept(await waitFor(tcpConfirmation, '清空未确认')); await delay(80);
  assert.equal(tcpSelected(editor(), 'net.ipv4.tcp_rmem').checked, false); assert.equal(field().value, '4096 262144 33554432'); assert.ok(!field().disabled);
  await refresh(); assert.match(document.querySelector('.a-toast.error[data-message*=保留上次数据]').textContent, /保留上次数据/); assert.ok(card()); testAPI.agentsFailure = false;
  testAPI.tcpTasks[0].status = 'pending'; await refresh(); assert.ok(field().disabled); assert.ok(editor().querySelector('[data-tcp-preset]').disabled); assert.match(editor().textContent, /等待执行/);
  testAPI.tcpTasks = []; await refresh(); assert.ok(!field().disabled); assert.ok(!tcpButton(card(), '切换 CUBIC').disabled); assert.ok(!card().textContent.includes('等待执行'));
  await testSystemTCPPresets({ card, editor, openEditor, refresh, testAPI, mode });
  await testSystemTCPSafety({ card, editor, openEditor, refresh, testAPI });
  await testSystemTCPLayout({ card, editor, refresh, testAPI }); tcpClose(editor());
  tcpButton(card(), '切换 CUBIC').click(); const offline = await waitFor(tcpConfirmation, '离线测试未确认'); const before = testAPI.tcpMutations.length;
  agent.status = 'offline'; await refresh(); tcpAccept(offline); await tcpSettle(); assert.equal(testAPI.tcpMutations.length, before, '离线仍提交'); agent.status = 'online'; await refresh();
  tcpButton(card(), '查看系统参数').click(); agent.metrics.bbr.qdiscs = [{ device: 'eth0', kind: 'fq_pie', root: true }]; await refresh(); assert.match(details().querySelector('[aria-label=网卡实际队列] table').textContent, /fq_pie/, '详情队列未更新');
  tcpClose(details());
  // Losing host ownership must revoke an open editor and its confirmation,
  // even when the account can still read or use the shared node.
  openEditor(); editor().querySelector('[data-tcp-preset]').click(); editor().querySelector('form').requestSubmit();
  await waitFor(tcpConfirmation, '权限撤销测试无确认'); const beforeRevoke = testAPI.tcpMutations.length;
  agent.can_manage = false; await refresh(); await tcpSettle();
  assert.equal(document.querySelector('dialog[open]'), null, '主机权限撤销未关闭受保护弹窗');
  assert.equal(card(), null, '仅获授权使用的节点暴露了主机 TCP 信息');
  assert.equal(testAPI.tcpMutations.length, beforeRevoke, '权限撤销仍提交'); agent.can_manage = true; await refresh();
  openEditor(); testAPI.agentsFailure = 403; await refresh();
  assert.equal(document.querySelector('dialog[open]'), null, '403 后残留节点弹窗');
  assert.equal(region().querySelectorAll('tbody tr').length, 0, '403 后继续保留受保护节点数据'); testAPI.agentsFailure = false; await refresh();
  if (mode === 'bbr') {
    assert.ok(document.querySelector('.a-summary-toolbar [name=status]').closest('.a-field').hidden, 'TCP 筛选区仍显示重复的状态下拉框');
    assert.equal(document.querySelectorAll('.a-tcp-filters .a-field:not([hidden])').length, 3, 'TCP 筛选区应保留三项非重复控件');
    const stats = document.querySelectorAll('.a-tcp-stats button');
    assert.equal(stats.length, 5, 'TCP 状态统计条应覆盖全部五类状态');
    stats[3].click();
    assert.equal(card(), null, '需关注过滤仍显示正常节点');
    assert.ok(card('charlie'), '需关注漏掉离线节点');
    stats[4].click();
    assert.equal(card(), null, '离线过滤仍显示在线节点');
    assert.ok(card('charlie'), '离线过滤漏掉离线节点');
    stats[0].click();
    card().querySelector('[data-tcp-expand]').click();
    assert.ok(card().nextElementSibling.querySelector('.a-tcp-quick'));
    await refresh();
    assert.ok(card().nextElementSibling.querySelector('.a-tcp-quick'), '刷新收起了行内详情');
    card().querySelector('[data-tcp-expand]').click();
    const filter = document.querySelector('.a-tcp-filters [name=algorithm]');
    filter.value = 'cubic'; filter.dispatchEvent(new Event('change',{bubbles:true}));
    assert.ok(card('bravo') && !card(), '算法筛选失败');
    await waitFor(()=>testAPI.uiPreferences?.values?.tcp?.algorithm === 'cubic','筛选未记入账号偏好');
    filter.value = ''; filter.dispatchEvent(new Event('change',{bubbles:true}));
  }
  {
    const batch = document.querySelector('[data-tcp-batch]');
    batch.click();
    const sheet = document.querySelector('dialog.a-tcp-batch[open]');
    tcpButton(sheet,'全选可用').click();
    assert.equal(sheet.querySelectorAll('input:checked').length,2);
    assert.match(sheet.querySelector('input[value=charlie]').closest('label').textContent, /离线/);
    await refresh();
    assert.equal(sheet.querySelectorAll('input:checked').length,2,'批量选择在轮询后丢失');
    sheet.querySelector('form').requestSubmit();
    const confirm = await waitFor(batchConfirmation,'缺少批量确认');
    const baseline = agent.metrics.bbr.parameters['net.core.rmem_max'], writes = testAPI.tcpMutations.length;
    const orderReads = () => testAPI.calls.filter(call => call.path === '/preferences/node-order').length;
    const fleetReads = () => testAPI.calls.filter(call => call.path === '/agents').length;
    const beforeBatch = orderReads(), beforeFleet = fleetReads();
    agent.metrics.bbr.parameters['net.core.rmem_max'] = '16384';
    tcpAccept(confirm);
    await waitFor(()=>sheet.textContent.includes('提交失败') && sheet.textContent.includes('查看回执'),'批量未逐台报告结果');
    assert.equal(testAPI.tcpMutations.length,writes+1);
    assert.equal(testAPI.tcpMutations.at(-1).agent_id,'bravo','基线冲突阻止了后续节点');
    assert.ok(orderReads() - beforeBatch < 2, '批量提交为每个节点重新读取排序偏好');
    const receipt = sheet.querySelector('[data-tcp-retry]').closest('.a-table-scroll');
    assert.ok(receipt.scrollWidth <= receipt.clientWidth + 1, '下发结果需横向滚动才能核对节点');
    if (mode === 'bbr-mobile') {
      const originalWidth = receipt.style.width;
      receipt.style.width = '284px'; // 320px viewport minus the sheet and table insets.
      try {
        const names = receipt.querySelectorAll('tbody .a-probe-name strong');
        assert.equal(names.length, 2);
        for (const name of names) {
          assert.ok(name.clientWidth > 0 && name.scrollWidth <= name.clientWidth + 1, '窄屏回执无法辨认节点名称');
        }
        assert.ok(receipt.scrollWidth <= receipt.clientWidth + 1, '窄屏回执横向溢出');
      } finally { receipt.style.width = originalWidth; }
    }
    assert.ok(fleetReads() - beforeFleet <= 2, '批量预检按节点刷新全量列表');
    assert.ok(testAPI.tcpMutations.at(-1).expected_tcp_parameters['net.core.rmem_max']);
    await tcpSettle();
    sheet.querySelector('[data-tcp-retry=alpha]').click();
    tcpAccept(await waitFor(batchConfirmation,'重试缺少确认'));
    await waitFor(() => testAPI.tcpMutations.length === writes+2,'失败项未重试');
    assert.equal(testAPI.tcpMutations.at(-1).agent_id,'alpha');
    assert.equal(testAPI.tcpMutations.at(-1).expected_tcp_parameters['net.core.rmem_max'],'16384');
    await tcpSettle();
    tcpClose(sheet);
    agent.metrics.bbr.parameters['net.core.rmem_max'] = baseline;
    testAPI.tcpTasks = []; await refresh();
  }
  // Pagination survives a real timer interval and a data refresh.
  const original = [...testAPI.agents];
  testAPI.agents.push(...Array.from({ length: 61 }, (_, index) => ({ ...structuredClone(agent), id: `tcp-extra-${index}`, name: `扩展节点 ${index}` })));
  const pageSize = document.querySelector('.a-main [name=page_size]');
  assert.equal([...pageSize.options].map(option => option.value).join(','), '30,50,100,200');
  assert.equal(pageSize.value, '30');
  await refresh(); tcpButton(document.querySelector('.a-main .a-pagination:not([hidden])'), '下一页').click();
  const pageRows = () => [...region().querySelectorAll('tbody tr')].map(row => row.dataset.refreshKey).join(',');
  const pageSnapshot = pageRows(); assert.ok(!card(), '未实际翻到第二页');
  const callsBeforePoll = testAPI.calls.filter(call => call.path === '/system-tcp/tasks').length;
  await delay(5300); assert.ok(testAPI.calls.filter(call => call.path === '/system-tcp/tasks').length > callsBeforePoll, '未观察到实际定时刷新');
  assert.equal(pageRows(), pageSnapshot, '连续刷新重置分页');
  await refresh(); assert.equal(pageRows(), pageSnapshot, '手动刷新重置分页');
  pageSize.value = '50'; pageSize.dispatchEvent(new Event('change', { bubbles: true }));
  await waitFor(() => region().querySelectorAll('tbody tr').length === 50, 'TCP 每页条数未更新');
  assert.equal(testAPI.pageSizes.tcp.page_size, 50, 'TCP 条数未保存到 API');
  testAPI.agents = original; await refresh();
  location.hash = '#system-bbr-agent-bravo'; await waitFor(() => region()?.querySelectorAll('[data-tcp-expand]').length === 1 && card('bravo') && region().querySelector('.a-tcp-quick'), '节点路由筛选失败');
  assert.equal(document.querySelector('dialog[open]'), null, '切换目标残留旧弹窗'); tcpButton(card('bravo'), '参数调优').click();
  assert.ok(editor().matches(':modal')); location.hash = '#node-settings'; await waitFor(() => document.querySelector('.a-main h2')?.textContent !== 'TCP 调优' && !region(), '离开 TCP 失败');
  const calls = testAPI.calls.filter(call => call.path === '/system-tcp/tasks').length; await delay(5200);
  assert.equal(testAPI.calls.filter(call => call.path === '/system-tcp/tasks').length, calls, '离开后继续轮询');
  assert.equal(testAPI.calls.filter(call => call.path === '/system-tcp/parameters').length, 2, '轮询重复读取参数规则（仅页面目标切换可重读）');
}

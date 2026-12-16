import { batchAgentEligibility, batchTaskOptions, batchCoreVersionLabel } from '../modules/agent-batch.js';
import { coreInstallBlockReason } from '../modules/core-install-state.js';
import { coreSourceForInstall } from '../modules/core-install-source.js';
import { createServiceActionGuard } from '../modules/agent-service-state.js';
import { nodeName } from './node-region.js';
import { pageSizes } from './page-size.js';
import { poll } from './live-dom.js';
import { node, button, actions, stack, table, field, muted, notice, list } from './ui.js';
import { actionName, taskDetail } from './operations.js';

import { batchProgress } from './batch-progress.js';

const alreadyCurrent = '已是最新版';

export function openNodeBatch(ctx, getAgents) {
  const scope = (agent, engine) => JSON.stringify([agent.can_manage !== false,
    agent.shared_allocation?.owner_id || '', agent.runtime?.[engine]?.instance?.id || '']);
  const openedScopes = new Map();
  const guard = createServiceActionGuard(ctx.can);
  const engine = field('内核', 'engine', 'mihomo', { options: ['mihomo', 'xray', 'sing-box', 'ss-rust'] });
  const action = field('操作', 'action', 'upgrade-agent', { options: [['upgrade-agent', '更新 Agent'], ['start', '启动'], ['restart', '重启'], ['stop', '停止'], ['install', '更新内核']] });
  const channel = field('发行通道', 'release_channel', 'stable', { options: [['stable', '稳定版'], ['development', '开发版'], ['custom', '指定版本']] });
  const version = field('指定版本号', 'custom_version', '', { maxlength: 100 });
  const source = field('开发版来源', 'core_source', 'official', { options: [['official', 'MetaCubeX 官方'], ['mirror', 'vernesong 镜像']] });
  const operationFields = node('div', { className: 'a-filter-fields' }, action, engine, channel, version, source);
  const summary = muted('');
  let stale = false;
  const selection = muted('');
  const targetsHead = node('div', {className:'a-batch-target-head'});
  let showingResults = false;
  selection.setAttribute('role', 'status');
  let agents = getAgents(), busy = false, box, targetTable, refreshSequence = 0;
  let byID = new Map();
  const active = () => ctx.current() && box?.open;
  const terminal = task => ['succeeded', 'failed', 'canceled'].includes(task?.status);
  // This model includes unmounted pages. No state is shared with the parent page.
  const rows = new Map();
  const element = control => control.querySelector('input,select');
  const readOptions = values => {
    const options = batchTaskOptions({ get: name => values[name] });
    if (options.action === 'install') options.core_source = coreSourceForInstall(options.engine, values.release_channel, values.core_source);
    return options;
  };
  function eligibility(agent, options) {
    if (!agent) return '节点已不在当前授权范围';
    if (scope(agent, options.engine) !== openedScopes.get(agent.id)?.get(options.engine)) return '目标实例已变化，请关闭后重新选择';
    if (!ctx.can('tasks.execute')) return '需要任务执行权限';
    if (!(agent.capabilities || []).includes(options.engine) && options.action !== 'upgrade-agent') return '内核能力未启用或不受支持';
    if (agent.can_manage === false && ['start', 'restart', 'stop'].includes(options.action)) {
      const runtime = agent.runtime?.[options.engine] || {};
      return guard(options.action, agent.status === 'online', runtime.installed, runtime.service_status, agent, options.engine) ? '本人实例当前状态或权限不支持此操作' : '';
    }
    const base = batchAgentEligibility(agent, options.action, options.engine);
    if (!base.eligible) return base.reason;
    if (options.action === 'install') {
      if (options.core_source === 'mirror' && !(agent.features || []).includes('mihomo-development-source-v1')) return 'Agent 不支持此开发版来源';
      return coreInstallBlockReason(agent, options.engine, ctx.can);
    }
    if (options.action === 'upgrade-agent') {
      if (!ctx.can('agents.manage', agent) || !ctx.can('host.manage', agent)) return '需要此节点的管理授权';
      return agent.agent_up_to_date === true ? alreadyCurrent : '';
    }
    const runtime = agent.runtime?.[options.engine] || {};
    return guard(options.action, true, runtime.installed, runtime.service_status, agent, options.engine) ? '内核状态或权限不支持此操作' : '';
  }
  let restricted = false, inspectRestricted = false;
  const restrictionText = muted('');
  const inspect = button('查看节点', () => { inspectRestricted = !inspectRestricted; controls(); });
  const restriction = node('div',{className:'a-batch-restriction',hidden:true},restrictionText,inspect);
  const all = button('全选', () => {
    if (busy) return;
    const eligible = [...rows.values()].filter(row => !row.reason);
    const selected = eligible.length > 0 && eligible.every(row => row.selected);
    eligible.forEach(row => { row.selected = !selected; });
    controls();
  });
  function controls() {
    form.querySelector('fieldset').disabled = busy;
    const installing = element(action).value === 'install';
    const upgrading = element(action).value === 'upgrade-agent';
    const development = element(engine).value === 'mihomo';
    element(channel).querySelector('[value=development]').disabled = !development;
    if (!development && element(channel).value === 'development') element(channel).value = 'stable';
    ctx.visible(engine, !upgrading);
    ctx.visible(channel, installing);
    ctx.visible(version, installing && element(channel).value === 'custom');
    element(version).required = installing && element(channel).value === 'custom';
    ctx.visible(source, installing && development && element(channel).value === 'development');
    // Keep eligibility available while a required version is still being drafted.
    const options = { action: element(action).value, engine: element(engine).value,
      core_source: coreSourceForInstall(element(engine).value, element(channel).value, element(source).value) };
    let eligible = 0, selected = 0;
    for (const [id, row] of rows) {
      row.reason = eligibility(byID.get(id), options);
      if (row.reason && !busy) row.selected = false;
      if (!row.reason) { eligible++; if (row.selected) selected++; }
    }
    all.textContent = eligible > 0 && selected === eligible ? '取消全选' : '全选';
    all.disabled = busy || !eligible;
    const text = `已选 ${selected} / 可选 ${eligible} 个节点`;
    if (selection.textContent !== text) selection.textContent = text;
    form.querySelector('[type=submit]').disabled = busy || showingResults || !selected;
    const candidates = [...rows.values()];
    const unavailable = !showingResults && !eligible && candidates.length > 0;
    if (unavailable !== restricted) inspectRestricted = false;
    restricted = unavailable;
    restriction.hidden = !unavailable;
    if (unavailable) {
      const reasons = new Set(candidates.map(row => row.reason));
      restrictionText.textContent = reasons.size === 1 ? [...reasons][0] + '。可切换操作或查看节点。' : '当前操作没有可执行的节点。可切换操作或查看限制原因。';
      inspect.textContent = inspectRestricted ? '收起节点' : '查看 ' + candidates.length + ' 个节点';
      inspect.setAttribute('aria-expanded',String(inspectRestricted));
    }
    listRegion.hidden = unavailable && !inspectRestricted;
    const visibleRows = showingResults ? candidates.filter(row => row.result) : candidates.sort((a,b) => Number(Boolean(a.reason))-Number(Boolean(b.reason)));
    targetTable?.updateRows(visibleRows.map(renderRow));
    // Reconciliation preserves input properties; synchronize from the model.
    for (const input of form.querySelectorAll('[name^="batch:"]')) input.checked = rows.get(input.name.slice(6)).selected;
  }
  function count(announce = false) {
    const values = [...rows.values()].map(row => row.result).filter(Boolean);
    const submitted = values.filter(value => value.task).length;
    const failed = values.filter(value => value.error && !value.uncertain).length;
    const uncertain = values.filter(value => value.uncertain).length;
    const unsent = values.filter(value => value.unsent).length;
    const skipped = values.filter(value => value.skipped).length;
    const text = values.length ? `已提交 ${submitted}，提交失败 ${failed}${uncertain ? `，待核实 ${uncertain}` : ''}${unsent ? `，未提交 ${unsent}` : ''}${skipped ? `，已跳过 ${skipped}` : ''}${busy ? ' · 提交中' : ''}` : '';
    if (summary.textContent !== text) summary.textContent = text;
    if (announce && text) ctx.announce(text, failed ? 'error' : uncertain || unsent ? 'warn' : 'ok');
  }
  function syncCandidates() {
    byID = new Map(agents.map(agent => [agent.id,agent]));
    for (const agent of agents) {
      if (!rows.has(agent.id)) {
        openedScopes.set(agent.id, new Map([undefined, 'mihomo', 'xray', 'sing-box', 'ss-rust'].map(engine => [engine, scope(agent, engine)])));
        rows.set(agent.id, { id: agent.id, name: agent.name, selected: false, reason: '', result: null });
      } else rows.get(agent.id).name = agent.name;
    }
    // Clear revoked data, including previous receipts. A removed target never
    // becomes selected again if its ID reappears in a later response.
    for (const [id, row] of rows) if (!byID.has(id)) {
      row.selected = false; row.name = '节点已不在当前授权范围'; row.result = null;
    }
    controls(); count();
  }
  async function refresh() {
    const sequence = ++refreshSequence;
    try {
      const fresh = list(await ctx.api('/agents'));
      if (!active() || sequence !== refreshSequence) return false;
      agents = getAgents(fresh); stale = false; syncCandidates(); return true;
    } catch (error) {
      if (active() && sequence === refreshSequence) {
        if (error.status === 403) { agents = []; syncCandidates(); }
        if (!stale && !busy) ctx.announce('状态刷新失败，暂时无法核实节点状态。', 'warn');
        stale = true;
      }
      throw error;
    }
  }
  async function submitOne(id, options) {
    const row = rows.get(id);
    if (!active()) return;
    const reason = eligibility(byID.get(id), options);
    row.result = { options: { ...options } };
    if (reason === alreadyCurrent) row.result.skipped = true;
    else if (reason) row.result.error = reason;
    if (!reason) {
      try {
        const task = await ctx.api('/tasks', { method: 'POST', body: { agent_id: id, ...options } });
        if (!active()) return;
        if (task === null && options.skip_if_current) row.result.skipped = true;
        else row.result.task = task;
      } catch (error) {
        if (error.name === 'AbortError') throw error;
        if (!active()) return;
        row.result.error = error.message;
        row.result.uncertain = !error.status || error.status === 408 || error.status >= 500;
      }
    }
  }
  const form = ctx.form([
    operationFields,
    targetsHead,
  ], '核对操作', async values => {
    if (busy || showingResults) return;
    const options = readOptions(values);
    const selected = [...rows.values()].filter(row => row.selected);
    busy = true; controls();
    try {
      if (!await refresh()) return;
      if (selected.some(row => row.reason && row.reason !== alreadyCurrent)) throw new Error('所选节点状态已变化，请检查选择后重试');
      const targets = selected.filter(row => !row.reason).map(row => row.id);
      if (!targets.length) return;
      const hint = ({install:'更新后对应内核服务会重启。', 'upgrade-agent':'更新期间 Agent 短暂离线。', stop:'现有连接会立即中断。',restart:'连接会短暂中断。'})[options.action] || '';
      const context = [options.engine, options.core_version && batchCoreVersionLabel(options.core_version), options.core_source && ({official:'MetaCubeX 官方',mirror:'vernesong 镜像'}[options.core_source])].filter(Boolean).join(' · ');
      const facts = node('dl', {className:'a-confirm-facts'},
        node('div',{},node('dt',{},'操作'),node('dd',{},[actionName(options.action),context].filter(Boolean).join(' · '))),
        node('div',{},node('dt',{},'所选目标'),node('dd',{},`${targets.length} 个节点`)));
      const names = targets.map(id => nodeName(ctx, byID.get(id)));
      const targetsList = node('div', {className:'a-confirm-targets'}, names.slice(0,3));
      if (names.length > 3) targetsList.append(node('details',{className:'a-node-fold'},
        node('summary',{},'其余 ' + (names.length-3) + ' 个节点'),node('div',{className:'a-stack'},names.slice(3))));
      if (!await ctx.confirm(stack(facts,targetsList,hint && notice(hint,'warn')), '执行批量操作', {
        title:'确认批量操作', glyph:'list', surface:'a-node-sheet a-confirm-sheet',
      }) || !active()) return;
      if (!await refresh()) return;
      for (const row of rows.values()) row.result = null;
      dismiss.hidden = true;
      const completed = await dispatch(box,targets,async id => {
        const original = JSON.parse(openedScopes.get(id).get(options.engine));
        await submitOne(id, { ...options, expected_instance_id: original[2] });
      }, active);
      for (const id of targets.slice(completed)) rows.get(id).result = {unsent:true};
      if (completed < targets.length) {
        for (const row of rows.values()) row.selected = Boolean(row.result?.unsent);
      }
      dismiss.hidden = false;
      if (active()) showPhase(true);
    } finally { busy = false; dismiss.hidden = false; if (active()) { controls(); count(showingResults); } }
  });
  const dispatch = batchProgress(form,'批量操作');
  function updateReceipt(row, task) {
    // Missing or unauthorized details do not undo an accepted submission.
    // Retain only the ID for reconciliation, never the old result or error.
    const result = row.result;
    result.unavailable = task?.agent_id !== row.id;
    result.task = result.unavailable ? {id:result.task.id} : task;
  }
  function renderRow(row) {
    return Object.assign(() => {
      const result = row.result;
      const text = result?.unsent ? '未提交' : result?.uncertain ? '待核实' : result?.skipped ? '已跳过'
        : result?.unavailable ? '结果暂不可查'
        : result?.task ? ({pending:'等待执行',running:'执行中',succeeded:'执行成功',failed:'执行失败',canceled:'已取消'}[result.task.status] || '已提交') : result?.error || (result ? '正在提交' : '');
      const agent = byID.get(row.id);
      const error = result?.error || result?.task?.error;
      const receipt = error
        ? node('details',{className:'a-batch-receipt'},node('summary',{},result?.error && !result.uncertain ? '提交失败 · 查看原因' : text + ' · 查看原因'),node('p',{},error))
        : node('span',{className:'a-batch-receipt'},text);
      const reason = showingResults && result?.skipped ? alreadyCurrent : row.reason;
      return [field(nodeName(ctx, agent || {id:row.id, name:row.name, region_code:''}), `batch:${row.id}`, row.selected, { type: 'checkbox', disabled: busy || showingResults || Boolean(row.reason), 'aria-label': `批量操作：${row.name}`,
        onchange(event) { row.selected = event.target.checked; controls(); } }), node('span', {className:reason?'a-muted':'a-batch-eligible'},reason || '可执行'), stack(receipt,actions(
        button('重试此项', () => void ctx.mutate(null, async () => {
          if (busy || !row.result?.error || row.result.uncertain) return;
          const options = { ...row.result.options };
          busy = true; controls();
          try { if (await refresh()) await submitOne(row.id, options); }
          finally { busy = false; if (active()) { controls(); count(showingResults); } }
        }), { hidden: !result?.error || result.uncertain, disabled: busy || Boolean(result?.error && eligibility(byID.get(row.id), result.options)) }),
        button('任务详情', event => void ctx.mutate(event.currentTarget, () => taskDetail(ctx, row.result.task.id)), { hidden: !result?.task || result.unavailable || !ctx.can('tasks.read') }),
      ))];
    }, { id: row.id });
  }
  targetTable = table(['节点', '条件', '执行结果'], [], {
    label: '批量操作节点与结果', paginate:pageSizes[0], rowKey: row => row.id, emptyText: '暂无授权节点',
  });
  const listRegion = node('div', {className:'a-batch-targets'},targetTable);
  const footer = form.lastElementChild;
  const submit = form.querySelector('[type=submit]');
  const back = button('返回选择', () => showPhase(false), {hidden:true});
  const dismiss = button('取消', () => box.querySelector('[aria-label=关闭]').click());
  footer.prepend(dismiss,back);
  targetsHead.append(stack(node('h3',{},'选择目标节点'),selection),all);
  all.title = '选择全部授权节点中的可执行项，包含其他分页';
  form.querySelector('fieldset').append(summary,restriction,listRegion);
  function showPhase(result) {
    showingResults = result;
    box.dataset.batchPhase = result ? 'result' : 'select';
    box.setHeading(result ? '批量提交结果' : '批量操作');
    operationFields.hidden = targetsHead.hidden = submit.hidden = result;
    summary.hidden = back.hidden = !result;
    dismiss.textContent = result ? '返回列表' : '取消';
    dismiss.classList.toggle('primary',result);
    controls();
    if (!result) all.focus();
    else dismiss.focus();
  }
  for (const control of [engine, action, channel, source]) element(control).addEventListener('change', controls);
  form.querySelector('[type=submit]').addEventListener('mutationend', controls);
  box = ctx.dialog('批量操作', form, {surface:'a-node-sheet a-batch-sheet',glyph:'list'});
  showPhase(false);
  syncCandidates();
  poll({ ...ctx, current: active, onRefreshError: () => { if (!stale) ctx.announce('任务状态刷新失败，保留已有结果。', 'warn'); } }, async () => {
    if (busy) return;
    const sequence = refreshSequence;
    if (!await refresh() || busy) return;
    if (!ctx.can('tasks.read')) return;
    const pending = [...rows.values()].filter(row => row.result?.task && !terminal(row.result.task));
    const valid = () => active() && !busy && sequence + 1 === refreshSequence;
    for (let start = 0; start < pending.length; start += 100) {
      const group = pending.slice(start,start+100);
      const ids = group.map(row => row.result.task.id).join(',');
      try {
        const tasks = await ctx.api(`/tasks?view=status&task_ids=${encodeURIComponent(ids)}`);
        if (!valid()) return;
        const received = new Map(tasks.map(task => [task.id,task]));
        for (const row of group) {
          updateReceipt(row, received.get(row.result.task.id));
        }
      } catch (error) {
        if (valid() && [401,403].includes(error.status)) {
          for (const row of rows.values()) if (row.result?.task) updateReceipt(row);
          controls(); count();
        }
        throw error;
      }
    }
    if (pending.length) { controls(); count(); }
  });
  return box;
}

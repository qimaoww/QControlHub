import { receiptSignal, uncertainWrite } from './batch-receipts.js';
import { summaryStrip } from './summary-strip.js';
import { actionMenu } from './action-menu.js';
import { bindPreferenceFields } from './preferences.js';
import { panelNavigation } from './panel-layout.js';
import { resourceField, selectMenuOpen } from './resource-picker.js';
import { tcpBatch } from './tcp-batch.js';
import { pageSizePreference, recordPages } from './page-size.js';
import { readRegion, loadingTable } from "./loading.js";
import { systemBBRState, validateTCPSelection, validateTCPAvailability, hasTCPParameter, taskLabel, tcpPersistencePath, normalizeTCPValue, tcpParameterGroup, tcpParameterGroups, tcpByteHint, tcpDrift } from '../modules/system-bbr-model.js';
import { systemTCPPresets, prepareTCPPreset } from '../modules/system-bbr-presets.js';
import { orderNodesBySavedOrder } from '../modules/node-order.js';
import { diagnosticError } from '../modules/errors.js';
import { patch, poll } from './live-dom.js';
import { nodeName, nodeDialogContext } from './node-region.js';
import { node, button, actions, stack, section, table, badge, statusBadge, field, muted, list, notice } from './ui.js';
import { date, taskDetail } from './operations.js';

export function readTCPBaseline(ctx) {
  const signal = receiptSignal(ctx);
  return Promise.all([
    ctx.api('/agents?view=tcp', {signal}), ctx.can('tasks.read') ? ctx.api('/system-tcp/tasks', {signal}) : [],
  ]);
}

export async function postTCPTask(ctx, id, action, settings, baseline, batchID) {
  const body = {agent_id:id, action, engine:''};
  if (settings) body.tcp_settings = settings;
  if (baseline) {
    body.expected_tcp_parameters = baseline;
    body.batch_id = batchID;
  }
  try {
    const task = await ctx.api('/tasks', {method:'POST', body, signal:baseline ? receiptSignal(ctx,true) : ctx.signal});
    if (baseline && (!task?.id || (task.agent_id && task.agent_id !== id) || (task.action && task.action !== action))) return null;
    return task;
  } catch (error) {
    error.uncertain = uncertainWrite(error);
    throw error;
  }
}

export async function tcpPage(ctx) {
  let agents = [], rules = [], tasks = [], order = null, agentsReady = false, rulesReady = false, tasksReady = !ctx.can('tasks.read');
  const latest = new Map();
  const drafts = ctx.state?.data ? (ctx.state.data.analyticsTCPDrafts ||= new Map()) : new Map();
  const submitting = new Set();
  const results = node('div');
  const resultTable = loadingTable(['节点', '状态', '拥塞与队列', '托管状态', '内核', '操作'], 'TCP 调优', { rowKey: row => row.refreshKey, motion: false, paginate: false, afterRow: row => row.detail });
  results.append(resultTable);
  const paging = recordPages(() => draw());
  const pageSize = pageSizePreference(ctx, 'tcp', size => paging.setSize(size));
  // Keep the summary line on narrow screens without claiming an empty result.
  const pageCount = muted('共 — 条 · 第 — / — 页');
  const previous = button('上一页', () => paging.setPage(paging.page - 1));
  const next = button('下一页', () => paging.setPage(paging.page + 1));
  previous.disabled = next.disabled = true;
  const pages = node('div', { className: 'a-pagination' }, pageCount, actions(pageSize.element, previous, next));
  let serial = 0, viewRefresh, actionRefresh;
  const dialogs = new Set(), confirmations = new Map();
  const observe = refresh => { dialogs.add(refresh); };
  const syncDialogs = () => {
    for (const [id, box] of confirmations) if (!owned(currentAgent(id))) box?.close();
    for (const refresh of dialogs) if (!refresh()) dialogs.delete(refresh);
  };
  async function confirmFor(id, message, label, options) {
    const before = new Set(document.querySelectorAll('dialog'));
    const agent = currentAgent(id);
    const result = (agent ? nodeDialogContext(ctx, agent) : ctx).confirm(message, label, options);
    const box = [...document.querySelectorAll('dialog')].find(dialog => !before.has(dialog));
    confirmations.set(id, box);
    try { return await result; } finally { if (confirmations.get(id) === box) confirmations.delete(id); }
  }
  const owned = agent => agent && ctx.can('agents.manage', agent) && agent.can_manage !== false;
  let selectedID = location.hash.startsWith('#system-bbr-agent-') ? decodeURIComponent(location.hash.slice('#system-bbr-agent-'.length)) : '';
  let expanded = selectedID, selectionTouched = Boolean(selectedID), expansionTouched = Boolean(selectedID);
  const availableNodes = () => orderNodesBySavedOrder(list(agents), order?.ids).filter(agent => agent.can_manage !== false);
  function normalizeSelection() {
    if (!agentsReady) return;
    const allowed = new Set(availableNodes().map(agent => agent.id));
    if (selectedID && !allowed.has(selectedID)) { selectedID = ''; ctx.preferences?.patch('tcp', {agent: ''}); }
    if (expanded && !allowed.has(expanded)) { expanded = ''; ctx.preferences?.patch('tcp', {expanded: ''}); }
    for (const id of drafts.keys()) if (!allowed.has(id)) drafts.delete(id);
  }
  function expand(id) {
    expanded = id;
    expansionTouched = true;
    ctx.preferences?.patch('tcp', {expanded});
  }
  void ctx.preferences?.ready().then(() => {
    if (!ctx.current()) return;
    const saved = ctx.preferences.get('tcp');
    if (!selectionTouched) selectedID = saved.agent || '';
    else if (selectedID) ctx.preferences.patch('tcp', {agent: selectedID, expanded});
    if (!expansionTouched) expanded = saved.expanded || '';
    if (agentsReady) { normalizeSelection(); draw(); }
  });
  const setTasks = values => { if (!ctx.can('tasks.read')) return; latest.clear(); for (const task of list(values)) if (!latest.has(task.agent_id)) latest.set(task.agent_id, task); };
  setTasks(tasks);
  const currentAgent = id => list(agents).find(agent => agent.id === id);
  const busy = id => submitting.has(id) || ['pending', 'running'].includes(latest.get(id)?.status);
  const editable = agent => tasksReady && owned(agent) && ctx.can('tasks.execute') && systemBBRState(agent).controllable && !busy(agent.id);
  async function reload() {
    const sequence = ++serial;
    const pending = (async () => {
      // A submission checks a newer baseline than any in-flight view refresh.
      await viewRefresh;
      if (!ctx.current() || sequence !== serial) return;
      try {
        // Display order belongs to refreshView, not the per-node write preflight.
        const [fresh, taskItems] = await readTCPBaseline(ctx);
        if (!ctx.current() || sequence !== serial) return;
        agents = fresh; agentsReady = tasksReady = true; normalizeSelection();
        setTasks(taskItems);
        draw(); syncDialogs();
        return true;
      } catch (error) {
        if (ctx.current() && sequence === serial && [401, 403].includes(error.status)) {
          agents = []; latest.clear(); drafts.clear(); draw(); syncDialogs();
        }
        throw error;
      }
    })();
    actionRefresh = pending;
    try { return await pending; }
    finally { if (actionRefresh === pending) actionRefresh = null; }
  }
  async function submit(id, action, settings, confirmedBaseline, batchID) {
    const initial = currentAgent(id);
    if (!editable(initial)) throw new Error('节点状态或权限已变化，请刷新后重试。');
    const changes = settings || { 'net.ipv4.tcp_congestion_control': action === 'enable-bbr' ? 'bbr' : 'cubic', 'net.core.default_qdisc': 'fq' };
    validateTCPAvailability(changes, initial.metrics?.bbr?.parameters);
    const baseline = Object.fromEntries(Object.keys(changes).map(key => [key, normalizeTCPValue((confirmedBaseline || initial.metrics.bbr.parameters)[key])]));
    submitting.add(id);
    if (!confirmedBaseline) { draw(); syncDialogs(); }
    try {
      if (!confirmedBaseline) {
        const diff = table(['Sysctl 参数', '当前值', '目标值'], Object.entries(changes).map(([key, value]) => [key, baseline[key], value]), {label:'参数变更', paginate:0});
        const memory = Object.keys(changes).some(key => /rmem|wmem/.test(key) && normalizeTCPValue(changes[key]) !== baseline[key]);
        const summary = stack(diff, muted(tcpPersistencePath), memory && notice('缓冲区上限请结合节点内存与并发连接数评估。','warn'));
        if (!await confirmFor(id, summary, '确认下发', {title:'确认应用 TCP 参数', surface:'a-tcp-confirm'})) return;
      }
      if (!ctx.current()) return;
      const refreshed = confirmedBaseline || await reload();
      if (!ctx.current()) return;
      if (!refreshed) throw new Error('节点状态正在更新，请核对后重试。');
      const agent = currentAgent(id);
      if (!owned(agent) || !ctx.can('tasks.execute') || !systemBBRState(agent).controllable || ['pending', 'running'].includes(latest.get(id)?.status)) throw new Error('节点或任务状态已变化，请刷新核对后重新操作。');
      validateTCPAvailability(changes, agent.metrics?.bbr?.parameters);
      if (Object.keys(changes).some(key => normalizeTCPValue(agent.metrics.bbr.parameters[key]) !== baseline[key])) throw new Error('参数已变化，请核对当前值后重新确认。');
      const task = await postTCPTask(ctx, id, action, settings, confirmedBaseline && baseline, batchID);
      if (!ctx.current()) return;
      if (!task) return;
      latest.set(id, ctx.can('tasks.read') ? task : { ...task, status: 'submitted' });
      if (settings && !confirmedBaseline) drafts.delete(id);
      if (!confirmedBaseline) ctx.announce('TCP 调优任务已提交，等待 Agent 执行。');
      return task;
    } finally { submitting.delete(id); if (ctx.current() && !confirmedBaseline) { draw(); syncDialogs(); } }
  }
  async function action(id, name) {
    const task = await submit(id, name);
    if (task && ctx.can('tasks.read')) await taskDetail(ctx, task.id, {targetAgent:currentAgent(task.agent_id)});
  }
  function editor(id, preset) {
    const agent = currentAgent(id);
    if (!editable(agent)) return;
    const parameters = agent.metrics?.bbr?.parameters || {};
    const draft = preset ? prepareTCPPreset(preset.id, rules, parameters, drafts.get(id) || {}) : drafts.get(id) || {};
    const currentLabels = new Map(), conversions = new Map();
    const groups = new Map(tcpParameterGroups.map(([key]) => [key, []]));
    for (const rule of rules) {
      const value = field(rule.key, rule.key, draft[rule.key] ?? parameters[rule.key] ?? '', {
        options: rule.choices?.length ? rule.choices : undefined, disabled: !hasTCPParameter(parameters, rule.key),
        hint: `当前：${hasTCPParameter(parameters, rule.key) ? parameters[rule.key] : '未上报'}`,
      });
      currentLabels.set(rule.key, value.querySelector('.a-field-hint'));
      const hint = muted('');
      conversions.set(rule.key, hint);
      const toggle = field(rule.label || rule.key, `select:${rule.key}`, Object.hasOwn(draft, rule.key), {type:'checkbox'});
      groups.get(tcpParameterGroup(rule.key)).push(node('div', {className:'a-tcp-rule'}, toggle, value, hint));
    }
    const choices = tcpParameterGroups.filter(([key]) => groups.get(key).length);
    const groupPanels = new Map(choices.map(([key]) => [key, node('div', {className:'a-tcp-rules', 'data-tcp-group':key}, groups.get(key))]));
    const nav = panelNavigation('TCP 参数分组', choices, selectGroup);
    function selectGroup(key) {
      nav.select(key);
      groupPanels.forEach((panel, id) => { panel.hidden = key !== id; });
    }
    if (choices.length) selectGroup(choices[0][0]);
    const draftState = muted('');
    const capture = () => {
      if (submitting.has(id) || clearing || !ctx.current()) return drafts.get(id) || {};
      const values = {};
      for (const rule of list(rules)) if (form.elements.namedItem(`select:${rule.key}`).checked) values[rule.key] = form.elements.namedItem(rule.key).value;
      if (submitting.has(id) || !ctx.current()) return drafts.get(id) || {};
      drafts.set(id, values);
      draftState.textContent = `${Object.keys(values).length} 项待应用`;
      draw(); reconcile();
      return values;
    };
    const form = ctx.form([node('div', {className:'a-tcp-groups'}, nav.element, node('div', {className:'a-tcp-group-body'}, [...groupPanels.values()]))], '预览并提交', async () => {
      const settings = validateTCPSelection(capture(), rules);
      const task = await submit(id, 'configure-tcp', settings);
      if (!task) return;
      box.close();
      if (ctx.can('tasks.read')) await taskDetail(ctx, task.id, {targetAgent:currentAgent(task.agent_id)});
    });
    const presetButtons = systemTCPPresets.map(preset => button(preset.name, () => {
      try {
        const fresh = currentAgent(id);
        if (!editable(fresh)) throw new Error('节点状态或权限已变化，请刷新后重试。');
        const next = prepareTCPPreset(preset.id, rules, fresh.metrics?.bbr?.parameters, capture());
        for (const rule of list(rules)) {
          form.elements.namedItem(`select:${rule.key}`).checked = Object.hasOwn(next, rule.key);
          if (Object.hasOwn(next, rule.key)) form.elements.namedItem(rule.key).value = next[rule.key];
        }
        capture();
      } catch (failure) { ctx.announce(failure.message, 'error'); }
    }, { 'data-tcp-preset': preset.id }));
    let clearing = false;
    const reset = button('清空选择', async () => {
      if (clearing || !editable(currentAgent(id))) return;
      const values = capture();
      clearing = true; reconcile();
      try {
      if (Object.keys(values).length && !await confirmFor(id, '清空此节点未提交的 TCP 参数选择？已保存的系统配置不受影响。', '清空选择')) return;
      if (!ctx.current() || !box.isConnected) return;
      for (const rule of list(rules)) {
        form.elements.namedItem(`select:${rule.key}`).checked = false;
        form.elements.namedItem(rule.key).value = currentAgent(id)?.metrics?.bbr?.parameters?.[rule.key] ?? '';
      }
      clearing = false; capture();
      } finally { clearing = false; reconcile(); }
    }, { 'data-tcp-reset': '' });
    form.querySelector('fieldset').prepend(node('div',{className:'a-tcp-preset-bar'}, ...presetButtons, draftState, reset));
    for (const rule of list(rules)) for (const type of ['input', 'change']) form.elements.namedItem(rule.key).addEventListener(type, () => { form.elements.namedItem(`select:${rule.key}`).checked = true; capture(); });
    for (const rule of list(rules)) form.elements.namedItem(rule.key).addEventListener('blur', reconcile);
    form.addEventListener('change', () => { capture(); });
    const liveStatus = muted('');
    form.querySelector('fieldset').prepend(liveStatus);
    const box = nodeDialogContext(ctx,agent).dialog("TCP 参数调优", form, { wide: true, surface:"a-tcp-editor" });
    function reconcile() {
      if (!ctx.current() || !box.isConnected) return false;
      const fresh = currentAgent(id);
      if (!fresh || !owned(fresh)) { box.close(); drafts.delete(id); return false; }
      const locked = clearing || !editable(fresh), current = fresh.metrics?.bbr?.parameters || {}, values = drafts.get(id) || {};
      const status = locked ? (busy(id) ? taskLabel(latest.get(id)?.status) || '等待确认' : systemBBRState(fresh).text) : '';
      if (liveStatus.textContent !== status) liveStatus.textContent = status;
      for (const rule of list(rules)) {
        const select = form.elements.namedItem(`select:${rule.key}`), input = form.elements.namedItem(rule.key), selected = Object.hasOwn(values, rule.key), available = hasTCPParameter(current, rule.key);
        if (select.checked !== selected) select.checked = selected;
        select.toggleAttribute('disabled', locked || !available);
        input.toggleAttribute('disabled', locked || !available);
        const label = currentLabels.get(rule.key), text = `当前：${available ? current[rule.key] : '未上报'}`;
        if (label.textContent !== text) label.textContent = text;
        const desired = String(values[rule.key] ?? current[rule.key] ?? '');
        if (input.value !== desired && document.activeElement !== input && !selectMenuOpen(input)) input.value = desired;
        const hint = conversions.get(rule.key);
        const readable = tcpByteHint(rule.key, input.value);
        const hintText = readable ? '≈ ' + readable : '';
        if (hint.textContent !== hintText) hint.textContent = hintText;
        hint.toggleAttribute('hidden', !readable);
      }
      presetButtons.forEach((control, index) => {
        let unavailable = '';
        try { prepareTCPPreset(systemTCPPresets[index].id, rules, current); } catch (failure) { unavailable = failure.message; }
        control.toggleAttribute('disabled', locked || Boolean(unavailable));
        if (control.title !== unavailable) control.title = unavailable;
      });
      reset.toggleAttribute('disabled', locked);
      form.querySelector('[type=submit]').toggleAttribute('disabled', locked);
      return true;
    }
    capture(); observe(reconcile);
  }
  function parameters(id) {
    const content = stack(), box = nodeDialogContext(ctx,currentAgent(id)).dialog('系统参数', content, {wide:true, surface:'a-tcp-system'});
    const edit = button('去参数调优', () => { box.close(); editor(id); });
    const collected = muted('');
    const body = stack();
    content.append(body, actions(collected, edit, button('关闭', () => box.close())));
    box.prepareActions(content);
    let signature;
    function refresh() {
      const agent = currentAgent(id);
      if (!ctx.current() || !box.open) return false;
      if (!agent || agent.can_manage === false) { box.close(); return false; }
      edit.toggleAttribute('hidden', !owned(agent) || !ctx.can('tasks.execute'));
      edit.toggleAttribute('disabled', !rulesReady || !editable(agent));
      const metrics = agent.metrics?.bbr || {}, next = JSON.stringify(metrics);
      if (signature === next) return true;
      signature = next;
      const keys = new Set([...Object.keys(metrics.parameters || {}), ...Object.keys(metrics.configured_parameters || {})]);
      const rows = [...keys].map(key => [key, metrics.parameters?.[key] ?? '未上报', metrics.configured_parameters?.[key] ?? '—']
        .map(value => node('td', {className:tcpDrift(metrics,key) ? 'a-tcp-drift' : ''}, value)));
      patch(body,stack(metrics.error && notice(diagnosticError(metrics.error)),
        actions(node('strong',{},'已加载算法'), list(metrics.available_algorithms).length ? metrics.available_algorithms.map(v=>badge(v)) : muted('未上报')),
        section('网卡实际队列',table(['网卡','队列','层级'],list(metrics.qdiscs).map(v=>[v.device,v.kind,[v.root ? '根队列' : v.parent,v.handle].filter(Boolean).join(' · ') || '—']),{label:'网卡实际队列',paginate:0})),
        metrics.qdisc_error && notice(diagnosticError(metrics.qdisc_error)),
        table(['内核参数','当前运行值','面板保存值'],rows,{label:'内核当前参数',paginate:0})));
      collected.textContent = '参数采集 · ' + date(metrics.collected_at);
      return true;
    }
    refresh(); observe(refresh);
  }
  function quickView(agent, persistence) {
    const metrics = agent.metrics?.bbr || {}, current = metrics.parameters || {};
    const cards = systemTCPPresets.map(preset => {
      const matches = Object.entries(preset.settings).every(([key,value]) => normalizeTCPValue(current[key]) === value);
      let reason = '';
      try { prepareTCPPreset(preset.id,rules,current); } catch (error) { reason = error.message; }
      return node('div', {className:'a-tcp-preset'}, actions(node('strong',{},preset.name), matches && badge('当前生效','ok')),
        node('code',{},tcpPersistencePath), actions(owned(agent) && ctx.can('tasks.execute') && button('应用预设',()=>editor(agent.id,preset),
          {disabled:!editable(agent) || !rulesReady || Boolean(reason), title:reason}),
          button('查看系统参数',()=>parameters(agent.id),{'data-tcp-inspect':''})));
    });
    const keys = [...new Set(systemTCPPresets.flatMap(p=>Object.keys(p.settings)))].filter(key => !rules.find(rule => rule.key === key)?.tuple);
    const snapshot = node('div',{className:'a-tcp-snapshot'}, node('strong',{},'核心参数 · 当前值 / 保存值'),
      muted(persistence),
      node('dl',{}, keys.map(key=>node('div',{},node('dt',{},key),node('dd',{className:tcpDrift(metrics,key)?'a-tcp-drift':''},normalizeTCPValue(current[key]) || '—', ' / ', normalizeTCPValue(metrics.configured_parameters?.[key]) || '—')))));
    return node('tr',{className:'a-expanded-detail','data-refresh-key':'quick-'+agent.id},node('td',{colspan:6},node('div',{className:'a-tcp-quick'},cards,snapshot)));
  }
  const batch = ctx.can('tasks.execute') && ctx.can('agents.manage') && button('批量下发', () => tcpBatch(ctx, {
    agents:availableNodes, rules:() => rules, editable, observe, reload, redraw:draw,
    reason:agent => !owned(agent) || !ctx.can('tasks.execute') ? '权限不足' : !tasksReady ? '等待任务状态' : busy(agent.id) ? '任务执行中' : '',
    submit:(id,settings,baseline,batchID) => submit(id,'configure-tcp',settings,baseline,batchID),
    detail:(task,agent) => taskDetail(ctx,task.id,{targetAgent:agent}),
  }), {disabled:true,tone:'primary','data-tcp-batch':''});
  const filter = resourceField('节点', 'agent_id', '', {options:[['','全部节点']]});
  const algorithm = field('拥塞算法','algorithm','',{options:[['','全部算法']]});
  const statuses = [['','全部状态'],['bbr','已启用 BBR'],['managed','托管持久化'],['attention','配置漂移 / 需关注'],['offline','节点离线']];
  const status = field('状态','status','',{options:statuses});
  const search = field('搜索','search','',{type:'search',placeholder:'节点 / 内核 / 算法'});
  const picker = filter.querySelector('select'), alg = algorithm.querySelector('select'), state = status.querySelector('select'), query = search.querySelector('input');
  const stats = summaryStrip([['','全部'], ['bbr','BBR','ok'], ['managed','托管'], ['attention','漂移/关注','warn']], key => {
    state.value = key;
    state.dispatchEvent(new Event('change',{bubbles:true}));
  });
  stats.element.classList.add('a-tcp-stats');
  const filters = node('div',{className:'a-tcp-filters'},filter,algorithm,status,search);
  picker.addEventListener('change', () => {
    selectionTouched = true;
    selectedID = picker.value;
    expand(selectedID);
    ctx.preferences?.patch('tcp', {agent:selectedID});
    paging.setPage(1);
  });
  for (const input of [alg,state,query]) input.addEventListener(input === query ? 'input' : 'change', () => paging.setPage(1));
  bindPreferenceFields(ctx,'tcp',[algorithm,status,search],{restore:draw});
  function draw() {
    if (!agentsReady) return;
    const available = availableNodes();
    const signature = JSON.stringify(available.map(agent => [agent.id, agent.name, agent.status, agent.region_code, agent.labels?.region_code]));
    const allowed = new Set(available.map(agent => agent.id));
    const removed = [...picker.options].some(option => option.value && !allowed.has(option.value));
    if (picker.dataset.options !== signature && (removed || !selectMenuOpen(picker))) {
      picker.replaceChildren(picker.querySelector('button'), node('option', {value:''}, '全部节点'),
        ...available.map(agent => node('option', {value:agent.id,'data-status':agent.status}, nodeName(ctx,agent))));
      picker.dataset.options = signature;
    }
    if (picker.value !== selectedID) picker.value = selectedID;
    const algorithms = [...new Set(available.flatMap(agent => {
      const bbr = agent.metrics?.bbr;
      return [bbr?.congestion_control, ...list(bbr?.available_algorithms)];
    }).concat(alg.value).filter(Boolean))].sort();
    const keys = JSON.stringify(algorithms);
    if (alg.dataset.options !== keys && !selectMenuOpen(alg)) {
      const previous = alg.value;
      alg.replaceChildren(alg.querySelector('button'),node('option',{value:''},'全部算法'),...algorithms.map(v=>node('option',{value:v},v)));
      alg.value = previous;
      alg.dataset.options = keys;
    }
    if (batch) batch.toggleAttribute('disabled', !rulesReady || !available.length);
    const records = available.map(agent => {
      const metrics = agent.metrics?.bbr || {}, current = systemBBRState(agent), task = latest.get(agent.id);
      const drift = Object.keys(metrics.configured_parameters || {}).some(key => tcpDrift(metrics,key));
      const flags = {managed:metrics.persistence === 'managed', bbr:/^bbr/.test(metrics.congestion_control), offline:agent.status !== 'online',
        attention:drift || !current.controllable || Boolean(metrics.error || metrics.qdisc_error) || task?.status === 'failed'};
      return {agent, metrics, current, task, flags, drift};
    });
    const counts = {'':records.length};
    for (const key of ['bbr','managed','attention']) counts[key] = records.filter(record => record.flags[key]).length;
    stats.update(counts,state.value);
    const term = query.value.trim().toLowerCase();
    const visible = records.filter(({agent,metrics,flags}) => (!selectedID || agent.id === selectedID)
      && (!alg.value || metrics.congestion_control === alg.value) && (!state.value || flags[state.value])
      && [agent.name,agent.id,metrics.kernel_release,metrics.congestion_control].some(value=>String(value || '').toLowerCase().includes(term)));
    const ordered = paging.slice(visible);
    const summary = paging.summary();
    if (pageCount.textContent !== summary) pageCount.textContent = summary;
    previous.toggleAttribute('disabled', paging.page <= 1); next.toggleAttribute('disabled', paging.page >= paging.last);
    pages.toggleAttribute('hidden', !visible.length);
    const rows = ordered.map(({agent,metrics,current,task,flags,drift}) => {
      const name = button(nodeName(ctx,agent,available),()=>{ expand(expanded === agent.id ? '' : agent.id); draw(); },
        {className:'a-tcp-expand', 'data-tcp-expand':agent.id, 'aria-expanded':String(expanded === agent.id)});
      const hasDraft = Object.keys(drafts.get(agent.id) || {}).length > 0;
      const writable = owned(agent) && ctx.can('tasks.execute');
      const persistence = drift ? '配置漂移' : flags.managed ? `托管 ${Object.keys(metrics.configured_parameters || {}).length} 项` : metrics.persistence === 'error' ? '配置冲突' : '未托管';
      const diagnostic = metrics.error && '部分参数读取失败';
      const receipt = task?.status === 'submitted' && taskLabel(task.status);
      const nodeState = flags.offline ? statusBadge('离线', 'bad') : current.controllable ? statusBadge('在线', 'ok') : statusBadge(current.text, current.tone);
      nodeState.title = [current.text, persistence, diagnostic, hasDraft && '有草稿'].filter(Boolean).join(' · ');
      const menu = actionMenu('更多操作', [button('查看系统参数',()=>parameters(agent.id)), task && ctx.can('tasks.read') &&
        button('任务详情',event=>void ctx.mutate(event.currentTarget,()=>taskDetail(ctx,task.id,{targetAgent:agent})))]);
      const row = [
        name,
        node('span', {className:'a-record-line'}, nodeState, hasDraft && muted('有草稿'), receipt && muted(receipt)),
        node('code',{className:'a-tcp-congestion'},[metrics.congestion_control || '—',metrics.default_qdisc || '—'].join(' · ')),
        statusBadge(persistence, drift || metrics.persistence === 'error' ? 'warn' : flags.managed ? 'ok' : ''),
        node('span', {title:[metrics.kernel_release, [agent.os,agent.arch].filter(Boolean).join('/')].filter(Boolean).join(' · ')}, metrics.kernel_release || '—'),
        actions(writable && button(flags.bbr ? '切换 CUBIC' : '启用 BBR',event=>void ctx.mutate(event.currentTarget,()=>action(agent.id,flags.bbr ? 'disable-bbr' : 'enable-bbr')),{
          className:'a-tcp-toggle', disabled:!editable(agent) || !hasTCPParameter(metrics.parameters,'net.core.default_qdisc') || !hasTCPParameter(metrics.parameters,'net.ipv4.tcp_congestion_control')}),
          writable && button('参数调优',()=>editor(agent.id),{disabled:!editable(agent) || !rulesReady,'data-tcp-edit':agent.id}), menu)
      ];
      row.refreshKey = agent.id;
      if (expanded === agent.id) row.detail = quickView(agent, persistence);
      return row;
    });
    resultTable.updateRows(rows);
  }
  const agentRead = readRegion(ctx, '节点状态', signal => ctx.api('/agents?view=tcp', {signal}), value => {
    agents = value; agentsReady = true; normalizeSelection(); draw(); syncDialogs();
  }, {view:resultTable, clear() { agents = []; agentsReady = true; drafts.clear(); draw(); syncDialogs(); }});
  const rulesRead = readRegion(ctx, 'TCP 参数选项', signal => ctx.api('/system-tcp/parameters', { signal }), value => { rules = value; rulesReady = true; draw(); }, {clear() { rulesReady = false; draw(); }});
  const taskRead = readRegion(ctx, 'TCP 任务状态', signal => ctx.can('tasks.read') ? ctx.api('/system-tcp/tasks', { signal }) : [], value => { tasks = value; tasksReady = true; setTasks(tasks); draw(); syncDialogs(); }, {clear() { tasksReady = false; latest.clear(); draw(); syncDialogs(); }});
  const orderRead = readRegion(ctx, '节点排序', signal => ctx.api('/preferences/node-order', { signal }), value => { order = value; draw(); }, {blocking:false});
  function refreshView(options) {
    if (actionRefresh) return actionRefresh.catch(() => {});
    viewRefresh ||= Promise.all([agentRead.load(options), taskRead.load(options), !rulesReady && rulesRead.load(options), orderRead.load(options)])
      .finally(() => { viewRefresh = null; });
    return viewRefresh;
  }
  results.className = 'a-tcp-list';
  const toolbar = node('div', {className:'a-summary-toolbar'}, stats.element, filters);
  if (batch) ctx.pageActions(batch);
  ctx.onRefresh(refreshView);
  poll(ctx, () => refreshView({background:true}), 5000);
  void refreshView();
  return stack(toolbar, agentRead.element, taskRead.element, rulesRead.element, orderRead.element, pageSize.status, node('div',{className:'a-tcp-table'},results,pages));
}

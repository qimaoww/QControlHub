import { requestID } from './request-id.js';
import { readBatch } from './batch-receipts.js';
import { segmentedField } from './preset-picker.js';
import { batchProgress } from './batch-progress.js';
import { duplicateNodeNames, nodeName } from './node-region.js';
import { patch } from './live-dom.js';
import { systemBBRState } from '../modules/system-bbr-model.js';
import { prepareTCPPreset, systemTCPPresets } from '../modules/system-bbr-presets.js';
import { actions, statusBadge, button, field, muted, node, stack, table } from './ui.js';

export function tcpBatch(ctx, {agents, rules, editable, reason, observe, reload, redraw, submit, detail}) {
  const presetField = field('调优预设','preset',systemTCPPresets[0].id,{options:systemTCPPresets.map(p=>[p.id,p.name])});
  segmentedField(presetField,'调优预设');
  const picker = presetField.querySelector('select');
  const preset = () => systemTCPPresets.find(item => item.id === picker.value);
  const project = agent => prepareTCPPreset(picker.value,rules(),agent.metrics?.bbr?.parameters || {});
  const summary = node('dl',{className:'a-tcp-preset-summary'});
  const choices = node('div',{className:'a-tcp-targets'}), results = stack(), outcomes = new Map();
  const selectAll = button('全选可用', () => {
    choices.querySelectorAll('input:not(:disabled)').forEach(input => { input.checked = true; });
    selectionCount();
  });
  let pending = false, checking = false, nextCheck = 0;
  const unresolved = new Map();
  const active = () => ctx.current() && box.open;
  async function reconcile() {
    if (checking || !active() || !ctx.can('tasks.read') || Date.now() < nextCheck) return;
    checking = true;
    let changed = false;
    try {
      for (const [id, deadline] of unresolved) {
        if (!active() || !ctx.can('tasks.read')) break;
        if (Date.now() >= deadline) { unresolved.delete(id); continue; }
        const items = await readBatch(ctx, id);
        if (!active() || !ctx.can('tasks.read')) return;
        for (const item of items) {
          const outcome = outcomes.get(item.agent_id);
          if (outcome?.batchID !== id || !item.task_id || item.status === 'unknown' || item.action !== 'configure-tcp' || item.instance_id !== '') continue;
          if (outcome.task && outcome.task.id !== item.task_id) continue;
          changed ||= Boolean(outcome.uncertain);
          outcomes.set(item.agent_id, {batchID:id,task:{id:item.task_id, agent_id:item.agent_id, status:item.status}});
        }
        if (![...outcomes.values()].some(item => item.batchID === id &&
            (item.uncertain || ['pending','running'].includes(item.task?.status)))) unresolved.delete(id);
      }
    } catch (error) {
      if ([401,403].includes(error.status)) unresolved.clear();
      if (error.retryAt) nextCheck = error.retryAt;
    } finally {
      checking = false;
      if (active() && changed && !pending) draw();
    }
  }
  const run = async ids => {
    const targets = agents().filter(agent => ids.has(agent.id) && editable(agent)).map(agent => {
      const settings = project(agent);
      const baseline = Object.fromEntries(Object.keys(settings).map(key=>[key,agent.metrics.bbr.parameters[key]]));
      return {agent,settings,baseline};
    });
    if (targets.length !== ids.size) throw new Error('目标节点状态已变化，请重新选择。');
    const facts = table(['Sysctl 参数','目标值'],Object.entries(preset().settings),{paginate:0,label:'即将应用的调优参数'});
    if (!await ctx.confirm(stack(actions(targets.map(({agent})=>nodeName(ctx,agent))),facts),'确认批量下发', {size:'lg'}) || !active()) return;
    pending = true;
    try {
      if (!await reload() || !active()) return;
      const batchID = requestID();
      const completed = await dispatch(box, targets, async ({agent, settings, baseline}) => {
        try {
          const task = await submit(agent.id,settings,baseline,batchID);
          if (active()) outcomes.set(agent.id, task ? {task, batchID} : {uncertain:true, batchID});
        } catch (error) {
          if (active()) outcomes.set(agent.id,{error:error.message, uncertain:error.uncertain, preset:picker.value, batchID});
        }
      }, active, target => target.agent.id);
      if (!active()) return;
      if (completed < targets.length || targets.some(({agent}) => outcomes.get(agent.id)?.uncertain)) {
        unresolved.set(batchID, Date.now() + 30000);
        await reconcile();
      }
      if (!active()) return;
      const receipts = targets.slice(0,completed).map(({agent}) => outcomes.get(agent.id));
      const submitted = receipts.filter(item => item?.task).length;
      const uncertain = receipts.filter(item => item?.uncertain).length;
      const failed = completed - submitted - uncertain;
      const unsent = targets.length - completed;
      const summary = [`已提交 ${submitted}`, failed && `提交失败 ${failed}`, uncertain && `待核实 ${uncertain}`, unsent && `未提交 ${unsent}`];
      ctx.announce(summary.filter(Boolean).join('，'),failed ? 'error' : uncertain || unsent ? 'warn' : 'ok');
      if (submitted !== completed) await reload();
    } finally {
      pending = false;
      if (active()) { redraw(); draw(); }
    }
  };
  function selectionCount() {
    const count = choices.querySelectorAll('input:checked:not(:disabled)').length;
    box.setHeading(count ? '批量 TCP 调优 · 已选 '+count+' 台' : '批量 TCP 调优');
    const control = form.querySelector('button[type=submit]');
    control.textContent = count ? '批量下发 ('+count+')' : '批量下发';
    control.disabled = !count || pending;
    selectAll.disabled = pending || !choices.querySelector('input:enabled:not(:checked)');
  }
  function draw() {
    if (!ctx.current() || !box.open) return false;
    const visible = agents();
    const duplicates = duplicateNodeNames(visible);
    const allowed = new Set(visible.map(agent => agent.id));
    for (const id of outcomes.keys()) if (!allowed.has(id)) outcomes.delete(id);
    const rows = visible.map(agent => {
      const metrics = agent.metrics?.bbr || {};
      let unavailable = reason(agent);
      if (!unavailable && !editable(agent)) unavailable = metrics.persistence === 'error' ? '持久配置冲突' : systemBBRState(agent).text;
      if (!unavailable) { try { project(agent); } catch (error) { unavailable = error.message; } }
      const outcome = outcomes.get(agent.id);
      const label = field([nodeName(ctx,agent), duplicates.has(agent.name) && muted(agent.id), muted([metrics.congestion_control,metrics.default_qdisc].filter(Boolean).join(' · ') || '—'),
        unavailable && muted(unavailable)], 'target', false, {type:'checkbox',value:agent.id,disabled:pending || Boolean(unavailable || outcome)});
      label.dataset.refreshKey = agent.id;
      return label;
    });
    patch(choices,node('div',{className:'a-tcp-targets'},rows.length ? rows : muted('暂无可管理节点')));
    for (const input of choices.querySelectorAll('input:disabled')) if (!pending) input.checked = false;
    const receipts = visible.filter(agent=>outcomes.has(agent.id)).map(agent=>{
      const {task,error,uncertain,preset:original} = outcomes.get(agent.id);
      const retry = error && !uncertain && button('重试此项', event => void ctx.mutate(event.currentTarget, async () => {
        if (pending || !active()) return;
        picker.value = original;
        picker.dispatchEvent(new Event('change',{bubbles:true}));
        await run(new Set([agent.id]));
      }), {disabled:pending || !editable(agent), 'data-tcp-retry':agent.id});
      const status = uncertain ? statusBadge('待核实','warn') : error ? statusBadge('提交失败','bad') : statusBadge('已提交','ok');
      return [nodeName(ctx,agent),status,error || uncertain ? stack(error && muted(error),retry) :
        (ctx.can('tasks.read') ? button('查看回执',()=>detail(task,agent)) : '无任务查看权限')];
    });
    patch(results,stack(receipts.length > 0 && table(['节点','状态','回执 / 原因'],receipts,{label:'批量 TCP 下发结果',paginate:0})));
    selectionCount();
    return true;
  }
  function showPreset() {
    summary.replaceChildren(...Object.entries(preset().settings).map(([key,value])=>node('div',{},node('dt',{},key),node('dd',{},value))));
    draw();
  }
  const form = ctx.form([presetField,summary,actions(node('strong',{},'目标节点'),selectAll),choices,results],'批量下发',async () => {
    const ids = new Set([...choices.querySelectorAll('input:checked')].filter(input=>!input.disabled).map(input=>input.value));
    if (!ids.size) throw new Error('请选择目标节点。');
    await run(ids);
  });
  const dispatch = batchProgress(form,'批量 TCP 调优');
  choices.addEventListener('change',selectionCount);
  form.querySelector('button[type=submit]').addEventListener('mutationend',draw);
  picker.addEventListener('change',showPreset);
  const box = ctx.dialog('批量 TCP 调优',form,{size:'lg',surface:'a-batch-sheet a-tcp-batch'});
  showPreset();
  observe(() => {
    if (!draw()) return false;
    if (!pending) void reconcile();
    return true;
  });
}

import { segmentedField } from './preset-picker.js';
import { nodeName } from './node-region.js';
import { patch } from './live-dom.js';
import { systemBBRState } from '../modules/system-bbr-model.js';
import { prepareTCPPreset, systemTCPPresets } from '../modules/system-bbr-presets.js';
import { actions, badge, button, field, muted, node, stack, table } from './ui.js';

export function tcpBatch(ctx, {agents, rules, editable, reason, observe, submit, detail}) {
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
  let pending = false;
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
    const names = new Set(), duplicates = new Set();
    for (const agent of visible) { if (names.has(agent.name)) duplicates.add(agent.name); names.add(agent.name); }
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
      const {task,error} = outcomes.get(agent.id);
      return [nodeName(ctx,agent),badge(error ? '待核实' : '已提交',error ? 'warn' : 'ok'),error ||
        (ctx.can('tasks.read') ? button('查看回执',()=>detail(task,agent)) : '无任务查看权限')];
    });
    patch(results,stack(receipts.length && table(['节点','状态','回执 / 原因'],receipts,{label:'批量 TCP 下发结果',paginate:0})));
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
    const targets = agents().filter(agent => ids.has(agent.id) && editable(agent)).map(agent => {
      const settings = project(agent);
      const baseline = Object.fromEntries(Object.keys(settings).map(key=>[key,agent.metrics.bbr.parameters[key]]));
      return {agent,settings,baseline};
    });
    if (targets.length !== ids.size) throw new Error('目标节点状态已变化，请重新选择。');
    const facts = table(['Sysctl 参数','目标值'],Object.entries(preset().settings),{paginate:0,label:'即将应用的调优参数'});
    if (!await ctx.confirm(stack(actions(targets.map(({agent})=>nodeName(ctx,agent))),facts),'确认批量下发')) return;
    pending = true;
    try {
      for (const {agent,settings,baseline} of targets) {
        if (!ctx.current() || !box.open) break;
        try {
          const task = await submit(agent.id,settings,baseline);
          if (task) outcomes.set(agent.id,{task});
        } catch (error) {
          outcomes.set(agent.id,{error:error.message});
        }
        draw();
      }
    } finally { pending = false; draw(); }
  });
  choices.addEventListener('change',selectionCount);
  form.querySelector('button[type=submit]').addEventListener('mutationend',draw);
  picker.addEventListener('change',showPreset);
  const box = ctx.dialog('批量 TCP 调优',form,{wide:true,surface:'a-batch-sheet a-tcp-batch'});
  showPreset(); observe(draw);
}

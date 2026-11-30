import { segmentedField } from './preset-picker.js';
import { nodeName } from './node-region.js';
import { prepareTCPPreset, systemTCPPresets } from '../modules/system-bbr-presets.js';
import { actions, badge, button, field, muted, node, section, stack, table } from './ui.js';

export function tcpBatch(ctx, {agents, rules, editable, submit, detail}) {
  const presetField = field('调优预设','preset',systemTCPPresets[0].id,{options:systemTCPPresets.map(p=>[p.id,p.name])});
  segmentedField(presetField,'调优预设');
  const picker = presetField.querySelector('select');
  const choices = stack(), results = stack(), processed = new Set();
  choices.classList.add('a-batch-node-list');
  const rows = [];
  let pending = false;
  const available = () => agents().filter(editable);
  const project = agent => prepareTCPPreset(picker.value,rules(),agent.metrics?.bbr?.parameters || {});
  function selectionCount() {
    const count = choices.querySelectorAll('input:checked:not(:disabled)').length;
    box.setHeading(count ? '批量 TCP 调优 · 已选 '+count+' 台' : '批量 TCP 调优');
    const submitButton = form.querySelector('button[type=submit]');
    submitButton.textContent = count ? '批量下发 ('+count+')' : '批量下发';
    submitButton.disabled = !count || pending;
  }
  function draw() {
    const selected = new Set([...choices.querySelectorAll('input:checked')].map(input => input.value));
    const list = available().map(agent => {
      let reason = '';
      try { project(agent); } catch (error) { reason = error.message; }
      return field([nodeName(ctx,agent), reason && muted(reason)], 'target', selected.has(agent.id), {
        type:'checkbox', value:agent.id, disabled:Boolean(reason) || processed.has(agent.id)});
    });
    choices.replaceChildren(...(list.length ? list : [muted('没有可下发的在线节点')]));
    selectionCount();
  }
  const form = ctx.form([presetField,choices,results],'批量下发',async () => {
    if (pending) return;
    const ids = new Set([...choices.querySelectorAll('input:checked')].filter(input => !input.disabled).map(input => input.value));
    if (!ids.size) throw new Error('请选择目标节点。');
    const targets = available().filter(agent => ids.has(agent.id)).map(agent => {
      const settings = project(agent);
      const baseline = Object.fromEntries(Object.keys(settings).map(key => [key,agent.metrics.bbr.parameters[key]]));
      return {agent,settings,baseline};
    });
    if (targets.length !== ids.size) throw new Error('目标节点状态发生变化，请重新选择。');
    const preset = systemTCPPresets.find(item => item.id === picker.value);
    const facts = table(['参数','目标值'],Object.entries(preset.settings),{paginate:0,label:'即将应用的调优参数'});
    const consent = await ctx.confirm(stack(actions(targets.map(({agent})=>nodeName(ctx,agent))),facts),'确认批量下发');
    if (!consent || !ctx.current() || !box.open) return;
    pending = true;
    try {
      for (const {agent,settings,baseline} of targets) {
        if (!ctx.current() || !box.open) break;
        processed.add(agent.id);
        try {
          const task = await submit(agent.id,settings,baseline);
          if (!ctx.current() || !box.open) break;
          rows.push([nodeName(ctx,agent),badge('已提交'),ctx.can('tasks.read') && task?.id ? button('查看回执',()=>detail(task,agent)) : '—']);
        } catch (error) {
          if (!ctx.current() || !box.open) break;
          rows.push([nodeName(ctx,agent),badge('待核实','warn'),error.message]);
        }
        results.replaceChildren(section('下发结果',table(['节点','状态','回执'],rows,{label:'批量 TCP 下发结果'})));
      }
    } finally { pending = false; if (ctx.current() && box.open) draw(); }
  });
  choices.addEventListener('change',selectionCount);
  picker.addEventListener('change',draw);
  const box = ctx.dialog('批量 TCP 调优',form,{wide:true,surface:'a-batch-sheet'});
  draw();
}

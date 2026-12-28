import { actions, button, muted, node, pathID, stack, statusBadge } from './ui.js';
import { nodeName } from './node-region.js';
import { patch } from './live-dom.js';

const states = {pending:'等待中', running:'部署中', succeeded:'已生效', failed:'部署失败', canceled:'未部署'};

// The displayed task is immutable. Its chain's *current* steps can change
// independently when another session resumes the same operation.
export function forwardTaskReceipt(ctx, signal, active) {
  const panel = stack();
  panel.hidden = true;
  const retry = button('继续部署', () => void resume(), {tone:'primary', hidden:true});
  let current, revision = 0, confirming = false;
  const path = id => `/port-forward-chains/${pathID(id)}`;
  function clear() {
    revision++;
    current = undefined;
    panel.hidden = retry.hidden = true;
    delete panel.dataset.forwardReceipt;
    panel.replaceChildren();
  }
  function rows(steps) {
    const agents = ctx.can('agents.read') ? ctx.state.data.taskAgents || [] : [];
    const names = new Map(agents.map(agent => [agent.id,agent]));
    return node('dl', {className:'a-confirm-facts'}, steps.map(step => {
      const agent = names.get(step.agent_id) || {id:step.agent_id, name:step.agent_id, region_code:''};
      const tone = step.status === 'failed' ? 'bad' : step.status === 'succeeded' ? 'ok' : '';
      return node('div', {'data-refresh-key':step.task_id},
        node('dt', {}, nodeName(ctx,agent,agents)),
        node('dd', {}, actions(muted([step.engine,step.instance_id && '共享实例',step.tag,step.port].filter(Boolean).join(' · ')),
          statusBadge(states[step.status] || '待核实',tone))));
    }));
  }
  function paint(id, value) {
    if (!active()) return;
    if (value.operation_id !== id || !value.steps?.length) {
      clear();
      throw new Error('转发链回执不一致，请刷新核对。');
    }
    current = value;
    patch(panel, stack(node('strong', {}, '转发链部署进度'), rows(value.steps)));
    panel.dataset.forwardReceipt = '';
    panel.hidden = false;
    retry.hidden = !ctx.can('tasks.execute') || !ctx.can('agent-config.write') ||
      value.steps.some(step => !['succeeded','failed','canceled'].includes(step.status)) ||
      value.steps.every(step => step.status === 'succeeded');
  }
  async function read(task) {
    const id = task.forward_operation_id;
    if (!id || !ctx.can('agent-config.read')) { if (current) clear(); return; }
    if (confirming) return;
    const version = ++revision;
    try {
      const value = await ctx.api(path(id), {signal});
      if (version === revision) paint(id, value);
    } catch (error) {
      if (!active() || version !== revision) return;
      retry.hidden = true;
      if ([401,403,404].includes(error.status)) {
        clear(); // Losing a different hop must not hide this task's own log.
        return;
      }
      throw error;
    }
  }
  async function resume() {
    if (confirming || !current || retry.hidden) return;
    const {operation_id:id, steps} = current;
    const failed = steps.findLast(step => ['failed','canceled'].includes(step.status));
    if (!failed) return;
    confirming = true;
    const version = ++revision;
    try {
      const accepted = await ctx.confirm(stack('继续部署失败节点和未部署的上游节点？',rows(steps)), '继续部署', {size:'md'});
      if (!accepted || !active() || version !== revision) return;
      await ctx.mutate(retry, async () => {
        try {
          const value = await ctx.api(`${path(id)}/retry`, {method:'POST', body:{failed_task_id:failed.task_id}});
          if (version === revision) paint(id,value);
        } catch (error) {
          if (!active() || version !== revision) return;
          retry.hidden = true;
          // Reconcile ambiguous responses by the operation, never by resending.
          const value = await ctx.api(path(id), {signal}).catch(() => null);
          if (version !== revision) return;
          if (value) paint(id,value);
          else clear();
          if (!value || value.steps.some(step => step.task_id === failed.task_id)) throw error;
        }
      });
    } finally { confirming = false; }
  }
  return {panel, retry, clear, read};
}

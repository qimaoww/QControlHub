import { nodeName } from './node-region.js';
import { button, pathID, stack, node, notice } from './ui.js';

export function nodeDeleteControl(ctx, agent, { available = () => ctx.can('agents.manage', agent), onDeleted, refresh }) {
  let busy = false, deleted = false;
  const control = button('删除节点', async () => {
    if (busy || deleted || !ctx.current() || !available()) return;
    busy = true; control.disabled = true;
    try {
      const message = stack(node('dl', {className:'a-confirm-facts'},node('div',{},node('dt',{},'目标节点'),node('dd',{},nodeName(ctx,agent)))),
        notice('删除后将清理节点及关联数据。主机上的 QAgent 会保留。','warn'));
      if (!await ctx.confirm(message, '删除节点', {surface:'a-node-sheet a-confirm-sheet',glyph:'server',tone:'danger',subject:null}) || !ctx.current() || !available()) return;
      await ctx.mutate(null, async () => {
        control.textContent = '正在删除…'; control.setAttribute('aria-busy', 'true');
        await ctx.api(`/agents/${pathID(agent.id)}`, { method: 'DELETE', signal: AbortSignal.any([ctx.signal, AbortSignal.timeout(45000)]) });
        if (!ctx.current()) return;
        deleted = true; control.textContent = '已删除'; control.removeAttribute('aria-busy');
        onDeleted(); ctx.announce('节点已删除');
        try { await refresh(); }
        catch (error) { if (ctx.current() && error.name !== 'AbortError') ctx.announce(`节点已删除，但列表刷新失败：${error.message}`, 'error'); }
      });
    } finally {
      busy = false;
      if (!deleted) { control.textContent = '删除节点'; control.removeAttribute('aria-busy'); }
      control.disabled = deleted || !ctx.current() || !available();
    }
  }, { tone: 'danger' });
  return control;
}

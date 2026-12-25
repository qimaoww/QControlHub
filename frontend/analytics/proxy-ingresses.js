import { nodeName, nodeDialogContext } from './node-region.js';
import { nodeProxyManager } from './node-proxies.js';
import { readRegion } from './loading.js';
import { node, field, stack, actions, button, table, statusBadge, section, muted, list } from './ui.js';

export function proxyIngressLabel(share) {
  const modes = [...new Set(list(share.proxy_ingresses).map(g => g.mode))].filter(mode => ['nginx', 'caddy'].includes(mode));
  const grants = modes.map(mode => mode === 'nginx' ? 'Nginx' : 'Caddy').join(' / ');
  const status = { upgrade_required: '需升级 Agent', pending: '等待节点同步', failed: '节点清理失败', applied: grants ? '授权已同步' : '入口已移除', idle: grants ? '等待部署' : '无入口引用' }[share.proxy_ingress_status];
  return [grants || '未授权', status].filter(Boolean).join(' · ');
}

export function proxyIngressEditor(grants, supported = true) {
  const selected = new Set(list(grants).map(g => g.mode));
  const choices = actions(...[['nginx', 'Nginx'], ['caddy', 'Caddy']].map(([mode, label]) =>
    field(label, 'proxy_mode', selected.has(mode), { type: 'checkbox', value: mode, disabled: !supported })));
  const hint = muted('');
  const element = node('details', { className: 'a-disclosure' }, node('summary', {}, '共享反代'),
    node('div', { className: 'a-disclosure-body' }, stack(choices, hint)));
  const setSupported = available => {
    supported = Boolean(available);
    choices.querySelectorAll('input').forEach(control => { control.disabled = !supported && !selected.has(control.value); });
    hint.textContent = supported ? '收回授权会清理对应入口；重新获授权后需重新部署。证书需另行授权。' : '可收回已有授权；新增共享反代需先升级 Agent。';
  };
  const value = () => [...choices.querySelectorAll('input:checked')].map(input => ({ mode: input.value, scope: 'type' }));
  setSupported(supported);
  return { element, value, setSupported };
}

export function settingsProxyPanel(ctx) {
  function open(agent) {
    const local = nodeDialogContext(ctx, agent);
    const host = stack();
    const box = local.dialog('代理组件', host, { wide: true });
    const manager = nodeProxyManager(local, agent, () => ctx.current() && box.open, () => box.close(), { framed: false });
    host.replaceChildren(manager.element);
    box.addEventListener('close', manager.dispose, { once: true });
  }
  const rows = table(['节点', '状态', '代理组件', '操作'], [], { label: '代理入口', rowKey: row => row.id });
  const read = readRegion(ctx, '代理入口', signal => ctx.api('/agents', { signal }), agents => {
    rows.updateRows(list(agents).filter(agent => agent.can_manage !== false).map(agent => Object.assign([
      nodeName(ctx, agent), statusBadge(agent.status === 'online' ? '在线' : agent.status === 'offline' ? '离线' : '未知', agent.status === 'online' ? 'ok' : agent.status === 'offline' ? 'bad' : ''),
      ['nginx','caddy'].filter(mode => agent.managed_proxies?.[mode]?.managed).join(' / ') || '暂无托管组件',
      actions(button('管理组件', () => open(agent))),
    ], { id: agent.id })));
  }, { view: rows, clear: () => rows.updateRows([]) });
  return { element: section('代理入口', stack(read.element, rows)), load() { if (!read.ready) rows.setLoading(true); return read.load(); } };
}

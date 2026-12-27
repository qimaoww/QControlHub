import { sharedConfigPresentation } from '../modules/shared-instance-model.js';
import { compactDate } from './appearance.js';
import { loadingTable, readRegion } from './loading.js';
import { actions, badge, button, code, copyText, empty, link, list, muted, node, section, statusBadge, table } from './ui.js';

export function sharedVersionLabel({label, version}) {
  if (label !== '正在运行') return version;
  return version === '运行' ? '已部署' : version.replace(/^运行 · /, '');
}

export function sharedInboundTable(ctx, agent, engine, record) {
  if (!record || record.loading) return loadingTable(['入站标签','协议预设','监听端口','配置状态','操作'], engine + ' 授权入站', { emptyText:'尚未配置入站', skeletonRows:3 });
  if (!record.verified && !record.error) return null;
  const collection = record.inbounds;
  if (!collection) return empty(record.error ? '入站不可用' : '尚未配置入站');
  if (!collection.length) return empty('尚未配置入站');
  const config = sharedConfigPresentation(agent, engine);
  const sharedID = agent.shared_allocation.id;
  const rows = collection.map(item => {
    const query = new URLSearchParams({agent:agent.id, engine, instance:sharedID, inbound:item.tag, port:item.port || ''});
    const target = item.tag && Number.isInteger(item.port) && item.port > 0;
    return [item.tag || '—', badge(item.protocol || '自定义'), [item.port || item.port_spec || '无固定端口', item.network].filter(Boolean).join(' / '),
      item.disabled ? statusBadge('已停用') : statusBadge(config.label, config.tone === 'running' ? 'ok' : config.tone === 'pending' ? 'warn' : ''),
      actions(target && sharedID && item.client_export && ctx.can('client-access.read') && link('客户端接入', '#client-access?' + query),
        target && sharedID && item.editable && ctx.can('agent-config.write') && link('编辑', '#live-config?' + query))];
  });
  return table(['入站标签','协议预设','监听端口','配置状态','操作'], rows, {label:engine + ' 授权入站', emptyText:'尚未配置入站'});
}

// Keep only the display projection. Workspace sources and inbound credentials never enter the summary.
export function sharedInboundRows(workspace) {
  const rows = workspace.inbound_rows ?? workspace.inbound_targets;
  return list(rows).map(row => {
    const input = workspace.inbounds?.[row.projection_index];
    const protocol = input && list(workspace.protocols).find(item => item.key === input.protocol);
    return {tag:row.target_tag || row.tag, port:row.port, port_spec:row.port_spec, network:row.network,
      protocol:protocol?.name || row.protocol_label || row.kind, client_export:row.client_export,
      editable:row.preset_editable && !!protocol,
      disabled:workspace.managed_objects?.some(item => item.inbound && item.section === row.section && item.tag === row.tag && item.enabled === false)};
  });
}

export function sharedInstanceLogs(ctx, agentID, getAgent) {
  const output = code('');
  const empty = muted('暂无运行日志');
  let loading = false;
  const copy = button('复制日志', event => void ctx.mutate(event.currentTarget, async () => {
    if (!output.textContent || !ctx.current()) return;
    await copyText(output.textContent, ctx.current);
    if (ctx.current()) ctx.announce('日志已复制');
  }), {glyph:'copy', disabled:true});
  function clear() {
    output.textContent = ''; output.hidden = true; empty.hidden = true; copy.disabled = true;
  }
  const read = readRegion(ctx, '共享实例运行日志', async signal => {
    const agent = getAgent();
    const allocation = agent?.shared_allocation.id;
    const query = new URLSearchParams({agent_id:agentID, instance_id:allocation, limit:'50'});
    const entries = await ctx.api('/core-logs?' + query, {signal});
    if (getAgent()?.shared_allocation.id !== allocation) return;
    return list(entries).filter(row => row.agent_id === agentID && row.instance_id === allocation && getAgent().capabilities?.includes(row.engine))
      .sort((a,b) => Date.parse(b.logged_at) - Date.parse(a.logged_at) || b.id - a.id).slice(0,50);
  }, rows => {
    if (!rows) return;
    const text = rows.map(row => `[${compactDate(row.logged_at)}] ${row.engine} · ${row.message}`).join('\n');
    if (output.textContent !== text) output.textContent = text;
    output.hidden = !rows.length; empty.hidden = !!rows.length; copy.disabled = !rows.length;
  }, {clear});
  clear();
  const element = section('共享实例运行日志 · 最近 50 条', node('div', {className:'a-card-body a-stack'}, read.element, empty, output), copy);
  async function load({background}) {
    if (!ctx.current() || !getAgent()?.shared_allocation.id || loading) return;
    loading = true;
    try { await read.load({background:background || read.ready}); } finally { loading = false; }
  }
  return {element, load, reset() {read.stop(); clear(); loading = false;}};
}

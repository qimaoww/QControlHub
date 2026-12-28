import { beginRead } from './loading.js';
import { nodeAddressSetting, publicAddressRows } from '../modules/agent-address-model.js';
import { summaryStrip } from './summary-strip.js';
import { nodeName } from './node-region.js';
import { proxyIngressLabel } from "./proxy-ingresses.js";
import { agentShareStatus, sharedPortsLabel } from '../modules/user-model.js';
import { node, button, actions, stack, section, table, badge, muted, field, filterbar, pathID, list } from './ui.js';
import { bytes } from "./traffic-format.js";
import { patch } from './live-dom.js';

export function quotaInvitations(ctx, onAccess = () => {}) {
  const data = ctx.state.data;
  const model = data.quotaInvitations ||= { serial: 0, access: null, pending: false, openID: null, listeners: new Set() };
  const current = () => ctx.current() && ctx.state.data === data;
  model.access = null;
  const stats = summaryStrip([['used', '已用 / 总额度'], ['nodes', '授权节点'], ['instances', '共享实例']]);
  const search = field('搜索本人共享', 'quota-search', '', { type:'search', placeholder:'节点名称、ID 或所有者', maxlength:200 });
  const query = search.querySelector('input');
  const view = table(['授权节点', '权限与端口范围', '接入地址', '已用 / 总额度', '状态', '操作'], [], {
    label: '本人共享分配', keepHeader:true, emptyText: '暂无共享记录', rowKey: row => row.id,
  });
  view.setLoading(true);
  const accessible = new Map();
  const shareNode = share => nodeName(ctx,accessible.get(share.agent_id)||{id:share.agent_id,name:share.agent_name||share.agent_id,region_code:share.region_code||''});
  function addresses(share) {
    const agent = accessible.get(share.agent_id);
    if (!agent) return muted('—');
    const rows = publicAddressRows(agent.metrics || {}, agent.labels, agent.features).filter(row => row.value)
      .map(row => node('div', { className: 'a-panel-ip' }, muted(row.label), node('bdi', { dir: 'ltr' }, row.value)));
    const manual = nodeAddressSetting(agent.labels).address;
    if (manual && !rows.some(row => row.querySelector('bdi').textContent === manual))
      rows.unshift(node('bdi', { dir: 'ltr' }, manual));
    return rows.length ? stack(rows) : muted('—');
  }
  let agentSequence = 0;
  async function readAgents() {
    if (!ctx.can('agents.read')) return;
    const sequence = ++agentSequence;
    try {
      const agents = list(await ctx.api('/agents', { signal: ctx.signal }));
      if (!current() || sequence !== agentSequence) return;
      accessible.clear(); agents.forEach(agent => accessible.set(agent.id, agent)); drawCards(); drawDetails();
    } catch (error) {
      if (current() && sequence === agentSequence && [401,403,404].includes(error.status)) {
        accessible.clear(); drawCards(); drawDetails();
      }
    }
  }
  let box = null, loading = false, drawDetails = () => {};
  let readFailed = false;
  const own = () => list(model.access?.shares);
  const actionable = share => share?.enabled && ['pending', 'accepted'].includes(share.status);
  function close() {
    if (model.pending) return;
    model.openID = null; box?.close(); box = null;
  }
  function open(share) {
    if (!current() || !actionable(share) || model.pending || loading) return;
    model.openID = share.id;
    function draw() {
      if (!current() || !box?.isConnected) return;
      const latest = own().find(item => item.id === share.id);
      if (!actionable(latest)) { model.openID = null; box.close(); box = null; return; }
      share = latest;
      patch(detail, contents());
      box.prepareActions(detail);
    }
    function contents() {
      const facts = [
        ['邀请人', share.owner_username || '管理员'], ['授权节点', shareNode(share)], ['状态', badge(agentShareStatus(share), share.status === 'pending' ? 'warn' : 'ok')],
        ['可用内核', list(share.engines).join(' / ') || '未分配'], ['授权端口', sharedPortsLabel(share.ports)], ['托管入口', proxyIngressLabel(share)],
        ['接入地址', addresses(share)], ['已用 / 总额度', bytes(share.used_bytes) + ' / ' + (share.limit_bytes ? bytes(share.limit_bytes) : '不限量')],
        ['HTTP-01 允许域名', list(share.http_domains).join(' · ') || '未授权'],
      ];
      const terms = node('dl', { className:'a-confirm-facts' }, facts.map(([label, value]) =>
        node('div', {}, node('dt', {}, label), node('dd', {}, value))));
      const reload = button('重新读取', () => void read(draw), { disabled: model.pending || loading });
      const accept = share.status === 'pending' && button('接受邀请', () => void respond('accept', share, draw), { tone: 'primary', disabled: model.pending || loading || !list(share.engines).length });
      const reject = button(share.status === 'pending' ? '拒绝邀请' : '退出共享', () => void respond('reject', share, draw), { tone: 'danger', disabled: model.pending || loading });
      return stack(stack(terms), actions(reload, reject, accept, share.status==='accepted' && ctx.can('agents.read') && node('a',{className:'a-button primary',href:'#node-settings?instance='+pathID(share.agent_id)},'打开本人实例')));
    }
    const detail = contents();
    box = ctx.dialog(share.status === 'pending' ? '共享邀请' : '共享详情', detail, { subject: shareNode(share), subjectName: share.agent_name, surface:'a-invite-detail' });
    box.onRequestClose = close;
    drawDetails = draw;
  }
  function drawCards() {
    if (!current()) return;
    const shares = own();
    onAccess(model.access ? shares.length : null);
    const active = shares.filter(share => share.enabled && share.status === 'accepted');
    const used = active.reduce((sum, share) => sum + (share.used_bytes || 0), 0);
    const limits = active.reduce((sum, share) => sum + (share.limit_bytes || 0), 0);
    stats.update(model.access ? { used: `${bytes(used)} / ${active.some(share => !share.limit_bytes) ? '不限量' : bytes(limits)}`,
      nodes: new Set(active.map(share => share.agent_id)).size, instances: active.length } : {});
    if (!model.access) {
      if (loading) view.setLoading(true);
      else if (readFailed) { view.updateRows([]); view.setReadError(); }
      return;
    }
    const term = query.value.trim().toLowerCase();
    const visible = shares.filter(share => [accessible.get(share.agent_id)?.name, share.agent_name, share.agent_id, share.owner_username]
      .some(value => String(value || '').toLowerCase().includes(term)));
    view.updateRows(visible.map(share => Object.assign([
      stack(shareNode(share), muted(`所有者 · ${share.owner_username || '管理员'}`)),
      stack(list(share.engines).join(' / ') || '未分配内核', muted(`端口 · ${sharedPortsLabel(share.ports)}`)),
      addresses(share), `${bytes(share.used_bytes)} / ${share.limit_bytes ? bytes(share.limit_bytes) : '不限量'}`,
      badge(agentShareStatus(share), share.enabled && share.status === 'accepted' ? 'ok' : share.enabled && share.status === 'pending' ? 'warn' : ''),
      actionable(share) ? button(share.status === 'pending' ? '查看邀请' : '共享详情', () => open(share), { disabled: model.pending || loading }) : '—',
    ], { id: share.id })));
  }
  const update = () => { drawCards(); drawDetails(); };
  model.listeners.add(update);
  ctx.signal.addEventListener('abort', () => model.listeners.delete(update), { once: true });
  const notify = () => model.listeners.forEach(listener => listener());
  async function read(redraw) {
    if (!current() || model.pending || loading) return;
    const finish = beginRead(ctx, '共享与额度', view);
    loading = true; const serial = ++model.serial;
    drawCards(); redraw?.();
    try {
      const received = await ctx.api('/agent-access');
      if (!current() || serial !== model.serial || model.pending) return;
      model.access = received; readFailed = false;
    } catch (error) {
      if (current() && [403, 404].includes(error.status)) { model.access = null; model.openID = null; box?.close(); }
      if (current() && error.name !== 'AbortError') {
        readFailed = true;
        ctx.announce(error.message, 'error');
      }
    }
    finally {
      finish();
      loading = false;
      if (current()) { drawCards(); redraw?.(); }
    }
  }
  async function respond(decision, share, redraw) {
    if (!current() || model.pending || loading || !actionable(share) || decision === 'accept' && !list(share.engines).length) return;
    model.pending = true; ++model.serial;
    drawCards(); redraw();
    try {
      if (decision === 'reject' && share.status === 'accepted' && !await ctx.confirm('确定退出此共享？', '退出共享', { tone: 'danger', facts: [['授权节点', shareNode(share)], ['所有者', share.owner_username || '管理员']] }) || !current()) return;
      await ctx.mutate(null, async () => {
        try {
          const received = await ctx.api(`/agent-access/${pathID(share.id)}/response`, { method: 'POST', body: { decision, revision: share.invitation_revision } });
          if (ctx.state.data !== data) return;
          model.access = received; readFailed = false; model.openID = null;
          if (current()) { box?.close(); box = null; ctx.announce('共享状态已更新'); }
        } catch (error) { if (current() && error.name !== 'AbortError') ctx.announce(error.message, 'error'); }
      });
    } catch (error) { if (current() && error.name !== 'AbortError') ctx.announce(error.message, 'error'); }
    finally {
      model.pending = false;
      notify();
    }
  }
  void readAgents();
  void read().then(() => {
    if (!current()) return;
    const requested = new URLSearchParams(location.hash.split('?')[1]).get('share');
    const previous = own().find(share => share.id === (model.openID || requested));
    if (previous && !model.pending) open(previous);
  });
  query.addEventListener('input', drawCards);
  const result = stack(filterbar(search, null, {summary:stats.element}), section('我使用的共享与额度', view));
  result.refresh = () => Promise.all([readAgents(), read(drawDetails)]);
  return result;
}

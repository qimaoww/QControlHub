import { nodeName } from './node-region.js';
import { proxyIngressLabel } from "./proxy-ingresses.js";
import { agentShareStatus, sharedPortsLabel } from '../modules/user-model.js';
import { node, button, actions, stack, grid, section, badge, muted, notice, pathID, list } from './ui.js';
import { bytes } from './operations.js';
import { patch } from './live-dom.js';

export function quotaInvitations(ctx) {
  const data = ctx.state.data;
  const model = data.quotaInvitations ||= { serial: 0, access: null, pending: false, openID: null, listeners: new Set() };
  const current = () => ctx.current() && ctx.state.data === data;
  model.access = null;
  const view = stack();
  const accessible = new Map();
  const shareNode = share => nodeName(ctx,accessible.get(share.agent_id)||{id:share.agent_id,name:share.agent_name||share.agent_id,region_code:share.region_code||''});
  if(ctx.can('agents.read'))void ctx.api('/agents').then(agents=>{
    if(!current())return;
    list(agents).forEach(a=>accessible.set(a.id,a));drawCards();drawDetails();
  }).catch(()=>{});
  let box = null, loading = false, drawDetails = () => {};
  const feedback = notice('');
  const own = () => list(model.access?.shares);
  const actionable = share => share?.enabled && ['pending', 'accepted'].includes(share.status);
  function close() {
    if (model.pending) return;
    model.openID = null; box?.close(); box = null;
  }
  function open(share) {
    if (!current() || !actionable(share) || model.pending || loading) return;
    model.openID = share.id;
    const detail = stack();
    box = ctx.dialog(share.status === 'pending' ? '共享邀请' : '共享详情', detail);
    box.onRequestClose = close;
    function draw() {
      if (!current() || !box?.isConnected) return;
      const latest = own().find(item => item.id === share.id);
      if (!actionable(latest)) { model.openID = null; box.close(); box = null; return; }
      share = latest;
      const facts = [
        ['所有者', share.owner_username || '管理员'], ['状态', badge(agentShareStatus(share))],
        ['可用内核', list(share.engines).join(' / ') || '未分配'], ['授权端口', sharedPortsLabel(share.ports)], ['托管入口', proxyIngressLabel(share)],
        ['总额度', share.limit_bytes ? bytes(share.limit_bytes) : '不限量'], ['已用流量', bytes(share.used_bytes)],
      ];
      const terms = stack(shareNode(share),node('dl', { className: 'a-traffic-facts' }, facts.map(([label, value]) =>
        node('div', {}, node('dt', {}, label), node('dd', {}, value)))),
      node('div', { className: 'a-field' }, node('span', { className: 'a-field-label' }, 'HTTP-01 允许域名'),
        node('span', {}, list(share.http_domains).join(' · ') || '未授权')));
      const reload = button('重新读取', () => void read(draw), { disabled: model.pending || loading });
      const accept = share.status === 'pending' && button('接受邀请', () => void respond('accept', share, draw), { tone: 'primary', disabled: model.pending || loading || !list(share.engines).length });
      const reject = button(share.status === 'pending' ? '拒绝邀请' : '退出共享', () => void respond('reject', share, draw), { tone: 'danger', disabled: model.pending || loading });
      patch(detail, stack(terms, notice(feedback.textContent), actions(reload, accept, share.status==='accepted' && ctx.can('agents.read') && node('a',{className:'a-button primary',href:'#node-settings?instance='+pathID(share.agent_id)},'打开本人实例'),reject)));
    }
    drawDetails = draw;
    draw();
  }
  function drawCards() {
    if (!current()) return;
    if (!own().length) {
      patch(view, stack(model.access ? stack(node('strong', {}, '暂无共享记录'),
        muted('收到共享邀请后，可在此查看节点与可用额度。')) : loading && muted('正在读取共享记录…')));
      return;
    }
    patch(view, stack(grid(own().map(share => {
      const card = section(shareNode(share),
      node('div', { className: 'a-card-body a-stack' },
        node('dl', { className: 'a-traffic-facts' }, [
          ['已用 / 总额度', node('strong', {}, `${bytes(share.used_bytes)} / ${share.limit_bytes ? bytes(share.limit_bytes) : '不限量'}`)],
          ['可用内核', list(share.engines).join(' / ') || '未分配'],
          ['授权端口', sharedPortsLabel(share.ports)],
        ].map(([label, value]) => node('div', {}, node('dt', {}, label), node('dd', {}, value)))),
        node('div', { className: 'a-field' }, node('span', { className: 'a-field-label' }, '托管入口'),
          node('span', {}, proxyIngressLabel(share)))),
      badge(agentShareStatus(share)), `所有者 · ${share.owner_username || '管理员'}`);
      if (actionable(share)) card.append(node('footer', { className: 'a-probe-footer' },
        actions(button(share.status === 'pending' ? '查看邀请' : '共享详情', () => open(share), { disabled: model.pending || loading }))));
      card.dataset.refreshKey = share.id;
      return card;
    }))));
  }
  const update = () => { drawCards(); drawDetails(); };
  model.listeners.add(update);
  ctx.signal.addEventListener('abort', () => model.listeners.delete(update), { once: true });
  const notify = () => model.listeners.forEach(listener => listener());
  async function read(redraw) {
    if (!current() || model.pending || loading) return;
    loading = true; const serial = ++model.serial;
    drawCards(); redraw?.();
    try {
      const received = await ctx.api('/agent-access');
      if (!current() || serial !== model.serial || model.pending) return;
      model.access = received; feedback.textContent = '';
    } catch (error) {
      if (current() && [403, 404].includes(error.status)) { model.access = null; model.openID = null; box?.close(); }
      if (current() && error.name !== 'AbortError') feedback.textContent = error.message;
    }
    finally {
      loading = false;
      if (current()) { drawCards(); redraw?.(); }
    }
  }
  async function respond(decision, share, redraw) {
    if (!current() || model.pending || loading || !actionable(share) || decision === 'accept' && !list(share.engines).length) return;
    model.pending = true; ++model.serial;
    drawCards(); redraw();
    try {
      if (decision === 'reject' && share.status === 'accepted' && !await ctx.confirm('确定退出此共享？', '退出共享') || !current()) return;
      await ctx.mutate(null, async () => {
        try {
          const received = await ctx.api(`/agent-access/${pathID(share.id)}/response`, { method: 'POST', body: { decision, revision: share.invitation_revision } });
          if (ctx.state.data !== data) return;
          model.access = received; feedback.textContent = ''; model.openID = null;
          if (current()) { box?.close(); box = null; ctx.announce('共享状态已更新'); }
        } catch (error) { if (current() && error.name !== 'AbortError') feedback.textContent = error.message; }
      });
    } catch (error) { if (current() && error.name !== 'AbortError') feedback.textContent = error.message; }
    finally {
      model.pending = false;
      notify();
    }
  }
  void read().then(() => {
    if (!current()) return;
    const requested = new URLSearchParams(location.hash.split('?')[1]).get('share');
    const previous = own().find(share => share.id === (model.openID || requested));
    if (previous && !model.pending) open(previous);
  });
  const result = section('我使用的共享与额度', node('div', { className: 'a-card-body a-stack' }, view, feedback));
  result.refresh = () => read(drawDetails);
  return result;
}

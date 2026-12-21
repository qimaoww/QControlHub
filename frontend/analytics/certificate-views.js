import { beginRead, skeletonBlock } from './loading.js';
import { actions, button, field, list, muted, node, pathID, stack, table } from './ui.js';
import { formatDate as date } from "./appearance.js";

// Orders and grants are scoped to a certificate by the server. Read only the
// selected certificate and discard late responses after a tab or target change.
export function certificateViews(ctx, { nameFor, certStatus, detail }) {
  const selection = field('证书', 'scope_certificate', '', {options: []});
  const input = selection.querySelector('select');
  const output = stack();
  const view = stack(selection, output);
  let tab = 'list', items = [], request;
  function select(id, visible, refresh = false) {
    const previous = tab;
    tab = id;
    if (!['orders','bindings'].includes(id)) {
      if (previous !== id) request?.abort();
      if (id === 'accounts' && (previous !== id || refresh)) void read();
      return;
    }
    const selected = input.value;
    const options = visible.filter(item => id === 'bindings' || item.source === 'acme');
    const signature = JSON.stringify(options.map(item => [item.id, item.name]));
    items = options;
    if (input.dataset.signature !== signature) {
      input.replaceChildren(input.querySelector('button'), ...items.map(item => node('option', {value:item.id}, item.name)));
      if (items.some(item => item.id === selected)) input.value = selected;
      input.dataset.signature = signature;
    }
    if (previous !== id || refresh || input.value !== selected) void read();
  }
  const accountCards = stack();
  async function read() {
    request?.abort();
    const controller = new AbortController();
    request = controller;
    const signal = AbortSignal.any([ctx.signal, controller.signal]);
    const accountTab = tab === 'accounts';
    const host = accountTab ? accountCards : output;
    const cert = items.find(item => item.id === input.value);
    if (!accountTab && !cert) { host.replaceChildren(muted(tab === 'orders' ? '暂无 ACME 证书' : '暂无可查看的证书')); return; }
    const finish = beginRead(ctx, accountTab ? '证书账号' : '证书详情', host, {signal});
    host.replaceChildren(skeletonBlock());
    try {
      const result = await ctx.api(accountTab ? '/certificate-accounts' : '/certificates/' + pathID(cert.id), {signal});
      if (signal.aborted || !ctx.current()) return;
      if (accountTab) {
        const records = list(result);
        host.replaceChildren(table(['名称','类型','签发机构 / 提供商','账号'], records.map(account => [
          node('span', {className:'a-ellipsis', title:account.name}, account.name), account.kind === 'acme' ? 'ACME' : 'DNS',
          account.ca || account.provider || '—', account.email || '—',
        ]), {label:'证书账号与 DNS 凭据', emptyText:'尚未添加证书账号或 DNS 凭据'}));
      } else if (tab === 'orders') {
        host.replaceChildren(table(['域名 / 节点', '验证方式', '申请时间', '状态', '操作'], list(result.orders).map(order => [
          node('span',{className:'a-record-line'}, node('strong',{},list(cert.domains).join(' · ') || cert.name), cert.agent_id && nameFor(cert.agent_id, cert.agent_name)),
          ({'dns-api':'DNS-01 · API','dns-manual':'DNS-01 · 手工','http-01':'HTTP-01'})[cert.method] || cert.method || '—',
          date(order.created_at), certStatus(order.status), button('详情', () => detail(cert.id)),
        ]), {label:'申请与续期记录', emptyText:'这张证书暂无签发记录'}));
      } else {
        host.replaceChildren(table(['部署节点', '配置', '内核', '用户', '状态'], list(result.bindings).map(item => [
          nameFor(item.agent_id, item.agent_name), item.config_name || item.config_id, item.engine, item.username || '管理员', certStatus(item.status),
        ]), {label:'部署绑定', emptyText:'这张证书暂无部署绑定'}),
        actions(muted('使用授权'), node('span', {}, list(result.grants).map(item => item.username).join('、') || '—'), button('证书详情', () => detail(cert.id))));
      }
    } catch (error) {
      if (!signal.aborted && ctx.current() && !error.intentionalCancellation) {
        ctx.announce(error.message, 'error');
        host.replaceChildren(actions(button('重试', () => void read())));
      }
    } finally { finish(); }
  }
  input.addEventListener('change', () => void read());
  return { view, accountCards, select };
}

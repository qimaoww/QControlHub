import { nodeAddressSetting, publicAddressRows } from '../modules/agent-address-model.js';
import { copyText, node, field, muted, stack, pathID } from './ui.js';
import { formatDate as date } from "./appearance.js";
import { patch } from './live-dom.js';
import { anchoredPopover } from './action-menu.js';

// Only build the full list for the open node, not for every telemetry row.
let openAddresses;
export function compactAddresses(key, rows, render) {
  const primary = rows.filter((row, index) => index === 0 || row.cls !== rows[index - 1].cls);
  const extra = rows.length - primary.length;
  const list = () => node('div', { className:'nm-ip-options' }, rows.filter(row => row.ok).map(render));
  if (openAddresses?.key === key) {
    if (extra) patch(openAddresses.panel.firstElementChild, list());
    else openAddresses.close();
  }
  if (!extra) return { primary };

  function show(event) {
    const anchor = event.currentTarget;
    // Keep the button a native invoker for light dismissal, but pin on first click after hover.
    if (event.type === 'click') event.preventDefault();
    if (event.type === 'pointerenter' && event.pointerType !== 'mouse') return;
    if (event.type === 'focus' && !anchor.matches(':focus-visible')) return;
    if (openAddresses?.anchor === anchor) {
      clearTimeout(openAddresses.timer);
      if (event.type === 'click') {
        if (openAddresses.pinned) openAddresses.close();
        else openAddresses.pinned = true;
      }
      return;
    }
    openAddresses?.close();
    const panel = node('div', { className:'a-action-menu nm-ip-popover', role:'group', 'aria-label':'全部公网 IP' }, list());
    const state = { key, panel, anchor, pinned:event.type === 'click' };
    panel.addEventListener('pointerenter', () => clearTimeout(state.timer));
    panel.addEventListener('pointerleave', leave);
    panel.addEventListener('focusout', leave);
    panel.addEventListener('beforetoggle', event => {
      if (event.newState !== 'closed') return;
      clearTimeout(state.timer);
      anchor.popoverTargetElement = null;
      if (openAddresses === state) openAddresses = null;
    });
    state.close = anchoredPopover(anchor, panel, {
      alignEnd: true, fitAround: anchor.closest('.nm-ip-summary'), bottomBoundary: anchor.closest('dialog')?.querySelector('.ns-footer'),
    });
    if (panel.matches(':popover-open')) {
      anchor.popoverTargetElement = panel;
      openAddresses = state;
    }
  }
  function leave(event) {
    const state = openAddresses;
    if (!state || state.pinned || event.pointerType === 'touch') return;
    clearTimeout(state.timer);
    // Allow the pointer to cross the small gap between the count and panel.
    state.timer = setTimeout(() => {
      if (!state.panel.matches(':hover, :focus-within') && !state.anchor.matches(':hover, :focus-visible')) state.close();
    }, 160);
  }
  const more = node('button', { type:'button', className:'nm-ip-more', 'aria-label':`查看全部公网 IP，另有 ${extra} 个`,
    'data-refresh-key':'more', 'aria-expanded':String(openAddresses?.key === key),
    popovertarget:openAddresses?.key === key ? '' : undefined,
    onpointerenter:show, onpointerleave:leave, onfocus:show, onblur:leave, onclick:show }, `+${extra}`);
  return { primary, more };
}

const addressModes = [['auto', '自动获取'], ['interface', '指定网卡'], ['probe', '公网探测'], ['manual', '手动设置']];
export function nodeAddress(ctx, agent, { available, form }) {
  let baseline = nodeAddressSetting(agent.labels), busy = false;
  const effective = node('div', { className: 'a-stack', role: 'status' });
  const values = () => {
    const mode = form.elements.node_address_mode.value;
    return {
      mode,
      address: mode === 'manual' ? form.elements.node_address.value.trim() : '',
      interface: mode === 'interface' ? form.elements.node_ip_interface.value : '',
    };
  };
  const same = (a, b) => a.mode === b.mode && a.address === b.address && a.interface === (b.interface || '');
  const apply = (setting) => {
    form.elements.node_address_mode.value = setting.mode;
    form.elements.node_address.value = setting.address;
    sync(setting.interface);
  };
  const current = () => ctx.current() && form.isConnected && available();
  const fields = [
    field('地址模式', 'node_address_mode', baseline.mode, { options: addressModes }),
    field('网卡', 'node_ip_interface', baseline.interface, { options: [['', '请选择网卡']] }),
    field('节点默认连接地址', 'node_address', baseline.address, { maxlength: 253, placeholder: 'IPv4、IPv6 或域名' }),
    node('div',{className:'ns-observations'},node('strong',{},'实时观测'),effective),
  ];
  async function save() {
    if (!current() || busy) return;
    const submitted = values();
    if (submitted.mode === 'manual' && !submitted.address) throw new Error('请输入节点默认连接地址');
    busy = true;
    try {
      const body = submitted.mode === 'manual' || submitted.mode === 'auto' ? { address: submitted.address }
        : { ip_source: submitted.mode, ...(submitted.interface ? { ip_interface: submitted.interface } : {}) };
      const saved = await ctx.api(`/agents/${pathID(agent.id)}/client-address`, { method: 'PUT', body });
      if (!current()) return;
      agent.labels = { ...agent.labels };
      for (const key of ['client_address', 'public_host', 'public_ip', 'node_ip_mode', 'node_ip_interface']) delete agent.labels[key];
      if (saved.address) agent.labels.client_address = saved.address;
      if (saved.ip_source) agent.labels.node_ip_mode = saved.ip_source;
      if (saved.ip_interface) agent.labels.node_ip_interface = saved.ip_interface;
      baseline = nodeAddressSetting(agent.labels);
      if (same(values(), submitted)) apply(baseline);
      else sync();
    } finally { busy = false; if (current()) sync(); }
  }
  form.dataset.nodeAddress = agent.id;
  const submit = form.querySelector('[type=submit]');
  function sync(preferred) {
    const iface = form.elements.node_ip_interface;
    const selected = typeof preferred === 'string' ? preferred : iface.value;
    const names = [...new Set((agent.metrics?.network_interfaces || []).map(({ name }) => name).filter(Boolean))];
    if (selected && !names.includes(selected)) names.push(selected);
    const choices = ['', ...names];
    if (choices.join('\0') !== [...iface.options].map(({ value }) => value).join('\0')) {
      iface.replaceChildren(...choices.map(value => node('option', { value }, value || (names.length ? '请选择网卡' : '暂无已上报网卡'))));
    }
    iface.value = selected;
    const byInterface = form.elements.node_address_mode.value === 'interface';
    iface.closest('.a-field').hidden = !byInterface;
    iface.disabled = !byInterface;
    iface.required = byInterface;

    const manual = form.elements.node_address_mode.value === 'manual';
    form.elements.node_address.disabled = !manual;
    form.elements.node_address.closest('.a-field').hidden = !manual;
    form.elements.node_address.required = manual;
    form.elements.node_address.setCustomValidity(manual && !form.elements.node_address.value.trim() ? '请输入节点默认连接地址' : '');
    const setting = nodeAddressSetting(agent.labels);
    const rows = publicAddressRows(agent.metrics, agent.labels, agent.features, agent.node_ips);
    const describe = (row, source = row.source) => {
      const parts = [row.label, row.value || '暂无公网地址', source];
      if (row.observedAt) parts.push(`观测于 ${date(row.observedAt)}`);
      if (row.changedAt) parts.push(`地址变更于 ${date(row.changedAt)}`);
      return parts.join(' · ');
    };
    const { primary, more } = compactAddresses('settings:' + agent.id, rows, row =>
      node('button', { type:'button', className:'nm-endpoint-value', 'data-ip-family':row.cls,
        title:describe(row), 'aria-label':`${describe(row)}，点击复制`, onclick:async () => {
        try { await copyText(row.value, current); if (current()) ctx.announce(row.label + ' 已复制'); }
        catch { if (current()) ctx.announce('复制失败，请重试。','error'); }
      } }, node('span', { className:'nm-ip-label' }, row.label),
      node('span', { className:'nm-ip-value', dir:'ltr' }, `${row.value} · ${row.probedExit ? 'Agent 探测' : row.source}`)));
    const lines = primary.map(row => {
      if (!more || !row.probedExit) return muted(describe(row));
      return node('span', { className:'a-muted nm-ip-observation' },
        node('span', {}, describe(row)),
        node('span', { title:describe(row) }, describe(row, 'Agent 探测')));
    });
    patch(effective, node('div', { className: 'a-stack', role: 'status' }, muted(`当前模式 · ${addressModes.find(([mode]) => mode === setting.mode)?.[1]}`),
      setting.address && stack(muted(`当前默认地址 · ${setting.source}`), node('div', { className: 'a-probe-address-value' }, node('span', { dir: 'ltr' }, setting.address))),
      more ? node('div', { className:'nm-ip-summary a-stack' }, lines, more) : lines,
      agent.metrics?.observed_public_ip && muted(`控制面连接来源 · ${agent.metrics.observed_public_ip} · ${agent.observed_public_ip_at ? date(agent.observed_public_ip_at) : '观测时间未知'}${agent.observed_public_ip_changed_at ? ' · 地址变更于 ' + date(agent.observed_public_ip_changed_at) : ''}`)));
  }
  let initialized = false;
  function update() {
    const latest = nodeAddressSetting(agent.labels);
    if (!busy && (!initialized || same(values(), baseline))) {
      baseline = latest;
      initialized = true;
      apply(latest);
    }
    sync();
  }
  form.addEventListener('input', sync);
  form.addEventListener('change', sync);
  submit.addEventListener('mutationend', sync);
  function reset() {
    baseline = nodeAddressSetting(agent.labels);
    apply(baseline);
  }
  return { view: stack(fields), save, update, reset, dirty: () => !same(values(), baseline) };
}

import { nodeAddressSetting, publicAddressRows } from '../modules/agent-address-model.js';
import { node, field, muted, stack, pathID } from './ui.js';
import { formatDate as date } from "./appearance.js";
import { patch } from './live-dom.js';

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
    patch(effective, node('div', { className: 'a-stack', role: 'status' }, muted(`当前模式 · ${addressModes.find(([mode]) => mode === setting.mode)?.[1]}`),
      setting.address && stack(muted(`当前默认地址 · ${setting.source}`), node('div', { className: 'a-probe-address-value' }, node('span', { dir: 'ltr' }, setting.address))),
      ...publicAddressRows(agent.metrics, agent.labels, agent.features, agent.node_ips).map(row => {
        const parts = [row.label, row.value || '暂无公网地址', row.source];
        if (row.observedAt) parts.push(`观测于 ${date(row.observedAt)}`);
        if (row.changedAt) parts.push(`地址变更于 ${date(row.changedAt)}`);
        return muted(parts.join(' · '));
      }),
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

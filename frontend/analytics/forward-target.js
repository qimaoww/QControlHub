import { button, field, node } from './ui.js';
import { segmentedField } from './preset-picker.js';
import { resourceField } from './resource-picker.js';
import { nodeName } from './node-region.js';

const modeFor = target => target.protocol === 'port-forward' ? 'relay' : 'node';
const sameTarget = (left, right) => ['agent_id','engine','instance_id','config_id','tag','port','protocol']
  .every(key => (left[key] ?? '') === (right[key] ?? ''));

// The native address/port always describe the immediate hop. Keep the manual
// draft separate so switching modes never silently retargets an existing rule.
export function bindForwardTarget(ctx, form, plan, { configID, originalTag, syncSubmit }) {
  const { target_address: address, target_port: port, network } = form.elements;
  const manual = { address: address.value, port: port.value, network: network.value };
  const drafts = new Map();
  const initial = plan.forward_target;
  const modeField = field('目标来源', 'forward_mode', initial ? modeFor(initial) : 'manual', {
    options: [['manual','手动填写'], ['node','节点协议'], ['relay','继续转发']],
  });
  modeField.classList.add('a-forward-target-mode');
  segmentedField(modeField, '目标来源');
  const agentField = resourceField('目标节点', 'forward_agent', '', {options: []});
  const inboundField = resourceField('目标入站', 'forward_inbound', '', {options: [], searchLabel:'搜索协议、标签或端口'});
  const controls = node('div', {className:'a-form-grid'}, modeField, agentField, inboundField);
  const retry = button('重新读取', () => void changeMode());
  agentField.append(retry);
  address.closest('.a-disclosure-body').classList.add('a-stack');
  address.closest('.a-form-grid').before(controls);
  const { forward_mode: mode, forward_agent: agent, forward_inbound: inbound } = form.elements;
  let selected = initial, previous = mode.value, epoch = 0, entries = [];

  function updateSelection(entry, preferred) {
    selected = entry?.target;
    address.value = entry?.address || '';
    port.value = entry?.port || '';
    const restricted = Boolean(entry?.target && entry.network && entry.network !== 'tcp,udp');
    for (const option of network.options) option.disabled = restricted && entry.network !== option.value;
    network.value = restricted ? entry.network : preferred || entry?.network || manual.network;
    form.toggleAttribute('data-forward-pending', mode.value !== 'manual' && !selected);
    syncSubmit();
  }

  function showInbounds(draft) {
    inbound.replaceChildren(new Option('请选择入站', ''));
    for (const [index, item] of entries.entries()) {
      if (item.target.agent_id !== agent.value) continue;
      const {engine, tag, port} = item.target;
      inbound.add(new Option([engine, item.protocol_name, item.transport, tag, port].filter(Boolean).join(' · '), String(index)));
      if (draft && sameTarget(draft.target, item.target) && draft.address === item.address && draft.port === item.port) {
        inbound.value = String(index);
      }
    }
    inbound.disabled = !agent.value;
    updateSelection(entries[inbound.value], draft?.network);
    if (draft && !selected) ctx.announce('原转发目标已变化或不可用，请重新选择。', 'error');
  }

  async function changeMode() {
    const request = ++epoch;
    if (previous === 'manual') {
      Object.assign(manual, {address:address.value, port:port.value, network:network.value});
    } else if (selected) {
      drafts.set(previous, {target:selected, address:address.value, port:Number(port.value), network:network.value});
    }
    previous = mode.value;
    const linked = mode.value !== 'manual';
    retry.hidden = true;
    agentField.hidden = inboundField.hidden = !linked;
    address.readOnly = port.readOnly = linked;
    agent.disabled = inbound.disabled = true;
    if (!linked) {
      agentField.removeAttribute('aria-busy');
      updateSelection(manual);
      return;
    }
    updateSelection(null);
    agent.replaceChildren(new Option('正在读取节点…', ''));
    inbound.replaceChildren(new Option('请选择入站', ''));
    agentField.setAttribute('aria-busy','true');
    const current = () => request === epoch && ctx.current() && controls.isConnected;
    try {
      const targets = await ctx.api('/port-forward-targets');
      if (!current()) return;
      entries = targets.filter(({target}) => modeFor(target) === mode.value &&
        !(target.config_id === configID && target.tag === originalTag));
      const agents = new Map();
      for (const item of entries) agents.set(item.target.agent_id, {
        id:item.target.agent_id, name:item.agent_name, status:item.agent_status, region_code:item.region_code,
      });
      agent.replaceChildren(new Option(agents.size ? '请选择节点' : mode.value === 'relay' ? '暂无可用转发' : '暂无可用协议', ''));
      for (const peer of agents.values()) agent.append(node('option', {value:peer.id}, nodeName(ctx, peer)));
      agent.disabled = !agents.size;
      const draft = drafts.get(mode.value);
      if (draft && agents.has(draft.target.agent_id)) agent.value = draft.target.agent_id;
      showInbounds(draft);
    } catch (error) {
      if (!current() || error.name === 'AbortError') return;
      agent.replaceChildren(new Option('读取失败', ''));
      retry.hidden = false;
      ctx.announce(error.message, 'error');
    } finally {
      if (current()) agentField.removeAttribute('aria-busy');
    }
  }
  mode.addEventListener('change', changeMode);
  agent.addEventListener('change', () => showInbounds());
  inbound.addEventListener('change', () => updateSelection(entries[inbound.value]));
  void changeMode();
  return () => selected;
}

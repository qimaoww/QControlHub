import { actions, button, field, icon, muted, node, pathID } from './ui.js';
import { duplicateNodeNames, nodeName, nodeRegionFlag } from './node-region.js';
import { resourceField } from './resource-picker.js';
import { beginRead, readRegion, skeletonBlock } from './loading.js';
import { previewForwardChain } from './forward-receipt.js';
import { bindInboundListenField } from './inbound-listen.js';

const compactLayout = '(max-width: 699px), (max-height: 540px) and (orientation: landscape)';
const instanceLabel = peer => `${peer.engine} · ${peer.instance_id ? '共享实例' : '主实例'}`;
const identity = t => JSON.stringify([t.agent_id, t.engine, t.instance_id || '', t.config_id, t.tag, t.protocol, t.port]);
const portOK = port => Number.isInteger(port) && port >= 1 && port <= 65535;
const networkLabel = value => value.toUpperCase().replace(',', ' + ');
const textButton = (label, run, attrs) => button(label, run, {className:'a-forward-action', ...attrs});
const title = label => node('h3', {}, label);
const details = (...parts) => parts.filter((part,i) => part && String(part).toLowerCase() !== String(parts[i-1]).toLowerCase()).join(' · ');
const peerName = item => item.agent_name || item.agent_id;
const asAgent = item => ({id:item.agent_id, name:peerName(item), region_code:item.region_code, status:item.agent_status});
const supportedPorts = peer => peer.allowed_ports?.includes(0) ? null : peer.allowed_ports;

function freePort(peer, suggested) {
  const allowed = supportedPorts(peer);
  const free = port => !peer.ports.includes(port);
  if (allowed) return allowed.find(free) || 0;
  return free(suggested) ? suggested : 0;
}

function blocked(peer) {
  if (peer.unavailable) return peer.unavailable;
  if (peer.agent_status !== 'online') return '节点离线';
  if (!peer.address) return '缺少接入地址';
  if (supportedPorts(peer) && !freePort(peer)) return '没有可用的共享端口';
  return '';
}

function portError({peer, port}) {
  if (!portOK(port)) return '请输入 1 至 65535 的整数。';
  if (peer.ports.includes(port)) return '监听端口已占用。';
  if (supportedPorts(peer) && !peer.allowed_ports.includes(port)) return '此端口不在共享授权范围内。';
  return '';
}

function portField(label, name, value) {
  return field(label, name, value || '', {type:'number', min:1, max:65535, required:true, inputmode:'numeric'});
}

// One picker owns one network and exclusion set. Share resolved tails between
// candidates; a null entry also stops a cycle while its path is being walked.
function referenceLookup(byTarget, excluded, network) {
  const resolved = new Map();
  return start => {
    if (resolved.has(start)) return resolved.get(start);
    const path = [];
    let option = start, tail = null;
    while (option) {
      if (resolved.has(option)) {
        tail = resolved.get(option);
        if (!tail) return null;
        break;
      }
      resolved.set(option, null);
      if (excluded.has(option.target.agent_id) ||
          (option.network !== 'tcp,udp' && option.network !== network)) return null;
      path.push(option);
      if (!option.next) break;
      option = byTarget.get(identity(option.next));
      if (!option) return null;
    }
    for (let i = path.length - 1; i >= 0; i--) {
      tail = {option:path[i], next:tail};
      resolved.set(path[i], tail);
    }
    return tail;
  };
}

export function editForwardChain(ctx, box, {agent, engine, version, plan, protocol, docs, beforeSubmit, accepted}) {
  const compact = matchMedia(compactLayout);
  const header = box.querySelector('.a-dialog-head');
  const close = header.querySelector('[aria-label="关闭"]');
  const heading = header.querySelector('h2');
  const content = node('div', {className:'a-forward-content'});
  const footer = actions();
  footer.classList.add('a-dialog-footer');
  box.classList.remove('a-inbound-dialog');
  box.classList.add('a-forward-dialog');
  box.dataset.dialogSize = 'lg';
  box.setContent(node('div', {className:'a-forward-shell'}, content, footer));
  header.replaceChildren(heading, close);
  docs.textContent = '内核 Wiki';
  const add = textButton('添加中转', () => showList('add'), {glyph:'plus'});
  const cancel = button('取消', () => close.click());
  const back = button('返回链路', () => showChain());
  const preview = button('预览变更', event => void ctx.mutate(event.currentTarget, submitPreview), {tone:'primary'});
  // A 409 may invalidate a hop before mutate restores the button's old state.
  preview.addEventListener('mutationend', () => { preview.disabled = !canPreview(); });
  const writes = [];
  let network = plan.network, target = null, refs = [], instances = [], options = [], byTarget;
  let selected = 0, modified = false, acceptedWrite = false, scrollTop = 0, selecting = false;
  let manual = {address:'', port:0};
  const available = () => ctx.current() && !acceptedWrite;
  const targetsForDraft = () => referenceLookup(byTarget, new Set(writes.map(item => item.peer.agent_id)), network);
  let dismissConflict;
  let duplicateNames = new Set();
  const name = item => nodeName(ctx, asAgent(item), duplicateNames.has(peerName(item)) ? peers : []);
  let peers = [];
  function dirty() {
    modified = true;
    ctx.setDirty(true);
  }
  function screen(view, label, children, controls, tools = []) {
    const list = content.querySelector('.a-forward-path');
    if (list) scrollTop = list.scrollTop;
    box.dataset.forwardView = view;
    box.setHeading(label);
    header.replaceChildren(heading, ...tools, close);
    content.replaceChildren(...children);
    content.scrollTop = 0;
    footer.replaceChildren(...controls);
    box.querySelector('.a-dialog-body').scrollTop = 0;
    if (!box.contains(document.activeElement)) {
      heading.tabIndex = -1;
      heading.focus({preventScroll:true});
    }
  }
  box.onRequestClose = async () => {
    if (modified && !acceptedWrite && !await ctx.confirm('尚未保存，确定放弃修改？', '放弃更改')) return;
    if (!ctx.current()) return;
    ctx.setDirty(false);
    box.close();
  };
  ctx.setDirty(false);
  const loading = skeletonBlock(4);
  async function loadPeers(signal) {
    const data = await ctx.api('/port-forward-instances?view=editor', {signal});
    // An older panel ignores view and still returns the instance array.
    if (Array.isArray(data)) return [data, await ctx.api('/port-forward-targets', {signal})];
    return [data.instances, data.targets];
  }
  function setPeers(rows, targets) {
    instances = rows;
    options = targets;
    byTarget = new Map(options.map(item => [identity(item.target), item]));
    peers = [...new Map([...rows, ...options].map(item => {
      const peer = asAgent(item.target ? {...item, agent_id:item.target.agent_id} : item);
      return [peer.id, peer];
    })).values()];
    duplicateNames = duplicateNodeNames(peers);
  }
  const reader = readRegion(ctx, '转发节点', loadPeers, ([rows, targets]) => {
    const entry = rows.find(peer => peer.agent_id === agent.id && peer.engine === engine &&
      peer.instance_id === (agent.shared_allocation?.id || ''));
    if (!entry || entry.version !== version) throw new Error('入口实例或配置已变化，请重新打开。');
    if (entry.unavailable || entry.agent_status !== 'online') throw new Error(entry.unavailable || '入口节点离线');
    setPeers(rows, targets);
    writes.push({peer:entry, listen:plan.listen, port:freePort(entry, plan.port), tag:plan.tag});
    showChain();
  }, {view:loading});
  screen('loading', '端口转发', [loading, reader.element], [cancel], [nodeName(ctx,agent),docs]);
  void reader.load();

  function usedAgents(except = -1) {
    const ids = new Set(refs.map(item => item.target.agent_id));
    writes.forEach((item, index) => { if (index !== except) ids.add(item.peer.agent_id); });
    return ids;
  }
  function valid(item) {
    return item.tag.trim() && item.listen.trim() && !portError(item) && !item.unavailable;
  }
  function canPreview() {
    return target && writes.every(valid) && (target.target ? refs.length : target.address && portOK(target.port));
  }
  function selectTarget(option, path) {
    refs = [];
    for (let hop = path; hop; hop = hop.next) refs.push(hop.option);
    target = option;
    selected = writes.length;
    dirty();
    showChain(true);
  }
  function changeNetwork(value) {
    network = value;
    if (refs.some(ref => ref.network !== 'tcp,udp' && ref.network !== network)) {
      refs = [];
      target = null;
      ctx.announce('请重新选择与网络兼容的目标入站。');
    }
  }
  function nextHop(i) {
    const next = writes[i + 1];
    if (next) return [name(next.peer), next.port || '—'];
    if (target?.target) return [name({...target, agent_id:target.target.agent_id}), target.port];
    return target ? [target.address, target.port] : ['未选择'];
  }
  function reorder(index, direction) {
    const [item] = writes.splice(index, 1);
    if (direction) writes.splice(index + direction, 0, item);
    selected = direction ? index + direction : Math.min(index, writes.length - 1);
    dirty();
    showChain(true);
  }
  function operations(index, draft) {
    function move(direction) {
      if (draft) {
        if (!valid(draft)) return ctx.announce(portError(draft) || '请填写入站名称和监听地址。','error');
        writes[index] = draft;
      }
      reorder(index,direction);
    }
    return node('div', {className:'a-forward-ops'},
      textButton('上移', () => move(-1), {disabled:index <= 1}),
      textButton('下移', () => move(1), {disabled:index === writes.length-1}),
      textButton('移除', () => reorder(index,0), {'data-remove':true}));
  }
  function writableHop({peer, tag, port}, index) {
    return {peer, port, role:index ? '中转' : '入口', note:details(tag, peer.instance_id && '共享')};
  }
  function hopLabel(hop) {
    if (!hop.peer) return hop.manual ? '手动地址' : '终点';
    const label = peerName(hop.peer);
    return details(label, duplicateNames.has(label) && hop.peer.agent_id);
  }
  function pointLabel(hop, action) {
    return `${action}${hopLabel(hop)} ${hop.role} ${hop.port || ''} ${hop.note || ''}`;
  }
  function topology() {
    const hops = writes.map(writableHop);
    for (const ref of refs) {
      const relay = ref.target.protocol === protocol.key;
      hops.push({peer:{...ref, agent_id:ref.target.agent_id}, port:ref.port, role:relay ? '中转' : '终点',
        note:details(!relay && ref.protocol_name, !relay && ref.transport, ref.target.tag,
          ref.target.instance_id && '共享', (relay || refs.length > 1) && '引用')});
    }
    if (!refs.length) hops.push({role:'终点', port:target?.port, note:target?.address, manual:Boolean(target)});
    const list = node('div', {className:'a-forward-path', role:'list', 'aria-label':'转发链路', tabindex:0});
    let row;
    for (const [i, hop] of hops.entries()) {
      if (i % 4 === 0) {
        row = node('div', {className:'a-forward-row', role:'presentation', 'data-columns':Math.min(4,hops.length)});
        list.append(row);
      }
      const endpoint = i >= writes.length;
      const empty = endpoint && !target;
      const label = hopLabel(hop);
      const action = !endpoint ? '编辑' : empty ? '选择目标' : '更换';
      const choose = () => {
        selected = Math.min(i, writes.length);
        if (endpoint && (compact.matches || !target?.target || refs.length > 1)) showList(target && !target.target ? 'manual' : 'node');
        else if (compact.matches) showMobileEdit(i);
        else showChain();
      };
      const ring = node('span', {className:'a-forward-ring'},
        hop.peer ? nodeRegionFlag(ctx, asAgent(hop.peer)) : icon(empty ? 'plus' : 'globe'),
        !empty && node('b', {}, hop.port || '—'));
      const nameLine = node('span', {className:'a-forward-name'}, node('strong', {}, empty && !compact.matches ? '选择转发目标' : label),
        !empty && muted(hop.role));
      const item = node('div', {className:'a-forward-hop', role:'listitem', 'data-index':i,
        'data-link':i === hops.length-1 ? 'end' : (i+1)%4 === 0 ? 'down' : 'next'},
        node('button', {type:'button', className:'a-forward-point', onclick:choose,
          'aria-pressed':String(!compact.matches && selected === i), 'aria-label':pointLabel(hop, action)},
          ring, nameLine, hop.note && node('span', {className:'a-forward-note'}, hop.note)),
        i > 0 && !endpoint && compact.matches && operations(i),
        compact.matches && i <= writes.length && textButton(action, choose, {'aria-label':action+label}));
      row.append(item);
    }
    return list;
  }
  function showChain(reveal = false) {
    const path = topology();
    const editing = selected < writes.length;
    const panel = compact.matches ? null : editing ? settings(selected, writes[selected]) : targetPanel();
    const view = editing && selected ? 'relay' : writes.length > 4 && target ? 'long' : 'chain';
    preview.disabled = !canPreview();
    screen(view, '端口转发', panel ? [path,panel] : [path], [cancel,preview], [nodeName(ctx,agent), docs, add]);
    path.scrollTop = scrollTop;
    if (reveal) {
      const point = path.querySelector(`[data-index="${selected}"]`);
      point?.scrollIntoView({block:'nearest', inline:'nearest'});
    }
  }
  function settings(index, item, standalone = false) {
    const entry = !index;
    const group = node('section', {className:'a-forward-panel'});
    const form = node('div', {className:'a-forward-fields'});
    const label = entry ? '入口' : '中转';
    const used = usedAgents(index);
    const candidates = entry ? [item.peer] : instances.filter(peer => !used.has(peer.agent_id) && !blocked(peer));
    const agents = [...new Map(candidates.map(peer => [peer.agent_id, peer])).values()];
    const agentField = resourceField(label+'节点', 'forward_agent', item.peer.agent_id, {
      options:agents.map(peer => [peer.agent_id, nodeName(ctx, asAgent(peer))]), disabled:entry,
    });
    const engines = candidates.filter(peer => peer.agent_id === item.peer.agent_id);
    const engineField = field('内核实例', 'engine', item.peer.engine, {
      options:engines.map(peer => [peer.engine, instanceLabel(peer)]), disabled:entry,
    });
    const tag = field('入站名称','tag',item.tag,{required:true});
    const listen = field('监听地址','listen',item.listen,{required:true});
    const listenControl = bindInboundListenField(listen.querySelector('input'), {
      listenAddresses: item.peer.listen_addresses, defaultListen: '0.0.0.0',
    });
    const port = portField('监听端口','port',item.port);
    const net = field('网络','network',network,{options:protocol.forward_networks.map(n => [n,networkLabel(n)])});
    const update = event => {
      item.tag = tag.querySelector('input').value;
      item.listen = listen.querySelector('input').value;
      item.port = Number(port.querySelector('input').value);
      const message = portError(item);
      const input = port.querySelector('input');
      const errorId = `a-forward-port-error-${index}`;
      input.setAttribute('aria-invalid', String(Boolean(message)));
      port.querySelector('.a-field-error')?.remove();
      if (message) {
        input.setAttribute('aria-describedby', errorId);
        port.append(node('span', {id:errorId, role:'alert', className:'a-field-error a-validation'},message));
      } else {
        input.removeAttribute('aria-describedby');
      }
      dirty();
      if (standalone) return;
      if (event.currentTarget === net) {
        const previous = target;
        changeNetwork(net.querySelector('select').value);
        if (target !== previous) content.querySelector('.a-forward-path').replaceWith(topology());
      }
      preview.disabled = !canPreview();
      if (event.currentTarget === listen || event.currentTarget === net) return;
      const point = content.querySelector(`[data-index="${index}"] .a-forward-point`);
      const hop = writableHop(item, index);
      point.setAttribute('aria-label', pointLabel(hop, '编辑'));
      if (event.currentTarget === port) point.querySelector('.a-forward-ring b').textContent = hop.port || '—';
      else {
        const note = point.querySelector('.a-forward-note');
        if (!hop.note) note?.remove();
        else if (note) note.textContent = hop.note;
        else point.append(node('span', {className:'a-forward-note'}, hop.note));
      }
    };
    const switchPeer = (peer) => {
      if (!peer) return;
      dismissConflict?.();
      if (peer.agent_id !== item.peer.agent_id && listenControl.hasAgentIP(item.listen)) {
        item.listen = '0.0.0.0';
      }
      item.peer = peer;
      item.unavailable = blocked(peer);
      if (!entry) item.port = freePort(peer,item.port);
      dirty();
      if (standalone) showMobileEdit(index, item);
      else showChain();
    };
    agentField.addEventListener('change', e => switchPeer(candidates.find(peer => peer.agent_id === e.target.value)));
    engineField.addEventListener('change', e => switchPeer(engines.find(peer => peer.engine === e.target.value)));
    for (const control of [tag,listen,port]) control.addEventListener('input', update);
    net.addEventListener('change', update);
    form.append(agentField, engineField, tag, listen, port, entry ? net :
      node('div', {className:'a-field'}, node('span', {className:'a-field-label'}, '下一跳'), node('div', {className:'a-forward-next'}, nextHop(index))));
    group.append(node('div', {className:'a-forward-section'}, title(label+'设置'), !entry && operations(index, standalone && item)), form);
    return group;
  }
  function showMobileEdit(index, item = {...writes[index]}) {
    const panel = settings(index, item, true);
    const done = button('完成', () => {
      if (!valid(item)) {
        ctx.announce(item.unavailable || portError(item) || '请填写入站名称和监听地址。', 'error');
        return;
      }
      if (!index) changeNetwork(panel.querySelector('[name=network]').value);
      writes[index] = item;
      dirty();
      showChain();
    }, {tone:'primary'});
    screen(index ? 'relay' : 'entry', index ? '中转设置' : '入口设置', [panel], [button('返回', () => showChain()),done]);
  }
  function targetPanel() {
    const panel = node('section', {className:'a-forward-panel'});
    const mode = target?.target?.protocol === protocol.key ? 'relay' : target && !target.target ? 'manual' : 'node';
    const tabs = targetTabs(mode);
    if (mode === 'manual') {
      panel.append(tabs, node('div', {className:'a-forward-fields a-forward-destination'},
        field('目标地址','target_address',target.address,{readonly:true}),
        field('目标端口','target_port',target.port,{readonly:true})));
      return panel;
    }
    const lookup = targetsForDraft();
    const rows = new Map(), agents = new Map();
    for (const [index, option] of options.entries()) {
      if ((option.target.protocol === protocol.key) !== (mode === 'relay') || !lookup(option)) continue;
      const id = option.target.agent_id;
      agents.set(id, {...option,agent_id:id});
      if (!rows.has(id)) rows.set(id, []);
      rows.get(id).push(index);
    }
    const agentField = resourceField('目标节点','forward_agent',target?.target?.agent_id,{
      options:[['','请选择节点'],...[...agents.values()].map(peer => [peer.agent_id,name(peer)])],
    });
    const inbound = resourceField('已有入站','forward_inbound','',{options:[],searchLabel:'搜索协议、标签或端口'});
    const select = inbound.querySelector('select');
    function fill() {
      const id = agentField.querySelector('select').value;
      select.replaceChildren(new Option('请选择入站',''));
      for (const index of rows.get(id) || []) {
        const row = options[index];
        const value = String(index);
        select.add(new Option(details(row.target.engine,row.protocol_name,row.transport,row.target.tag,row.target.port),value));
        if (row === target) select.value = value;
      }
    }
    const address = field('对外地址','target_address',target?.address,{readonly:true});
    const port = field('对外端口','target_port',target?.port,{readonly:true});
    agentField.addEventListener('change', () => {
      fill();
      address.querySelector('input').value = port.querySelector('input').value = '';
      preview.disabled = true;
      target = null;
      refs = [];
      dirty();
      const path = content.querySelector('.a-forward-path');
      const top = path.scrollTop;
      const next = topology();
      path.replaceWith(next);
      next.scrollTop = top;
    });
    select.addEventListener('change', () => {
      if (select.value) selectTarget(options[select.value], lookup(options[select.value]));
      else selectTarget(null);
    });
    fill();
    panel.append(tabs,node('div',{className:'a-forward-fields a-forward-destination'},agentField,inbound,address,port));
    return panel;
  }
  function targetTabs(mode) {
    return node('div', {className:'a-forward-tabs', role:'group','aria-label':'目标来源'},
      [['node','节点协议'],['relay','继续转发'],['manual','手动填写']].map(([value, label]) =>
        textButton(label, () => showList(value), {'data-choice':value,'aria-pressed':String(value === mode)})));
  }
  function showList(mode) {
    const adding = mode === 'add';
    const children = adding ? [] : [targetTabs(mode)];
    const controls = [back];
    const list = node('div', {className:'a-forward-options'});
    const row = (peer, description, label, choose, reason = '') => node('button', {
      type:'button',className:'a-forward-option',disabled:Boolean(reason), onclick:choose,
      'data-agent':peer.agent_id, 'data-engine':peer.engine}, name(peer), muted(description), node('span',{},reason || label));
    if (mode === 'manual') {
      const address = field('目标地址','target_address',manual.address,{required:true});
      const port = portField('目标端口','target_port',manual.port);
      const update = () => {
        manual = {address:address.querySelector('input').value.trim(),port:Number(port.querySelector('input').value)};
      };
      address.addEventListener('input',update);
      port.addEventListener('input',update);
      children.push(address, port);
      controls.push(button('使用地址', () => {
        update();
        if (!manual.address || !portOK(manual.port)) return ctx.announce('请填写目标地址和有效端口。','error');
        selectTarget(manual);
      }, {tone:'primary'}));
    } else {
      const search = node('input', {type:'search', 'aria-label':'搜索', placeholder:adding ? '搜索节点或地址' : '搜索节点、协议、标签或端口'});
      const lookup = targetsForDraft();
      const used = usedAgents();
      const filter = () => {
        const query = search.value.trim().toLowerCase();
        const matches = (...parts) => parts.join(' ').toLowerCase().includes(query);
        const rows = [];
        if (adding) {
          for (const peer of instances) {
            if (used.has(peer.agent_id) || !matches(peerName(peer),peer.agent_id,peer.address,peer.engine)) continue;
            rows.push(row(peer,details(instanceLabel(peer),supportedPorts(peer) && `监听 ${freePort(peer) || '—'}`), '添加',
              event => addPeer(peer, event.currentTarget), blocked(peer)));
          }
        } else {
          if (mode === 'relay' && target?.target && target.target.protocol !== protocol.key) {
            const peer = instances.find(item => item.agent_id === target.target.agent_id && item.engine === target.target.engine && item.instance_id === (target.target.instance_id || ''));
            if (peer && matches(peerName(peer),peer.address,peer.engine)) {
              rows.push(title('将当前目标改为中转'),row(peer,details(peer.engine,'新建转发'),'继续选下一跳',event => addPeer(peer,event.currentTarget,true),blocked(peer)));
            }
          }
          const targets = [];
          for (const option of options) {
            const t = option.target;
            if ((t.protocol === protocol.key) !== (mode === 'relay')) continue;
            const description = details(t.engine,option.protocol_name,option.transport,t.tag,t.port,t.instance_id && '共享');
            if (!matches(option.agent_name,t.agent_id,option.address,description,option.port)) continue;
            const path = lookup(option);
            if (path) targets.push(row({...option,...t}, description, mode === 'relay' ? '引用' : '选择',() => selectTarget(option,path)));
          }
          if (targets.length) rows.push(title(mode === 'relay' ? '引用已有转发' : '已有入站'),...targets);
        }
        list.replaceChildren(...(rows.length ? rows : [muted(query ? '没有匹配项' : adding ? '暂无可用实例' : '暂无兼容入站')]));
      };
      search.addEventListener('input', filter);
      filter();
      children.push(node('div', {className:'a-field'},search),list);
    }
    const page = node('div', {className:'a-forward-picker'},children);
    screen(mode === 'relay' ? 'extend' : mode, adding ? '添加中转' : '转发目标', [page],controls);
  }
  async function addPeer(peer, control, extend = false) {
    if (selecting) return;
    selecting = true;
    try {
      await ctx.mutate(control, async () => {
        const generated = await ctx.api(`/agents/${pathID(peer.agent_id)}/configs/${pathID(peer.engine)}/plans`, {
          method:'POST',body:{protocol:protocol.key},
        });
        if (!available() || !control.isConnected) return;
        writes.push({peer,tag:generated.tag,listen:generated.listen,port:freePort(peer,generated.port)});
        if (extend) { target = null; refs = []; }
        selected = writes.length-1;
        dirty();
        showChain(true);
        if (extend) showList('node');
      });
    } finally { selecting = false; }
  }
  // Only rebase on the same allocation. Never carry a draft to a replacement
  // share, silently pick a different target, or resubmit a superseded plan.
  async function recheckDraft() {
    if (!available()) return;
    showChain();
    const finish = beginRead(ctx,'核对转发节点',content);
    content.inert = header.inert = preview.disabled = true;
    try {
      const [rows, targets] = await loadPeers(ctx.signal);
      if (!available()) return;
      setPeers(rows,targets);
      for (const item of writes) {
        const {agent_id, engine, instance_id} = item.peer;
        const peer = rows.find(row => row.agent_id === agent_id && row.engine === engine && row.instance_id === instance_id);
        if (peer) item.peer = peer;
        item.unavailable = !peer ? '原实例已不可用，请重新选择。' : peer.unavailable || (peer.agent_status !== 'online' ? '节点离线' : '');
      }
      if (target?.target) {
        const updated = byTarget.get(identity(target.target));
        const path = updated && targetsForDraft()(updated);
        refs = [];
        if (path && updated.address === target.address && updated.port === target.port) {
          target = updated;
          for (let hop = path; hop; hop = hop.next) refs.push(hop.option);
        } else {
          target = null;
          ctx.announce('引用目标已变化，请重新选择。','warn');
        }
      }
      const invalid = writes.findIndex(item => !valid(item));
      selected = invalid < 0 ? Math.min(selected,writes.length) : invalid;
      showChain();
      dismissConflict?.();
      dismissConflict = ctx.announce(writes[invalid]?.unavailable || '已保留输入，请重新预览变更。','warn');
    } finally {
      finish();
      if (available()) {
        content.inert = header.inert = false;
        preview.disabled = !canPreview();
      }
    }
  }
  async function submitPreview() {
    if (!canPreview() || !available()) return;
    const draft = {
      nodes:writes.map(({peer,tag,listen,port}) => ({agent_id:peer.agent_id, instance_id:peer.instance_id,
        engine:peer.engine, expected_version:peer.version, tag:tag.trim(), listen:listen.trim(), port})),
      network,target:target.target,target_address:target.address,target_port:target.port,
    };
    content.inert = header.inert = true;
    try {
      const result = await ctx.api('/port-forward-chains/preview', {method:'POST',body:draft});
      if (!available()) return;
      previewForwardChain(ctx, {screen, draft, result, beforeSubmit, peers, recheckDraft, back:() => showChain(),
        close:() => box.close(), accepted:step => {
          acceptedWrite = true;
          ctx.setDirty(false);
          void accepted(step);
        }});
    } catch (error) {
      if (error.status !== 409) throw error;
      await recheckDraft();
    } finally {
      content.inert = header.inert = false;
    }
  }
  compact.addEventListener('change', () => {
    if (available() && content.querySelector('.a-forward-path')) showChain();
  }, {signal:ctx.signal});
}

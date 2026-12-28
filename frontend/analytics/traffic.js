import { resourceField } from './resource-picker.js';
import { bindPreferenceFields } from "./preferences.js";
import { beginRead, readRegion, loadingTable, skeletonBlock } from "./loading.js";
import { trafficBatch } from './traffic-batch.js';
import { trafficSync } from './traffic-sync.js';
import { trafficMonth } from "./traffic-month.js";
import { trafficDetails } from './traffic-details.js';
import { trafficTable } from './traffic-table.js';
import { metricTrack } from './metric-track.js';
import { bindNodeOrdering } from './node-ordering.js';
import { pageSizePreference } from './page-size.js';
import { nodeName, nodeRegionFlag, regionReadRevision, nodeDialogContext } from './node-region.js';
import { mergeVisibleTrafficCardOrder, mergeTrafficPorts, samePolicyDeployments, orderTrafficItems, trafficCardIdentity, trafficPolicyEditable, trafficCardOrderKey, eligibleAgents, policyStatus, policyStatusKey, trafficRateForDisplay, protocolName, dateInputValue, reusableTrafficSnapshot } from '../modules/traffic-model.js';
import { createNodeOrderSync, orderNodesBySavedOrder } from '../modules/node-order.js';
import { accountStorage } from '../modules/account-storage.js';
import { sameReadValue } from '../modules/read-coordinator.js';
import { createPoller, createMetadataReader } from '../modules/poller.js';
import { filterbar, node, button, dragHandle, actions, stack, section, empty, statusBadge, field, setSelectOptions, muted, list, pathID } from './ui.js';
import { bytes } from './traffic-format.js';

const quotaPercent = new Intl.NumberFormat('zh-CN', { maximumFractionDigits: 1 });
const largeQuotaPercent = new Intl.NumberFormat('zh-CN', { maximumFractionDigits: 1, notation: 'compact' });
const endpointKey = value => `${value.agent_id}:${value.engine}:${value.port}:${value.protocol}:${value.owner_id}`;
const listenerKey = value => `${value.agent_id}:${value.engine}:${value.port}`;

export async function trafficPage(ctx) {
  const data = ctx.state.data, session = ctx.session;
  const epoch = data.analyticsTrafficEpoch = (data.analyticsTrafficEpoch || 0) + 1;
  const agents = [], endpoints = [];
  const duplicateNames = new Set();
  const byID = new Map();
  let policiesReady = false, agentsReady = false, endpointsReady = false;
  let details;
  const metadata = createMetadataReader(ctx.api);
  const orderAPI = (path, options = {}) => options.body
    ? ctx.api(path, { ...options, body: JSON.parse(options.body) })
    : metadata.read(path, options);
  const ordering = createNodeOrderSync(orderAPI, accountStorage, ctx.current);
  const portOrdering = createNodeOrderSync(orderAPI, accountStorage, ctx.current, true, { endpoint: "/preferences/traffic-order", key: trafficCardOrderKey,
    migrationIDs: ids => { const visible = new Set(mergeTrafficPorts(policies, endpoints).map(trafficCardIdentity)); return ids.filter(id => visible.has(id)); },
  });
  const savedTrafficCardOrder = () => portOrdering.ids();
  const savedView = ctx.preferences?.get('traffic').view || 'cards';
  const policies = [], results = trafficTable(['节点 / 归属', '端口 / 协议', '状态', '总流量', '接收', '发送', '操作'], {
    view: savedView, describe: describePort, canSwitch: () => !dragging.active(), onViewChange: (view, restoring) => {
      pageSize.element.hidden = view !== 'list';
      if (firstRegion.isConnected) showPlaceholder(view);
      if (!restoring) ctx.preferences?.patch('traffic', { view });
    },
  });
  const pageSize = pageSizePreference(ctx, 'traffic', size => results.setPageSize(size));
  pageSize.element.hidden = savedView !== 'list';
  results.tools.prepend(pageSize.element);
  const initial = ctx.state.data.analyticsTrafficFilters || {};
  const route = new URLSearchParams(location.hash.split('?')[1] || '');
  const search = field('搜索端口', 'search', initial.search || '', { type: 'search', 'aria-label': '搜索端口', placeholder: '名称、内核或端口' });
  const scope = field('用户范围', 'scope', initial.scope || 'current', { options: [['current', '当前用户'], ['all', '全部获授权资源']] });
  let firstAgent = route.get('agent') || initial.agent || '';
  const agentFilter = resourceField('节点', 'agent', '', { options: [['', '全部节点']] });
  const engineFilter = field('内核', 'engine', initial.engine || '', { options: [['', '全部内核'], ...['mihomo', 'xray', 'sing-box', 'ss-rust']] });
  const statusFilter = field('状态', 'status', initial.status || '', { options: [['', '全部状态'], ['active', '已设置配额'], ['metering', '持续统计'], ['blocked', '已封禁'], ['waiting', '等待同步'], ['stopped', '服务已停止'], ['offline', '节点离线'], ['error', '监控异常']] });
  const controls = [search, scope, agentFilter, engineFilter, statusFilter];
  let readSequence = 0, readController, lastError = false;
  const monthly = trafficMonth(ctx);
  let merged, pending, pollingDenied = false, nodeDirectoryDenied = false;
  const mergedItems = () => merged ??= mergeTrafficPorts(policies, endpoints);
  function allItems() {
    return orderTrafficItems(mergedItems(), savedTrafficCardOrder(), ordering.ids());
  }
  const dragging = bindNodeOrdering(ctx, results.root, {
    enabled: () => !pollingDenied && !document.querySelector('dialog.a-dialog[open]'),
    order: () => visibleItems(allItems()).map(item => item.key),
    save: async ids => {
      if (pollingDenied) return;
      const identities = new Map(allItems().map(item => [item.key, trafficCardIdentity(item)]));
      const moved = ids.filter(key => identities.has(key));
      const complete = mergeVisibleTrafficCardOrder([...identities.keys()], moved).map(key => identities.get(key));
      await portOrdering.save(complete);
    }, redraw: () => draw(), saved: '端口顺序已保存',
  });
  function currentFilters() { return Object.fromEntries(controls.map(root => { const input = root.querySelector('input,select'); return [input.name, input.value]; })); }
  function trafficFilter() {
    const filters = currentFilters(), search = filters.search.trim().toLowerCase();
    const byListener = new Map();
    if (filters.status) {
      for (const policy of policies) {
        const key = listenerKey(policy);
        if (!byListener.has(key)) byListener.set(key, policy);
      }
    }
    return value => {
      const agent = byID.get(value.agent_id);
      if (filters.status) {
        const policy = byListener.get(listenerKey(value));
        if ((policy ? policyStatusKey(policy, agent) : 'waiting') !== filters.status) return false;
      }
      return (filters.scope === 'all' || value.is_current_user === true) && (!filters.agent || value.agent_id === filters.agent) &&
        (!filters.engine || value.engine === filters.engine) &&
        (!search || [value.agent_id, agent?.name, value.name, value.engine, value.port].join(' ').toLowerCase().includes(search));
    };
  }
  function visibleItems(items) {
    const matches = trafficFilter();
    return items.filter(item => matches(item.policy || item.endpoint));
  }
  // The session snapshot owns the untouched JSON responses. Only page-local
  // projections are mutable: handlers retain their identity across refreshes.
  function keepObjects(target, received, key) {
    if (sameReadValue(target, received)) return false;
    const old = new Map(target.map(value => [key(value), value]));
    target.length = 0;
    for (const value of received) {
      const retained = old.get(key(value)) || {};
      for (const name in retained) if (!Object.hasOwn(value, name)) delete retained[name];
      for (const name in value) {
        const field = value[name];
        if (sameReadValue(retained[name], field)) continue;
        retained[name] = field && typeof field === 'object' ? structuredClone(field) : field;
      }
      target.push(retained);
    }
    return true;
  }
  function acceptAgents(nodes) {
    agentsReady = true;
    if (!keepObjects(agents, list(nodes), value => value.id)) return;
    byID.clear();
    duplicateNames.clear();
    const names = new Set();
    for (const agent of agents) {
      byID.set(agent.id, agent);
      if (names.has(agent.name)) duplicateNames.add(agent.name);
      names.add(agent.name);
    }
  }
  function acceptPorts(ports) {
    if (keepObjects(endpoints, list(ports), endpointKey)) merged = null;
    endpointsReady = true;
  }
  function updateAgentFilter() {
      if (!agentsReady) return;
      const select = agentFilter.querySelector('select'), selected = firstAgent ?? select.value;
      firstAgent = null;
      const ordered = orderNodesBySavedOrder(agents, ordering.ids());
      const fingerprint = JSON.stringify(ordered.map(agent => [agent.id, agent.name, agent.labels?.region_code, agent.region_code, agent.status]));
      if (select.dataset.options !== fingerprint && !select.matches(':open')) {
        select.replaceChildren(select.querySelector('button'), node('option', { value: '' }, '全部节点'),
          ...ordered.map(agent => node('option', { value: agent.id, 'data-status':agent.status }, nodeName(ctx, agent))));
        select.dataset.options = fingerprint;
      }
      if (!select.matches(':open')) {
        select.value = ordered.some(agent => agent.id === selected) ? selected : '';
        monthly.filter(select.value);
        if (selected && !select.value) ctx.preferences?.patch('traffic', { agent: '' });
      }
  }
  async function reload(options = {}) {
    if (options.quiet && poller.waiting()) return false;
    poller.checkDeadline();
    if (pending && !options.fresh) return options.quiet ? pending.catch(() => false) : pending;
    const work = readTraffic(options).finally(() => { if (pending === work) pending = null; });
    pending = work;
    return work;
  }
  async function readTraffic({ quiet = false, initial = false, signal: callerSignal } = {}) {
    readController?.abort(); readController = new AbortController();
    const expected = ++readSequence;
    const signal = AbortSignal.any([ctx.signal, readController.signal, callerSignal].filter(Boolean));
    // Promise.all reports only the first failure. A later denial or longer
    // server cooldown from a sibling read must still take effect.
    function failed(error) {
      if (!ctx.current() || expected !== readSequence || signal.aborted) return;
      poller.defer(error);
      if ([401, 403, 404].includes(error.status)) {
        pollingDenied = true;
        policiesReady = endpointsReady = agentsReady = false;
        poller.stop();
        merged = null;
        delete data.analyticsTrafficSnapshot;
        readController.abort();
        agents.length = policies.length = endpoints.length = 0; byID.clear(); duplicateNames.clear(); monthly.clear();
        if (details?.box.open) details.unavailable();
        if (addQuota) addQuota.disabled = true;
        // A failed authorization check is not an empty picker response. Keep
        // the saved ID until the next successful authorized directory read.
        const select = agentFilter.querySelector('select');
        firstAgent ??= select.value;
        select.replaceChildren(select.querySelector('button'), node('option', { value: '' }, '全部节点'));
        delete select.dataset.options;
        results.update([], false, '流量访问权限已变化，请刷新重试');
      }
    }
    try {
      let canReadNodes = ctx.can('agents.read') && !nodeDirectoryDenied;
      const cached = initial && reusableTrafficSnapshot(data.analyticsTrafficSnapshot, { data, session, canRead: canReadNodes, epoch });
      const publish = () => {
        if (!ctx.current() || signal.aborted || expected !== readSequence) return;
        addQuota && (addQuota.disabled = !policiesReady || !agentsReady || !eligibleAgents(agents).some(agent => ctx.can('traffic.manage', agent)));
        updateAgentFilter();
        const available = policies.length > 0 || endpoints.length > 0 || policiesReady && endpointsReady;
        firstRegion.hidden = available; results.root.hidden = !available;
        if (available) {
          firstRegion.remove();
          failure.remove();
          if (!dragging.active() && !document.querySelector('dialog.a-dialog[open]')) draw();
        }
      };
      // Accept each independent read immediately. Coalesce sibling resolutions
      // from this turn, without holding a successful section for a slow peer.
      let scheduled = false;
      async function publishPartial() {
        if (scheduled) return;
        scheduled = true;
        await Promise.resolve();
        scheduled = false;
        if (!policiesReady || !endpointsReady || !agentsReady) publish();
      }
      for (const order of [ordering, portOrdering]) {
        const before = order.ids();
        void order.load().then(({ ids }) => {
          if (!ctx.current() || signal.aborted || expected !== readSequence) return;
          if (ids.length === before.length && ids.every((id, index) => id === before[index])) return;
          if (order === ordering) updateAgentFilter();
          draw();
        }).catch(() => {});
      }
      // Show the first available section during startup. Once a complete view
      // exists, replace it in one pass, never mixing old and new deployments.
      const progressive = !pollingDenied && !cached && !(policiesReady && endpointsReady && agentsReady);
      const acceptPolicies = page => {
        const received = list(cached || canReadNodes ? page : page.policies);
        if (merged && !samePolicyDeployments(policies, received)) merged = null;
        keepObjects(policies, received, value => value.id);
        policiesReady = true;
        if (!cached && !canReadNodes) acceptAgents(page.agents);
      };
      const read = async (request, accept) => {
        let value;
        try { value = await request; }
        catch (error) { failed(error); throw error; }
        if (progressive && ctx.current() && !signal.aborted && expected === readSequence) {
          accept(value);
          await publishPartial();
        }
        return value;
      };
      let [page, ports, nodes] = await Promise.all(cached ? [cached.policies, cached.endpoints, cached.agents] : [
        read(ctx.api(canReadNodes ? '/traffic-policies' : '/traffic-policies?view=page', { signal }), acceptPolicies),
        read(ctx.api('/traffic-endpoints', { signal }), acceptPorts),
        canReadNodes ? read(metadata.read('/agents?view=picker', { signal }).catch(error => {
          if (error.status !== 403) throw error;
          nodeDirectoryDenied = true;
          return null;
        }), value => { if (value !== null) acceptAgents(value); }) : [],
      ]);
      if (!ctx.current() || signal.aborted || expected !== readSequence) return false;
      if (!cached && canReadNodes && nodes === null) {
        canReadNodes = false;
        page = await read(ctx.api('/traffic-policies?view=page', { signal }), acceptPolicies);
        if (!ctx.current() || signal.aborted || expected !== readSequence) return false;
        nodes = [];
      }
      if (!progressive) {
        acceptPolicies(page);
        acceptPorts(ports);
        if (cached || canReadNodes) acceptAgents(nodes);
      }
      publish();
      if (!ctx.current() || signal.aborted || expected !== readSequence) return false;
      if (!cached) data.analyticsTrafficSnapshot = { data, session, canRead: canReadNodes, epoch, at: Date.now(),
        agents: list(canReadNodes ? nodes : page.agents), policies: list(canReadNodes ? page : page.policies), endpoints: list(ports) };
      if (pollingDenied) { pollingDenied = false; poller.start(); }
      lastError = false;
      if (details?.box.open) {
        const policy = mergedItems().find(item => item.policy?.id === details.policyID)?.policy;
        if (policy) details.update(policy, byID.get(policy.agent_id));
        else details.unavailable();
      }
      return true;
    } catch (error) {
      if (!ctx.current() || expected !== readSequence || error.name === 'AbortError') return false;
      if (!quiet) throw error;
      const message = [401, 403, 404].includes(error.status) ? '流量访问权限已变化' : policiesReady && endpointsReady ? '刷新失败，保留上次数据' : policiesReady || endpointsReady ? '部分数据读取失败，保留已读取的数据' : '流量读取失败，请重试';
      if (!lastError) ctx.announce(`${message}：${error.message}`, 'error');
      lastError = true; return false;
    }
  }
  const poller = createPoller({
    visibleSignal: ctx.signal, coalesce: false,
    run: () => initialRead.ready ? reload({ quiet: true }) : initialRead.load({ background: true }),
    isActive: () => ctx.current() && !pollingDenied && !document.querySelector('dialog.a-dialog[open]:not([data-traffic-details]):not([data-traffic-sync])'),
    delay: () => 2000,
  });
  const stop = () => { readController?.abort(); poller.stop(); };
  ctx.signal.addEventListener('abort', stop, { once: true });
  document.addEventListener('close', () => { if (ctx.current() && !document.querySelector('dialog.a-dialog[open]')) { draw(); poller.start(); } }, { capture: true, signal: ctx.signal });
  async function afterWrite(message) {
    const refreshed = await reload({ quiet: true, fresh: true });
    if (ctx.current()) ctx.announce(refreshed ? message : `${message}，列表刷新失败，请重试。`, refreshed ? '' : 'error');
  }
  function edit(policy = null, endpoint = null) {
    if (!policiesReady || !agentsReady) return;
    const target = policy || endpoint;
    const available = (policy ? [byID.get(policy.agent_id)].filter(Boolean) : eligibleAgents(agents)).filter(agent => ctx.can('traffic.manage', agent));
    if (policy && !trafficPolicyEditable(policy, byID.get(policy.agent_id), ctx.can)) return;
    const agentSelect = resourceField('节点', 'agent_id', target?.agent_id || available[0]?.id || '', { options: available.map(agent => [agent.id, nodeName(ctx, agent)]), disabled: !!policy, required: true });
    for (const option of agentSelect.querySelectorAll('option')) { const state = byID.get(option.value)?.status; if (state) option.dataset.status = state; }
    const engineSelect = field('内核', 'engine', target?.engine || '', { options: [], required: true });
    function engines() {
      const input = engineSelect.querySelector('select'), selected = input.value || target?.engine;
      const agent = byID.get(agentSelect.querySelector('select').value);
      setSelectOptions(input, agent?.capabilities || []);
      input.value = (agent?.capabilities || []).includes(selected) ? selected : agent?.capabilities?.[0] || '';
    }
    agentSelect.addEventListener('change', engines); engines();
    let changed = false;
    const form = ctx.form([
      node('div', { className: 'a-form-grid' }, agentSelect, engineSelect,
        field('端口', 'port', target?.port || '', { type: 'number', autofocus: !policy && !matchMedia('(pointer:coarse)').matches, min: 1, max: 65535, required: true }),
        field('名称', 'name', target?.name || '', { required: true, maxlength: 100 }),
        field('协议', 'protocol', target?.protocol || 'both', { options: [['both', 'TCP + UDP'], ['tcp', 'TCP'], ['udp', 'UDP']] }),
        field('周期', 'cycle', policy?.cycle || 'monthly', { options: [['monthly', '每月'], ['yearly', '每年']] }),
        field('起始日', 'cycle_anchor', dateInputValue(policy?.cycle_anchor || new Date()), { type: 'date', required: true, max: dateInputValue() }),
        field('配额（GiB）', 'limit_gb', policy?.quota_enabled === false ? 0 : (policy?.limit_bytes || 0) / 1024 ** 3, { type: 'number', min: 0, max: 8388607, step: 'any', hint: '填 0 则仅统计流量' })),
      field('超额自动封禁', 'auto_block', policy?.auto_block ?? true, { type:'checkbox', role:'switch' }),
    ], '保存', async (values, element) => {
      const limit = Math.round(Number(values.limit_gb) * 1024 ** 3);
      if (!Number.isSafeInteger(limit) || limit < 0) throw new Error('请输入有效配额。');
      const saved = await ctx.api(policy ? `/traffic-policies/${pathID(policy.id)}` : '/traffic-policies', { method: policy ? 'PUT' : 'POST', body: {
        agent_id: policy?.agent_id || values.agent_id, engine: values.engine, port: Number(values.port), name: values.name.trim(), protocol: values.protocol, cycle: values.cycle,
        cycle_anchor: `${values.cycle_anchor}T00:00:00Z`, limit_bytes: limit, auto_block: element.elements.auto_block.checked,
      } });
      if (!ctx.current() || !box.open) return;
      changed = false; ctx.setDirty(false); box.close();
      await afterWrite('配额已保存');
      // Write responses do not carry list visibility/ownership projections.
      // Only the subsequent authorized collection read updates the table.
      if (ctx.current() && saved.id && !policies.some(value => value.id === saved.id)) ctx.announce('配额已保存，端口成功部署后显示。');
    });
    form.classList.add('a-traffic-edit-form');
    form.addEventListener('input', () => { changed = true; ctx.setDirty(true); });
    form.addEventListener('change', () => { changed = true; ctx.setDirty(true); });
    const box = ctx.dialog(policy ? '编辑端口配额' : '添加端口配额', form, { fixedFooter: true });
    box.onRequestClose = async () => { if (!changed || await ctx.confirm('存在未保存的更改，确定关闭？', '放弃更改')) { changed = false; ctx.setDirty(false); box.close(); } };
    const close = () => box.close();
    ctx.signal.addEventListener('abort', close, { once: true });
    box.addEventListener('close', () => { ctx.setDirty(false); ctx.signal.removeEventListener('abort', close); }, { once: true });
  }
  async function change(policy, control, kind) {
    const options = {
      reset: ['清零并解封', '清零当前周期用量并解除此端口的自动封禁？', '/reset', 'POST', '计数已清零，正在同步 Agent'],
      quota: ['取消配额', '取消配额并解除自动封禁？此端口继续统计流量。', '', 'DELETE', '配额已取消'],
      monitoring: ['删除流量记录', '停止监控并永久删除此端口当前记录和每日历史？', '/monitoring', 'DELETE', '流量记录已删除'],
    }[kind];
    if (!await nodeDialogContext(ctx, byID.get(policy.agent_id) || {id:policy.agent_id, name:policy.agent_id}).confirm(options[1], options[0], {tone:'danger'}) || !ctx.current()) return;
    await ctx.mutate(control, async () => { await ctx.api(`/traffic-policies/${pathID(policy.id)}${options[2]}`, { method: options[3] }); await afterWrite(options[4]); });
  }
  function draw(reset = false) {
    if (details?.box.open || dragging.active() || !policiesReady && !endpointsReady) return;
    const all = allItems();
    results.update(visibleItems(all), reset, all.length ? '没有符合筛选条件的端口' : '暂无已部署端口，成功部署配置后显示流量监控');
  }
  function describePort(item, previous) {
    const value = item.policy || item.endpoint, agent = byID.get(value.agent_id);
    const writable = !!item.policy && trafficPolicyEditable(value, agent, ctx.can);
    const canAdd = !item.policy && !!agent && eligibleAgents([agent]).length > 0 && ctx.can('traffic.manage', agent);
    const sampledAt = value.last_collected_at || value.last_reported_at;
    const rate = number => value.enforcement_available === false ? 0 : trafficRateForDisplay(number, sampledAt, agent?.status);
    const receive = rate(value.receive_bps), send = rate(value.send_bps);
    const status = item.policy ? policyStatus(value, agent) : [policiesReady ? '等待同步' : '正在读取配额…', 'warn'];
    // Retained objects keep actions bound to the latest API fields. Compare
    // only visible state, including rate expiry even if no new sample arrived.
    const signature = [
      value.agent_id, agent?.name, duplicateNames.has(agent?.name), agent?.status, agent?.labels?.region_code, agent?.region_code, regionReadRevision(ctx, agent),
      value.port, value.engine, value.protocol, value.is_current_user, value.owner_name, !!value.share_id,
      status, writable, canAdd, policiesReady, agentsReady, value.quota_enabled, !!value.shared_quota,
    ];
    const counters = [value.limit_bytes, value.used_bytes, value.shared_quota?.limit_bytes, value.shared_quota?.used_bytes,
      value.received_bytes, value.sent_bytes, receive, send];
    const metricsOnly = previous?.value === value && previous.agent === agent && sameReadValue(previous.signature, signature);
    if (metricsOnly && sameReadValue(previous.counters, counters)) return null;
    const controls = () => actions(
      item.policy && button('统计详情', () => { details = trafficDetails(ctx, value, agent, { canManage: policy => trafficPolicyEditable(policy, byID.get(policy.agent_id), ctx.can), change, edit }); }),
      writable && button(value.quota_enabled === false ? '设置配额' : '编辑配额', () => edit(value)),
      canAdd && button('设置配额', () => edit(null, value), { disabled: !policiesReady || !agentsReady }),
      dragHandle(item.key, `端口 ${value.port}`));
    const state = () => statusBadge(...status);
    const identity = () => node('span', {className:'a-record-line'}, nodeName(ctx, agent || { id: value.agent_id, name: value.agent_id, region_code: '' }, duplicateNames),
      !value.is_current_user && muted(value.owner_name || '其他用户'), (value.shared_quota || value.share_id) && muted('共享实例'));
    const cumulative = () => item.policy && value.used_bytes != null && Number.isFinite(Number(value.used_bytes)) ? bytes(value.used_bytes) : '—';
    const quota = (compact = false) => {
      const shared = value.shared_quota, source = shared || value;
      const limit = Number(source.limit_bytes), used = Number(source.used_bytes);
      const limited = item.policy && (shared || value.quota_enabled !== false) && Number.isFinite(limit) && limit > 0;
      const available = limited && source.used_bytes != null && Number.isFinite(used) && used >= 0;
      const percent = available ? used / limit * 100 : 0;
      const formatter = percent >= 10000 ? largeQuotaPercent : quotaPercent;
      const formatted = percent > 0 && percent < 0.1 ? '不足0.1%' : `${formatter.format(percent)}%`;
      const label = shared ? '共享上限' : '上限', usage = '已用';
      const track = metricTrack(percent, available);
      if (available) {
        track.removeAttribute('aria-hidden');
        track.setAttribute('role', 'meter'); track.setAttribute('aria-label', `${label}用量`);
        track.setAttribute('aria-valuemin', '0'); track.setAttribute('aria-valuemax', '100');
        track.setAttribute('aria-valuenow', String(Math.min(100, percent)));
        track.setAttribute('aria-valuetext', `${usage}${formatted}，${bytes(used)} / ${bytes(limit)}`);
      }
      const caption = limited ? `${label} ${bytes(limit)}` : shared ? '共享不限量' : item.policy ? '无上限' : '等待同步';
      const usedText = available ? `${usage}${formatted}` : limited ? '用量待同步' : '';
      const tooltip = [caption, usedText].filter(Boolean).join(' · ');
      if (compact) {
        const compactCaption = node('span', { className: 'a-traffic-quota-caption', title: tooltip },
          muted(available ? formatted : (limited ? '用量待同步' : caption)));
        return node('span', { className: 'a-traffic-quota-line', title: tooltip }, available && track, compactCaption);
      }
      const captions = node('span', { className: 'a-stat-heading', title: tooltip }, muted(caption), muted(usedText));
      return stack(captions, track);
    };
    const transfer = (label, counter, speed) => stack(muted(label), node('b', {}, item.policy ? bytes(value[counter]) : '—'), muted(item.policy ? `${bytes(speed)}/s` : '等待采样'));
    function cardMetrics() {
      const [amount, unit = ''] = cumulative().split('\u00a0');
      return node('div', { className: 'a-stat' },
        muted('总流量'), actions(node('strong', {}, amount), muted(unit)),
        quota(),
        node('div', { className: 'a-probe-network' }, transfer('接收', 'received_bytes', receive), transfer('发送', 'sent_bytes', send)));
    }
    const metricCells = () => [
      node('span', {className:'a-record-line'}, node('strong', {}, cumulative()), quota(true)),
      item.policy ? node('span', {className:'a-record-line', title:`当前 ${bytes(receive)}/s`}, bytes(value.received_bytes)) : '—',
      item.policy ? node('span', {className:'a-record-line', title:`当前 ${bytes(send)}/s`}, bytes(value.sent_bytes)) : '—',
    ];
    return { snapshot: { value, agent, signature, counters }, metricsOnly, cardMetrics, metricCells, card: () => node('article', { className: 'a-card a-probe', 'data-traffic-key': item.key },
      node('div', { className: 'a-probe-head' }, node('div', {},
        node('div', { className: 'a-probe-name' }, nodeRegionFlag(ctx, agent, true), node('h2', {}, agent?.name || value.agent_id)),
        actions(node('b', {}, String(value.port)), muted(`${value.engine} · ${protocolName(value.protocol)}`)),
        !value.is_current_user && muted(value.owner_name || '其他用户'),
        (value.shared_quota || value.share_id) && muted('共享实例')), node('div', {}, state())),
      cardMetrics(),
      node('div', { className: 'a-probe-footer' }, controls())), cells: () => [
      identity(),
      node('span', {className:'a-record-line'}, node('strong', {className:'a-badge'}, String(value.port)), muted(`${value.engine} · ${protocolName(value.protocol)}`)),
      state(),
      ...metricCells(),
      controls(),
    ] };
  }
  // Partial results replace the placeholder before the node and policy reads settle.
  const initialRead = readRegion(ctx, '端口流量', signal => reload({ initial: true, fresh: true, signal }), () => {}, {
    view: () => [firstRegion, results.root], keepFailureOnPoll: true,
    onRetry: () => showPlaceholder(pageSize.element.hidden ? 'cards' : 'list'),
  });
  const advanced = node('div', { className: 'a-filter-fields a-traffic-filters a-compact-filters', hidden: true }, scope, engineFilter, statusFilter);
  const manage = actions();
  manage.hidden = true;
  const addQuota = ctx.can('traffic.manage') && button('添加配额', () => edit(), { tone: 'primary', disabled: true });
  const toolbar = filterbar(node('div', { className: 'a-filter-fields a-traffic-filters' }, agentFilter, search), actions(
    button('更多筛选', event => { advanced.hidden = !advanced.hidden; event.currentTarget.setAttribute('aria-expanded', String(!advanced.hidden)); }, { 'aria-expanded': 'false' }),
    button('管理', event => { manage.hidden = !manage.hidden; event.currentTarget.setAttribute('aria-expanded', String(!manage.hidden)); }, { 'aria-expanded': 'false' }),
    results.tools));
  toolbar.classList.add('a-compact-filters');
  if (addQuota) ctx.pageActions(addQuota);
  manage.append(
    ...(ctx.can('traffic.manage') ? [button('同步配置端口', event => {
      const control = event.currentTarget;
      if (control.disabled) return;
      control.disabled = true;
      const box = trafficSync(ctx, { agentByID: id => byID.get(id), trafficFilter, onSaved: () => reload({ quiet: true, fresh: true }) });
      box.addEventListener('close', () => { control.disabled = false; }, { once: true });
    })] : []),
    ...(ctx.can('traffic.manage') ? [button('批量操作', () => trafficBatch(ctx, policies.filter(trafficFilter()).filter(policy => trafficPolicyEditable(policy, byID.get(policy.agent_id), ctx.can)), id => byID.get(id), () => reload({ quiet: true, fresh: true })))] : []));
  const reset = [...toolbar.querySelectorAll('button')].find(button => button.textContent === '重置');
  reset?.replaceWith(button('重置', () => {
    const defaults = { search: '', scope: 'current', agent: '', engine: '', status: '' };
    for (const root of controls) { const input = root.querySelector('input,select'); input.value = defaults[input.name]; }
    ctx.state.data.analyticsTrafficFilters = currentFilters(); preferenceFields.save(currentFilters()); monthly.filter(''); draw(true);
  }));
  for (const root of controls) root.addEventListener(root === search ? 'input' : 'change', () => { if (root === agentFilter) {firstAgent = null; monthly.filter(agentFilter.querySelector('select').value);} ctx.state.data.analyticsTrafficFilters = currentFilters(); draw(true); });
  const preferenceFields = bindPreferenceFields(ctx, 'traffic', controls, {
    explicit: route.has('agent') ? ['agent'] : [],
    restore: () => { firstAgent = agentFilter.querySelector('select').value; data.analyticsTrafficFilters = currentFilters(); if (agentsReady) updateAgentFilter(); draw(true); },
  });
  const moreToggle = [...toolbar.querySelectorAll('button')].find(control => control.textContent === '更多筛选');
  const manageToggle = [...toolbar.querySelectorAll('button')].find(control => control.textContent === '管理');
  let moreTouched = false, manageTouched = false;
  moreToggle.addEventListener('click', () => { moreTouched = true; ctx.preferences?.patch('traffic', { advanced: !advanced.hidden }); });
  manageToggle.addEventListener('click', () => { manageTouched = true; ctx.preferences?.patch('traffic', { manage: !manage.hidden }); });
  void ctx.preferences?.ready().then(() => {
    if (!ctx.current()) return;
    const saved = ctx.preferences.get('traffic');
    if (!moreTouched && Object.hasOwn(saved, 'advanced')) { advanced.hidden = !saved.advanced; moreToggle.setAttribute('aria-expanded', String(saved.advanced)); }
    if (!manageTouched && Object.hasOwn(saved, 'manage')) { manage.hidden = !saved.manage; manageToggle.setAttribute('aria-expanded', String(saved.manage)); }
    if (saved.view) results.restoreView(saved.view);
  });
  ctx.onRefresh(() => {
    nodeDirectoryDenied = false;
    metadata.retryDenied();
    if (!initialRead.ready) return Promise.all([initialRead.load(), monthly.load()]);
    const finish = beginRead(ctx, '端口流量', results.root);
    return Promise.all([reload({quiet:true}).finally(finish), monthly.load()]);
  });
  const firstTable = loadingTable(['节点 / 归属', '端口 / 协议', '状态', '总流量', '接收', '发送', '操作'], '端口流量');
  const firstRegion = node('div', {className:'a-traffic-results a-traffic-placeholder'});
  const failure = section(null, [empty('端口流量读取失败'), initialRead.element]);
  failure.classList.add('a-traffic-failure');
  function showPlaceholder(view) {
    if (view === 'list') firstRegion.replaceChildren(section(null, firstTable));
    else firstRegion.replaceChildren(node('div', {className:'a-probe-grid', 'data-read-placeholder':''},
      Array.from({length:4}, () => section(null, skeletonBlock(5)))));
  }
  showPlaceholder(savedView);
  results.root.hidden = true;
  const content = stack(monthly.page, toolbar, advanced, manage, pageSize.status, failure, firstRegion, results.root);
  void monthly.load();
  void initialRead.load().finally(() => { if (ctx.current()) poller.start(); });
  content.classList.add('a-traffic-page');
  return content;
}

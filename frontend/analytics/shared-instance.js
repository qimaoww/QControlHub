import { createServiceActionGuard } from '../modules/agent-service-state.js';
import { coreInstallBlockReason } from '../modules/core-install-state.js';
import { sharedConfigPresentation, sharedInstancePresentation } from '../modules/shared-instance-model.js';
import { sharedAddresses } from './shared-addresses.js';
import { sharedInstanceLogs, sharedInboundRows, sharedInboundTable, sharedVersionLabel } from './shared-instance-view.js';
import { sharedPortsLabel } from '../modules/user-model.js';
import { compactDate } from './appearance.js';
import { nodeName } from './node-region.js';
import { proxyIngressLabel } from './proxy-ingresses.js';
import { binaryBytes as bytes } from './node-telemetry.js';
import { status, actionName, taskDetail } from './operations.js';
import { beginRead, readRegion, skeletonBlock } from './loading.js';
import { patch, poll } from './live-dom.js';
import { actions, button, empty, icon, link, list, muted, node, pathID, section, stack, statusBadge } from './ui.js';

export function sharedInstancePage(ctx, id) {
  const overview = section('本人共享实例', node('div', {className:'a-card-body a-instance-facts'},
    skeletonBlock(), skeletonBlock(), skeletonBlock()));
  overview.dataset.readPlaceholder = '';
  const host = stack(overview);
  const page = stack(host);
  page.classList.add('a-shared-page');
  const guard = createServiceActionGuard(ctx.can);
  const saves = new Map(),
    busy = new Set();
  let current = null,
    owner = null;
  const logs = ctx.can('core-logs.read') ? sharedInstanceLogs(ctx, id, () => current) : null;
  const engines = (agent) => list(agent.capabilities);
  const scope = (a, e) => JSON.stringify([a.id, a.shared_allocation.id, e, a.runtime?.[e]?.instance?.id]);
  const grantURL = (grant) => grant.id ? '#my-quota?share=' + pathID(grant.id) : '#my-quota';
  const detail = () => link('授权明细', grantURL(current.shared_allocation));
  function fact(title, value) {
    return node('div',{className:'nm-grant-fact'},muted(title), node('strong', {}, value));
  }
  function allocation(agent) {
    const grant = agent.shared_allocation, used = grant.used_bytes, limit = grant.limit_bytes;
    const percentage = limit > 0 && Number.isFinite(used) ? Math.round(used / limit * 1000) / 10 : null;
    const capacity = value => bytes(value).replace(' ', '\u00a0');
    const amount = `${capacity(used)} / ${limit ? capacity(limit) : '不限量'}`;
    const singleEngine = engines(agent).length === 1 ? engines(agent)[0] : null;
    const state = singleEngine && sharedInstancePresentation(agent,singleEngine);
    return node('header', {className:'a-card a-shared-instance-overview'},
      node('div', {className:'a-card-head'}, actions(node('h2', {}, nodeName(ctx,agent), ' · 共享实例'),
        state && statusBadge(state.label + ' · ' + singleEngine, state.tone)),
        singleEngine ? engineControls(agent,singleEngine) : detail()),
      node('div', {className:'a-card-body a-instance-facts'},
        sharedAddresses(agent),
        node('div', {className:'a-stack a-instance-facts-meta'}, fact('本人端口', sharedPortsLabel(grant.ports)),
          fact('托管入口', proxyIngressLabel(grant)),
          fact('所有者', grant.owner_username || (owner && owner.grant === grant.id && owner.name) || '—')),
        node('div', {className:'a-stack a-instance-facts-quota'},
          fact('已用 / 总额度', percentage == null ? amount : `${amount}（${percentage}%）`),
          percentage != null && node('progress', {value:Math.min(used,limit), max:limit, 'aria-label':'共享流量用量'}),
          singleEngine && detail())));
  }
  function isBlocked(agent, engine, action) {
    if (!engines(agent).includes(engine)) return true;
    if (action === 'install') return !!coreInstallBlockReason(agent, engine, ctx.can);
    const runtime = agent.runtime?.[engine] || {};
    return guard(action, agent.status === 'online', runtime.installed, runtime.service_status, agent, engine);
  }
  async function loadAgent(signal) {
    const agents = list(await ctx.api(`/agents?view=detail&agent_id=${encodeURIComponent(id)}`, { signal }));
    const agent = agents.find((a) => a.id === id && a.can_manage === false && a.shared_allocation?.enabled);
    if (!agent) throw Object.assign(new Error('当前账号无法查看此共享实例。'), { status: 403 });
    return agent;
  }
  async function operate(engine, action) {
    if (!current || busy.has(engine) || isBlocked(current, engine, action)) return;
    const expected = scope(current, engine);
    busy.add(engine);
    draw();
    try {
      const label = action === 'install' ? '准备内核' : actionName(action);
      const consequence = {
        install: '仅准备缺少的稳定版，已安装的内核会复用。',
        stop: '当前实例的连接将中断。',
        restart: '重启期间当前实例的连接会短暂中断。',
        start: '使用本人实例已部署的配置启动。',
      }[action];
      if (
        action !== 'status' &&
        !(await ctx.confirm(
          consequence,
          label,
          { tone: action === 'stop' ? 'danger' : undefined, facts: [['节点', nodeName(ctx, current)], ['内核', engine + ' · 仅本人共享实例']] },
        ))
      )
        return;
      const latest = await loadAgent(ctx.signal);
      if (!ctx.current()) return;
      if (expected !== scope(latest, engine) || isBlocked(latest, engine, action))
        throw new Error('实例或授权已变化，请重新核对。');
      const task = await ctx.api('/tasks', {
        method: 'POST',
        body: {
          agent_id: id,
          engine,
          action,
          expected_instance_id: latest.shared_allocation.id || latest.runtime?.[engine]?.instance?.id,
          ...(action === 'install' ? { core_version: 'stable' } : {}),
        },
      });
      if (ctx.current()) {
        ctx.announce('任务已提交');
        if (ctx.can('tasks.read')) await taskDetail(ctx, task.id, { targetAgent: latest });
      }
    } finally {
      busy.delete(engine);
      if (ctx.current()) await read.load();
    }
  }
  function engineControls(agent, engine) {
    const runtime = agent.runtime?.[engine] || {};
    const operateButton = (action) =>
      button(
        action === 'install' ? '准备内核' : action === 'status' ? '查询状态' : actionName(action),
        (event) => void ctx.mutate(event.currentTarget, () => operate(engine, action)),
        { disabled: busy.has(engine) || isBlocked(agent, engine, action) },
      );
    const edit =
      ctx.can('agent-config.read') &&
      link(
        '实时配置',
        `#live-config?agent=${pathID(agent.id)}&engine=${pathID(engine)}`,
        'primary',
      );
    const serviceActions = runtime.installed === false
      ? [operateButton('install')]
      : ['status', 'start', 'stop', 'restart'].map(operateButton);
    const serviceGroup = node('div', { className: 'a-instance-service-group', role: 'group', 'aria-label': '实例服务操作' }, ...serviceActions);
    return node('div', { className: 'a-instance-controls' }, serviceGroup, edit);
  }
  function engineCard(agent, engine) {
    const runtime = agent.runtime?.[engine] || {},
      instance = runtime.instance;
    const state = sharedInstancePresentation(agent, engine),
      config = sharedConfigPresentation(agent, engine);
    const record = saves.get(engine);
    const configTone = config.tone === 'running' ? 'ok' : config.tone === 'pending' ? 'warn' : '';
    const card = section(
      actions(icon('cpu'), engine),
      node(
        'div',
        { className: 'a-card-body a-stack' },
        node(
          'div',
          { className: 'a-instance-meta' },
          muted(
            '安装状态 · ' +
              (runtime.installed === true ? '已安装' : runtime.installed === false ? '未安装' : '待核实'),
          ),
          runtime.installed !== false && state.version && statusBadge(sharedVersionLabel(state), configTone),
        ),
        runtime.installed !== false &&
          node(
            'div',
            { className: 'a-instance-dates' },
            fact(
              '上次部署',
              instance?.deployed_at
                ? compactDate(instance.deployed_at)
                : instance?.deployed_version
                  ? '时间未知'
                  : '尚无部署记录',
            ),
            fact(
              '最新保存',
              record?.at
                ? compactDate(record.at)
                : record?.verified && !record.hasConfig
                  ? '尚未保存'
                  : '待核实',
            ),
          ),
        runtime.installed !== false && state.reason &&
          node('p', { className: 'a-instance-note is-warn' }, state.reason),
        ctx.can('agent-config.read') && sharedInboundTable(ctx, agent, engine, record),
        engines(agent).length > 1 && engineControls(agent, engine),
      ),
      engines(agent).length > 1 && statusBadge(state.label, state.tone),
    );
    card.dataset.refreshKey = engine;
    return card;
  }
  function draw() {
    if (!current || !ctx.current()) return;
    const a = current,
      g = a.shared_allocation,
      cores = engines(a);
    const recent = cores.map((engine) => a.runtime?.[engine]?.instance?.operation).filter(Boolean);
    const result = stack(
      node('div', {className:'a-instance-layout a-instance-workspace'}, allocation(a),
        node('div', {className:'a-stack a-instance-engines'}, cores.length ? cores.map(engine => engineCard(a,engine)) : empty('暂无可用内核'))),
      recent.length > 0 &&
        section(
          '最近操作',
          stack(
            recent.map((t) =>
              node('div',{className:'nm-recent-action'},
                node('strong',{},actionName(t.action)),
                muted(t.engine),
                status(t.status),
                muted(compactDate(t.created_at)),
                ctx.can('tasks.read') && button('查看回执', () => taskDetail(ctx, t.id, { targetAgent: a })),
              ),
            ),
          ),
        ),
    );
    patch(host, result);
  }
  async function readOwner(grant) {
    if (grant.owner_username || owner?.grant === grant.id) return;
    const request = { grant: grant.id };
    owner = request;
    try {
      const access = await ctx.api('/agent-access');
      if (owner !== request || !ctx.current() || current?.shared_allocation.id !== grant.id) return;
      const share = list(access.shares).find((item) => item.id === grant.id && item.agent_id === id);
      if (share) {
        request.name = share.owner_username || '管理员';
        draw();
      }
    } catch {
      if (owner === request) owner = null;
    }
  }
  function clearSaves() {
    for (const slot of saves.values()) slot.controller?.abort();
    saves.clear();
  }
  function savedTimes(agent, {background}) {
    const requests = [];
    if (!ctx.can('agent-config.read')) {
      clearSaves();
      draw();
      return;
    }
    for (const engine of engines(agent)) {
      const inst = agent.runtime?.[engine]?.instance;
      const key = JSON.stringify([scope(agent, engine), agent.shared_allocation.revision, inst?.saved_config_id, inst?.saved_version]);
      const prior = saves.get(engine);
      if (prior?.key === key && (prior.controller || !prior.error)) continue;
      prior?.controller?.abort();
      // Polls keep the last outcome on screen, including an unavailable state.
      const slot = {key, controller:new AbortController(), loading:!background};
      if (background && prior?.key === key) slot.error = prior.error;
      saves.set(engine, slot);
      requests.push({engine, slot});
    }
    draw();
    for (const {engine, slot} of requests) void readInbounds(agent, engine, slot, background);
  }
  async function readInbounds(agent, engine, slot, background) {
    const signal = AbortSignal.any([ctx.signal, slot.controller.signal]);
    const table = host.querySelector(`.a-instance-engines [data-refresh-key="${CSS.escape(engine)}"] [data-reading-table]`);
    const finish = beginRead(ctx, engine + ' 授权入站', table, {background, signal});
    try {
      const workspace = await ctx.api(`/agents/${pathID(id)}/configs/${pathID(engine)}/workspace`, {signal});
      if (!ctx.current() || signal.aborted || saves.get(engine) !== slot) return;
      const owner = workspace.agent;
      if (owner?.id !== agent.id || owner.can_manage !== false || owner.shared_allocation?.id !== agent.shared_allocation.id || owner.shared_allocation.enabled === false) {
        slot.error = '入站状态未核实';
      } else {
        Object.assign(slot, {verified:true, error:null, at:workspace.config?.updated_at,
          hasConfig:!!workspace.config, inbounds:sharedInboundRows(workspace)});
      }
    } catch (error) {
      if (!ctx.current() || signal.aborted || saves.get(engine) !== slot) return;
      slot.error = error.message;
      if (!background) ctx.announce(error.message, 'error');
    } finally {
      finish();
    }
    slot.controller = null;
    slot.loading = false;
    draw();
  }
  const read = readRegion(
    ctx,
    '本人共享实例',
    loadAgent,
    (agent, options) => {
      if (current?.shared_allocation.id !== agent.shared_allocation.id || current?.shared_allocation.revision !== agent.shared_allocation.revision ||
          engines(agent).join() !== (current ? engines(current).join() : '')) {
        clearSaves(); logs?.reset();
      }
      current = agent;
      savedTimes(agent, options);
      void readOwner(agent.shared_allocation);
      if (logs) { logs.element.hidden = !agent.shared_allocation.id; void logs.load(options); }
    },
    {
      clear() {
        current = null;
        owner = null;
        if (logs) { logs.reset(); logs.element.hidden = true; }
        clearSaves();
        host.replaceChildren();
      },
      view: host,
    },
  );
  page.prepend(read.element);
  if (logs) { logs.element.hidden = true; page.append(logs.element); }
  void read.load();
  ctx.onRefresh(read.load);
  poll(ctx, () => read.load({background:true}), 5000);
  return page;
}

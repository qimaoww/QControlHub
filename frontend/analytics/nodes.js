import { nodeProxyManager } from './node-proxies.js';
import { bindPreferenceFields } from "./preferences.js";
import { pageSizePreference, recordPages, pageNavigation } from './page-size.js';
import { managedCoreBlockReason } from "../modules/managed-core-state.js";
import { skeletonBlock, readRegion, loadingTable, dialogContext } from "./loading.js";
import { createNodeOrderSync, orderNodesBySavedOrder } from "../modules/node-order.js";
import { accountStorage } from "../modules/account-storage.js";
import { nodeTimeZone } from "./node-time-zone.js";
import { compactAddresses, nodeAddress } from './node-address.js';
import { openNodeBatch } from "./node-batch.js";
import { bindNodeOrdering } from "./node-ordering.js";
import { patch, poll } from "./live-dom.js";
import { duplicateNodeNames, nodeRegion, nodeRegionFields, nodeRegionFlag, regionReadRevision, retryRegionFlag, nodeName, nodeDialogContext } from './node-region.js';
import { nodeMetrics } from './node-metrics.js';
import { telemetryStore, binaryBytes as bytes } from './node-telemetry.js';
import { nodeMonitor } from './node-monitor.js';
import { nodeDeleteControl } from './node-delete.js';
import { summaryStrip } from './summary-strip.js';
import { publicAddressRows, manualConnectionAddressNote } from '../modules/agent-address-model.js';
import { geoRegionDetails } from '../modules/region-model.js';
import { coreInstallBlockReason } from '../modules/core-install-state.js';
import { coreSourceForInstall } from '../modules/core-install-source.js';
import { formatCoreVersion } from '../modules/core-version.js';
import { createServiceActionGuard } from '../modules/agent-service-state.js';
import { enrollmentInstallCommand } from '../modules/enrollment-command.js';
import { formatSharedPorts } from '../modules/user-model.js';
import { sharedVersionLabel } from './shared-instance-view.js';
import { sharedInstancePresentation } from '../modules/shared-instance-model.js';
import { copyText, node, icon, button, dragHandle, actions, stack, grid, section, table, field, code, badge, statusBadge, muted, notice, link, pathID, list } from './ui.js';
import { date, status, actionName, taskDetail } from './operations.js';

const engineIDs = ['mihomo', 'xray', 'sing-box', 'ss-rust'];
const taskTerminal = task => ['succeeded', 'failed', 'canceled'].includes(task.status);
const addressRows = agent => publicAddressRows(agent.metrics || {}, agent.labels || {}, agent.features || [], agent.node_ips);
export async function nodesPage(context) {
  const instance = new URLSearchParams(location.hash.split('?')[1]).get('instance');
  if (instance) return (await import('./shared-instance.js')).sharedInstancePage(context,instance);
  const ctx = {...context, confirm:(message,label,options) => context.confirm(message,label,{surface:'a-node-sheet a-confirm-sheet',glyph:'server',...options})};
  const pageContext = ctx;
  const ordering = createNodeOrderSync((path, options = {}) => ctx.api(path, { ...options, body: options.body ? JSON.parse(options.body) : undefined }), accountStorage, ctx.current);
  let agents = [], preference = null, loaded = false;
  let loadSequence = 0, renderSignature;
  let detailTarget, detailSequence = 0;
  let rowSignatures = new Map(), duplicateNames = new Set();
  const dialogUpdates = new Set();
  const actionBusy = new Set();
  const uninstallTasks = ctx.state.data.coreUninstallTasks ||= {};
  const coreKey = (agent, engine) => `${agent.id}:${engine}`;
  let dismissRefreshError;

  const canManage = agent => ctx.can('agents.manage', agent) && agent.can_manage !== false;
  const guard = createServiceActionGuard(ctx.can);
  const search = field('搜索节点', 'search', '', { type: 'search', placeholder: '名称、节点 ID 或 IP' });
  search.prepend(icon('search'));
  const results = node('div', {className:'a-node-results'});
  let filter = 'all';
  const history = telemetryStore(ctx, () => {
    if (view === 'cards') {
      monitor.sync(visiblePlots, plotAgents);
      hydrateVisible();
    } else {
      rowSignatures.delete(expandedID);
      draw(true);
    }
  });
  const monitor = nodeMonitor(ctx,{regionFlag,addresses,dragControl,settings:readSettings,history,canManage,peers:()=>duplicateNames,
    expanded:()=>expandedID, toggle:toggleDetails,
    openHistory:a=>nodeMetrics(nodeDialogContext(ctx,a),a)});
  const visiblePlots = new Set();
  let plotAgents = new Map();
  const chartObserver = new IntersectionObserver(entries=>{
    if (!ctx.current()) return;
    for (const {target, isIntersecting} of entries) {
      if (isIntersecting && observedPlots.has(target)) visiblePlots.add(target);
      else visiblePlots.delete(target);
    }
    monitor.sync(visiblePlots, plotAgents);
    hydrateVisible();
  });
  // Keyboard focus can reach a graph before its first intersection callback.
  function activatePlot(event) {
    const plot = event.target.closest('qch-telemetry');
    if (plot && !visiblePlots.has(plot)) monitor.sync([plot], plotAgents);
  }
  results.addEventListener('focusin', activatePlot, {signal:ctx.signal});
  results.addEventListener('pointerdown', activatePlot, {capture:true, signal:ctx.signal});
  function hydrateVisible(){history.hydrate([...visiblePlots].filter(el=>el.isConnected).map(el=>el.dataset.plotAgent));}
  let observedPlots=new Set();
  function syncPlots(){
    const current=new Set(results.querySelectorAll('qch-telemetry'));
    for(const el of observedPlots)if(!current.has(el)){chartObserver.unobserve(el);visiblePlots.delete(el);}
    for(const el of current)if(!observedPlots.has(el))chartObserver.observe(el);
    observedPlots = current;
    plotAgents = new Map(agents.map(agent => [agent.id, agent]));
    monitor.sync(visiblePlots, plotAgents);
    hydrateVisible();
  }
  ctx.signal.addEventListener('abort',()=>chartObserver.disconnect(),{once:true});
  const phone = matchMedia('(max-width:40rem), (max-width:56rem) and (max-height:32rem) and (orientation:landscape)');
  const wideList = matchMedia('(min-width:56.01rem)');
  const shortLandscape = matchMedia('(max-width:56rem) and (max-height:32rem) and (orientation:landscape)');
  let expandedID = '';
  let returnScroll = 0, controlsReady = false;
  let resume = window.history.state?.phoneNodeList;
  if (!ctx.session?.username || resume?.account !== ctx.session.username) resume=null;
  function toggleDetails(agent) {
    const scroll = phone.matches && view === 'list' && results.querySelector('.a-table-scroll');
    const closing = expandedID === agent.id;
    if (scroll && !closing) returnScroll = scroll.scrollTop;
    expandedID = closing ? '' : agent.id;
    renderSignature = undefined; draw(true);
    if (!scroll) return;
    const row = results.querySelector(`tr[data-refresh-key="${CSS.escape(agent.id)}"]`);
    if (closing) {
      scroll.scrollTop = returnScroll;
      row?.querySelector('.a-node-expand')?.focus({preventScroll:true});
    } else if (row?.nextElementSibling?.getBoundingClientRect().bottom > scroll.getBoundingClientRect().bottom) {
      const header = scroll.querySelector('thead').getBoundingClientRect().height;
      scroll.scrollTop += row.getBoundingClientRect().top - scroll.getBoundingClientRect().top - header;
    }
  }
  const stats = summaryStrip([['all','全部'], ['online','在线','ok'], ['offline','离线','bad']], value => {
    filter = value;
    paging.setPage(1);
  });
  stats.element.setAttribute('aria-label', '节点状态');
  bindPreferenceFields(ctx, 'nodes', [search], { restore: () => draw(true) });
  const dragging = bindNodeOrdering(ctx, results, {
    enabled: () => true,
    order: () => shownAgents().map(agent => agent.id), save: ids => ordering.save(ids),
    // Preview reorders the live DOM before a save. On cancellation the model
    // is unchanged, but the displayed order must still be reconciled.
    redraw: () => { renderSignature = undefined; draw(true); },
  });
  let view = 'cards', controlsLayout;
  const paging = recordPages(() => draw(true));
  const pageSize = pageSizePreference(ctx, 'nodes', size => paging.setSize(size));
  const navigation = pageNavigation(paging);
  const sizeFooter = node('div',{className:'a-node-size-footer'});
  const desktopSize = node('div', {className:'a-node-toolbar-size'});
  const compactList = matchMedia('(max-width:40rem)');
  function placeSize() { (compactList.matches ? sizeFooter : desktopSize).append(pageSize.element); }
  compactList.addEventListener('change',placeSize,{signal:ctx.signal});placeSize();
  const pages = navigation.element;
  let batchBox;
  const cardToggle = button('卡片',event=>void ctx.mutate(event.currentTarget,()=>setView('cards')),{glyph:'grid'});
  const listToggle = button('列表',event=>void ctx.mutate(event.currentTarget,()=>setView('list')),{glyph:'list'});
  const batchToggle = ctx.can('tasks.execute') && button('批量操作', batch, {glyph:'checklist'});
  async function setView(value) {
    if (!preference) return;
    if (value === view) return;
    cardToggle.disabled = listToggle.disabled = true;
    try {
      const saved = await ctx.api('/preferences/node-view', { method: 'PUT', body: { view: value, revision: preference.revision } });
      if (!ctx.current()) return;
      preference = saved; view = saved.view; draw();
    } catch (error) {
      if (error.status === 409) {
        const latest = await ctx.api('/preferences/node-view');
        if (!ctx.current()) return;
        preference = latest; view = latest.view; draw();
      }
      throw error;
    } finally {
      if (ctx.current()) cardToggle.disabled = listToggle.disabled = false;
    }
  }
  search.addEventListener('input', () => paging.setPage(1));
  const shownAgents = () => {
    const query = search.querySelector('input').value.trim().toLowerCase();
    const ordered = orderNodesBySavedOrder(agents, ordering.ids());
    return ordered.filter(agent => (filter==='all' || agent.status===filter) && (!query ||
      [agent.name, agent.id, ...addressRows(agent).map(row => row.value)].some(value => String(value || '').toLowerCase().includes(query))));
  };
  function dragControl(agent) { return dragHandle(agent.id, agent.name); }
  function regionFlag(agent) {
    const region = geoRegionDetails(agent.labels?.region_code) || geoRegionDetails(agent.region_code);
    const flag = nodeRegionFlag(ctx, agent);
    if (!canManage(agent)) { flag.title = region?.name || '国家／地区未知'; return flag; }
    const trigger = button('', () => chooseRegion(agent), { className: 'a-region-trigger', 'aria-label': `选择国家／地区：${agent.name}`, 'aria-haspopup': 'dialog', title: `${region?.name || '国家／地区未知'} · 选择国家／地区` });
    trigger.append(flag); return trigger;
  }
  function chooseRegion(agent) {
    if (!canManage(agent)) return;
    return nodeRegion(nodeDialogContext(ctx, agent), agent, async code => {
      agent.labels = { ...(agent.labels || {}) };
      if (code) agent.labels.region_code = code; else { delete agent.labels.region_code; agent.region_code = ''; }
      draw();
      try { await load(); }
      catch (error) { if (ctx.current() && error.name !== 'AbortError') ctx.announce(`国家／地区已保存，节点刷新失败。\n${error.message}`, 'error'); }
    });
  }
  let hideAddresses = false;
  const pendingCopies = new Set();

  function addresses(agent) {
    const rows = addressRows(agent).filter(row => row.ok);
    const note = manualConnectionAddressNote(agent.labels);
    const bar = node('div', {className:'nm-endpoint', role:'group', 'aria-label':'公网 IP',
      'data-ip-stack':rows.some(row => row.cls !== rows[0].cls) ? 'dual' : rows[0]?.cls || 'none',
      title: note ? (hideAddresses ? '手动连接地址已隐藏' : note) : undefined,
      onclick:event => event.stopPropagation(), onpointerdown:event => event.stopPropagation()});
    if (!rows.length) bar.append(muted('暂无公网 IP'));
    const addressButton = (row, index) => {
      const visible = !hideAddresses ? row.value : row.cls === 'v6'
        ? row.value.split(':').slice(0,2).join(':').replace(/:+$/,'')+'::****'
        : row.value.split('.').slice(0,2).join('.')+'.*.*';
      const key = JSON.stringify([agent.id,row.cls,row.value]);
      const copy = async event => {
        event.stopPropagation();
        if (dragging.active() || pendingCopies.has(key) || (event.detail && window.getSelection()?.toString().trim())) return;
        pendingCopies.add(key);
        try {
          await copyText(row.value,ctx.current);
          if (ctx.current()) ctx.announce(row.label+' 已复制');
        } catch {
          if (ctx.current()) ctx.announce('复制失败，请重试。','error');
        } finally { pendingCopies.delete(key); }
      };
      return node('button',{type:'button',className:'nm-endpoint-value','data-ip-family':row.cls,'data-refresh-key':row.cls + (index ?? ''),
        title:`${visible} · 点击复制`, 'aria-label':`${row.label} ${visible}，点击复制`, onclick:copy},
        node('span',{className:'nm-ip-label'},row.label),
        node('span',{className:'nm-ip-value',dir:'ltr'},visible));
    };
    const { primary, more } = compactAddresses('monitor:' + agent.id, rows, addressButton);
    bar.append(...primary.map(row => addressButton(row)));
    if (more) {
      bar.classList.add('nm-ip-summary');
      bar.append(more);
    }
    return bar;
  }

  function replaceAgent(current, next) {
    for (const key of Object.keys(current)) if (!(key in next)) delete current[key];
    return Object.assign(current, next);
  }
  async function readDetail(id) {
    const rows = list(await ctx.api(`/agents?view=detail&agent_id=${encodeURIComponent(id)}`));
    return rows.find(row => row.id === id);
  }
  function clearFleet() {
    ++loadSequence;
    ++detailSequence;
    detailTarget = null;
    agents = [];
    history.observe([]);
    draw(true);
    dialogUpdates.forEach(update => update());
  }
  async function withDetails(read, apply) {
    const sequence = ++detailSequence;
    try {
      const value = await read();
      if (ctx.current() && sequence === detailSequence) await apply(value);
    } catch (error) {
      if (!ctx.current() || sequence !== detailSequence || error.name === 'AbortError') return;
      if ([401,403].includes(error.status)) clearFleet();
      failedRefresh(error);
    }
  }
  function readSettings(agent) {
    if (!agents.includes(agent)) return;
    return withDetails(() => readDetail(agent.id), async detail => {
      if (!agents.includes(agent)) return;
      if (!detail || agent.can_manage !== detail.can_manage) {
        agents = agents.filter(row => row !== agent);
        history.observe(agents);
        draw(true);
        await load();
        return;
      }
      // Invalidate any earlier monitor-only read before handing off the object.
      ++loadSequence;
      detailTarget = replaceAgent(agent, detail);
      settings(detailTarget);
    });
  }
  async function load() {
    const sequence = ++loadSequence;
    if (!dialogUpdates.size) detailTarget = null;
    const selected = detailTarget;
    let received, detailError;
    if (ctx.can('tasks.read') && Object.keys(uninstallTasks).length) void Promise.all(Object.entries(uninstallTasks).map(async ([key, id]) => {
      try { return [key, id, await ctx.api(`/tasks/${pathID(id)}?view=status`)]; }
      catch { return [key, id, null]; }
    })).then(states => {
      if (!ctx.current() || sequence !== loadSequence) return;
      for (const [key, id, task] of states) if (task && taskTerminal(task) && uninstallTasks[key] === id) delete uninstallTasks[key];
      if (loaded) { draw(true); dialogUpdates.forEach(update => update()); }
    });
    try {
      const [snapshot, target] = await Promise.allSettled([ctx.api('/agents?view=monitor'), selected && readDetail(selected.id)]);
      if (!ctx.current() || sequence !== loadSequence) return;
      if (target.status === 'rejected' && [401,403,404].includes(target.reason.status)) throw target.reason;
      if (snapshot.status === 'rejected') {
        if (selected && target.status === 'fulfilled' && (!target.value || target.value.can_manage !== selected.can_manage)) {
          agents = agents.filter(agent => agent !== selected);
          history.observe(agents);
          draw(true);
          dialogUpdates.forEach(update => update());
        }
        throw snapshot.reason;
      }
      received = list(snapshot.value);
      if (selected && dialogUpdates.size) {
        // A failed detail read must not hide revocations in the fleet read.
        const index = received.findIndex(row => row.id === selected.id);
        if (index >= 0) {
          const detail = target.status === 'rejected' ? selected : target.value;
          if (!detail || received[index].can_manage !== detail.can_manage) received.splice(index, 1);
          else received[index] = detail;
          if (target.status === 'rejected') detailError = target.reason;
        }
      }
    }
    catch (error) {
      if ([401,403,404].includes(error.status) && ctx.current() && sequence === loadSequence) {
        clearFleet();
      }
      throw error;
    }
    if (!ctx.current() || sequence !== loadSequence) return;
    const existing = new Map(agents.map(agent => [agent.id, agent]));
    loaded = true;
    agents = received.map(agent => existing.has(agent.id) ? replaceAgent(existing.get(agent.id), agent) : agent);
    history.observe(agents);
    draw(true);
    dialogUpdates.forEach(update => update());
    if (detailError) throw detailError;
    dismissRefreshError?.();
    dismissRefreshError = undefined;
  }
  async function submit(agent, engine, action, extra = {}) {
    const task = await ctx.api('/tasks', { method: 'POST', body: { agent_id: agent.id, engine, action, ...extra } });
    if (!ctx.current()) return;
    ctx.announce('任务已提交');
    if (action === 'uninstall' && ctx.can('tasks.read') && !taskTerminal(task)) {
      uninstallTasks[coreKey(agent, engine)] = task.id;
      dialogUpdates.forEach(update => update());
    }
    if (ctx.can('tasks.read')) await taskDetail(ctx, task.id);
    return task;
  }
  function draw(live = false) {
    if (dragging.active()) return;
    if (!controlsReady) return;
    placeControls();
    if (!loaded) return;
    const online = agents.filter(a=>a.status==='online').length;
    const offline = agents.filter(a=>a.status==='offline').length;
    stats.update({all:agents.length, online, offline}, filter);
    const all = shownAgents();
    const shown = view === 'list' ? paging.slice(all) : all;
    const returning = loaded && preference && phone.matches && view==='list' && resume;
    if (returning) {
      resume=null;
      if (shown.some(agent=>agent.id===returning.id)) {
        expandedID=returning.id;returnScroll=returning.anchor;
        requestAnimationFrame(()=>{
          if (!ctx.current()) return;
          const scroller=results.querySelector('.a-table-scroll');
          if (scroller) scroller.scrollTop=returning.scroll;
          results.querySelector(`tr[data-refresh-key="${CSS.escape(returning.id)}"] .a-node-expand`)?.focus({preventScroll:true});
        });
      }
      const {phoneNodeList,...rest}=window.history.state || {};
      window.history.replaceState(rest,'');
    }
    pageSize.element.toggleAttribute('hidden', view !== 'list');
    navigation.update(view === 'list' && paging.last > 1);
    if (cardToggle.getAttribute('aria-pressed') !== String(view === 'cards')) {
      cardToggle.setAttribute('aria-pressed', String(view === 'cards'));
      listToggle.setAttribute('aria-pressed', String(view === 'list'));
    }
    // Reconcile the list structure only on a page, order, permission or layout
    // change. Otherwise build controls only for changed rows in the viewport.
    const cards = view === 'cards';
    const signature = JSON.stringify([view, controlsLayout, wideList.matches, Boolean(agents.length), expandedID,
      hideAddresses, ctx.can('agents.read'), ctx.can('agent-config.read'), ctx.can('metrics.read'), shown.map(a => a.id)]);
    duplicateNames = duplicateNodeNames(agents);
    const next = new Map();
    const changed = [];
    const stableCards = cards && signature === renderSignature ? results.firstElementChild?.children : null;
    for (const [index, agent] of shown.entries()) {
      const key = JSON.stringify([monitor.signature(agent,cards),addressRows(agent),manualConnectionAddressNote(agent.labels),regionReadRevision(ctx, agent)]);
      if (rowSignatures.get(agent.id) !== key) changed.push(agent);
      else if (stableCards) monitor.syncSeen(stableCards[index], agent);
      next.set(agent.id,key);
    }
    if (renderSignature !== signature) {
      if (!shown.length) {
        results.replaceChildren(node('p',{className:'a-empty'},agents.length?'没有符合条件的节点':'暂无节点，添加 QAgent 后显示资源状态'));
      } else {
        const fresh = cards ? node('div',{className:'nm-grid'},shown.map(monitor.card)) : monitor.table(shown);
        if (results.firstElementChild?.className === fresh.className) patch(results.firstElementChild,fresh);
        else results.replaceChildren(fresh);
      }
    } else if (changed.length) {
      const rows = results.querySelectorAll(cards ? '.nm-grid > article' : 'tbody > tr.nm-row');
      const byID = new Map([...rows].map(row => [cards ? row.dataset.agentId : row.dataset.refreshKey,row]));
      for (const agent of changed) {
        const row = byID.get(agent.id);
        if (cards) patch(row,monitor.card(agent));
        else {
          const [head,detail] = monitor.listRows(agent);
          patch(row,head);
          if (detail) patch(row.nextElementSibling,detail);
        }
      }
    }
    for (const flag of results.querySelectorAll('.nm-id .a-probe-flag[data-region-code]:not(:has(img))')) {
      retryRegionFlag(flag);
    }
    if (renderSignature === signature && !changed.length) { hydrateVisible(); return; }
    rowSignatures = next;
    renderSignature = signature;
    syncPlots();
  }

  function copyCommandButton(value, { primary = false } = {}) {
    const copy = button('复制命令', event => void ctx.mutate(event.currentTarget, async () => {
      await copyText(value); copy.replaceChildren(icon('check'), '已复制'); ctx.announce('安装命令已复制');
    }), { glyph: 'copy', tone: primary ? 'primary' : '' });
    return copy;
  }
  function commandContent(created, { onCollapse } = {}) {
    const value = enrollmentInstallCommand(created);
    return node('div', { className: 'nm-install nm-install-inline a-stack' },
      node('div', { className: 'nm-install-head' },
        muted('在目标节点的终端执行以下命令。'),
        actions(copyCommandButton(value), onCollapse && button('收起命令', onCollapse))),
      code(value));
  }
  function command(created) {
    const value = enrollmentInstallCommand(created);
    const body = stack(muted('在目标节点的终端执行以下命令。'), node('div', { className: 'nm-install' }, code(value)));
    body.dataset.sensitive = '';
    const footer = node('div', { className: 'a-actions a-command-footer' },
      button('关闭', () => box.close()), copyCommandButton(value, {primary:true}));
    const box = ctx.dialog('QAgent 安装命令', body, {surface:'a-node-sheet a-command-sheet', glyph:'terminal', footer});
  }
  async function enrollment() {
    const records = node('div', {}, loadingTable(['节点', '添加时间', '状态', '操作'], '节点添加记录'));
    const historyTitle = node('summary', {}, '添加记录');
    const history = node('details', { className: 'a-disclosure' }, historyTitle, node('div', { className: 'a-disclosure-body' }, records));
    let changed = false;
    async function reload() {
      const tokens = list(await ctx.api('/enrollment-tokens'));
      if (!ctx.current() || !box.isConnected) return;
      historyTitle.textContent = `添加记录 · ${tokens.length}`;
      records.replaceChildren(table(['节点', '添加时间', '状态', '操作'], tokens.map(token => [nodeName(ctx, {...(agents.find(item => item.id === token.agent_id) || {region_code:''}),name:token.name}), date(token.created_at), statusBadge(token.revoked_at ? '已撤销' : token.used_count ? '已接入' : '等待接入', token.revoked_at ? '' : token.used_count ? 'ok' : 'warn'), actions(
        token.command_available && button('安装命令', event => void ctx.mutate(event.currentTarget, async () => {
          const created = await ctx.api(`/enrollment-tokens/${pathID(token.id)}/command`, { method: 'POST' });
          if (!ctx.current() || !box.open) return;
          changed = false; ctx.setDirty(false); box.close(); command(created);
        })),
        button('删除记录', async event => {
          const control = event.currentTarget;
          if (!await ctx.confirm('删除此添加记录？已接入的节点不会被卸载。', '删除记录', { tone: 'danger', facts: [['节点', token.name]] }) || !ctx.current()) return;
          await ctx.mutate(control, async () => { await ctx.api(`/enrollment-tokens/${pathID(token.id)}`, { method: 'DELETE' }); await reload(); });
        }, { tone: 'danger' }),
      )]), { label: '节点添加记录' }));
    }
    const form = ctx.form([
      field('节点名称', 'name', '', { required: true, maxlength: 100, autofocus: true, placeholder:'请输入节点名称' }),
      field('对管理员隐藏此节点', 'admin_hidden', false, { type: 'checkbox' }), history,
    ], '生成安装命令', async (values, form) => {
      const created = await ctx.api('/enrollment-tokens', { method: 'POST', body: { name: values.name.trim(), admin_hidden: form.elements.admin_hidden.checked } });
      if (!ctx.current()) return;
      changed = false; ctx.setDirty(false); box.close(); command(created);
    });
    for (const type of ['input', 'change']) form.addEventListener(type, () => { changed = Boolean(form.elements.name.value || form.elements.admin_hidden.checked); ctx.setDirty(changed); });
    form.lastElementChild.prepend(button('取消', () => box.onRequestClose()));
    const box = ctx.dialog('添加节点', form, {size:'sm', surface:'a-node-sheet a-enroll-sheet'});
    box.onRequestClose = async () => {
      if (changed && !await ctx.confirm('放弃未保存的节点添加信息？', '放弃更改', {surface:'a-node-sheet a-confirm-sheet',glyph:'plus'})) return;
      ctx.setDirty(false); box.close();
    };
    box.addEventListener('close', () => ctx.setDirty(false), { once: true });
    void reload().catch(error => {
      if (ctx.current() && box.open && error.name !== 'AbortError') { records.replaceChildren(); ctx.announce(error.message, 'error'); }
    });
  }
  function directory() {
    let entries = [];
    const content = node('div', {}, loadingTable(['节点', '所有者', '状态', '内核', '操作'], '节点目录'));
    const body = stack(content);
    const box = ctx.dialog('节点目录', body, {size:'lg', surface:'a-node-sheet a-directory-sheet', glyph:'server'});
    const local = dialogContext(ctx, box);
    function drawDirectory() {
      content.replaceChildren(table(['节点', '所有者', '状态', '内核', '操作'], entries.map(entry => [
        stack(nodeName(ctx, agents.find(agent=>agent.id===entry.id) || entry), muted(entry.id)), entry.owner_username || '未分配账号', status(entry.status), (entry.capabilities || []).join(' · '),
        nodeDeleteControl(local, entry, { available: () => box.open && ctx.can('users.manage'), onDeleted() {
          entries.splice(entries.indexOf(entry), 1); agents = agents.filter(agent => agent.id !== entry.id); drawDirectory(); draw(true);
        }, refresh: load }),
      ]), { label: '节点目录' }));
    }
    const read = readRegion(local, '节点目录', signal => local.api('/agent-directory', { signal }), value => { entries = list(value); drawDirectory(); }, { view:content, clear() { entries = []; drawDirectory(); } });
    body.prepend(read.element); void read.load();
    return box;
  }
  function settings(agent, ctx = nodeDialogContext(pageContext,agent)) {
    const base = `/agents/${pathID(agent.id)}`;
    const manage = canManage(agent);
    const settingsScope = () => JSON.stringify([agent.can_manage !== false, agent.owner_id || '', agent.shared_allocation?.owner_id || '',
      engineIDs.map(engine => agent.runtime?.[engine]?.instance?.id || '')]);
    const openedScope = settingsScope();
    const settingsSection = (title, ...body) => node('section', { className: 'ns-section a-stack' },
      node('div', { className: 'ns-section-head' }, node('h2', {}, title)), ...body);
    const renderAllocation = () => agent.shared_allocation && settingsSection('共享范围',
      node('p', {}, muted(`所有者 · ${agent.shared_allocation.owner_username || '—'}`)),
      node('p', {}, muted(`端口 · ${formatSharedPorts(agent.shared_allocation.ports) || '未分配'}`)),
      muted(`流量 · ${bytes(agent.shared_allocation.used_bytes)} / ${agent.shared_allocation.limit_bytes ? bytes(agent.shared_allocation.limit_bytes) : '不限量'}`),
    );
    const allocation = renderAllocation();
    const sections = [], settingsUpdates = [], capabilities = new Map();
    const lifetime = new AbortController();
    let savingCapabilities = false, savingNode = false, address, zone, region;
    let savedName = agent.name, savedVisibility = Boolean(agent.admin_hidden);
    const available = () => ctx.current() && box.open && settingsScope() === openedScope && agents.includes(agent) && canManage(agent);
    const nodeForm = agent.can_manage !== false ? ctx.form([], '保存设置', async () => {
      if (!available() || savingNode) return;
      const name = nodeForm.elements.name?.value.trim();
      if (name != null && (!name || [...name].length > 100 || /[\u0000-\u001f\u007f-\u009f]/u.test(name))) throw new Error('节点名称须为 1–100 个字符，且不能包含控制字符');
      const addressChanged = address?.dirty();
      const nameChanged = name != null && name !== savedName;
      const visibility = nodeForm.elements.admin_hidden?.checked;
      const visibilityChanged = visibility != null && visibility !== savedVisibility;
      const zoneChanged = zone?.dirty(), regionChanged=region?.dirty();
      if (addressChanged && !await ctx.confirm('更改节点默认地址将影响继承它的客户端配置和跟随节点地址的拓扑探测；独立端口覆盖不变。', nodeForm.elements.node_address_mode.value === 'auto' ? '恢复自动获取' : '保存并应用') || !available()) return;
      savingNode = true;
      let savedCount = 0;
      try {
        await load();
        if (!available()) return;
        if (addressChanged) { await address.save(); savedCount++; }
        if (!available()) return;
        if (nameChanged) {
          const saved = await ctx.api(`${base}/name`, { method: 'PUT', body: { name } });
          if (!available()) return;
          savedName = agent.name = saved.name;
          if (nodeForm.elements.name.value.trim() === name) nodeForm.elements.name.value = saved.name;
          updateHeading(); savedCount++;
        }
        if (visibilityChanged) {
          const saved = await ctx.api(`${base}/visibility`, { method: 'PUT', body: { admin_hidden: visibility } });
          if (!available()) return;
          savedVisibility = agent.admin_hidden = Boolean(saved.admin_hidden); savedCount++;
        }
        if (!available()) return;
        if (regionChanged) { await region.save(); savedCount++; }
        if (!available()) return;
        if (zone && (zoneChanged || !addressChanged && !nameChanged && !visibilityChanged && !regionChanged)) { await zone.save(); savedCount++; }
        if (!available()) return;
        ctx.announce('节点设置已保存');
        try { await load(); }
        catch (error) { if (available() && error.name !== 'AbortError') ctx.announce(`节点设置已保存，刷新失败。\n${error.message}`, 'error'); }
      } catch (error) {
        if (savedCount && available()) throw new Error(`部分设置已保存，其余更改尚未保存：${error.message}`);
        throw error;
      } finally { savingNode = false; if (available()) settingsUpdates.forEach(update => update()); }
    }) : null;
    if (nodeForm) nodeForm.dataset.nodeSettingsForm = agent.id;
    if (manage) {
      address = nodeAddress(ctx, agent, { available, form: nodeForm });
      settingsUpdates.push(address.update);
      const nameField = field('节点名称', 'name', agent.name, { required: true, maxlength: 100 });
      const visibilityField = agent.can_hide && field('对管理员隐藏', 'admin_hidden', agent.admin_hidden, { type: 'checkbox' });
      region=nodeRegionFields(ctx,agent,available,AbortSignal.any([ctx.signal,lifetime.signal]));
      settingsUpdates.push(region.update);
      sections.push(nameField, region.view, settingsSection('默认连接地址', address.view));
      if (visibilityField) sections.push(visibilityField);
      settingsUpdates.push(() => {
        const name = nameField.querySelector('input');
        if (!savingNode && name.value === savedName) { name.value = agent.name; savedName = agent.name; }
        const visibility = visibilityField?.querySelector('input');
        if (visibility && !savingNode && visibility.checked === savedVisibility) { visibility.checked = Boolean(agent.admin_hidden); savedVisibility = Boolean(agent.admin_hidden); }
      });
      for (const engine of agent.supported_capabilities || engineIDs) {
        const inputField = field('启用', `capability:${engine}`, agent.capabilities.includes(engine), { type: 'checkbox' });
        inputField.classList.add('ns-switch');
        const input = inputField.querySelector('input');
        input.dataset.engineCapability = engine;
        input.setAttribute('aria-label', '启用 '+engine+' 内核能力');
        const transitionState = muted('');
        const task = button('查看启停任务', () => taskDetail(ctx, capability.taskID));
        const transitionBar = node('div', { className: 'ns-transition' }, transitionState, task);
        const capability = { input, view: [inputField, transitionBar], saved: input.checked, failure: '', taskID: '' };
        const update = () => {
          const latest = agent.capabilities.includes(engine), transition = agent.capability_transitions?.[engine];
          const installed = agent.runtime?.[engine]?.installed === true;
          const waiting = ['pending', 'running'].includes(transition?.status);
          const failedTransition = installed && ['failed', 'canceled'].includes(transition?.status);
          if (!savingCapabilities && !capability.failure && (waiting || input.checked === capability.saved || input.checked === latest)) {
            input.checked = latest; capability.saved = latest;
          }
          input.disabled = !canManage(agent) || waiting || savingCapabilities;
          capability.taskID = waiting || failedTransition ? transition?.task_id || '' : '';
          task.hidden = !ctx.can('tasks.read') || !capability.taskID;
          transitionState.textContent = waiting ? `${transition.enabled ? '启动' : '停止'}${transition.status === 'pending' ? '排队中' : '执行中'}`
            : failedTransition ? `上次启停失败或取消${transition.error ? `：${transition.error}` : ''}` : '';
          transitionBar.hidden = !transitionState.textContent && task.hidden;
        };
        input.addEventListener('change', () => { capability.failure = ''; update(); updateCapabilitySave(); });
        settingsUpdates.push(update); capabilities.set(engine, capability); update();
      }
    }
    if (agent.can_manage !== false) {
      zone = nodeTimeZone(ctx, agent, () => canManage(agent), nodeForm, () => !nodeDirty());
      sections.push(zone.view); settingsUpdates.push(zone.update);
    }
    const runtimes = stack();
    const coreViews = new Map();
    const renderRuntimes = () => {
      const engines = [...new Set([...capabilities.keys(), ...(agent.capabilities || []), ...(agent.can_manage !== false ? Object.keys(agent.runtime || {}).filter(engine => agent.runtime[engine]?.installed) : [])])];
      const order = ['mihomo','sing-box','xray','ss-rust'];
      engines.sort((a,b) => Number(agent.runtime?.[b]?.installed === true) - Number(agent.runtime?.[a]?.installed === true)
        || (order.includes(a) ? order.indexOf(a) : order.length) - (order.includes(b) ? order.indexOf(b) : order.length));
      for (const [engine, view] of coreViews) if (!engines.includes(engine)) { view.card.remove(); coreViews.delete(engine); }
      for (const engine of engines) {
        const renderService = () => {
          const runtime = agent.runtime?.[engine] || {};
          const instance = sharedInstancePresentation(agent, engine);
          const enabled = agent.capabilities?.includes(engine);
          const busy = actionBusy.has(coreKey(agent, engine));
          const uninstallReason = () => !agents.includes(agent) || agent.can_manage === false || !ctx.can('host.manage', agent) || !ctx.can('tasks.execute') ||
            !agent.features?.includes('core-uninstall-v1') || agent.status !== 'online' || !agent.runtime?.[engine]?.installed ||
            Boolean(managedCoreBlockReason(agent, engine)) || Boolean(uninstallTasks[coreKey(agent, engine)]);
          const reason = coreInstallBlockReason(agent, engine, ctx.can);
          const serviceButton = action => button(({start:'启动',stop:'停止',restart:'重启',status:'查询状态'})[action], async event => {
            const control = event.currentTarget;
            const key = coreKey(agent, engine);
            if (actionBusy.has(key)) return;
            actionBusy.add(key); control.disabled = true;
            try {
              if (action !== 'status' && !await ctx.confirm(`对 ${agent.name} 的 ${engine} 执行“${actionName(action)}”？`, actionName(action)) || !ctx.current()) return;
              await ctx.mutate(null, async () => {
                await load();
                const latest = agent.runtime?.[engine] || {};
                if (!ctx.current() || !box.open || settingsScope() !== openedScope || !agents.includes(agent) || !agent.capabilities?.includes(engine) || guard(action, agent.status === 'online', latest.installed, latest.service_status, agent, engine)) return;
                await submit(agent, engine, action);
              });
            } finally { actionBusy.delete(key); if (ctx.current()) dialogUpdates.forEach(update => update()); }
          }, { disabled: !enabled || busy || guard(action, agent.status === 'online', runtime.installed, runtime.service_status, agent, engine) });
          const install = button(runtime.installed ? '切换版本' : agent.can_manage === false ? '准备内核' : '安装内核', () => installCore(agent,engine,ctx,box,coreViews.get(engine).editor), { disabled: Boolean(reason), title: reason || '安装或切换内核版本','data-install-core':'' });
          const uninstall = runtime.installed && button('卸载内核', async event => {
            const control = event.currentTarget;
            const key = coreKey(agent, engine);
            if (actionBusy.has(key) || uninstallReason()) return;
            actionBusy.add(key); control.disabled = true;
            try {
              if (!await ctx.confirm(`卸载 ${engine}？目标服务会停止，内核文件将删除，已保存配置保留。`, '卸载内核', { tone: 'danger', facts: [['内核', engine]] }) || !ctx.current()) return;
              await ctx.mutate(null, async () => { await load(); if (ctx.current() && !uninstallReason()) await submit(agent, engine, 'uninstall'); });
            } finally { actionBusy.delete(key); if (ctx.current()) dialogUpdates.forEach(update => update()); }
          }, { tone: 'danger', disabled: busy || uninstallReason() });
          const compact = runtime.installed !== true;
          const managesHost = agent.can_manage !== false && ctx.can('host.manage', agent);
          const rawVersion = runtime.version || '';
          const version = instance ? sharedVersionLabel(instance) : formatCoreVersion(rawVersion, engine);
          const versionTitle = !instance && rawVersion !== version && rawVersion.trim() && rawVersion.trim().toLowerCase() !== 'unknown' ? rawVersion : undefined;
          const discoveryIssue = managesHost && (compact || !agent.features?.includes('import-isolation-v1')) && runtime.existing_config_unsupported_reason;
          const serviceState = runtime.service_status === 'running' ? 'active' : runtime.service_status;
          const stateBadge = instance ? statusBadge(instance.label,instance.tone) : compact ? statusBadge(runtime.installed === false ? '未安装' : '未上报') : status(serviceState);
          const editTone = !manage && engines.length === 1 && serviceState === 'active' ? 'primary' : '';
          const edit = enabled && ctx.can('agent-config.read') && link('编辑配置', `#live-config?agent=${pathID(agent.id)}&engine=${engine}`, editTone);
          const imported = runtime.existing_config_available && managesHost && link('导入系统配置', `#live-config?agent=${pathID(agent.id)}&engine=${engine}&source=import`);
          return node('div',{className:'ns-service'},
            node('div',{className:'ns-engine-top'},node('h3',{},engine),stateBadge,
              !compact && node('span', {className:'a-muted', title:versionTitle}, version || '版本未上报'), compact && install),
            !compact && node('div',{className:'ns-service-actions'},
              actions(...['status','start','stop','restart'].map(serviceButton)),actions(install,edit,agent.can_manage!==false && uninstall)),
            compact && edit && node('div',{className:'ns-compact-config'},edit),
            imported && actions(imported),
            instance?.reason && node('p', { className: 'ns-service-note' }, instance.reason),
            discoveryIssue && node('p', { className: 'ns-service-note is-warn' }, discoveryIssue),
            managesHost && runtime.imported_resource_update_error && node('p', { className: 'ns-service-note is-error', role: 'alert' }, runtime.imported_resource_update_error));
        };
        let view = coreViews.get(engine);
        if (!view) {
          const service = renderService();
          const editor=node('div',{className:'ns-install-editor'});
          const card = node('section',{className:'a-card','aria-label':engine},service,capabilities.get(engine)?.view,editor);
          card.classList.add('ns-engine');
          card.dataset.refreshKey = engine;
          view = { card, service, editor }; coreViews.set(engine, view); runtimes.append(card);
        } else patch(view.service, renderService());
        view.card.dataset.coreInstalled = typeof agent.runtime?.[engine]?.installed === 'boolean' ? agent.runtime[engine].installed ? '1' : '0' : 'unknown';
        view.card.dataset.capabilityEnabled = agent.capabilities?.includes(engine) ? '1' : '0';
      }
      for (const [index,engine] of engines.entries()) {
        const card=coreViews.get(engine).card;
        if(runtimes.children[index]!==card)runtimes.insertBefore(card,runtimes.children[index] || null);
      }
      if (!engines.length && !runtimes.firstChild) runtimes.append(muted('暂无可用内核'));
      else if (engines.length && runtimes.firstChild?.nodeName === 'SPAN') runtimes.firstChild.remove();
    };
    const changedCapabilities = () => [...capabilities].filter(([, capability]) => !capability.input.disabled && capability.input.checked !== agent.capabilities.includes(capability.input.dataset.engineCapability));
    const capabilityForm = manage && ctx.form([], '保存内核能力', async () => {
      if (!box.open || settingsScope() !== openedScope || !canManage(agent)) return;
      const changes = changedCapabilities().map(([engine, capability]) => ({ engine, capability, enabled: capability.input.checked }));
      if (!changes.length) return;
      savingCapabilities = true; settingsUpdates.forEach(update => update());
      const failures = [];
      try {
        for (const { engine, capability, enabled } of changes) {
          if (!ctx.current() || !box.open || settingsScope() !== openedScope || !canManage(agent)) return;
          try {
            const received = await ctx.api(`${base}/capabilities/${engine}`, { method: 'PUT', body: { enabled } });
            if (!ctx.current() || !box.open || settingsScope() !== openedScope || !canManage(agent)) return;
            capability.failure = '';
            capability.saved = received.enabled; capability.input.checked = received.enabled;
          } catch (error) {
            if (error.name === 'AbortError') throw error;
            capability.failure = error.message; failures.push(`${engine}：${error.message}`);
          }
        }
        await load();
        if (ctx.current() && box.open) ctx.announce(failures.length ? `部分内核能力保存失败：${failures.join('；')}` : '内核能力已提交', failures.length ? 'error' : 'ok');
      } finally {
        savingCapabilities = false;
        if (ctx.current() && box.open) { settingsUpdates.forEach(update => update()); updateCapabilitySave(); }
      }
    });
    function updateCapabilitySave() {
      if (capabilityForm) capabilityForm.querySelector('[type=submit]').disabled = savingCapabilities || !canManage(agent) || !changedCapabilities().length || capabilityForm.getAttribute('aria-busy') === 'true';
    }
    if (capabilityForm) {
      capabilityForm.classList.add('ns-cap-form');
      capabilityForm.querySelector('[type=submit]').addEventListener('mutationend', updateCapabilitySave);
      settingsUpdates.push(updateCapabilitySave); updateCapabilitySave();
    }
    renderRuntimes();
    if(nodeForm)nodeForm.querySelector('fieldset').append(...sections);
    const commandArea=node('div',{className:'ns-command'});
    const renderMaintenance = () => actions(
      manage && agent.enrollment_command_available && button('查看安装命令', event=>void ctx.mutate(event.currentTarget,async()=>{
        const created=await ctx.api(`${base}/enrollment-command`,{method:'POST',signal:lifetime.signal});
        if(available() && activePanel==='maintenance')commandArea.replaceChildren(commandContent(created,{onCollapse:()=>commandArea.replaceChildren()}));
      }),{'data-ns-action':'command'}),
      ctx.can('host.manage',agent) && button('升级 QAgent',async event=>{
        const control=event.currentTarget;
        if(!await ctx.confirm('升级此节点的 QAgent？替换后自动重连，期间节点会短暂离线。','升级 Agent')||!ctx.current())return;
        await ctx.mutate(control,()=>submit(agent,undefined,'upgrade-agent'));
      },{disabled:agent.status!=='online'||!agent.features?.includes('agent-self-upgrade-v1')}),
      ctx.can('metrics.read') && button('查看指标历史',()=>nodeMetrics(ctx,agent),{'data-ns-action':'metrics'}),
    );
    const maintenanceTools=renderMaintenance();
    const capabilityHint=muted('');
    const updateHint=()=>{capabilityHint.textContent=agent.status!=='online'?'节点离线，升级暂不可用。':agent.features?.includes('agent-self-upgrade-v1')?'QAgent 支持自更新。':'当前 QAgent 需要重新执行安装命令以升级。';};
    updateHint();
    const danger=manage && node('section',{className:'ns-danger'},node('h3',{},'危险操作'),
      muted('删除节点将清理关联数据，主机上的 QAgent 会保留。'),
      nodeDeleteControl(ctx,agent,{available:()=>box.open && settingsScope()===openedScope && canManage(agent),onDeleted(){
        agents=agents.filter(value=>value.id!==agent.id);box.close();draw(true);
      },refresh:load}));
    const proxies = agent.can_manage !== false && nodeProxyManager(ctx, agent,
      () => ctx.current() && box.open && settingsScope() === openedScope && agents.includes(agent), () => box.close(), { framed: false });
    if (proxies) settingsUpdates.push(proxies.render);
    let occupancy;
    if (ctx.can('agent-config.read')) {
      const portField = field('TCP 端口', 'tls_public_port', '443', { type: 'number', min: 1, max: 65535, required: true });
      const result = node('div', { role: 'status', 'aria-live': 'polite' });
      const input = portField.querySelector('input');
      input.addEventListener('input', () => { result.textContent = ''; });
      const query = button('查询占用', async () => {
        if (!input.reportValidity()) return;
        const port = input.valueAsNumber;
        query.disabled = true;
        result.textContent = '';
        try {
          const data = await ctx.api(`${base}/tls-ports/${port}`);
          if (!box.open || !ctx.current() || settingsScope() !== openedScope || port !== input.valueAsNumber) return;
          const states = { partial: '部分占用不可见或检查不完整', visible_in_use: '当前可见实例占用', observed_free: '最近监听观测确认空闲', unconfirmed: '缺少可确认空闲的监听观测' };
          result.textContent = `${port} · 可见 TLS 路径 ${data.visible_routes} 条 · ${states[data.state] || '证据不足'}`;
        } catch (error) {
          if (box.open && ctx.current() && port === input.valueAsNumber && !error.intentionalCancellation) ctx.announce(error.status === 404
            ? '当前面板未返回此端口的占用信息' : '端口占用查询失败，请重试', 'error');
        } finally {
          query.disabled = false;
        }
      });
      occupancy = settingsSection('TLS 公网端口占用', node('div',{className:'ns-port-query'},portField,query), result);
    }
    const panels=[
      ['node','基本资料',stack(allocation,nodeForm || sections)],
      ['core','内核与服务',stack(runtimes,capabilityForm)],
      ['ports','代理与端口',stack(proxies?.element,occupancy)],
      ['maintenance','维护与删除',stack(ctx.can('host.manage',agent) && capabilityHint,maintenanceTools,commandArea,danger)],
    ].filter(([id,,panel])=>id==='maintenance'?maintenanceTools.childElementCount || danger:panel.childElementCount);
    const nodeDirty = () => Boolean(address?.dirty() || zone?.dirty() || region?.dirty() ||
      nodeForm?.elements.name && nodeForm.elements.name.value!==savedName ||
      nodeForm?.elements.admin_hidden && nodeForm.elements.admin_hidden.checked!==savedVisibility);
    const dirty = id => id==='node'?nodeDirty():id==='core' && changedCapabilities().length>0;
    const formFor = id => id==='node'?nodeForm:id==='core'?capabilityForm:null;
    const busy = () => savingNode || savingCapabilities || Boolean(box.querySelector('form[aria-busy=true]'));
    let activePanel=coreViews.size ? 'core' : panels[0][0],confirming=false;
    const navigation=node('div',{className:'ns-nav',role:'tablist','aria-label':'节点设置分组','data-settings-navigation':''});
    const content=node('div',{className:'ns-content'});
    const tabs=new Map();
    for(const [id,title,panel] of panels){
      panel.prepend(node('h2',{className:'ns-group-title'},title));
      const tab=button(title,()=>void requestPanel(id),{glyph:({node:'settings',core:'cpu',ports:'network',maintenance:'shield'})[id],id:'ns-tab-'+id,role:'tab','aria-controls':'ns-panel-'+id,'data-ns-tab':id});
      panel.id='ns-panel-'+id;panel.dataset.settingsPanel=id;panel.classList.add('ns-panel');
      panel.setAttribute('role','tabpanel');panel.setAttribute('aria-labelledby',tab.id);panel.tabIndex=0;
      tabs.set(id,tab);navigation.append(tab);content.append(panel);
    }
    const indicator=node('span',{className:'ns-unsaved',role:'status'});
    const discard=button('放弃更改',()=>void discardChanges());
    const save=button('保存更改',()=>formFor(activePanel)?.requestSubmit(),{tone:'primary'});
    const back=button('',()=>void requestPanel(back.dataset.panel));
    const close=button('关闭',()=>void box.onRequestClose());
    const footer=node('footer',{className:'ns-footer'},indicator,actions(back,discard,close,save));
    const layout=node('div',{className:'ns-layout'},navigation,content);
    const headerName=node('span',{className:'ns-heading'});
    const metadata=muted('');
    const box=pageContext.dialog(headerName,node('div',{className:'ns-shell'},layout,footer),
      {size:'lg', surface:'ns-dialog',subject:metadata});
    box.setAttribute('aria-label','节点设置');
    function updateHeading(){
      patch(headerName,node('span',{className:'ns-heading'},nodeName(ctx,agent),status(agent.status)));
      const endpoint=addressRows(agent).find(row=>row.ok);
      const value=[agent.arch || agent.reported_arch || agent.platform_arch,endpoint ? hideAddresses?'公网地址已隐藏':endpoint.value : agent.id].filter(Boolean).join(' · ');
      if(metadata.textContent!==value)metadata.textContent=value;
    }
    function updateFooter(){
      if(!box.open)return;
      const here=dirty(activePanel),other=panels.find(([id])=>id!==activePanel && dirty(id));
      const isBusy=busy(), form=formFor(activePanel);
      const message=here?'有未保存的更改':other?other[1]+'有未保存的更改':'';
      if(indicator.textContent!==message)indicator.textContent=message;
      discard.hidden=!here; save.hidden=!form; close.hidden=false; back.hidden=here || !other;
      if(other){back.textContent='返回'+other[1];back.dataset.panel=other[0];}
      save.disabled=!here || isBusy || !form || form.querySelector('[type=submit]').disabled;
      discard.disabled=back.disabled=close.disabled=isBusy;
      ctx.setDirty(Boolean(here || other));
    }
    function revealPanel() {
      if (navigation.scrollWidth <= navigation.clientWidth) return;
      const active = tabs.get(activePanel);
      if (!active) return;
      const tab = active.getBoundingClientRect();
      const rail = navigation.getBoundingClientRect();
      navigation.scrollLeft += tab.left - rail.left + (tab.width - rail.width) / 2;
    }
    const navSize = new ResizeObserver(revealPanel);
    navSize.observe(navigation);
    lifetime.signal.addEventListener('abort', () => navSize.disconnect(), {once:true});
    function showPanel(id){
      activePanel=id;
      for(const [key,,panel] of panels){
        const selected=key===id,tab=tabs.get(key);
        panel.hidden=!selected;tab.setAttribute('aria-selected',String(selected));tab.tabIndex=selected?0:-1;
      }
      revealPanel();
      if(id!=='maintenance')commandArea.replaceChildren();
      updateFooter();
    }
    async function requestPanel(id){
      if(!tabs.has(id) || id===activePanel || busy() || confirming)return;
      if(dirty(activePanel)){
        confirming=true;
        try{if(!await ctx.confirm('当前分组有未保存的更改。保留草稿并切换分组？','保留并切换'))return;}
        finally{confirming=false;}
      }
      if(box.open && ctx.current()){showPanel(id);tabs.get(id).focus({preventScroll:true});tabs.get(id).scrollIntoView({block:'nearest',inline:'nearest'});}
    }
    navigation.addEventListener('keydown',event=>{
      const keys=[...tabs.keys()],i=keys.indexOf(activePanel);
      const next={ArrowRight:(i+1)%keys.length,ArrowDown:(i+1)%keys.length,ArrowLeft:(i+keys.length-1)%keys.length,ArrowUp:(i+keys.length-1)%keys.length,Home:0,End:keys.length-1}[event.key];
      if(next!==undefined){event.preventDefault();void requestPanel(keys[next]);}
    });
    async function discardChanges(){
      if(busy() || confirming)return;
      confirming=true;
      try{
        if(!await ctx.confirm('放弃当前分组的更改并恢复已保存的设置？','放弃更改') || !box.open || !ctx.current())return;
        if(activePanel==='node'){
          savedName=agent.name;savedVisibility=Boolean(agent.admin_hidden);
          if(nodeForm.elements.name)nodeForm.elements.name.value=savedName;
          if(nodeForm.elements.admin_hidden)nodeForm.elements.admin_hidden.checked=savedVisibility;
          address?.reset();zone?.reset();region?.reset();
        } else for(const [engine,cap] of capabilities){cap.saved=agent.capabilities.includes(engine);cap.input.checked=cap.saved;cap.failure='';}
        update();
      }finally{confirming=false;}
    }
    box.onRequestClose=async()=>{
      if(busy() || confirming)return;
      confirming=true;
      try{
        if(panels.some(([id])=>dirty(id)) && !await ctx.confirm('存在未保存的设置更改，确定关闭？','放弃更改',{surface:'a-node-sheet a-confirm-sheet',glyph:'settings'}))return;
        if(ctx.current())box.close();
      }finally{confirming=false;}
    };
    const update=()=>{
      if(!box.open || !ctx.current()){dialogUpdates.delete(update);return;}
      if(!agents.includes(agent) || settingsScope()!==openedScope || manage && !canManage(agent)){box.close();dialogUpdates.delete(update);return;}
      if(allocation)patch(allocation,renderAllocation());
      patch(maintenanceTools,renderMaintenance());updateHint();updateHeading();
      settingsUpdates.forEach(refresh=>refresh());renderRuntimes();updateFooter();
    };
    if(proxies)box.addEventListener('close',proxies.dispose,{once:true});
    for(const event of ['input','change'])layout.addEventListener(event,updateFooter);
    for(const f of [nodeForm,capabilityForm].filter(Boolean))f.querySelector('[type=submit]').addEventListener('mutationend',updateFooter);
    showPanel(activePanel);update();
    box.addEventListener('close',()=>{lifetime.abort();if(ctx.current())ctx.setDirty(false);},{once:true});
    dialogUpdates.add(update);
    box.addEventListener('close', () => dialogUpdates.delete(update), { once: true });
    const dispose = () => { dialogUpdates.delete(update); box.close(); };
    ctx.signal.addEventListener('abort', dispose, { once: true });
    box.addEventListener('close', () => ctx.signal.removeEventListener('abort', dispose), { once: true });
  }
  function installCore(agent,engine,ctx,box,editor) {
    if(editor.firstChild){editor.querySelector('select')?.focus();return;}
    const current=()=>ctx.current() && box.open && editor.isConnected && form.isConnected;
    const shared = agent.can_manage === false;
    const scope = target => JSON.stringify([target.can_manage !== false, target.owner_id || '', target.shared_allocation?.owner_id || '', target.runtime?.[engine]?.instance?.id || '']);
    const openedScope = scope(agent);
    const custom = field('指定版本', 'custom_version', '', { placeholder: '软件发行版本' });
    const source = field('开发版来源', 'core_source', 'official', { options: [['official', 'MetaCubeX 官方'], ['mirror', 'vernesong 镜像（第三方）']], hint: '使用第三方镜像需先升级 Agent。' });
    const targetForSubmit = async values => {
      const latest = await readDetail(agent.id);
      if (!current()) return;
      const reason = !latest || scope(latest) !== openedScope ? '节点授权或实例已变化，请重新打开安装窗口。' : coreInstallBlockReason(latest, engine, ctx.can);
      if (reason) throw new Error(reason);
      if (shared && values.release_channel !== 'stable') throw new Error('共享实例仅可准备稳定版内核。');
      if (coreSourceForInstall(engine, values.release_channel, values.core_source) === 'mirror' && !latest.features?.includes('mihomo-development-source-v1')) throw new Error('使用第三方镜像需先升级 Agent。');
      return latest;
    };
    const form = ctx.form([
      field('发行通道', 'release_channel', 'stable', { options: shared ? [['stable', '稳定版']] : [['stable', '稳定版'], ...(engine === 'mihomo' ? [['development', '开发版']] : []), ['custom', '指定版本']] }), custom, source,
    ], shared ? '准备内核' : '提交安装', async values => {
      if (!await targetForSubmit(values)) return;
      if (values.release_channel === 'custom' && !values.custom_version.trim()) throw new Error('请输入软件发行版本');
      if (!await ctx.confirm(shared ? '准备缺少的稳定版内核？已有版本会复用。' : '安装完成后将重启对应内核服务，确定继续？', '提交安装') || !ctx.current()) return;
      if (!await targetForSubmit(values)) return;
      const task = await ctx.api('/tasks', { method: 'POST', body: { agent_id: agent.id, engine, action: 'install', core_version: values.release_channel === 'custom' ? values.custom_version.trim() : values.release_channel, core_source: coreSourceForInstall(engine, values.release_channel, values.core_source) } });
      ctx.announce('安装任务已提交');
      if (ctx.can('tasks.read')) { await taskDetail(ctx, task.id); if (taskTerminal(task)) await load(); }
    });
    const sync = () => {
      ctx.visible(custom, form.elements.release_channel.value === 'custom'); form.elements.custom_version.required = form.elements.release_channel.value === 'custom';
      ctx.visible(source, engine === 'mihomo' && form.elements.release_channel.value === 'development');
      const canMirror = agent.features?.includes('mihomo-development-source-v1');
      form.elements.core_source.querySelector('[value=mirror]').disabled = !canMirror;
      ctx.visible(source.querySelector('.a-field-hint'), !canMirror);
    };
    form.elements.release_channel.addEventListener('change', sync); sync();
    form.classList.add('ns-install-form');
    const cancel=button('取消',()=>{editor.replaceChildren();editor.closest('.ns-engine')?.querySelector('[data-install-core]')?.focus();});
    form.lastElementChild.prepend(cancel);
    editor.replaceChildren(form);form.elements.release_channel.focus();
  }
  function batch() {
    if (batchBox?.isConnected) { batchBox.focus(); return; }
    // Batch eligibility needs the full capabilities and instance scopes.
    return withDetails(() => ctx.api('/agents'), candidates => {
      batchBox = openNodeBatch(ctx, (value = candidates) => orderNodesBySavedOrder(list(value), ordering.ids()));
    });
  }

  const failedRefresh = error => {
    if (!dismissRefreshError) dismissRefreshError = ctx.announce(error?.status === 403 ? '节点访问权限已变化' : loaded ? '更新失败，保留上次数据' : '节点读取失败，请重试', 'error');
  };
  poll({ ...ctx, onRefreshError: failedRefresh }, async () => { if (loaded) await load(); });
  function pendingNodes() {
    if (loaded) return;
    const placeholder = preference && view === 'list' ? monitor.table([], true)
      : node('div', {className:'nm-grid'}, Array.from({length:4}, () => section(null, skeletonBlock())));
    placeholder.dataset.readPlaceholder = '';
    results.replaceChildren(placeholder);
  }
  pendingNodes();
  search.querySelector('input').addEventListener('input', draw);
  const deepID = location.hash.match(/^#(?:settings-node-|node-(?!settings(?:\?|$)))([^?]+)/)?.[1]
    || new URLSearchParams(location.hash.split('?')[1] || '').get('agent');
  let openedDeep = false;
  const nodeRead = readRegion(ctx, '节点', load, () => {
    if (deepID && !openedDeep) {
      openedDeep = true;
      const agent = agents.find(agent => agent.id === deepID);
      if (agent) void readSettings(agent);
      else ctx.dialog('节点不可用', notice('节点不存在或当前账号没有访问权限。'), {size:'sm'});
    }
  }, {view:results});
  const preferenceRead = readRegion(ctx, '视图偏好', signal => ctx.api('/preferences/node-view', { signal }), value => {
    preference = value; view = value.view === 'list' ? 'list' : 'cards';
    cardToggle.disabled = listToggle.disabled = false;
    if (nodeRead.element.hidden) pendingNodes();
    draw();
  });
  cardToggle.disabled = listToggle.disabled = true;
  const orderRead = readRegion(ctx, '节点排序', () => ordering.load(), () => draw(true));
  void nodeRead.load(); void preferenceRead.load(); void orderRead.load();
  ctx.onRefresh(() => {
    history.refresh();
    return Promise.all([nodeRead.load(), !preference && preferenceRead.load(), orderRead.load()]);
  });
  const add=ctx.can('enrollment.manage')&&button('添加节点',enrollment,{tone:'primary',glyph:'plus'});
  const directoryButton=ctx.can('users.manage')&&button('节点目录',directory,{glyph:'book'});
  const ipVisibility=button('',()=>{
    hideAddresses=!hideAddresses;
    ipVisibility.replaceChildren(icon(hideAddresses?'eye-off':'eye'));
    ipVisibility.title=hideAddresses?'显示公网 IP':'隐藏公网 IP';
    ipVisibility.setAttribute('aria-label',ipVisibility.title);
    ipVisibility.setAttribute('aria-pressed',String(hideAddresses));
    renderSignature=undefined;draw(true);
  },{glyph:'eye',title:'隐藏公网 IP',className:'nm-ip-visibility','aria-label':'隐藏公网 IP','aria-pressed':'false'});
  const more=button('更多操作',()=>{
    const menu=stack(), box=ctx.dialog('节点操作',menu,{size:'sm', surface:'a-node-sheet a-node-menu',glyph:'more'});
    const item = (label, hint, glyph, run) => button([stack(node('strong',{},label),muted(hint)),icon('chevron')],
      () => {box.addEventListener('close',run,{once:true});box.close();}, {glyph,'aria-label':label});
    if (!ipVisibility.getClientRects().length) menu.append(item(ipVisibility.title,'切换地址脱敏显示',hideAddresses?'eye-off':'eye',()=>ipVisibility.click()));
    if(directoryButton) menu.append(item('节点目录','查看节点及所有者','server',directory));
    if(batchToggle) menu.append(item('批量操作','选择可执行操作的节点','list',batch));
    if(view==='list') {
      const slot=pageSize.element.parentNode;
      menu.append(pageSize.element);
      box.addEventListener('close',()=>{if(ctx.current() && slot)placeSize();},{once:true});
    }
  },{glyph:'more',className:'a-node-more'});
  const views = node('div',{className:'a-view-control'},cardToggle,listToggle);
  const tools = actions(desktopSize,ipVisibility,directoryButton,batchToggle,views,more);
  const toolbar = node('div',{className:'a-probe-toolbar a-summary-toolbar'},stats.element,search,tools);
  const phoneStatus = node('div',{className:'a-phone-status',hidden:true});
  const page=stack(phoneStatus,toolbar,nodeRead.element,preferenceRead.element,pageSize.status,orderRead.element,results,sizeFooter,pages);
  page.classList.add('a-nodes-page');
  function placeControls() {
    const compact = phone.matches;
    page.classList.toggle('a-node-phone-controls', compact);
    page.classList.toggle('a-phone-node-list', view === 'list' && compact);
    page.classList.toggle('a-phone-landscape', view === 'list' && shortLandscape.matches);
    more.hidden = !compact && !directoryButton && !batchToggle && view !== 'list';
    if (compact === controlsLayout) return;
    controlsLayout = compact;
    phoneStatus.hidden = !compact;
    ctx.pageActions(...(add ? [add] : []));
    if (compact) {
      phoneStatus.append(stats.element);
      toolbar.append(views, ipVisibility, more, search);
    } else {
      toolbar.prepend(stats.element, search);
      tools.prepend(ipVisibility);
      tools.append(views, more);
    }
  }
  for (const query of [phone,shortLandscape,wideList]) query.addEventListener('change',()=>draw(true),{signal:ctx.signal});
  results.addEventListener('click',event=>{
    if (view !== 'list' || dragging.active() || window.getSelection()?.toString().trim()) return;
    if (expandedID && phone.matches && event.target.closest('.nm-overview a[href^="#"]') && ctx.session?.username) {
      const scroller=results.querySelector('.a-table-scroll');
      window.history.replaceState({...window.history.state,phoneNodeList:{account:ctx.session.username,id:expandedID,scroll:scroller.scrollTop,anchor:returnScroll}},'');
    }
    if(event.target.closest('button,a,input,select,.a-node-detail-row')) return;
    const row=event.target.closest('.nm-row');
    const agent=row && agents.find(item=>item.id===row.dataset.refreshKey);
    if(agent)toggleDetails(agent);
  },{signal:ctx.signal});
  controlsReady=true;placeControls();
  return page;
}

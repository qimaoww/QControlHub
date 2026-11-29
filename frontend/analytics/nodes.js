import { nodeProxyManager } from './node-proxies.js';
import { bindPreferenceFields } from "./preferences.js";
import { pageSizePreference, recordPages } from './page-size.js';
import { managedCoreBlockReason } from "../modules/managed-core-state.js";
import { readRegion, loadingTable, dialogContext } from "./loading.js";
import { createNodeOrderSync, orderNodesBySavedOrder } from "../modules/node-order.js";
import { accountStorage } from "../modules/account-storage.js";
import { nodeTimeZone } from "./node-time-zone.js";
import { nodeAddress } from './node-address.js';
import { openNodeBatch } from "./node-batch.js";
import { bindNodeOrdering } from "./node-ordering.js";
import { patch, poll } from "./live-dom.js";
import { nodeRegion, nodeRegionFlag, nodeName, nodeDialogContext } from './node-region.js';
import { nodeMetrics, cardHistory } from './node-metrics.js';
import { metricTrack } from './metric-track.js';
import { nodeDeleteControl } from './node-delete.js';
import { publicAddressRows, manualConnectionAddressNote } from '../modules/agent-address-model.js';
import { geoRegionDetails } from '../modules/region-model.js';
import { coreInstallBlockReason } from '../modules/core-install-state.js';
import { coreSourceForInstall } from '../modules/core-install-source.js';
import { createServiceActionGuard } from '../modules/agent-service-state.js';
import { enrollmentInstallCommand } from '../modules/enrollment-command.js';
import { formatSharedPorts } from '../modules/user-model.js';
import { sharedInstancePresentation } from '../modules/shared-instance-model.js';
import { copyText, node, icon, button, dragHandle, actions, stack, grid, section, table, field, code, badge, muted, notice, link, pathID, list } from './ui.js';
import { date, bytes, status, actionName, taskDetail } from './operations.js';

const engineIDs = ['mihomo', 'xray', 'sing-box', 'ss-rust'];
const taskTerminal = task => ['succeeded', 'failed', 'canceled'].includes(task.status);
const addressRows = agent => publicAddressRows(agent.metrics || {}, agent.labels || {}, agent.features || []);
export async function nodesPage(context) {
  const instance = new URLSearchParams(location.hash.split('?')[1]).get('instance');
  if (instance) return (await import('./shared-instance.js')).sharedInstancePage(context,instance);
  const ctx = {...context, confirm:(message,label,options) => context.confirm(message,label,{surface:'a-node-sheet a-confirm-sheet',glyph:'server',...options})};
  const pageContext = ctx;
  const ordering = createNodeOrderSync((path, options = {}) => ctx.api(path, { ...options, body: options.body ? JSON.parse(options.body) : undefined }), accountStorage, ctx.current);
  let agents = [], preference = null, loaded = false;
  let liveTable, loadSequence = 0, renderSignature;
  const dialogUpdates = new Set();
  const actionBusy = new Set();
  const uninstallTasks = ctx.state.data.coreUninstallTasks ||= {};
  const coreKey = (agent, engine) => `${agent.id}:${engine}`;
  const refreshState = muted('正在读取节点…');
  refreshState.setAttribute('role', 'status');

  const canManage = agent => ctx.can('agents.manage', agent) && agent.can_manage !== false;
  const guard = createServiceActionGuard(ctx.can);
  const search = field('搜索节点', 'search', '', { type: 'search', placeholder: '名称、节点 ID 或地址' });
  search.prepend(icon('search'));
  const results = node('div', {className:'a-node-results'});
  const history = cardHistory(ctx);
  const copyStatus = node('span', {className:'a-phone-copy-status', role:'status', 'aria-live':'polite'});
  const phone = matchMedia('(max-width:40rem), (max-width:56rem) and (max-height:32rem) and (orientation:landscape)');
  const wideList = matchMedia('(min-width:56.01rem)');
  const shortLandscape = matchMedia('(max-width:56rem) and (max-height:32rem) and (orientation:landscape)');
  let expandedID = '', gridColumns=2;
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
  const counts = ['节点总数','在线','离线'].map(label => node('div',{},muted(label),node('strong',{},'—')));
  const summary = node('div',{className:'a-node-counts','aria-label':'节点数量'},counts);
  const expand = agent => button(agent.name,()=>toggleDetails(agent),{className:'a-node-expand','aria-expanded':String(expandedID===agent.id)});
  function detail(agent, inline = false) {

    const values=agent.metrics || {};
    const online=agent.status==='online';
    const memory=values.memory_available ? bytes(values.memory_used_bytes)+' / '+bytes(values.memory_total_bytes) : '—';
    const disk=values.disk_available ? bytes(values.disk_used_bytes)+' / '+bytes(values.disk_total_bytes) : '—';
    if (inline && phone.matches) {
      const shared = agent.can_manage === false;
      const cells = [['内存',memory],['磁盘',disk],['接收 MiB/s',listRate(values,'network_rx_bps',online)],['发送 MiB/s',listRate(values,'network_tx_bps',online)],['累计接收',traffic(agent,'network_rx_bytes')],['累计发送',traffic(agent,'network_tx_bytes')]];
      return node('section',{className:'a-node-detail a-phone-detail','aria-label':agent.name+' 详情'},
        node('div',{className:'a-phone-address',onclick:event=>{
          const value=event.target.closest('[dir="ltr"]');
          if(value && !window.getSelection()?.toString()) value.parentElement.querySelector('.a-ip-copy')?.click();
        }},node('strong',{},'公网地址'),addresses(agent)),
        node('div',{className:'a-node-facts'},cells.map(([label,value])=>stack(muted(label),node('strong',{},value)))),
        actions(shared ? link('查看实例',`#node-settings?instance=${pathID(agent.id)}`) : button('节点设置',()=>settings(agent)),
          !shared && button('内核设置',()=>settings(agent,undefined,'core')),
          ctx.can('agent-config.read') && link('实时配置',`#live-config?agent=${pathID(agent.id)}`)));
    }
    const totals = [['内存用量',memory], ['磁盘用量',disk], ['累计接收',traffic(agent,'network_rx_bytes')], ['累计发送',traffic(agent,'network_tx_bytes')], ['最近在线',date(agent.last_seen)]];
    const live = [['CPU',online && values.cpu_available ? values.cpu_percent.toFixed(1)+'%' : '—'], ['接收速率',traffic(agent,'network_rx_bps',true)], ['发送速率',traffic(agent,'network_tx_bps',true)]];
    const facts=node('div',{className:'a-node-facts'},[...live,...totals].map(([label,value],i)=>{
      const fact=stack(muted(label),node('strong',{},value));
      if(i<live.length) fact.classList.add('a-detail-live');
      return fact;
    }));
    const tools = actions(
      button('节点设置', () => settings(agent), {glyph:'settings'}),
      agent.can_manage !== false && button('内核设置', () => settings(agent, undefined, 'core'), {glyph:'cpu'}),
      ctx.can('agent-config.read') && link('实时配置', `#live-config?agent=${pathID(agent.id)}`),
      agent.can_manage === false && link('本人共享实例', `#node-settings?instance=${pathID(agent.id)}`),
    );
    if (inline) return node('section', {className:'a-card a-node-detail a-list-detail','aria-label':agent.name+' 运行概况'},
      node('header', {}, node('strong', {}, '运行概况'), tools), facts);
    return node('section', {className:'a-card a-node-detail', 'data-refresh-key':'detail-'+agent.id},
      node('header', {}, nodeName(ctx,agent), agent.can_manage === false && muted('本人共享实例'),
        button('',()=>toggleDetails(agent),{glyph:'chevron',className:'a-node-collapse','aria-label':'收起详情',title:'收起详情'})),
      facts, tools);

  }
  const sizeObserver = new ResizeObserver(()=>{
    const grid=results.querySelector('.a-probe-grid');
    if(!grid)return;
    const columns=getComputedStyle(grid).gridTemplateColumns.split(' ').length;
    if(columns!==gridColumns){gridColumns=columns;renderSignature=undefined;draw(true);}
  });
  sizeObserver.observe(results);ctx.signal.addEventListener('abort',()=>sizeObserver.disconnect(),{once:true});
  bindPreferenceFields(ctx, 'nodes', [search], { restore: () => draw(true) });
  const dragging = bindNodeOrdering(ctx, results, {
    enabled: () => true,
    order: () => shownAgents().map(agent => agent.id), save: ids => ordering.save(ids), redraw: () => draw(true),
  });
  let view = 'cards', controlsLayout = '';
  const paging = recordPages(() => draw(true));
  const pageSize = pageSizePreference(ctx, 'nodes', size => paging.setSize(size));
  const pageCount = muted('');
  const previousPage = button('上一页', () => paging.setPage(paging.page - 1));
  const nextPage = button('下一页', () => paging.setPage(paging.page + 1));
  const sizeFooter = node('div',{className:'a-node-size-footer'});
  const desktopSize = node('div', {className:'a-node-toolbar-size'});
  const compactList = matchMedia('(max-width:40rem)');
  function placeSize() { (compactList.matches ? sizeFooter : desktopSize).append(pageSize.element); }
  compactList.addEventListener('change',placeSize,{signal:ctx.signal});placeSize();
  const pages = node('div', { className: 'a-pagination', hidden: true }, pageCount, actions(previousPage, nextPage));
  let batchBox;
  const cardToggle = button('卡片',event=>void ctx.mutate(event.currentTarget,()=>setView('cards')),{glyph:'grid'});
  const listToggle = button('列表',event=>void ctx.mutate(event.currentTarget,()=>setView('list')),{glyph:'list'});
  const batchToggle = ctx.can('tasks.execute') && button('批量操作', batch, {glyph:'list'});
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
    return ordered.filter(agent => [agent.name, agent.id, ...addressRows(agent).map(row => row.value)].some(value => String(value || '').toLowerCase().includes(query)));
  };
  const percentage=(used,total)=>total>0?Math.min(100,Math.max(0,Number(used)/Number(total)*100)):0;
  function meter(label,value,available,detail){
    const percent=Math.min(100,Math.max(0,Number(value)||0));
    return node('div',{className:'a-probe-meter'},node('div',{className:'a-probe-meter-label'},muted(label),node('strong',{},available?`${percent.toFixed(1)}%`:'—')),
      metricTrack(percent, available),detail&&muted(available?detail:'暂无数据'));
  }
  function metrics(agent){const m=agent.metrics||{},online=agent.status==='online';return node('div',{className:'a-probe-meters'},
    meter('CPU',m.cpu_percent,online&&m.cpu_available),
    meter('内存',percentage(m.memory_used_bytes,m.memory_total_bytes),online&&m.memory_available,`${bytes(m.memory_used_bytes)} / ${bytes(m.memory_total_bytes)}`),
    meter('磁盘',percentage(m.disk_used_bytes,m.disk_total_bytes),online&&m.disk_available,`${bytes(m.disk_used_bytes)} / ${bytes(m.disk_total_bytes)}`));}
  function dragControl(agent) { return dragHandle(agent.id, agent.name); }
  function traffic(agent, key, rate = false) {
    const metrics = agent.metrics || {}, value = metrics[key];
    return metrics.network_available && (!rate || agent.status === 'online' && metrics.network_rate_available !== false) && value != null && Number.isFinite(Number(value))
      ? `${bytes(value)}${rate ? '/s' : ''}` : '—';
  }
  function network(agent){const online=agent.status==='online';
    if(!online)return node('div',{className:'a-probe-network is-offline'},stack(muted('最近在线'),node('strong',{},date(agent.last_seen))),node('div',{className:'a-node-last-traffic'},stack(muted('累计接收'),node('span',{},traffic(agent,'network_rx_bytes'))),stack(muted('累计发送'),node('span',{},traffic(agent,'network_tx_bytes')))));
    const speed=key=>{const value=agent.metrics?.[key];return agent.metrics?.network_available && agent.metrics.network_rate_available!==false && Number.isFinite(value)?(value/1048576).toFixed(2):'—';};
    return node('div',{className:'a-probe-network'},
      stack(node('span',{className:'a-muted a-node-rate-label'},'接收 MiB/s'),node('strong',{},speed('network_rx_bps'))),stack(node('span',{className:'a-muted a-node-rate-label'},'发送 MiB/s'),node('strong',{},speed('network_tx_bps'))),
      ctx.can('metrics.read')&&history.chart(agent.id),ctx.can('metrics.read')&&muted('最近 24 小时'));}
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
  let copiedAddress='', copyTimer;
  ctx.signal.addEventListener('abort',()=>clearTimeout(copyTimer),{once:true});
  function listRate(metrics,key,online) {
    return online && metrics.network_available && metrics.network_rate_available !== false && Number.isFinite(metrics[key]) ? (metrics[key]/1048576).toFixed(2) : '—';
  }
  function addresses(agent) {
    const rows = addressRows(agent).filter(row => row.ok);
    return node('div', { className: 'a-probe-addresses', 'aria-label': '节点 IP 地址', 'data-ip-stack': rows.length === 2 ? 'dual' : rows[0]?.cls || 'none' }, rows.length ? rows.map(row =>
      node('div', { className: 'a-probe-address', 'data-ip-family': row.cls, title: row.source },
        muted(row.label), node('div', { className: 'a-probe-address-value' }, node('span', { dir: 'ltr' }, row.value.split(':').flatMap((part, index, parts) => index < parts.length - 1 ? [part + ':', node('wbr')] : [part])),
          button('', async event => {
            const control = event.currentTarget;
            if (control.disabled) return;
            control.disabled = true;
            try {
              await copyText(row.value,ctx.current);
              if (ctx.current()) {
                for (const previous of results.querySelectorAll('.a-ip-copy[data-copied]')) {
                  previous.removeAttribute('data-copied');
                  previous.replaceChildren(icon('copy'));
                }
                copiedAddress=JSON.stringify([agent.id,row.cls,row.value]);
                control.dataset.copied = 'true';
                control.replaceChildren(icon('check'));
                if (phone.matches && view === 'list') copyStatus.textContent = `${row.label} 已复制`;
                else ctx.announce(`${row.label} 已复制`);
                clearTimeout(copyTimer);
                copyTimer=setTimeout(()=>{copiedAddress='';copyStatus.textContent='';renderSignature=undefined;if(ctx.current())draw(true);},1500);
              }
            } catch {
              if (ctx.current()) ctx.announce('复制失败，请重试。', 'error');
            } finally { if (control.isConnected) control.disabled = false; }
          }, { glyph: copiedAddress===JSON.stringify([agent.id,row.cls,row.value])?'check':'copy', className: 'a-ip-copy', 'data-copied': copiedAddress===JSON.stringify([agent.id,row.cls,row.value]) || undefined, title: `复制 ${row.label}`, 'aria-label': `复制 ${agent.name} 的 ${row.label}：${row.value}` })))) : muted('暂无公网 IP'),
      manualConnectionAddressNote(agent.labels) && node('div', { className: 'a-probe-address-value' }, node('span', { dir: 'ltr' }, muted(manualConnectionAddressNote(agent.labels)))));
  }

  async function load() {
    const sequence = ++loadSequence;
    let received;
    if (ctx.can('tasks.read')) void Promise.all(Object.entries(uninstallTasks).map(async ([key, id]) => {
      try { return [key, id, await ctx.api(`/tasks/${pathID(id)}`)]; }
      catch { return [key, id, null]; }
    })).then(states => {
      if (!ctx.current() || sequence !== loadSequence) return;
      for (const [key, id, task] of states) if (task && taskTerminal(task) && uninstallTasks[key] === id) delete uninstallTasks[key];
      if (loaded) { draw(true); dialogUpdates.forEach(update => update()); }
    });
    try {
      received = await ctx.api('/agents');
      received = list(received);
    }
    catch (error) {
      if (error.status === 403 && ctx.current() && sequence === loadSequence) {
        agents = []; draw(true);
        dialogUpdates.forEach(update => update());
      }
      throw error;
    }
    if (!ctx.current() || sequence !== loadSequence) return;
    const existing = new Map(agents.map(agent => [agent.id, agent]));
    loaded = true;
    agents = received.map(agent => { const current = existing.get(agent.id); if (!current) return agent; for (const name of Object.keys(current)) if (!(name in agent)) delete current[name]; return Object.assign(current, agent); });
    refreshState.textContent = ''; refreshState.hidden = true;
    draw(true);
    dialogUpdates.forEach(update => update());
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
    [agents.length,online,offline].forEach((value,i)=>{const el=counts[i].lastElementChild;if(el.textContent!==String(value))el.textContent=String(value);});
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
    pageSize.element.hidden = view !== 'list';
    pages.hidden = view !== 'list' || paging.last <= 1;
    pageCount.textContent = paging.summary();
    previousPage.disabled = paging.page <= 1; nextPage.disabled = paging.page >= paging.last;
    cardToggle.setAttribute('aria-pressed',String(view==='cards'));listToggle.setAttribute('aria-pressed',String(view==='list'));
    // Only retain the current projection, within this page/account lifetime.
    // Include permissions and formatted time (including relative
    // age), so unchanged payloads never suppress a visible state transition.
    const signature = JSON.stringify([view, controlsLayout, wideList.matches, paging.page, paging.size, Boolean(agents.length), shown,
      ctx.can('agents.read'), ctx.can('agent-config.read'), shown.map(agent => [canManage(agent), date(agent.last_seen)])]);
    // Legacy responses without a resolved region still need their lookup's
    // normal retry/update path. Current API lists always include region_code.
    const regionsResolved = shown.every(agent => Object.hasOwn(agent, 'region_code') || geoRegionDetails(agent.labels?.region_code) || !ctx.can('agents.read'));
    if (regionsResolved && renderSignature === signature) return;
    if(!shown.length){results.replaceChildren(node('p',{className:'a-empty'},agents.length?'没有符合条件的节点':'暂无节点，添加 QAgent 后显示资源状态'));renderSignature = signature;return;}
    if(view==='cards') { liveTable = null; const fresh = node('div',{className:'a-probe-grid'},shown.map(agent=>
      node('article',{className:'a-card a-probe','data-agent-id':agent.id},
        node('header',{className:'a-probe-head'},
          node('div',{className:'a-probe-name'},regionFlag(agent),node('h2',{},expand(agent)),agent.can_manage===false && muted('本人共享实例')), actions(status(agent.status),dragControl(agent))),
        node('div',{className:'a-probe-body'},network(agent),metrics(agent)),
        addresses(agent))));
      const selected=shown.findIndex(a=>a.id===expandedID);
      if(selected>=0)fresh.children[Math.min(shown.length-1,Math.ceil((selected+1)/gridColumns)*gridColumns-1)].after(detail(shown[selected]));
      if (results.firstElementChild?.matches('.a-probe-grid')) patch(results.firstElementChild, fresh); else results.replaceChildren(fresh);
    }
    else{
      const compactMeter = (value, available, detail) => {
        const percent = Math.min(100,Math.max(0,Number(value)||0));
        return node('div',{className:'a-probe-cell',title:available?detail:'暂无数据'},
          node('strong',{},available?`${percent.toFixed(1)}%`:'—'),
          available && metricTrack(percent, true),
          detail&&muted(available?detail:'暂无数据'));
      };
      const separateStatus = wideList.matches;
      const columns=['节点',...(separateStatus ? ['状态'] : []),'公网地址','CPU','内存','磁盘','接收 MiB/s','发送 MiB/s','操作'];
      const rows=shown.map(agent=>{
        const m=agent.metrics||{},online=agent.status==='online';
        const publicAddresses = addresses(agent);
        const network = {dual:'双栈',v4:'仅 IPv4',v6:'仅 IPv6',none:'无公网地址'}[publicAddresses.dataset.ipStack];
        const state = status(agent.status);
        const shared = agent.can_manage === false && node('span',{className:'a-muted','data-owned':'false'},'共享实例');
        const metadata = actions(!separateStatus && state, phone.matches && node('span',{className:'a-muted a-phone-network'},network), shared,
          phone.matches && agent.status==='offline' && node('time',{className:'a-muted a-phone-seen',title:date(agent.last_seen)},date(agent.last_seen).split(' · ').at(-1)));
        const identity=node('div',{className:'a-probe-identity','data-agent-id':agent.id},
          node('div',{className:'a-probe-name'},regionFlag(agent),expand(agent)), metadata.childElementCount > 0 && metadata);
        const identityCells = [identity];
        if (separateStatus) {
          state.classList.add('a-list-state');
          state.prepend(icon(online ? 'circle-check' : agent.status === 'offline' ? 'circle-minus' : 'circle-help'));
          identityCells.push(state);
        }
        const rowActions = actions(button('',()=>toggleDetails(agent),{glyph:'chevron','aria-label':expandedID===agent.id?'收起详情':'展开详情','aria-expanded':String(expandedID===agent.id)}),dragControl(agent));
        if (agent.status === 'offline') {
          return [...identityCells, publicAddresses,
            node('td',{colspan:3},muted('最近在线 · '+date(agent.last_seen))),
            node('td',{colspan:2},muted('暂无实时速率')),rowActions];
        }
        return [...identityCells,publicAddresses,compactMeter(m.cpu_percent,online&&m.cpu_available),
          compactMeter(percentage(m.memory_used_bytes,m.memory_total_bytes),online&&m.memory_available),
          compactMeter(percentage(m.disk_used_bytes,m.disk_total_bytes),online&&m.disk_available),
          listRate(m,'network_rx_bps',online),listRate(m,'network_tx_bps',online),rowActions];
      });
      if(liveTable && results.contains(liveTable) && liveTable.dataset.statusColumn === String(separateStatus)){
        liveTable.updateRows(rows);
      }else{
        liveTable=table(columns,rows,{paginate:false,label:'节点监控',columnWidths:[...(separateStatus ? ['18.8%','7%','29%'] : ['20.7%','34.1%']),'7.4%','7.4%','8.7%','8.55%','8.55%','4.7%'],rowKey:row=>row[0].dataset.agentId,
          afterRow(row) {
            if (row[0].dataset.agentId !== expandedID) return;
            const selected = agents.find(agent => agent.id === expandedID);
            if (selected) return node('tr', {className:'a-node-detail-row', 'data-refresh-key':'detail-'+expandedID},
              node('td',{colspan:columns.length},detail(selected,true)));
          },
        });
        liveTable.dataset.statusColumn = String(separateStatus);
        results.replaceChildren(node('div',{className:'a-card a-probe-list'},liveTable));
      }

    }
    history.update(results);
    renderSignature = signature;
  }

  function command(created) {
    const value = enrollmentInstallCommand(created);
    ctx.dialog('QAgent 安装命令', stack(code(value), actions(button('复制命令', event => void ctx.mutate(event.currentTarget, async () => {
      await copyText(value); ctx.announce('安装命令已复制');
    }), {tone:'primary',glyph:'copy'}))),{surface:'a-node-sheet a-command-sheet',glyph:'terminal'});
  }
  async function enrollment() {
    const records = node('div', { className: 'a-traffic-list' }, muted('正在读取添加记录…'));
    const historyTitle = node('summary', {}, '添加记录');
    const history = node('details', { className: 'a-disclosure' }, historyTitle, node('div', { className: 'a-disclosure-body' }, records));
    let changed = false;
    async function reload() {
      const tokens = list(await ctx.api('/enrollment-tokens'));
      if (!ctx.current() || !box.isConnected) return;
      historyTitle.textContent = `添加记录 · ${tokens.length}`;
      records.replaceChildren(table(['节点', '添加时间', '状态', '操作'], tokens.map(token => [nodeName(ctx, {...(agents.find(item => item.id === token.agent_id) || {region_code:''}),name:token.name}), date(token.created_at), badge(token.revoked_at ? '已撤销' : token.used_count ? '已接入' : '等待接入', token.revoked_at ? '' : token.used_count ? 'ok' : 'warn'), actions(
        token.command_available && button('安装命令', event => void ctx.mutate(event.currentTarget, async () => {
          const created = await ctx.api(`/enrollment-tokens/${pathID(token.id)}/command`, { method: 'POST' });
          if (!ctx.current() || !box.open) return;
          changed = false; ctx.setDirty(false); box.close(); command(created);
        })),
        button('删除记录', async event => {
          const control = event.currentTarget;
          if (!await ctx.confirm('删除此添加记录？已接入的节点不会被卸载。', '删除记录') || !ctx.current()) return;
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
    const box = ctx.dialog('添加节点', form, {surface:'a-node-sheet a-enroll-sheet',glyph:'plus'});
    form.lastElementChild.prepend(button('取消', () => box.onRequestClose()));
    box.onRequestClose = async () => {
      if (changed && !await ctx.confirm('放弃未保存的节点添加信息？', '放弃更改', {surface:'a-node-sheet a-confirm-sheet',glyph:'plus'})) return;
      ctx.setDirty(false); box.close();
    };
    box.addEventListener('close', () => ctx.setDirty(false), { once: true });
    void reload().catch(error => {
      if (ctx.current() && box.open && error.name !== 'AbortError') records.replaceChildren(notice(error.message));
    });
  }
  function directory() {
    let entries = [];
    const content = node('div', {}, loadingTable(['节点', '所有者', '状态', '内核', '操作'], '节点目录'));
    const body = stack(content);
    const box = ctx.dialog('节点目录', body, {surface:'a-node-sheet a-directory-sheet', glyph:'server'});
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
  async function settings(agent, ctx = nodeDialogContext(pageContext,agent), initialPanel = 'node') {
    const base = `/agents/${pathID(agent.id)}`;
    const manage = canManage(agent);
    const settingsScope = () => JSON.stringify([agent.can_manage !== false, agent.owner_id || '', agent.shared_allocation?.owner_id || '',
      engineIDs.map(engine => agent.runtime?.[engine]?.instance?.id || '')]);
    const openedScope = settingsScope();
    const renderAllocation = () => agent.shared_allocation && section('共享范围', node('div', { className: 'a-card-body' }, stack(
      node('p', {}, muted(`所有者 · ${agent.shared_allocation.owner_username || '—'}`)),
      node('p', {}, muted(`端口 · ${formatSharedPorts(agent.shared_allocation.ports) || '未分配'}`)),
      muted(`流量 · ${bytes(agent.shared_allocation.used_bytes)} / ${agent.shared_allocation.limit_bytes ? bytes(agent.shared_allocation.limit_bytes) : '不限量'}`),
    )));
    const allocation = renderAllocation();
    const sections = [], settingsUpdates = [], capabilities = new Map();
    let savingCapabilities = false, savingNode = false, address, zone;
    let savedName = agent.name, savedVisibility = Boolean(agent.admin_hidden);
    const available = () => ctx.current() && box.open && settingsScope() === openedScope && agents.includes(agent) && canManage(agent);
    const nodeForm = agent.can_manage !== false ? ctx.form([], '保存并应用', async () => {
      if (!available() || savingNode) return;
      const name = nodeForm.elements.name?.value.trim();
      if (name != null && (!name || [...name].length > 100 || /[\u0000-\u001f\u007f-\u009f]/u.test(name))) throw new Error('节点名称须为 1–100 个字符，且不能包含控制字符');
      const addressChanged = address?.dirty();
      const nameChanged = name != null && name !== savedName;
      const visibility = nodeForm.elements.admin_hidden?.checked;
      const visibilityChanged = visibility != null && visibility !== savedVisibility;
      const zoneChanged = zone?.dirty();
      if (addressChanged && !await ctx.confirm('更改节点默认地址将影响继承它的客户端配置，独立端口覆盖保持不变。', nodeForm.elements.node_address_mode.value === 'auto' ? '恢复自动获取' : '保存并应用') || !available()) return;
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
          box.querySelector('.a-dialog-head .a-probe-name')?.replaceWith(nodeName(ctx, agent));
          updateTitle(); savedCount++;
        }
        if (visibilityChanged) {
          const saved = await ctx.api(`${base}/visibility`, { method: 'PUT', body: { admin_hidden: visibility } });
          if (!available()) return;
          savedVisibility = agent.admin_hidden = Boolean(saved.admin_hidden); savedCount++;
        }
        if (!available()) return;
        if (zone && (zoneChanged || !addressChanged && !nameChanged && !visibilityChanged)) { await zone.save(); savedCount++; }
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
      sections.push(section('节点资料', node('div', { className: 'a-card-body' }, stack(
        nameField, button('国家／地区', () => chooseRegion(agent)), address.view, visibilityField,
      ))));
      settingsUpdates.push(() => {
        const name = nameField.querySelector('input');
        if (!savingNode && name.value === savedName) { name.value = agent.name; savedName = agent.name; }
        const visibility = visibilityField?.querySelector('input');
        if (visibility && !savingNode && visibility.checked === savedVisibility) { visibility.checked = Boolean(agent.admin_hidden); savedVisibility = Boolean(agent.admin_hidden); }
      });
      for (const engine of agent.supported_capabilities || engineIDs) {
        const inputField = field('启用内核能力', `capability:${engine}`, agent.capabilities.includes(engine), { type: 'checkbox' });
        const input = inputField.querySelector('input');
        input.dataset.engineCapability = engine;
        const transitionState = notice('');
        const task = button('查看启停任务', () => taskDetail(ctx, capability.taskID));
        const capability = { input, view: stack(inputField, transitionState, actions(task)), saved: input.checked, failure: '', taskID: '' };
        const update = () => {
          const latest = agent.capabilities.includes(engine), transition = agent.capability_transitions?.[engine];
          const waiting = ['pending', 'running'].includes(transition?.status);
          if (!savingCapabilities && !capability.failure && (waiting || input.checked === capability.saved || input.checked === latest)) {
            input.checked = latest; capability.saved = latest;
          }
          input.disabled = !canManage(agent) || waiting || savingCapabilities;
          capability.taskID = transition?.task_id || capability.taskID;
          task.hidden = !ctx.can('tasks.read') || !capability.taskID;
          transitionState.textContent = capability.failure || (waiting ? `${transition.enabled ? '启动' : '停止'}${transition.status === 'pending' ? '排队中' : '执行中'}`
            : ['failed', 'canceled'].includes(transition?.status) ? `上次启停失败或取消${transition.error ? `：${transition.error}` : ''}` : '');
        };
        input.addEventListener('change', () => { capability.failure = ''; update(); updateCapabilitySave(); });
        settingsUpdates.push(update); capabilities.set(engine, capability); update();
      }
    }
    if (agent.can_manage !== false) {
      zone = nodeTimeZone(ctx, agent, () => canManage(agent), nodeForm);
      sections.push(node('details',{className:'a-node-fold'},node('summary',{},'时区'),zone.view)); settingsUpdates.push(zone.update);
    }
    const runtimes = stack();
    const picker = field('内核','settings_engine','',{options:[]});
    const engineSelect = picker.querySelector('select');
    function showEngine() {
      for (const [engine,view] of coreViews) view.card.hidden = engine !== engineSelect.value;
    }
    engineSelect.addEventListener('change',showEngine);
    const coreViews = new Map();
    const renderRuntimes = () => {
      const engines = [...new Set([...capabilities.keys(), ...(agent.capabilities || []), ...(agent.can_manage !== false ? Object.keys(agent.runtime || {}).filter(engine => agent.runtime[engine]?.installed) : [])])];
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
          const serviceButton = action => button(actionName(action), async event => {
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
          const install = button(runtime.installed ? '切换版本' : agent.can_manage === false ? '准备内核' : '安装内核', () => installCore(agent, engine), { disabled: Boolean(reason), title: reason || '安装或切换内核版本' });
          const uninstall = runtime.installed && button('卸载内核', async event => {
            const control = event.currentTarget;
            const key = coreKey(agent, engine);
            if (actionBusy.has(key) || uninstallReason()) return;
            actionBusy.add(key); control.disabled = true;
            try {
              if (!await ctx.confirm(`卸载 ${engine}？目标服务会停止，内核文件将删除，已保存配置保留。`, '卸载内核') || !ctx.current()) return;
              await ctx.mutate(null, async () => { await load(); if (ctx.current() && !uninstallReason()) await submit(agent, engine, 'uninstall'); });
            } finally { actionBusy.delete(key); if (ctx.current()) dialogUpdates.forEach(update => update()); }
          }, { tone: 'danger', disabled: busy || uninstallReason() });
          const serviceRow = (label, ...items) => node('div',{className:'a-core-action-row'},muted(label),actions(items));
          return stack(
            actions(instance ? badge(instance.label, instance.tone) : status(runtime.service_status === 'running' ? 'active' : runtime.service_status), !enabled && badge('能力已关闭', 'warn')),
            node('details',{className:'a-node-fold'},node('summary',{},'安装信息'),
              muted(runtime.version || (runtime.installed === true ? '版本未上报' : runtime.installed === false ? '尚未安装' : '安装状态未知')),
              instance?.version && muted(instance.version)),
            instance?.reason && notice(instance.reason),
            runtime.existing_config_unsupported_reason && notice(runtime.existing_config_unsupported_reason),
            runtime.imported_resource_update_error && notice(runtime.imported_resource_update_error),
            serviceRow('服务状态', serviceButton('status')),
            serviceRow('服务启停', ...['start','stop','restart'].map(serviceButton)),
            serviceRow('安装管理',install),
            (enabled && ctx.can('agent-config.read') || runtime.existing_config_available && ctx.can('host.manage',agent)) && serviceRow('配置', enabled && ctx.can('agent-config.read') && link('编辑配置', `#live-config?agent=${pathID(agent.id)}&engine=${engine}`),
              runtime.existing_config_available && ctx.can('host.manage', agent) && link('导入系统配置', `#live-config?agent=${pathID(agent.id)}&engine=${engine}&source=import`)),
            agent.can_manage !== false && uninstall && serviceRow('移除内核',uninstall),
          );
        };
        let view = coreViews.get(engine);
        if (!view) {
          const service = renderService();
          const card = section(engine, node('div', { className: 'a-card-body a-stack' }, capabilities.get(engine)?.view, service));
          card.dataset.refreshKey = engine;
          view = { card, service }; coreViews.set(engine, view); runtimes.append(card);
        } else patch(view.service, renderService());
        view.card.dataset.coreInstalled = typeof agent.runtime?.[engine]?.installed === 'boolean' ? agent.runtime[engine].installed ? '1' : '0' : 'unknown';
        view.card.dataset.capabilityEnabled = agent.capabilities?.includes(engine) ? '1' : '0';
      }
      if (!engines.length && !runtimes.firstChild) runtimes.append(muted('暂无可用内核'));
      else if (engines.length && runtimes.firstChild?.nodeName === 'SPAN') runtimes.firstChild.remove();
      const selected = engineSelect.value;
      if (engines.join() !== [...engineSelect.options].map(option => option.value).join()) {
        for (const option of [...engineSelect.options]) option.remove();
        engineSelect.append(...engines.map(engine => new Option(engine,engine)));
        engineSelect.value = engines.includes(selected) ? selected : engines[0] || '';
      }
      picker.hidden = engines.length < 2;
      runtimes.classList.toggle('a-selected-runtime', !picker.hidden);
      showEngine();
    };
    const changedCapabilities = () => [...capabilities].filter(([, capability]) => !capability.input.disabled && capability.input.checked !== agent.capabilities.includes(capability.input.dataset.engineCapability));
    const capabilityForm = manage && ctx.form([runtimes], '保存内核能力', async () => {
      if (!box.open || settingsScope() !== openedScope || !canManage(agent)) return;
      const changes = changedCapabilities().map(([engine, capability]) => ({ engine, capability, enabled: capability.input.checked }));
      if (!changes.length) return;
      savingCapabilities = true; settingsUpdates.forEach(update => update());
      let failures = 0;
      try {
        for (const { engine, capability, enabled } of changes) {
          if (!ctx.current() || !box.open || settingsScope() !== openedScope || !canManage(agent)) return;
          try {
            const received = await ctx.api(`${base}/capabilities/${engine}`, { method: 'PUT', body: { enabled } });
            if (!ctx.current() || !box.open || settingsScope() !== openedScope || !canManage(agent)) return;
            capability.failure = ''; capability.taskID = received.task_id || '';
            capability.saved = received.enabled; capability.input.checked = received.enabled;
          } catch (error) {
            if (error.name === 'AbortError') throw error;
            capability.failure = error.message; failures++;
          }
        }
        await load();
        if (ctx.current() && box.open) ctx.announce(failures ? '部分内核能力保存失败' : '内核能力已提交', failures ? 'error' : undefined);
      } finally {
        savingCapabilities = false;
        if (ctx.current() && box.open) { settingsUpdates.forEach(update => update()); updateCapabilitySave(); }
      }
    });
    function updateCapabilitySave() {
      if (capabilityForm) capabilityForm.querySelector('[type=submit]').disabled = savingCapabilities || !canManage(agent) || !changedCapabilities().length || capabilityForm.getAttribute('aria-busy') === 'true';
    }
    if (capabilityForm) {
      capabilityForm.querySelector('[type=submit]').addEventListener('mutationend', updateCapabilitySave);
      settingsUpdates.push(updateCapabilitySave); updateCapabilitySave();
    }
    const corePanel = stack(picker, capabilityForm || runtimes);
    corePanel.dataset.settingsPanel = 'core'; corePanel.setAttribute('role', 'region'); corePanel.setAttribute('aria-label', '内核设置'); corePanel.hidden = true;
    renderRuntimes();
    const renderNodeOperations = () => actions(
      ctx.can('metrics.read') && button('查看指标历史',()=>nodeMetrics(ctx,agent)),
      ctx.can('host.manage',agent) && button('升级 Agent',async event=>{
        const control=event.currentTarget;
        if(!await ctx.confirm('升级此节点的 QAgent？替换后自动重连，期间节点会短暂离线。','升级 Agent')||!ctx.current())return;
        await ctx.mutate(control,()=>submit(agent,undefined,'upgrade-agent'));
      },{disabled:agent.status!=='online'||!agent.features?.includes('agent-self-upgrade-v1'),title:agent.features?.includes('agent-self-upgrade-v1')?'升级 QAgent':'当前 Agent 需重新执行安装命令'}),
      manage && agent.enrollment_command_available && button('查看安装命令', event => void ctx.mutate(event.currentTarget, async () => command(await ctx.api(`${base}/enrollment-command`, { method: 'POST' })))),
      manage && nodeDeleteControl(ctx, agent, { available: () => box.open && settingsScope() === openedScope && canManage(agent), onDeleted() {
        agents = agents.filter(value => value.id !== agent.id); box.close(); draw(true);
      }, refresh: load }),
    );
    const nodeOperations = renderNodeOperations();
    const operations = nodeOperations.childElementCount > 0 && section('节点操作', node('div', { className: 'a-card-body' }, nodeOperations));
    const details = sections.length > 1 ? grid(sections) : stack(sections);
    if (nodeForm) {
      nodeForm.querySelector('fieldset').append(details);
      nodeForm.querySelector('[type=submit]').disabled = !manage;
    }
    const proxies = agent.can_manage !== false && nodeProxyManager(ctx, agent,
      () => ctx.current() && box.open && settingsScope() === openedScope && agents.includes(agent), () => box.close());
    if (proxies) settingsUpdates.push(proxies.render);
    let occupancy;
    if (ctx.can('agent-config.read')) {
      const portField = field('公网 TCP 端口', 'tls_public_port', '443', { type: 'number', min: 1, max: 65535, required: true });
      const result = node('div', { role: 'status', 'aria-live': 'polite' });
      const input = portField.querySelector('input');
      const query = button('查询占用', async () => {
        if (!input.reportValidity()) return;
        const port = input.valueAsNumber;
        query.disabled = true;
        result.textContent = '正在查询';
        try {
          const data = await ctx.api(`${base}/tls-ports/${port}`);
          if (!box.open || !ctx.current() || settingsScope() !== openedScope) return;
          const states = { partial: '部分占用不可见或检查不完整', visible_in_use: '当前可见实例占用', observed_free: '最近监听观测确认空闲', unconfirmed: '缺少可确认空闲的监听观测' };
          result.textContent = `${port} · 可见 TLS 路径 ${data.visible_routes} 条 · ${states[data.state] || '证据不足'}`;
        } catch (error) {
          if (box.open && ctx.current()) result.textContent = '端口占用查询失败';
        } finally {
          query.disabled = false;
        }
      });
      occupancy = section('TLS 端口占用', node('div', { className: 'a-card-body a-stack' }, portField, actions(query), result));
    }
    const secondary = [allocation, proxies && node('details',{className:'a-node-fold a-proxy-fold'},node('summary',{},'代理组件'),proxies.element),
      occupancy && node('details',{className:'a-node-fold'},node('summary',{},'端口占用'),occupancy),operations];
    if (nodeForm) nodeForm.querySelector('fieldset').append(...secondary.filter(Boolean));
    const nodePanel = nodeForm ? stack(nodeForm) : stack(details,secondary);
    nodePanel.dataset.settingsPanel = 'node'; nodePanel.setAttribute('role', 'region'); nodePanel.setAttribute('aria-label', '节点设置');
    let activePanel = 'node';
    const scrollPositions = { node: 0, core: 0 };
    const updateTitle = () => { box.setHeading?.(activePanel === 'node' ? '节点设置' : '内核设置'); };
    const selectPanel = value => {
      scrollPositions[activePanel] = box.scrollTop; activePanel = value;
      nodePanel.hidden = value !== 'node'; corePanel.hidden = value !== 'core';
      nodeTab.setAttribute('aria-pressed', String(value === 'node')); coreTab.setAttribute('aria-pressed', String(value === 'core'));
      updateTitle(); box.scrollTop = scrollPositions[value];
    };
    const nodeTab = button('节点设置', () => selectPanel('node'), { 'aria-pressed': 'true' });
    const coreTab = button('内核设置', () => selectPanel('core'), { 'aria-pressed': 'false' });
    const navigation = actions(nodeTab, coreTab);
    navigation.dataset.settingsNavigation = ''; navigation.setAttribute('role', 'group'); navigation.setAttribute('aria-label', '设置分区');
    const box = ctx.dialog(`${agent.name} · 节点设置`, stack(navigation, nodePanel, corePanel), {surface:'a-node-sheet a-settings-sheet', glyph:'settings'});
    for (const form of [nodeForm,capabilityForm].filter(Boolean)) {
      form.lastElementChild.prepend(button('取消', () => box.onRequestClose()));
    }
    if(initialPanel==='core')selectPanel('core');
    if (proxies) box.addEventListener('close', proxies.dispose, { once: true });
    const nodeDirty = () => address?.dirty() || zone?.dirty() || nodeForm?.elements.name && nodeForm.elements.name.value !== savedName || nodeForm?.elements.admin_hidden && nodeForm.elements.admin_hidden.checked !== savedVisibility;
    box.onRequestClose = async () => {
      if ((nodeDirty() || changedCapabilities().length) && !await ctx.confirm('存在未保存的设置更改，确定关闭？', '放弃更改', {surface:'a-node-sheet a-confirm-sheet',glyph:'settings'})) return;
      if (ctx.current()) box.close();
    };
    const update = () => {
      if (!box.open || !ctx.current()) { dialogUpdates.delete(update); return; }
      if (!agents.some(value => value.id === agent.id) || settingsScope() !== openedScope || manage && !canManage(agent)) { box.close(); dialogUpdates.delete(update); return; }
      if (allocation) patch(allocation, renderAllocation());
      patch(nodeOperations, renderNodeOperations());
      settingsUpdates.forEach(refresh => refresh());
      renderRuntimes();
    };
    settingsUpdates.forEach(refresh => refresh());
    if (nodeForm) for (const event of ['input', 'change']) nodeForm.addEventListener(event, () => ctx.setDirty(Boolean(nodeDirty())));
    nodeForm?.querySelector('[type=submit]').addEventListener('mutationend', () => { if (ctx.current() && box.open) ctx.setDirty(Boolean(nodeDirty())); });
    box.addEventListener('close', () => { if (ctx.current()) ctx.setDirty(false); }, { once: true });
    dialogUpdates.add(update);
    box.addEventListener('close', () => dialogUpdates.delete(update), { once: true });
    const dispose = () => { dialogUpdates.delete(update); box.close(); };
    ctx.signal.addEventListener('abort', dispose, { once: true });
    box.addEventListener('close', () => ctx.signal.removeEventListener('abort', dispose), { once: true });
  }
  function installCore(agent, engine, ctx = nodeDialogContext(pageContext, agent)) {
    const shared = agent.can_manage === false;
    const scope = target => JSON.stringify([target.can_manage !== false, target.owner_id || '', target.shared_allocation?.owner_id || '', target.runtime?.[engine]?.instance?.id || '']);
    const openedScope = scope(agent);
    const custom = field('指定版本', 'custom_version', '', { placeholder: '软件发行版本' });
    const source = field('开发版来源', 'core_source', 'official', { options: [['official', 'MetaCubeX 官方'], ['mirror', 'vernesong 镜像（第三方）']], hint: '使用第三方镜像需先升级 Agent。' });
    const feedback = notice('');
    const targetForSubmit = async values => {
      const received = list(await ctx.api('/agents'));
      if (!ctx.current() || !box.open) return;
      const latest = received.find(item => item.id === agent.id);
      const reason = !latest || scope(latest) !== openedScope ? '节点授权或实例已变化，请重新打开安装窗口。' : coreInstallBlockReason(latest, engine, ctx.can);
      if (reason) throw new Error(reason);
      if (shared && values.release_channel !== 'stable') throw new Error('共享实例仅可准备稳定版内核。');
      if (coreSourceForInstall(engine, values.release_channel, values.core_source) === 'mirror' && !latest.features?.includes('mihomo-development-source-v1')) throw new Error('使用第三方镜像需先升级 Agent。');
      return latest;
    };
    const form = ctx.form([
      field('发行通道', 'release_channel', 'stable', { options: shared ? [['stable', '稳定版']] : [['stable', '稳定版'], ...(engine === 'mihomo' ? [['development', '开发版']] : []), ['custom', '指定版本']] }), custom, source, feedback,
    ], shared ? '准备内核' : '提交安装', async values => {
      if (!await targetForSubmit(values)) return;
      if (values.release_channel === 'custom' && !values.custom_version.trim()) throw new Error('请输入软件发行版本');
      if (!await ctx.confirm(shared ? '准备缺少的稳定版内核？已有版本会复用。' : '安装完成后将重启对应内核服务，确定继续？', '提交安装') || !ctx.current()) return;
      if (!await targetForSubmit(values)) return;
      const task = await ctx.api('/tasks', { method: 'POST', body: { agent_id: agent.id, engine, action: 'install', core_version: values.release_channel === 'custom' ? values.custom_version.trim() : values.release_channel, core_source: coreSourceForInstall(engine, values.release_channel, values.core_source) } });
      feedback.textContent = ''; ctx.announce('安装任务已提交');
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
    const box = ctx.dialog(`${agent.name} · ${engine}`, form, {surface:'a-node-sheet',glyph:'cpu'});
    form.querySelector(':scope > .a-actions:last-child').prepend(button('取消', () => box.querySelector('[aria-label=关闭]').click()));
    const update = () => {
      if (!ctx.current() || !agents.includes(agent) || scope(agent) !== openedScope) box.close();
      else sync();
    };
    dialogUpdates.add(update);
    box.addEventListener('close', () => dialogUpdates.delete(update), { once: true });
  }
  function batch() {
    if (batchBox?.isConnected) { batchBox.focus(); return; }
    batchBox = openNodeBatch(ctx, (value = agents) => orderNodesBySavedOrder(value, ordering.ids()));
  }

  const failedRefresh = error => { refreshState.hidden = false; refreshState.textContent = error?.status === 403 ? '节点访问权限已变化' : loaded ? '更新失败，保留上次数据' : '节点读取失败，请重试'; };
  poll({ ...ctx, onRefreshError: failedRefresh }, async () => { if (loaded) await load(); });
  ctx.onRefresh(async () => { try { await load(); } catch (error) { if (ctx.current()) failedRefresh(error); throw error; } });
  results.append(loadingTable(['节点','状态','CPU','内存','磁盘','网络收发','操作'], '节点监控'));
  search.querySelector('input').addEventListener('input', draw);
  const deepID = location.hash.match(/^#(?:settings-node-|node-(?!settings(?:\?|$)))([^?]+)/)?.[1]
    || new URLSearchParams(location.hash.split('?')[1] || '').get('agent');
  let openedDeep = false;
  const nodeRead = readRegion(ctx, '节点', async () => { try { await load(); } catch (error) { if (ctx.current()) failedRefresh(error); throw error; } }, () => {
    if (deepID && !openedDeep) {
      openedDeep = true;
      const agent = agents.find(agent => agent.id === deepID);
      if (agent) settings(agent);
      else ctx.dialog('节点不可用', notice('节点不存在或当前账号没有访问权限。'));
    }
  }, {view:results});
  const preferenceRead = readRegion(ctx, '视图偏好', signal => ctx.api('/preferences/node-view', { signal }), value => {
    preference = value; view = value.view === 'list' ? 'list' : 'cards';
    cardToggle.disabled = listToggle.disabled = false; draw();
  });
  cardToggle.disabled = listToggle.disabled = true;
  const orderRead = readRegion(ctx, '节点排序', () => ordering.load(), () => draw(true));
  void nodeRead.load(); void preferenceRead.load(); void orderRead.load();
  ctx.onRefresh(() => Promise.all([nodeRead.load(), !preference && preferenceRead.load(), orderRead.load()]));
  const add=ctx.can('enrollment.manage')&&button('添加节点',enrollment,{tone:'primary',glyph:'plus'});
  const directoryButton=ctx.can('users.manage')&&button('节点目录',directory,{glyph:'server'});
  const more=button('更多操作',()=>{
    const menu=stack(), box=ctx.dialog('节点操作',menu,{surface:'a-node-sheet a-node-menu',glyph:'more'});
    const item = (label, hint, glyph, run) => button([stack(node('strong',{},label),muted(hint)),icon('chevron')],
      () => {box.addEventListener('close',run,{once:true});box.close();}, {glyph,'aria-label':label});
    if(directoryButton) menu.append(item('节点目录','查看节点及所有者','server',directory));
    if(batchToggle) menu.append(item('批量操作','选择可执行操作的节点','list',batch));
    if(view==='list') {
      const slot=pageSize.element.parentNode;
      menu.append(pageSize.element);
      box.addEventListener('close',()=>{if(ctx.current() && slot)placeSize();},{once:true});
    }
  },{glyph:'more',className:'a-node-more'});
  const summaryRow = node('div',{className:'a-node-summary'},summary,add);
  const views = node('div',{className:'a-view-control'},cardToggle,listToggle);
  const tools = actions(directoryButton,batchToggle,views,more);
  const toolbar = node('div',{className:'a-probe-toolbar'},search,desktopSize,tools);
  const phoneStatus = node('div',{className:'a-phone-status',hidden:true});
  const page=stack(summaryRow,toolbar,phoneStatus,nodeRead.element,preferenceRead.element,pageSize.status,orderRead.element,refreshState,results,sizeFooter,pages,copyStatus);
  page.classList.add('a-nodes-page');
  function placeControls() {
    const next = view === 'list' && phone.matches ? (shortLandscape.matches ? 'wide-phone' : 'phone') : 'standard';
    if (next === controlsLayout) return;
    controlsLayout = next;
    const compact = next !== 'standard', landscape = next === 'wide-phone';
    page.classList.toggle('a-phone-node-list',compact);
    page.classList.toggle('a-phone-landscape',landscape);
    summaryRow.hidden=compact;phoneStatus.hidden=!compact;toolbar.hidden=landscape;
    more.hidden=!compact && !directoryButton && !batchToggle && view!=='list';
    if (compact) {
      phoneStatus.append(summary);
      counts[0].classList.add('a-phone-total');
      const headerItems = [counts[0]];
      if (landscape) headerItems.push(search,views,more);
      else { toolbar.prepend(search);toolbar.append(more);phoneStatus.append(views); }
      if (add) headerItems.push(add);
      ctx.pageActions(...headerItems);
    } else {
      ctx.pageActions(); counts[0].classList.remove('a-phone-total');summary.prepend(counts[0]);
      summaryRow.prepend(summary);if(add)summaryRow.append(add);
      toolbar.prepend(search);tools.append(views,more);
    }
  }
  for (const query of [phone,shortLandscape,wideList]) query.addEventListener('change',()=>draw(true),{signal:ctx.signal});
  results.addEventListener('click',event=>{
    if (!phone.matches || view !== 'list') return;
    if (expandedID && event.target.closest('.a-phone-detail a[href^="#"]') && ctx.session?.username) {
      const scroller=results.querySelector('.a-table-scroll');
      window.history.replaceState({...window.history.state,phoneNodeList:{account:ctx.session.username,id:expandedID,scroll:scroller.scrollTop,anchor:returnScroll}},'');
    }
    if(event.target.closest('button,a,input,select,.a-node-detail-row')) return;
    const row=event.target.closest('tr[data-refresh-key]');
    const agent=row && agents.find(item=>item.id===row.dataset.refreshKey);
    if(agent)toggleDetails(agent);
  },{signal:ctx.signal});
  controlsReady=true;placeControls();
  return page;
}

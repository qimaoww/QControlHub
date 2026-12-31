import { settleHistorySelection } from "../modules/read-coordinator.js";
import { positionElement } from './motion.js';
import { node, button, icon, field, muted, empty } from './ui.js';
import { nodeName } from './node-region.js';
import { beginRead, skeletonBlock } from './loading.js';
import { measurementText, measurementNodeName } from './network-tools-privacy.js';
import { downloadMeasurementImage } from './network-tools-export.js';
import { measurementReport, metricValue } from './measurement-reports.js';

const tools = {ping:'Ping',traceroute:'路由追踪',mtr:'MTR','iperf3-tcp':'iperf3 TCP','iperf3-udp':'iperf3 UDP'};
const statuses = {succeeded:'已完成',failed:'测试失败',canceled:'已停止',unreached:'未到达'};
const recordsURL = '/network-diagnostics/records';
const canceled = e => e.intentionalCancellation || e.name === 'AbortError';
const box = (className, ...children) => node('div', {className}, children);
const label = entry => tools[entry.tool === 'iperf3' ? `iperf3-${entry.protocol}` : entry.tool];

export function measurementParameters(request, masked, byteLimit) {
  const p = request.parameters;
  const fields = [['来源地址',request.node1.address],['目标地址',request.node2.address],['协议',p.protocol.toUpperCase()]];
  if (request.nodes?.length > 2) {
    fields.splice(0,2,...request.nodes.map((ep,index) => [`节点 ${index+1}`,ep.address]));
  }
  if (p.protocol !== 'icmp') fields.push(['目标端口',p.port]);
  if (p.tool === 'iperf3') fields.push(['时长',`${p.duration} s`],['并发流',p.streams],['带宽',p.bandwidth ? `${p.bandwidth} bit/s` : '默认'],['方向',p.reverse ? '反向' : '正向']);
  else fields.push([p.tool === 'mtr' ? '轮数' : '探测次数',p.count],['间隔',`${p.interval_ms} ms`],['单次超时',`${p.timeout_ms} ms`]);
  if (['traceroute','mtr'].includes(p.tool)) fields.push(['最大跳数',p.max_hops],['IP 查询',p.provider]);
  if (byteLimit > 0) fields.push(['共享流量预算',`${byteLimit/1048576} MiB`]);
  fields.push(['数据长度',`${p.size} 字节`]);
  return box('mr-params',fields.map(([name,value]) => box('mr-param',muted(name),measurementText(String(value),masked))));
}

export function measurementRow(entry, time, endpoints, core, current, choose) {
  return node('button',{type:'button',className:'mr-row','data-record-id':entry.id,'aria-current':String(current),onclick:choose},
    icon('check'),node('time',{dateTime:entry.created_at},time),node('b',{},label(entry)),
    endpoints,node('b',{'data-state':entry.status},core));
}

// A native popover handles light dismissal and Escape, including inside the
// mobile shell. Keep it in the archive subtree for its theme and lifetime.
export function measurementMenu(trigger, panel, signal, alignEnd = false) {
  panel.setAttribute('popover', 'auto');
  trigger.popoverTargetElement = panel;
  trigger.setAttribute('aria-expanded', 'false');
  function position() {
    if (!panel.matches(':popover-open')) return;
    const anchor = trigger.getBoundingClientRect();
    const left = Math.max(8, Math.min(alignEnd ? anchor.right - panel.offsetWidth : anchor.left, innerWidth - panel.offsetWidth - 12));
    const above = anchor.top > innerHeight - anchor.bottom && innerHeight - anchor.bottom < 200;
    const available = above ? anchor.top : innerHeight - anchor.bottom;
    positionElement(panel, {left, maxHeight: Math.max(80, Math.min(available - 18, innerHeight * .7))});
    positionElement(panel, {top: above ? anchor.top - panel.offsetHeight - 8 : anchor.bottom + 8});
  }
  panel.addEventListener('beforetoggle', event => {
    if (event.newState === 'open') requestAnimationFrame(position);
  });
  panel.addEventListener('toggle', event => {
    trigger.setAttribute('aria-expanded', String(event.newState === 'open'));
    if (event.newState === 'open') {
      position();
      const selected = panel.querySelector('[aria-current=true]');
      if (selected) {
        panel.scrollTop = selected.offsetTop - (panel.clientHeight - selected.offsetHeight) / 2;
        selected.focus({preventScroll:true});
      } else panel.querySelector('select')?.focus({preventScroll:true});
    }
  });
  window.addEventListener('resize', position, {signal});
  window.addEventListener('scroll', position, {signal, capture:true});
  return panel;
}

export function measurementArchive(ctx, options) {
  const {remember, masked} = options;
  const compact = matchMedia('(max-width: 980px)');
  const landscape = matchMedia('(min-width:700px) and (max-width:980px) and (max-height:520px)');
  const tabs = box('mr-tabs');
  const toggle = box('a-view-control mr-toggle', ['实时测试','测量记录'].map((title,i) => button(title,() => {
    remember('section', i ? 'records' : 'live');
    show(Boolean(i));
  },{'data-section':i ? 'records' : 'live','aria-pressed':String(!i)})));
  const report = node('article',{className:'mr-report'});
  const filters = {tool:'',node:'',status:''};
  const selects = {};
  // An empty archive_date is the account's dynamic latest mode, not a date
  // resolved at preference-save time. Only manual history pins a calendar day.
  const pageSize = 40;
  let pinnedDate = '', day = '', days = [], entries = [], total = 0, firstPage = 0, lastPage = 0;
  let startCursor, endCursor, membership, timezone;
  let section = false, picked = false, reading, fetchingMore, currentSession, selected;
  let dismissReadError, clock;
  const date = button('',null,{className:'mr-date'});
  const step = (delta, title) => button(icon('chevron'), () => chooseDay(dayIndex() + delta),
    {className:'mr-step', 'aria-label':title, disabled:true});
  const older = step(1,'上一个存档日'), newer = step(-1,'下一个存档日');
  const picker = button('',null,{className:'mr-picker',hidden:true});
  const filter = button('',null,{className:'mr-filter-button'});
  const dates = measurementMenu(date,box('mr-pop mr-dates'),ctx.signal);
  const rows = measurementMenu(picker,box('mr-pop mr-rows'),ctx.signal);
  const choices = measurementMenu(filter,box('mr-pop mr-choices'),ctx.signal);
  const mask = field('隐藏 IP','archive_mask',masked(),{type:'checkbox',role:'switch'});
  const actions = box('mr-actions');
  const nav = box('mr-filters',date,older,newer,picker,filter,mask,actions);
  const root = node('section',{className:'mr-archive',hidden:true},nav,dates,rows,choices,report);
  const dayIndex = () => days.findIndex(item => item.date === day);
  const time = entry => clock.format(new Date(entry.created_at));
  const activeFilters = () => Object.values(filters).filter(Boolean).length;
  const clear = button('清除筛选', () => {
    for (const key of Object.keys(filters)) {
      if (filters[key]) remember('archive_'+key,'');
      selects[key].value = filters[key] = '';
    }
    changeFilters();
  });
  for (const [key,name,items] of [['tool','工具',tools],['node','节点',{}],['status','状态',statuses]]) {
    const control = field(name,'archive_'+key,'',{options:[['','全部'+name],...Object.entries(items)],'aria-label':name});
    const select = control.querySelector('select');
    selects[key] = select;
    select.addEventListener('change',() => {
      filters[key] = select.value;
      remember('archive_'+key,select.value);
      changeFilters();
    });
    choices.append(control);
  }
  choices.append(clear);
  function changeFilters() {
    if (choices.matches(':popover-open')) choices.hidePopover();
    selected = undefined;
    void refresh(true);
  }
  function chooseDay(index) {
    if (!days[index]) return;
    if (dates.matches(':popover-open')) dates.hidePopover();
    pinnedDate = index === 0 ? '' : days[index].date;
    remember('archive_date', pinnedDate);
    day = days[index].date;
    selected = undefined;
    void refresh(true);
  }
  function layout() {
    if ((compact.matches && !landscape.matches) || !ctx.pageHeadingExtras) tabs.prepend(toggle);
    else ctx.pageHeadingExtras(toggle);
    const maskInTabs = section && compact.matches && !landscape.matches;
    if (maskInTabs) tabs.append(mask);
    else filter.after(mask);
    options.layoutLive(section,compact.matches && !landscape.matches ? tabs : null);
    tabs.hidden = !tabs.childElementCount;
    mask.querySelector('input').checked = masked();
    const footer = report.querySelector('.mr-footer');
    if (footer && !landscape.matches) footer.append(actions);
    else nav.append(actions);
    updateNav();
  }
  compact.addEventListener('change',layout,{signal:ctx.signal});
  landscape.addEventListener('change',layout,{signal:ctx.signal});
  layout();
  function clearReport() {
    currentSession = undefined;
    delete report.dataset.record;
    actions.replaceChildren();
    report.replaceChildren();
  }
  function reset() {
    reading?.abort();
    fetchingMore?.abort();
    dismissReadError?.();
    for (const panel of [dates, rows, choices]) if (panel.matches(':popover-open')) panel.hidePopover();
    selected = undefined;
    days = [];
    day = '';
    clearReport();
    clearRows();
  }
  function show(records) {
    if (section === records) return;
    section = records;
    if (!section) reset();
    root.hidden = !records;
    for (const part of options.live) part.hidden = records;
    [...toggle.children].forEach((el,i) => el.setAttribute('aria-pressed',String(Boolean(i) === records)));
    layout();
    if (records) void refresh();
  }
  function nodesChanged(revalidate = false) {
    const nodes = options.nodes();
    if (!nodes) return;
    const select = selects.node;
    const unique = [...new Map(nodes.map(n => [n.agent_id,n])).values()];
    const peers = unique.map(n => ({id:n.agent_id,name:measurementNodeName(n,masked())}));
    select.options.length = 1;
    for (const n of unique) select.append(node('option',{value:n.agent_id},nodeName(ctx,{
      id:n.agent_id,name:measurementNodeName(n,masked()),region_code:options.regionOf(n.agent_id),
    },peers)));
    if (filters.node && !unique.some(n => n.agent_id === filters.node)) {
      filters.node = '';
      remember('archive_node','');
      revalidate = true;
    }
    select.value = filters.node;
    if (revalidate && section) void refresh();
    else if (section && entries.length) {
      rows.replaceChildren(...entries.map(recordRow));
      if (selected) report.querySelector('.mr-endpoints')?.replaceChildren(...endpoints(selected));
    }
  }
  mask.addEventListener('change',event => {
    options.changeMask(event.target.checked);
    nodesChanged();
    if (currentSession) renderReport(currentSession);
    if (!options.nodes()) rows.replaceChildren(...entries.map(recordRow));
  });
  function endpoints(record) {
    const endpoint = ep => ep.agent_id ? nodeName(ctx, {id:ep.agent_id,name:measurementNodeName(ep,masked()),region_code:record.regions?.[ep.agent_id] || options.regionOf(ep.agent_id)})
      : node('span',{},measurementText(ep.address,masked()) || '自定义 IP');
    const pair = [record.node1, record.node2];
    if (record.reverse) pair.reverse();
    return [endpoint(pair[0]),muted(record.bidirectional ? '↔' : '→'),endpoint(pair[1])];
  }
  function updateNav() {
    const index = dayIndex();
    const [year,month,number] = day.split('-');
    const title = day ? `${compact.matches ? '' : year+'年'}${Number(month)}月${Number(number)}日` : '暂无日期';
    date.replaceChildren(title,icon('chevron'));
    date.disabled = !days.length;
    date.dataset.date = day;
    older.disabled = index < 0 || index === days.length-1;
    newer.disabled = index < 1;
    picker.hidden = total < 2;
    picker.replaceChildren('当日记录',node('span',{},total),icon('chevron'));
    nav.classList.toggle('mr-multiple',!picker.hidden);
    clear.disabled = !activeFilters();
    filter.replaceChildren(icon('settings'), '筛选', activeFilters() || '',icon('chevron'));
    filter.classList.toggle('active',!clear.disabled);
    dates.replaceChildren(...days.map((item,i) => button([icon('check'),item.date,
      i === 0 && muted('最新'),muted(`${item.count} 条`)],() => chooseDay(i),
      {'data-date':item.date,'aria-current':String(index === i)})));
  }
  function recordRow(entry) {
    const core = entry.status !== 'succeeded' ? statuses[entry.status] : entry.nodes?.length > 2 ? `${entry.nodes.length - 1} 段` : metricValue(entry);
    return measurementRow(entry,time(entry).slice(0,5),endpoints(entry),core,selected?.id === entry.id,() => {
      if (rows.matches(':popover-open')) rows.hidePopover();
      selected = entry;
      picked = true;
      for (const row of rows.querySelectorAll('.mr-row')) row.setAttribute('aria-current',String(row.dataset.recordId === entry.id));
      void loadDetail(entry, true);
    });
  }
  function renderReport(session) {
    const entry = selected;
    const title = ['mtr','traceroute'].includes(entry.tool) ? `NextTrace ${label(entry)}` : label(entry);
    const head = box('mr-head',node('h2',{},title,entry.tool !== 'iperf3' && muted(entry.protocol.toUpperCase())),
      box('mr-endpoints',endpoints(entry)),node('span',{className:'mr-family'},entry.family),
      node('time',{dateTime:entry.created_at},time(entry)),node('span',{className:'mr-status','data-state':entry.status},statuses[entry.status]));
    const details = measurementParameters(session.request,masked(),session.byte_limit);
    details.hidden = true;
    const params = button(['参数明细',icon('chevron')],() => {
      details.hidden = !details.hidden;
      params.setAttribute('aria-expanded',String(!details.hidden));
    },{'aria-expanded':'false'});
    const run = async (event,action) => {
      const control = event.currentTarget;
      control.disabled = true;
      try { await action(); }
      catch (e) { if (ctx.current() && section && currentSession === session && !canceled(e)) ctx.announce(measurementText(options.error(e),masked()),'error'); }
      finally { control.disabled = false; }
    };
    const save = button('导出图片',event => run(event,() => downloadMeasurementImage(session,masked(),
      () => ctx.current() && currentSession === session && save.isConnected, `${entry.date} ${time(entry)}`)));
    const reuse = button('复用参数',event => run(event,() => {
      options.reuse(session);
      remember('section','live');
      show(false);
      window.scrollTo(0,0);
      root.closest('main')?.scrollTo(0,0);
      root.closest('.a-work')?.scrollTo(0,0);
    }),{className:'mr-reuse'});
    actions.replaceChildren(save,reuse);
    report.replaceChildren(head,measurementReport(session,options),details,box('mr-footer',params,actions));
    report.dataset.record = session.id;
    layout();
  }
  function failure(error, retry) {
    if (canceled(error)) return;
    if ([401,403].includes(error.status)) reset();
    dismissReadError = ctx.announce(measurementText(options.error(error),masked()),'error');
    if (!currentSession) report.replaceChildren(button('重新读取',retry));
  }
  function start() {
    dismissReadError?.();
    reading?.abort();
    reading = new AbortController();
    const signal = AbortSignal.any([reading.signal,ctx.signal]);
    return {signal,current:() => !signal.aborted && section && ctx.current(),finish:beginRead(ctx,'测量记录',report,{signal})};
  }
  async function loadDetail(entry, selection = false) {
    const read = start();
    if (currentSession?.id !== entry.id) {
      clearReport();
      report.replaceChildren(skeletonBlock(5));
    }
    try {
      if (selection && !await settleHistorySelection(read.signal)) return;
      const session = await ctx.api(`${recordsURL}/${encodeURIComponent(entry.id)}`,{signal:read.signal});
      if (!read.current() || session.id !== selected?.id) return;
      if (JSON.stringify(currentSession) !== JSON.stringify(session)) {
        renderReport(session);
        currentSession = session;
      }
    } catch (error) {
      if (read.current()) {
        if ([401,403,404].includes(error.status)) {
          clearReport();
          const missingSelection = picked && error.status === 404;
          selected = undefined;
          picked = false;
          clearRows();
          if (missingSelection) return refresh();
        }
        failure(error,refresh);
      }
    } finally { read.finish(); }
  }
  function list(date, page, signal, filtered = true, anchor = '', boundary) {
    const query = new URLSearchParams({date,page,limit:pageSize,timezone:Intl.DateTimeFormat().resolvedOptions().timeZone});
    if (anchor) query.set('anchor',anchor);
    if (boundary?.cursor) query.set(boundary.direction,boundary.cursor);
    if (filtered) for (const [key,value] of Object.entries(filters)) if (value) query.set(key,value);
    return ctx.api(`${recordsURL}?${query}`,{signal});
  }
  function clearRows() {
    if (rows.matches(':popover-open')) rows.hidePopover();
    entries = [];
    total = firstPage = lastPage = 0;
    startCursor = endCursor = membership = timezone = undefined;
    rows.replaceChildren();
    updateNav();
  }
  // Keep the date catalogue independent of the filters. An empty match on a
  // pinned day is not evidence that the day has been removed by retention.
  async function refresh(selection = false) {
    if (!section) return;
    fetchingMore?.abort();
    const read = start();
    if (!selected) {
      picked = false;
      clearRows();
      clearReport();
      report.replaceChildren(skeletonBlock(5));
    }
    try {
      if (selection === true && !await settleHistorySelection(read.signal)) return;
      // Reopen the authorized page containing the selected ID without replaying
      // every intervening page. Keep the calendar independent of the filters.
      const anchor = picked ? selected?.id : '';
      const calendar = await list(pinnedDate || 'all',1,read.signal,false,activeFilters() ? '' : anchor);
      if (!read.current()) return;
      const dates = calendar.dates;
      const expired = pinnedDate && !dates.some(d => d.date === pinnedDate);
      const date = (!expired && pinnedDate) || dates[0]?.date || '';
      const keep = anchor && selected.date === date;
      const reloadDay = expired || activeFilters() || (calendar.page > 1 && !keep);
      const result = date && reloadDay ? await list(date,1,read.signal,true,keep ? anchor : '') : calendar;
      if (!read.current()) return;
      const batch = result.records.filter(entry => entry.date === date);
      const group = result.dates.find(d => d.date === date);
      if (expired) {
        pinnedDate = '';
        remember('archive_date','');
      }
      days = dates;
      day = date;
      total = group?.count || 0;
      membership = group?.membership;
      timezone = result.timezone;
      startCursor = result.start_cursor;
      endCursor = result.end_cursor;
      firstPage = lastPage = result.page;
      entries = batch;
      clock = new Intl.DateTimeFormat('zh-CN',{timeZone:result.timezone,hour12:false,timeStyle:'medium'});
      // Follow newly finished runs until the reader explicitly picks a report.
      const previous = keep && entries.find(entry => entry.id === anchor);
      picked = Boolean(previous);
      selected = previous || entries[0];
      if (total < 2 && rows.matches(':popover-open')) rows.hidePopover();
      rows.replaceChildren(...entries.map(recordRow));
      updateNav();
      if (selected) return loadDetail(selected);
      clearReport();
      report.replaceChildren(empty(activeFilters() ? '当日无匹配记录' : '暂无测量记录'));
    } catch (error) { if (read.current()) failure(error,refresh); }
    finally { read.finish(); }
  }
  async function loadMore() {
    if (!rows.matches(':popover-open') || fetchingMore || entries.length >= total || rows.querySelector('.mr-retry')) return;
    const prepend = firstPage > 1 && rows.scrollTop < 120;
    if (!prepend && (lastPage * pageSize >= total || rows.scrollHeight - rows.scrollTop - rows.clientHeight > 120)) return;
    const controller = new AbortController();
    fetchingMore = controller;
    const signal = AbortSignal.any([controller.signal,ctx.signal]);
    try {
      const boundary = prepend ? {direction:'after',cursor:startCursor} : {direction:'before',cursor:endCursor};
      const next = await list(day,prepend ? firstPage - 1 : lastPage + 1,signal,true,'',boundary);
      if (signal.aborted || !ctx.current()) return;
      // Revalidate retained rows even if a deletion or revoked grant is
      // balanced by a new completion. Never merge across account time zones.
      const group = next.dates.find(d => d.date === day);
      if (next.timezone !== timezone || group?.membership !== membership) return refresh();
      const loaded = new Set(entries.map(entry => entry.id));
      if (next.total !== total || !next.records.length || next.records.some(record => loaded.has(record.id))) return refresh();
      const added = next.records.map(recordRow);
      if (prepend) {
        const height = rows.scrollHeight, top = rows.scrollTop;
        startCursor = next.start_cursor;
        firstPage--;
        entries.unshift(...next.records);
        rows.prepend(...added);
        rows.scrollTop = top + rows.scrollHeight - height;
      } else {
        endCursor = next.end_cursor;
        lastPage++;
        entries.push(...next.records);
        rows.append(...added);
      }
    } catch (error) {
      if (signal.aborted || !ctx.current()) return;
      failure(error,refresh);
      if (rows.matches(':popover-open')) rows.append(button('重新读取',event => {
        event.currentTarget.remove();
        dismissReadError?.();
        void loadMore();
      },{className:'mr-retry'}));
    } finally { if (fetchingMore === controller) fetchingMore = undefined; }
  }
  rows.addEventListener('scroll',loadMore);
  rows.addEventListener('toggle',() => {
    if (rows.matches(':popover-open')) void loadMore();
    else fetchingMore?.abort();
  });
  function restore(saved, pinned) {
    pinnedDate = saved.get('archive_date') || '';
    for (const key in filters) {
      filters[key] = saved.get('archive_'+key) || '';
      selects[key].value = filters[key];
    }
    nodesChanged();
    if (section) {
      selected = undefined;
      void refresh();
    }
    else if (!pinned && saved.get('section') === 'records') show(true);
  }
  return {tabs,root,restore,refresh,nodesChanged,deny:reset};
}

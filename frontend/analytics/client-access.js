import { observationFilters } from "./observability-table.js";
import { resourceField } from './resource-picker.js';
import { actionMenu } from './action-menu.js';
import { bindPreferenceFields } from "./preferences.js";
import { readRegion, loadingTable } from "./loading.js";
import { groupClientAccessEntries, clientAccessAddressChoices, clientAccessExport, clientAccessBatchExport, clientAccessRecordKey, sharedClientAccessEntries, filterClientAccessEntries, normalizeClientAccessFilters } from '../modules/client-access-model.js';
import { createNodeOrderSync, orderNodesBySavedOrder } from '../modules/node-order.js';
import { accountStorage } from '../modules/account-storage.js';
import { segmentedField } from './preset-picker.js';
import { nodeDialogContext, nodeName } from './node-region.js';
import { patch } from './live-dom.js';
import { copyText, node, button, actions, stack, section, table, badge, statusBadge, field, muted, list, notice, pathID, filterReset } from './ui.js';

const formats = [['mihomo','Mihomo'], ['sing-box','sing-box'], ['xray','Xray'], ['url','分享链接 / 原生']];
const columns = ['接入配置', '操作'];

export async function clientAccessPage(ctx) {
  const ordering = createNodeOrderSync((path, options = {}) => ctx.api(path, { ...options, body: options.body ? JSON.parse(options.body) : undefined }), accountStorage, ctx.current);
  let entries = [], agents = [], loaded = false;
  const target = Object.fromEntries(new URLSearchParams(location.hash.split('?')[1]));
  let linked = ['agent','instance','engine','inbound','port'].every(name => target[name]);
  const linkedEntries = records => linked ? sharedClientAccessEntries(records, target) : records;
  const search = field('搜索接入配置', 'search', '', { type: 'search', placeholder: '节点、协议、入站或地址' });
  const groupAgent = group => agents.find(agent => agent.id === group.agent_id) || { id: group.agent_id, name: group.entries[0].agent_name || group.agent_id, region_code: group.entries[0].region_code || '' };
  const agentOptions = () => [['', '全部节点'], ...groupClientAccessEntries(entries, agents).map(group => {
    const agent = groupAgent(group), label = nodeName(ctx,agent);
    if (agent.status) label.dataset.status = agent.status;
    return [group.agent_id,label];
  })];
  const agentFilter = resourceField('节点', 'agent', '', { options: agentOptions() });
  const format = field('导出格式', 'format', 'url', { options: formats });
  const formatSelect = format.querySelector('select');
  const agentFor = entry => groupAgent({agent_id:entry.agent_id,entries:[entry]});
  const dialogFor = entry => nodeDialogContext(ctx, agentFor(entry)).dialog;
  const result = node('div', {className:'a-access-results'}, [3, 3, 2, 2].map(skeletonRows => {
    const records = loadingTable(columns, '客户端接入', {skeletonRows, columnWidths:['auto', 108]});
    records.classList.add('a-access-records');
    const card = section(node('i', {className:'a-skeleton'}), records, node('i', {className:'a-skeleton'}));
    card.dataset.readPlaceholder = '';
    card.setAttribute('aria-hidden', 'true');
    return card;
  }));
  function positionCards() {
    const cards = [...result.children].filter(card => card.hasAttribute('data-client-agent'));
    const style = getComputedStyle(result);
    if (cards.length < 2 || style.gridTemplateColumns.split(' ').length < 2) {
      result.removeAttribute('data-packed');
      return;
    }
    const gap = parseFloat(style.rowGap);
    const heights = cards.map(card => card.offsetHeight);
    const nextTop = [0, 0];
    // Fill the shorter column in DOM order so reading and keyboard order agree.
    cards.forEach((card, index) => {
      const column = nextTop[0] <= nextTop[1] ? 0 : 1;
      card.style.setProperty('--a-access-column', column + 1);
      card.style.setProperty('--a-access-top', `${nextTop[column]}px`);
      nextTop[column] += heights[index] + gap;
    });
    result.style.setProperty('--a-access-height', `${Math.max(...nextTop) - gap}px`);
    result.setAttribute('data-packed', '');
  }
  let layoutFrame;
  const cardResize = new ResizeObserver(() => {
    if (layoutFrame) return;
    layoutFrame = requestAnimationFrame(() => { layoutFrame = 0; positionCards(); });
  });
  cardResize.observe(result);
  ctx.signal.addEventListener('abort', () => { cardResize.disconnect(); cancelAnimationFrame(layoutFrame); }, { once: true });
  const scopes = new Map();
  let readSequence = 0;
  function updateOptions(control, options) {
    const picker = control.querySelector('select'), selected = picker.value;
    const identity = value => typeof value === 'string' ? [value, ''] : [value.textContent, value.querySelector('[data-region-code]')?.dataset.regionCode || '', value.dataset.status || ''];
    const signature = JSON.stringify(options.map(([value, label]) => [value, ...identity(label)]));
    if (picker.dataset.options !== signature && !picker.matches(':open')) {
      picker.replaceChildren(picker.querySelector('button'), ...options.map(([value, label]) => node('option', { value }, label)));
      picker.dataset.options = signature;
    }
    picker.value = options.some(([value]) => value === selected) ? selected : '';
  }
  const urls = new Set(), timers = new Set();
  ctx.signal.addEventListener('abort', () => { urls.forEach(url => URL.revokeObjectURL(url)); timers.forEach(clearTimeout); urls.clear(); timers.clear(); }, { once: true });
  function download(value, name, type = 'text/plain;charset=utf-8') {
    const url = URL.createObjectURL(new Blob([value], { type })); urls.add(url);
    const anchor = node('a', { href: url, download: name }); document.body.append(anchor); anchor.click(); anchor.remove();
    const timer = setTimeout(() => { URL.revokeObjectURL(url); urls.delete(url); timers.delete(timer); }, 1000); timers.add(timer);
  }
  const selectedFormat = () => formatSelect.value;
  const current = () => ctx.current() && !ctx.signal.aborted;
  async function authorizedEntries(signal) {
    const received = list(await ctx.api('/client-access', { signal }));
    if (!current() || signal?.aborted) throw Object.assign(new DOMException('接入范围已关闭', 'AbortError'), {intentionalCancellation:true});
    return received;
  }
  function matching(received, entry, item) {
    const resource = received.find(candidate => clientAccessRecordKey(candidate) === clientAccessRecordKey(entry));
    const profile = resource?.profiles?.find(candidate => clientAccessRecordKey(resource, candidate) === clientAccessRecordKey(entry, item));
    return resource?.config_version === entry.config_version && JSON.stringify(profile) === JSON.stringify(item) ? profile : null;
  }
  async function validate(entry, item, scope) {
    let received;
    try {
      received = await authorizedEntries(scope?.controller.signal);
    } catch (failure) {
      if (scope && [401, 403, 404].includes(failure.status)) invalidate(scope, false);
      throw failure;
    }
    if (matching(received, entry, item)) return;
    if (scope) invalidate(scope, received.some(candidate => clientAccessRecordKey(candidate) === clientAccessRecordKey(entry)));
    throw new Error('接入配置已变更，请刷新后重试');
  }
  function track(box, entry, item, content, editor = false) {
    const controller = new AbortController();
    const scope = { box, entry, item, content, editor, controller };
    scopes.set(box, scope);
    box.addEventListener('close', () => { controller.abort(); scopes.delete(box); }, { once: true });
    return scope;
  }
  function invalidate(scope, stillAuthorized) {
    const { box, editor, content, controller } = scope;
    if (!stillAuthorized) {
      if (editor) ctx.setDirty(false);
      controller.abort(); box.close();
      return;
    }
    if (controller.signal.aborted) return;
    controller.abort();
    const message = notice('接入配置已变更，请关闭后重新打开');
    if (editor) {
      box.querySelectorAll('.a-dialog-body :is(input,select,button), .a-dialog-footer button[type=submit]').forEach(control => {
        control.disabled = true;
        if (control.hasAttribute('aria-busy')) control.addEventListener('mutationend', () => { control.disabled = true; }, { once:true });
      });
      content.prepend(message);
    } else {
      content.replaceChildren(message);
    }
  }
  function copy(value, control, check, error = "", active = current) {
    return ctx.mutate(control, async () => {
      await check();
      await copyText(String(value), active);
      if (active()) ctx.announce(error ? `已复制可用方案；未输出：${error}` : '已复制', error ? 'error' : undefined);
    });
  }
  function copyBatch(agentID, control) {
    return ctx.mutate(control, async () => {
      const requestedFormat = selectedFormat();
      const received = await authorizedEntries();
      const groups = groupClientAccessEntries(linkedEntries(received), agents).filter(group => !agentID || group.agent_id === agentID);
      const exported = clientAccessBatchExport(groups, requestedFormat);
      if (!exported.value) throw new Error(exported.errors.join('；') || '暂无可复制的接入配置');
      await copyText(exported.value, current);
      if (!current()) return;
      ctx.announce(exported.errors.length ? `已复制 ${exported.outputs.length} 个方案；未输出：${exported.errors.join('；')}` : `已复制 ${exported.outputs.length} 个方案`, exported.errors.length ? 'error' : undefined);
    });
  }
  function secret(label, value, multiline, check, active, output) {
    const content = field(label, 'export', String(value ?? ''), multiline ? { multiline: 8, readonly: true, spellcheck: false } : { type: 'password', readonly: true, autocomplete: 'off' });
    const input = content.querySelector('input,textarea');
    const usable = () => active() && input.isConnected;
    let revealed = false;
    if (multiline) input.value = '••••••••';
    const toggle = button('显示', event => {
      const control = event.currentTarget;
      void ctx.mutate(control, async () => {
        if (!revealed) await check();
        if (!usable()) return;
        revealed = !revealed;
        if (multiline) input.value = revealed ? String(value ?? '') : '••••••••'; else input.type = revealed ? 'text' : 'password';
        control.textContent = revealed ? '隐藏' : '显示'; control.setAttribute('aria-pressed', String(revealed));
      });
    }, { 'aria-pressed': 'false' });
    return stack(content, actions(toggle, button('复制', event => void copy(String(value ?? ''), event.currentTarget, check, '', usable)),
      output && button('下载', event => void ctx.mutate(event.currentTarget, async () => { await check(); if (usable()) download(value, `client-config.${output.extension}`, output.mime); }))));
  }
  function details(entry, item) {
    const profile = item.profile || {};
    const chooser = field('导出格式', 'detail_format', selectedFormat(), { options: formats });
    const choice = chooser.querySelector('select');
    segmentedField(chooser, '导出格式');
    const outputs = stack();
    const check = () => validate(entry, item, scope);
    const active = () => current() && scope.box.open && !scope.controller.signal.aborted;
    const content = stack(
      actions(muted(item.tag), muted(`端口 ${item.port}`)),
      ...list(profile.fields).map(part => part.secret ? secret(part.label, part.value, false, check, active) : field(part.label, 'parameter', part.value, { readonly: true })),
      chooser, outputs,
    );
    const scope = track(dialogFor(entry)(`${item.protocol || entry.engine} · 参数详情`, content, { wide: true }), entry, item, content);
    function renderOutputs() {
      const exported = clientAccessExport(item, choice.value);
      outputs.replaceChildren(...exported.outputs.map(output => secret([output.name, output.format].filter(Boolean).join(' · '), output.value, !output.isURL, check, active, output)));
      if (exported.error) outputs.append(notice(exported.error));
    }
    choice.addEventListener('change', () => {
      formatSelect.value = choice.value;
      formatSelect.dispatchEvent(new Event('change', { bubbles: true }));
      renderOutputs();
    });
    renderOutputs();
  }
  async function qrCodes(entry, item, control) {
    await ctx.mutate(control, async () => {
      const [{ encode }] = await Promise.all([import('./qr-encoder.js'), validate(entry, item)]);
      if (!current()) return;
      const outputs = clientAccessExport(item, 'url').outputs.filter(output => output.isURL);
      const check = () => validate(entry, item, scope);
      const active = () => current() && scope.box.open && !scope.controller.signal.aborted;
      const codes = outputs.map(output => {
        let qr;
        try { qr = encode(output.value, { border:4 }); }
        catch { return stack(notice('此链接超过二维码容量，请复制链接。'),
          actions(button('复制链接', event => void copy(output.value, event.currentTarget, check, '', active)))); }
        const canvas = node('canvas', { width:qr.size * 4, height:qr.size * 4, className:'a-access-qr', role:'img', 'aria-label':output.name || '接入二维码' });
        const context = canvas.getContext('2d');
        context.fillStyle = '#fff'; context.fillRect(0, 0, canvas.width, canvas.height);
        context.fillStyle = '#18181b';
        qr.data.forEach((row,y) => row.forEach((dark,x) => { if (dark) context.fillRect(x*4,y*4,4,4); }));
        return stack(output.name && node('strong', {}, output.name), canvas);
      });
      const content = stack(...codes);
      const box = dialogFor(entry)('接入二维码', content);
      box.dataset.clientQr = '';
      const scope = track(box, entry, item, content);
    });
  }
  function display(entry, item) {
    let changed = false;
    const selector = { engine: entry.engine, config_id: entry.config_id, config_version: entry.config_version, tag: item.tag, port: Number(item.port) };
    const originalAddress = item.address_overridden ? item.address || '' : '';
    const choices = clientAccessAddressChoices(entry);
    const form = ctx.form([
      muted(`${item.tag} · ${entry.engine} · 端口 ${item.port}`),
      field('客户端节点名称', 'name', item.client_name || '', { maxlength: 100, placeholder: '留空使用入站标签' }),
      field('客户端连接地址', 'address', originalAddress, { maxlength: 253, placeholder: '留空使用自动识别地址', hint: originalAddress ? null : `自动识别 · ${item.address || '未识别'}` }),
      Boolean(choices.length) && field('客户端地址协议栈', 'address_mode', item.address_mode || 'auto', { options: choices.map(choice => [choice.value, choice.label]), disabled: Boolean(item.address_overridden) }),
    ], '保存参数', async values => {
      const body = { profile: selector, name: values.name.trim() };
      if (values.address.trim() !== originalAddress) body.address = values.address.trim();
      if (values.address_mode && values.address_mode !== (item.address_mode || 'auto')) body.address_mode = values.address_mode;
      await validate(entry, item, scope);
      if (scope.controller.signal.aborted || !box.open) return;
      await ctx.api(`/agents/${pathID(entry.agent_id)}/client-address`, { method: 'PUT', body });
      if (!ctx.current()) return;
      ctx.setDirty(false); box.close(); await reload(); ctx.announce('客户端显示参数已保存');
    });
    for (const event of ['input', 'change']) form.addEventListener(event, () => { changed = true; ctx.setDirty(true); });
    const content = stack(form, item.address_overridden && button('恢复自动识别', async event => {
      const control = event.currentTarget;
      if (!await ctx.confirm(changed ? '清除手动连接地址并放弃未保存的修改？' : '清除当前端口的手动连接地址？', '恢复自动识别') || !ctx.current() || !box.open) return;
      await ctx.mutate(control, async () => {
        await validate(entry, item, scope);
        if (scope.controller.signal.aborted || !box.open) return;
        await ctx.api(`/agents/${pathID(entry.agent_id)}/client-address`, { method: 'PUT', body: { address: '', profile: selector } });
        ctx.setDirty(false); box.close(); await reload(); ctx.announce('已恢复自动识别');
      });
    }));
    const box = dialogFor(entry)('修改显示参数', content);
    const scope = track(box, entry, item, content, true);
    box.onRequestClose = async () => {
      if (changed && !await ctx.confirm('关闭显示参数？尚未保存的修改将丢弃。', '关闭') || !ctx.current()) return;
      ctx.setDirty(false); box.close();
    };
  }
  async function reload(signal) {
    const sequence = ++readSequence;
    const received = await ctx.api('/client-access', { signal });
    if (!ctx.current() || signal?.aborted || sequence !== readSequence) return;
    entries = list(received);
    loaded = true;
    updateOptions(agentFilter, agentOptions());
    const authorized = new Set(entries.map(entry => clientAccessRecordKey(entry)));
    for (const scope of scopes.values()) {
      if (!matching(entries, scope.entry, scope.item)) invalidate(scope, authorized.has(clientAccessRecordKey(scope.entry)));
    }
    draw();
  }
  function copyableNodes(records) {
    return new Set(records.filter(entry => entry.profiles?.length).map(entry => entry.agent_id));
  }
  const emptyResult = message => node('p', {className:'a-empty a-access-empty', role:'status'}, message);
  function draw() {
    accessFilters.update();
    if (!loaded) return;
    const scoped = linkedEntries(entries);
    const copyable = copyableNodes(scoped);
    batchCopy.disabled = !copyable.size || batchCopy.hasAttribute('aria-busy');
    updateOptions(agentFilter, agentOptions());
    if (linked) {
      search.querySelector('input').value = target.inbound;
      agentFilter.querySelector('select').value = target.agent;
    }
    // Export-only accounts group the authorized response without /agents.
    const available = groupClientAccessEntries(entries, agents).map(groupAgent);
    const filters = normalizeClientAccessFilters(entries, available, {
      query: search.querySelector('input').value, agent: agentFilter.querySelector('select').value,
    });
    agentFilter.querySelector('select').value = filters.agent;
    const groups = groupClientAccessEntries(filterClientAccessEntries(scoped, filters), agents);
    const cards = groups.map(group => {
      const agent = groupAgent(group);
      const rows = group.entries.flatMap(entry => list(entry.profiles).map(item => {
        const exported = clientAccessExport(item, selectedFormat());
        const name = item.client_name || entry.client_name || item.tag || '—';
        const protocol = [item.protocol, entry.engine].filter(Boolean).join(' · ');
        const row = [node('div', { className:'a-record-line a-access-entry', title:[name, item.tag !== name && item.tag, item.address || entry.address, exported.format, exported.error].filter(Boolean).join(' · ') },
          node('strong', {}, name), node('span', { className:'a-access-protocols' },
            item.port && badge(item.port), protocol && badge(protocol), !exported.value && statusBadge('不可用','warn'))),
        actions(
          button('', event => void copy(exported.value, event.currentTarget, () => validate(entry, item), exported.error),
            { glyph:'copy', title:'复制', 'aria-label':'复制', disabled:!exported.value, className:'a-access-icon' }),
          clientAccessExport(item, 'url').outputs.some(output => output.isURL) && button('', event => void qrCodes(entry, item, event.currentTarget),
            { glyph:'qr', title:'二维码', 'aria-label':'二维码', className:'a-access-icon' }),
          actionMenu('接入操作', [button('参数详情', () => details(entry, item)),
            ctx.can('agents.manage') && (entry.config_id || ctx.can('agents.manage', agent)) && button('修改显示参数', () => display(entry, item))]),
        )];
        row.key = clientAccessRecordKey(entry, item);
        return row;
      }));
      const records = table(columns, rows, { label: '客户端接入', rowKey: row => row.key, columnWidths: ['auto', 108] });
      records.classList.add('a-access-records');
      const diagnostics = [...new Set(group.entries.filter(entry => !entry.profiles?.length && (entry.error || entry.address_required))
        .map(entry => entry.error || '暂无接入地址'))];
      const card = section(nodeName(ctx, agent, available), stack(
        ...diagnostics.map(message => node('div', { className:'a-access-diagnostic' }, notice(message))),
        rows.length ? records : diagnostics.length === 0 && emptyResult('暂无数据'),
      ), actions(button('复制全部协议', event => void copyBatch(group.agent_id, event.currentTarget), { disabled: !copyable.has(group.agent_id) })));
      card.dataset.clientAgent = group.agent_id; card.dataset.refreshKey = group.agent_id;
      return card;
    });
    if (!cards.length) cards.push(emptyResult(entries.length ? '没有符合条件的接入配置' : '暂无数据'));
    patch(result, node('div', {className:'a-access-results'}, cards));
    cardResize.disconnect();
    cardResize.observe(result);
    for (const card of result.children) cardResize.observe(card);
    if (result.isConnected) positionCards();
  }
  function leaveLinked() {
    if (!linked) return;
    linked = false;
    history.replaceState(null, '', '#client-access');
  }
  search.querySelector('input').addEventListener('input', () => { leaveLinked(); draw(); });
  agentFilter.querySelector('select').addEventListener('change', leaveLinked);
  for (const control of [agentFilter, format]) control.querySelector('select').addEventListener('change', () => { draw(); });
  bindPreferenceFields(ctx, 'client-access', [search, agentFilter, format], { explicit:linked ? ['search','agent'] : [], restore: () => { if (loaded) draw(); } });
  const entryRead = readRegion(ctx, '接入配置', reload, () => {}, { view: result, clear() {
    loaded = false; entries = []; batchCopy.disabled = true;
    updateOptions(agentFilter, agentOptions()); scopes.forEach(scope => invalidate(scope, false)); result.replaceChildren();
    result.removeAttribute('data-packed');
    cardResize.disconnect(); cardResize.observe(result);
  } });
  const nodeRead = readRegion(ctx, '节点名称', signal => ctx.api('/agents', { signal }), value => { agents = orderNodesBySavedOrder(list(value), ordering.ids()); draw(); }, { clear() { agents = []; draw(); } });
  const orderRead = readRegion(ctx, '节点排序', () => ordering.load(), () => { agents = orderNodesBySavedOrder(agents, ordering.ids()); draw(); }, {blocking:false});
  const batchCopy = button('复制全部节点', event => void copyBatch('', event.currentTarget), { disabled: true });
  batchCopy.addEventListener('mutationend', () => { batchCopy.disabled = !copyableNodes(linkedEntries(entries)).size; });
  const resetFields = node("div", {}, search, agentFilter, format);
  const reset = filterReset(resetFields);
  const accessFilters = observationFilters("access-secondary-filters", [agentFilter, format, actions(reset, batchCopy)],
    () => Number(Boolean(agentFilter.querySelector("select").value)) + Number(selectedFormat() !== "url"));
  const toolbar = node("div", { className: "a-filterbar a-access-toolbar" }, search, accessFilters.toggle, accessFilters.group);
  accessFilters.update();
  const page = stack(entryRead.element, ctx.can('agents.read') && nodeRead.element, orderRead.element, toolbar, result);
  page.classList.add('a-access-page');
  void entryRead.load(); if (ctx.can('agents.read')) void nodeRead.load(); void orderRead.load();
  ctx.onRefresh(() => Promise.all([entryRead.load(), ctx.can('agents.read') && nodeRead.load(), orderRead.load()]));
  return page;
}

import { resourceField } from './resource-picker.js';
import { bindPreferenceFields } from "./preferences.js";
import { readRegion, loadingTable } from "./loading.js";
import { groupClientAccessEntries, clientAccessAddressChoices, clientAccessExport, clientAccessBatchExport, clientAccessRecordKey, sharedClientAccessEntries, filterClientAccessEntries, normalizeClientAccessFilters } from '../modules/client-access-model.js';
import { createNodeOrderSync, orderNodesBySavedOrder } from '../modules/node-order.js';
import { accountStorage } from '../modules/account-storage.js';
import { segmentedField } from './preset-picker.js';
import { nodeDialogContext, nodeName } from './node-region.js';
import { patch } from './live-dom.js';
import { filterbar, copyText, node, button, actions, stack, section, table, field, muted, list, notice, pathID } from './ui.js';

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
  const format = field('导出格式', 'format', 'url', { options: [['mihomo','Mihomo YAML'], ['sing-box','sing-box JSON'], ['xray','Xray JSON'], ['url','分享 URI / 原生']] });
  const segment = segmentedField(format, '导出格式');
  const agentFor = entry => groupAgent({agent_id:entry.agent_id,entries:[entry]});
  const dialogFor = entry => nodeDialogContext(ctx, agentFor(entry)).dialog;
  const result = node('div', { className: 'a-stack a-access-results' }, section('接入配置', loadingTable(['入站', '协议', '客户端', '操作'], '客户端接入')));
  const preview = node('div',{hidden:true});
  let previewing;
  const scopes = new Map();
  function clearPreview() { previewing = null; preview.hidden = true; preview.replaceChildren(); }
  function showExport(entry,item,control) {
    const expectedFormat = selectedFormat();
    return ctx.mutate(control,async () => {
      await validate(entry,item);
      if (!current() || expectedFormat !== selectedFormat()) return;
      const exported = clientAccessExport(item,expectedFormat);
      if (!exported.value) throw new Error(exported.error || '暂无接入配置');
      previewing = {entry,item,format:expectedFormat};
      preview.replaceChildren(section('导出配置预览',node('div',{className:'a-card-body'},node('pre',{className:'a-code',tabindex:0},exported.value)),
        actions(button('下载文件',event=>void downloadExport(entry,item,event.currentTarget)),
        button('收起',()=>{clearPreview();if (control.isConnected) control.focus();})),
        [item.tag,exported.format].filter(Boolean).join(' · ')));
      preview.hidden = false;
      preview.querySelector('pre').focus({preventScroll:true});
      preview.scrollIntoView({block:'nearest'});
    });
  }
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
  const selectedFormat = () => format.querySelector('select').value;
  const current = () => ctx.current() && !ctx.signal.aborted;
  async function authorizedEntries() {
    const received = list(await ctx.api('/client-access'));
    if (!current()) throw new DOMException('页面已切换', 'AbortError');
    return received;
  }
  function matching(received, entry, item) {
    const resource = received.find(candidate => clientAccessRecordKey(candidate) === clientAccessRecordKey(entry));
    const profile = resource?.profiles?.find(candidate => clientAccessRecordKey(resource, candidate) === clientAccessRecordKey(entry, item));
    return resource?.config_version === entry.config_version && JSON.stringify(profile) === JSON.stringify(item) ? profile : null;
  }
  async function validate(entry, item) {
    if (!matching(await authorizedEntries(), entry, item)) throw new Error('接入配置已变更，请刷新后重试');
  }
  function track(box, entry, item) {
    scopes.set(box, { entry, item });
    box.addEventListener('close', () => scopes.delete(box), { once: true });
    return box;
  }
  function copy(value, control, check, error = "") {
    return ctx.mutate(control, async () => {
      await check();
      await copyText(String(value), current);
      if (current()) ctx.announce(error ? `已复制可用方案；未输出：${error}` : '已复制', error ? 'error' : undefined);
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
  function downloadExport(entry, item, control) {
    return ctx.mutate(control, async () => {
      const requestedFormat = selectedFormat();
      await validate(entry, item);
      const exported = clientAccessExport(item, requestedFormat);
      for (const [index, output] of exported.outputs.entries()) download(output.value, `client-${entry.engine}-${item.port}-${index + 1}.${output.extension}`, output.mime);
      if (exported.error) throw new Error(`未输出：${exported.error}`);
    });
  }
  function secret(label, value, multiline = false, check = async () => {}, output) {
    const content = field(label, 'export', String(value ?? ''), multiline ? { multiline: 8, readonly: true, spellcheck: false } : { type: 'password', readonly: true, autocomplete: 'off' });
    const input = content.querySelector('input,textarea');
    let revealed = false;
    if (multiline) input.value = '••••••••';
    const toggle = button('显示', event => {
      const masked = !revealed; revealed = masked;
      if (multiline) input.value = revealed ? String(value ?? '') : '••••••••'; else input.type = revealed ? 'text' : 'password';
      event.currentTarget.textContent = masked ? '隐藏' : '显示'; event.currentTarget.setAttribute('aria-pressed', String(masked));
    }, { 'aria-pressed': 'false' });
    return stack(content, actions(toggle, button('复制', event => void copy(String(value ?? ''), event.currentTarget, check)),
      output && button('下载', event => void ctx.mutate(event.currentTarget, async () => { await check(); download(value, `client-config.${output.extension}`, output.mime); }))));
  }
  function details(entry, item) {
    const profile = item.profile || {};
    const exported = clientAccessExport(item, selectedFormat());
    const check = () => validate(entry, item);
    track(dialogFor(entry)(`${item.protocol || entry.engine} · 参数详情`, stack(
      actions(muted(item.tag), muted(`端口 ${item.port}`)),
      ...list(profile.fields).map(part => part.secret ? secret(part.label, part.value, false, check) : field(part.label, 'parameter', part.value, { readonly: true })),
      ...exported.outputs.map(output => secret([output.name, output.format].filter(Boolean).join(' · '), output.value, !output.isURL, check, output)),
      exported.error && notice(exported.error),
    ), { wide: true }), entry, item);
  }
  async function qrCodes(entry, item, control) {
    await ctx.mutate(control, async () => {
      const [{ encode }] = await Promise.all([import('./qr-encoder.js'), validate(entry, item)]);
      if (!current()) return;
      const outputs = clientAccessExport(item, 'url').outputs.filter(output => output.isURL);
      const codes = outputs.map(output => {
        let qr;
        try { qr = encode(output.value, { border:4 }); }
        catch { return notice('此链接超过二维码容量，请复制链接。'); }
        const canvas = node('canvas', { width:qr.size * 4, height:qr.size * 4, className:'a-access-qr', role:'img', 'aria-label':output.name || '接入二维码' });
        const context = canvas.getContext('2d');
        context.fillStyle = '#fff'; context.fillRect(0, 0, canvas.width, canvas.height);
        context.fillStyle = '#18181b';
        qr.data.forEach((row,y) => row.forEach((dark,x) => { if (dark) context.fillRect(x*4,y*4,4,4); }));
        return stack(output.name && node('strong', {}, output.name), canvas);
      });
      const box = dialogFor(entry)('接入二维码', stack(...codes));
      box.dataset.clientQr = '';
      track(box, entry, item);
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
      await validate(entry, item);
      await ctx.api(`/agents/${pathID(entry.agent_id)}/client-address`, { method: 'PUT', body });
      if (!ctx.current()) return;
      ctx.setDirty(false); box.close(); await reload(); ctx.announce('客户端显示参数已保存');
    });
    for (const event of ['input', 'change']) form.addEventListener(event, () => { changed = true; ctx.setDirty(true); });
    const box = dialogFor(entry)('修改显示参数', stack(form, item.address_overridden && button('恢复自动识别', async event => {
      const control = event.currentTarget;
      if (!await ctx.confirm('清除当前端口的手动连接地址？', '恢复自动识别') || !ctx.current()) return;
      await ctx.mutate(control, async () => {
        await validate(entry, item);
        await ctx.api(`/agents/${pathID(entry.agent_id)}/client-address`, { method: 'PUT', body: { address: '', profile: selector } });
        ctx.setDirty(false); box.close(); await reload(); ctx.announce('已恢复自动识别');
      });
    })));
    track(box, entry, item);
    box.onRequestClose = async () => {
      if (changed && !await ctx.confirm('关闭显示参数？尚未保存的修改将丢弃。', '关闭') || !ctx.current()) return;
      ctx.setDirty(false); box.close();
    };
  }
  async function reload() {
    const sequence = ++readSequence;
    const received = await ctx.api('/client-access');
    if (!ctx.current() || sequence !== readSequence) return;
    entries = list(received);
    if (previewing && !matching(entries,previewing.entry,previewing.item)) clearPreview();
    loaded = true;
    updateOptions(agentFilter, agentOptions());
    for (const [box, scope] of scopes) {
      if (matching(entries, scope.entry, scope.item) || scope.invalid) continue;
      if (box.hasAttribute('data-client-qr') || !entries.some(entry => clientAccessRecordKey(entry) === clientAccessRecordKey(scope.entry))) {
        ctx.setDirty(false); box.close();
      } else {
        // Keep an editor's draft visible, but never apply it to a changed
        // deployment. The original controls retain their focus and values.
        scope.invalid = true;
        box.querySelectorAll('.a-dialog-body button').forEach(control => { control.disabled = true; });
        box.querySelectorAll('[name=export]').forEach(input => { if (input.tagName === 'TEXTAREA') input.value = '••••••••'; else input.type = 'password'; });
        box.querySelector('.a-dialog-body').append(notice('接入配置已变更，请关闭后重新打开'));
      }
    }
    draw();
  }
  function copyableNodes(records) {
    return new Set(records.filter(entry => entry.profiles?.length).map(entry => entry.agent_id));
  }
  const emptyResult = message => node('p', {className:'a-empty a-access-empty', role:'status'}, message);
  function draw() {
    segment.sync();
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
    const available = groupClientAccessEntries(entries, agents).map(group => ({ id: group.agent_id }));
    const filters = normalizeClientAccessFilters(entries, available, {
      query: search.querySelector('input').value, agent: agentFilter.querySelector('select').value,
    });
    agentFilter.querySelector('select').value = filters.agent;
    const groups = groupClientAccessEntries(filterClientAccessEntries(scoped, filters), agents);
    if (previewing && (previewing.format !== selectedFormat() || !groups.some(group => group.entries.some(entry => matching([entry],previewing.entry,previewing.item))))) clearPreview();
    const cards = groups.map(group => {
      const agent = groupAgent(group);
      const rows = group.entries.flatMap(entry => list(entry.profiles).map(item => {
        const exported = clientAccessExport(item, selectedFormat());
        const row = [stack(item.tag || '—', muted(`端口 ${item.port}`)), stack(item.protocol || '—',
          exported.format && muted(exported.format), exported.error && muted(exported.error)),
        stack(item.client_name || entry.client_name || item.tag || '—', node('span',{className:'a-access-address'},item.address || entry.address || '')), actions(
          clientAccessExport(item, 'url').outputs.some(output => output.isURL) && button('二维码', event => void qrCodes(entry, item, event.currentTarget)),
          button('参数详情', () => details(entry, item)),
          button('预览', event => void showExport(entry,item,event.currentTarget), {disabled:!exported.value}),
          button('复制', event => void copy(exported.value, event.currentTarget, () => validate(entry, item), exported.error), { disabled: !exported.value }),
          button('下载', event => void downloadExport(entry, item, event.currentTarget), { disabled: !exported.value }),
          ctx.can('agents.manage') && (entry.config_id || agent && ctx.can('agents.manage', agent)) && button('修改显示参数', () => display(entry, item)),
        )];
        row.key = clientAccessRecordKey(entry, item);
        return row;
      }));
      const records = table(['入站', '协议', '客户端', '操作'], rows, { label: '客户端接入', rowKey: row => row.key });
      records.querySelector('.a-table-scroll').classList.add('a-traffic-list');
      const diagnostics = group.entries.filter(entry => !entry.profiles?.length && (entry.error || entry.address_required))
        .map(entry => node('div', { className:'a-card-body' }, notice(entry.error || '暂无接入地址')));
      const card = section(nodeName(ctx, agent), stack(
        ...diagnostics, rows.length ? records : emptyResult('暂无数据'),
      ), actions(button('复制全部协议', event => void copyBatch(group.agent_id, event.currentTarget), { disabled: !copyable.has(group.agent_id) })));
      card.dataset.clientAgent = group.agent_id; card.dataset.refreshKey = group.agent_id;
      return card;
    });
    if (!cards.length) cards.push(emptyResult(entries.length ? '没有符合条件的接入配置' : '暂无数据'));
    patch(result, node('div', {className:'a-stack a-access-results'}, cards));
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
    loaded = false; entries = []; batchCopy.disabled = true; clearPreview();
    updateOptions(agentFilter, agentOptions()); scopes.forEach((_, box) => box.close()); result.replaceChildren();
  } });
  const nodeRead = readRegion(ctx, '节点名称', signal => ctx.api('/agents', { signal }), value => { agents = orderNodesBySavedOrder(list(value), ordering.ids()); draw(); }, { clear() { agents = []; draw(); } });
  const orderRead = readRegion(ctx, '节点排序', () => ordering.load(), () => { agents = orderNodesBySavedOrder(agents, ordering.ids()); draw(); });
  const batchCopy = button('复制全部节点', event => void copyBatch('', event.currentTarget), { disabled: true });
  batchCopy.addEventListener('mutationend', () => { batchCopy.disabled = !copyableNodes(linkedEntries(entries)).size; });
  const toolbar = filterbar(node('div', {className:'a-filter-fields'}, agentFilter, format, search), batchCopy);
  toolbar.classList.add('a-access-toolbar');
  const page = stack(entryRead.element, ctx.can('agents.read') && nodeRead.element, orderRead.element, toolbar, result, preview);
  page.classList.add('a-access-page');
  void entryRead.load(); if (ctx.can('agents.read')) void nodeRead.load(); void orderRead.load();
  ctx.onRefresh(() => Promise.all([entryRead.load(), ctx.can('agents.read') && nodeRead.load(), orderRead.load()]));
  return page;
}

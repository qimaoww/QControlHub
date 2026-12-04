import { resourceField } from './resource-picker.js';
import { bindPreferenceFields } from "./preferences.js";
import { readRegion, loadingForm, loadingTable, preparedDialog } from "./loading.js";
import { patch, listen } from "./live-dom.js";
import { subStoreSelectionPayload, subStoreAddressChoices, groupSubStoreProfiles, filterSubStoreProfiles } from "../modules/substore-model.js";
import { savedNodeOrder } from "../modules/node-order.js";
import { summaryStrip } from './summary-strip.js';
import { nodeName } from "./node-region.js";
import { bindSelectionSurface, node, button, actions, stack, section, table, badge, statusBadge, field, filterbar, muted, list, pathID, query, notice } from "./ui.js";
import { date } from "./operations.js";

export async function substorePage(ctx) {
  let resource, agents = [], loaded = false;
  let sourceStatus = 'all', drawSources = () => counts.update({}, sourceStatus);
  const counts = summaryStrip([['all','全部'],['success','正常','ok'],['failed','异常','bad']], status => {
    sourceStatus = status;
    drawSources();
  });
  const sourceSearch = field('搜索同步源', 'source-search', '', { type:'search', placeholder:'同步源名称或端点', maxlength:200 });
  const sourceQuery = sourceSearch.querySelector('input');
  const scopes = table(['同步源名称','目标端点','关联范围','最近同步','状态','操作'], [], {
    label:'订阅同步源', rowKey:row => row.id,
  });
  scopes.classList.add('a-substore-sources');
  sourceQuery.addEventListener('input', () => drawSources());
  const resetSources = button('重置', () => { sourceQuery.value = ''; sourceStatus = 'all'; drawSources(); });
  const toolbar = filterbar(sourceSearch, resetSources, {summary:counts.element});
  const nodeLabel = (id, name) => {
    const agent = agents.find(item => item.id === id) || {id,name:name || id};
    const label = nodeName(ctx, agent);
    if (agent.status) label.dataset.status = agent.status;
    label.dataset.substoreRegion = id;
    return label;
  };
  let order = savedNodeOrder();
  const root = stack(section('Sub-Store', node('div', { className: 'a-card-body' }, loadingForm(['同步组', '连接设置'], '保存连接'))),
    section('同步节点', stack(node('div', { className: 'a-card-body' }, field('搜索节点', 'search', '', { type: 'search' }), resourceField('节点', 'agent', '', { options: [['', '全部节点']], disabled: true })), loadingTable(['选择', '节点', '内核 / 入站', '同步名称', '地址', '状态'], '同步节点'))));
  bindPreferenceFields(ctx, 'substore', [root]);
  let serial = 0, dirty = false, refreshView, viewTarget;
  const writable = ctx.can("settings.manage");
  const create = writable && button("新建同步组", () => targetForm(), { tone: "primary", disabled:true });
  if (create) ctx.pageActions(create);
  async function reload(targetID = resource?.target_id, remember = true) {
    const request = ++serial;
    const value = await ctx.api(query("/substore-sync", { target_id: targetID }));
    if (!ctx.current() || serial !== request) return;
    resource = value; loaded = true;
    dirty = false;
    ctx.setDirty(false);
    draw();
    if (remember && targetID !== undefined) ctx.preferences?.patch("substore", { target: value.target_id || "" });
  }
  let syncDraft = () => {};
  function markDirty() { syncDraft(); }
  function targetForm(target = null) {
    if (dirty) { ctx.announce("请先保存同步选择。", "error"); return; }
    const form = ctx.form([
      field("同步组名称", "display_name", target?.display_name || "", { required: true, maxlength: 100 }),
      field("同步格式", "sync_format", target?.sync_format || "url", { options: [["url", "URL / 原生格式"], ["mihomo", "Mihomo YAML"]] }),
      field("同步模式", "sync_mode", target?.sync_mode || "incremental", { options: [["incremental", "增量更新，保留远端其他节点"], ["managed", "完全托管，仅保留所选节点"]] }),
      target && field("同时修改远端组名", "rename_remote", false, { type: "checkbox" }),
    ], "保存同步组", async (values, element) => {
      const saved = await ctx.api(target ? `/substore-sync/targets/${pathID(target.id)}` : "/substore-sync/targets", {
        method: target ? "PUT" : "POST", body: { ...values, rename_remote: Boolean(element.elements.rename_remote?.checked) },
      });
      box.close();
      ctx.announce("同步组已保存");
      await reload(saved.id);
    });
    const box = ctx.dialog(target ? "编辑同步组" : "新建同步组", form);
  }
  function draw() {
    if (create) create.disabled = false;
    const targets = list(resource?.targets);
    const target = list(resource.targets).find(item => item.id === resource.target_id);
    let profiles = groupSubStoreProfiles(list(resource.profiles), agents, order).flatMap(group => group.profiles);
    const signature = JSON.stringify([target, resource.targets, resource.settings]);
    if (refreshView && signature === viewTarget) { refreshView(profiles); return; }
    viewTarget = signature;
    let baseline = JSON.stringify(subStoreSelectionPayload(profiles));
    const unavailable = profile => !profile.available || Boolean(target?.sync_format === "mihomo" && profile.mihomo_error);
    const selectTarget = field("同步组", "target", resource.target_id || "", {
      options: [["", "选择同步组"], ...list(resource.targets).map(item => [item.id, item.display_name || item.subscription_name])],
    });
    selectTarget.querySelector("select").addEventListener("change", async event => {
      const control = event.target, next = control.value;
      control.value = resource.target_id || "";
      if (dirty && !await ctx.confirm("当前选择尚未保存，确定切换同步组？", "切换同步组")) {
        control.value = resource.target_id || "";
        return;
      }
      await ctx.mutate(control, async () => {
        selectionFields.disabled = true;
        try { await reload(next); } finally { selectionFields.disabled = false; }
      });
    });
    const disconnect = writable && target && button("移除关联", async event => {
        const control = event.currentTarget;
        if (dirty) { ctx.announce("请先保存同步选择。", "error"); return; }
        if (!await ctx.confirm("移除面板中的同步关系？Sub-Store 远端组会保留。", "移除关联", {tone:"danger",facts:[["同步组",target.display_name || target.subscription_name],["已选配置",target.selection_count || 0]]}) || !ctx.current()) return;
        await ctx.mutate(control, async () => {
          await ctx.api(`/substore-sync/targets/${pathID(target.id)}`, { method: "DELETE" });
          await reload("");
        });
      }, { tone: "danger" });
    const search = field("搜索节点", "search", "", { type: "search" });
    const agentFilter = resourceField("节点", "agent", "", { options: [["", "全部节点"], ...[...new Map(profiles.map(profile => [profile.agent_id, profile.agent_name || profile.agent_id]))].map(([id,name])=>[id,nodeLabel(id,name)])] });
    const rows = node("div"), selectionFields = node("fieldset", { className: "a-form-fields" }, rows);
    bindSelectionSurface(rows, { selector: 'tbody tr', preserveControls: true, signal: ctx.signal });
    let save, sync;
    syncDraft = () => {
      dirty = JSON.stringify(subStoreSelectionPayload(profiles)) !== baseline; ctx.setDirty(dirty);
      if (save) save.disabled = !target || !dirty;
      if (sync) {
        const selected = profiles.filter(profile => profile.selected);
        sync.disabled = !target || !resource.settings?.configured || dirty || selected.some(unavailable) || !(selected.length || target?.last_synced_at);
      }
    };
    bindPreferenceFields(ctx, 'substore', [search, agentFilter], { restore: () => drawRows() });
    function drawRows() {
      const q = search.querySelector("input").value.toLowerCase();
      const visible = filterSubStoreProfiles(profiles, agentFilter.querySelector("select").value, q);
      const content = table(["选择", "节点", "内核 / 入站", "同步名称", "地址", "状态"], visible.map(profile => {
        const blocked = unavailable(profile);
        const selected = field("同步", "selected", profile.selected, { type: "checkbox", disabled: !writable || !target || blocked });
        listen(selected.querySelector("input"), "change", event => {
          profile.selected = event.target.checked;
          name.querySelector("input").disabled = address.querySelector("select").disabled = !profile.selected;
          showParameters(event.target.closest("tr"));
          markDirty();
        });
        const name = field("名称", "name", profile.custom_name || profile.default_name || "", { maxlength: 100, disabled: !writable || !target || blocked || !profile.selected });
        listen(name.querySelector("input"), "input", event => { profile.custom_name = event.target.value; markDirty(); });
        const address = field("地址", "address", profile.address_mode || "auto", { options: subStoreAddressChoices(profile).map(item => [item.value, item.label]),
          disabled: !writable || !target || blocked || !profile.selected });
        listen(address.querySelector("select"), "change", event => { profile.address_mode = event.target.value; markDirty(); });
        const nameView = node("div", {"data-substore-name":""}), addressView = node("div", {"data-substore-address":""});
        function showParameters(row) {
          const editing = writable && target && !blocked && profile.selected;
          (row?.querySelector("[data-substore-name]") || nameView).replaceChildren(editing ? name : muted(profile.custom_name || profile.default_name || "—"));
          (row?.querySelector("[data-substore-address]") || addressView).replaceChildren(editing ? address : muted(subStoreAddressChoices(profile).find(item => item.value === (profile.address_mode || "auto"))?.label || "自动选择"));
        }
        showParameters();
        return [selected, stack(nodeLabel(profile.agent_id,profile.agent_name),
          profile.engine === "ss-rust" && muted(profile.custom_name || profile.default_name || profile.profile_tag)), stack(actions(badge(profile.engine)), muted(profile.profile_tag)),
          nameView, addressView, blocked ? stack(notice(profile.mihomo_error || profile.unavailable_reason || "源配置不可用", "warn"),
            writable && target && profile.selected && button("移除选择", () => { profile.selected = false; markDirty(); drawRows(); search.querySelector("input").focus({ preventScroll: true }); })) : badge("可同步", "ok")];
      }), { label: "同步节点", columnWidths: [80, 260, 180, 320, 240, 220], rowKey: (_, index) => {
        const profile = visible[index]; return JSON.stringify([profile.agent_id,profile.engine,profile.profile_tag,profile.config_id || ""]);
      } });
      content.classList.add("a-probe-list");
      content.querySelectorAll('tbody tr').forEach(row => {
        const input = row.querySelector('input[type=checkbox]');
        if (input && !input.disabled) row.tabIndex = 0;
      });
      if (rows.firstElementChild) patch(rows.firstElementChild, content); else rows.append(content);
    }
    drawRows();
    search.querySelector("input").addEventListener("input", drawRows);
    agentFilter.querySelector("select").addEventListener("change", drawRows);
    save = writable && button("保存所选节点", event => void ctx.mutate(event.currentTarget, async () => {
      if (!target) return;
      selectionFields.disabled = true;
      try {
        const selections = subStoreSelectionPayload(profiles);
        await ctx.api("/substore-sync/selections", { method: "PUT", body: { target_id: target.id, selections } });
        if (!ctx.current()) return;
        baseline = JSON.stringify(selections); syncDraft();
        ctx.announce("同步选择已保存");
        await reload(target.id);
      } finally { selectionFields.disabled = false; }
    }), { disabled: !target });
    sync = writable && button("立即同步", async event => {
      const control = event.currentTarget;
      if (dirty) { ctx.announce("请先保存同步选择。", "error"); return; }
      if (target.sync_mode === "managed" && !await ctx.confirm("完全托管同步会让远端组仅保留当前所选节点，确定同步？", "立即同步")) return;
      if (!ctx.current()) return;
      await ctx.mutate(control, async () => {
        const result = await ctx.api("/substore-sync/run", { method: "POST", body: { target_id: target.id } });
        ctx.announce(`已同步 ${result.node_count} 个节点`);
        await reload(target.id);
      });
    }, { disabled: !target || !resource.settings?.configured });
    if (save) save.addEventListener("mutationend", () => syncDraft());
    if (sync) sync.addEventListener("mutationend", () => syncDraft());
    syncDraft();
    function receipt(item) {
      ctx.dialog('同步回执',stack(
        badge(item.last_sync_status === 'success'?'同步成功':'同步失败', item.last_sync_status === 'success'?'ok':'bad'),
        table(['项目','内容'],[['同步组',item.display_name || item.subscription_name],['同步时间',date(item.last_synced_at)],['已选配置',item.selection_count || 0]]),
        item.last_sync_error && notice(item.last_sync_error)));
    }
    drawSources = () => {
      counts.update({all:targets.length, success:targets.filter(item=>item.last_sync_status==='success').length, failed:targets.filter(item=>item.last_sync_status==='failed').length}, sourceStatus);
      const term = sourceQuery.value.trim().toLowerCase();
      const endpoint = resource.settings?.endpoint_hint;
      const visible = targets.filter(item => (sourceStatus === 'all' || item.last_sync_status === sourceStatus) &&
        [item.display_name, item.subscription_name, endpoint].some(value => String(value || '').toLowerCase().includes(term)));
      scopes.updateRows(visible.map(item => Object.assign([
        item.display_name || item.subscription_name, endpoint || '—', (item.selection_count || 0) + ' 项配置',
        item.last_synced_at ? button(date(item.last_synced_at),()=>receipt(item)):'—',
        statusBadge(({success:'正常', failed:'同步异常'})[item.last_sync_status] || '尚未同步', ({success:'ok',failed:'bad'})[item.last_sync_status]),
        actions(button(item.id===target?.id?'当前范围':'查看范围',()=>{
          const select=selectTarget.querySelector('select'); select.value=item.id;select.dispatchEvent(new Event('change',{bubbles:true}));
        },{disabled:item.id===target?.id}),writable && button('编辑',()=>targetForm(item))),
      ], {id:item.id})));
    };
    drawSources();
    function openRemote() {
      if (dirty) { ctx.announce("请先保存同步选择。", "error"); return; }
      preparedDialog(ctx, '关联远端现有组', ['远端组', '面板名称', '同步格式'], async local => {
        const remote = list(await local.api('/substore-sync/remote-targets')).filter(item => !item.imported || item.subscription_name === target?.subscription_name);
        const display = field('面板名称', 'display_name', target?.display_name || '', {required:true, maxlength:100});
        const choices = remote.map(item => node('label', {className:'a-check'},
          node('input', {type:'radio', name:'subscription_name', value:item.subscription_name, required:true, checked:item.subscription_name === target?.subscription_name,
            onchange:() => { if (!display.querySelector('input').value) display.querySelector('input').value = item.subscription_name; }}),
          node('strong', {}, item.subscription_name), muted(item.node_count + ' 个节点')));
        const form = local.form([
          node('fieldset', {className:'a-substore-groups'}, node('legend', {}, '远端现有组'), choices.length ? choices : muted('暂无可关联的远端组')),
          display, field('同步格式', 'sync_format', target?.sync_format || 'url', {options:[['url','URL / 原生格式'],['mihomo','Mihomo YAML']]}),
        ], target ? '更换关联组' : '加入同步组', async values => {
          const saved = await ctx.api(target ? `/substore-sync/targets/${pathID(target.id)}/remote` : "/substore-sync/targets/import", {method:'POST', body:values});
          box.close(); await reload(saved.id);
        });
        if (!choices.length) form.querySelector('[type=submit]').disabled = true;
        const box = local.dialog('关联远端现有组', form);
      }, {wide:false, submit:target ? '更换关联组' : '加入同步组'});
    }
    function connection() {
      if (dirty) { ctx.announce('请先保存同步选择。', 'error'); return; }
      const configured = resource.settings?.configured;
      const address = field('Sub-Store API 地址', 'endpoint_url', '', {type:'password', autocomplete:'new-password',
        required:!configured, hint:configured ? '留空保留当前地址' : '填写包含后端路径口令的地址'});
      const test = button('测试已保存连接', event => void ctx.mutate(event.currentTarget, async () => {
        await ctx.api("/substore-sync/test", {method:'POST'}); ctx.announce('Sub-Store 连接正常');
      }), {disabled:!configured});
      address.addEventListener('input', () => { test.disabled = !configured || Boolean(address.querySelector('input').value); });
      const form = ctx.form([address, configured && muted(resource.settings.endpoint_hint || '')], '保存连接', async values => {
        await ctx.api("/substore-sync/settings", {method:'PUT', body:values});
        box.close(); ctx.announce('连接设置已保存'); await reload();
      });
      form.querySelector(':scope > .a-actions').prepend(test);
      const box = ctx.dialog("Sub-Store 连接设置", form);
    }
    const fresh = section('同步源', stack(scopes,
      node('div', {className:'a-card-body a-stack'},
        node('div', {className:'a-card-tools'}, node('h2', {}, '同步节点'), actions(selectTarget, search, agentFilter)),
        selectionFields, actions(save, sync))), actions(
      writable && button('连接设置', connection),
      writable && button('关联远端现有组', openRemote, {disabled:!resource.settings?.configured}), disconnect));
    root.replaceChildren(fresh);
    refreshView = received => {
      profiles = received;
      baseline = JSON.stringify(subStoreSelectionPayload(profiles));
      const filter = agentFilter.querySelector('select'), selected = filter.value;
      const options = [...new Map(profiles.map(profile => [profile.agent_id, profile.agent_name || profile.agent_id]))];
      const signature = JSON.stringify(options.map(([id,name])=>[id,name,agents.find(agent=>agent.id===id)?.region_code,agents.find(agent=>agent.id===id)?.status]));
      if (filter.dataset.options !== signature) {
        filter.replaceChildren(filter.querySelector('button'), node('option', {value:''}, '全部节点'), ...options.map(([value, name]) => node('option', {value}, nodeLabel(value,name))));
        filter.value = options.some(([value]) => value === selected) ? selected : '';
        filter.dataset.options = signature;
      }
      drawRows(); syncDraft();
    };
  }
  const resourceRead = readRegion(ctx, '订阅同步', async () => {
    if (dirty) { ctx.announce('当前同步选择尚未保存。', 'error'); return; }
    await ctx.preferences?.ready();
    if (!ctx.current()) return;
    const target = resource?.target_id ?? ctx.preferences?.get('substore').target;
    // First fetch validates membership; a missing saved target falls back once.
    if (!resource && target) {
      const available = await ctx.api('/substore-sync');
      if (!ctx.current()) return;
      if (list(available.targets).some(item => item.id === target)) await reload(target, false);
      else { resource = available; loaded = true; ctx.preferences?.patch('substore', { target: available.target_id || '' }); draw(); }
    } else await reload(target, false);
  }, () => {}, { clear() {
    resource = null; loaded = false; refreshView = null;
    drawSources = () => counts.update({}, sourceStatus); drawSources(); scopes.updateRows([]);
    if (create) create.disabled = true;
    root.replaceChildren(notice('没有访问订阅同步的权限。'));
  } });
  const agentRead = readRegion(ctx, '节点信息', signal => ctx.api('/agents', { signal }), value => {
    agents = list(value);
    if (loaded && !dirty) draw();
  }, { clear() { agents = []; } });
  const orderRead = readRegion(ctx, '节点排序', signal => ctx.api('/preferences/node-order', { signal }), value => { order = value.ids || []; if (loaded && !dirty) draw(); });
  void resourceRead.load(); if (ctx.can('agents.read')) void agentRead.load(); void orderRead.load();
  ctx.onRefresh(() => Promise.all([resourceRead.load(), ctx.can('agents.read') && agentRead.load(), orderRead.load()]));
  return stack(toolbar, resourceRead.element, ctx.can('agents.read') && agentRead.element, orderRead.element, root);
}

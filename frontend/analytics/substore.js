import { resourceField, selectMenuOpen } from "./resource-picker.js";
import { bindPreferenceFields } from "./preferences.js";
import { pageNavigation, recordPages } from "./page-size.js";
import { readRegion, loadingTable, preparedDialog } from "./loading.js";
import { poll } from "./live-dom.js";
import { formatDate as date, captureReadTimes } from "./appearance.js";
import { subStoreSelectionPayload, subStoreAddressChoices, subStoreAddressModeLabel, groupSubStoreProfiles, filterSubStoreProfiles } from "../modules/substore-model.js";
import { savedNodeOrder } from "../modules/node-order.js";
import { summaryStrip } from "./summary-strip.js";
import { nodeName } from "./node-region.js";
import { bindSelectionSurface, node, button, actions, stack, section, table, badge, statusBadge, field, filterbar, muted, list, pathID, query, notice } from "./ui.js";

const groupColumns = ["同步组名称", "目标端点", "关联范围", "最近同步", "状态", "操作"];
const nodeColumns = ["选择", "节点", "内核与入站", "同步名称", "地址", "状态"];
const compactPageSize = 6;
const groupStates = {
  success: ["正常", "ok"],
  failed: ["同步异常", "bad"],
  never: ["尚未同步", ""],
};
const firstGroup = ["", "选择同步组"];
const allNodes = ["", "全部节点"];
const groupName = group => group?.display_name || group?.subscription_name || "";
const groupState = group => Object.hasOwn(groupStates, group.last_sync_status) ? group.last_sync_status : "never";
const profileKey = profile => JSON.stringify([profile.agent_id, profile.engine, profile.profile_tag, profile.config_id || ""]);

function flatField(label, name, value, attrs) {
  const wrapper = field(label, name, value, { ...attrs, "aria-label": label });
  wrapper.querySelector("label").remove();
  wrapper.firstElementChild.removeAttribute("id");
  return wrapper;
}

function updateOptions(select, choices, selected = select.value) {
  const options = choices.map(([value, label, disabled]) => node("option", { value, disabled }, label));
  if (select.options.length !== options.length || options.some((option, i) => !option.isEqualNode(select.options[i]))) {
    select.replaceChildren(select.firstElementChild, ...options);
  }
  const value = options.some(option => option.value === selected) ? selected : "";
  if (select.value !== value) select.value = value;
}

function missingAddress(profile) {
  return !profile.addressChoices.some(choice => choice.value === (profile.address_mode || "auto"));
}

function addressOptions(profile) {
  const choices = profile.addressChoices.map(item => [item.value, item.label]);
  if (missingAddress(profile)) {
    const label = profile.address_mode === "both" ? "双栈" : subStoreAddressModeLabel(profile.address_mode);
    choices.push([profile.address_mode, `${label}（不可用）`, true]);
  }
  return choices;
}

export async function substorePage(ctx) {
  const writable = ctx.can("settings.manage");
  const canReadAgents = ctx.can("agents.read");
  const readTimes = captureReadTimes();
  let resource, target, resourceSignature, profiles = [], agents = [], order = savedNodeOrder();
  let sourceStatus = "all", dirty = false, baseline = "[]", serial = 0, switching = false, accessDenied = false;
  let visibleProfiles = [], pageAnchor = 0;

  const counts = summaryStrip([["all", "全部"], ["success", "正常", "ok"], ["failed", "异常", "bad"], ["never", "尚未同步", "neutral"]], value => {
    sourceStatus = value;
    drawScopes();
  });
  const sourceSearch = flatField("搜索同步组名称或目标端点", "source-search", "", { type: "search", placeholder: "搜索同步组名称或目标端点", maxlength: 200 });
  const sourceQuery = sourceSearch.querySelector("input");
  sourceQuery.addEventListener("input", drawScopes);
  const resetSources = button("重置", () => {
    sourceQuery.value = "";
    sourceStatus = "all";
    drawScopes();
  });
  const toolbar = filterbar(sourceSearch, resetSources, { summary: counts.element });
  toolbar.classList.add("a-substore-toolbar");

  const scopeActions = actions();
  const connect = writable && button("连接设置", connection, { disabled: true });
  const remote = writable && button("关联远端组", openRemote, { disabled: true });
  const create = writable && button("新建同步组", () => targetForm(), { glyph: "plus", tone: "primary", disabled: true });
  const disconnect = writable && button("移除关联", removeTarget, { tone: "danger", hidden: true, disabled: true });
  if (writable) {
    scopeActions.append(connect, remote, disconnect);
    ctx.pageActions(create);
  }

  const scopes = loadingTable(groupColumns, "同步组", { rowKey: row => row.id, paginate: 0, motion: false, emptyText: "没有匹配的同步组" });
  const scopeCard = section("同步组", scopes, writable && scopeActions);
  scopeCard.classList.add("a-substore-scopes");

  const groupFilter = flatField("同步组", "target", "", { options: [firstGroup], disabled: true });
  const selectTarget = groupFilter.querySelector("select");
  selectTarget.addEventListener("change", () => void switchTarget(selectTarget.value));
  const search = flatField("搜索节点、内核或入站", "search", "", { type: "search", placeholder: "搜索节点、内核或入站", maxlength: 200 });
  const searchInput = search.querySelector("input");
  const agentFilter = resourceField("节点", "agent", "", { options: [allNodes], "aria-label": "节点" });
  const selectAgent = agentFilter.querySelector("select");
  const agentTrigger = agentFilter.querySelector(".a-resource-trigger");
  agentFilter.querySelector("label").remove();
  agentTrigger.removeAttribute("aria-labelledby");
  agentTrigger.setAttribute("aria-label", "节点");
  selectAgent.setAttribute("aria-describedby", agentTrigger.firstElementChild.id);
  const onlySelected = button("仅看已选", () => {
    onlySelected.setAttribute("aria-pressed", String(onlySelected.getAttribute("aria-pressed") !== "true"));
    filterRows();
  }, { "aria-pressed": "false" });
  const nodeFilters = node("div", { className: "a-substore-node-filters a-compact-filters" }, groupFilter, search, agentFilter, onlySelected);

  const save = writable && button("保存所选节点", event => void saveSelection(event.currentTarget),
    { "aria-label": "保存所选节点", disabled: true });
  if (save) {
    const compact = matchMedia("(max-width: 480px)");
    const rename = () => { save.textContent = compact.matches ? "保存选择" : "保存所选节点"; };
    rename();
    compact.addEventListener("change", rename, { signal: ctx.signal });
  }
  const sync = writable && button("立即同步", event => void runSync(event.currentTarget), { disabled: true });
  const selectedCount = node("span", { className: "a-muted", "aria-live": "polite" });
  const nodeActions = node("div", { className: "a-actions a-substore-node-actions" }, save, sync);
  const paging = recordPages(renderNodeRows, compactPageSize);
  const pages = pageNavigation(paging);
  pages.element.firstElementChild.setAttribute("aria-live", "polite");
  const nodes = loadingTable(nodeColumns, "同步节点", {
    paginate: false, rowKey: row => row.key, motion: false, emptyText: "没有匹配的同步节点",
  });
  const body = nodes.querySelector("tbody");
  const selectionFields = node("fieldset", { className: "a-form-fields", disabled: true }, nodes, pages.element);
  const nodeCard = node("section", { className: "a-card a-substore-nodes" },
    node("div", { className: "a-card-head" },
      node("div", { className: "a-substore-node-heading" }, node("h2", {}, "同步节点"), selectedCount), nodeActions),
    nodeFilters, selectionFields);

  const root = stack(toolbar, scopeCard, nodeCard);
  root.classList.add("a-substore-page");
  bindSelectionSurface(nodes, { selector: "tbody tr[data-refresh-key]", preserveControls: true, signal: ctx.signal });
  bindPreferenceFields(ctx, "substore", [search, agentFilter], { restore: filterRows });
  searchInput.addEventListener("input", filterRows);
  selectAgent.addEventListener("change", filterRows);
  pages.element.addEventListener("click", event => {
    if (!event.target.closest("button")) return;
    pageAnchor = paging.start - 1;
    if (nodes.getBoundingClientRect().top < ctx.readHeader.getBoundingClientRect().bottom) {
      nodes.scrollIntoView({ block: "start" });
    }
  });
  const resize = new ResizeObserver(fitNodeRows);
  for (const part of [toolbar, scopeCard, nodeCard.firstElementChild, nodeFilters]) resize.observe(part);
  window.addEventListener("resize", fitNodeRows, { signal: ctx.signal });
  ctx.signal.addEventListener("abort", () => resize.disconnect(), { once: true });
  for (const control of [save, sync, selectTarget].filter(Boolean)) control.addEventListener("mutationend", updateControls);

  function fitNodeRows() {
    if (!resource || !root.isConnected) return;
    // Use document coordinates so scrolling and tall diagnostic rows cannot change the page size.
    const rowHeight = parseFloat(getComputedStyle(nodeCard).getPropertyValue("--record-height"));
    const bottom = parseFloat(getComputedStyle(root.closest("main")).paddingBottom);
    const available = innerHeight - (body.getBoundingClientRect().top + scrollY) - bottom;
    const footer = pages.element.offsetHeight || rowHeight;
    const size = getComputedStyle(body).display === "grid" ? compactPageSize
      : Math.max(compactPageSize, Math.floor((available - footer) / rowHeight));
    if (paging.size === size) return;
    const focused = document.activeElement?.closest("tr[data-refresh-key]");
    if (body.contains(focused)) pageAnchor = paging.start - 1 + focused.sectionRowIndex;
    paging.setSize(size, pageAnchor);
  }

  function orderedProfiles() {
    return groupSubStoreProfiles(profiles, agents, order).flatMap(group => group.profiles);
  }

  function nodeLabel(id, name) {
    const agent = agents.find(item => item.id === id);
    const label = nodeName(ctx, { ...agent, id, name: agent?.name || name || id });
    if (agent?.status) label.dataset.status = agent.status;
    label.dataset.substoreRegion = id;
    return label;
  }

  function unavailable(profile) {
    return !profile.available || (target?.sync_format === "mihomo" && Boolean(profile.mihomo_error));
  }

  function updateControls() {
    const selected = profiles.filter(profile => profile.selected);
    const count = `已选 ${selected.length} / ${profiles.length} 项`;
    if (selectedCount.textContent !== count) selectedCount.textContent = count;
    if (!selectTarget.hasAttribute("aria-busy")) selectTarget.toggleAttribute("disabled", !list(resource?.targets).length);
    if (!writable) return;
    create.toggleAttribute("disabled", !resource);
    connect.toggleAttribute("disabled", !resource);
    remote.toggleAttribute("disabled", !resource?.settings?.configured);
    disconnect.hidden = !target;
    disconnect.toggleAttribute("disabled", !target || disconnect.hasAttribute("aria-busy"));
    const invalid = selected.find(profile => !profile.available || missingAddress(profile));
    for (const control of [save, sync]) {
      if (invalid) control.title = `请先处理不可同步的配置：${invalid.agent_name || invalid.agent_id} · ${invalid.profile_tag}`;
      else control.removeAttribute("title");
    }
    if (!save.hasAttribute("aria-busy")) save.toggleAttribute("disabled", !target || !dirty || Boolean(invalid));
    if (!sync.hasAttribute("aria-busy")) sync.toggleAttribute("disabled",
      !target || !resource?.settings?.configured || dirty || invalid || selected.some(unavailable) || !(selected.length || target?.last_synced_at));
  }

  function syncDraft() {
    dirty = JSON.stringify(subStoreSelectionPayload(profiles)) !== baseline;
    ctx.setDirty(dirty);
    updateControls();
  }

  function nodeCells(profile) {
    const blocked = unavailable(profile);
    const editable = Boolean(writable && target && !blocked);
    const editing = editable && profile.selected;
    const name = profile.custom_name || profile.default_name || "";
    const addressChoices = addressOptions(profile);
    const [, address] = addressChoices.find(([value]) => value === (profile.address_mode || "auto"));
    const pick = node("input", { type: "checkbox", name: "selected", checked: profile.selected, disabled: !editable,
      "aria-label": `选择 ${profile.agent_name || profile.agent_id} · ${profile.profile_tag}`,
      onchange: event => { profile.selected = event.target.checked; syncDraft(); drawRows(); } });
    const syncName = editing
      ? flatField("同步名称", "name", name, { maxlength: 100, oninput: event => { profile.custom_name = event.target.value; syncDraft(); } })
      : node("span", { className: "a-ellipsis", title: name }, name || "—");
    const syncAddress = editing
      ? flatField("地址", "address", profile.address_mode || "auto", {
        options: addressChoices,
        onchange: event => { profile.address_mode = event.target.value; syncDraft(); renderNodeRows(); },
      })
      : node("span", { className: "a-muted a-ellipsis", title: address }, address);
    const status = blocked
      ? node("div", { className: "a-substore-blocked" },
        statusBadge("不可同步", "warn"),
        muted((profile.available && profile.mihomo_error) || profile.unavailable_reason || "源配置不可用"),
        writable && target && profile.selected && button("移除选择", () => {
          profile.selected = false; syncDraft(); drawRows(); searchInput.focus({ preventScroll: true });
        }))
      : missingAddress(profile) ? statusBadge("不可同步", "warn") : statusBadge("可同步", "ok");
    const inbound = node("div", { className: "a-record-line" },
      node("span", { className: "a-substore-engine" }, profile.engine),
      node("span", { className: "a-ellipsis", title: profile.profile_tag }, profile.profile_tag));
    const cells = [pick, nodeLabel(profile.agent_id, profile.agent_name), inbound, syncName, syncAddress, status];
    return Object.assign(cells, { key: profileKey(profile) });
  }

  function renderNodeRows() {
    const pageProfiles = paging.slice(visibleProfiles);
    nodes.updateRows(pageProfiles.map(nodeCells));
    pages.update(paging.last > 1);
    for (const row of body.rows) {
      const profile = pageProfiles[row.sectionRowIndex];
      const pick = row.querySelector('input[name="selected"]');
      if (pick.checked !== Boolean(profile.selected)) pick.checked = Boolean(profile.selected);
      if (pick.disabled) row.removeAttribute("tabindex");
      else if (row.tabIndex !== 0) row.tabIndex = 0;
      const name = row.querySelector('input[name="name"]');
      const value = profile.custom_name ?? profile.default_name ?? "";
      if (name && name.value !== value) name.value = value;
      const address = row.querySelector('select[name="address"]');
      if (address) updateOptions(address, addressOptions(profile), profile.address_mode || "auto");
    }
  }

  function filterRows() {
    drawRows(true);
  }

  function drawRows(reset = false) {
    if (!resource) return;
    const selected = onlySelected.getAttribute("aria-pressed") === "true";
    visibleProfiles = filterSubStoreProfiles(orderedProfiles(), selectAgent.value, searchInput.value)
      .filter(profile => !selected || profile.selected);
    if (reset) pageAnchor = 0;
    if (reset && paging.page !== 1) paging.setPage(1);
    else renderNodeRows();
  }

  function receipt(item) {
    ctx.dialog("同步回执", stack(
      statusBadge(item.last_sync_status === "success" ? "同步成功" : "同步失败", item.last_sync_status === "success" ? "ok" : "bad"),
      table(["项目", "内容"], [["同步组", groupName(item)], ["同步时间", date(item.last_synced_at)], ["已选配置", item.selection_count || 0]]),
      item.last_sync_error && notice(item.last_sync_error)), {size:"sm"});
  }

  function drawScopes() {
    const targets = list(resource?.targets);
    const totals = { all: targets.length, success: 0, failed: 0, never: 0 };
    for (const item of targets) totals[groupState(item)]++;
    counts.update(totals, sourceStatus);
    if (!resource) return;
    const term = sourceQuery.value.trim().toLowerCase();
    const times = readTimes(targets.map(item => `${item.id}:${item.last_synced_at}`));
    const hint = resource.settings?.endpoint_hint;
    const visible = targets.filter(item => (sourceStatus === "all" || groupState(item) === sourceStatus) &&
      [item.display_name, item.subscription_name, hint].some(value => String(value || "").toLowerCase().includes(term)));
    scopes.updateRows(visible.map(item => {
      const active = item.id === target?.id;
      const name = groupName(item);
      const endpoint = hint || (item.subscription_name !== name && item.subscription_name);
      const timestamp = date(item.last_synced_at, { now: times.get(`${item.id}:${item.last_synced_at}`) });
      return Object.assign([
        node("strong", { className: "a-ellipsis", title: name }, name || "—"),
        node("span", { className: "a-muted a-ellipsis", "data-no-endpoint": !endpoint, title: endpoint || undefined }, endpoint || "—"),
        `${item.selection_count || 0} 项配置`,
        timestamp === "—" ? timestamp : button(node("time", { datetime: item.last_synced_at }, timestamp), () => receipt(item),
          { className: "a-substore-receipt", title: "查看同步回执" }),
        statusBadge(...groupStates[groupState(item)]),
        actions(button(active ? "当前范围" : "管理节点", () => void switchTarget(item.id),
          { disabled: active, "aria-current": active ? "true" : undefined }), writable && button("编辑", () => targetForm(item))),
      ], { id: item.id });
    }));
  }

  function drawAgentOptions(reset = false) {
    const available = new Map(orderedProfiles().map(profile => [profile.agent_id, profile.agent_name]));
    if (!selectMenuOpen(selectAgent)) {
      const previous = selectAgent.value;
      updateOptions(selectAgent, [allNodes, ...[...available].map(([id, name]) => [id, nodeLabel(id, name)])]);
      if (previous && !selectAgent.value) {
        ctx.preferences?.patch("substore", { agent: "" });
        reset = true;
      }
    }
    drawRows(reset);
  }

  function canRefresh() {
    return !dirty && !switching && !document.querySelector("dialog[open]") && !root.closest("[aria-busy=true]") &&
      !Array.from(root.querySelectorAll("select")).some(selectMenuOpen);
  }

  async function reload(targetID = resource?.target_id, remember = true, { signal = ctx.signal, quiet = false } = {}) {
    const request = ++serial;
    const current = () => ctx.current() && !signal.aborted && serial === request;
    let value;
    try {
      try {
        value = await ctx.api(query("/substore-sync", { target_id: targetID }), { signal });
      } catch (error) {
        if (error.status !== 404 || !quiet || !targetID || !current()) throw error;
        value = await ctx.api("/substore-sync", { signal });
        remember = true;
      }
    } catch (error) {
      if (current()) throw error;
      return;
    }
    if (!current() || (quiet && !canRefresh())) return;
    const signature = JSON.stringify(value);
    if (quiet && signature === resourceSignature) return;
    accessDenied = false;
    resourceSignature = signature;
    const targetChanged = resource?.target_id !== value.target_id;
    resource = value;
    target = list(resource.targets).find(item => item.id === resource.target_id);
    profiles = list(resource.profiles).map(profile => ({ ...profile, addressChoices: subStoreAddressChoices(profile) }));
    baseline = JSON.stringify(subStoreSelectionPayload(profiles));
    updateOptions(selectTarget, [firstGroup, ...list(resource.targets).map(item => [item.id, groupName(item)])], resource.target_id || "");
    drawScopes();
    drawAgentOptions(targetChanged);
    fitNodeRows();
    syncDraft();
    if (quiet) selectionFields.disabled = false;
    if (remember) ctx.preferences?.patch("substore", { target: resource.target_id || "" });
  }

  async function switchTarget(next) {
    const currentID = resource?.target_id || "";
    if (selectTarget.value !== currentID) selectTarget.value = currentID;
    if (!next || !resource || next === resource.target_id || switching) return;
    switching = true;
    try {
      if (dirty && !await ctx.confirm("当前选择尚未保存，确定切换同步组？", "切换同步组")) return;
      if (!ctx.current()) return;
      await ctx.mutate(selectTarget, async () => {
        await lockSelection(() => reload(next));
      });
    } finally { switching = false; }
  }

  async function removeTarget(event) {
    const control = event.currentTarget;
    const item = target;
    if (dirty) { ctx.announce("请先保存同步选择。", "error"); return; }
    if (!item || !await ctx.confirm("移除面板中的同步关系？Sub-Store 远端组会保留。", "移除关联", {
      tone: "danger", facts: [["同步组", groupName(item)], ["已选配置", item.selection_count || 0]],
    }) || !ctx.current()) return;
    await ctx.mutate(control, () => lockSelection(async () => {
      await ctx.api(`/substore-sync/targets/${pathID(item.id)}`, { method: "DELETE" });
      await reload("");
    }));
    if (ctx.current()) updateControls();
  }

  async function lockSelection(run) {
    selectionFields.disabled = true;
    try { return await run(); }
    finally { selectionFields.disabled = !resource; }
  }

  async function saveSelection(control) {
    await ctx.mutate(control, () => lockSelection(async () => {
      if (!target) return;
      const selections = subStoreSelectionPayload(orderedProfiles());
      await ctx.api("/substore-sync/selections", { method: "PUT", body: { target_id: target.id, selections } });
      if (!ctx.current()) return;
      baseline = JSON.stringify(subStoreSelectionPayload(profiles));
      syncDraft();
      ctx.announce("同步选择已保存");
      await reload(target.id);
    }));
  }

  async function runSync(control) {
    const item = target;
    if (!item || dirty) return;
    if (item.sync_mode === "managed" && !await ctx.confirm("完全托管同步会让远端组仅保留当前所选节点，确定同步？", "立即同步")) return;
    if (!ctx.current()) return;
    await ctx.mutate(control, () => lockSelection(async () => {
      const result = await ctx.api("/substore-sync/run", { method: "POST", body: { target_id: item.id } });
      ctx.announce(`已同步 ${result.node_count} 个节点`);
      await reload(item.id);
    }));
  }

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
      await lockSelection(async () => {
        box.close();
        ctx.announce("同步组已保存");
        await reload(saved.id);
      });
    });
    const box = ctx.dialog(target ? "编辑同步组" : "新建同步组", form, {size:"sm"});
  }

  function openRemote() {
    if (dirty) { ctx.announce("请先保存同步选择。", "error"); return; }
    const selectedTarget = target;
    preparedDialog(ctx, '关联远端现有组', ['远端组', '面板名称', '同步格式'], async local => {
      const remote = list(await local.api('/substore-sync/remote-targets')).filter(item => !item.imported || item.subscription_name === selectedTarget?.subscription_name);
      const display = field('面板名称', 'display_name', selectedTarget?.display_name || '', {required:true, maxlength:100});
      const choices = remote.map(item => node('label', {className:'a-check'},
        node('input', {type:'radio', name:'subscription_name', value:item.subscription_name, required:true, checked:item.subscription_name === selectedTarget?.subscription_name,
          onchange:() => { if (!display.querySelector('input').value) display.querySelector('input').value = item.subscription_name; }}),
        node('strong', {}, item.subscription_name), muted(item.node_count + ' 个节点')));
      const form = local.form([
        node('fieldset', {className:'a-substore-groups'}, node('legend', {}, '远端现有组'), choices.length ? choices : muted('暂无可关联的远端组')),
        display, field('同步格式', 'sync_format', selectedTarget?.sync_format || 'url', {options:[['url','URL / 原生格式'],['mihomo','Mihomo YAML']]}),
      ], selectedTarget ? '更换关联组' : '加入同步组', async values => {
        const saved = await ctx.api(selectedTarget ? `/substore-sync/targets/${pathID(selectedTarget.id)}/remote` : "/substore-sync/targets/import", {method:'POST', body:values});
        await lockSelection(async () => { box.close(); await reload(saved.id); });
      });
      if (!choices.length) form.querySelector('[type=submit]').disabled = true;
      const box = local.dialog('关联远端现有组', form);
    }, {size:"sm", submit:selectedTarget ? '更换关联组' : '加入同步组'});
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
      await lockSelection(async () => {
        box.close();
        ctx.announce('连接设置已保存');
        await reload();
      });
    });
    form.querySelector(':scope > .a-actions').prepend(test);
    form.dataset.sensitive = "";
    const box = ctx.dialog("Sub-Store 连接设置", form, {size:"sm"});
  }

  const resourceRead = readRegion(ctx, "订阅同步", async signal => {
    await ctx.preferences?.ready();
    if (!ctx.current() || !canRefresh()) return;
    await reload(resource?.target_id ?? ctx.preferences?.get("substore").target, false, { signal, quiet: true });
  }, () => {}, { view: [scopes, nodes], clear() {
    resource = target = resourceSignature = undefined;
    accessDenied = true;
    profiles = [];
    baseline = "[]";
    selectionFields.disabled = true;
    scopes.updateRows([]);
    visibleProfiles = [];
    paging.setPage(1);
    updateOptions(selectTarget, [firstGroup], "");
    updateOptions(selectAgent, [allNodes], "");
    drawScopes();
    syncDraft();
  } });
  const agentRead = readRegion(ctx, "节点信息", signal => ctx.api("/agents", { signal }), value => {
    agents = list(value);
    if (resource) drawAgentOptions();
  }, { blocking: false, clear() { agents = []; if (resource) drawAgentOptions(); } });
  const orderRead = readRegion(ctx, "节点排序", signal => ctx.api("/preferences/node-order", { signal }), value => {
    order = list(value.ids);
    if (resource) drawAgentOptions();
  }, { blocking: false });
  root.append(resourceRead.element);
  if (canReadAgents) root.append(agentRead.element);
  root.append(orderRead.element);
  function refreshMetadata() {
    return Promise.all([canReadAgents && agentRead.load(), orderRead.load()]);
  }
  void resourceRead.load();
  void refreshMetadata();
  ctx.onRefresh(async () => {
    if (dirty) { ctx.announce("当前同步选择尚未保存。", "error"); return; }
    await Promise.all([resourceRead.load(), refreshMetadata()]);
  });
  poll(ctx, () => !accessDenied && canRefresh() && resourceRead.load({background:true}), 15_000);
  return root;
}

import { readBatch, submitWithReceipt } from './batch-receipts.js';
import { bindPreferenceFields } from './preferences.js';
import { resourceField } from './resource-picker.js';
import { actionMenu, compactFooter } from './action-menu.js';
import { segmentedField } from './preset-picker.js';
import { nodeName, nodeDialogContext } from './node-region.js';
import { summaryStrip } from './summary-strip.js';
import { allEngines as engines } from "../modules/runtime-defaults.js";
import { patch } from "./live-dom.js";
import { readRegion, loadingTable, dialogContext } from "./loading.js";
import { configDeployBlockReason, configDeployConfirmation } from "../modules/core-install-state.js";
import { readOrderedNodes } from "../modules/node-order.js";
import { configDefaults } from "../modules/config-defaults.js";
import { createArchiveDraft, archiveDraftDirty } from "../modules/archive-draft-model.js";
import { bindSourceEditorTools } from "./source-editor.js";
import { readableConfigSource } from '../modules/code-format.js';
import { sourcePreview } from './json-editor.js';
import { filterbar, node, button, actions, stack, grid, section, table, badge, statusBadge, empty, field, code, muted, pathID, list } from "./ui.js";
import { savedAt } from './appearance.js';

const templateColumns = ["模板名称", "内核", "更新时间", "操作"];
import { taskDetail } from "./operations.js";

const initial = engine => configDefaults[engine];


export async function archivePage(ctx) {
  let items = [], templates = [], agentsReady = !ctx.can('agents.read');
  let agentsByID = new Map();
  const search = field('搜索档案', 'search', '', {type:'search', placeholder:'档案名、节点或备注'});
  const nodeFilter = resourceField('所属节点', 'agent', '', {options:[['','全部节点']]});
  const options = nodeFilter.querySelector('select');
  let activeEngine = 'all', engineTouched = false;
  const stats = summaryStrip([['all','全部'], ...engines.map(id => [id,id])], id => { activeEngine = id; engineTouched = true; ctx.preferences?.patch('archive-config', {engine:id === 'all' ? '' : id}); draw(); });
  const agentFor = config => agentsByID.get(config.agent_id) || {id:config.agent_id, name:config.agent_name || config.agent_id, region_code:''};
  function archiveAgents() {
    const choices = new Map(agentsByID);
    for (const item of items) if (item.agent_id && !choices.has(item.agent_id)) choices.set(item.agent_id,agentFor(item));
    return choices;
  }
  function updateNodeOptions() {
    const selected = options.value;
    const choices = archiveAgents(), peers = [...choices.values()];
    options.replaceChildren(options.querySelector('button'), node('option',{value:''},'全部节点'), ...peers.map(agent => node('option',{value:agent.id,'data-status':agent.status},nodeName(ctx,agent,peers))));
    if (selected && !choices.has(selected)) {
      if (configsReady && agentsReady) ctx.preferences?.patch('archive-config', {agent:''});
      else options.append(node('option',{value:selected},'正在核对节点…'));
    }
    options.value = selected;
    if (options.selectedIndex < 0) options.value = '';
  }
  const drafts = ctx.state.data.analyticsArchiveDrafts ||= new Map();
  const results = node("div", {className:'a-archive-table'}, loadingTable(["所属节点", "配置档案名称", "内核", "保存时间", "操作"], "配置档案"));
  const templateResults = node("div", {className:'a-template-inventory'}, loadingTable(templateColumns, "配置模板", {inlineActions:true}));
  function draw() {
    if (!configsReady) return;
    const q = search.querySelector('input').value.trim().toLowerCase();
    const scope = items.filter(config => (!options.value || config.agent_id === options.value) &&
      [config.name,config.description,agentFor(config).name].some(value => value?.toLowerCase().includes(q)));
    stats.update(Object.fromEntries([['all',scope.length], ...engines.map(id => [id,scope.filter(config => config.engine === id).length])]), activeEngine);
    const visible = scope.filter(config => activeEngine === 'all' || config.engine === activeEngine);
    const peers = [...archiveAgents().values()];
    patch(results, node("div", {className:'a-archive-table'}, table(["所属节点", "配置档案名称", "内核", "保存时间", "操作"], visible.map(config => [
      config.agent_id ? nodeName(ctx,agentFor(config),peers) : muted('独立配置'),
      node('span', {title:config.name}, config.name), badge(config.engine),
      savedAt(config.updated_at),
      actions(button("查看与编辑", () => edit(config)),
        button("历史", () => history(config)),
        ctx.can("tasks.execute") && button("校验与部署", () => deliver(config), { disabled: !agentsReady }),
        ctx.can("configs.delete") && button("删除", async event => {
          const control = event.currentTarget;
          if (!await ctx.confirm(`删除“${config.name}”及其配置档案？相关任务记录会保留。此操作无法恢复。`, "删除配置", {tone:"danger", facts:[["配置",config.name], ...(config.agent_id?[["节点",nodeName(ctx,agentFor(config))]]:[])]}) || !ctx.current()) return;
          await ctx.mutate(control, async () => {
            await ctx.api(`/configs/${pathID(config.id)}`, { method: "DELETE" });
            items.splice(items.indexOf(config), 1);
            draw();
            ctx.announce("配置已删除");
          });
        }, { tone: "danger" })),
    ]), { label: "配置档案", rowKey: (_, index) => visible[index].id, paginate:12 })));
  }
  function edit(config = null) {
    let baseline = config || { name: "", description: "", engine: "mihomo", content: initial("mihomo"), version: 0 };
    baseline = { ...baseline, content: readableConfigSource(baseline.content, baseline.engine) };
    const draftKey = config?.id || "new";
    let draft = drafts.get(draftKey);
    if (!draft || !archiveDraftDirty(draft)) draft = createArchiveDraft(baseline);
    drafts.set(draftKey, draft);
    if (draft.savedBaseline) baseline = draft.savedBaseline;
    else draft.savedBaseline = { ...baseline };
    const fields = [
      grid(field("名称", "name", draft.name, { required: true, maxlength: 100, readonly: !ctx.can("configs.write") }),
        field("内核", "engine", draft.engine, { options: engines, disabled: Boolean(config) || !ctx.can("configs.write") })),
      field("说明", "description", draft.description, { maxlength: 300, readonly: !ctx.can("configs.write") }),
      node("div", { className: "a-editor" }, field("配置正文", "content", draft.sources.get(draft.engine).content, {
        multiline: 18, required: true, spellcheck: false, readonly: !ctx.can("configs.write"),
      })),
    ];
    const savedStatus = muted("");
    const form = ctx.form([...fields, savedStatus], "保存配置", async (values, element) => {
      const payload = {
        ...values, engine: config ? baseline.engine : values.engine, version: baseline.version,
      };
      const saved = await ctx.api(config ? `/configs/${pathID(config.id)}` : "/configs", {
        method: config ? "PUT" : "POST", body: payload,
      });
      if (!ctx.current()) return;
      // Queued input events can still arrive while the form is disabled.
      capture();
      saved.content = readableConfigSource(saved.content, saved.engine);
      if (form.elements.content.value === values.content) form.elements.content.value = saved.content;
      capture();
      if (config) Object.assign(config, saved);
      else { config = saved; items.unshift(saved); }
      baseline = { ...saved };
      drafts.delete(draftKey);
      draft.originalName = saved.name; draft.originalDescription = saved.description || "";
      draft.sources.get(activeEngine).original = saved.content;
      // A saved archive has one immutable engine; inactive new-file drafts
      // must not keep that archive dirty or hide a later restored revision.
      draft.sources = new Map([[activeEngine, draft.sources.get(activeEngine)]]);
      draft.savedBaseline = baseline;
      drafts.set(saved.id, draft);
      element.elements.engine.disabled = true;
      syncDraft();
      draw();
      updateSource();
      ctx.announce("配置已保存", "ok");
    });
    if (!ctx.can("configs.write")) form.querySelector('button[type="submit"]').remove();
    const engineInput = form.elements.engine;
    let activeEngine = draft.engine;
    function capture() {
      draft.name = form.elements.name.value;
      draft.description = form.elements.description.value;
      draft.engine = engineInput.value;
      draft.sources.get(activeEngine).content = form.elements.content.value;
    }
    function syncDraft() {
      capture();
      const changed = archiveDraftDirty(draft);
      ctx.setDirty(changed);
      savedStatus.textContent = changed ? `有未保存修改${baseline.updated_at ? ` · 上次保存 ${savedAt(baseline.updated_at)}` : ""}` :
        baseline.updated_at ? `已保存 · ${savedAt(baseline.updated_at)}` : "";
    }
    engineInput.addEventListener("change", () => {
      draft.sources.get(activeEngine).content = form.elements.content.value;
      activeEngine = engineInput.value; draft.engine = activeEngine;
      if (!draft.sources.has(activeEngine)) draft.sources.set(activeEngine, { content: initial(activeEngine), original: initial(activeEngine) });
      form.elements.content.value = draft.sources.get(activeEngine).content;
      syncDraft();
    });
    form.addEventListener("input", syncDraft);
    const updateSource = bindSourceEditorTools(ctx, form, () => activeEngine, () => draft.sources.get(activeEngine).original,
      syncDraft, ctx.can("configs.write"));
    syncDraft();
    const footerTools = actions();
    footerTools.classList.add('a-dialog-footer-tools');
    if (!config && ctx.can('configs.write')) {
      const file = node('input',{type:'file',accept:'.json,.yaml,.yml,text/plain',hidden:true,'aria-label':'导入配置文件'});
      const importFile = button('导入文件',()=>file.click());
      file.addEventListener('change', async () => {
        const selected = file.files?.[0];
        if (!selected) return;
        try {
          if (selected.size > 2*1024*1024) throw new Error('配置文件超过 2 MiB');
          const before = form.elements.content.value, engine = engineInput.value;
          const text = await selected.text();
          if (!box.open || !ctx.current() || engineInput.value !== engine || form.elements.content.value !== before) return;
          form.elements.content.value = text;
          if (!form.elements.name.value) form.elements.name.value = selected.name.slice(0,100);
          form.elements.content.dispatchEvent(new Event('input',{bubbles:true}));
        } catch (error) { if (box.open) ctx.announce(error.message,'error'); }
        finally { file.value = ''; }
      });
      footerTools.append(importFile);
      form.querySelector('fieldset').append(file);
    }
    if (ctx.can("tasks.execute")) footerTools.append(button("校验与部署已保存配置", () => {
      if (!config) { ctx.announce("请先保存配置。", "error"); return; }
      const changed = ["name", "description", "content"].some(key => String(form.elements[key].value || "") !== String(baseline[key] || ""));
      if (changed) { ctx.announce("存在未保存修改，请先保存后再校验或部署。", "error"); return; }
      deliver(config);
    }));
    const keepDraft = button("保留草稿并关闭", () => { capture(); ctx.setDirty(false); box.close(); });
    const bindFooter = compactFooter(form, footerTools, [keepDraft]);
    const local = config?.agent_id ? nodeDialogContext(ctx,agentFor(config)) : ctx;
    const box = local.dialog(config?.name || "新建配置", form, {
      wide: true, fixedFooter: true, surface:"a-archive-editor",
    });
    bindFooter(box);
    box.onRequestClose = requestClose;
    async function requestClose() {
      capture();
      const changed = archiveDraftDirty(draft);
      if (form.getAttribute("aria-busy") === "true") return;
      if (changed && !await ctx.confirm("配置尚未保存，确定放弃更改？", "放弃更改")) return;
      drafts.delete(config?.id || draftKey);
      ctx.setDirty(false);
      box.close();
    }
  }
  function history(config) {
    const recordsView = loadingTable(['保存时间', '名称', '状态', '操作'], '配置保存历史');
    const preview = node('div', {}, muted('选择一份记录预览'));
    const content = stack(recordsView, preview);
    const owner = config.agent_id ? nodeDialogContext(ctx,agentFor(config)) : ctx;
    const box = owner.dialog(`${config.name} · 保存历史`, content, {
      wide:true, surface:'a-revision-history',
    });
    const local = dialogContext(ctx, box);
    let previewRead;
    const recordsRead = readRegion(local, '配置历史', signal => local.api(`/configs/${pathID(config.id)}/revisions?limit=100&view=summary`, { signal }), records => {
      recordsView.updateRows(list(records).map(record => [
        savedAt(record.updated_at), record.name, record.version === config.version ? statusBadge('当前', 'ok') : muted('历史档案'),
        button('预览', () => {
          previewRead?.stop(); preview.replaceChildren(node('h3', {}, '配置预览'), code('正在读取配置正文…'));
          previewRead = readRegion(local, '配置预览', signal => local.api(`/configs/${pathID(config.id)}/revisions/${record.version}`, { signal }), selected => {
            const restore = ctx.can('configs.restore') && record.version !== config.version && button('恢复此档案', async event => {
              const control = event.currentTarget;
              if (!await ctx.confirm(`恢复 ${savedAt(selected.updated_at)} 的配置？本次恢复会按当前时间新增记录，原档案保留。`, '恢复配置') || !local.current()) return;
              await ctx.mutate(control, async () => {
                const saved = await local.api(`/configs/${pathID(config.id)}/revisions/${selected.version}/restore`, { method: 'POST', body: { expected_version: config.version } });
                if (!local.current()) return;
                Object.assign(config, saved); ctx.announce('配置已恢复'); box.close(); draw();
              });
            }, { tone: 'primary' });
            preview.replaceChildren(stack(node('h3', {}, `${selected.name} · ${savedAt(selected.updated_at)}`), sourcePreview(selected.content, selected.engine || config.engine), restore && actions(restore)));
          }, { clear: () => preview.replaceChildren() });
          preview.prepend(previewRead.element); void previewRead.load();
        }),
      ]));
    }, { view: recordsView, clear: () => { recordsView.updateRows([]); preview.replaceChildren(); } });
    content.prepend(recordsRead.element); void recordsRead.load();
  }
  function deliver(config) {
    const eligible = [...agentsByID.values()].filter(agent =>
      (agent.supported_capabilities || agent.capabilities || []).includes(config.engine) &&
      (!config.agent_id || config.agent_id === agent.id));
    const targetLabel = agent => node('span',{},nodeName(ctx, agent), agent.shared_allocation ? ' · 当前账号共享实例' : ' · 当前账号主实例');
    const form = ctx.form([
      muted(`${config.name} · ${config.engine} · 保存于 ${savedAt(config.updated_at)}`),
      muted(`配置归属：${ctx.session?.username || "当前账号"}`),
      resourceField("目标节点与实例", "agent_id", config.agent_id || "", { required: true, options: [["", "选择节点与实例"], ...eligible.map(agent => [agent.id, targetLabel(agent)])] }),
      field("执行方式", "action", "validate", { options: [["validate", "仅校验"], ["deploy", "部署并重启"]] }),
    ], "提交任务", async values => {
      const target = eligible.find(agent => agent.id === values.agent_id);
      if (!target) throw new Error("请选择当前账号可用的目标节点与实例。");
      const refreshed = list(await readOrderedNodes(ctx.api)).find(agent=>agent.id===target.id);
      if (!ctx.current()) return;
      if (!refreshed || (refreshed.shared_allocation?.id || "") !== (target.shared_allocation?.id || ""))
        throw new Error("目标实例已变化，请重新选择节点，当前选择已保留。");
      const reason = configDeployBlockReason(refreshed, config.engine, ctx.can);
      if (reason) throw new Error(reason);
      if (values.action === "deploy" || !refreshed.runtime?.[config.engine]?.installed) {
        const confirmation=configDeployConfirmation(refreshed,config.engine,values.action);
        if (!await ctx.confirm(confirmation.message,confirmation.title,{subject:nodeName(ctx,refreshed), subjectName:refreshed.name,facts:[["配置",config.name],["内核",config.engine]]}) || !ctx.current()) return;
      }
      const instance = refreshed.shared_allocation?.id || '';
      const body = {
        ...values, expected_config_version: config.version, expected_instance_id: instance,
        ...(!refreshed.runtime?.[config.engine]?.installed ? {install_if_missing:true} : {}),
      };
      const task = await submitWithReceipt(ctx, `config.${config.id}.${target.id}.${instance}.${values.action}`,
        async (batchID, signal) => {
          const result = await ctx.api(`/configs/${pathID(config.id)}/tasks`, {
            method:'POST', signal, body:{...body, batch_id:batchID},
          });
          if (result?.agent_id === target.id && result.config_id === config.id && result.config_version === config.version &&
              (result.shared_traffic_id || '') === instance && result.engine === config.engine && result.action === values.action) return result;
        },
        async id => {
          if (!ctx.can('tasks.read')) return;
          const [item] = await readBatch(ctx, id, target.id);
          if (item?.task_id && item.config_id === config.id && item.config_version === config.version &&
              item.instance_id === instance && item.engine === config.engine && item.action === values.action) {
            return {id:item.task_id, unavailable:item.status === 'unknown'};
          }
        });
      if (!ctx.current() || !box.open) return;
      box.close();
      ctx.announce("任务已提交");
      if (ctx.can("tasks.read") && !task.unavailable) await taskDetail(ctx, task.id);
    });
    const intent = form.elements.action;
    intent.closest('.a-field').hidden = true;
    const footer = form.querySelector(':scope > .a-actions');
    const deploy = footer.querySelector('button[type=submit]');
    deploy.textContent = '部署并重启';
    deploy.addEventListener('click', () => { intent.value = 'deploy'; });
    footer.prepend(button('仅远程校验', () => {
      if (form.getAttribute('aria-busy') === 'true') return;
      intent.value = 'validate'; form.requestSubmit();
    }));
    const owner = config.agent_id ? nodeDialogContext(ctx,agentFor(config)) : ctx;
    const box = owner.dialog(`${config.name} · 校验与部署`, eligible.length ? form : empty("没有当前账号可用且支持此内核的节点"), {
      surface:"a-archive-deploy-dialog",
    });
  }
  function drawTemplates() {
    patch(templateResults, node("div", {className:'a-template-inventory'}, table(templateColumns, templates.map(template => [
      node('strong', {className:'a-ellipsis', title:template.name}, template.name), badge(template.engine), savedAt(template.updated_at),
      actions(button("预览", () => ctx.dialog(template.name, sourcePreview(template.content,template.engine), { wide: true })),
        ctx.can("templates.write") && ctx.can("agent-config.write") && button("应用到节点", () => {
          const eligible = [...agentsByID.values()].filter(agent => agent.status === "online" && agent.runtime?.[template.engine]?.installed &&
            (agent.capabilities || []).includes(template.engine));
          const form = ctx.form([
            resourceField("目标节点", "agent_id", "", { required: true, options: [["", "选择节点"], ...eligible.map(agent => [agent.id, nodeName(ctx,agent)])] }),
          ], "应用模板", async values => {
            await ctx.api(`/templates/${pathID(template.id)}/apply`, { method: "POST", body: values });
            box.close();
            ctx.announce("模板已应用到节点配置");
          });
          const box = ctx.dialog("应用模板", eligible.length ? form : empty("没有可用节点"));
        }, { disabled: !agentsReady }),
        ctx.can("templates.delete") && actionMenu(`${template.name} 的模板操作`, [button("删除", async event => {
          const control = event.currentTarget;
          if (!await ctx.confirm(`删除模板“${template.name}”？`, "删除模板", {tone:"danger",facts:[["模板",template.name],["内核",template.engine]]}) || !ctx.current()) return;
          await ctx.mutate(control, async () => {
            await ctx.api(`/templates/${pathID(template.id)}`, { method: "DELETE" });
            templates.splice(templates.indexOf(template), 1);
            drawTemplates();
          });
        }, { tone: "danger" })])),
    ]), { label: "配置模板", inlineActions: true, rowKey: (_, index) => templates[index].id })));
  }
  const addTemplate = ctx.can("templates.write") && button("新建模板", () => {
    const draft = ctx.state.data.analyticsTemplateDraft ||= createArchiveDraft();
    let activeEngine = draft.engine;
    const engineField = field("内核", "engine", activeEngine, { options: engines });
    segmentedField(engineField, "模板内核");
    const contentField = field("模板正文", "content", draft.sources.get(activeEngine).content, {
      multiline: 12, required: true, spellcheck: false,
    });
    const form = ctx.form([
      node("div", {className:"a-template-fields"},
        field("模板名称", "name", draft.name, { required: true, maxlength: 100 }), engineField),
      node("div", {className:"a-editor"}, contentField),
      muted("支持 {{node_name}}、{{node_id}}、{{lan_ip}}、{{random_port}}"),
    ], "保存模板", async values => {
      const saved = await ctx.api("/templates", { method: "POST", body: values });
      templates.unshift(saved);
      ctx.state.data.analyticsTemplateDraft = createArchiveDraft();
      ctx.setDirty(false);
      box.close();
      drawTemplates();
      ctx.announce("模板已保存");
    });
    const capture = () => {
      draft.name = form.elements.name.value;
      draft.sources.get(activeEngine).content = form.elements.content.value;
    };
    form.elements.engine.addEventListener("change", () => {
      capture(); activeEngine = draft.engine = form.elements.engine.value;
      if (!draft.sources.has(activeEngine)) draft.sources.set(activeEngine, { content: initial(activeEngine), original: initial(activeEngine) });
      form.elements.content.value = draft.sources.get(activeEngine).content;
      ctx.setDirty(archiveDraftDirty(draft));
    });
    form.addEventListener("input", () => { capture(); ctx.setDirty(archiveDraftDirty(draft)); });
    bindSourceEditorTools(ctx, form, () => activeEngine, () => draft.sources.get(activeEngine).original,
      () => { capture(); ctx.setDirty(archiveDraftDirty(draft)); }, true, contentField.querySelector("label"));
    form.querySelector(":scope > .a-actions").prepend(button("保留草稿并关闭", () => { capture(); ctx.setDirty(false); box.close(); }));
    const box = ctx.dialog("新建模板", form, { wide: true, surface: "a-template-dialog" });
    box.onRequestClose = async () => {
      capture();
      if (form.getAttribute("aria-busy") === "true") return;
      if (archiveDraftDirty(draft) && !await ctx.confirm("模板尚未保存，确定放弃更改？", "放弃更改")) return;
      ctx.state.data.analyticsTemplateDraft = createArchiveDraft();
      ctx.setDirty(false); box.close();
    };
  });
  const templatesOnly = location.hash.split('?')[0] === '#templates' && ctx.can('templates.read');
  ctx.pageActions(...(!templatesOnly && ctx.can("configs.write") ? [button("新建配置", () => edit(), { tone: "primary" })] : []));
  let configsReady = false, templatesReady = false;
  const configRead = readRegion(ctx, '配置档案', signal => ctx.api('/configs', { signal }), value => { items = list(value); configsReady = true; updateNodeOptions(); draw(); }, { view: results, clear: () => { configsReady = false; items = []; updateNodeOptions(); stats.update({}); results.firstElementChild.updateRows([]); results.firstElementChild.setReadError(); } });
  const templateRead = readRegion(ctx, '配置模板', signal => ctx.api('/templates', { signal }), value => { templates = list(value); templatesReady = true; drawTemplates(); }, { view: templateResults, clear: () => { templates = []; drawTemplates(); } });
  const agentRead = readRegion(ctx, '节点选项', () => readOrderedNodes(ctx.api), value => {
    agentsByID = new Map(list(value).map(agent => [agent.id,agent])); agentsReady = true;
    updateNodeOptions(); if (configsReady) draw(); if (templatesReady) drawTemplates();
  }, { clear: () => { agentsByID.clear(); agentsReady = false; updateNodeOptions(); if (configsReady) draw(); if (templatesReady) drawTemplates(); } });
  if (!templatesOnly) {
    const filters = bindPreferenceFields(ctx, 'archive-config', [search,nodeFilter], {restore:() => { updateNodeOptions(); if (configsReady) draw(); }});
    void filters.ready.then(() => {
      if (!ctx.current() || engineTouched) return;
      const remembered = ctx.preferences?.get('archive-config').engine;
      if (engines.includes(remembered)) { activeEngine = remembered; if (configsReady) draw(); }
    });
    void configRead.load();
  }
  if (ctx.can('templates.read')) void templateRead.load();
  if (ctx.can('agents.read')) void agentRead.load();
  ctx.onRefresh(() => Promise.all([!templatesOnly && configRead.load(), ctx.can('templates.read') && templateRead.load(), ctx.can('agents.read') && agentRead.load()]));
  search.querySelector('input').addEventListener('input',draw); options.addEventListener('change',draw);
  const templateTitle = templatesOnly ? '配置模板' : node('a',{href:'#templates'},'配置模板');
  const templateSection = ctx.can('templates.read') && section(templateTitle, stack(templateRead.element, templateResults), addTemplate);
  if (templateSection) templateSection.classList.add('a-template-section');
  if (templatesOnly) return stack(ctx.can('agents.read') && agentRead.element, templateSection);
  const filters = actions(search,nodeFilter); filters.classList.add('a-archive-filters');
  return stack(filterbar(filters, null, {summary:stats.element}), configRead.element, ctx.can('agents.read') && agentRead.element, section(null, results), templateSection);
}

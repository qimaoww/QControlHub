import { resourceField, selectMenuOpen } from './resource-picker.js';
import { segmentedField } from './preset-picker.js';
import { allEngines as engineIDs } from "../modules/runtime-defaults.js";
import { submitConfigImport } from "../modules/config-import.js";
import { skeletonBlock, loadingTable, readRegion, dialogContext, preparedDialog } from "./loading.js";
import { prepareConfigDeployment, configDeployBlockReason } from "../modules/core-install-state.js";
import { recoverConfigInstance } from "./config-status-recovery.js";
import { orderNodesBySavedOrder, savedNodeOrder } from "../modules/node-order.js";
import { requestConfigSnapshot } from "../modules/config-snapshot.js";
import { createConfigMutations } from "../modules/config-mutations.js";
import { liveConfigReadAction, submitLiveConfigChange } from "../modules/live-config-state.js";
import { readPresetRoute } from "../modules/preset-route.js";
import { diagnosticError } from "../modules/errors.js";
import { configStudio } from "./config-studio.js";
import { nodeName, nodeDialogContext } from "./node-region.js";
import { formatConfigContent } from "../modules/code-format.js";
import { bindJSONEditor, sourcePreview } from './json-editor.js';
import { formatSharedPorts } from "../modules/user-model.js";
import { node, button, actions, stack, section, table, badge, statusBadge, field, pathID, list, muted, notice, formData, empty, code, link } from "./ui.js";
import { patch } from './live-dom.js';
import { compactDate, savedAt } from './appearance.js';
import { date, status, taskDetail } from "./operations.js";

const terminal = new Set(["succeeded", "failed", "canceled"]);
const defaultSource = engine => engine === "mihomo" ? "listeners: []\nrules:\n  - MATCH,DIRECT\n" : "{}\n";

async function waitTask(ctx, id) {
  for (let attempt = 0; attempt < 180; attempt++) {
    const task = await ctx.api(`/tasks/${pathID(id)}?view=status`);
    if (terminal.has(task.status)) return task;
    await new Promise((resolve, reject) => {
      const abort = () => { clearTimeout(timer); reject(new DOMException("已取消", "AbortError")); };
      const timer = setTimeout(() => { ctx.signal.removeEventListener("abort", abort); resolve(); }, attempt < 5 ? 250 : 600);
      if (ctx.signal.aborted) abort();
      else ctx.signal.addEventListener("abort", abort, { once: true });
    });
  }
  throw new Error("等待节点结果超时。请到任务页核对任务状态。");
}

export async function liveConfigPage(ctx) {
  const request = ctx.api, recordFailure = ctx.recordFailure;
  let recoverPortConflict;
  const mutations = createConfigMutations({state:ctx.state, api:(path, options={})=>request(path, {
    ...options, body:options.body === undefined ? undefined : JSON.parse(options.body),
  })}, {onTask:()=>{}, waitForTerminal:id=>waitTask(ctx,id), recoverPortConflict:error=>recoverPortConflict?.(error)});
  ctx = {...ctx, api:(path, options={})=>mutations.request(path, {
    ...options, body:options.body === undefined ? undefined : JSON.stringify(options.body),
  })};
  const pageContext=ctx;
  function agentOption(agent) {
    const label = nodeName(pageContext,agent);
    if (agent.status) label.dataset.status = agent.status;
    return [agent.id,label];
  }
  const selection = readPresetRoute(location.hash) || {};
  const params = new URLSearchParams(location.hash.split("?")[1]);
  const requested = selection.agentId || location.hash.match(/^#preset-node-(.+)$/)?.[1] || "";
  const selectedEngine = selection.engine || "";
  const targetField = resourceField('节点', 'agent', '', { options: [['', '正在读取节点…']], disabled: true });
  const engineField = field('内核', 'engine', '', { options: [['', '正在读取内核…']], disabled: true, 'aria-label': '内核' });
  const modeField = field('配置来源', 'source', '', { options: [['', '正在读取配置来源…']], disabled: true, 'aria-label': '配置来源' });
  const sourceField = field('系统服务', 'source_id', '', { options: [['', '请选择服务']], disabled: true, 'aria-label': '系统服务' });
  for (const item of [targetField, engineField, modeField, sourceField]) item.querySelector('label').remove();
  const targetInput = targetField.querySelector('select');
  const targetTrigger = targetField.querySelector('.a-resource-trigger');
  targetTrigger.removeAttribute('aria-labelledby');
  targetTrigger.setAttribute('aria-label', '节点');
  targetInput.setAttribute('aria-describedby', targetField.querySelector('.a-resource-current').id);
  const nodeState = status('unknown');
  const serviceState = statusBadge('内核状态未知');
  const targetGroup = actions(targetField, nodeState);
  targetGroup.classList.add('a-live-node');
  const engineGroup = actions(engineField, serviceState);
  engineGroup.classList.add('a-live-engine');
  let selectedAgentID = '', selectedEngineID = '', selectedMode = '', selectedSourceID = '';
  const select = node('form', { className: 'a-target-form', onsubmit(event) {
    event.preventDefault();
    const values = formData(event.currentTarget);
    if (values.agent !== selectedAgentID) { delete values.engine; delete values.source; delete values.source_id; }
    else if (values.engine !== selectedEngineID) { delete values.source; delete values.source_id; }
    else if (values.source !== 'import') delete values.source_id;
    location.hash = `#live-config?${new URLSearchParams(values)}`;
    targetInput.value = selectedAgentID;
    engineField.querySelector('select').value = selectedEngineID;
    modeField.querySelector('select').value = selectedMode;
    sourceField.querySelector('select').value = selectedSourceID;
  } }, targetGroup, engineGroup, modeField);
  select.addEventListener('change', () => select.requestSubmit());
  const sharedScope = actions();
  const inboundColumns = ['端口', '入站标签', '监听', '协议', '状态', '操作'];
  const outboundColumns = ['名称', '类型', '绑定入站', '目标状态', '操作'];
  const canEdit = ctx.can('agent-config.write');
  const actionWidth = canEdit && ctx.can('tasks.execute') ? '300px' : '165px';
  const pendingInbounds = section('入站配置', loadingTable(inboundColumns, '入站配置', {
    portList:true, inlineActions:true, columnWidths:['7%','17%','13%','auto','17%',actionWidth],
  }));
  pendingInbounds.classList.add('a-inbound-inventory');
  const pendingOutbounds = section('出站配置', loadingTable(outboundColumns, '出站配置', {
    inlineActions:true, columnWidths:['16%','12%','auto','17%',actionWidth],
  }));
  pendingOutbounds.classList.add('a-outbound-inventory');
  const studioHost = stack(pendingInbounds, pendingOutbounds);
  const sourceBody = node('div', { className:'a-card-body' },
    node('div', {className:'a-live-source-preview', 'data-read-placeholder':''}, node('div', {className:'a-code'}, skeletonBlock(12))));
  let renderSource;
  const historySlot=actions(), savedSlot=node('div',{className:'a-live-saved'});
  const sourceActions=actions();
  const sourceSection=section('配置源码',sourceBody,sourceActions);
  let paneTouched = false;
  function choosePane(view) {
    paneTouched = true;
    ctx.preferences?.patch('live-config', {view});
    showPane(view);
  }
  const objectTab=button('可视化',()=>choosePane('objects')), sourceTab=button('源码',()=>choosePane('source'));
  const tabs=node('div',{className:'a-view-control a-live-view', role:'group', 'aria-label':'配置视图'},objectTab,sourceTab);
  const mobileView=node('div',{className:'a-live-mobile-view'});
  const scopeBar=node('div',{className:'a-live-target'},select,sharedScope);
  const page=stack(scopeBar,mobileView,studioHost,sourceSection);
  page.classList.add('a-live-page');
  ctx.pageActions(savedSlot, historySlot);
  const compact = window.matchMedia('(max-width: 768px)');
  function placeTabs() {
    const focused = tabs.contains(document.activeElement) && document.activeElement;
    if (compact.matches) {
      ctx.pageHeadingExtras();
      mobileView.append(tabs, serviceState);
    } else {
      ctx.pageHeadingExtras(tabs);
      engineGroup.append(serviceState);
    }
    focused?.focus?.({preventScroll:true});
  }
  placeTabs();
  compact.addEventListener('change', placeTabs, {signal:ctx.signal});
  function showPane(view) {
    studioHost.hidden = view !== 'objects';
    sourceSection.hidden = view !== 'source';
    if (!sourceSection.hidden) renderSource?.();
    objectTab.setAttribute('aria-pressed',String(view==='objects'));sourceTab.setAttribute('aria-pressed',String(view==='source'));
  }
  showPane(params.get('view')==='source' || params.get('source')==='import' || params.get('source')==='managed'?'source':'objects');
  ctx.mount?.(page);
  const setOptions = (root, options, value, disabled = false) => {
    const input = root.querySelector('select'); input.replaceChildren(input.querySelector('button'), ...options.map(([id, label]) => node('option', { value: id }, label))); input.value = value; input.disabled = disabled;
  };
  const engineChoices = segmentedField(engineField,'内核');
  const initialRead = readRegion(ctx, '节点配置', initialize, () => ctx.restoreTargetFocus?.(), {view:[studioHost, sourceBody]});
  let agents = [];
  const orderRead = readRegion(ctx, '节点排序', signal => ctx.api('/preferences/node-order', { signal }), value => {
    agents = orderNodesBySavedOrder(agents, value.ids);
    if (!selectMenuOpen(targetInput)) {
      setOptions(targetField, agents.filter(agent => agent.capabilities?.length).map(agentOption), selectedAgentID);
    }
  }, {blocking:false});
  page.prepend(initialRead.element, orderRead.element);
  // The shell confirms unsaved edits and disposes the old route before rebuilding it.
  void initialRead.load();
  return page;
  async function initialize() {
  const preferenceRead = ctx.preferences?.ready();
  agents = ctx.can('agents.read') ? orderNodesBySavedOrder(list(await ctx.api('/agents')), savedNodeOrder()) : [];
  await preferenceRead;
  if (!ctx.current()) return page;
  const choices = ctx.preferences?.get('live-config') || {};
  if (!paneTouched && !params.has('source') && !params.has('view') && choices.view) showPane(choices.view);
  const remembered = choices.agent || '';
  const preferred = requested || remembered;
  let workspace;
  let workspaceEngine = selectedEngine || (preferred === remembered ? choices.engine : "");
  if (!ctx.can('agents.read') && preferred) {
    for (const candidate of engineIDs.includes(selectedEngine) ? [selectedEngine] : [...new Set([workspaceEngine,...engineIDs].filter(Boolean))]) {
      try {
        workspace = await ctx.api(`/agents/${pathID(preferred)}/configs/${candidate}/workspace`);
        if (!ctx.current()) return page;
        agents = [workspace.agent].filter(Boolean); workspaceEngine = candidate; break;
      } catch (error) {
        if (error.status !== 404 || (requested && selectedEngine)) throw error;
      }
    }
  }
  if (!ctx.can('agents.read') && !requested && preferred && !workspace) ctx.preferences?.patch('live-config', { agent: '' });
  const available = agents.filter(agent => agent.capabilities?.length);
  if (requested && !available.some(agent => agent.id === requested))
    { studioHost.replaceChildren(notice('此节点不可用，或当前账号无权访问。')); sourceBody.replaceChildren(); return page; }
  const target = available.find(agent => agent.id === preferred) || available.find(agent => agent.status === "online" && agent.capabilities.some(id => agent.runtime?.[id]?.installed)) || available.find(agent => agent.status === "online") || available[0];
  if (!target) { if (remembered && !requested && ctx.can('agents.read')) ctx.preferences?.patch('live-config', { agent: '' }); studioHost.replaceChildren(section('节点配置', empty('没有可配置的节点'))); sourceBody.replaceChildren(); return page; }
  const engines = target.capabilities;
  const engine = (target.id === preferred || selectedEngine) && engines.includes(workspaceEngine) ? workspaceEngine : engines.find(id => target.runtime?.[id]?.installed) || engines[0];
  const base = `/agents/${pathID(target.id)}/configs/${pathID(engine)}`;
  if (ctx.can("tasks.read")) void mutations.recover(target.id, engine, target.shared_allocation?.id || "");
  selectedAgentID = target.id; selectedEngineID = engine;
  setOptions(targetField, available.map(agentOption), target.id);
  void orderRead.load();
  targetInput.title = target.name;
  setOptions(engineField, engines.map(id => [id, id]), engine);engineChoices.rebuild();
  workspace ||= await ctx.api(`${base}/workspace`);
  if (!ctx.current()) return page;
  // Reaching this route means unsaved-change navigation was accepted. A
  // cancelled switch never gets here and cannot update the account choice.
  if ((requested || remembered) && (remembered !== target.id || choices.engine !== engine)) ctx.preferences?.patch('live-config', { agent:target.id, engine });
  const agent = workspace.agent || target;
  ctx=nodeDialogContext(pageContext,agent);
  const record = recordFailure;
  if (record) ctx = {...ctx,recordFailure:(error,operation,stage) => record(Object.assign(error,{agentID:agent.id,engine,resource:`/agents/${agent.id}/configs/${engine}`}),operation,stage)};
  const runtime = agent.runtime?.[engine] || {};
  let saved = workspace.config || null;
  let source = null;
  const editable = ctx.can("agent-config.write");
  const execute = ctx.can("tasks.execute") && agent.status === "online";
  const canReadHost = ctx.can("host.manage", agent) && execute && ctx.can("tasks.read");
  const canReadCurrent = canReadHost || Boolean(agent.shared_allocation?.enabled && execute && ctx.can("tasks.read") && ["managed-config-read-v1","shared-core-instances-v1","shared-core-lifecycle-v1"].every(feature=>agent.features?.includes(feature)));
  let canImport = Boolean(runtime.existing_config_available && canReadHost);
  const hostManaged = Boolean(runtime.installed && (agent.can_manage !== false || agent.shared_allocation?.enabled));
  const mode = params.get("source") === "import" && canReadHost ? "import" : params.get("source") === "managed" && hostManaged && canReadCurrent ? "managed" : "personal";
  const importSource = mode === "import";
  let sources = canReadHost ? runtime.existing_sources || [] : [];
  const selectSource = values => values.find(source => source.id === params.get('source_id')) || (values.length === 1 ? values[0] : null);
  let selectedSource = selectSource(sources);
  selectedSourceID = selectedSource?.id || '';
  if (importSource && sources.length) select.append(sourceField);
  const serviceStates = { active: '运行中', inactive: '已停止', unknown: '未知', failed: '失败' };
  setOptions(sourceField, [['', '请选择服务'], ...sources.map(source => [source.id, `${source.service} · ${serviceStates[source.status] || '未知'}`])], selectedSourceID, !importSource);

  const readAction = liveConfigReadAction({
    sourceMode: mode, managedReadSupported: agent.features?.includes("managed-config-read-v1"),
    existingAvailable: Boolean(runtime.existing_config_available),
  });
  patch(nodeState, status(agent.status));
  sharedScope.replaceChildren();
  if (agent.shared_allocation) {
    sharedScope.append(muted(`本人端口 · ${formatSharedPorts(agent.shared_allocation.ports) || "未分配"}`));
    if (ctx.can("agents.read")) sharedScope.append(link("本人共享实例", `#node-settings?instance=${pathID(agent.id)}`));
  }
  selectedMode = mode;
  setOptions(modeField, [['personal', '面板保存的配置'], ...(hostManaged && canReadCurrent ? [['managed', 'QAgent 托管配置']] : []), ...(canReadHost ? [['import', '导入系统配置']] : [])], mode);
  const liveNotice=node("p",{className:"a-save-state",role:"status"});savedSlot.replaceChildren(liveNotice);liveNotice.textContent=saved ? `已保存 · ${compactDate(saved.updated_at)}` : "尚未保存";
  let errorText = runtime.existing_config_unsupported_reason;
  const importNotice = importSource && notice("");
  if(importSource && errorText)void ctx.recordFailure?.(new Error(errorText),`${agent.name} (${agent.id}) · ${engine} 系统配置导入`,"import_discovery");
  const api = (path, options) => ctx.api(path, { method: options?.method, body: options?.body ? JSON.parse(options.body) : undefined });
  const beforeDeploy = () => {
    if (!ctx.current()) throw Object.assign(new Error("页面目标已变化，请重新打开配置后提交。"), { deployPreflight: true });
  };
  const snapshot = async (preferCached = false) => {
    if (importSource && !canImport) throw new Error(errorText || "当前未发现可导入的系统服务配置。");
    if (!readAction || !canReadCurrent) throw new Error("当前节点或账号无法读取托管配置。");
    if (importSource && sources.length > 1 && !selectedSourceID) throw new Error("请选择要读取的系统服务。");
    const existingSourceID = importSource ? selectedSourceID : "";
    const result = await requestConfigSnapshot({ api, waitForTask: id => waitTask(ctx, id) }, agent, engine, readAction, {
      preferCached, isCurrent: ctx.current, existingSourceID,
    });
    if (!result || !ctx.current()) throw new DOMException("目标已切换", "AbortError");
    if (importSource && (!canImport || existingSourceID !== selectedSourceID)) throw new Error("系统服务来源已变化，请重新读取配置。");
    return { ...result, existingSourceID };
  };
  let canDeploy = !configDeployBlockReason(agent, engine, ctx.can);
  const formatNotice = notice("");
  formatNotice.hidden = true;
  const readableSource = (text, report = true) => {
    if (engine === "mihomo") return text;
    try {
      const formatted = formatConfigContent(text, "JSON");
      if (report) formatNotice.hidden = true;
      return formatted;
    } catch (error) {
      if (report) {
        formatNotice.textContent = error.message;
        formatNotice.hidden = false;
      }
      return text;
    }
  };
  const intent = node("input", {type:"hidden", name:"intent", value:importSource ? "import" : "deploy"});
  const content = field(importSource ? "系统配置快照" : "配置正文", "content", importSource ? "" : readableSource(workspace.source_content ?? saved?.content ?? defaultSource(engine)), {
    multiline: 20, required: true, readonly: importSource || !editable, spellcheck: false,
  });
  const dependencyPreview = node("details", {}, node("summary", {}, "依赖资源"));
  dependencyPreview.hidden = true;
  const sourcePaths = node("div");
  const renderSourcePaths = () => sourcePaths.replaceChildren(...(importSource && selectedSource ? [table(["来源", "路径"], [
    selectedSource.config_path && ["配置文件", selectedSource.config_path],
    selectedSource.config_directory && ["配置目录", selectedSource.config_directory],
  ].filter(Boolean), {paginate: 0, label: "系统服务配置来源"})] : []));
  renderSourcePaths();
  let sourceBlocked = false;
  const recovery = stack();
  const form = ctx.form([
    node("div", { className: "a-grid" },
      field("名称", "name", saved?.name || `${agent.name} ${engine}`, { required: true, maxlength: 100, readonly: !editable }),
      field("说明", "description", saved?.description || "", { maxlength: 300, readonly: !editable }), intent),
    sourcePaths, node("div", { className: "a-editor" }, content), formatNotice, dependencyPreview, recovery,
  ], importSource ? "导入并迁移" : "保存并部署", async (values, element) => {
    if (!editable || sourceBlocked) return;
    if (!importSource && !canDeploy) throw new Error("没有配置部署权限，草稿已保留。");
    values.intent = importSource ? "import" : "deploy";
    if (values.intent === "import") {
      if (!canImport || !source?.content || source.existingSourceID !== selectedSourceID) throw new Error("请先读取可导入的系统服务配置。");
      if (!await ctx.confirm(`导入此配置并迁移${selectedSource ? " " + selectedSource.service : "现有系统服务"}？操作成功后由 QAgent 管理对应内核。`, "导入并迁移")) return;
      if (!canImport || source?.existingSourceID !== selectedSourceID) throw new Error("系统服务来源已变化，请重新读取配置。");
    }
    if (values.intent === "deploy" && !await prepareConfigDeployment(ctx, base, agent, engine)) return;
    if (!ctx.current()) return;
    let pendingTask;
    try {
      await (importSource ? submitConfigImport : submitLiveConfigChange)({
        api, agent, engine, intent: values.intent, source, existingAvailable: importSource, savedConfig: saved,
        form: new Map(Object.entries({ ...values, version: saved?.version || 0 })),
        beforeDeploy,
        async submitTask(body) {
          pendingTask = await ctx.api("/tasks", { method: "POST", body });
          return pendingTask;
        },
        onSavedConfig(config) {
          if (!ctx.current()) return;
          acceptSavedSource(config);
          inbounds.acceptConfig(config);
        },
        onDeployTask() { source = null; },
      }).then(result => { pendingTask ||= result.task; });
    } catch (error) {
      if (error.name === "AbortError") throw error;
      if (error.code === "port_conflict" && error.recoveryEngine && ctx.can("tasks.read")) {
        const feedback = notice('草稿已保留。');
        recovery.replaceChildren(feedback,actions(button('核对实例状态',event=>void ctx.mutate(event.currentTarget,async()=>{
          feedback.textContent='正在核对实例状态…';
          await recoverConfigInstance(ctx,agent,error.recoveryEngine);
          if(ctx.current())feedback.textContent='状态已核对，可修正后继续提交。草稿已保留。';
        }))));
      }
      if (!error.deployPreflight && error.code!=="port_conflict" && (!error.status || error.status===200 || error.status===408 || error.status===409 || error.status>=500)) blockSource(error);
      error.message = diagnosticError(error.message);
      throw error;
    }
    if (!ctx.current()) return;
    if (importSource) {
      ctx.announce("迁移任务已提交，完成前保留当前已保存配置");
      if (pendingTask && ctx.can("tasks.read")) await taskDetail(ctx,pendingTask.id);
      return;
    }
    ctx.setDirty(false);
    try { await inbounds.reload(saved); }
    catch (error) {
      if (error.name !== "AbortError" && ctx.current()) {
        blockSource(error, saved, Boolean(pendingTask));
        ctx.announce("配置已保存，部署状态读取失败，可稍后重试。", "error");
      }
    }
    element.elements.content.defaultValue = element.elements.content.value;
    if (!sourceBlocked) element.closest('dialog.a-source-dialog')?.close();
    if (pendingTask) {
      ctx.announce("配置已保存，任务已提交");
      if (ctx.can("tasks.read")) await taskDetail(ctx, pendingTask.id);
    }
  });
  bindJSONEditor(form.elements.content, engine === 'mihomo' ? 'YAML' : 'JSON', ctx.signal);
  function blockSource(error, committed, hasTask = false) {
    if (!ctx.current()) return;
    sourceBlocked = true;
    recovery.replaceChildren(notice(committed ? `配置已保存${hasTask ? "且任务已提交" : ""}，状态读取失败。` : "保存结果需重新核对，当前草稿已保留。请勿重复提交。"),
      actions(button(error.configSubmissionRejected ? "核对最新配置并保留草稿" : error.recoverConfigSubmission ? "核对保存结果" : "重新读取配置", async event=>{
        const control=event.currentTarget;
        if (!await ctx.confirm(error.configSubmissionRejected ? "核对最新已保存配置并保留当前草稿？再次提交前请核对期间的配置修改。" : "核对并读取已保存配置会替换当前源码草稿，确定继续？", "核对保存结果") || !ctx.current()) return;
        await ctx.mutate(control, async()=>{
          const draft=()=>JSON.stringify([form.elements.name.value,form.elements.description.value,form.elements.content.value]);
          const original=draft();
          const result = await error.recoverConfigSubmission?.();
          if (!ctx.current() || (error.recoverConfigSubmission && !result?.config)) return;
          const fresh=await inbounds.reload(result?.config, () => draft() === original);
          if (!ctx.current() || !fresh) return;
          saved=fresh.config;
          if (!error.configSubmissionRejected) {
            form.elements.name.value=saved.name;
            form.elements.description.value=saved.description||"";
            form.elements.content.value=readableSource(saved.content);
          }
          form.elements.content.defaultValue=readableSource(saved.content);
          liveNotice.textContent=`已保存 · ${compactDate(saved.updated_at)}`;
          sourceBlocked=false;recovery.replaceChildren();ctx.setDirty(false);syncDraft();
          const feedback=form.querySelector(':scope > .a-notice');
          if (feedback) feedback.textContent="";
          form.querySelector('[type=submit]').disabled=!importSource && !canDeploy;
          ctx.announce("保存结果已核对");
        });
      })));
  }
  const sourcePreviewHost=node('div',{className:'a-live-source-preview',id:'live-source-preview'});
  const expandSource=button('展开源码', () => {
    const expanded = sourcePreviewHost.classList.toggle('is-expanded');
    expandSource.setAttribute('aria-expanded', String(expanded));
    expandSource.textContent = expanded ? '收起源码' : '展开源码';
  }, {'aria-controls':sourcePreviewHost.id, 'aria-expanded':'false'});
  let previewedContent=null;
  function showSource() {
    if (sourceSection.hidden) return;
    const value=form.elements.content.value;
    expandSource.hidden = !value;
    if(value===previewedContent)return;
    previewedContent=value;
    sourcePreviewHost.replaceChildren(value?sourcePreview(value,engine):muted(importSource?'尚未读取系统配置':'暂无配置正文'));
  }
  const dirty = () => form.elements.content.value !== form.elements.content.defaultValue || form.elements.name.value !== (saved?.name || `${agent.name} ${engine}`) || form.elements.description.value !== (saved?.description || "");
  const syncDraft = () => {
    const changed = dirty();
    ctx.setDirty(changed);
    if (reset) reset.disabled = !changed;
    showSource();
    if (inbounds.commonFields) inbounds.commonFields.hidden = !saved;
    liveNotice.textContent = changed ? "有未保存的修改" : source ? `已读取 · ${date(source.readAt)}` : saved ? `已保存 · ${compactDate(saved.updated_at)}` : "尚未保存";
  };
  function acceptSavedSource(config, sourceContent = config.content) {
    sourceContent = readableSource(sourceContent);
    saved = config; workspace.config = config; workspace.source_content = sourceContent; source = null;
    form.elements.name.value = config.name;
    form.elements.description.value = config.description || "";
    form.elements.content.value = form.elements.content.defaultValue = sourceContent;
    sourceBlocked = false; recovery.replaceChildren();
    const feedback = form.querySelector(':scope > .a-notice');
    if (feedback) feedback.textContent = "";
    const submit = form.querySelector('[type=submit]');
    if (submit) submit.disabled = !importSource && !canDeploy;
    if (readHistory) readHistory.disabled = false;
    syncDraft();
  }
  recoverPortConflict = async error => {
    if (!execute || !ctx.can("tasks.read") || !ctx.current()) return false;
    const draft = JSON.stringify([form.elements.name.value,form.elements.description.value,form.elements.content.value]);
    liveNotice.textContent = "正在核对实例状态…";
    try { await recoverConfigInstance(ctx,agent,error.recoveryEngine); }
    finally { if (ctx.current()) syncDraft(); }
    if (!ctx.current()) throw new DOMException("目标已切换", "AbortError");
    if (draft !== JSON.stringify([form.elements.name.value,form.elements.description.value,form.elements.content.value]))
      throw new Error("核对期间配置已修改，已保留当前草稿，请再次提交。");
    return true;
  };
  const reset = editable && !importSource && button("重置修改", () => {
    if (form.getAttribute("aria-busy") === "true") return;
    form.elements.name.value = saved?.name || `${agent.name} ${engine}`;
    form.elements.description.value = saved?.description || "";
    form.elements.content.value = form.elements.content.defaultValue;
    syncDraft();
  }, { disabled: true });
  form.addEventListener("input", syncDraft);
  form.querySelector('button[type="submit"]').addEventListener("mutationend", syncDraft);
  const cannotSubmit = () => sourceBlocked || (importSource ? !canImport : !canDeploy);
  form.querySelector('button[type="submit"]').addEventListener("mutationend", ()=>{if(cannotSubmit())form.querySelector('[type=submit]').disabled=true;});
  form.addEventListener("submit", () => { if (reset && form.getAttribute("aria-busy") === "true") reset.disabled = true; });
  const deployNotice = notice(configDeployBlockReason(agent,engine,ctx.can));
  deployNotice.hidden = !deployNotice.textContent || importSource;
  if (!editable) form.querySelector('button[type="submit"]').remove();
  else if (cannotSubmit()) form.querySelector('button[type="submit"]').disabled = true;
  form.querySelector('fieldset').append(deployNotice);
  const read = canReadCurrent && readAction && button(mode === "import" ? "读取系统配置" : "读取托管配置", async event => {
    const control = event.currentTarget;
    if (form.elements.content.value !== form.elements.content.defaultValue &&
        !await ctx.confirm("读取节点配置会替换当前编辑内容，确定继续？", "重新读取")) return;
    if (!ctx.current()) return;
    await ctx.mutate(control, async () => {
      const draft = JSON.stringify([form.elements.name.value, form.elements.description.value, form.elements.content.value]);
      liveNotice.textContent = "等待节点返回配置…";
      try {
        const result = await snapshot();
        if (draft !== JSON.stringify([form.elements.name.value, form.elements.description.value, form.elements.content.value]))
          throw new Error("读取期间配置已修改，已保留当前草稿，请重新读取。");
        if (!importSource) await inbounds.previewSnapshot(result.taskId,()=>draft === JSON.stringify([form.elements.name.value,form.elements.description.value,form.elements.content.value]));
        if (!ctx.current()) return;
        if (draft !== JSON.stringify([form.elements.name.value,form.elements.description.value,form.elements.content.value]))
          throw new Error("读取期间配置已修改，已保留当前草稿，请重新读取。");
        source = result;
        dependencyPreview.hidden = !importSource || !source.dependencies?.length;
        if (!dependencyPreview.hidden) dependencyPreview.replaceChildren(
          node("summary", {}, `依赖资源 · ${source.dependencies.length}`),
          table(["配置字段", "路径映射"], source.dependencies.map(item => [item.field,
            stack(muted("原资源"), node("span", {}, item.source), muted("托管去向"), node("span", {}, item.destination)),
          ])),
        );
        form.elements.content.value = form.elements.content.defaultValue = readableSource(source.content);
        syncDraft();
        liveNotice.textContent = `已读取 · ${date(source.readAt)}`;
      } catch (error) {
        if (error.name === "AbortError" || !ctx.current()) throw new DOMException("目标已切换", "AbortError");
        liveNotice.textContent = saved ? `已保存 · ${compactDate(saved.updated_at)}` : "尚未保存";
        throw new Error(diagnosticError(error.message), { cause: error });
      }
    });
  }, {disabled: importSource && !canImport});
  function syncImportAvailability(fresh) {
    const authorized = fresh.can_manage !== false && ctx.can("host.manage", fresh) && ctx.can("tasks.execute") && ctx.can("tasks.read");
    const latest = fresh.runtime?.[engine] || {};
    const candidates = authorized ? latest.existing_sources || [] : [];
    canImport = authorized && fresh.status === "online" && Boolean(latest.existing_config_available);
    errorText = authorized ? latest.existing_config_unsupported_reason : "";
    const message = canImport ? "" : errorText || "当前未发现可导入的系统服务配置。";
    if (importNotice.textContent !== message) importNotice.textContent = message;
    importNotice.hidden = !message;
    if ((!authorized || !selectMenuOpen(sourceField.querySelector("select"))) && JSON.stringify(candidates) !== JSON.stringify(sources)) {
      sources = candidates;
      selectedSource = selectSource(sources);
      selectedSourceID = selectedSource?.id || "";
      if (sources.length && !sourceField.isConnected) select.append(sourceField);
      else if (!sources.length) sourceField.remove();
      setOptions(sourceField, [["", "请选择服务"], ...sources.map(source => [source.id, `${source.service} · ${serviceStates[source.status] || "未知"}`])], selectedSourceID);
      renderSourcePaths();
    }
    if (read && !read.hasAttribute("aria-busy")) read.disabled = !canImport;
    const submit = form.querySelector('[type=submit]');
    if (submit && form.getAttribute("aria-busy") !== "true") submit.disabled = cannotSubmit();
  }
  if (importSource) read?.addEventListener("mutationend", () => { read.disabled = !canImport; });
  const format = editable && !importSource && engine !== "mihomo" && button("格式化 JSON", () => {
    if (form.getAttribute("aria-busy") === "true") return;
    try {
      const editor = form.elements.content;
      editor.value = formatConfigContent(editor.value, "JSON");
      formatNotice.hidden = true;
      syncDraft();
    } catch(error) { void ctx.recordFailure?.(error,`${agent.name || agent.id} · ${engine} JSON 格式化`,"format_validation");ctx.announce(`JSON 格式无效，请检查配置。\n${error.message}`,"error"); }
  });
  const readHistory = ctx.can("configs.read") && button("保存历史", () => preparedDialog(ctx, "节点配置历史", ["保存时间", "状态", "操作", "配置预览"], async ctx => {
    if (!saved) return;
    const records = list(await ctx.api(`/configs/${pathID(saved.id)}/revisions?limit=100&view=summary`));
    const preview = node("div", {}, muted("选择一份记录预览"));
    let previewRead;
    const historyBox = ctx.dialog("节点配置历史", stack(table(["保存时间", "状态", "操作"], records.map(record => [
      savedAt(record.updated_at), record.version === saved.version ? badge("当前") : "历史档案",
      button("预览", () => {
        previewRead?.stop();
        preview.replaceChildren();
        previewRead = readRegion(dialogContext(ctx, historyBox), "配置预览", signal =>
          ctx.api(`/configs/${pathID(saved.id)}/revisions/${record.version}`, {signal}), revision => {
        if (!ctx.current() || !historyBox.isConnected) return;
        preview.replaceChildren(stack(sourcePreview(revision.content, engine), ctx.can("configs.restore") && record.version !== saved.version && button("恢复此档案", async event => {
          const control = event.currentTarget;
          if (!await ctx.confirm(`恢复 ${savedAt(revision.updated_at)} 的配置？将按当前时间新增记录，原档案保留。`, "恢复配置") || !ctx.current()) return;
          await ctx.mutate(control, async () => {
            const restored = await ctx.api(`/configs/${pathID(saved.id)}/revisions/${revision.version}/restore`, { method: "POST", body: { expected_version: saved.version } });
            if (!ctx.current()) return;
            acceptSavedSource(restored);
            inbounds.acceptConfig(restored);
            try {
              const fresh = await inbounds.reload(restored);
              if (fresh?.config?.id === restored.id && fresh.config.version === restored.version)
                acceptSavedSource(fresh.config, fresh.source_content);
            }
            catch (error) { blockSource(error, restored); throw error; }
            historyBox.close();
            ctx.announce("配置已恢复，节点部署保持原状");
          });
        }, { tone: "primary" })));
        });
        preview.prepend(previewRead.element); void previewRead.load();
      }),
    ]), { label: "节点配置历史" }), preview), { wide: true });
    historyBox.classList.add('a-revision-history');
  }));
  if (readHistory) readHistory.disabled = !saved;
  const inbounds = configStudio(ctx, {
    onAgent(fresh) {
      patch(nodeState, status(fresh.status));
      if (importSource) { syncImportAvailability(fresh); return; }
      canDeploy = !configDeployBlockReason(fresh, engine, ctx.can);
      const reason = configDeployBlockReason(fresh,engine,ctx.can);
      if (deployNotice.textContent !== reason) deployNotice.textContent = reason;
      deployNotice.toggleAttribute('hidden', !reason || importSource);
      const submit = form.querySelector("button[type=submit]");
      if (submit && !sourceBlocked && form.getAttribute("aria-busy") !== "true") submit.toggleAttribute('disabled', !importSource && !canDeploy);
    },
    serviceState, inboundColumns, outboundColumns, readOnly: importSource,
    agent, engine, base, workspace, getDraft: () => JSON.stringify([form.elements.name.value,form.elements.description.value,form.elements.content.value]),
    dirty,
    accept(config, sourceContent) {
      acceptSavedSource(config, sourceContent);
    },
    beforeDeploy,
  });
  if (inbounds.commonFields) inbounds.commonFields.hidden = !saved;
  studioHost.replaceChildren(inbounds);
  if (importSource) {
    scopeBar.after(importNotice);
    syncImportAvailability(agent);
  }
  const editor=stack(actions(read,reset,format),form);
  editor.hidden=true;
  const openEditor=()=>{
    const box=ctx.dialog(importSource?'系统配置快照':editable?'编辑配置源码':'查看配置源码',editor,{wide:true});
    editor.hidden=false;form.querySelector('fieldset').append(liveNotice);
    box.classList.add('a-source-dialog');
    box.onRequestClose=async()=>{
      if(dirty()){
        if(!await ctx.confirm('放弃未保存的源码修改？','放弃修改')||!ctx.current())return;
        if(reset)reset.click();
      }
      box.close();
    };
    box.addEventListener('close', () => {
      // A queued close event must not take the editor back from a reopened dialog.
      if (!ctx.current() || !box.contains(editor)) return;
      editor.hidden = true;
      sourceBody.append(editor);
      savedSlot.replaceChildren(liveNotice);
      showSource();
    }, {once:true});
  };
  renderSource = showSource;
  sourceBody.replaceChildren(sourcePreviewHost, editor);
  showSource();
  sourceActions.replaceChildren(...[inbounds.commonFields, expandSource, button(importSource?'查看快照':editable?'编辑源码':'查看源码',openEditor)].filter(Boolean));
  historySlot.replaceChildren(...(readHistory?[readHistory]:[]));
  return page;
  }
}

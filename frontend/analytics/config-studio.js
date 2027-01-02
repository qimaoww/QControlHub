import { resourceField } from './resource-picker.js';
import { managedCoreBlockReason } from "../modules/managed-core-state.js";
import { outboundFallbackPicker } from './outbound-fallbacks.js';
import { bindJSONEditor } from './json-editor.js';
import { readableConfigSource } from '../modules/code-format.js';
import { formatCoreVersion } from '../modules/core-version.js';
import { preparedDialog, dialogContext, readRegion } from "./loading.js";
import { recoverConfigInstance } from "./config-status-recovery.js";
import { labels, numeric, booleans, multiline } from "./inbound-fields.js";
import { bindAnalyticsCertificateSelector } from "./certificate-selector.js";
import { bindInboundTransport } from "./inbound-tls.js";
import { bindInboundListenField } from "./inbound-listen.js";
import { bindForwardTarget } from './forward-target.js';
import { readServerPlanInput, generatedFieldActions, isXHTTPGroup, isCompatibleMethodCredential } from "../modules/inbound-options-model.js";
import { actionMenu, compactFooter } from './action-menu.js';
import { inboundPresetPicker, segmentedField } from "./preset-picker.js";
import { protocolOptions, outboundPresetFields } from "./inbound-options.js";
import { editInboundAccess } from "./access-control.js";
import { deploymentStatus } from "./config-deployment.js";
import { editInboundSource } from "./inbound-source.js";
import { inboundOutbound } from '../modules/config-outbound-model.js';
import { bindOutboundPresetController } from '../modules/outbound-preset-controller.js';
import { commonConfigFields } from '../modules/config-field-model.js';
import { xrayMutableAPIServices } from '../modules/xray-api.js';
import { configDeployBlockReason, prepareConfigDeployment } from '../modules/core-install-state.js';
import { copyText, node, button, actions, stack, grid, section, table, badge, statusBadge, field, setSelectOptions, code, muted, notice, link, list, pathID } from './ui.js';
import { taskDetail, date } from './operations.js';

const group = (title, content, open = false) => node('details', { className:'a-disclosure', open }, node('summary',{},title), node('div',{className:'a-disclosure-body'},content));

const outboundTitles = { add: '添加出站', modify: '编辑出站', bind: '绑定已有出站', delete: '删除出站' };

const sameInstance = (left, right, engine) => left?.id === right?.id &&
  left?.shared_allocation?.id === right?.shared_allocation?.id &&
  left?.runtime?.[engine]?.instance?.id === right?.runtime?.[engine]?.instance?.id;

// All operations stay bound to one account/agent/engine workspace revision.
export function configStudio(ctx, { agent, engine, base, workspace, getDraft, accept, beforeDeploy, dirty, serviceState, inboundColumns, outboundColumns, readOnly = false, onAgent }) {
  let current = {...workspace, agent:{...workspace.agent}};
  const surface = node('div', {className:'a-stack'});
  const receipt = actions(button('重新读取状态', event => void ctx.mutate(event.currentTarget, reloadSaved)));
  receipt.hidden = true;
  let dismissReceipt;
  const trackedForms = new Map();
  const isChangedSnapshot = () => current.snapshot_task_id && current.config?.content !== current.saved_content;
  const deployment = deploymentStatus(ctx, { base, getConfig: () => current.config, isPreview:isChangedSnapshot, agent, engine, service:serviceState,
    matchesInstance: other => sameInstance(current.agent, other, engine), onWorkspace(fresh) {
    Object.assign(agent, fresh.agent);
    execute = !configDeployBlockReason(agent, engine, ctx.can);
    onAgent?.(agent);
    for (const [form, box] of trackedForms) {
      if (!box.isConnected) { trackedForms.delete(form); continue; }
      const hint = form.querySelector('[data-deploy-block]');
      const reason = configDeployBlockReason(agent, engine, ctx.can);
      if (hint) {
        if (hint.textContent !== reason) hint.textContent = reason;
        hint.toggleAttribute('hidden', !reason);
      }
      syncSubmit(form, box);
    }
  } });
  const workspacePath = () => current.snapshot_task_id ? `${base}/workspace/snapshots/${pathID(current.snapshot_task_id)}` : `${base}/workspace`;
  const sameSelection = (left, right) => sameInstance(left.agent, right.agent, engine) &&
    left.config?.id === right.config?.id && left.config?.version === right.config?.version &&
    left.snapshot_task_id === right.snapshot_task_id;
  function requireSelection(selection) {
    if (!sameSelection(current, selection)) throw new Error('配置已变化，请重新读取后编辑');
  }
  let snapshotRead = 0;
  surface.previewSnapshot = async (id,isCurrent=ctx.current) => {
    const previous = current, sequence = ++snapshotRead;
    const fresh = await ctx.api(`${base}/workspace/snapshots/${pathID(id)}`);
    if (!ctx.current() || !isCurrent() || sequence !== snapshotRead) throw Object.assign(new DOMException('配置目标已变化', 'AbortError'), { intentionalCancellation: true });
    if (!sameSelection(current, previous) || !sameInstance(fresh.agent, previous.agent, engine) || (fresh.config?.id || '') !== (previous.config?.id || '') || (fresh.config?.version || 0) !== (previous.config?.version || 0)) throw new Error('配置已变化，请重新读取后编辑');
    const savedContent = previous.snapshot_task_id ? previous.saved_content : previous.config?.content;
    current = {...fresh,snapshot_task_id:id,saved_content:savedContent}; draw();
  };
  surface.acceptConfig = config => { current = { ...current, config, source_content:config.content, snapshot_task_id:undefined }; deployment.configChanged(); };
  surface.reload = async (expectedConfig, draftIsCurrent) => {
    const selection = current;
    const fresh = await ctx.api(`${base}/workspace`);
    if (!ctx.current() || !sameSelection(current, selection)) return;
    if (draftIsCurrent && !draftIsCurrent()) throw new Error("核对期间源码已修改，已保留当前草稿，请再次核对。");
    if (!fresh.config || !sameInstance(fresh.agent, selection.agent, engine) || (expectedConfig && (fresh.config.id !== expectedConfig.id || fresh.config.version !== expectedConfig.version)))
      throw new Error('配置已变化，请重新读取后核对部署状态。');
    current = fresh; draw();
    return fresh;
  };
  const editable = !readOnly && ctx.can('agent-config.write');
  let execute = !configDeployBlockReason(agent, engine, ctx.can);
  const writable = editable && ctx.can('tasks.execute') && !managedCoreBlockReason(agent, engine);
  surface.classList.toggle('a-live-writable', writable);
  function syncSubmit(form, box) {
    form.querySelector('button[type=submit]')?.toggleAttribute('disabled',
      !execute || box.conflictPending || box.submissionPending || form.dataset.configReady === 'false' ||
      form.hasAttribute('data-forward-pending') || form.dataset.credentialSyncing === 'true' || form.getAttribute('aria-busy') === 'true');
  }
  async function latest(readCtx = ctx, selection) {
    if (dirty() && !await ctx.confirm('打开编辑工具会替换尚未保存的源码修改，确定继续？','打开编辑工具')) return false;
    if (selection) requireSelection(selection);
    const draft = getDraft(), previous = current;
    const fresh = await readCtx.api(workspacePath());
    if (!readCtx.current()) return false;
    if (draft !== getDraft()) throw new Error('源码已修改，请保存后重新打开编辑工具');
    const next = {...fresh,snapshot_task_id:previous.snapshot_task_id,saved_content:previous.saved_content};
    if (!sameSelection(current, previous) || !sameInstance(fresh.agent, previous.agent, engine) || fresh.config?.id !== previous.config?.id ||
        (selection || previous.snapshot_task_id) && !sameSelection(next, previous))
      throw new Error('配置已变化，请重新读取后再打开编辑工具');
    current = next;
    if (fresh.config && !current.snapshot_task_id) accept(fresh.config, fresh.source_content);
    return true;
  }
  function track(form, box, requiresTask = true, isDirty) {
    if (requiresTask && form.querySelector("button[type=submit]")) trackedForms.set(form,box);
    if (requiresTask) {
      const hint = muted(configDeployBlockReason(agent,engine,ctx.can));
      hint.dataset.deployBlock = ''; hint.hidden = !hint.textContent; form.append(hint);
      if (!execute) form.querySelector('button[type=submit]').disabled = true;
    }
    let changed = false;
    const update = () => { changed = isDirty ? isDirty() : true; ctx.setDirty(changed); };
    form.addEventListener('input', update);
    form.addEventListener('change', update);
    box.onRequestClose = async () => {
      if (form.getAttribute('aria-busy') === 'true') return;
      if ((isDirty ? isDirty() : changed) && !await ctx.confirm('尚未保存，确定放弃修改？','放弃更改') || !ctx.current()) return;
      ctx.setDirty(false); box.close();
    };
    return () => { changed = false; ctx.setDirty(false); };
  }
  const intents = () => node('input',{type:'hidden',name:'intent',value:'deploy'});
  async function preparing(intent) {
    if (intent !== 'deploy') throw new Error('请选择保存并部署。');
    if (!await prepareConfigDeployment(ctx, base, agent, engine)) return false;
    if (beforeDeploy) await beforeDeploy();
    return ctx.current();
  }
  async function reloadSaved() {
    if (!await latest(ctx)) return;
    dismissReceipt?.(); receipt.hidden = true; draw();
  }
  async function write(path, body, box, method = 'POST') {
    const candidate = {...body, ...(!agent.runtime?.[engine]?.installed ? {install_if_missing:true} : {})};
    if (box.mutationVersion !== undefined) {
      if ('version' in candidate) candidate.version = box.mutationVersion;
      if ('expected_version' in candidate) candidate.expected_version = box.mutationVersion;
    }
    try { return await ctx.api(path, { method, body: {...candidate, expected_instance_id:agent.shared_allocation?.id || ""} }); }
    catch (error) {
      if (error.name === 'AbortError' || error.deployPreflight) throw error;
      if (error.code === 'port_conflict') {
        const form = box.querySelector('form'), field = form.elements.namedItem(error.field || 'port');
        error.message = `草稿已保留。${error.message}`;
        if(error.recoveryEngine && ctx.can('tasks.read') && !form.querySelector('[data-port-recovery]')) {
          const control=button('核对实例状态',async event=>{
            await ctx.mutate(event.currentTarget,async()=>{
              await recoverConfigInstance(ctx,agent,error.recoveryEngine,()=>ctx.current()&&box.isConnected);
              if (ctx.current() && box.open) ctx.announce('状态已核对，可继续提交；草稿已保留。', 'ok');
            });
          });
          const recovery=actions(control);recovery.dataset.portRecovery='';form.append(recovery);
        }
        form.querySelector('button[type=submit]').addEventListener('mutationend', () => {
          if (!ctx.current() || !box.open || !field) return;
          for (let parent = field.parentElement; parent && parent !== form; parent = parent.parentElement)
            if (parent.tagName === 'DETAILS') parent.open = true;
          field.focus();
        }, { once: true });
      } else if (error.status === 409 && error.configSubmissionRejected) {
        const form = box.querySelector('form'), submit = form.querySelector('button[type=submit]');
        box.conflictPending = true;
        submit.addEventListener('mutationend', () => { if (box.conflictPending) submit.disabled = true; }, {once:true});
        if (!form.querySelector('[data-conflict-recovery]')) {
          error.message = `尚未保存，当前草稿已保留。${error.message}`;
          const preview = group('最新已保存配置',muted('请先读取最新配置。'));
          let fresh;
          const adopt = button('在最新配置上继续编辑', () => {
            if (!fresh || !ctx.current() || !box.isConnected) return;
            box.mutationVersion = fresh.config?.version || 0;
            box.conflictPending = false; syncSubmit(form, box);
            ctx.announce('已更新保存目标，当前草稿已保留，可修正后提交。', 'ok');
            adopt.disabled = true;
          }, {disabled:true});
          const reload = button('核对最新配置', event => void ctx.mutate(event.currentTarget, async () => {
            const result = await ctx.api(`${base}/workspace`);
            if (!ctx.current() || !box.isConnected) return;
            if (current.config?.id && result.config?.id !== current.config.id) throw new Error('配置目标已变化，请保留草稿并重新选择实例。');
            fresh = result;
            preview.querySelector('.a-disclosure-body').replaceChildren(code(result.config?.content || '尚无已保存配置'));
            preview.open = true; adopt.disabled = false;
          }));
          const recovery = stack(preview,actions(reload,adopt));
          recovery.dataset.conflictRecovery = ''; form.append(recovery);
        }
      } else if (!error.status || error.status === 200 || error.status === 408 || error.status >= 500 || error.status === 409) {
        const form = box.querySelector('form'), submit = form.querySelector('button[type=submit]');
        box.submissionPending = true;
        submit.addEventListener('mutationend', () => { submit.disabled = true; }, { once: true });
        error.message = `保存结果需重新核对，草稿已保留。请勿重复提交。${error.message}`;
        form.append(actions(button(error.recoverConfigSubmission?'核对提交结果':'重新读取并核对', async event => {
          if(error.recoverConfigSubmission){await ctx.mutate(event.currentTarget,async()=>{const result=await error.recoverConfigSubmission();if(ctx.current()&&box.isConnected)await committed(result,box);});return;}
          if (!await ctx.confirm('重新读取已保存配置并放弃此弹窗草稿？请先核对任务记录，避免重复执行。', '重新读取配置') || !ctx.current()) return;
          await ctx.mutate(event.currentTarget, async () => { ctx.setDirty(false); box.close(); await reloadSaved(); });
        })));
      }
      throw error;
    }
  }
  async function committed(result, box) {
    if (!ctx.current()) return;
    const saved = { ...current, config: result.config, source_content:result.config.content, snapshot_task_id:undefined };
    current = saved; deployment.configChanged();
    accept(result.config); ctx.setDirty(false); box?.close();
    ctx.announce(result.task?.id ? '配置已保存，任务已提交' : '配置已保存');
    if (result.task?.id && ctx.can('tasks.read')) await taskDetail(ctx,result.task.id);
    try {
      const fresh = await ctx.api(`${base}/workspace`);
      if (ctx.current() && sameSelection(current, saved)) {
        if (!sameSelection(fresh, saved)) throw new Error('配置已变化，请重新读取后核对部署状态。');
        current = fresh; dismissReceipt?.(); receipt.hidden = true; draw();
      }
    } catch (error) {
      if (!ctx.current() || !sameSelection(current, saved) || error.name === 'AbortError') return;
      receipt.hidden = false;
      dismissReceipt = ctx.announce(result.task?.id ? '配置已保存且任务已提交，状态读取失败。' : '配置已保存，状态读取失败。', 'error');
    }
  }
  function restrictions(target, selection) {
    return preparedDialog(ctx, '入站访问限制', ['禁止访问大陆目标', '禁止大陆来源连接'], local => restrictionsLoaded(local, target, selection),
      {size:'sm', surface:'a-inbound-policy-dialog', skeleton:'switches'});
  }
  async function restrictionsLoaded(ctx, target, selection) {
    if (current.snapshot_task_id) throw new Error('读取的节点配置尚未保存，请先保存并部署，再设置访问限制。');
    if (dirty()) throw new Error('配置源码有未保存修改，请先保存，再设置入站访问限制。');
    if (!await latest(ctx, selection) || !current.config) return;
    const config = current.config, draft = getDraft();
    const entries = list(await ctx.api('/access-controls')).filter(item => item.agent_id === agent.id && item.engine === engine);
    if (!ctx.current() || dirty() || draft !== getDraft() || current.config !== config) return;
    const entry = entries.find(item => item.tag === target.tag && item.port === target.port && item.config_id === config.id && item.config_version === config.version);
    if (!entry) throw new Error('入站或配置已变化，请重新读取后再设置访问限制。');
    editInboundAccess(ctx, { agent, engine, entry, siblings: entries, beforeDeploy, onSaved: committed });
  }
  function clientPeers(input) {
    return [[input.wireguard_client_public_key,input.wireguard_client_address],
      ...list(input.wireguard_additional_clients).map(peer => [peer.public_key,peer.address])];
  }
  async function readClientExport(readCtx, input, selection, peerKey, signal) {
    requireSelection(selection);
    const workspace = current, draft = getDraft();
    if (!workspace.client_source) throw new Error('请重新读取配置后导出入站连接');
    const query = new URLSearchParams({source:workspace.client_source,tag:input.tag,port:input.port,protocol:input.protocol});
    if (peerKey) query.set('wireguard_client',peerKey);
    if (workspace.snapshot_task_id) query.set('snapshot',workspace.snapshot_task_id);
    const result = await readCtx.api(`${base}/client-access?${query}`,{signal});
    if (!readCtx.current() || current !== workspace || draft !== getDraft()) throw Object.assign(new DOMException('配置目标已变化','AbortError'), { intentionalCancellation: true });
    if (!result.content?.trim()) throw new Error('暂无可用客户端配置');
    return result;
  }
  async function copyInbound(input, selection, peerKey) {
    if (input.wireguard_additional_clients?.length && !peerKey) {
      const peers = clientPeers(input);
      const form = ctx.form([field('客户端地址', 'peer', peers[0][0], { options: peers })], '复制', async values => {
        await copyInbound(input, selection, values.peer);
        box.close();
      });
      const box = ctx.dialog('复制 WireGuard 客户端配置', form);
      return;
    }
    const workspace = current, draft = getDraft();
    const active = () => ctx.current() && current === workspace && draft === getDraft();
    const result = await readClientExport(ctx,input,selection,peerKey);
    await copyText(result.content, active);
    if (active()) ctx.announce(result.source === 'snapshot' ? '已复制读取快照的连接' : '已复制面板保存的配置连接');
  }
  function wireGuardExport(input, selection) {
    const peers = clientPeers(input), multiple = peers.length > 1;
    const picker = multiple && field('客户端地址','peer',peers[0][0],{options:peers});
    const host = stack(), output = code('');
    const copy = button('复制 .conf', async event => ctx.mutate(event.currentTarget, async () => {
      requireSelection(selection);
      await copyText(output.textContent,local.current);
      if (local.current()) ctx.announce('已复制 WireGuard 客户端配置');
    }));
    const footer = actions(button('关闭', () => box.close()),copy);
    footer.classList.add('a-dialog-footer');
    const box = ctx.dialog(`WireGuard 客户端配置 · ${input.tag}`,stack(picker,host,footer),{wide:true});
    const local = dialogContext(ctx,box);
    let reader;
    function load() {
      reader?.stop();
      output.textContent = ''; output.hidden = true; copy.disabled = true;
      const peer = multiple ? picker.querySelector('select').value : undefined;
      reader = readRegion(local,'WireGuard 客户端配置',signal => readClientExport(local,input,selection,peer,signal), result => {
        output.textContent = result.content; output.hidden = false; copy.disabled = false;
      });
      host.replaceChildren(reader.element,output); void reader.load();
    }
    if (multiple) picker.addEventListener('change',load);
    load();
  }
  async function refreshForwardEntry(chosen, step) {
    if (!ctx.current() || !sameSelection(current, chosen)) return;
    deployment.configChanged();
    try {
      const fresh = await ctx.api(`${base}/workspace`);
      if (!ctx.current() || !sameSelection(current, chosen)) return;
      if (!sameInstance(chosen.agent, fresh.agent, engine) || fresh.config?.id !== step.config_id ||
          fresh.config.version !== step.config_version || dirty()) throw new Error('配置已变化，请重新读取。');
      current = fresh;
      accept(fresh.config, fresh.source_content);
      dismissReceipt?.();
      receipt.hidden = true;
      draw();
    } catch (error) {
      if (!ctx.current() || error.name === 'AbortError') return;
      receipt.hidden = false;
      dismissReceipt = ctx.announce('转发已提交，请重新读取入口配置。', 'error');
    }
  }
  function inboundEdit(row, operation = 'modify', selection) {
    const title = operation === 'add' ? '新增入站' : row.tag ? `修改入站 · ${row.tag}` : '修改入站';
    return preparedDialog(ctx, title, ['协议', '入站标签', '监听地址', '监听端口', '传输与 TLS'], local => inboundEditLoaded(local, row, operation, selection, title),
      {size:'xl', surface:'a-inbound-dialog'});
  }
  async function inboundEditLoaded(ctx, row, operation, selection, title) {
    if (!await latest(ctx, selection)) return;
    const chosen = current;
    const unnamed = row && !row.tag;
    let input;
    if (operation !== 'add') {
      const found = list(chosen.inbound_rows).find(item => item.target_tag === row.target_tag && item.section === row.section);
      input = chosen.inbounds[found?.projection_index];
      if (!found?.preset_editable || !input || input.source_only || !chosen.protocols.some(item => item.key === input.protocol))
        throw new Error('入站已变化，请重新选择完整入站配置');
    }
    const originalProtocol = current.protocols.find(item => item.key === input?.protocol);
    // Native sing-box endpoints and inbounds have different identities in the API.
    const protocols = operation === 'modify' && engine === 'sing-box'
      ? current.protocols.filter(item => Boolean(item.uses_endpoint) === Boolean(originalProtocol?.uses_endpoint)) : current.protocols;
    const protocolSelect = field('协议','protocol',input?.protocol || protocols[0]?.key,{options:protocols.map(protocol=>[protocol.key,protocol.name])});
    protocolSelect.hidden = true;
    const picker = inboundPresetPicker(protocolSelect.querySelector('select'), protocols);
    const docs = node('a', { className:'a-button a-core-docs', target:'_blank', rel:'noopener noreferrer' }, '内核 Wiki');
    function syncPicker() {
      picker.sync();
      const url = protocols.find(item => item.key === protocolSelect.querySelector('select').value)?.docs;
      docs.hidden = !url || !/^https:\/\//i.test(url);
      if (!docs.hidden) docs.href = url;
      else docs.removeAttribute('href');
    }
    const area = node('fieldset',{className:'a-form-fields a-stack'});
    const protocolHint = muted('保存后将切换协议，客户端需更新接入配置。'); protocolHint.hidden = true;
    let protocol, baseline, request=0, revision=0, box, initialInput=input;
    let forwardTarget, certificateSelector;
    let credentialSyncEpoch = 0, credentialGenerate, dismissCredentialError;
    const protocolDrafts = new Map();
    const interruptedCredentials = new Set();
    if (!ctx.current()) return;
    const regenerate=button('重新生成凭据',async event=>{
      const control=event.currentTarget;
      cancelCredentialSync();
      if(!baseline||!await ctx.confirm('重新生成当前入站的凭据与密钥？保存后旧凭据将失效。','重新生成凭据',{tone:'danger',facts:[['入站',form.elements.tag?.value || input?.tag || '—'],['协议',protocol.name]]})||!ctx.current())return;
      await ctx.mutate(control,async()=>{
        const draft=JSON.stringify(read()),selected=protocol, requestedRevision=revision;
        const input=read();for(const key of ['credential','secondary_credential','reality_private_key','reality_public_key','reality_short_id','reality_mldsa65_seed','reality_mldsa65_verify','wireguard_server_private_key','wireguard_server_public_key','wireguard_client_private_key','wireguard_client_public_key','wireguard_preshared_key'])input[key]='';
        const generated=await ctx.api(`${base}/plans`,{method:'POST',body:{protocol:protocol.key,input}});
        if(ctx.current()&&box.isConnected&&selected===protocol){
          if(requestedRevision!==revision||draft!==JSON.stringify(read()))throw new Error('参数已修改，未应用过期生成结果');
          const updated = read();
          const rotateMLDSA = Boolean(updated.reality_mldsa65_seed || updated.reality_mldsa65_verify);
          for (const key of ['credential','secondary_credential','reality_private_key','reality_public_key','reality_short_id','reality_mldsa65_seed','reality_mldsa65_verify','wireguard_server_private_key','wireguard_server_public_key','wireguard_client_private_key','wireguard_client_public_key','wireguard_preshared_key','vless_decryption','vless_encryption','sudoku_client_key','snell_shadow_tls_password'])
            if (Object.hasOwn(generated,key) && (rotateMLDSA || !key.startsWith('reality_mldsa65_'))) updated[key] = generated[key];
          render(updated);ctx.setDirty(true);
        }
      });
    });
    const native = input && operation === 'modify' && button('原生源码',async event=>{
      if (ctx.current()) await ctx.mutate(event.currentTarget,()=>inboundSource(input,box,chosen,()=>ctx.setDirty(JSON.stringify(read())!==JSON.stringify(baseline))));
    });
    const form = ctx.form([protocolSelect,picker.view,area,protocolHint,intents()],'保存并部署',async values=>{
      if(!protocol || !baseline || protocol.key !== form.elements.protocol.value) throw new Error('请等待方案加载');
      if (form.dataset.credentialSyncing === 'true') throw new Error('请等待凭据生成');
      if (form.hasAttribute('data-forward-pending')) throw new Error('请选择可用的目标入站');
      const payload=read();
      if(!await preparing(values.intent))return;
      requireSelection(chosen);
      const result=await write(`${base}/server-inbounds`,{operation,original_tag:row?.target_tag||'',expected_version:chosen.config?.version||0,name:chosen.config?.name||`${agent.name} ${engine}`,description:chosen.config?.description||'',intent:values.intent,input:payload,snapshot_task_id:chosen.snapshot_task_id,preserve_ss_rust_globals:engine==='ss-rust'},box);
      await committed(result,box);
    });
    function syncCredentialControls() {
      const syncing = form.dataset.credentialSyncing === 'true';
      const field = form.elements.namedItem('credential')?.closest('.a-field');
      if (syncing) field?.setAttribute('aria-busy', 'true');
      else field?.removeAttribute('aria-busy');
      for (const control of [regenerate, credentialGenerate]) {
        if (control) control.disabled = syncing || area.disabled || control.getAttribute('aria-busy') === 'true';
      }
      syncSubmit(form, box);
    }
    function setCredentialSyncing(syncing) {
      if (syncing) form.dataset.credentialSyncing = 'true';
      else delete form.dataset.credentialSyncing;
      syncCredentialControls();
    }
    function cancelCredentialSync() {
      credentialSyncEpoch++;
      dismissCredentialError?.();
      if (form.dataset.credentialSyncing === 'true') setCredentialSyncing(false);
    }
    function read() {
      const values = new Map(Object.entries(baseline || {}).filter(([key]) => !form.elements.namedItem(key)).map(([key,value]) =>
        [key, typeof value === 'boolean' ? value ? '1' : '0' : typeof value === 'object' ? JSON.stringify(value) : String(value ?? '')]));
      for (const control of form.querySelectorAll('[name]')) if (!control.disabled && (control.type !== 'checkbox' || control.checked)) values.set(control.name, control.value);
      if (unnamed && !values.get('tag')) values.set('tag', row.target_tag);
      const result = { ...baseline, ...readServerPlanInput(form, protocol, values) };
      if (protocol.port_forward) result.forward_target = forwardTarget?.();
      if (protocol.uses_wireguard) {
        result.wireguard_additional_clients = (baseline.wireguard_additional_clients || []).map((peer, i) => ({
          ...peer, ...Object.fromEntries(['address','private_key','public_key','preshared_key'].map(key => [key, values.get(`wg_${i}_${key}`) || ''])),
        }));
      }
      if (!protocol.supports_udp_443_block) delete result.block_udp_443;
      return result;
    }
    function wireGuardClientSections(plan) {
      const clients = plan.wireguard_additional_clients || [];
      const sections = clients.map((peer, i) => {
        const fields = [['address', '客户端地址'], ['private_key', '客户端私钥'], ['public_key', '客户端公钥'], ['preshared_key', '预共享密钥']];
        const inputs = fields.map(([key,label]) => field(label, `wg_${i}_${key}`, peer[key] || '', {
          required: key === 'address' || key === 'public_key',
          ...(['private_key','preshared_key'].includes(key) ? { type:'password', autocomplete:'new-password' } : {}),
        }));
        const remove = button('移除客户端', () => {
          const draft = read();
          draft.wireguard_additional_clients.splice(i, 1);
          render(draft);
          form.dispatchEvent(new Event('input', { bubbles:true }));
        });
        return group(`客户端 ${i+2} · ${peer.address}`, stack(grid(...inputs), actions(remove)), true);
      });
      const add = button('添加客户端', event => void ctx.mutate(event.currentTarget, async () => {
        const draft = read(), selected = protocol, version = revision;
        const next = await ctx.api(`${base}/plans`, {method:'POST', body:{protocol:selected.key, input:draft, add_wireguard_client:true}});
        if (!ctx.current() || !box.isConnected || protocol !== selected) return;
        if (version !== revision || JSON.stringify(draft) !== JSON.stringify(read())) throw new Error('参数已修改，请重新添加客户端');
        render({...draft, wireguard_additional_clients:next.wireguard_additional_clients});
        form.dispatchEvent(new Event('input', { bubbles:true }));
        form.elements.namedItem(`wg_${clients.length}_address`)?.focus();
      }));
      return [...sections, actions(add)];
    }
    function render(plan) {
      baseline=plan;
      regenerate.hidden = protocol.port_forward;
      form.dataset.blockMainlandDestination = plan.block_mainland_destination ? '1' : '0';
      form.dataset.blockMainlandSource = plan.block_mainland_source ? '1' : '0';
      const keys=['tag','listen','port',...(!protocol.port_forward&&!protocol.ignores_username?['username']:[]),...(!protocol.port_forward?[ 'credential',...(protocol.secondary_credential_label?['secondary_credential']:[])]:[]),...(protocol.methods?.length?['method']:[])];
      const certificateID=plan.panel_certificate_id||'';
      const certificateOptions=[['','节点已有证书 / 原有 TLS 方式']];
      if(certificateID)certificateOptions.push([certificateID,'正在加载所选证书…']);
      const forwardNetworks = protocol.forward_networks?.map(value => [value, value.toUpperCase().replace(',', ' + ')]);
      const options=key=>key==='network'?forwardNetworks:key==='tls_static_page'?[['','不显示页面'],...(protocol.static_pages||[]).map(page=>[page.key,page.name]),['custom','自定义 HTML']]:key==='mieru_transport'?['TCP','UDP']:key==='mieru_traffic_pattern'?[['off','关闭'],['light','轻度'],['balanced','均衡'],['aggressive','激进'],['custom','自定义']]:key==='xhttp_mode'?['auto','stream-one','stream-up','packet-up']:key==='xhttp_cdn'?[['none','无'],['cloudflare','Cloudflare'],['other','其他 CDN']]:key==='panel_certificate_id'?certificateOptions:key==='method'?protocol.methods:key==='transport'?protocol.transports:key==='tls_mode'?[['native','内核 TLS'],['caddy','Caddy'],['nginx','Nginx'],...(protocol.key==='vless-xhttp-tls'?[]:[['external','外部终止']])]:undefined;
      const control=key=>field(key==='credential'?protocol.credential_label||labels[key]:labels[key]||key,key,key==='tls_static_page'?(plan.tls_static_html?(protocol.static_pages||[]).find(page=>page.html===plan.tls_static_html)?.key||'custom':''):key==='panel_certificate_id'?certificateID:typeof plan[key]==='object'?JSON.stringify(plan[key]||{},null,2):plan[key]??(booleans.has(key)?false:''),{...(booleans.has(key)?{type:'checkbox',value:'1'}:numeric.has(key)?{type:'number',min:0,max:key.includes('port')?65535:undefined}:multiline.has(key)?{multiline:4,spellcheck:false}:/credential|private_key|password|auth_key|preshared_key|seed|decryption/.test(key)?{type:'password',autocomplete:'new-password'}:{}),...(options(key)?{options:options(key)}:{}),required:['tag','listen','port'].includes(key)||protocol.requires_username&&['username','credential'].includes(key),readonly:key==='listen'&&engine==='sing-box'&&protocol.uses_wireguard,maxlength:multiline.has(key)?undefined:key==='reality_mldsa65_verify'?2603:2000});
      const sections=[node('div',{className:'a-form-grid'},keys.map(control))];
      if(protocol.transport_config)sections.push(group('传输',node('div',{className:'a-form-grid'},['transport','transport_path','transport_host','transport_http_method','flow'].map(control)),true));
      if(protocol.supports_tls||protocol.requires_tls)sections.push(group('TLS',node('div',{className:'a-form-grid'},['tls_enabled','tls_server_name','tls_alpn','tls_client_alpn','certificate_path','private_key_path','panel_certificate_id','tls_client_certificate',...(protocol.supports_managed_tls?['tls_mode','tls_acme_email','tls_public_port',...(protocol.key==='vless-xhttp-tls'?['tls_static_page','tls_static_html']:[])]:[])].map(control)),Boolean(plan.tls_enabled||protocol.requires_tls)));
      if(isXHTTPGroup(protocol.key))sections.push(group('TLS/CDN 入口',grid(...['tls_server_name','tls_alpn','tls_client_alpn','certificate_path','private_key_path','panel_certificate_id'].map(control)),true));
      if(protocol.uses_reality||protocol.key==='vless') {
        const reality = [node('div',{className:'a-form-grid'},['reality_enabled','reality_private_key','reality_public_key','reality_short_id','reality_server_name','reality_target','reality_server_names',...(protocol.supports_reality_mldsa?['reality_min_client_ver','reality_mldsa65_seed','reality_mldsa65_verify']:[])].map(control))];
        if (protocol.supports_udp_443_block) reality.push(stack(control('block_udp_443'),muted('仅限此入站的 UDP 目标端口 443')));
        sections.push(group('Reality',stack(...reality),protocol.uses_reality));
      }
      if(protocol.uses_vless_encryption)sections.push(group('VLESS Encryption',grid(control('vless_decryption'),control('vless_encryption')),true));
      const prefixes=protocol.key.startsWith('vless-xhttp')||protocol.key.includes('xhttp')?['xhttp_']:protocol.key.startsWith('snell')?['snell_']:protocol.key.startsWith('sudoku')?['sudoku_']:protocol.key.startsWith('mieru')?['mieru_']:protocol.uses_wireguard?['wireguard_']:protocol.key==='tailscale'?['tailscale_']:protocol.key==='openvpn-server'?['openvpn_']:[];
      const snellFields = ['snell_udp','snell_reuse',...(protocol.snell_shadow_tls?['snell_obfs_host','snell_client_fingerprint','snell_shadow_tls_password','snell_shadow_tls_user','snell_shadow_tls_handshake','snell_shadow_tls_proxy','snell_shadow_tls_alpn']:[])];
      const special=Object.keys(labels).filter(key=>(!key.startsWith('snell_')||snellFields.includes(key))&&key!=='mieru_custom_pattern'&&(!['xhttp_backend_port','xhttp_tls_port','xhttp_tls_address','xhttp_tls_client_port','xhttp_tls_host'].includes(key)||isXHTTPGroup(protocol.key))&&!(key==='wireguard_server_address'&&engine!=='sing-box')&&prefixes.some(prefix=>key.startsWith(prefix)));
      if(protocol.port_forward)special.push('target_address','target_port','network');
      if(engine==='ss-rust')special.push('ss_rust_dns','ss_rust_outbound_bind_addr','ss_rust_ipv6_first');
      if(protocol.credential_hint)sections.push(muted(protocol.credential_hint));
      if(special.length)sections.push(group('协议参数',node('div',{className:'a-form-grid'},special.map(control)),true));
      if (protocol.uses_wireguard) sections.push(...wireGuardClientSections(plan));
      sections.push(group('客户端与路由',node('div',{className:'a-form-grid'},['client_address','client_port','client_host',...(engine==='mihomo'?['listener_routing_mark','listener_rule','listener_proxy']:[])].map(control))));
      certificateSelector?.dispose();
      area.replaceChildren(...sections);
      if (unnamed && plan.tag === row.target_tag) {
        form.elements.tag.value = '';
        form.elements.tag.required = false;
      }
      area.append(...protocolOptions(form, protocol, plan));
      credentialGenerate = null;
      const minimum = form.elements.namedItem('reality_min_client_ver');
      if (minimum) {
        minimum.required = true;
        minimum.pattern = '[0-9]{1,3}(\\.[0-9]{1,3}){2}';
        minimum.value ||= '0.0.0';
      }
      for (const input of area.querySelectorAll('input[type=password]')) {
        const reveal = button('显示', () => { input.type = input.type === 'password' ? 'text' : 'password'; reveal.textContent = input.type === 'password' ? '显示' : '隐藏'; });
        input.closest('.a-field')?.append(actions(reveal, button('复制', event => void ctx.mutate(event.currentTarget, async () => {
          await copyText(input.value);
          if (ctx.current() && box.isConnected) ctx.announce('已复制');
        }))));
      }
      for (const [name, fields, label] of generatedFieldActions) {
        const input = form.elements.namedItem(name);
        if (!input || input.type === 'hidden') continue;
        const requested = (name === 'credential' && protocol.key === 'sudoku' ? 'credential,sudoku_client_key' : fields).split(',');
        const generate = button(requested.length > 1 ? '生成密钥对' : '生成', event => {
          if (name === 'credential') cancelCredentialSync();
          void ctx.mutate(event.currentTarget, async () => {
            const draft = JSON.stringify(read()), selected = protocol, requestedRevision = revision;
            const generated = await ctx.api(`${base}/plans`, { method: 'POST', body: { protocol: selected.key, input: read(), ...(name === 'port' ? {generate_port:true} : {}) } });
            if (!ctx.current() || !box.isConnected || selected !== protocol) return;
            if (requestedRevision !== revision || draft !== JSON.stringify(read())) throw new Error('参数已修改，未应用过期生成结果');
            for (const key of requested) {
              const control = form.elements.namedItem(key);
              if (control && Object.hasOwn(generated, key)) {
                control.value = generated[key] ?? '';
                control.dispatchEvent(new Event('input', { bubbles: true }));
              }
            }
            form.dispatchEvent(new Event('input', { bubbles: true }));
            ctx.announce(`${label.replace(/^生成/, '')}已生成`);
          });
        }, { 'aria-label': label });
        if (name === 'credential') {
          credentialGenerate = generate;
          generate.addEventListener('mutationend', syncCredentialControls);
        }
        const field = input.closest('.a-field');
        if (field) (field.querySelector('.a-actions') || field.appendChild(actions())).append(generate);
      }
      certificateSelector = bindAnalyticsCertificateSelector(ctx, { form: area, protocol, plan, requireManagedCertificate: operation === 'add', identifyFromPath: false });
      const methodControl = form.elements.namedItem('method');
      const credentialControl = form.elements.namedItem('credential');
      let syncedInput;
      credentialControl?.addEventListener('input', event => {
        if (event === syncedInput) return;
        cancelCredentialSync();
      });
      methodControl?.addEventListener('change', async () => {
        if (!credentialControl) return;
        dismissCredentialError?.();
        const syncId = ++credentialSyncEpoch;
        const selected = protocol, targetMethod = methodControl.value, originalCredential = credentialControl.value;
        if (isCompatibleMethodCredential(selected, targetMethod, originalCredential)) {
          setCredentialSyncing(false);
          return;
        }
        const currentSync = () => ctx.current() && box.isConnected && protocol === selected &&
          syncId === credentialSyncEpoch && form.elements.namedItem('method')?.value === targetMethod;
        setCredentialSyncing(true);
        try {
          const generated = await ctx.api(`${base}/plans`, { method: 'POST', body: { protocol: selected.key, input: read() } });
          if (!currentSync() || credentialControl.value !== originalCredential) return;
          credentialControl.value = generated.credential;
          syncedInput = new Event('input', { bubbles: true });
          credentialControl.dispatchEvent(syncedInput);
          ctx.announce(`已按 ${targetMethod} 重新生成${selected.credential_label || '密码'}`);
        } catch (error) {
          if (currentSync()) {
            dismissCredentialError = ctx.announce(`${error.message}，请点击“生成”重试。`, 'error');
          }
        } finally {
          if (syncId === credentialSyncEpoch) setCredentialSyncing(false);
        }
      });
      const tlsMode = form.elements.namedItem('tls_mode');
      if (tlsMode) segmentedField(tlsMode.closest('.a-field'), 'TLS 终止方式');
      const listenControl = bindInboundListenField(form.elements.namedItem('listen'), {
        listenAddresses: chosen.listen_addresses, agent: chosen.agent, defaultListen: protocol.default_listen || '0.0.0.0',
      });
      bindInboundTransport(form, protocol, { requireManagedCertificate: operation === 'add', onListenSync: () => listenControl.sync() });
      form.removeAttribute('data-forward-pending');
      forwardTarget = protocol.port_forward ? bindForwardTarget(ctx, form, plan, {
        configID: chosen.config?.id, originalTag: row?.target_tag, syncSubmit: () => syncSubmit(form, box),
      }) : null;
      form.elements.namedItem('tls_static_page')?.addEventListener('change', event => {
        const page = (protocol.static_pages || []).find(page => page.key === event.target.value);
        if (page) form.elements.namedItem('tls_static_html').value = page.html;
      });
      form.elements.namedItem('tls_mode')?.addEventListener('change', () => queueMicrotask(() => {
        const port = form.elements.namedItem('port'), mode = form.elements.namedItem('tls_mode');
        if (protocol.key === 'vless-xhttp-tls' && ['caddy','nginx'].includes(mode.value) && port?.value === form.elements.namedItem('tls_public_port')?.value) {
          port.closest('.a-field')?.querySelector('[aria-label="生成监听端口"]')?.click();
        }
      }));
    }
    function resumeCredentialSync() {
      if (!interruptedCredentials.delete(protocol.key)) return;
      form.elements.namedItem('method')?.dispatchEvent(new Event('change'));
    }
    async function choose() {
      const epoch = ++request;
      const selected = protocols.find(item => item.key === form.elements.protocol.value);
      syncPicker();
      if (!selected) return;
      const previous = baseline || protocolDrafts.get(protocol?.key);
      baseline = null;
      form.dataset.configReady = "false";
      area.disabled = true;
      if (protocol && form.dataset.credentialSyncing === 'true') interruptedCredentials.add(protocol.key);
      cancelCredentialSync();
      syncCredentialControls();
      if (native) native.disabled = true;
      try {
        let generated = protocolDrafts.get(selected.key) || (initialInput?.protocol === selected.key ? initialInput : null);
        if (!generated) {
          generated = await ctx.api(`${base}/plans`, { method: 'POST', body: { protocol: selected.key } });
          if (operation === 'modify') {
            // Retain the inbound's address and routing identity, never reuse
            // another protocol's authentication, transport or TLS parameters.
            for (const key of ['tag','listen','port','username','client_address','client_port','client_host','listener_routing_mark','listener_rule','listener_proxy','block_mainland_destination','block_mainland_source','ss_rust_dns','ss_rust_outbound_bind_addr','ss_rust_ipv6_first'])
              if (Object.hasOwn(previous || input, key)) generated[key] = (previous || input)[key];
          }
        }
        if (epoch !== request || !ctx.current() || !box.isConnected) return;
        initialInput = null;
        // Snapshots and first-time installations use the single-workspace
        // writer: a chain must be based on the saved, installed instance.
        if (operation === 'add' && selected.port_forward && !chosen.snapshot_task_id && agent.runtime?.[engine]?.installed) {
          const { editForwardChain } = await import('./forward-chain.js');
          if (epoch !== request || !ctx.current() || !box.open) return;
          trackedForms.delete(form);
          form.dataset.configReady = 'true';
          editForwardChain(ctx, box, {
            agent, engine, plan:generated, protocol:selected, docs, version:chosen.config?.version || 0,
            beforeSubmit() {
              requireSelection(chosen);
              const reason = configDeployBlockReason(agent, engine, ctx.can);
              if (reason) throw new Error(reason);
              return beforeDeploy?.();
            },
            accepted:step => refreshForwardEntry(chosen, step),
          });
          return;
        }
        // Keep the previous form and protocol paired if the chain module fails to load.
        area.disabled = false;
        if (native) native.disabled = false;
        protocol = selected;
        render(generated);
        protocolHint.hidden = operation !== 'modify' || selected.key === input.protocol;
        form.dataset.configReady = "true"; syncCredentialControls();
        resumeCredentialSync();
      } catch (error) {
        if (epoch !== request || !ctx.current() || !box.isConnected || error.name === 'AbortError') return;
        baseline = previous;
        if (protocol && baseline) {
          form.elements.protocol.value = protocol.key; syncPicker();
          area.disabled = false;
          if (native) native.disabled = false;
          form.dataset.configReady = "true"; syncCredentialControls();
          resumeCredentialSync();
        }
        ctx.announce(error.message, 'error');
      }
    }
    form.addEventListener('input', () => { revision++; });
    form.addEventListener('change', () => { revision++; });
    form.elements.protocol.addEventListener('change', () => {
      try { if (protocol && baseline) protocolDrafts.set(protocol.key, read()); }
      catch (error) { form.elements.protocol.value = protocol.key; syncPicker(); ctx.announce(error.message, 'error'); return; }
      void choose();
    });
    const tools = actions(regenerate, native);
    tools.classList.add('a-dialog-footer-tools');
    const bindFooter = compactFooter(form, tools);
    box = ctx.dialog(title, form, {wide:true});
    bindFooter(box);
    form.querySelector('button[type=submit]').addEventListener('mutationend', () => syncSubmit(form, box));
    regenerate.addEventListener('mutationend', syncCredentialControls);
    const head = box.querySelector('.a-dialog-head');
    const version = agent.runtime?.[engine]?.instance?.version || formatCoreVersion(agent.runtime?.[engine]?.version, engine);
    head?.lastElementChild?.before(badge([engine, version].filter(Boolean).join(' ')), docs);
    track(form,box); await choose();
  }
  function inboundSource(target,parent,selection,restoreDirty) {
    return preparedDialog(ctx, `原生源码 · ${target.tag}`, ['入站源码'], local => inboundSourceLoaded(local, target, parent, selection, restoreDirty),
      {size:'lg', surface:'a-inbound-source-dialog', skeleton:'editor'});
  }
  async function inboundSourceLoaded(ctx,target,parent,selection,restoreDirty) {
    if (!await latest(ctx, selection) || !current.config) return;
    const chosen = current, draft = getDraft();
    const child = await editInboundSource(ctx,{target,agent,engine,base,workspace:chosen,preparing,write,committed:async(result,editor)=>{parent?.close();await committed(result,editor);},track,isCurrent:()=>ctx.current()&&sameSelection(current,chosen)&&getDraft()===draft});
    child?.addEventListener('close',()=>{if(parent?.isConnected&&parent.open)restoreDirty?.();},{once:true});
  }
  function files(selection) {
    return preparedDialog(ctx, '编辑配置源码', ['完整配置'], local => filesLoaded(local, selection), {size:'xl', skeleton:'editor', submit:editable ? '保存并部署' : null, surface:'a-full-source-dialog'});
  }
  async function filesLoaded(ctx, selection) {
    if(!await latest(ctx, selection)||!current.config)return;
    const chosen = current, config = chosen.config;
    const editor=field('完整配置','content',readableConfigSource(chosen.source_content ?? config.content,engine),{multiline:24,spellcheck:false,readonly:!editable});
    const form=ctx.form([node('div',{className:'a-editor'},editor)], '保存并部署',async()=>{
      if(!await preparing('deploy'))return;
      requireSelection(chosen);
      const result=await write(`${base}/source`,{name:config.name,description:config.description,version:config.version,snapshot_task_id:chosen.snapshot_task_id,content:form.elements.content.value,intent:'deploy'},box);
      await committed(result,box);
    });
    const box=ctx.dialog('编辑配置源码',form,{wide:true});
    bindJSONEditor(form.elements.content, engine==='mihomo'?'YAML':'JSON', ctx.signal);
    track(form,box);
    if(!editable)form.querySelector('button[type=submit]').remove();

  }
  function commonEditor(inbound, selection) {
    return preparedDialog(ctx, inbound ? `${inbound.tag} · 端口配置项` : '通用配置项', ['操作', '配置项', '字段片段'], local => commonEditorLoaded(local, inbound, selection), {size:'xl', skeleton:'editor'});
  }
  async function commonEditorLoaded(ctx, inbound, selection) {
    if (!await latest(ctx, selection) || !current.config) return;
    const config = current.config, fields = inbound ? list(current.catalog?.fields).filter(item => ['inbound','override'].includes(item.scope)) : commonConfigFields(engine,list(current.catalog?.fields));
    const drafts = new Map(), baseline = new Map();
    const mutation = field('操作','mutation','add',{options:[['add','添加'],['modify','修改'],['delete','删除']]}),
      selector = field('配置项','key','',{options:[]}), fragment = field('字段片段','fragment','',{multiline:12,spellcheck:false}), emptyState = muted('');
    let epoch = 0, selected = '', selectedOperation = '', ready = false, box, dismissFieldError;
    const form = ctx.form([mutation,selector,fragment,emptyState,intents()], '保存并部署', async values => {
      if (!ready || values.key !== selected || values.mutation !== selectedOperation) throw new Error('配置项状态或操作已变化，请重新选择');
      if ([...drafts].some(([key,value])=>key!==selected && value!==baseline.get(key)) && !await ctx.confirm('其他配置项还有未保存草稿，保存当前项后将关闭编辑器，确定继续？','其他草稿尚未保存')) return;
      if (values.mutation === 'delete' && !await ctx.confirm(`删除配置项“${selected}”？${values.intent==='deploy'?'部署会重启当前实例内核。':''}`,'删除配置项',{tone:'danger',facts:[['配置项',selected],['内核',engine]]})) return;
      if (!await preparing(values.intent)) return;
      const result = await write(`${base}/fields/${pathID(selected)}${inbound?`?inbound=${pathID(inbound.tag)}`:''}`, {
        mutation: selectedOperation, fragment: selectedOperation === 'delete' ? '' : values.fragment,
        expected_version: config.version, name: config.name, description: config.description, intent: values.intent,
      }, box);
      await committed(result,box);
    });
    const capture = () => { if (ready && selectedOperation!=='delete') drafts.set(selected,form.elements.fragment.value); };
    async function load() {
      capture(); const expected=++epoch, operation=form.elements.mutation.value, key=form.elements.key.value;
      selected=key; selectedOperation=operation; ready=false; form.dataset.configReady='false'; form.querySelector('button[type=submit]').disabled=true;
      dismissFieldError?.();
      emptyState.hidden = Boolean(key);
      emptyState.textContent = operation === 'add' ? '没有可添加的配置项' : '尚无可操作的配置项';
      fragment.hidden = !key;
      if (!key) { fragment.removeAttribute('aria-busy'); return; }
      fragment.setAttribute('aria-busy', 'true');
      try {
        const value=await ctx.api(`${base}/fields/${pathID(key)}${inbound?`?inbound=${pathID(inbound.tag)}`:''}`);
        if(expected!==epoch||!ctx.current()||!box.isConnected)return;
        if(value.version!==undefined&&value.version!==config.version)throw new Error('配置已变化，请关闭并重新打开');
        if((operation==='add')===Boolean(value.present))throw new Error('配置项状态已变化，请重新读取');
        baseline.set(key,value.fragment||'');
        form.elements.fragment.value=operation==='delete'?value.fragment||'':drafts.get(key)??value.fragment??'';
        form.elements.fragment.readOnly=operation==='delete'; ready=true;form.dataset.configReady='true';
        form.querySelector('button[type=submit]').disabled=!execute;
      } catch (error) {
        if (expected === epoch && ctx.current() && box.isConnected && error.name !== 'AbortError' && !error.intentionalCancellation)
          dismissFieldError = ctx.announce(error.message, 'error');
      } finally {
        if (expected === epoch) fragment.removeAttribute('aria-busy');
      }
    }
    function choose() {
      capture(); const operation=form.elements.mutation.value;
      const choices=fields.filter(item=>operation==='add'?!current.present_fields?.[item.key]:current.present_fields?.[item.key]);
      setSelectOptions(form.elements.key, choices.map(item=>[item.key, `${item.label} · ${item.key}`]));
      selected=''; ready=false;void load();
    }
    form.elements.mutation.addEventListener('change',choose);form.elements.key.addEventListener('change',()=>void load());
    box=ctx.dialog(inbound?`${inbound.tag} · 端口配置项`:'通用配置项',form,{wide:true});
    track(form,box,true,()=>{ capture(); return [...drafts].some(([key,value])=>value!==baseline.get(key)); });choose();
  }
  function outbound(inbound, operation, selection) {
    return preparedDialog(ctx, outboundTitles[operation], ['出站类型', '名称', '出站配置', '绑定目标'], async local => {
      if (dirty()) throw new Error('配置源码有未保存修改，请先保存，再操作出站。');
      if (!await latest(local, selection) || !local.current()) return;
      const binding = outboundBinding(inbound);
      const chosen = list(current.managed_objects).find(item => !item.inbound && item.tag === binding);
      if (['modify', 'delete'].includes(operation) && !chosen) throw new Error('当前入站尚未绑定可编辑出站');
      await outboundObjectLoaded(local, ['modify', 'delete'].includes(operation) ? chosen : null, operation, inbound, true);
    }, outboundLayout(operation));
  }
  function outboundBinding(inbound) {
    if(current.outbound_bindings)return current.outbound_bindings[inbound.tag]||'';
    return engine==='mihomo'?'':inboundOutbound(current.config.content,engine,inbound);
  }
  function outboundObject(object, operation = 'modify', inbound, loaded = false) {
    return preparedDialog(ctx, outboundTitles[operation], ['出站类型', '名称', '出站配置', '绑定目标'], local => outboundObjectLoaded(local, object, operation, inbound, loaded), outboundLayout(operation));
  }
  function outboundLayout(operation) {
    return {size:operation === 'bind' ? 'md' : 'xl', surface:'a-outbound-dialog', skeleton:'editor', showSubject:operation !== 'modify'};
  }
  async function outboundObjectLoaded(ctx,object,operation='modify',inbound,loaded=false) {
    const box = ctx.dialog(outboundTitles[operation]);
    let preset;
    box.addEventListener('close',()=>preset?.dispose(),{once:true});
    try {
      if(!loaded&&!await latest(ctx)||!ctx.current()||!box.isConnected||!current.config&&operation!=='add')return;
      const selection = current, config = selection.config || {version:0};
      const snapshot = selection.snapshot_task_id, snapshotQuery = snapshot ? `?snapshot=${pathID(snapshot)}` : '';
      const selecting=operation==='bind', deleting=operation==='delete';
      const sections=engine==='mihomo'?[['proxies','代理'],['proxy-groups','代理组']]:[['outbounds','出站']];
      const sectionName=object?.section||sections[0][0];
      let initialObject, content=engine==='mihomo'?`name: ${inbound?`exit-${inbound.port}`:'new-exit'}\ntype: direct\n`:JSON.stringify({tag:inbound?`exit-${inbound.port}`:'new-exit',[engine==='xray'?'protocol':'type']:engine==='xray'?'freedom':'direct'},null,2);
      if(object&&!selecting){
        const selected=await ctx.api(`${base}/outbounds/${pathID(object.section)}/${pathID(object.tag)}${snapshotQuery}`);
        if(!ctx.current()||!box.isConnected)return;
        requireSelection(selection);
        if(selected.version!==config.version)throw new Error('配置已变化，请重新读取');
        content=selected.fragment; initialObject=selected.object?JSON.parse(selected.object):undefined;
      }
      const entries=list(current.managed_objects).filter(item=>!item.inbound&&item.enabled&&!['dns','blackhole','block'].includes(item.kind));
      if (inbound && engine === 'mihomo' && !entries.some(item => item.tag === 'DIRECT')) entries.unshift({tag:'DIRECT', kind:'direct'});
      const primary = selecting ? outboundBinding(inbound) : '';
      const fallbackPicker = inbound && ['add','bind'].includes(operation) && ['mihomo','xray'].includes(engine)
        ? outboundFallbackPicker(ctx, entries, current.outbound_fallbacks?.[inbound.tag] || [], primary, engine === 'mihomo')
        : null;
      const form=ctx.form([
        inbound && operation !== 'add' && muted(`${engine} · ${agent.shared_allocation?'当前共享实例':'主实例'} · 入站 ${inbound.tag} · 端口 ${inbound.port}`),
        selecting?resourceField('主出口','tag',primary,{searchLabel:'搜索出站',options:[['','请选择出站'],...entries.map(item=>[item.tag,item.tag === 'DIRECT' && engine === 'mihomo' ? '直连出口 · DIRECT' : item.tag])],required:true}):deleting?stack(muted(`删除 ${object.tag}？`),replacementField(object)):field('配置区域','section',sectionName,{options:sections,disabled:Boolean(object)}),
        fallbackPicker?.element,
        group('出站配置',field(engine==='mihomo'?'出站 YAML':'出站 JSON','fragment',readableConfigSource(content,engine),{multiline:12,spellcheck:false,readonly:selecting||deleting}), deleting||sectionName==='proxy-groups'),
        object&&operation==='modify'&&muted('保存会更新所有引用此出站的入站。'),intents(),
      ],'保存并部署',async values=>{
        const raw=!selecting&&!deleting&&activePreset()?await preset.verifiedContent():values.fragment||'';
        if(!selecting&&!deleting&&engine!=='mihomo'){try{JSON.parse(raw);}catch(error){throw new Error('出站 JSON 格式无效，请检查后重试。',{cause:error});}}
        if(object&&operation==='modify'&&!await ctx.confirm(`更新“${object.tag}”及其所有引用？`,'更新出站'))return;
        if(!await preparing(values.intent))return;
        requireSelection(selection);
        const result=await write(`${base}/outbounds`,{version:config.version,snapshot_task_id:snapshot,intent:values.intent,section:object?.section||values.section||sectionName,tag:selecting?values.tag:object?.tag||'',fragment:deleting||selecting?'':raw,preset_base:operation==='modify'&&activePreset()?preset.baseline():'',replacement_tag:values.replacement_tag||'',operation,
          ...(['add','bind'].includes(operation)&&inbound?{inbound_tag:inbound.tag,inbound_port:inbound.port,fallback_tags:fallbackPicker?.values() || []}:{})},box);
        await committed(result,box);
      });
      if (selecting) {
        form.elements.tag.addEventListener('change', () => fallbackPicker?.setPrimary(form.elements.tag.value));
        form.querySelector('button[type=submit]').parentElement.prepend(button('取消', () => box.onRequestClose()));
      }
      form.elements.fragment.setAttribute('aria-label',engine==='mihomo'?'出站配置 YAML':'出站配置 JSON');
      bindJSONEditor(form.elements.fragment, engine==='mihomo'?'YAML':'JSON', ctx.signal);
      if(deleting)form.querySelector('button[type=submit]').classList.add('danger');
      const activePreset=()=>preset&&(form.elements.section?.value||sectionName)!=='proxy-groups';
      box.setContent(form);track(form,box);
      if(selecting){
        let epoch=0;
        const preview=async()=>{
          const tag=form.elements.tag.value, selected=entries.find(item=>item.tag===tag), request=++epoch;
          form.elements.fragment.value='';
          form.elements.fragment.closest('details').hidden = !selected;
          if (selected && !selected.section) form.elements.fragment.value = '# DIRECT 是 Mihomo 内置的直连出口。';
          if(!selected?.section)return;
          try {
            const result=await ctx.api(`${base}/outbounds/${pathID(selected.section)}/${pathID(tag)}${snapshotQuery}`);
            if(!ctx.current()||!box.isConnected||request!==epoch||!sameSelection(current,selection))return;
            if(result.version!==config.version)throw new Error('配置已变化，请重新读取');
            form.elements.fragment.value=result.fragment;
          }catch(error){if(ctx.current()&&box.isConnected&&request===epoch)ctx.announce(error.message,'error');}
        };
        form.elements.tag.addEventListener('change',()=>void preview());void preview();
      }else if(!deleting){
        const host=outboundPresetFields(engine);host.dataset.outboundPresetHost='';
        preset=bindOutboundPresetController({form:form.querySelector('fieldset'),input:form.elements.fragment,engine,agentId:agent.id,
          api:ctx.api,canReadPeers:ctx.can('client-access.read'),active:()=>ctx.current()&&box.isConnected,
          initialMode:sectionName==='proxy-groups'?'json':object?'auto':'preset',initialObject,onChange:()=>form.dispatchEvent(new Event('input',{bubbles:true})),host});
        const drafts=new Map([['proxy-groups','name: new-group\ntype: select\nproxies: [DIRECT]\n']]);let previous=sectionName;
        const choose=()=>{
          drafts.set(previous,form.elements.fragment.value);previous=form.elements.section.value;
          host.hidden=previous==='proxy-groups';
          if(previous==='proxy-groups')form.elements.fragment.closest('details').open=true;
          form.elements.fragment.value=drafts.get(previous)||'';
          form.elements.fragment.readOnly=previous==='proxy-groups'?false:host.querySelector('[data-outbound-mode]').value!=='json';
          if(previous!=='proxy-groups')preset.refresh();
        };
        form.elements.section?.addEventListener('change',choose);
        if(sectionName==='proxy-groups')host.hidden=true;
      }
    }catch(error){if(ctx.current()&&box.isConnected&&error.name!=='AbortError')throw error;}
  }
  function removeInbound(target, selection) {
    return preparedDialog(ctx, '删除入站', ['入站', '内核', '端口'], local => removeInboundLoaded(local, target, selection), {
      size:'sm', skeleton:'confirm', submit: '删除入站', surface: 'a-workspace-confirm a-confirm-sheet a-danger-confirm', glyph: 'shield',
    });
  }
  async function removeInboundLoaded(ctx, target, selection) {
    if (!await latest(ctx, selection) || !current.config) return;
    const chosen = current, config = chosen.config;
    const fresh = list(current.inbound_rows).find(item => item.target_tag === target.tag && item.port === target.port);
    if (!fresh) throw new Error('入站已变化，请重新选择');
    const displayName = fresh.tag || fresh.target_tag;
    const mutable = xrayMutableAPIServices(engine, config.content);
    const form = ctx.form([
      node('dl',{className:'a-confirm-facts'}, [['入站',displayName],['内核',engine],['端口',fresh.port || fresh.port_spec || '无固定端口']].map(([label,value])=>node('div',{},node('dt',{},label),node('dd',{},value)))),
      mutable.length > 0 && notice(`删除需要关闭 ${mutable.join('、')}，保留日志、统计及其他 API 配置。`),
      intents(),
    ], '删除入站', async values => {
      if (mutable.length && !await ctx.confirm(`关闭 ${mutable.join('、')} 并删除此入站？`, '关闭可修改路由的服务',{tone:'danger',facts:[['入站',displayName],['服务',mutable.join('、')]]})) return;
      if (!await preparing(values.intent)) return;
      requireSelection(chosen);
      const result = await write(`${base}/server-inbounds`, {
        operation: 'delete', disable_mutable_api: mutable.length > 0, original_tag: fresh.target_tag,
        expected_version: config.version, name: config.name, description: config.description,
        intent: values.intent, snapshot_task_id:chosen.snapshot_task_id, input: { tag: fresh.target_tag, port: fresh.port },
      }, box);
      await committed(result, box);
    });
    const box = ctx.dialog('删除入站', form, { wide: false, surface: 'a-workspace-confirm a-confirm-sheet a-danger-confirm', glyph: 'shield' });
    form.querySelector('[type=submit]').classList.add('danger');
    track(form,box);
  }
  function replacementField(object) {
    const choices=list(current.managed_objects).filter(item=>!item.inbound&&item.enabled&&item.tag!==object.tag);
    return field('替代出站','replacement_tag','',{options:[['','保留现有引用；被引用时提示调整'],...choices.map(item=>[item.tag,item.tag])]});
  }
  // Older workspaces return the managed inventory without the row projection.
  // Keep custom records visible and only link actions to explicit server targets.
  function inventoryRows() {
    if (Array.isArray(current.inbound_rows)) return current.inbound_rows;
    const targets=list(current.inbound_targets);
    let source;
    try { source=JSON.parse(current.source_content ?? current.config?.content ?? "{}"); } catch { /* YAML still has the server's managed inventory. */ }
    return list(current.managed_objects).filter(object=>object.inbound).map(object=>{
      const native=list(source?.[object.section]).filter(entry=>entry?.tag===object.tag || entry?.name===object.tag);
      const record=native.length===1?native[0]:{};
      const matches=targets.filter(entry=>entry.tag===object.tag);
      const target=matches.length===1?matches[0]:undefined;
      return {section:object.section,tag:object.tag,target_tag:target?.tag,port:target?.port || record.listen_port || record.port,
        listen:record.listen,protocol_label:object.kind || record.type || record.protocol || '自定义',knownEnabled:object.enabled};
    });
  }
  function rowActions(primary, secondary, title) {
    const options=secondary.filter(Boolean);
    return actions(primary, options.length > 0 && actionMenu(title, options));
  }
  const cellText = (text, className = 'a-ellipsis') => node('span', {className, title:text}, text);
  function draw() {
    deployment.resetPorts(current);
    const selection=current, inbounds=list(current.inbounds), targets=list(current.inbound_targets);
    const managed=list(current.managed_objects);
    const targetsByTagPort = new Map();
    for (const item of targets) {
      const key = `${item.tag}\0${item.port}`;
      if (!targetsByTagPort.has(key)) targetsByTagPort.set(key, item);
    }
    const uniqueInbounds = new Map();
    for (const item of managed) if (item.inbound) {
      const key=`${item.section}\0${item.tag}`;
      uniqueInbounds.set(key, uniqueInbounds.has(key) ? null : item);
    }
    const disabledTags = new Set(list(current.management?.disabled).map(item => `${item.section}\0${item.tag}`));
    const previewChanged = isChangedSnapshot();
    const toggle = object => {
      const action = object.enabled ? '停用' : '启用';
      const title = action + (object.inbound ? '入站' : '出站');
      return button(action, () => preparedDialog(ctx, title, [object.inbound ? '入站标签' : '出站名称', '替代出站'], async local => {
        if (!await latest(local, selection)) return;
        const fresh = list(current.managed_objects).find(item => item.section === object.section && item.tag === object.tag);
        if (!fresh || fresh.enabled !== object.enabled) throw new Error('配置状态已变化，请重新选择');
        const disabled = list(current.management?.disabled).filter(item => item.section !== object.section || item.tag !== object.tag);
        const expectedVersion = current.config.version;
        if (object.enabled) disabled.push({section:object.section, tag:object.tag});
        const form = ctx.form([muted(`${action} ${object.tag}`), object.enabled && !object.inbound && replacementField(object), intents()],
          '保存并部署', async values => {
            if (!await preparing(values.intent)) return;
            const result = await write(`${base}/management`, {version:expectedVersion, disabled, intent:values.intent,
              outbound_tag:object.tag, replacement_tag:values.replacement_tag || ''}, box, 'PUT');
            await committed(result, box);
          });
        const box = local.dialog(title, form); track(form, box);
      }, {size:'md', skeleton:'confirm'}));
    };
    const controls=writable&&button('添加入站',()=>inboundEdit(null,'add'),{tone:'primary', glyph:'plus'});
    const status=deployment.element;
    const inventory = inventoryRows();
    const outboundObjects=managed.filter(item=>!item.inbound);
    let enabledInbounds = 0;
    const rows=inventory.map(row=>{
      const input=inbounds[row.projection_index];
      const target=row.target_tag&&targetsByTagPort.get(`${row.target_tag}\0${row.port}`);
      const object=row.target_tag&&uniqueInbounds.get(`${row.section}\0${row.target_tag}`);
      const protocol=input&&!input.source_only&&current.protocols.find(item=>item.key===input.protocol);
      const saved=!current.snapshot_task_id;
      const enabled = previewChanged ? undefined : object?.enabled ?? row.knownEnabled ?? !disabledTags.has(`${row.section}\0${row.tag}`);
      if (enabled) enabledInbounds++;
      const canExport = ctx.can('client-access.read') && row.client_export && input;
      const port = row.port || cellText(row.port_spec || '无固定端口', 'a-ellipsis a-live-port-spec');
      return [port, cellText(row.tag || '—'),
        cellText([row.listen, row.network?.toUpperCase()].filter(Boolean).join(' · ') || '—'),
        cellText(protocol?.name || row.protocol_label || '自定义'),
        deployment.inboundState(row.port || row.port_spec, enabled), rowActions([
        writable && button('修改', () => row.preset_editable && protocol ? inboundEdit(row,'modify',selection) : files(selection)),
        canExport && button('复制连接', event => void ctx.mutate(event.currentTarget, () => copyInbound(input, selection))),
        writable && target && ['xray','sing-box','mihomo'].includes(engine) && button('出站',()=>{
          let binding='';try{requireSelection(selection);binding=outboundBinding(target);}catch(error){ctx.announce(error.message,'error');return;}
          const choices = actions(['add','bind','modify','delete'].map((operation,index)=>button(['添加并绑定','绑定已有出站','修改绑定出站','删除绑定出站'][index],()=>{chooser.close();void outbound(target,operation,selection);},{tone:operation==='delete'?'danger':'',disabled:['modify','delete'].includes(operation)&&!outboundObjects.some(item=>item.tag===binding)})));
          choices.classList.add('a-outbound-chooser');
          const chooser=ctx.dialog(`${target.tag} · 出站操作`,choices);
        }),
        writable && saved && target && object && toggle(object),
      ], [
        saved && target && ctx.can('agent-config.read') && button('访问限制', () => restrictions(target,selection)),
        canExport && input.protocol === 'wireguard' && button('查看 WireGuard 配置', () => wireGuardExport(input,selection)),
        writable && saved && target && engine === 'ss-rust' && button('端口配置项', () => commonEditor(target,selection)),
        writable && row.target_tag && button('删除', () => removeInbound({tag:row.target_tag,port:row.port},selection), {tone:'danger'}),
      ],`入站操作 · ${row.tag||row.port||'无固定端口'}`)];
    });
    // Keep each projection's live controls distinct across pages, including rows without a tag.
    const portTable=table(inboundColumns, rows, {label:'入站配置', portList:true, rowKey:(_,index)=>String(index), inlineActions:true,
      columnWidths:['7%','17%','13%','auto','17%','auto']});
    const inboundCount = `${rows.length} 条规则${current.snapshot_task_id ? ' · 读取的节点配置' : ` · ${enabledInbounds} 启用`}`;
    const inboundSection=section('入站配置',portTable,controls,inboundCount);
    inboundSection.classList.add('a-inbound-inventory');
    inboundSection.querySelector('.a-card-head > div').append(status);
    let outboundSection;
    if (['xray','sing-box','mihomo'].includes(engine)) {
      const bindings = new Map();
      for (const inbound of targets) {
        const tag = current.outbound_bindings?.[inbound.tag];
        if (!tag) continue;
        const group = bindings.get(tag) || [];
        group.push(inbound);
        bindings.set(tag, group);
      }
      const outboundRows = outboundObjects.map(object => {
        const references = (bindings.get(object.tag) || []).map(inbound => {
          const fallbacks = list(current.outbound_fallbacks?.[inbound.tag]);
          return node('span', {className:'a-outbound-binding', title:fallbacks.length ? [object.tag, ...fallbacks].join(' → ') : inbound.tag},
            node('span',{}, inbound.tag), fallbacks.length > 0 && muted([object.tag, ...fallbacks].join(' → ')),
            writable && ['mihomo','xray'].includes(engine) && button('回落', () => outbound(inbound,'bind',selection), {'aria-label':inbound.tag + ' · 回落顺序'}));
        });
        const bindingsCell = references.length ? node('div', {className:'a-live-bindings'},
          references.flatMap((reference, index) => index ? [' · ', reference] : [reference])) : muted('未绑定入站');
        return [node('strong', {className:'a-ellipsis', title:object.tag}, object.tag),
          node('code', {className:'a-live-type', title:object.kind || object.section}, object.kind || object.section), bindingsCell,
          statusBadge(object.enabled ? '启用' : '已停用',object.enabled ? 'ok' : ''),
          writable ? actions(button('修改', () => outboundObject(object)), toggle(object),
            button('删除', () => outboundObject(object,'delete'), {tone:'danger'})) : '—'];
      });
      outboundSection = section('出站配置', table(outboundColumns, outboundRows, {label:'出站配置', inlineActions:true,
        columnWidths:['16%','12%','auto','17%','auto']}),
        writable && button('添加出站', () => outboundObject(null,'add'), {glyph:'plus'}), `${outboundRows.length} 个出站目标`);
      outboundSection.classList.add('a-outbound-inventory');
    }
    surface.replaceChildren(...[receipt,inboundSection,outboundSection].filter(Boolean));
  }
  surface.commonFields = writable && button('通用配置项', () => commonEditor());
  draw();
  const url = new URL(location.href);
  const [route, query] = url.hash.split('?');
  const params = new URLSearchParams(query);
  if (route === '#live-config' && params.has('inbound') && params.get('agent') === agent.id && params.get('engine') === engine) {
    const tag = params.get('inbound'), port = params.get('port');
    const instance = params.get('instance');
    params.delete('inbound'); params.delete('port'); params.delete('instance');
    history.replaceState(history.state, '', route + '?' + params);
    const matches = inventoryRows().filter(row => row.target_tag === tag && String(row.port) === port);
    if (writable && (!instance || instance === agent.shared_allocation?.id || instance === agent.runtime?.[engine]?.instance?.id) && matches.length === 1) {
      const row = matches[0];
      if (row.preset_editable) inboundEdit(row,'modify',current);
      else inboundSource({tag:row.target_tag,port:row.port},null,current);
    } else ctx.announce('此入站已变化或当前账号无法编辑。','error');
  }
  return surface;
}

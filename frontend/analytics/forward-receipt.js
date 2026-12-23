import { button, muted, node, pathID, statusBadge } from './ui.js';
import { nodeName } from './node-region.js';
import { requestID } from './request-id.js';
import { beginRead } from './loading.js';
import { createPoller } from '../modules/poller.js';

const root = '/port-forward-chains';
const states = {pending:'等待中', running:'部署中', succeeded:'已生效', failed:'部署失败', canceled:'未部署'};
const stopped = step => step.status === 'failed' || step.status === 'canceled';
const pending = step => step.status === 'pending' || step.status === 'running';
const join = (...fields) => fields.filter(Boolean).join(' · ');

// Keep the preview and the immutable operation ID together. A lost POST
// response is recovered by ID, not by creating a second set of listeners.
export function previewForwardChain(ctx, {screen, draft, result, beforeSubmit, peers, back, close, accepted, recheckDraft}) {
  const submission = {draft, plan_id:result.plan_id, operation_id:`fwd_${requestID().slice(0,16)}`};
  const path = `${root}/${pathID(submission.operation_id)}`;
  const canRead = ctx.can('tasks.read');
  const summary = node('strong', {role:'status'});
  const rows = node('div', {className:'a-forward-changes'});
  const panel = node('section', {className:'a-forward-impact'},summary,
    muted(`${draft.network.toUpperCase().replace(',', ' + ')} · 下游生效后再部署上一跳。`),rows);
  const parties = new Map(peers.map(peer => [peer.id, peer]));
  const entries = [...result.changes.map(change => change.node), ...result.references.map(ref => ref.target)];
  const peer = entry => nodeName(ctx, parties.get(entry.agent_id) || {id:entry.agent_id}, peers);
  const statuses = [];
  let receipt, checking = false, lastView, dismissCooldown;
  let watching = false, failures = 0, retryAt = 0, deadline = 0, attempts = 0;
  const poller = createPoller({
    run:() => refresh(false),
    isActive:() => watching && ctx.current() && !document.hidden && attempts < 60 && Date.now() < deadline,
    delay:() => {
      const backoff = failures ? Math.min(16000, 2000 * 2 ** (failures - 1)) : 2000;
      return Math.max(backoff, retryAt - Date.now());
    },
    coalesce:false,
  });
  function watch(active) {
    // A server cooldown outside this budget requires a later manual read.
    // Do not wake early at the deadline or let a visibility event bypass it.
    watching = active && canRead && retryAt < deadline;
    if (watching) poller.start();
    else poller.stop();
  }
  function restartBudget() {
    attempts = failures = retryAt = 0;
    deadline = Date.now() + 120000;
  }
  function visibilityChanged() {
    if (!watching) return;
    if (document.hidden) poller.stop();
    else if (Date.now() < retryAt) poller.start();
    else if (Date.now() >= deadline) void refresh(false); // Reconcile once, without extending the budget.
    else void poller.trigger();
  }
  const save = button('保存并部署', event => void ctx.mutate(event.currentTarget, submit), {tone:'primary'});
  const check = button('查看进度', () => void refresh(true));
  const leave = button('关闭', close);
  const retry = button('继续部署', event => void ctx.mutate(event.currentTarget, resume), {tone:'primary'});
  const column = node('span',{},'本次变更');
  rows.append(node('div',{className:'a-forward-columns'},
    ['节点 / 实例','入站 / 端口','转发至'].map(label => node('span',{},label)),column));
  entries.forEach((item, index) => {
    const change = result.changes[index];
    const reference = result.references[index - result.changes.length];
    const next = entries[index + 1];
    const status = statusBadge(change ? '新增转发' : '仅引用', '');
    status.classList.add('a-forward-status');
    if (change) statuses.push(status);
    const destination = next ? [peer(next), change?.target_port || result.references[index + 1 - result.changes.length].port]
      : change ? [change.target_address,change.target_port] : [join(reference.protocol_name,reference.transport,`对外端口 ${reference.port}`)];
    rows.append(node('div',{className:'a-forward-change'},
      node('div', {className:'a-forward-owner'},peer(item),muted(join(item.engine, item.instance_id ? '共享实例' : '主实例'))),
      node('span', {className:'a-forward-inbound'}, node('span',{className:'a-forward-engine'},join(item.engine,item.instance_id && '共享')+' · '),join(item.tag,item.port)),
      node('div', {className:'a-forward-next'}, change && muted('转发至'),destination),status));
  });
  summary.textContent = `新增 ${result.changes.length} 条转发` + (result.references.length ? `，引用 ${result.references.length} 个已有入站` : '');
  const edit = button('返回编辑', () => { dispose(); back(); });
  screen('preview','确认变更',[panel],[edit,save]);
  function dispose() {
    watch(false);
    document.removeEventListener('visibilitychange', visibilityChanged);
    ctx.signal.removeEventListener('abort', dispose);
  }
  document.addEventListener('visibilitychange', visibilityChanged);
  ctx.signal.addEventListener('abort', dispose, {once:true});

  function render(value) {
    if (!ctx.current()) return;
    if (value.operation_id !== submission.operation_id || value.steps.length !== draft.nodes.length ||
        value.steps.some((s,i) => s.agent_id !== draft.nodes[i].agent_id || s.engine !== draft.nodes[i].engine ||
          s.instance_id !== draft.nodes[i].instance_id || s.port !== draft.nodes[i].port || s.tag !== draft.nodes[i].tag)) {
      throw new Error('回执与所提交的链路不一致，请核对任务。');
    }
    const initial = !receipt;
    failures = retryAt = 0;
    receipt = value;
    if (initial) accepted(value.steps[0]);
    const running = value.steps.some(pending);
    const succeeded = value.steps.filter(step => step.status === 'succeeded').length;
    const failed = value.steps.filter(step => step.status === 'failed').length;
    const done = succeeded === value.steps.length;
    const view = running ? 'waiting' : done ? 'finish' : 'failed';
    column.textContent = '部署状态';
    for (const [index, step] of value.steps.entries()) {
      const status = statuses[index];
      status.textContent = states[step.status] || '回执待核实';
      status.classList.toggle('ok', step.status === 'succeeded');
      status.classList.toggle('bad', step.status === 'failed');
      status.classList.toggle('warn', pending(step));
    }
    summary.textContent = running ? canRead ? `已受理，${succeeded} 台已生效` : '已受理，当前账号无任务读取权限'
      : done ? `${succeeded} 台均已生效` : `${succeeded} 台已生效，${failed} 台失败，${value.steps.length-succeeded-failed} 台未部署`;
    if (lastView !== view) {
      lastView = view;
      const controls = done ? [button('完成',close,{tone:'primary'})] : [leave];
      if (!running && !done && value.steps.some(stopped)) {
        retry.disabled = false;
        controls.push(retry);
      }
      if (running && canRead) controls.push(check);
      screen(view, running ? '部署进度' : '部署结果',[panel],controls);
    }
    watch(running);
  }
  function announceCooldown() {
    const seconds = Math.max(1, Math.ceil((retryAt - Date.now()) / 1000));
    dismissCooldown?.();
    dismissCooldown = ctx.announce(`请在 ${seconds} 秒后再试`, 'warn');
  }
  async function refresh(manual) {
    if (checking || !ctx.current()) return;
    if (Date.now() < retryAt) {
      if (manual) announceCooldown();
      return;
    }
    dismissCooldown?.();
    if (manual) {
      poller.stop();
      restartBudget();
    } else attempts++;
    checking = check.disabled = true;
    const finish = beginRead(ctx,'部署进度',summary,{background:!manual});
    let responseReceived = false;
    try {
      const value = await ctx.api(path);
      responseReceived = true;
      render(value);
    } catch (error) {
      if (!ctx.current()) return;
      if (error.status === 403 || error.status === 401) { dispose(); close(); return; }
      if (!receipt && error.status === 404) {
        watch(false);
        save.disabled = false;
        summary.textContent = `新增 ${draft.nodes.length} 条转发，引用 ${result.references.length} 个已有入站`;
        screen('preview','确认变更',[panel],[edit,save]);
        ctx.announce('尚未查到回执，重新提交将沿用原操作标识。');
        return;
      }
      const transient = !responseReceived && (!error.status || error.status === 408 || error.status === 429 || error.status >= 500);
      if (transient) {
        failures++;
        retryAt = error.retryAt || 0;
      }
      watch(transient && (!receipt || receipt.steps.some(pending)));
      if (transient && retryAt >= deadline) announceCooldown();
      else if (!transient || manual || failures === 1) ctx.announce(`回执待核实。${error.message}`, 'error');
    } finally {
      checking = check.disabled = false;
      finish();
    }
  }
  async function submit() {
    edit.disabled = true;
    try {
      await beforeSubmit();
      if (!ctx.current()) return;
      let value;
      try {
        value = await ctx.api(root,{method:'POST',body:submission});
      } catch (error) {
        if (!ctx.current()) return;
        if (error.status === 409 && recheckDraft) {
          dispose();
          await recheckDraft();
          return;
        }
        if (error.status && error.status < 500 && error.status !== 408) throw error;
        if (!canRead) throw new Error('提交结果待核实。再次提交将使用原操作标识。');
        summary.textContent = '正在核对提交结果';
        screen('waiting','部署进度',[panel],[leave,check]);
        await refresh(true);
        return;
      }
      restartBudget();
      render(value);
    } finally { edit.disabled = false; }
  }
  async function resume() {
    const failed = receipt.steps.findLast(stopped);
    restartBudget();
    try {
      render(await ctx.api(`${path}/retry`, {method:'POST',body:{failed_task_id:failed.task_id}}));
    } catch (error) {
      if (!ctx.current()) return;
      if (canRead) await refresh(true);
      if (!receipt.steps.some(stopped)) return;
      throw error;
    }
  }
}

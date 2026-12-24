import {nodeName} from './node-region.js';
import { beginRead, dialogContext } from "./loading.js";
import { observationTable } from "./observability-table.js";
import { connectionSourceLabel, connectionSourceDetail } from "../modules/client-connection-model.js";
import { redactDiagnostic } from "../modules/errors.js";
import { formatDate } from "./appearance.js";
import { node, button, actions, stack, badge, statusBadge, muted } from "./ui.js";

// The directory reports one source per node, instance and core. The trigger
// counts instances, while the dialog keeps every core's delivery state visible.
export function sourceStatus(ctx) {
  const scope = badge(""), policy = muted("");
  const view = observationTable(["节点 / 实例", "采集状态", "最近日志", "采集通道 / 说明"], "日志采集来源", "data-log-source", { keepHeader: true });
  view.root.classList.add("nm-list", "a-log-source-list");
  const trigger = button("来源采集状态", open, { "aria-haspopup": "dialog", "data-source-status": "", "data-log-source-status": "" });
  const content = stack(node("div", {className:"a-log-dialog-content"}, view.root), actions(policy, button("关闭", () => dialog.close())));
  let dialog, rows = [], placeholder = "", signature, finish;
  function updateContext(context) {
    if (scope.textContent !== context.scope) scope.textContent = context.scope;
    if (policy.textContent !== context.policy) policy.textContent = context.policy;
  }
  function render() {
    view.update(rows, row => [
      stack(nodeName(ctx, {id:row.agentID, name:row.agentName}), muted(row.engine + " · " + row.instance)),
      statusBadge(row.state, row.tone), row.lastSeen === "—" ? "尚无日志" : row.lastSeen,
      stack(row.transport || (!row.detail && "—"), row.detail && muted(row.detail)),
    ], placeholder, row => JSON.stringify([row.agentID, row.instanceID, row.engine]), undefined, false, !placeholder);
  }
  function open() {
    if (dialog?.open) return;
    render();
    dialog = ctx.dialog("来源采集状态", content, { subject:scope, surface:"a-log-source-dialog", wide:true });
    dialog.dataset.logSources = "";
    if (!placeholder) finish = beginRead(dialogContext(ctx, dialog), '来源状态', view.root);
  }
  ctx.signal.addEventListener("abort", () => dialog?.close(), {once:true});
  return {
    trigger,
    pending(context) {
      updateContext(context);
    },
    unavailable(context, { retain = true } = {}) {
      updateContext(context);
      const revoked = !retain && rows.length > 0;
      if (revoked) rows = [];
      if (!revoked && trigger.textContent === "来源采集状态 · 读取失败") return;
      finish?.();
      signature = undefined; placeholder = "来源状态读取失败，请刷新重试";
      trigger.textContent = "来源采集状态 · 读取失败"; trigger.dataset.tone = "bad";
      if (dialog?.open) render();
    },
    update(items, {scope:scopeText, policy:retention}) {
      const next = JSON.stringify([items, scopeText, retention]);
      if (signature === next) return;
      finish?.();
      signature = next; rows = items; placeholder = "当前范围没有获授权的采集来源";
      updateContext({scope:scopeText, policy:retention});
      const instances = new Map();
      for (const item of items) {
        const id = JSON.stringify([item.agentID, item.instanceID]);
        const severity = item.tone === "bad" ? 3 : item.attention ? 2 : item.tone === "ok" ? 0 : 1;
        instances.set(id, Math.max(instances.get(id) || 0, severity));
      }
      const states = [...instances.values()], attention = states.filter(severity => severity >= 2).length;
      const waiting = states.filter(severity => severity === 1).length;
      const tone = states.includes(3) ? "bad" : attention ? "warn" : waiting || !states.length ? "pending" : "ok";
      if (trigger.dataset.tone !== tone) trigger.dataset.tone = tone;
      const label = attention ? attention + " 实例需关注" : waiting ? waiting + " 实例待采集" : states.length ? states.length + " 实例正常" : "暂无实例";
      const text = "来源采集状态 · " + label;
      if (trigger.textContent !== text) trigger.textContent = text;
      if (dialog?.open) render();
    },
  };
}

// A connection source is one node's collection window across the selected cores.
export function connectionSources(ctx) {
  const scope = badge(""), counts = muted("");
  const view = observationTable(["节点", "采集状态", "最近同步时间", "诊断说明"], "客户端连接采集状态", "data-source-group", { keepHeader: true });
  view.root.classList.add("nm-list", "a-source-list");
  const text = node("span", {}, "来源采集状态");
  const trigger = button(text, open, { "aria-haspopup": "dialog", "data-source-status": "", "data-connection-source-status": "" });
  const content = stack(view.root, actions(counts, button("关闭", () => dialog.close())));
  let dialog, rows = [];
  function render() {
    view.update(rows, row => [nodeName(ctx, row.agent), statusBadge(row.state, row.tone),
      row.updatedAt ? formatDate(row.updatedAt) : "尚无记录", row.detail], "当前范围没有获授权的采集节点", row => row.agent.id);
  }
  function open() {
    if (dialog?.open || trigger.disabled) return;
    render();
    dialog = ctx.dialog("来源采集状态", content, { subject: scope, surface: "a-connection-sources-dialog", wide: true });
    dialog.dataset.connectionSources = "";
  }
  ctx.signal.addEventListener("abort", () => dialog?.close(), { once: true });
  return { trigger, update(sources, sourceAgent, range) {
    trigger.disabled = !sources;
    if (!sources) {
      dialog?.close(); rows = []; text.textContent = "来源采集状态"; delete trigger.dataset.tone; return 0;
    }
    rows = sources.map(source => {
      const agent = sourceAgent(source.agent_id, source.agent_name);
      const offline = agent.status === "offline";
      const normal = !offline && source.status === "ok" && !source.truncated && Boolean(source.updated_at);
      const state = offline ? "节点离线" : source.truncated ? "日志窗口截断" : normal ? "正常" : connectionSourceLabel(source);
      const detail = source.detail || (offline ? "等待节点恢复上报" : source.truncated ? "当前日志窗口仅覆盖部分记录" :
        normal ? "—" : connectionSourceDetail(source));
      return { agent, state, tone: normal ? "ok" : offline || source.status === "unavailable" ? "bad" : "warn",
        updatedAt: source.updated_at, detail: redactDiagnostic(detail) };
    });
    const attention = rows.filter(row => row.tone !== "ok").length;
    text.textContent = attention ? "来源采集状态 · " + attention + " 节点需关注" : "来源采集状态";
    trigger.dataset.tone = attention ? "warn" : rows.length ? "ok" : "empty";
    scope.textContent = range;
    counts.textContent = "共 " + rows.length + " 个节点 · 正常 " + (rows.length - attention) + " · 需关注 " + attention;
    if (dialog?.open) render();
    return attention;
  }};
}

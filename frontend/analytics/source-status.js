import {nodeName, nodeDialogContext} from './node-region.js';
import { observationTable } from "./observability-table.js";
import { connectionSourceLabel, connectionSourceDetail } from "../modules/client-connection-model.js";
import { redactDiagnostic } from "../modules/errors.js";
import { formatDate } from "./appearance.js";
import { patch } from "./live-dom.js";
import { node, button, actions, stack, section, table, badge, muted, empty } from "./ui.js";

// Both observation pages use the same scoped, stable status dialog.
export function sourceStatus(ctx, { marker, lastSeenLabel = "最近更新", lastSeenEmpty = "尚无记录" }) {
  const content = stack(), groups = node("div", { className: "a-stack" }), scope = muted("");
  const totals = actions(), footer = muted("");
  content.append(scope, totals, groups, footer);
  let dialog, signature = "", rendered = "", latest, failed = false;
  const expanded = new Map();
  const trigger = button("来源采集状态", () => {
    if (dialog?.open) return;
    if (!latest) {
      groups.replaceChildren(empty(failed ? "来源状态读取失败，请刷新重试" : "正在读取来源状态…"));
      dialog = ctx.dialog("来源采集状态", content);
      dialog.setAttribute(marker, "");
      return;
    }
    render();
    dialog = ctx.dialog("来源采集状态", content);
    dialog.setAttribute(marker, "");
  }, { "aria-haspopup": "dialog", "data-source-status": "" });
  ctx.signal.addEventListener("abort", () => dialog?.close(), { once: true });
  function render() {
    if (!latest || rendered === signature) return;
    rendered = signature;
    const { items, scopeText, policy, attention } = latest;
    scope.textContent = scopeText; footer.textContent = policy; footer.hidden = !policy;
    patch(totals, actions(badge(`来源 ${items.length}`), attention > 0 && badge(`需关注 ${attention}`, "warn")));
    const grouped = new Map();
    for (const item of items) {
      const key = JSON.stringify([item.agentID, item.instanceID || ""]);
      if (!grouped.has(key)) grouped.set(key, []);
      grouped.get(key).push(item);
    }
    for (const key of expanded.keys()) if (!grouped.has(key)) expanded.delete(key);
    const fresh = node("div", { className: "a-stack" }, [...grouped].map(([key, rows], index) => {
      const first = rows[0], agent = {id:first.agentID, name:first.agentName || first.agentID}, failed = rows.filter(row => row.attention).length;
      if (!expanded.has(key)) expanded.set(key, Boolean(failed || !attention && index === 0));
      const body = node("div", { "data-source-body": "", hidden: !expanded.get(key) }, table(["采集范围", "采集状态"], rows.map(row => [
          row.engine,
          stack(actions(badge(row.state, row.tone), row.detail && button("详情", () => {
            const detail = nodeDialogContext(ctx,agent).dialog(row.engine, stack(first.instance && muted(first.instance), muted(row.state), row.transport && muted(row.transport), muted(row.detail)));
            dialog.addEventListener("close", () => detail.close(), { once: true });
          })), row.transport && muted(row.transport), muted(`${lastSeenLabel} · ${row.lastSeen || lastSeenEmpty}`)),
        ]), { paginate: 0, motion: false, rowKey: row => row[0], label: `${first.agentName}采集状态` }));
      const toggle = button(expanded.get(key) ? "收起" : "展开", event => {
        const open = !expanded.get(key); expanded.set(key, open);
        event.currentTarget.closest('[data-source-group]').querySelector('[data-source-body]').hidden = !open;
        event.currentTarget.textContent = open ? "收起" : "展开";
        event.currentTarget.setAttribute("aria-expanded", String(open));
      }, { "aria-expanded": String(expanded.get(key)), "data-source-expand": "" });
      const group = section(nodeName(ctx,agent), body, actions(
        failed ? badge(`${failed} 项需关注`, "warn") : muted(`${rows.length} 个来源`), toggle), first.instance);
      group.dataset.refreshKey = key; group.dataset.sourceGroup = "";
      return group;
    }));
    if (!items.length) fresh.append(empty("当前范围没有获授权的采集来源"));
    patch(groups, fresh);
  }
  return {
    trigger,
    unavailable() {
      if (failed) return;
      scope.textContent = ""; totals.replaceChildren(); footer.hidden = true;
      failed = true; latest = null; signature = rendered = "";
      trigger.textContent = "来源采集状态 · 读取失败";
      groups.replaceChildren(empty("来源状态读取失败，请刷新重试"));
    },
    update(items, { scope: scopeText = "", policy = "" } = {}) {
      const next = JSON.stringify([items, scopeText, policy]);
      if (next === signature) return;
      signature = next;
      const attention = items.filter(item => item.attention).length;
      failed = false; latest = { items, scopeText, policy, attention };
      trigger.textContent = attention ? `来源采集状态 · ${attention} 项需关注` : "来源采集状态";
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
    view.update(rows, row => [nodeName(ctx, row.agent), badge(row.state, row.tone),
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

import { createPoller } from "../modules/poller.js";
import { taskDetail } from "./operations.js";
import { node, actions, badge, muted, notice } from "./ui.js";

const labels = {pending:"待部署", deploying:"部署中", failed:"部署失败", canceled:"部署已取消", applied:"已部署", unknown:"部署结果待确认"};
const sameRevision = (left, right) => (left?.id || "") === (right?.id || "") && (left?.version || 0) === (right?.version || 0);

// The rows and receipt must describe the same projection, even while another
// source revision is being saved or the operator is inspecting a node snapshot.
export function deploymentStatus(ctx, { base, getConfig, isPreview, agent, engine, matchesInstance, onWorkspace }) {
  const state = badge(""), service = badge(""), feedback = notice("");
  const configState = actions(muted("配置部署"), state);
  const element = node("div", {className:"a-actions", "data-deployment-status":""},
    configState, actions(muted("内核运行"), service));
  feedback.hidden = true;
  const ports = new Set();
  let latest = {}, rowsConfig, currentRows;
  function paintPort({control, normal, target}) {
    const current = currentRows;
    const result = current ? latest.state : "unknown";
    const progress = result === "deploying" && latest.task_status === "pending" ? "等待执行" : labels[result] || "尚未部署";
    const label = [current && target, result !== "applied" && progress].filter(Boolean).join(" · ") || "—";
    const actionable = result === "failed" && Boolean(latest.task_id) && Boolean(control);
    if (control) {
      if (actionable && control.textContent !== label) control.textContent = label;
      control.hidden = !actionable;
    }
    normal.hidden = actionable;
    if (normal.textContent !== label) normal.textContent = label;
    normal.className = result === "applied" ? "a-badge" : result === "failed" ? "a-badge bad" : "a-badge warn";
  }
  function failure(portLabel) {
    const config = rowsConfig, taskID = latest.task_id, shareID = agent.shared_allocation?.id || "";
    return taskDetail(ctx, taskID, {title:`${portLabel} · 部署失败`, targetAgent:agent,
      matchesTask:task => !isPreview() && sameRevision(config, getConfig()) && latest.state === "failed" && latest.task_id === taskID &&
        task.id === taskID && task.status === "failed" && task.action === "deploy" && task.agent_id === agent.id && task.engine === engine &&
        task.config_id === config?.id && task.config_version === config?.version &&
        Boolean(task.shared_instance) === Boolean(shareID) && (task.shared_traffic_id || "") === shareID});
  }
  function paint(value = {}) {
    const previous = latest, previouslyCurrent = currentRows;
    currentRows = sameRevision(rowsConfig, getConfig());
    latest = isPreview() ? {...value, state:"pending", task_id:undefined, task_status:undefined} : value;
    const label = labels[latest.state] || "尚未部署";
    const taskLabel = {pending:"等待执行", running:"执行中"}[latest.task_status];
    const next = taskLabel ? `${label} · ${taskLabel}` : label;
    if (state.textContent !== next) state.textContent = next;
    state.className = `a-badge${latest.state === "applied" ? " ok" : latest.state === "failed" ? " bad" : latest.state ? " warn" : ""}`;
    const running = {active:"运行中", inactive:"已停止", failed:"服务异常"}[value.service_status] || "状态未知";
    if (service.textContent !== running) service.textContent = running;
    service.className = `a-badge${value.service_status === "active" ? " ok" : value.service_status === "failed" ? " bad" : ""}`;
    configState.hidden = ports.size > 0 || latest.state === "applied";
    if (previouslyCurrent !== currentRows || previous.state !== latest.state || previous.task_status !== latest.task_status || previous.task_id !== latest.task_id)
      ports.forEach(paintPort);
  }
  const poller = createPoller({
    isActive: ctx.current, delay: () => 3000,
    async run() {
      if (document.hidden) return;
      const config = getConfig();
      try {
        const fresh = await ctx.api(`${base}/workspace?view=deployment`);
        if (!ctx.current() || config !== getConfig()) return;
        if (!matchesInstance(fresh.agent)) {
          paint({state:"unknown"});
          feedback.textContent = "实例已变化，请重新读取后核对部署状态。";
          feedback.hidden = false;
          return;
        }
        onWorkspace(fresh);
        if (!sameRevision(fresh.config, config)) {
          paint({state:"unknown", service_status:fresh.deployment?.service_status});
          feedback.textContent = "配置已由其他操作更新，请保存或重新读取后核对部署状态。";
          feedback.hidden = false;
          return;
        }
        paint(fresh.deployment);
        feedback.hidden = true;
      } catch (error) {
        if (!ctx.current() || config !== getConfig() || error.name === "AbortError") return;
        if ([401,403,404].includes(error.status)) {
          paint({state:"unknown"});
          feedback.textContent = "当前配置不可读取，请重新核对部署状态。";
        } else {
          feedback.textContent = `部署状态更新失败，保留上次结果，稍后重试。${error.message}`;
        }
        feedback.hidden = false;
      }
    },
  });
  ctx.signal.addEventListener("abort", () => poller.stop(), { once: true });
  poller.start();
  return {
    element, feedback,
    configChanged() {
      if (!sameRevision(rowsConfig, getConfig())) paint({state:"unknown"});
    },
    resetPorts(workspace) {
      ports.clear();
      rowsConfig = workspace.config;
      feedback.hidden = true;
      paint(workspace.deployment);
    },
    inboundState(port, enabled) {
      const target = enabled === true ? "启用" : enabled === false ? "停用" : "";
      const portLabel = port ? `端口 ${port}` : "无固定端口";
      const normal = badge("");
      const control = ctx.can("tasks.read") ? node("button", {
        type:"button", className:"a-badge bad", onclick:() => failure(portLabel), "aria-label":[portLabel, target, "部署失败，查看原因"].filter(Boolean).join(" · "),
      }) : null;
      const entry = {control, normal, target};
      ports.add(entry);
      configState.hidden = true;
      paintPort(entry);
      return actions(normal, control);
    },
  };
}

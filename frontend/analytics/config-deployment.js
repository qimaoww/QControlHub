import { createPoller } from "../modules/poller.js";
import { taskDetail } from "./operations.js";
import { node, actions, statusBadge, muted, notice } from "./ui.js";

const labels = {pending:"待部署", deploying:"部署中", failed:"部署失败", canceled:"部署已取消", applied:"已部署", unknown:"部署结果待确认"};
const sameRevision = (left, right) => (left?.id || "") === (right?.id || "") && (left?.version || 0) === (right?.version || 0);

// The rows and receipt must describe the same projection, even while another
// source revision is being saved or the operator is inspecting a node snapshot.
export function deploymentStatus(ctx, { base, getConfig, isPreview, agent, engine, service, matchesInstance, onWorkspace }) {
  const state = statusBadge(""), feedback = notice("");
  feedback.classList.add("a-refresh-feedback");
  const configState = actions(muted("配置部署"), state);
  const element = node("div", {className:"a-actions", "data-deployment-status":""}, configState);
  feedback.hidden = true;
  const ports = new Set();
  let latest = {}, rowsConfig, currentRows;
  function paintPort({control, normal, target, separator}) {
    const result = currentRows ? latest.state : "unknown";
    const progress = result === "deploying" && latest.task_status === "pending" ? "等待执行" : labels[result] || "尚未部署";
    const failed = result === "failed";
    const actionable = failed && Boolean(latest.task_id) && Boolean(control);
    const showProgress = result !== "applied";
    target?.toggleAttribute("hidden", !currentRows);
    separator.toggleAttribute("hidden", !target || !currentRows || !showProgress);
    control?.toggleAttribute("hidden", !actionable);
    normal.toggleAttribute("hidden", actionable || !showProgress);
    if (normal.textContent !== progress) normal.textContent = progress;
    normal.classList.toggle("bad", failed);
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
    state.classList.toggle("ok", latest.state === "applied");
    state.classList.toggle("bad", latest.state === "failed");
    state.classList.toggle("warn", Boolean(latest.state) && !["applied", "failed"].includes(latest.state));
    const runtime = agent.runtime?.[engine];
    const serviceStatus = agent.status === "online" ? value.service_status || runtime?.service_status : "";
    const running = {active:"内核运行中", inactive:"内核已停止", failed:"内核异常", activating:"内核启动中", deactivating:"内核停止中"}[serviceStatus]
      || (runtime?.installed === false ? "内核未安装" : "内核状态未知");
    if (service.textContent !== running) service.textContent = running;
    service.classList.toggle("ok", serviceStatus === "active");
    service.classList.toggle("bad", serviceStatus === "failed");
    element.toggleAttribute("hidden", ports.size > 0 || latest.state === "applied");
    if (previouslyCurrent !== currentRows || previous.state !== latest.state || previous.task_status !== latest.task_status || previous.task_id !== latest.task_id)
      ports.forEach(paintPort);
  }
  function report(message = "") {
    if (feedback.textContent !== message) feedback.textContent = message;
    feedback.toggleAttribute("hidden", !message);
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
          report("实例已变化，请重新读取后核对部署状态。");
          return;
        }
        onWorkspace(fresh);
        if (!sameRevision(fresh.config, config)) {
          paint({state:"unknown", service_status:fresh.deployment?.service_status});
          report("配置已由其他操作更新，请保存或重新读取后核对部署状态。");
          return;
        }
        paint(fresh.deployment);
        report();
      } catch (error) {
        if (!ctx.current() || config !== getConfig() || error.name === "AbortError") return;
        if ([401,403,404].includes(error.status)) {
          paint({state:"unknown"});
          report("当前配置不可读取，请重新核对部署状态。");
        } else {
          report(`部署状态更新失败，保留上次结果，稍后重试。${error.message}`);
        }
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
      report();
      paint(workspace.deployment);
    },
    inboundState(port, enabled) {
      const label = enabled === true ? "启用" : enabled === false ? "已停用" : "";
      const portLabel = port ? `端口 ${port}` : "无固定端口";
      const target = label ? statusBadge(label, enabled ? "ok" : "") : null;
      const separator = node("span", {"aria-hidden":"true"}, " · ");
      const normal = muted("");
      const control = ctx.can("tasks.read") ? node("button", {
        type:"button", className:"a-button a-live-deploy-failure", onclick:() => failure(portLabel),
        "aria-label":[portLabel, label, "部署失败，查看原因"].filter(Boolean).join(" · "),
      }, "部署失败") : null;
      const entry = {control, normal, target, separator};
      ports.add(entry);
      element.hidden = true;
      paintPort(entry);
      return node("span", {className:"a-live-port-state"}, target, separator, normal, control);
    },
  };
}

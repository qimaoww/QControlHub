import { settleHistorySelection } from "./read-coordinator.js";
import { ipQualityToday, ipQualityLatest, validIPQualityDate, ipQualityAvailableDates, ipQualityBlockReason, ipQualityFeature, ipQualityReportRecord, validateIPQualityHistory } from "./ip-quality-model.js";
import { createPoller } from "./poller.js";

export function createIPQualityController(ctx, view) {
  const { state, api, can, notify, confirmAction,
    timezone = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC",
    setTimer = (fn, delay) => (state.ipQualityPollTimer = setTimeout(fn, delay)),
    clearTimer = clearTimeout } = ctx;
  let accountData = state.data, serial = 0, snapshot = null, pendingAgents = null;
  let foregroundLoading = false, readFailed = false, readError = "";
  let recordsRemoved = new Set();
  let availableDates = null;
  let scopeEpoch = -1, requestController = null, releaseLifecycle = () => {};
  const daySnapshots = new Map();
  let submitting = new Set();
  let creating = new Set(), creationErrors = new Map();
  const current = (data, epoch) => data === state.data && epoch === state.navigationEpoch && state.route === "ip-quality";
  const editable = (agent) => agent?.can_manage !== false && can("agents.manage", agent) && can("tasks.execute");
  const bind = ctx.bind?.({ state, load, runCheck, setSchedule, select, showMonth }) || (() => {});
  const poller = createPoller({
    run: () => load(undefined, { background: true }),
    isActive: () => current(accountData, scopeEpoch) && !document.hidden && !requestController,
    delay: () => 5000, setTimer, clearTimer,
  });
  function dispose() {
    poller.stop();
    serial += 1;
    requestController?.abort();
    requestController = null;
    scopeEpoch = -1;
    releaseLifecycle();
    releaseLifecycle = () => {};
  }
  function watchLifecycle(epoch) {
    if (scopeEpoch === epoch) return;
    releaseLifecycle();
    scopeEpoch = epoch;
    const signal = state.routeSignal;
    const visibility = () => {
      if (!current(accountData, epoch)) return;
      if (document.hidden) poller.stop();
      else void load(undefined, { background: true });
    };
    document.addEventListener?.("visibilitychange", visibility);
    signal?.addEventListener("abort", dispose, { once: true });
    releaseLifecycle = () => {
      document.removeEventListener?.("visibilitychange", visibility);
      signal?.removeEventListener("abort", dispose);
    };
  }
  function render(date, options = {}) {
    view({ date, timezone, agents: pendingAgents || [], ...snapshot,
      availableDates: availableDates || [], month: state.data.ipQualityCalendarMonth,
      loading: foregroundLoading, submitting, creating, creationErrors, editable, readFailed, error: readError, recordsRemoved, ...options });
    bind();
  }
  function restrictNodes(agents) {
    const allowed = new Set(agents.filter(agent => agent.can_manage !== false).map(agent => agent.id));
    const restrict = cached => {
      cached.agents = cached.agents.filter(agent => allowed.has(agent.id));
      const records = cached.history.records.filter(record => allowed.has(record.agent_id));
      if (records.length !== cached.history.records.length) cached.etag = "";
      cached.history.records = records;
    };
    const removed = snapshot?.agents.some(agent => !allowed.has(agent.id));
    if (snapshot) restrict(snapshot);
    for (const cached of daySnapshots.values()) restrict(cached);
    return removed;
  }
  async function load(requestedDate, { background = false, selection = false } = {}) {
    const data = state.data, epoch = state.navigationEpoch;
    if (!current(data, epoch)) return false;
    if (accountData !== data) {
      dispose();
      accountData = data;
      snapshot = null;
      pendingAgents = null;
      foregroundLoading = false;
      daySnapshots.clear();
      submitting = new Set();
      creating = new Set();
      creationErrors = new Map();
      readFailed = false;
      readError = "";
      availableDates = null;
      recordsRemoved = new Set();
    }
    // The shell supplies route options as the first argument on page entry.
    let date = typeof requestedDate === "string" ? requestedDate : data.ipQualityDate || ipQualityLatest;
    if (date !== ipQualityLatest && !validIPQualityDate(date)) return false;
    if (date !== ipQualityLatest && date > ipQualityToday(new Date(), timezone)) {
      if (availableDates) return false;
      date = ipQualityLatest;
    }
    if (typeof requestedDate === "string" && date !== ipQualityLatest && availableDates && !availableDates.includes(date)) return false;
    watchLifecycle(epoch);
    poller.stop();
    const request = ++serial;
    requestController?.abort();
    const controller = new AbortController();
    requestController = controller;
    const options = { signal: controller.signal };
    pendingAgents = null;
    foregroundLoading = !background;
    data.ipQualityDate = date;
    if (typeof requestedDate === "string") data.ipQualityCalendarMonth = date === ipQualityLatest ? "" : date.slice(0, 7);
    if (snapshot?.date !== date) {
      snapshot = daySnapshots.get(date) || null;
      readFailed = false;
      readError = "";
      recordsRemoved = new Set(snapshot?.recordsRemoved || []);
    }
    if (!background && current(data, epoch)) render(date);
    try {
      if (selection && !await settleHistorySelection(controller.signal)) return false;
      let etag = "";
      const prior = snapshot?.date === date && snapshot.etag ? snapshot : null;
      const historyOptions = {
        ...options,
        conditional: prior ? { etag: prior.etag, value: prior.history } : undefined,
        onResponse: response => { etag = response.headers?.get("ETag") || ""; },
      };
      const agentsPromise = api("/agents?view=picker", options)
        .then((agents) => {
          if (!Array.isArray(agents)) throw new Error("IPQuality 接口返回了无效数据");
          if (current(data, epoch) && request === serial && !controller.signal.aborted && restrictNodes(agents)) render(date);
          if (!background && !snapshot?.history && current(data, epoch) && request === serial) {
            pendingAgents = agents.filter((agent) => agent.can_manage !== false);
            render(date);
          }
          return agents;
        });
      const [history, agents] = await Promise.all([
        api(`/ip-quality?${date === ipQualityLatest ? "" : `date=${encodeURIComponent(date)}&`}timezone=${encodeURIComponent(timezone)}`, historyOptions),
        agentsPromise,
      ]);
      if (!current(data, epoch) || request !== serial) return false;
      if (!Array.isArray(agents)) throw new Error("检测节点返回了无效数据");
      const reused = prior && history === prior.history && prior.etag === etag;
      if (!reused) validateIPQualityHistory(history, date, timezone);
      availableDates = ipQualityAvailableDates(history.dates, timezone);
      readFailed = false;
      readError = "";
      pendingAgents = null;
      foregroundLoading = false;
      const recordedAgents = new Set(history.records.map(record => record.agent_id));
      for (const record of snapshot?.history.records || []) {
        if (!recordedAgents.has(record.agent_id)) recordsRemoved.add(record.agent_id);
      }
      for (const agentID of recordedAgents) recordsRemoved.delete(agentID);
      snapshot = { date, history, etag, agents: agents.filter((agent) => agent.can_manage !== false), recordsRemoved };
      // Cached dates must not resurrect reports after a successful read removes
      // their records or their node's ownership/permissions.
      restrictNodes(agents);
      for (const day of daySnapshots.keys()) {
        if (day !== ipQualityLatest && !availableDates.includes(day)) { daySnapshots.delete(day); continue; }
      }
      // Keep a few account-scoped views ready for instant return navigation.
      // Do not duplicate unusually large report responses in memory.
      const cacheable = reused ? daySnapshots.has(date) : JSON.stringify(history).length < 2 * 1024 * 1024;
      daySnapshots.delete(date);
      if (cacheable) {
        daySnapshots.set(date, snapshot);
        while (daySnapshots.size > 3) daySnapshots.delete(daySnapshots.keys().next().value);
      }
      render(date);
      return true;
    } catch (error) {
      if (!current(data, epoch) || request !== serial || error?.name === "AbortError") return false;
      readFailed = true;
      readError = error?.message || "检测记录读取失败";
      if (error?.status === 403) {
        snapshot = null;
        pendingAgents = [];
        daySnapshots.clear();
        availableDates = [];
        recordsRemoved.clear();
        data.ipQualityNodes = [];
        readError = "查看权限已变化，无法读取检测记录。请确认账号权限后重试。";
      }
      foregroundLoading = false;
      // A failed read is never replaced by demo data or an old date's report.
      render(date);
      return false;
    } finally {
      controller.abort();
      if (request === serial && current(data, epoch)) {
        requestController = null;
        poller.start();
      }
    }
  }
  async function mutate(agentID, enabled) {
    const data = state.data, epoch = state.navigationEpoch, pending = submitting, activeCreates = creating, failures = creationErrors, selectedDate = data.ipQualityDate;
    const agent = snapshot?.agents.find((item) => item.id === agentID);
    const record = snapshot?.history.records.find((item) => item.agent_id === agentID);
    const scheduling = typeof enabled === "boolean";
    const canOperate = () => selectedDate === ipQualityLatest || selectedDate === ipQualityToday(new Date(), timezone);
    if (!canOperate() || snapshot?.date !== selectedDate || foregroundLoading) return false;
    if (accountData !== data || !current(data, epoch) || !agent || !editable(agent) || readFailed || pending.has(agentID)) return false;
    if (!scheduling && ipQualityBlockReason(agent, record)) return false;
    if (scheduling && enabled && !agent.features?.includes(ipQualityFeature)) return false;
    pending.add(agentID);
    render(data.ipQualityDate);
    try {
      const label = scheduling ? (enabled ? "开启每日检测" : "关闭每日检测") : "开始 IP 检测";
      const message = scheduling && !enabled ? "" : "检测会访问第三方服务，耗时数分钟。缺少依赖时自动安装，不上传报告。";
      const confirmation = await confirmAction(message, label, agent, enabled);
      if (!confirmation || !current(data, epoch) || selectedDate !== data.ipQualityDate || !canOperate() || readFailed ||
          !snapshot?.agents.some(item => item.id === agentID && editable(item))) return false;
      const options = confirmation === true ? undefined : confirmation;
      if (!scheduling) {
        failures.delete(agentID);
        activeCreates.add(agentID);
        render(data.ipQualityDate);
      }
      const task = await api(scheduling ? `/ip-quality/schedules/${encodeURIComponent(agentID)}` : "/ip-quality", {
        method: scheduling ? "PUT" : "POST",
        body: JSON.stringify(scheduling ? { enabled, options } : { agent_id: agentID, options }),
      });
      if (!current(data, epoch)) return false;
      activeCreates.delete(agentID);
      if (!scheduling && options) ctx.saveOptions?.(options);
      // The POST has confirmed creation. Keep that actual task visible even
      // when the following history read is slow or fails, with its own prior
      // successful report. Do not put another day's reused task into history.
      if (!scheduling && snapshot?.date === selectedDate && task?.id && task.agent_id === agentID &&
          task.action === "ip-quality" && ["pending", "running"].includes(task.status) &&
          (selectedDate === ipQualityLatest || ipQualityToday(task.created_at, timezone) === selectedDate)) {
        const accepted = { task_id: task.id, agent_id: agentID, status: task.status,
          created_at: task.created_at, started_at: task.started_at,
          last_successful: ipQualityReportRecord(record, selectedDate, timezone) };
        snapshot = { ...snapshot, etag: "", history: { ...snapshot.history,
          records: [...snapshot.history.records.filter(item => item.agent_id !== agentID), accepted] } };
        if (daySnapshots.has(selectedDate)) daySnapshots.set(selectedDate, snapshot);
      }
      notify(scheduling ? (enabled ? "每日检测已启用，将在节点在线时执行" : "每日检测已关闭") : "检测任务已提交");
      pending.delete(agentID);
      await load(data.ipQualityDate);
      return true;
    } catch (error) {
      if (current(data, epoch) && error?.name !== "AbortError") {
        if (!scheduling) failures.set(agentID, error.message);
        notify(error.message, "error");
      }
      return false;
    } finally {
      pending.delete(agentID);
      activeCreates.delete(agentID);
      if (current(data, epoch)) render(data.ipQualityDate);
    }
  }
  function runCheck(agentID) { return mutate(agentID); }
  function setSchedule(agentID, enabled) { return mutate(agentID, enabled); }
  function showMonth(month) {
    if (accountData !== state.data || !availableDates?.length || readFailed || state.route !== "ip-quality") return false;
    if (!validIPQualityDate(`${month}-01`) || month < availableDates.at(-1).slice(0, 7) || month > availableDates[0].slice(0, 7)) return false;
    state.data.ipQualityCalendarMonth = month;
    render(state.data.ipQualityDate);
    return true;
  }
  // Switching the selected node repaints from the loaded snapshot: the sidebar
  // only ever offers nodes the current snapshot already returned, so no read is
  // needed, and the repaint is what moves the sidebar highlight.
  function select(agentID) {
    if (!current(accountData, scopeEpoch)) return false;
    if (state.data.ipQualityAgent === agentID) return false;
    state.data.ipQualityAgent = agentID;
    render(state.data.ipQualityDate);
    return true;
  }
  return { load, runCheck, setSchedule, select, dispose };
}

import { sameReadValue, settleHistorySelection } from "../modules/read-coordinator.js";
import { isProbeRunning, utcMonth } from "../modules/dashboard-model.js";

export { utcMonth };
export { dashboardTrafficPeriodMonths, mergePanelMetricsHistory, summarizeDashboardNodes } from "../modules/dashboard-model.js";
export { createLiveCells, quantityParts } from "./dashboard-console.js";
export { createPanelHostController } from "./dashboard-panel.js";
export { createDashboardProbeController } from "./dashboard-probes.js";
export { createDashboardTopologySection } from "./dashboard-topology.js";
export { createEdgeTelemetryController } from "./dashboard-telemetry.js";
export { createTrafficStage } from "./dashboard-traffic.js";

// Dashboard and standalone topology share the same independent read lifecycle.
export function createTelemetryStore(ctx, { getMonth = utcMonth, onSuccess, onSettled } = {}) {
  const readings = new Map();
  const retryAt = new Map();
  const states = new Map();
  const requests = new Map();
  const reading = new Map();

  async function readResource(key, path, force = false) {
    if (!ctx.current() || (requests.has(key) && !force)) return;
    requests.get(key)?.abort();
    const controller = new AbortController();
    requests.set(key, controller);
    if (!readings.has(key)) states.set(key, "loading");
    const requestedMonth = getMonth();
    try {
      const signal = AbortSignal.any([ctx.signal, controller.signal]);
      if (key === "traffic" && force && readings.has(key) && readings.get(key)?.month !== requestedMonth && !await settleHistorySelection(signal)) return;
      const value = await ctx.api(path, { signal });
      if (!ctx.current() || requests.get(key) !== controller) return;
      if (key === "traffic" && value.month !== requestedMonth) throw new Error("流量月份不匹配");
      if (key.startsWith("usage:") && value.month !== key.slice(6)) throw new Error("流量月份不匹配");
      // Preserve identity for derived views, not for sampling: even a repeated
      // fleet reading advances the live trace and can move across a stale gap.
      const changed = !sameReadValue(readings.get(key), value);
      if (changed) readings.set(key, value);
      if (changed || key === "agents") onSuccess?.(key, readings.get(key));
      states.set(key, "ready");
    } catch (error) {
      if (!ctx.current() || requests.get(key) !== controller || error.name === "AbortError") return;
      if (error.retryAt > Date.now()) retryAt.set(path, error.retryAt);
      if ([401,403].includes(error.status)) { readings.delete(key); states.set(key, "denied"); }
      else states.set(key, "failed");
    } finally {
      if (ctx.current() && requests.get(key) === controller) {
        requests.delete(key);
        await onSettled?.(key);
      }
    }
  }

  function read(key, path, force = false) {
    if (retryAt.get(path) > Date.now()) {
      if (force) {
        requests.get(key)?.abort();
        requests.delete(key);
        reading.delete(key);
        states.set(key, "failed");
        return Promise.resolve(onSettled?.(key));
      }
      return Promise.resolve();
    }
    retryAt.delete(path);
    if (reading.has(key) && !force) return reading.get(key);
    const work = readResource(key, path, force);
    reading.set(key, work);
    void work.finally(() => { if (reading.get(key) === work) reading.delete(key); }).catch(() => {});
    return work;
  }

  function applyProbeReceipt(pair) {
    const probes = readings.get("probes");
    if (!ctx.current() || !probes?.pairs?.some((current) => current.id === pair?.id)) return;
    const value = { ...probes, pairs: probes.pairs.map((current) => current.id === pair.id ? pair : current) };
    readings.set("probes", value);
    onSettled?.("probes");
  }

  const probePollInterval = () => {
    const pairs = readings.get("probes")?.pairs;
    return Array.isArray(pairs) && pairs.some((p) => isProbeRunning(p)) ? 2000 : 5000;
  };

  let lastOrderRead = 0;
  function fleetSources(manual) {
    if (!ctx.can('agents.read') || (!manual && states.get('agents') === 'denied')) return [];
    const sources = [['agents', '/agents?view=dashboard']];
    if (manual || (states.get('order') !== 'denied' && Date.now() - lastOrderRead >= 30000)) {
      sources.push(['order', '/preferences/node-order']);
      lastOrderRead = Date.now();
    }
    return sources;
  }

  ctx.signal.addEventListener("abort", () => { requests.forEach(controller => controller.abort()); }, { once: true });

  return {
    readings,
    states,
    read,
    fleetSources,
    forget(key) {
      requests.get(key)?.abort();
      requests.delete(key);
      reading.delete(key);
      readings.delete(key);
      states.delete(key);
    },
    shouldPoll: (key, manual) => manual || states.get(key) !== "denied",
    probePollInterval,
    applyProbeReceipt,
  };
}
